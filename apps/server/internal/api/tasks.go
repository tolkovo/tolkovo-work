package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/tolkovo/tolkovo/apps/server/internal/api/oapi"
	"github.com/tolkovo/tolkovo/apps/server/internal/platform/authz"
	"github.com/tolkovo/tolkovo/apps/server/internal/tasks"
	"github.com/tolkovo/tolkovo/apps/server/internal/tenancy"
)

// The tasks section (ADR-0015, docs/02 §12.5).

// taskProblems are the errors of the tasks module with their answers.
var taskProblems = []struct {
	err  error
	prob Problem
}{
	{tasks.ErrNotFound, Problem{Status: http.StatusNotFound, Code: "not_found", Title: "Not Found"}},
	{tasks.ErrConflict, Problem{
		Status: http.StatusConflict, Code: "task_conflict", Title: "Conflict", Detail: "the task has changed, reload it",
	}},
	{tasks.ErrLinked, Problem{Status: http.StatusConflict, Code: "task_linked", Title: "Conflict"}},
	{tasks.ErrQueueTaken, Problem{Status: http.StatusConflict, Code: "queue_exists", Title: "Conflict"}},
	{tasks.ErrTagTaken, Problem{Status: http.StatusConflict, Code: "tag_exists", Title: "Conflict"}},
	{tasks.ErrProjectTaken, Problem{Status: http.StatusConflict, Code: "project_exists", Title: "Conflict"}},
	{tasks.ErrProjectNotEmpty, Problem{
		Status: http.StatusConflict, Code: "project_not_empty", Title: "Conflict", Detail: "the project has tasks, archive it instead",
	}},
	{tasks.ErrLinkExists, Problem{Status: http.StatusConflict, Code: "link_exists", Title: "Conflict", Detail: "the tasks are linked already"}},
	{tasks.ErrEpicHasTasks, Problem{
		Status: http.StatusConflict, Code: "epic_has_tasks", Title: "Conflict", Detail: "the epic has tasks: take them out of it first",
	}},
	{tasks.ErrLinkLoop, Problem{
		Status: http.StatusConflict, Code: "link_loop", Title: "Conflict", Detail: "the tasks would wait for each other",
	}},
	{tasks.ErrDisabled, Problem{
		Status: http.StatusConflict, Code: "tasks_disabled", Title: "Conflict", Detail: "the tasks section is turned off",
	}},
}

// writeTaskError answers the errors of the tasks module; false for others.
func (s *server) writeTaskError(w http.ResponseWriter, r *http.Request, err error) bool {
	for _, c := range taskProblems {
		if errors.Is(err, c.err) {
			writeProblem(w, r, c.prob)
			return true
		}
	}
	if errors.Is(err, tasks.ErrMember) {
		writeProblem(w, r, Problem{Status: http.StatusBadRequest, Code: "invalid_request", Title: "Bad Request", Detail: memberDetail(err)})
		return true
	}
	var rejected *tasks.FileError
	if errors.As(err, &rejected) {
		writeProblem(w, r, Problem{
			Status: http.StatusUnprocessableEntity, Code: "file_rejected", Title: "Unprocessable Content",
			Detail: rejected.FileName + ": " + rejected.Reason,
		})
		return true
	}
	if errors.Is(err, tasks.ErrScanUnavailable) {
		writeProblem(w, r, Problem{
			Status: http.StatusServiceUnavailable, Code: "scan_unavailable", Title: "Service Unavailable",
			Detail: "the antivirus did not answer; send the file again later",
		})
		return true
	}
	if errors.Is(err, tasks.ErrInvalid) {
		writeProblem(w, r, Problem{Status: http.StatusBadRequest, Code: "invalid_request", Title: "Bad Request", Detail: detail(err)})
		return true
	}
	return false
}

// conversationForTasks checks perm and that the caller sees the
// conversation (seesConversation). A personal access token, which has no
// conversation scope, is refused here.
func (s *server) conversationForTasks(w http.ResponseWriter, r *http.Request, id uuid.UUID, perm authz.Permission) (authz.Principal, bool) {
	p, ok := s.requirePrincipal(w, r, perm)
	if !ok {
		return p, false
	}
	if err := s.seesConversation(r.Context(), p, id); err != nil {
		s.writeError(w, r, err)
		return p, false
	}
	if _, err := s.conversations.Conversation(r.Context(), p.WorkspaceID, p.UserID, id); err != nil {
		s.writeError(w, r, err)
		return p, false
	}
	return p, true
}

