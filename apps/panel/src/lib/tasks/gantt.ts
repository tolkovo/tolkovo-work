import type { Task, TaskTimelineLink } from "@tolkovo/api-client";

import { isClosed } from "./tasks";

/**
 * The Gantt chart of tasks (ADR-0024): bars from the start, or the day the task was created, to
 * its due date, on a scale of days. Days are counted as whole days since 1970-01-01 in UTC, so a
 * date `YYYY-MM-DD` is the same day everywhere.
 */

export const GANTT_GROUPS = ["epic", "none", "assignee"] as const;
export type GanttGroup = (typeof GANTT_GROUPS)[number];

export const GANTT_ZOOMS = ["day", "week", "month"] as const;
export type GanttZoom = (typeof GANTT_ZOOMS)[number];

/** Pixels a day takes, how many days the window shows and how far ‹ and › move it. */
export const ZOOM: Record<GanttZoom, { px: number; days: number; step: number }> = {
  day: { px: 32, days: 42, step: 14 },
  week: { px: 12, days: 112, step: 28 },
  month: { px: 4, days: 365, step: 91 },
};

const DAY_MS = 86_400_000;

/** Days since 1970-01-01 of a date `YYYY-MM-DD`. */
export function dayNumber(day: string): number {
  const [y, m, d] = day.split("-").map(Number);
  return Math.round(Date.UTC(y ?? 1970, (m ?? 1) - 1, d ?? 1) / DAY_MS);
}

/** The date `YYYY-MM-DD` of a day number. */
export function dayString(n: number): string {
  return new Date(n * DAY_MS).toISOString().slice(0, 10);
}

/** 0 for Monday … 6 for Sunday. */
export function weekday(n: number): number {
  return (new Date(n * DAY_MS).getUTCDay() + 6) % 7;
}

/** The day a local date falls on, as the user's calendar shows it. */
export function localToday(now: Date = new Date()): number {
  return Math.round(Date.UTC(now.getFullYear(), now.getMonth(), now.getDate()) / DAY_MS);
}

/**
 * The first day of the default window: a week or two of the past in view, starting on a Monday;
 * on the scale of months, the first of the month a month back.
 */
export function defaultFrom(today: number, zoom: GanttZoom): number {
  if (zoom === "month") {
    const d = new Date((today - 30) * DAY_MS);
    return Math.round(Date.UTC(d.getUTCFullYear(), d.getUTCMonth(), 1) / DAY_MS);
  }
  const back = zoom === "day" ? today - 7 : today - 14;
  return back - weekday(back);
}

/** A bar: the first and the last day, both included. */
export type Bar = { start: number; end: number };

/**
 * The bar of a task with a due date: from its start, or the day it was created (UTC, as the
 * server filters), to the due date. A task created after its due date gets a one-day bar.
 */
export function barOf(task: Pick<Task, "start_on" | "due_on" | "created_at">): Bar | null {
  if (!task.due_on) return null;
  const end = dayNumber(task.due_on);
  const start = task.start_on ? dayNumber(task.start_on) : dayNumber(task.created_at.slice(0, 10));
  return { start: Math.min(start, end), end };
}

/** A row of the chart: a group's header, with the span of its tasks, or one task. */
export type GanttRow =
  | { kind: "group"; key: string; label: string; count: number; task?: Task; span?: Bar }
  | { kind: "task"; key: string; task: Task; bar: Bar; nested: boolean };

function byBar(a: { task: Task; bar: Bar }, b: { task: Task; bar: Bar }): number {
  return a.bar.start - b.bar.start || a.bar.end - b.bar.end || a.task.number - b.task.number;
}

function spanOf(bars: Bar[]): Bar | undefined {
  if (bars.length === 0) return undefined;
  return { start: Math.min(...bars.map((b) => b.start)), end: Math.max(...bars.map((b) => b.end)) };
}

export type GroupLabels = {
  /** The header of the tasks out of epics. */
  noEpic: string;
  /** The header of an epic the viewer does not see. */
  hiddenEpic: string;
  /** The header of the tasks without an assignee. */
  unassigned: string;
  /** The name of a member, or a stand-in. */
  member: (id: string) => string;
};

/**
 * The rows of the chart in a grouping:
 * - `epic`: each epic as a header with its own bar, or the span of its tasks when it has no
 *   dates on the chart, its tasks under it; the tasks out of epics last, under their header;
 * - `none`: the tasks and epics by the start of their bars;
 * - `assignee`: a header for each assignee by name, the unassigned last.
 */
