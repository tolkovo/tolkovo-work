import type { Task, TaskActivity, TaskUpdate } from "@tolkovo/api-client";
import {
  useAddTaskFiles,
  useCan,
  useCommentTask,
  useConversation,
  useDeleteTask,
  useMembers,
  useRemoveTaskFile,
  useSession,
  useTask,
  useTaskActivity,
  useTaskProjects,
  useTaskQueues,
  useTopics,
  useUnlinkTaskConversation,
  useUpdateTask,
} from "@tolkovo/api-client/react";
import { Link, useNavigate } from "@tanstack/react-router";
import { Button, Label, Select, Skeleton, cn } from "@tolkovo/ui";
import { ArrowLeft, Lock, MessagesSquare, X } from "lucide-react";
import { useEffect, useId, useRef, useState, type FormEvent } from "react";
import { useTranslation } from "react-i18next";

import { describeApiError } from "../../lib/api-errors";
import { NEXT_STATUS, TASK_PRIORITIES, TASK_STATUSES, isClosed, taskRef, taskUpdate, type TasksSearch } from "../../lib/tasks/tasks";
import { FormMessage, TextField } from "../form/fields";
import { useMemberNames } from "../inbox/presence";
import { useTopicMap } from "../inbox/topics";
import { TaskPriorityMark, TaskStatusBadge, WaitingPlate, control } from "./task-bits";
import { BlockDialog, BlockedNote } from "./task-block";
import { TaskArticles } from "./task-articles";
import { AttachArea, TaskFileList, useFileDrafts } from "./task-files";
import { DueChip, DueField, StartField, formatDue } from "./task-due";
import { EpicBadge, EpicChip, EpicFields, Subtasks } from "./task-epic";
import { DuplicateButton, TaskLinks } from "./task-links";
import { MoveButton } from "./task-move";
import { ProjectName, projectMembers, projectQueues } from "./task-project";
import { TaskTagsEditor, useTaskTagMap } from "./task-tags";

/** The open task (ADR-0015): its fields, description, conversations and feed. */
export function TaskView({ taskId, search }: { taskId: string; search: TasksSearch }) {
  const { t } = useTranslation();
  const task = useTask(taskId);
  if (task.isPending) {
    return (
      <div className="flex flex-1 flex-col gap-3 p-5" aria-busy="true" aria-label={t("app.loading")}>
        <Skeleton className="h-8 w-2/3" />
        <Skeleton className="h-40" />
      </div>
    );
  }
  if (task.isError) {
    return (
      <div role="alert" className="m-auto flex max-w-[360px] flex-col items-center gap-3 p-6 text-center">
        <p className="m-0 text-ink-2">{describeApiError(t, task.error).message}</p>
        <Button asChild size="sm">
          <Link to="/tasks" search={search}>
            {t("tasks.backToList")}
          </Link>
        </Button>
      </div>
    );
  }
  return <Loaded key={task.data.id} task={task.data} search={search} />;
}