// ListConversationTasks implements GET /conversations/{id}/tasks.
func (s *server) ListConversationTasks(w http.ResponseWriter, r *http.Request, id oapi.Id) {
	p, ok := s.conversationForTasks(w, r, id, authz.TasksView)
	if !ok {
		return
	}
	got, err := s.tasks.ConversationTasks(r.Context(), p.WorkspaceID, tasks.ViewerOf(p), id, workspaceLocale(r))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	out := oapi.ConversationTasks{Items: make([]oapi.Task, 0, len(got.Items)), HiddenCount: got.Hidden}
	for _, t := range got.Items {
		out.Items = append(out.Items, taskBody(t))
	}
	out.Settings.Enabled, out.Settings.ConversationButton = got.Settings.Enabled, oapi.TaskButton(got.Settings.ConversationButton)
	if d := got.ReplyDraft; d != nil {
		out.ReplyDraft = &oapi.TaskReplyDraft{TaskId: d.TaskID, Number: d.Number, Ref: d.Ref, Text: d.Text}
	}
	writeJSON(w, http.StatusOK, out)
}

// GetConversationTaskDraft implements GET /conversations/{id}/tasks/draft.
func (s *server) GetConversationTaskDraft(w http.ResponseWriter, r *http.Request, id oapi.Id) {
	p, ok := s.conversationForTasks(w, r, id, authz.TasksEdit)
	if !ok {
		return
	}
	d, err := s.tasks.Draft(r.Context(), p.WorkspaceID, id, workspaceLocale(r))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	out := oapi.TaskDraft{Title: d.Title, Body: d.Body, DraftedBy: oapi.TaskDraftDraftedBy(d.DraftedBy)}
	if d.AIFallback != "" {
		f := oapi.TaskDraftAiFallback(d.AIFallback)
		out.AiFallback = &f
	}
	writeJSON(w, http.StatusOK, out)
}

// ListTasks implements GET /tasks.
func (s *server) ListTasks(w http.ResponseWriter, r *http.Request, params oapi.ListTasksParams) {
	p, ok := s.requirePrincipal(w, r, authz.TasksView)
	if !ok {
		return
	}
	sc, err := parseTaskScope(p.UserID, deref(params.Assignee), deref(params.Queue), deref(params.Topic))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	byEpic, epicID, err := epicFilter(deref(params.Epic))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	f := tasks.Filter{
		Viewer: tasks.ViewerOf(p), ProjectID: params.Project,
		Query: deref(params.Q), Limit: deref(params.Limit), AssigneeID: sc.assigneeID, Unassigned: sc.unassigned,
		QueueID: sc.queueID, NoQueue: sc.noQueue, TopicID: sc.topicID, NoTopic: sc.noTopic, TagID: params.Tag,
		Flow: deref(params.Sort) == oapi.Flow, ClosedDays: deref(params.ClosedDays), Blocked: params.Blocked,
		Kind: string(deref(params.Kind)), EpicID: epicID, NoEpic: byEpic && epicID == nil, Due: string(deref(params.Due)),
		PersonFilter: personFilter(p, params.Mine, params.Person, params.Role),
	}
	if params.State != nil {
		f.State = string(*params.State)
	}
	if params.Status != nil {
		f.Status = string(*params.Status)
	}
	if c := deref(params.Cursor); c != "" {
		if f.Flow {
			f.After, err = parseFlowCursor(c)
		} else {
			var id uuid.UUID
			if id, err = uuid.Parse(c); err == nil && c == id.String() {
				f.Before = &id
			} else if err == nil {
				err = errors.New("not canonical")
			}
		}
		if err != nil {
			s.writeError(w, r, fmt.Errorf("%w: cursor is not one of this list", errBadRequest))
			return
		}
	}
	page, err := s.tasks.List(r.Context(), p.WorkspaceID, f)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	out := oapi.TaskPage{Items: make([]oapi.Task, 0, len(page.Items))}
	for _, t := range page.Items {
		out.Items = append(out.Items, taskBody(t))
	}
	if page.Next != nil {
		c := page.Next.String()
		out.NextCursor = &c
	}
	if page.NextKey != nil {
		c := flowCursor(*page.NextKey)
		out.NextCursor = &c
	}
	writeJSON(w, http.StatusOK, out)
}

// GetTaskBoard implements GET /tasks/board.
func (s *server) GetTaskBoard(w http.ResponseWriter, r *http.Request, params oapi.GetTaskBoardParams) {
	p, ok := s.requirePrincipal(w, r, authz.TasksView)
	if !ok {
		return
	}
	sc, err := parseTaskScope(p.UserID, deref(params.Assignee), deref(params.Queue), deref(params.Topic))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	byEpic, epicID, err := epicFilter(deref(params.Epic))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	cols, err := s.tasks.Board(r.Context(), p.WorkspaceID, tasks.BoardFilter{
		Viewer: tasks.ViewerOf(p), ProjectID: params.Project,
		AssigneeID: sc.assigneeID, Unassigned: sc.unassigned, QueueID: sc.queueID, NoQueue: sc.noQueue, TopicID: sc.topicID,
		NoTopic: sc.noTopic, TagID: params.Tag, Query: deref(params.Q), ClosedDays: deref(params.ClosedDays), Canceled: deref(params.Canceled),
		Blocked: params.Blocked, EpicID: epicID, NoEpic: byEpic && epicID == nil, Due: string(deref(params.Due)),
		PersonFilter: personFilter(p, params.Mine, params.Person, params.Role),
	})
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	out := oapi.TaskBoard{Columns: make([]oapi.TaskBoardColumn, 0, len(cols))}
	for _, c := range cols {
		col := oapi.TaskBoardColumn{
			Status: oapi.TaskStatus(c.Status), Count: c.Count, Items: make([]oapi.Task, 0, len(c.Items)), WipLimit: c.WIPLimit, AgeDays: c.AgeDays,
		}
		for _, t := range c.Items {
			col.Items = append(col.Items, taskBody(t))
		}
		if c.Next != nil {
			cur := flowCursor(*c.Next)
			col.NextCursor = &cur
		}
		out.Columns = append(out.Columns, col)
	}
	writeJSON(w, http.StatusOK, out)
}

