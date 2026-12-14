import type { Task, TaskDue, TaskFilter, TaskPriority, TaskStatus, TaskUpdate } from "@tolkovo/api-client";

import { GANTT_GROUPS, GANTT_ZOOMS, type GanttGroup, type GanttZoom } from "./gantt";

/** The tasks section (ADR-0015, docs/04 §3.6): views of the list, kept in the URL. */

export const TASK_VIEWS = ["mine", "open", "unassigned", "closed", "all"] as const;
export type TaskView = (typeof TASK_VIEWS)[number];

export const TASK_STATUSES: readonly TaskStatus[] = ["open", "in_progress", "review", "verified", "done", "canceled"];
export const TASK_PRIORITIES: readonly TaskPriority[] = ["urgent", "high", "normal", "low"];

/** The section as a list with the open task beside it, as the board, its flow metrics (ADR-0019) or the Gantt chart (ADR-0024). */
export const TASK_LAYOUTS = ["list", "board", "gantt", "flow"] as const;
export type TaskLayout = (typeof TASK_LAYOUTS)[number];

/** Swimlanes of the board (ADR-0019, K2): cards grouped by who, which queue or how urgent. */
export const TASK_LANES = ["assignee", "queue", "priority"] as const;
export type TaskLanes = (typeof TASK_LANES)[number];

export type TasksSearch = {
  /** The key of the project shown (ADR-0022); absent: every project the member sees. */
  project?: string;
  layout?: TaskLayout;
  lanes?: TaskLanes;
  /** Only the blocked tasks. */
  blocked?: true;
  view?: TaskView;
  /** A queue id or `none`. */
  queue?: string;
  /** A topic id or `none`. */
  topic?: string;
  /** A tag id of tasks. */
  tag?: string;
  /** An epic id or `none` (ADR-0023). */
  epic?: string;
  /** Overdue, due soon or without a due date (ADR-0023). */
  due?: TaskDue;
  q?: string;
  /** Days back the flow metrics reach. */
  days?: FlowDays;
  /** On the board, the open task takes the whole page instead of the side panel. */
  full?: true;
  /** The Gantt chart (ADR-0024): rows by epic (by default), in one list or by assignee. */
  group?: GanttGroup;
  /** The scale of the chart: days (by default), weeks or months. */
  zoom?: GanttZoom;
  /** The first day of the chart's window, `YYYY-MM-DD`; absent: around today. */
  from?: string;
  /** The chart shows closed tasks too. */
  closed?: true;
};

/** The search for links that lead away from the open task: `full` belongs to that task only. */
export function withoutFull({ full: _full, ...rest }: TasksSearch): TasksSearch {
  return rest;
}

export const TASK_DUE_FILTERS: readonly TaskDue[] = ["overdue", "soon", "none"];

/** Periods of the flow metrics (ADR-0019, K3). */
export const FLOW_DAYS = [30, 90] as const;
export type FlowDays = (typeof FLOW_DAYS)[number];

/** Keeps only known values from the URL: a hand-edited link never breaks the page. */
export function validateTasksSearch(search: Record<string, unknown>): TasksSearch {
  const out: TasksSearch = {};
  if (typeof search.project === "string" && /^[A-Za-z]{2,6}$/.test(search.project)) out.project = search.project.toUpperCase();
  if (typeof search.layout === "string" && (TASK_LAYOUTS as readonly string[]).includes(search.layout)) out.layout = search.layout as TaskLayout;
  if (typeof search.lanes === "string" && (TASK_LANES as readonly string[]).includes(search.lanes)) out.lanes = search.lanes as TaskLanes;
  if (search.blocked === true || search.blocked === "true") out.blocked = true;
  if (search.full === true || search.full === "true") out.full = true;
  if (typeof search.view === "string" && (TASK_VIEWS as readonly string[]).includes(search.view)) out.view = search.view as TaskView;
  if (typeof search.queue === "string" && /^(none|[0-9a-f-]{36})$/.test(search.queue)) out.queue = search.queue;
  if (typeof search.topic === "string" && /^(none|[0-9a-f-]{36})$/.test(search.topic)) out.topic = search.topic;
  if (typeof search.tag === "string" && /^[0-9a-f-]{36}$/.test(search.tag)) out.tag = search.tag;
  if (typeof search.epic === "string" && /^(none|[0-9a-f-]{36})$/.test(search.epic)) out.epic = search.epic;
  if (typeof search.due === "string" && (TASK_DUE_FILTERS as readonly string[]).includes(search.due)) out.due = search.due as TaskDue;
  if (typeof search.q === "string" && search.q.trim() !== "") out.q = search.q.slice(0, 100);
  if (typeof search.group === "string" && (GANTT_GROUPS as readonly string[]).includes(search.group)) out.group = search.group as GanttGroup;
  if (typeof search.zoom === "string" && (GANTT_ZOOMS as readonly string[]).includes(search.zoom)) out.zoom = search.zoom as GanttZoom;
  if (typeof search.from === "string" && /^(19|20|21)\d\d-(0[1-9]|1[0-2])-(0[1-9]|[12]\d|3[01])$/.test(search.from)) out.from = search.from;
  if (search.closed === true || search.closed === "true") out.closed = true;
  const days = Number(search.days);
  if ((FLOW_DAYS as readonly number[]).includes(days)) out.days = days as FlowDays;
  return out;
}

/** The API filter of a view, in the project shown (`projectId`) or in all of them. */
export function taskFilter({ view = "mine", queue, topic, tag, blocked, epic, due, q }: TasksSearch, projectId?: string): TaskFilter {
  const filter: TaskFilter = projectId ? { project: projectId } : {};
  switch (view) {
    case "mine":
      filter.state = "open";
      filter.assignee = "me";
      break;
    case "open":
      filter.state = "open";
      break;
    case "unassigned":
      filter.state = "open";
      filter.assignee = "none";
      break;
    case "closed":
      filter.state = "closed";
      break;
    case "all":
      break;
  }
  if (queue) filter.queue = queue;
  if (topic) filter.topic = topic;
  if (tag) filter.tag = tag;
  if (blocked) filter.blocked = true;
  if (epic) filter.epic = epic;
  if (due) filter.due = due;
  if (q) filter.q = q.trim();
  return filter;
}

/** How people name a task: KEY-N of its project (ADR-0022); a feed line older than projects has only #N. */
export function taskRef(task: { ref?: string | undefined; number: number }): string {
  return task.ref || `#${task.number}`;
}

export function isClosed(status: TaskStatus): boolean {
  return status === "done" || status === "canceled";
}

/**
 * The step the panel suggests after a status: to review on the dev server, verified, then done
 * in production. Only a hint: any status can be picked.
 */
export const NEXT_STATUS: Partial<Record<TaskStatus, TaskStatus>> = { in_progress: "review", review: "verified", verified: "done" };

/** The body of PUT /tasks/{id}: the task as read, with the change applied. */
export function taskUpdate(task: Task, change: Partial<Omit<TaskUpdate, "version">> = {}): TaskUpdate {
  return {
    version: task.version,
    title: task.title,
    body: task.body,
    status: task.status,
    priority: task.priority,
    queue_id: task.queue_id,
    topic_id: task.topic_id,
    assignee_id: task.assignee_id,
    ...change,
  };
}