function Loaded({ task, search }: { task: Task; search: TasksSearch }) {
  const { t } = useTranslation();
  const update = useUpdateTask(task.id);
  const heading = useRef<HTMLHeadingElement>(null);
  useEffect(() => heading.current?.focus(), []);
  const [editing, setEditing] = useState(false);
  const change = (patch: Partial<Omit<TaskUpdate, "version">>) => update.mutate(taskUpdate(task, patch));
  return (
    <article aria-labelledby="task-title" className="flex min-h-0 min-w-0 flex-1 flex-col overflow-auto bg-paper">
      <header className="flex flex-col gap-2 border-b border-line bg-surface px-5 py-3 max-nav:px-3">
        <Link to="/tasks" search={search} className="hidden items-center gap-1 text-[13px] text-ink-2 no-underline max-nav:flex">
          <ArrowLeft aria-hidden="true" className="size-4" />
          {t("tasks.backToList")}
        </Link>
        <div className="flex min-w-0 items-start gap-3">
          <h2 id="task-title" ref={heading} tabIndex={-1} className="m-0 mr-auto min-w-0 text-[17px] leading-snug font-semibold break-words outline-none">
            <span className="mr-2 font-mono text-[14px] font-normal text-ink-3">{taskRef(task)}</span>
            {task.title}
          </h2>
          {!editing && (
            <Button size="sm" onClick={() => setEditing(true)}>
              {t("tasks.edit")}
            </Button>
          )}
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <ProjectName projectId={task.project_id} />
          <TaskStatusBadge status={task.status} />
          <EpicBadge task={task} />
          <EpicChip task={task} search={search} />
          <DueChip task={task} />
          <WaitingPlate task={task} />
          <TaskPriorityMark priority={task.priority} quietNormal={false} />
          <TaskTagsEditor selected={task.tag_ids} busy={update.isPending} onChange={(tag_ids) => change({ tag_ids })} />
        </div>
      </header>
      {update.isError && (
        <p role="alert" className="m-0 border-b border-line bg-danger-soft px-5 py-2 text-[13px] text-ink">
          {describeApiError(t, update.error).message}
        </p>
      )}
      {task.blocked_reason && !isClosed(task.status) && (
        <div className="px-5 pt-4 max-nav:px-3">
          <BlockedNote reason={task.blocked_reason} disabled={update.isPending} onUnblock={() => change({ blocked_reason: "" })} />
        </div>
      )}
      <div className="grid grid-cols-[minmax(0,1fr)_260px] gap-6 px-5 py-4 max-wide:grid-cols-[minmax(0,1fr)] max-nav:px-3">
        <div className="flex min-w-0 flex-col gap-5">
          {editing ? (
            <EditForm task={task} onClose={() => setEditing(false)} />
          ) : (
            <section aria-label={t("tasks.fields.body")}>
              {task.body ? (
                <p className="m-0 text-[14px] leading-relaxed break-words whitespace-pre-wrap">{task.body}</p>
              ) : (
                <p className="m-0 text-[13px] text-ink-3">{t("tasks.noBody")}</p>
              )}
            </section>
          )}
          <DescriptionFiles task={task} />
          {task.kind === "epic" && <Subtasks task={task} search={search} disabled={update.isPending} onChange={change} />}
          <TaskLinks task={task} />
          <TaskArticles task={task} />
          <Conversations task={task} />
          <Feed task={task} />
        </div>
        <Fields task={task} disabled={update.isPending} onChange={change} />
      </div>
    </article>
  );
}