// GetTaskTimeline implements GET /tasks/timeline.
func (s *server) GetTaskTimeline(w http.ResponseWriter, r *http.Request, params oapi.GetTaskTimelineParams) {
	p, ok := s.requirePrincipal(w, r, authz.TasksView)
	if !ok {
		return
	}
	sc, err := parseTaskScope(p.UserID, deref(params.Assignee), deref(params.Queue), deref(params.Topic))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	byEpic, epicID, err := epicFilter(deref(params.Epic))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	if params.State != nil && !params.State.Valid() {
		s.writeError(w, r, fmt.Errorf("%w: state is open or all", tasks.ErrInvalid))
		return
	}
	tl, err := s.tasks.Timeline(r.Context(), p.WorkspaceID, tasks.TimelineFilter{
		From: params.From.Time, To: params.To.Time, All: deref(params.State) == oapi.GetTaskTimelineParamsStateAll,
		Viewer: tasks.ViewerOf(p), ProjectID: params.Project,
		AssigneeID: sc.assigneeID, Unassigned: sc.unassigned, QueueID: sc.queueID, NoQueue: sc.noQueue, TopicID: sc.topicID,
		NoTopic: sc.noTopic, TagID: params.Tag, Query: deref(params.Q), Blocked: params.Blocked, EpicID: epicID, NoEpic: byEpic && epicID == nil,
		PersonFilter: personFilter(p, params.Mine, params.Person, params.Role),
	})
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	out := oapi.TaskTimeline{
		Tasks: make([]oapi.Task, 0, len(tl.Tasks)), Links: make([]oapi.TaskTimelineLink, 0, len(tl.Links)),
		Today: openapi_types.Date{Time: tl.Today}, Truncated: tl.Truncated,
	}
	for _, t := range tl.Tasks {
		out.Tasks = append(out.Tasks, taskBody(t))
	}
	for _, l := range tl.Links {
		out.Links = append(out.Links, oapi.TaskTimelineLink{From: l.From, To: l.To})
	}
	writeJSON(w, http.StatusOK, out)
}

// GetTaskFlow implements GET /tasks/flow.
func (s *server) GetTaskFlow(w http.ResponseWriter, r *http.Request, params oapi.GetTaskFlowParams) {
	p, ok := s.requirePrincipal(w, r, authz.TasksView)
	if !ok {
		return
	}
	sc, err := parseTaskScope(p.UserID, deref(params.Assignee), deref(params.Queue), deref(params.Topic))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	f, err := s.tasks.Flow(r.Context(), p.WorkspaceID, tasks.FlowFilter{
		Viewer: tasks.ViewerOf(p), ProjectID: params.Project,
		AssigneeID: sc.assigneeID, Unassigned: sc.unassigned, QueueID: sc.queueID, NoQueue: sc.noQueue,
		TopicID: sc.topicID, NoTopic: sc.noTopic, TagID: params.Tag, Days: deref(params.Days),
		PersonFilter: personFilter(p, params.Mine, params.Person, params.Role),
	})
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	out := oapi.TaskFlow{
		Since: openapi_types.Date{Time: f.Since}, Until: openapi_types.Date{Time: f.Until},
		CycleP50: f.CycleP50, CycleP85: f.CycleP85, Truncated: f.Truncated,
		Cycle: make([]oapi.TaskFlowCycle, 0, len(f.Cycle)), Aging: make([]oapi.TaskFlowAging, 0, len(f.Aging)),
		Throughput: make([]oapi.TaskFlowWeek, 0, len(f.Throughput)), Cfd: make([]oapi.TaskFlowDay, 0, len(f.CFD)),
	}
	for _, c := range f.Cycle {
		out.Cycle = append(out.Cycle, oapi.TaskFlowCycle{TaskId: c.TaskID, Number: c.Number, Ref: c.Ref, Title: c.Title, DoneAt: c.DoneAt, Days: c.Days})
	}
	for _, w := range f.Throughput {
		out.Throughput = append(out.Throughput, oapi.TaskFlowWeek{Done: w.Done, Week: openapi_types.Date{Time: w.Week}})
	}
	for _, d := range f.CFD {
		out.Cfd = append(out.Cfd, oapi.TaskFlowDay{
			Day: openapi_types.Date{Time: d.Day}, Done: d.Done, InProgress: d.InProgress, Open: d.Open, Review: d.Review, Verified: d.Verified,
		})
	}
	for _, a := range f.Aging {
		out.Aging = append(out.Aging, oapi.TaskFlowAging{
			TaskId: a.TaskID, Number: a.Number, Ref: a.Ref, Title: a.Title, Status: oapi.TaskStatus(a.Status), Days: a.Days, Blocked: a.Blocked,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

// GetTaskBoardSettings implements GET /task-board-settings.
func (s *server) GetTaskBoardSettings(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r, authz.TasksView)
	if !ok {
		return
	}
	rules, err := s.tasks.ColumnRules(r.Context(), p.WorkspaceID)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, boardSettingsBody(rules))
}

// UpdateTaskBoardSettings implements PUT /task-board-settings.
func (s *server) UpdateTaskBoardSettings(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r, authz.TasksManage)
	if !ok {
		return
	}
	var req oapi.TaskBoardSettings
	if err := decodeJSON(w, r, &req); err != nil {
		s.writeError(w, r, err)
		return
	}
	in := make([]tasks.ColumnRule, 0, len(req.Rules))
	for _, x := range req.Rules {
		in = append(in, tasks.ColumnRule{QueueID: x.QueueId, Status: string(x.Status), WIPLimit: x.WipLimit, AgeDays: x.AgeDays})
	}
	rules, err := s.tasks.SetColumnRules(r.Context(), p.WorkspaceID, in)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, boardSettingsBody(rules))
}