export function ganttRows(tasks: Task[], group: GanttGroup, labels: GroupLabels): GanttRow[] {
  const items = tasks.flatMap((task) => {
    const bar = barOf(task);
    return bar ? [{ task, bar }] : [];
  });
  items.sort(byBar);
  if (group === "none") return items.map(({ task, bar }) => ({ kind: "task", key: task.id, task, bar, nested: false }));

  if (group === "assignee") {
    const groups = new Map<string, typeof items>();
    for (const it of items) {
      const k = it.task.assignee_id ?? "";
      groups.set(k, [...(groups.get(k) ?? []), it]);
    }
    const keys = [...groups.keys()].filter((k) => k !== "").sort((a, b) => labels.member(a).localeCompare(labels.member(b)));
    if (groups.has("")) keys.push("");
    return keys.flatMap((k) => {
      const list = groups.get(k) ?? [];
      const head: GanttRow = {
        kind: "group",
        key: `a:${k}`,
        label: k ? labels.member(k) : labels.unassigned,
        count: list.length,
        span: spanOf(list.map((x) => x.bar)),
      };
      return [head, ...list.map(({ task, bar }): GanttRow => ({ kind: "task", key: task.id, task, bar, nested: true }))];
    });
  }

  // By epic: the epics on the chart with their own bars, and those known only from their tasks.
  const epics = new Map<string, { task?: Task; bar?: Bar; label: string; tasks: typeof items }>();
  const loose: typeof items = [];
  for (const it of items) {
    if (it.task.kind === "epic") {
      const e = epics.get(it.task.id);
      const label = `${it.task.ref} ${it.task.title}`;
      epics.set(it.task.id, { tasks: e?.tasks ?? [], task: it.task, bar: it.bar, label });
    }
  }
  for (const it of items) {
    if (it.task.kind === "epic") continue;
    const ref = it.task.epic;
    if (!ref) {
      loose.push(it);
      continue;
    }
    const e = epics.get(ref.id) ?? { tasks: [], label: ref.ref && ref.title ? `${ref.ref} ${ref.title}` : labels.hiddenEpic };
    e.tasks.push(it);
    epics.set(ref.id, e);
  }
  const heads = [...epics.entries()].map(([id, e]) => ({ id, ...e, span: e.bar ?? spanOf(e.tasks.map((x) => x.bar)) }));
  heads.sort((a, b) => (a.span?.start ?? 0) - (b.span?.start ?? 0) || a.label.localeCompare(b.label));
  const rows: GanttRow[] = [];
  for (const h of heads) {
    rows.push({ kind: "group", key: `e:${h.id}`, label: h.label, count: h.tasks.length, task: h.task, span: h.span });
    for (const { task, bar } of h.tasks) rows.push({ kind: "task", key: task.id, task, bar, nested: true });
  }
  if (loose.length > 0) {
    if (rows.length > 0) rows.push({ kind: "group", key: "e:none", label: labels.noEpic, count: loose.length });
    for (const { task, bar } of loose) rows.push({ kind: "task", key: task.id, task, bar, nested: heads.length > 0 });
  }
  return rows;
}

/** What a drag or a key changes: the whole bar, its start or its due date. */
export type DragMode = "move" | "start" | "end";

/**
 * The bar after a change of `delta` days: moving shifts both ends; an edge never passes the
 * other one, so the start stays on or before the due date.
 */
export function shiftBar(bar: Bar, mode: DragMode, delta: number): Bar {
  if (mode === "move") return { start: bar.start + delta, end: bar.end + delta };
  if (mode === "start") return { start: Math.min(bar.start + delta, bar.end), end: bar.end };
  return { start: bar.start, end: Math.max(bar.end + delta, bar.start) };
}

/**
 * The fields of PUT /tasks/{id} for a new bar: the due date always; the start when it was set
 * before or when it moved, so a bar that started at its creation day keeps doing so when only
 * its due date changes.
 */
export function barChange(task: Pick<Task, "start_on">, before: Bar, after: Bar): { start_on?: string; due_on?: string } {
  const change: { start_on?: string; due_on?: string } = {};
  if (after.end !== before.end) change.due_on = dayString(after.end);
  if (after.start !== before.start || (task.start_on && dayNumber(task.start_on) !== after.start)) change.start_on = dayString(after.start);
  return change;
}

/**
 * The due date of a task dropped on day `day` from the list without one: that day; a start
 * after it is taken off.
 */
export function dropChange(task: Pick<Task, "start_on">, day: number): { start_on?: string; due_on: string } {
  const change: { start_on?: string; due_on: string } = { due_on: dayString(day) };
  if (task.start_on && dayNumber(task.start_on) > day) change.start_on = "";
  return change;
}

/**
 * How an arrow of a blocks link looks: `late` when the blocked task starts on or before the day
 * the open blocker is due, `done` when the blocker is closed, `ok` otherwise.
 */
export function linkTone(link: TaskTimelineLink, tasks: Map<string, { task: Task; bar: Bar }>): "late" | "done" | "ok" | null {
  const from = tasks.get(link.from);
  const to = tasks.get(link.to);
  if (!from || !to) return null;
  if (isClosed(from.task.status)) return "done";
  return to.bar.start <= from.bar.end ? "late" : "ok";
}