/** Status, priority, assignee, queue and topic: each change is saved at once. */
function Fields({ task, disabled, onChange }: { task: Task; disabled: boolean; onChange: (patch: Partial<Omit<TaskUpdate, "version">>) => void }) {
  const { t } = useTranslation();
  const { data: session } = useSession();
  const { data: members } = useMembers();
  const { data: queues } = useTaskQueues();
  const { data: topics } = useTopics();
  const { data: projects } = useTaskProjects();
  const canManage = useCan("tasks.manage");
  const ids = { status: useId(), priority: useId(), assignee: useId(), queue: useId(), topic: useId() };
  const me = session?.user.id;
  const next = NEXT_STATUS[task.status];
  // The assignee works in the task's project (ADR-0022); one there from before stays in the list.
  const project = projects?.find((p) => p.id === task.project_id);
  const assignees = projectMembers(members, project);
  const shownAssignees = assignees.some((m) => m.user_id === task.assignee_id)
    ? assignees
    : [...assignees, ...(members ?? []).filter((m) => m.user_id === task.assignee_id)];
  const mayTake = me !== undefined && assignees.some((m) => m.user_id === me);
  const taking = mayTake && task.assignee_id !== me && !isClosed(task.status);
  // Closing an epic with open tasks asks first (ADR-0023): its tasks stay as they are.
  const [closing, setClosing] = useState<Task["status"] | null>(null);
  const openSubtasks = task.kind === "epic" ? (task.epic_progress?.total ?? 0) - (task.epic_progress?.closed ?? 0) : 0;
  const setStatus = (status: Task["status"]) => {
    if (openSubtasks > 0 && isClosed(status) && !isClosed(task.status)) setClosing(status);
    else onChange({ status });
  };
  return (
    <aside aria-label={t("tasks.fieldsLabel")} className="flex flex-col gap-3">
      {taking && (
        // Taking a task in review or verified keeps its step.
        <Button
          variant="primary"
          disabled={disabled}
          onClick={() => onChange({ assignee_id: me, status: task.status === "open" ? "in_progress" : task.status })}
        >
          {t("tasks.take")}
        </Button>
      )}
      {next && (
        <Button variant={taking ? "secondary" : "primary"} disabled={disabled} onClick={() => setStatus(next)}>
          {t(`tasks.next.${task.status as "in_progress" | "review" | "verified"}`)}
        </Button>
      )}
      <div className="flex flex-col gap-1.5">
        <Label htmlFor={ids.status}>{t("tasks.fields.status")}</Label>
        <Select id={ids.status} value={task.status} disabled={disabled} onChange={(e) => setStatus(e.currentTarget.value as Task["status"])}>
          {TASK_STATUSES.map((s) => (
            <option key={s} value={s}>
              {t(`tasks.status.${s}`)}
            </option>
          ))}
        </Select>
      </div>
      {closing && (
        <div role="group" aria-label={t("tasks.epic.closeConfirmTitle")} className="flex flex-col gap-2 rounded-lg border border-line bg-surface p-3 text-[13px]">
          <p className="m-0">{t("tasks.epic.closeConfirm", { count: openSubtasks })}</p>
          <div className="flex gap-2">
            <Button
              size="sm"
              variant="primary"
              disabled={disabled}
              onClick={() => {
                onChange({ status: closing });
                setClosing(null);
              }}
            >
              {t(`tasks.status.${closing}`)}
            </Button>
            <Button size="sm" onClick={() => setClosing(null)}>
              {t("tasks.cancel")}
            </Button>
          </div>
        </div>
      )}
      <div className="grid grid-cols-2 gap-2">
        <StartField task={task} disabled={disabled} onChange={(start_on) => onChange({ start_on })} />
        <DueField task={task} disabled={disabled} onChange={(due_on) => onChange({ due_on })} />
      </div>
      <EpicFields task={task} disabled={disabled} onChange={onChange} />
      <div className="flex flex-col gap-1.5">
        <Label htmlFor={ids.priority}>{t("tasks.fields.priority")}</Label>
        <Select
          id={ids.priority}
          value={task.priority}
          disabled={disabled}
          onChange={(e) => onChange({ priority: e.currentTarget.value as Task["priority"] })}
        >
          {TASK_PRIORITIES.map((p) => (
            <option key={p} value={p}>
              {t(`tasks.priority.${p}`)}
            </option>
          ))}
        </Select>
      </div>
      <div className="flex flex-col gap-1.5">
        <Label htmlFor={ids.assignee}>{t("tasks.fields.assignee")}</Label>
        <Select id={ids.assignee} value={task.assignee_id ?? ""} disabled={disabled} onChange={(e) => onChange({ assignee_id: e.currentTarget.value || null })}>
          <option value="">{t("tasks.unassigned")}</option>
          {shownAssignees.map((m) => (
            <option key={m.user_id} value={m.user_id}>
              {m.name}
            </option>
          ))}
        </Select>
      </div>
      <div className="flex flex-col gap-1.5">
        <Label htmlFor={ids.queue}>{t("tasks.fields.queue")}</Label>
        <Select id={ids.queue} value={task.queue_id ?? ""} disabled={disabled} onChange={(e) => onChange({ queue_id: e.currentTarget.value || null })}>
          <option value="">{t("tasks.noQueue")}</option>
          {projectQueues(queues, task.project_id).map((q) => (
            <option key={q.id} value={q.id}>
              {q.name}
            </option>
          ))}
        </Select>
      </div>
      {((topics?.length ?? 0) > 0 || task.topic_id) && (
        <div className="flex flex-col gap-1.5">
          <Label htmlFor={ids.topic}>{t("tasks.fields.topic")}</Label>
          <Select id={ids.topic} value={task.topic_id ?? ""} disabled={disabled} onChange={(e) => onChange({ topic_id: e.currentTarget.value || null })}>
            <option value="">{t("inbox.topic.none")}</option>
            {topics?.map((x) => (
              <option key={x.id} value={x.id}>
                {x.name}
              </option>
            ))}
            {task.topic_id && !topics?.some((x) => x.id === task.topic_id) && <option value={task.topic_id}>{t("inbox.topic.deleted")}</option>}
          </Select>
        </div>
      )}
      {!isClosed(task.status) && !task.blocked_reason && <BlockButton task={task} disabled={disabled} onChange={onChange} />}
      {!isClosed(task.status) && <DuplicateButton task={task} disabled={disabled} />}
      <MoveButton task={task} disabled={disabled} />
      <Dates task={task} />
      {canManage && <DeleteTask task={task} />}
    </aside>
  );
}