func boardSettingsBody(rules []tasks.ColumnRule) oapi.TaskBoardSettings {
	out := oapi.TaskBoardSettings{Rules: make([]oapi.TaskColumnRule, 0, len(rules))}
	for _, x := range rules {
		out.Rules = append(out.Rules, oapi.TaskColumnRule{QueueId: x.QueueID, Status: oapi.TaskColumnRuleStatus(x.Status), WipLimit: x.WIPLimit, AgeDays: x.AgeDays})
	}
	return out
}

// taskScope is what the list and the board filter by besides tags and text.
type taskScope struct {
	assigneeID *uuid.UUID
	unassigned bool
	queueID    *uuid.UUID
	noQueue    bool
	topicID    *uuid.UUID
	noTopic    bool
}

func parseTaskScope(me uuid.UUID, assignee, queue, topic string) (taskScope, error) {
	var sc taskScope
	switch assignee {
	case "":
	case "me":
		sc.assigneeID = &me
	case "none":
		sc.unassigned = true
	default:
		id, err := uuid.Parse(assignee)
		if err != nil {
			return sc, fmt.Errorf("%w: assignee must be me, none or a member id", errBadRequest)
		}
		sc.assigneeID = &id
	}
	switch queue {
	case "":
	case "none":
		sc.noQueue = true
	default:
		id, err := uuid.Parse(queue)
		if err != nil {
			return sc, fmt.Errorf("%w: queue must be none or a queue id", errBadRequest)
		}
		sc.queueID = &id
	}
	byTopic, id, err := topicFilter(topic)
	if err != nil {
		return sc, err
	}
	sc.topicID, sc.noTopic = id, byTopic && id == nil
	return sc, nil
}

// epicFilter reads the epic filter: "" none, "none" the tasks out of
// epics, or an epic id.
func epicFilter(v string) (by bool, id *uuid.UUID, err error) {
	switch v {
	case "":
		return false, nil, nil
	case "none":
		return true, nil, nil
	}
	e, err := uuid.Parse(v)
	if err != nil {
		return false, nil, fmt.Errorf("%w: epic must be none or an epic id", errBadRequest)
	}
	return true, &e, nil
}

// flowCursor writes the place of a task in its board column as
// "f<rank>.<status changed, µs>.<task id>"; parseFlowCursor reads it back.
// The id breaks ties: numbers repeat across projects (ADR-0022).
func flowCursor(k tasks.FlowKey) string {
	return fmt.Sprintf("f%d.%d.%s", k.Rank, k.Changed.UnixMicro(), k.ID)
}

func parseFlowCursor(c string) (*tasks.FlowKey, error) {
	head, idText, ok := strings.Cut(strings.TrimPrefix(c, "f"), ".")
	if !ok || !strings.HasPrefix(c, "f") {
		return nil, errors.New("not a cursor of the board")
	}
	microsText, idText, ok := strings.Cut(idText, ".")
	if !ok {
		return nil, errors.New("not a cursor of the board")
	}
	rank, err1 := strconv.ParseInt(head, 10, 32)
	micros, err2 := strconv.ParseInt(microsText, 10, 64)
	id, err3 := uuid.Parse(idText)
	if err1 != nil || err2 != nil || err3 != nil || rank < 0 || rank > 3 {
		return nil, errors.New("not a cursor of the board")
	}
	k := tasks.FlowKey{Rank: int32(rank), Changed: time.UnixMicro(micros).UTC(), ID: id}
	if flowCursor(k) != c {
		return nil, errors.New("not a cursor of the board")
	}
	return &k, nil
}