/** Blocks the task with a reason: a mark over its status (ADR-0019, K2). */
function BlockButton({ task, disabled, onChange }: { task: Task; disabled: boolean; onChange: (patch: Partial<Omit<TaskUpdate, "version">>) => void }) {
  const { t } = useTranslation();
  const [asking, setAsking] = useState(false);
  const button = useRef<HTMLButtonElement>(null);
  return (
    <>
      <Button ref={button} variant="ghost" size="sm" className="self-start" disabled={disabled} onClick={() => setAsking(true)}>
        <Lock aria-hidden="true" className="size-4" />
        {t("tasks.blocked.block")}
      </Button>
      {asking && (
        <BlockDialog
          number={taskRef(task)}
          onCancel={() => {
            setAsking(false);
            button.current?.focus();
          }}
          onSubmit={(reason) => {
            setAsking(false);
            onChange({ blocked_reason: reason });
          }}
        />
      )}
    </>
  );
}

function Dates({ task }: { task: Task }) {
  const { t, i18n } = useTranslation();
  const names = useMemberNames();
  const fmt = (iso: string) => new Intl.DateTimeFormat(i18n.language, { dateStyle: "medium", timeStyle: "short" }).format(new Date(iso));
  return (
    <dl className="m-0 grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-1 text-[12.5px] text-ink-2">
      <dt className="text-ink-3">{t("tasks.created")}</dt>
      <dd className="m-0">
        {fmt(task.created_at)}
        {task.created_by && <> · {names.get(task.created_by) ?? t("inbox.colleague")}</>}
      </dd>
      {task.closed_at && (
        <>
          <dt className="text-ink-3">{t("tasks.closed")}</dt>
          <dd className="m-0">{fmt(task.closed_at)}</dd>
        </>
      )}
    </dl>
  );
}

function DeleteTask({ task }: { task: Task }) {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const remove = useDeleteTask();
  const [confirm, setConfirm] = useState(false);
  if (!confirm) {
    return (
      <Button variant="ghost" size="sm" className="self-start text-danger" onClick={() => setConfirm(true)}>
        {t("tasks.delete")}
      </Button>
    );
  }
  return (
    <div role="group" aria-label={t("tasks.delete")} className="flex flex-col gap-2 rounded-lg border border-line bg-surface p-3 text-[13px]">
      <p className="m-0">{t("tasks.deleteConfirm")}</p>
      <div className="flex gap-2">
        <Button
          size="sm"
          variant="destructive"
          disabled={remove.isPending}
          onClick={() => remove.mutate(task.id, { onSuccess: () => void navigate({ to: "/tasks" }) })}
        >
          {t("tasks.deleteSubmit")}
        </Button>
        <Button size="sm" onClick={() => setConfirm(false)}>
          {t("tasks.cancel")}
        </Button>
      </div>
      {remove.isError && <p className="m-0 text-danger">{describeApiError(t, remove.error).message}</p>}
    </div>
  );
}