// CreateTask implements POST /tasks.
func (s *server) CreateTask(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r, authz.TasksEdit)
	if !ok {
		return
	}
	var req oapi.TaskCreate
	if err := decodeJSON(w, r, &req); err != nil {
		s.writeError(w, r, err)
		return
	}
	if req.ConversationId != nil {
		if _, ok := s.conversationForTasks(w, r, *req.ConversationId, authz.TasksEdit); !ok {
			return
		}
	}
	if !s.activeMember(w, r, p, req.AssigneeId) {
		return
	}
	in := tasks.NewTask{
		Title: req.Title, Body: deref(req.Body), ProjectID: req.ProjectId, QueueID: req.QueueId, TopicID: req.TopicId, AssigneeID: req.AssigneeId,
		ConversationID: req.ConversationId, FileIDs: deref(req.FileIds), TagIDs: deref(req.TagIds), Kind: string(deref(req.Kind)), EpicID: req.EpicId,
		People: peopleChange(req.People),
	}
	if req.Priority != nil {
		in.Priority = string(*req.Priority)
	}
	if req.DueOn != nil {
		due, err := tasks.ParseDue(req.DueOn.Format(time.DateOnly))
		if err != nil {
			s.writeError(w, r, err)
			return
		}
		in.DueOn = due
	}
	if req.StartOn != nil {
		start, err := tasks.ParseStart(req.StartOn.Format(time.DateOnly))
		if err != nil {
			s.writeError(w, r, err)
			return
		}
		in.StartOn = start
	}
	t, err := s.tasks.Create(r.Context(), p.WorkspaceID, tasks.ViewerOf(p), in)
	if err == nil {
		err = s.tasks.FillWaiting(r.Context(), p.WorkspaceID, tasks.ViewerOf(p), &t)
	}
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, taskBody(t))
}

// GetTaskSummary implements GET /tasks/summary.
func (s *server) GetTaskSummary(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r, authz.TasksView)
	if !ok {
		return
	}
	n, err := s.tasks.OpenAssigned(r.Context(), p.WorkspaceID, p.UserID)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	projects := make([]oapi.TaskProjectSummary, 0, len(n.ByProject))
	for id, c := range n.ByProject {
		projects = append(projects, oapi.TaskProjectSummary{ProjectId: id, AssignedOpen: c.Open, Waiting: c.Waiting})
	}
	slices.SortFunc(projects, func(a, b oapi.TaskProjectSummary) int {
		return strings.Compare(a.ProjectId.String(), b.ProjectId.String())
	})
	writeJSON(w, http.StatusOK, oapi.TaskSummary{AssignedOpen: n.Open, Projects: projects})
}

// GetTask implements GET /tasks/{id}.
func (s *server) GetTask(w http.ResponseWriter, r *http.Request, id oapi.Id) {
	p, ok := s.requirePrincipal(w, r, authz.TasksView)
	if !ok {
		return
	}
	t, err := s.tasks.Get(r.Context(), p.WorkspaceID, tasks.ViewerOf(p), id)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, taskBody(t))
}

// UpdateTask implements PUT /tasks/{id}.
func (s *server) UpdateTask(w http.ResponseWriter, r *http.Request, id oapi.Id) {
	p, ok := s.requirePrincipal(w, r, authz.TasksEdit)
	if !ok {
		return
	}
	var req oapi.TaskUpdate
	// A missing topic_id must not clear the topic of a client that does not know it.
	if err := decodeRequired(w, r, &req, "topic_id"); err != nil {
		s.writeError(w, r, err)
		return
	}
	if !s.activeMember(w, r, p, req.AssigneeId) {
		return
	}
	t, err := s.tasks.Update(r.Context(), p.WorkspaceID, tasks.ViewerOf(p), id, tasks.Update{
		Version: req.Version, Title: req.Title, Body: req.Body, Status: string(req.Status), Priority: string(req.Priority),
		QueueID: req.QueueId, TopicID: req.TopicId, AssigneeID: req.AssigneeId, TagIDs: req.TagIds, BlockedReason: req.BlockedReason,
		DueOn: req.DueOn, StartOn: req.StartOn, Kind: string(deref(req.Kind)), EpicID: req.EpicId, People: peopleChange(req.People),
	})
	if err == nil {
		err = s.tasks.FillWaiting(r.Context(), p.WorkspaceID, tasks.ViewerOf(p), &t)
	}
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, taskBody(t))
}