function EditForm({ task, onClose }: { task: Task; onClose: () => void }) {
  const { t } = useTranslation();
  const update = useUpdateTask(task.id);
  const [title, setTitle] = useState(task.title);
  const [body, setBody] = useState(task.body);
  const [titleError, setTitleError] = useState<string | undefined>();
  const bodyId = useId();
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!title.trim()) {
      setTitleError(t("tasks.titleRequired"));
      document.getElementById("task-edit-title")?.focus();
      return;
    }
    update.mutate(taskUpdate(task, { title: title.trim(), body }), { onSuccess: onClose });
  };
  return (
    <form noValidate onSubmit={submit} onKeyDown={(e) => e.key === "Escape" && onClose()} className="flex flex-col gap-3">
      <TextField
        id="task-edit-title"
        name="title"
        label={t("tasks.fields.title")}
        value={title}
        maxLength={256}
        error={titleError}
        onChange={(e) => setTitle(e.currentTarget.value.replace(/[\r\n]+/g, " "))}
      />
      <div className="flex flex-col gap-1.5">
        <Label htmlFor={bodyId}>{t("tasks.fields.body")}</Label>
        <textarea id={bodyId} value={body} rows={10} maxLength={20000} onChange={(e) => setBody(e.currentTarget.value)} className={cn(control, "py-2 leading-relaxed")} />
      </div>
      <FormMessage tone="error" message={update.isError ? describeApiError(t, update.error).message : null} />
      <div className="flex gap-2">
        <Button type="submit" variant="primary" disabled={update.isPending}>
          {t("tasks.save")}
        </Button>
        <Button type="button" onClick={onClose}>
          {t("tasks.cancel")}
        </Button>
      </div>
    </form>
  );
}

/** Conversations linked to the task, with their number and customer; unlink is at hand. */
function Conversations({ task }: { task: Task }) {
  const { t } = useTranslation();
  if (task.conversation_ids.length === 0) return null;
  return (
    <section aria-labelledby="task-conversations" className="flex flex-col gap-2">
      <h3 id="task-conversations" className="m-0 text-[13px] font-semibold">
        {t("tasks.conversations")}
      </h3>
      <ul className="m-0 flex list-none flex-col gap-1.5 p-0">
        {task.conversation_ids.map((id) => (
          <ConversationLink key={id} taskId={task.id} conversationId={id} />
        ))}
      </ul>
    </section>
  );
}

function ConversationLink({ taskId, conversationId }: { taskId: string; conversationId: string }) {
  const { t } = useTranslation();
  const c = useConversation(conversationId);
  const unlink = useUnlinkTaskConversation();
  const inbox = useCan("conversations.view");
  return (
    <li className="flex min-w-0 items-center gap-2 rounded-lg border border-line bg-surface px-3 py-2 text-[13px]">
      <MessagesSquare aria-hidden="true" className="size-4 shrink-0 text-ink-3" />
      {c.data ? (
        inbox ? (
          <Link to="/inbox/$conversationId" params={{ conversationId }} search={{ tab: "all" }} className="mr-auto min-w-0 truncate text-ink">
            {t("inbox.number", { number: c.data.number })} · {c.data.contact.name}
          </Link>
        ) : (
          // Without the inbox (the programmer, ADR-0020) it opens here, next to the task.
          <Link
            to="/tasks/$taskId/conversations/$conversationId"
            params={{ taskId, conversationId }}
            search={(prev) => prev}
            className="mr-auto min-w-0 truncate text-ink"
          >
            {t("inbox.number", { number: c.data.number })} · {c.data.contact.name}
          </Link>
        )
      ) : (
        <span className="mr-auto text-ink-3">{c.isError ? t("tasks.conversationHidden") : t("app.loading")}</span>
      )}
      <button
        type="button"
        aria-label={t("tasks.unlink")}
        title={t("tasks.unlink")}
        disabled={unlink.isPending}
        onClick={() => unlink.mutate({ taskId, conversationId })}
        className="grid size-7 shrink-0 place-items-center rounded-md text-ink-3 hover:bg-hover hover:text-ink"
      >
        <X aria-hidden="true" className="size-4" />
      </button>
    </li>
  );
}