// DeleteTask implements DELETE /tasks/{id}.
func (s *server) DeleteTask(w http.ResponseWriter, r *http.Request, id oapi.Id) {
	p, ok := s.requirePrincipal(w, r, authz.TasksManage)
	if !ok {
		return
	}
	if err := s.tasks.Delete(r.Context(), p.WorkspaceID, p.UserID, id); err != nil {
		s.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ListTaskActivity implements GET /tasks/{id}/activity.
func (s *server) ListTaskActivity(w http.ResponseWriter, r *http.Request, id oapi.Id) {
	p, ok := s.requirePrincipal(w, r, authz.TasksView)
	if !ok {
		return
	}
	items, err := s.tasks.Activity(r.Context(), p.WorkspaceID, tasks.ViewerOf(p), id)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	out := oapi.TaskActivityList{Items: make([]oapi.TaskActivity, 0, len(items))}
	for _, a := range items {
		out.Items = append(out.Items, activityBody(a))
	}
	writeJSON(w, http.StatusOK, out)
}

// CommentTask implements POST /tasks/{id}/activity.
func (s *server) CommentTask(w http.ResponseWriter, r *http.Request, id oapi.Id) {
	p, ok := s.requirePrincipal(w, r, authz.TasksEdit)
	if !ok {
		return
	}
	var req oapi.TaskComment
	if err := decodeJSON(w, r, &req); err != nil {
		s.writeError(w, r, err)
		return
	}
	a, err := s.tasks.Comment(r.Context(), p.WorkspaceID, p.UserID, id, req.Body, deref(req.FileIds))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, activityBody(a))
}

// LinkTaskConversation implements POST /tasks/{id}/conversations.
func (s *server) LinkTaskConversation(w http.ResponseWriter, r *http.Request, id oapi.Id) {
	var req oapi.TaskLinkRequest
	if err := decodeJSON(w, r, &req); err != nil {
		s.writeError(w, r, err)
		return
	}
	p, ok := s.conversationForTasks(w, r, req.ConversationId, authz.TasksEdit)
	if !ok {
		return
	}
	t, err := s.tasks.Link(r.Context(), p.WorkspaceID, p.UserID, id, req.ConversationId)
	if err == nil {
		err = s.tasks.FillWaiting(r.Context(), p.WorkspaceID, tasks.ViewerOf(p), &t)
	}
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, taskBody(t))
}

// UnlinkTaskConversation implements DELETE /tasks/{id}/conversations/{conversation_id}.
func (s *server) UnlinkTaskConversation(w http.ResponseWriter, r *http.Request, id oapi.Id, conversationID uuid.UUID) {
	p, ok := s.conversationForTasks(w, r, conversationID, authz.TasksEdit)
	if !ok {
		return
	}
	if err := s.tasks.Unlink(r.Context(), p.WorkspaceID, p.UserID, id, conversationID); err != nil {
		s.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ListTaskQueues implements GET /task-queues.
func (s *server) ListTaskQueues(w http.ResponseWriter, r *http.Request, params oapi.ListTaskQueuesParams) {
	p, ok := s.requirePrincipal(w, r, authz.TasksView)
	if !ok {
		return
	}
	qs, err := s.tasks.Queues(r.Context(), p.WorkspaceID, params.Project)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	out := oapi.TaskQueueList{Items: make([]oapi.TaskQueue, 0, len(qs))}
	for _, q := range qs {
		out.Items = append(out.Items, queueBody(q))
	}
	writeJSON(w, http.StatusOK, out)
}

// CreateTaskQueue implements POST /task-queues.
func (s *server) CreateTaskQueue(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r, authz.TasksManage)
	if !ok {
		return
	}
	var req oapi.TaskQueueInput
	if err := decodeJSON(w, r, &req); err != nil {
		s.writeError(w, r, err)
		return
	}
	q, err := s.tasks.CreateQueue(r.Context(), p.WorkspaceID, tasks.QueueInput{ProjectID: req.ProjectId, Name: req.Name, MemberIDs: req.MemberIds})
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, queueBody(q))
}

// UpdateTaskQueue implements PUT /task-queues/{id}.
func (s *server) UpdateTaskQueue(w http.ResponseWriter, r *http.Request, id oapi.Id) {
	p, ok := s.requirePrincipal(w, r, authz.TasksManage)
	if !ok {
		return
	}
	var req oapi.TaskQueueInput
	if err := decodeJSON(w, r, &req); err != nil {
		s.writeError(w, r, err)
		return
	}
	q, err := s.tasks.UpdateQueue(r.Context(), p.WorkspaceID, id, tasks.QueueInput{Name: req.Name, MemberIDs: req.MemberIds})
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, queueBody(q))
}

// DeleteTaskQueue implements DELETE /task-queues/{id}.
func (s *server) DeleteTaskQueue(w http.ResponseWriter, r *http.Request, id oapi.Id) {
	p, ok := s.requirePrincipal(w, r, authz.TasksManage)
	if !ok {
		return
	}
	if err := s.tasks.DeleteQueue(r.Context(), p.WorkspaceID, id); err != nil {
		s.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ListTaskTags implements GET /task-tags.
func (s *server) ListTaskTags(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r, authz.TasksView)
	if !ok {
		return
	}
	tags, err := s.tasks.Tags(r.Context(), p.WorkspaceID)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	out := oapi.TagList{Items: make([]oapi.Tag, 0, len(tags))}
	for _, t := range tags {
		out.Items = append(out.Items, taskTagBody(t))
	}
	writeJSON(w, http.StatusOK, out)
}

// CreateTaskTag implements POST /task-tags: any member tags tasks.
func (s *server) CreateTaskTag(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r, authz.TasksEdit)
	if !ok {
		return
	}
	var req oapi.TaskTagInput
	if err := decodeJSON(w, r, &req); err != nil {
		s.writeError(w, r, err)
		return
	}
	t, err := s.tasks.CreateTag(r.Context(), p.WorkspaceID, p.UserID, taskTagInput(req))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, taskTagBody(t))
}

// UpdateTaskTag implements PUT /task-tags/{id}.
func (s *server) UpdateTaskTag(w http.ResponseWriter, r *http.Request, id oapi.Id) {
	p, ok := s.requirePrincipal(w, r, authz.TasksManage)
	if !ok {
		return
	}
	var req oapi.TaskTagInput
	if err := decodeJSON(w, r, &req); err != nil {
		s.writeError(w, r, err)
		return
	}
	t, err := s.tasks.UpdateTag(r.Context(), p.WorkspaceID, id, taskTagInput(req))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, taskTagBody(t))
}

// DeleteTaskTag implements DELETE /task-tags/{id}.
func (s *server) DeleteTaskTag(w http.ResponseWriter, r *http.Request, id oapi.Id) {
	p, ok := s.requirePrincipal(w, r, authz.TasksManage)
	if !ok {
		return
	}
	if err := s.tasks.DeleteTag(r.Context(), p.WorkspaceID, id); err != nil {
		s.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// GetTaskSettings implements GET /task-settings.
func (s *server) GetTaskSettings(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r, authz.TasksView)
	if !ok {
		return
	}
	set, err := s.tasks.Settings(r.Context(), p.WorkspaceID)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, taskSettingsBody(set))
}

// UpdateTaskSettings implements PUT /task-settings.
func (s *server) UpdateTaskSettings(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r, authz.TasksManage)
	if !ok {
		return
	}
	var req oapi.TaskSettings
	if err := decodeJSON(w, r, &req); err != nil {
		s.writeError(w, r, err)
		return
	}
	set, err := s.tasks.SaveSettings(r.Context(), p.WorkspaceID, tasks.Settings{
		Enabled: req.Enabled, ConversationButton: string(req.ConversationButton), ReplyRU: req.ReplyRu, ReplyEN: req.ReplyEn,
	})
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, taskSettingsBody(set))
}

// activeMember refuses an assignee who is not an active member of the
// caller's workspace; nil passes.
func (s *server) activeMember(w http.ResponseWriter, r *http.Request, p authz.Principal, userID *uuid.UUID) bool {
	if err := s.checkMember(r.Context(), p.WorkspaceID, userID); err != nil {
		s.writeError(w, r, err)
		return false
	}
	return true
}

// checkMember is nil for no member or an active one, tasks.ErrMember for
// anyone else.
func (s *server) checkMember(ctx context.Context, workspaceID uuid.UUID, userID *uuid.UUID) error {
	if userID == nil {
		return nil
	}
	_, err := s.tenancy.Membership(ctx, workspaceID, *userID)
	if errors.Is(err, tenancy.ErrNotFound) {
		return tasks.ErrMember
	}
	return err
}

// memberDetail says which membership an assignee lacks.
func memberDetail(err error) string {
	if after, ok := strings.CutPrefix(err.Error(), tasks.ErrMember.Error()+": "); ok {
		return after
	}
	return "not a member of the workspace"
}

func taskBody(t tasks.Task) oapi.Task {
	out := oapi.Task{
		Id: t.ID, ProjectId: t.ProjectID, ProjectKey: t.ProjectKey, Number: t.Number, Ref: t.Ref, QueueId: t.QueueID, TopicId: t.TopicID, Title: t.Title, Body: t.Body, Status: oapi.TaskStatus(t.Status),
		Priority: oapi.TaskPriority(t.Priority), AssigneeId: t.AssigneeID, CreatedBy: t.CreatedBy, CreatedAt: t.CreatedAt,
		UpdatedAt: t.UpdatedAt, ClosedAt: t.ClosedAt, StatusChangedAt: t.StatusChangedAt, BlockedReason: t.BlockedReason, Version: t.Version,
		ConversationIds: nonNil(t.ConversationIDs), ConversationCount: t.ConversationCount, Files: taskFileList(t.Files), TagIds: nonNil(t.TagIDs),
		WaitingOn: blockerList(t.WaitingOn), DueInDays: t.DueInDays, Kind: oapi.TaskKind(t.Kind),
		People: oapi.TaskPeople{
			Reporter: nonNil(t.People.Reporter), Assignee: nonNil(t.People.Assignee),
			Tester: nonNil(t.People.Tester), Responsible: nonNil(t.People.Responsible),
		},
		Turn: nonNil(t.Turn),
	}
	if t.DueOn != nil {
		out.DueOn = &openapi_types.Date{Time: *t.DueOn}
	}
	if t.StartOn != nil {
		out.StartOn = &openapi_types.Date{Time: *t.StartOn}
	}
	if e := t.Epic; e != nil {
		out.Epic = &oapi.TaskEpic{Id: e.ID}
		if e.Ref != "" {
			out.Epic.Ref, out.Epic.Title = &e.Ref, &e.Title
		}
	}
	if pr := t.Progress; pr != nil {
		out.EpicProgress = &oapi.TaskEpicProgress{Total: pr.Total, Closed: pr.Closed}
	}
	return out
}