/** Comments and changes, oldest first, with the comment box below. */
function Feed({ task }: { task: Task }) {
  const { t } = useTranslation();
  const activity = useTaskActivity(task.id);
  return (
    <section aria-labelledby="task-feed" className="flex flex-col gap-3">
      <h3 id="task-feed" className="m-0 text-[13px] font-semibold">
        {t("tasks.feed")}
      </h3>
      {activity.isPending ? (
        <Skeleton className="h-16" />
      ) : activity.isError ? (
        <p role="alert" className="m-0 text-[13px] text-ink-2">
          {t("tasks.feedError")}
        </p>
      ) : (
        <ol className="m-0 flex list-none flex-col gap-2 p-0">
          {activity.data.map((a) => (
            <ActivityLine key={a.id} activity={a} />
          ))}
        </ol>
      )}
      <CommentForm taskId={task.id} />
    </section>
  );
}

function ActivityLine({ activity: a }: { activity: TaskActivity }) {
  const { t, i18n } = useTranslation();
  const names = useMemberNames();
  const { data: queues } = useTaskQueues();
  const topics = useTopicMap();
  const tags = useTaskTagMap();
  const who = a.actor_id ? (names.get(a.actor_id) ?? t("inbox.colleague")) : t("inbox.sender.system");
  const time = new Intl.DateTimeFormat(i18n.language, { dateStyle: "short", timeStyle: "short" }).format(new Date(a.created_at));
  if (a.kind === "comment") {
    return (
      <li className="flex flex-col gap-1 rounded-lg border border-line bg-surface px-3 py-2">
        <span className="text-[12px] text-ink-3">
          <b className="font-medium text-ink-2">{who}</b> · {time}
        </span>
        {a.body && <p className="m-0 text-[13.5px] leading-relaxed break-words whitespace-pre-wrap">{a.body}</p>}
        <TaskFileList files={a.files ?? []} />
      </li>
    );
  }
  const member = (id?: string) => (id ? (names.get(id) ?? t("inbox.colleague")) : t("tasks.unassigned"));
  const queue = (id?: string) => (id ? (queues?.find((q) => q.id === id)?.name ?? t("tasks.queueDeleted")) : t("tasks.noQueue"));
  let text: string;
  switch (a.kind) {
    case "created":
      text = t("tasks.activity.created");
      break;
    case "status":
      text = t("tasks.activity.status", { to: t(`tasks.status.${a.to as Task["status"]}`) });
      break;
    case "priority":
      text = t("tasks.activity.priority", { to: t(`tasks.priority.${a.to as Task["priority"]}`) });
      break;
    case "assignee":
      text = a.to ? t("tasks.activity.assignee", { name: member(a.to) }) : t("tasks.activity.unassigned");
      break;
    case "queue":
      text = t("tasks.activity.queue", { name: queue(a.to) });
      break;
    case "topic":
      text = a.to
        ? t("tasks.activity.topic", { name: topics.get(a.to)?.name ?? t("inbox.topic.deleted") })
        : t("tasks.activity.noTopic");
      break;
    case "edited":
      text = t("tasks.activity.edited");
      break;
    case "linked":
      text = t("tasks.activity.linked");
      break;
    case "unlinked":
      text = t("tasks.activity.unlinked");
      break;
    case "files":
      text = a.files_removed ? t("tasks.activity.filesRemoved") : t("tasks.activity.filesAdded", { count: a.files_added ?? 0 });
      break;
    case "tags": {
      const names = (ids: string[] = []) => ids.map((id) => tags.get(id)?.name ?? t("tasks.tags.deleted")).join(", ");
      const parts = [];
      if (a.tags_added?.length) parts.push(t("tasks.activity.tagsAdded", { names: names(a.tags_added) }));
      if (a.tags_removed?.length) parts.push(t("tasks.activity.tagsRemoved", { names: names(a.tags_removed) }));
      text = parts.join("; ");
      break;
    }
    case "blocked":
      text = t("tasks.activity.blocked", { reason: a.body ?? "" });
      break;
    case "unblocked":
      text = t("tasks.activity.unblocked");
      break;
    case "link_added":
    case "link_removed": {
      const values = { kind: a.link ? t(`tasks.links.kind.${a.link}`) : "", ref: a.link_ref ?? t("tasks.links.hiddenShort") };
      text = t(a.kind === "link_added" ? "tasks.activity.linkAdded" : "tasks.activity.linkRemoved", values);
      break;
    }
    case "moved":
      text = t("tasks.activity.moved", { from: a.from ?? "", to: a.to ?? "" });
      break;
    case "due":
      text = a.to ? t("tasks.activity.due", { date: formatDue(a.to, i18n.language, true) }) : t("tasks.activity.noDue");
      break;
    case "start":
      text = a.to ? t("tasks.activity.start", { date: formatDue(a.to, i18n.language, true) }) : t("tasks.activity.noStart");
      break;
    case "kind":
      text = t(a.to === "epic" ? "tasks.activity.toEpic" : "tasks.activity.toTask");
      break;
    case "epic":
      text = a.to ? t("tasks.activity.epic") : t("tasks.activity.noEpic");
      break;
    case "people": {
      const role = a.role ? t(`tasks.role.${a.role}`) : "";
      const parts = [];
      if (a.people_added?.length) parts.push(t("tasks.activity.peopleAdded", { role, names: a.people_added.map(member).join(", ") }));
      if (a.people_removed?.length) parts.push(t("tasks.activity.peopleRemoved", { role, names: a.people_removed.map(member).join(", ") }));
      text = parts.join("; ");
      break;
    }
    default:
      text = "";
  }
  return (
    <li className="px-1 text-[12.5px] text-ink-3">
      {text} · {who} · {time}
    </li>
  );
}