// peopleChange carries the people of a request to the service.
func peopleChange(c *oapi.TaskPeopleChange) *tasks.PeopleChange {
	if c == nil {
		return nil
	}
	return &tasks.PeopleChange{Reporter: c.Reporter, Assignee: c.Assignee, Tester: c.Tester, Responsible: c.Responsible}
}

// personFilter reads mine, person and role; mine means the caller.
func personFilter(p authz.Principal, mine *bool, person *uuid.UUID, role *oapi.TaskRole) tasks.PersonFilter {
	f := tasks.PersonFilter{Person: person, PersonRole: string(deref(role))}
	if deref(mine) {
		f.Mine = &p.UserID
	}
	return f
}

func taskTagBody(t tasks.Tag) oapi.Tag {
	return oapi.Tag{Id: t.ID, Name: t.Name, Color: oapi.TagColor(t.Color)}
}

func taskTagInput(req oapi.TaskTagInput) tasks.TagInput {
	in := tasks.TagInput{Name: req.Name}
	if req.Color != nil {
		in.Color = string(*req.Color)
	}
	return in
}

func activityBody(a tasks.Activity) oapi.TaskActivity {
	out := oapi.TaskActivity{Id: a.ID, ActorId: a.ActorID, Kind: oapi.TaskActivityKind(a.Kind), CreatedAt: a.CreatedAt, ConversationId: a.ConversationID}
	if a.Body != "" {
		out.Body = &a.Body
	}
	if a.Kind != "comment" && a.Kind != "created" && a.Kind != "edited" && a.Kind != "linked" && a.Kind != "unlinked" && a.Kind != "files" &&
		a.Kind != "tags" && a.Kind != "blocked" && a.Kind != "unblocked" && a.Kind != "link_added" && a.Kind != "link_removed" && a.Kind != "people" {
		out.From, out.To = &a.From, &a.To
	}
	if a.Kind == "comment" {
		files := taskFileList(a.Files)
		out.Files = &files
	}
	if a.Kind == "link_added" || a.Kind == "link_removed" {
		kind := oapi.TaskLinkKind(a.Link)
		out.Link, out.LinkTaskId = &kind, a.LinkTaskID
		if a.LinkRef != "" {
			out.LinkRef = &a.LinkRef
		}
	}
	if a.Kind == "files" {
		out.FilesAdded, out.FilesRemoved = &a.FilesAdded, &a.FilesRemoved
	}
	if a.Kind == "tags" {
		added, removed := nonNil(a.TagsAdded), nonNil(a.TagsRemoved)
		out.TagsAdded, out.TagsRemoved = &added, &removed
	}
	if a.Kind == "people" {
		role := oapi.TaskRole(a.Role)
		added, removed := nonNil(a.PeopleAdded), nonNil(a.PeopleRemoved)
		out.Role, out.PeopleAdded, out.PeopleRemoved = &role, &added, &removed
	}
	if len(a.Fields) > 0 {
		fields := make([]oapi.TaskActivityFields, len(a.Fields))
		for i, f := range a.Fields {
			fields[i] = oapi.TaskActivityFields(f)
		}
		out.Fields = &fields
	}
	return out
}

func queueBody(q tasks.Queue) oapi.TaskQueue {
	return oapi.TaskQueue{Id: q.ID, ProjectId: q.ProjectID, Name: q.Name, MemberIds: nonNil(q.MemberIDs), OpenTasks: q.OpenTasks}
}

func taskSettingsBody(set tasks.Settings) oapi.TaskSettingsView {
	out := oapi.TaskSettingsView{
		Settings: oapi.TaskSettings{
			Enabled: set.Enabled, ConversationButton: oapi.TaskButton(set.ConversationButton), ReplyRu: set.ReplyRU, ReplyEn: set.ReplyEN,
		},
		Placeholders: tasks.ReplyPlaceholders,
	}
	out.Defaults.ReplyRu, out.Defaults.ReplyEn = tasks.DefaultReplyRU, tasks.DefaultReplyEN
	return out
}