function CommentForm({ taskId }: { taskId: string }) {
  const { t } = useTranslation();
  const comment = useCommentTask(taskId);
  const files = useFileDrafts();
  const [text, setText] = useState("");
  const id = useId();
  const ready = (text.trim() !== "" || files.ids.length > 0) && !files.uploading;
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!ready) return;
    const sent = files.ids;
    comment.mutate(
      { body: text.trim(), fileIds: sent },
      {
        onSuccess: () => {
          setText("");
          files.drop(sent);
        },
      },
    );
  };
  return (
    <form noValidate onSubmit={submit} className="flex flex-col gap-2">
      <Label htmlFor={id} className="sr-only">
        {t("tasks.comment")}
      </Label>
      <AttachArea drafts={files}>
        <textarea
          id={id}
          value={text}
          rows={3}
          maxLength={4000}
          placeholder={t("tasks.commentPlaceholder")}
          onChange={(e) => setText(e.currentTarget.value)}
          onKeyDown={(e) => {
            if (e.key === "Enter" && (e.metaKey || e.ctrlKey)) submit(e);
          }}
          className={cn(control, "py-2 leading-relaxed")}
        />
      </AttachArea>
      <FormMessage tone="error" message={comment.isError ? describeApiError(t, comment.error).message : null} />
      <Button type="submit" size="sm" className="self-start" disabled={comment.isPending || !ready}>
        {t("tasks.commentSubmit")}
      </Button>
    </form>
  );
}

/**
 * Files of the description: chosen, pasted or dropped files are added at once; a file can be
 * taken out. Files of comments stay with their comments.
 */
function DescriptionFiles({ task }: { task: Task }) {
  const { t } = useTranslation();
  const add = useAddTaskFiles(task.id);
  const remove = useRemoveTaskFile(task.id);
  const files = useFileDrafts();
  const { ids, uploading, drop } = files;
  const { mutate } = add;
  // Ready uploads go to the task once none is still uploading; they leave the list either way, so a
  // refused file is not sent again and again.
  const batch = uploading ? "" : ids.join(",");
  useEffect(() => {
    if (batch === "") return;
    const sent = batch.split(",");
    mutate(sent, { onSettled: () => drop(sent) });
  }, [batch, mutate, drop]);
  const error = add.isError ? add.error : remove.isError ? remove.error : null;
  return (
    <section aria-labelledby="task-files" className="flex flex-col gap-2">
      <h3 id="task-files" className="m-0 text-[13px] font-semibold">
        {t("tasks.files.title")}
      </h3>
      <TaskFileList files={task.files} removing={remove.isPending} onRemove={(f) => remove.mutate(f.id)} />
      <AttachArea drafts={files} />
      <FormMessage tone="error" message={error ? describeApiError(t, error).message : null} />
    </section>
  );
}
