import type { Task, TaskFilter, TaskTimelineFilter } from "@tolkovo/api-client";
import { useCan, useMoveTimelineTask, useTasks, useTaskTimeline } from "@tolkovo/api-client/react";
import { Link, useNavigate } from "@tanstack/react-router";
import { Button, Select, Skeleton, cn } from "@tolkovo/ui";
import { ChevronLeft, ChevronRight, Lock } from "lucide-react";
import { useId, useMemo, useRef, useState, type DragEvent, type KeyboardEvent, type PointerEvent } from "react";
import { useTranslation } from "react-i18next";

import { describeApiError } from "../../lib/api-errors";
import {
  GANTT_GROUPS,
  GANTT_ZOOMS,
  ZOOM,
  barChange,
  dayNumber,
  dayString,
  defaultFrom,
  dropChange,
  ganttRows,
  linkTone,
  localToday,
  shiftBar,
  weekday,
  type Bar,
  type DragMode,
  type GanttRow,
} from "../../lib/tasks/gantt";
import { isClosed, taskRef, taskUpdate, type TasksSearch } from "../../lib/tasks/tasks";
import { useMemberNames } from "../inbox/presence";
import { AssigneeFilter } from "./task-board-parts";
import { dueTone, formatDue } from "./task-due";
import { LayoutSwitch, TaskFilters } from "./task-filters";
import { ProjectSwitch, useCurrentTaskProject } from "./task-project";

/** The height of a row and of the scale above the rows. */
const ROW_H = 32;
const HEAD_H = 44;
/** A month cut by the window edge narrower than this gets no label: it would overlap the next one. */
const MONTH_LABEL_MIN = 56;
/** The type of a task dragged from the list without a due date onto the scale. */
const DRAG_TYPE = "application/x-tolkovo-task";

/** Bars take the colours of the statuses in «Поток» (ADR-0019, K3). */
const STATUS_FILL: Record<Task["status"], string> = {
  open: "var(--color-chart-2)",
  in_progress: "var(--color-chart-1)",
  review: "var(--color-chart-4)",
  verified: "var(--color-chart-5)",
  done: "var(--color-chart-3)",
  canceled: "var(--color-ink-3)",
};

/** The chart's filter of a search: the board's filters but the due date, and the window. */
export function ganttFilter(search: TasksSearch, from: number, to: number, projectId?: string): TaskTimelineFilter {
  const filter: TaskTimelineFilter = { from: dayString(from), to: dayString(to) };
  if (projectId) filter.project = projectId;
  if (search.view === "mine") filter.assignee = "me";
  if (search.view === "unassigned") filter.assignee = "none";
  if (search.queue) filter.queue = search.queue;
  if (search.topic) filter.topic = search.topic;
  if (search.tag) filter.tag = search.tag;
  if (search.blocked) filter.blocked = true;
  if (search.epic) filter.epic = search.epic;
  if (search.q) filter.q = search.q.trim();
  if (search.closed) filter.state = "all";
  return filter;
}

type Drag = { id: string; mode: DragMode; x0: number; delta: number; moved: boolean };

/**
 * «Сроки» of the tasks section (ADR-0024): the tasks with a due date as bars from their start to
 * their due date, grouped by epic, in one list or by assignee, on a scale of days, weeks or months,
 * with the blocks links as arrows. A bar is dragged, or its edge, to change the dates; with the
 * keyboard, the arrows do the same. Tasks without a due date wait below and are dropped on a day.
 */
export default function TaskGanttView({ search, openId }: { search: TasksSearch; openId?: string }) {
  const { t, i18n } = useTranslation();
  const navigate = useNavigate();
  const canEdit = useCan("tasks.edit");
  const names = useMemberNames();
  const projectId = useCurrentTaskProject()?.id;
  const zoom = search.zoom ?? "day";
  const group = search.group ?? "epic";
  const { px, days, step } = ZOOM[zoom];
  const from = search.from ? dayNumber(search.from) : defaultFrom(localToday(), zoom);
  const to = from + days - 1;
  const filter = useMemo(() => ganttFilter(search, from, to, projectId), [search, from, to, projectId]);
  const timeline = useTaskTimeline(filter);
  const move = useMoveTimelineTask(filter);
  const [drag, setDrag] = useState<Drag | null>(null);
  const [error, setError] = useState("");
  const [said, setSaid] = useState("");
  const moved = useRef(false);
  const scale = useRef<HTMLDivElement>(null);

  const data = timeline.data;
  const today = data ? dayNumber(data.today) : localToday();
  const rows = useMemo(
    () =>
      ganttRows(data?.tasks ?? [], group, {
        noEpic: t("tasks.gantt.noEpic"),
        hiddenEpic: t("tasks.epic.hidden"),
        unassigned: t("tasks.gantt.unassigned"),
        member: (id) => names.get(id) ?? t("inbox.colleague"),
      }),
    [data, group, names, t],
  );
  const placed = useMemo(() => {
    const m = new Map<string, { task: Task; bar: Bar; row: number }>();
    rows.forEach((r, row) => {
      if (r.kind === "task") m.set(r.task.id, { task: r.task, bar: r.bar, row });
      else if (r.task && r.span) m.set(r.task.id, { task: r.task, bar: r.span, row });
    });
    return m;
  }, [rows]);

  const day = (n: number) => formatDue(dayString(n), i18n.language);
  const go = (s: Partial<TasksSearch>) => void navigate({ to: ".", search: (cur: TasksSearch) => ({ ...cur, ...s }) });

  const commit = (task: Task, before: Bar, after: Bar) => {
    const change = barChange(task, before, after);
    if (Object.keys(change).length === 0) return;
    setError("");
    const text = t("tasks.gantt.moved", { ref: taskRef(task), start: day(after.start), end: day(after.end) });
    move.mutate(
      { task, body: taskUpdate(task, change) },
      { onSuccess: () => setSaid(text), onError: (err) => setError(describeApiError(t, err).message) },
    );
  };

  const onPointerDown = (e: PointerEvent<HTMLElement>, task: Task, mode: DragMode) => {
    if (!canEdit || e.button !== 0 || move.isPending) return;
    e.stopPropagation();
    e.currentTarget.setPointerCapture(e.pointerId);
    moved.current = false;
    setDrag({ id: task.id, mode, x0: e.clientX, delta: 0, moved: false });
  };
  const onPointerMove = (e: PointerEvent<HTMLElement>) => {
    if (!drag) return;
    const dx = e.clientX - drag.x0;
    const delta = Math.round(dx / px);
    if (delta !== drag.delta || (!drag.moved && Math.abs(dx) > 3)) setDrag({ ...drag, delta, moved: drag.moved || Math.abs(dx) > 3 });
  };
  const onPointerUp = (task: Task, bar: Bar) => {
    if (!drag) return;
    moved.current = drag.moved;
    if (drag.moved && drag.delta !== 0) commit(task, bar, shiftBar(bar, drag.mode, drag.delta));
    setDrag(null);
  };
  const open = (task: Task) => {
    if (moved.current) {
      moved.current = false;
      return;
    }
    void navigate({ to: "/tasks/$taskId", params: { taskId: task.id }, search });
  };
  const onKey = (e: KeyboardEvent<HTMLElement>, task: Task, bar: Bar) => {
    if (e.key === "ArrowUp" || e.key === "ArrowDown") {
      e.preventDefault();
      const bars = [...document.querySelectorAll<HTMLElement>("[data-gantt-bar]")];
      const i = bars.indexOf(e.currentTarget);
      bars[e.key === "ArrowUp" ? i - 1 : i + 1]?.focus();
      return;
    }
    if (e.key !== "ArrowLeft" && e.key !== "ArrowRight") return;
    e.preventDefault();
    if (!canEdit || move.isPending) return;
    const mode: DragMode = e.shiftKey ? "end" : e.altKey ? "start" : "move";
    commit(task, bar, shiftBar(bar, mode, e.key === "ArrowLeft" ? -1 : 1));
  };

  const onDrop = (e: DragEvent<HTMLElement>) => {
    const raw = e.dataTransfer.getData(DRAG_TYPE);
    const rect = scale.current?.getBoundingClientRect();
    if (!raw || !rect) return;
    e.preventDefault();
    const task = JSON.parse(raw) as Task;
    const at = from + Math.floor((e.clientX - rect.left) / px);
    if (!Number.isFinite(at)) return;
    const text = t("tasks.gantt.dropped", { ref: taskRef(task), date: day(at) });
    setError("");
    move.mutate(
      { task, body: taskUpdate(task, dropChange(task, at)) },
      { onSuccess: () => setSaid(text), onError: (err) => setError(describeApiError(t, err).message) },
    );
  };

  const width = days * px;
  const height = rows.length * ROW_H;
  return (
    <section aria-label={t("tasks.gantt.label")} className="flex min-h-0 min-w-0 flex-1 flex-col">
      <header className="flex flex-wrap items-center gap-2 border-b border-line bg-surface px-4 py-2.5 max-nav:px-3">
        <h1 className="m-0 mr-1 font-display text-base font-semibold max-nav:mr-auto">{t("pages.tasks.title")}</h1>
        <ProjectSwitch search={search} />
        <LayoutSwitch search={search} layout="gantt" />
        <div className="contents max-nav:order-last max-nav:flex max-nav:w-full max-nav:gap-2 max-nav:overflow-x-auto">
          <GroupSelect value={group} onChange={(g) => go({ group: g === "epic" ? undefined : g })} />
          <AssigneeFilter search={search} />
          <TaskFilters search={search} compact facetsOnly className="contents *:w-40 *:shrink-0" />
          <label className="flex shrink-0 items-center gap-1.5 text-[13px] text-ink-2">
            <input
              type="checkbox"
              checked={search.closed === true}
              onChange={(e) => go({ closed: e.currentTarget.checked ? true : undefined })}
              className="size-4 accent-teal"
            />
            {t("tasks.gantt.closed")}
          </label>
        </div>
      </header>
      <div className="flex flex-wrap items-center gap-2 border-b border-line bg-surface px-4 py-1.5 max-nav:px-3">
        <div role="group" aria-label={t("tasks.gantt.zoom.label")} className="inline-flex rounded-lg border border-line bg-sunk p-0.5">
          {GANTT_ZOOMS.map((z) => (
            <button
              key={z}
              type="button"
              aria-pressed={zoom === z}
              onClick={() => go({ zoom: z === "day" ? undefined : z, from: undefined })}
              className="h-6.5 rounded-md px-2.5 text-[13px] text-ink-2 hover:text-ink aria-pressed:bg-surface aria-pressed:font-medium aria-pressed:text-ink aria-pressed:shadow-xs"
            >
              {t(`tasks.gantt.zoom.${z}`)}
            </button>
          ))}
        </div>
        <div className="flex items-center gap-1">
          <Button size="sm" aria-label={t("tasks.gantt.earlier")} title={t("tasks.gantt.earlier")} onClick={() => go({ from: dayString(from - step) })}>
            <ChevronLeft aria-hidden="true" className="size-4" />
          </Button>
          <Button size="sm" onClick={() => go({ from: undefined })}>
            {t("tasks.gantt.today")}
          </Button>
          <Button size="sm" aria-label={t("tasks.gantt.later")} title={t("tasks.gantt.later")} onClick={() => go({ from: dayString(from + step) })}>
            <ChevronRight aria-hidden="true" className="size-4" />
          </Button>
        </div>
        <span className="font-mono text-[12.5px] text-ink-2 tabular-nums">
          {formatDue(dayString(from), i18n.language, true)} — {formatDue(dayString(to), i18n.language, true)}
        </span>
        {canEdit && <span className="ml-auto text-[12px] text-ink-3 max-nav:hidden">{t("tasks.gantt.keys")}</span>}
      </div>
      {error && (
        <p role="alert" className="m-0 border-b border-line bg-danger-soft px-4 py-2 text-[13px] text-ink">
          {error}
        </p>
      )}
      {data?.truncated && (
        <p role="status" className="m-0 border-b border-line bg-lamp-soft px-4 py-2 text-[13px] text-ink">
          {t("tasks.gantt.truncated")}
        </p>
      )}
      <p className="sr-only" aria-live="polite">
        {said}
      </p>

      <div className="min-h-0 flex-1 overflow-auto bg-paper [--name-w:260px] max-nav:[--name-w:112px]">
        {timeline.isError ? (
          <p className="m-0 p-4 text-ink-2">{describeApiError(t, timeline.error).message}</p>
        ) : !data ? (
          <div className="flex flex-col gap-2 p-4">
            <Skeleton className="h-8" />
            <Skeleton className="h-8" />
            <Skeleton className="h-8" />
          </div>
        ) : (
          <div className="relative" style={{ width: `calc(var(--name-w) + ${width}px)` }}>
            <Scale from={from} days={days} px={px} zoom={zoom} today={today} scale={scale} />
            <div
              className="relative"
              onDragOver={(e) => {
                if (canEdit && e.dataTransfer.types.includes(DRAG_TYPE)) e.preventDefault();
              }}
              onDrop={onDrop}
              style={{ minHeight: Math.max(height, ROW_H * 4) }}
            >
              <Grid from={from} days={days} px={px} zoom={zoom} today={today} height={Math.max(height, ROW_H * 4)} />
              {rows.length === 0 && (
                <p className="sticky left-0 m-0 w-[min(100vw,480px)] px-4 py-6 text-[13px] text-ink-2">{t("tasks.gantt.empty")}</p>
              )}
              <ul aria-label={t("tasks.gantt.rows")} className="relative m-0 list-none p-0">
                {rows.map((r) => (
                  <Row
                    key={r.key}
                    row={r}
                    from={from}
                    to={to}
                    px={px}
                    search={search}
                    openId={openId}
                    drag={drag}
                    canEdit={canEdit}
                    dayLabel={day}
                    onPointerDown={onPointerDown}
                    onPointerMove={onPointerMove}
                    onPointerUp={onPointerUp}
                    onOpen={open}
                    onKey={onKey}
                  />
                ))}
              </ul>
              <Arrows links={data.links} placed={placed} from={from} px={px} width={width} height={height} drag={drag} />
            </div>
          </div>
        )}
      </div>
      <Undated filter={filter} canEdit={canEdit} search={search} />
    </section>
  );
}

function GroupSelect({ value, onChange }: { value: (typeof GANTT_GROUPS)[number]; onChange: (g: (typeof GANTT_GROUPS)[number]) => void }) {
  const { t } = useTranslation();
  const id = useId();
  return (
    <div className="w-44 min-w-0 shrink-0">
      <label htmlFor={id} className="sr-only">
        {t("tasks.gantt.group.label")}
      </label>
      <Select id={id} value={value} onChange={(e) => onChange(e.currentTarget.value as (typeof GANTT_GROUPS)[number])}>
        {GANTT_GROUPS.map((g) => (
          <option key={g} value={g}>
            {t(`tasks.gantt.group.${g}`)}
          </option>
        ))}
      </Select>
    </div>
  );
}

/** The scale above the rows: months, and days or the Mondays of weeks. */
function Scale({
  from,
  days,
  px,
  zoom,
  today,
  scale,
}: {
  from: number;
  days: number;
  px: number;
  zoom: (typeof GANTT_ZOOMS)[number];
  today: number;
  scale: React.RefObject<HTMLDivElement | null>;
}) {
  const { t, i18n } = useTranslation();
  const months: { start: number; end: number; label: string }[] = [];
  for (let n = from; n < from + days; n++) {
    const d = new Date(n * 86_400_000);
    if (n === from || d.getUTCDate() === 1) {
      const label = new Intl.DateTimeFormat(i18n.language, { month: zoom === "month" ? "short" : "long", year: "numeric", timeZone: "UTC" }).format(d);
      months.push({ start: n, end: n, label });
    }
    const last = months[months.length - 1];
    if (last) last.end = n;
  }
  const ticks: number[] = [];
  for (let n = from; n < from + days; n++) if (zoom === "day" || weekday(n) === 0) ticks.push(n);
  return (
    <div className="sticky top-0 z-20 flex border-b border-line bg-surface" style={{ height: HEAD_H }}>
      <div className="sticky left-0 z-30 flex w-(--name-w) shrink-0 items-end border-r border-line bg-surface px-3 pb-1 text-[12px] text-ink-3">
        {t("tasks.gantt.task")}
      </div>
      <div ref={scale} aria-hidden="true" className="relative shrink-0" style={{ width: days * px }}>
        {months.map((m) => (
          <span
            key={m.start}
            className="absolute top-0 truncate border-l border-line px-1.5 pt-1 text-[11.5px] font-medium text-ink-2 first:border-l-0"
            style={{ left: (m.start - from) * px, width: (m.end - m.start + 1) * px, height: HEAD_H / 2 }}
          >
            {(m.end - m.start + 1) * px >= MONTH_LABEL_MIN ? m.label : null}
          </span>
        ))}
        {ticks.map((n) => (
          <span
            key={n}
            className={cn(
              "absolute bottom-0 font-mono text-[10.5px] text-ink-3 tabular-nums",
              zoom === "day" ? "text-center" : "border-l border-line pl-1",
              zoom === "day" && weekday(n) >= 5 && "text-ink-3/70",
              n === today && "font-semibold text-danger",
            )}
            style={{ left: (n - from) * px, width: zoom === "day" ? px : 7 * px, height: HEAD_H / 2, lineHeight: `${HEAD_H / 2}px` }}
          >
            {zoom === "month" ? "" : new Date(n * 86_400_000).getUTCDate()}
          </span>
        ))}
      </div>
    </div>
  );
}

/** Weekends and the line of today behind the bars. */
function Grid({ from, days, px, zoom, today, height }: { from: number; days: number; px: number; zoom: string; today: number; height: number }) {
  const weekends: number[] = [];
  if (zoom !== "month") for (let n = from; n < from + days; n++) if (weekday(n) === 5) weekends.push(n);
  return (
    <div aria-hidden="true" className="pointer-events-none absolute top-0 left-(--name-w)" style={{ width: days * px, height }}>
      {weekends.map((n) => (
        <div key={n} className="absolute inset-y-0 bg-sunk/70" style={{ left: (n - from) * px, width: 2 * px }} />
      ))}
      {today >= from && today < from + days && (
        <div className="absolute inset-y-0 w-0.5 bg-danger/70" style={{ left: (today - from) * px + px / 2 - 1 }} />
      )}
    </div>
  );
}

type RowProps = {
  row: GanttRow;
  from: number;
  to: number;
  px: number;
  search: TasksSearch;
  openId?: string;
  drag: Drag | null;
  canEdit: boolean;
  dayLabel: (n: number) => string;
  onPointerDown: (e: PointerEvent<HTMLElement>, task: Task, mode: DragMode) => void;
  onPointerMove: (e: PointerEvent<HTMLElement>) => void;
  onPointerUp: (task: Task, bar: Bar) => void;
  onOpen: (task: Task) => void;
  onKey: (e: KeyboardEvent<HTMLElement>, task: Task, bar: Bar) => void;
};

function Row(p: RowProps) {
  const { t } = useTranslation();
  const { row } = p;
  const task = row.kind === "task" ? row.task : row.task;
  const bar = row.kind === "task" ? row.bar : row.span;
  return (
    <li className={cn("flex border-b border-line/60", row.kind === "group" && "bg-surface/60")} style={{ height: ROW_H }}>
      <div
        className={cn(
          "sticky left-0 z-10 flex w-(--name-w) shrink-0 items-center gap-1.5 overflow-hidden border-r border-line bg-surface px-3 text-[13px]",
          row.kind === "task" && row.nested && "pl-6 max-nav:pl-4",
          row.kind === "group" && "font-medium",
        )}
      >
        {task ? (
          <Link
            to="/tasks/$taskId"
            params={{ taskId: task.id }}
            search={p.search}
            aria-current={p.openId === task.id ? "page" : undefined}
            className="flex min-w-0 items-center gap-1.5 text-ink no-underline hover:underline aria-[current=page]:text-teal-ink"
          >
            <span className="shrink-0 font-mono text-[11.5px] text-ink-3">{taskRef(task)}</span>
            <span className={cn("truncate max-nav:hidden", isClosed(task.status) && "text-ink-3 line-through")}>{task.title}</span>
          </Link>
        ) : (
          <span className="truncate text-ink">{row.kind === "group" ? row.label : ""}</span>
        )}
        {row.kind === "group" && <span className="ml-auto shrink-0 rounded-sm bg-sunk px-1.5 font-mono text-[11px] text-ink-3">{row.count}</span>}
      </div>
      <div className="relative shrink-0" style={{ width: (p.to - p.from + 1) * p.px }}>
        {bar && task && <TaskBar {...p} task={task} bar={bar} label={t("tasks.gantt.bar", { ref: taskRef(task), title: task.title })} />}
        {bar && !task && <SpanBar from={p.from} to={p.to} px={p.px} bar={bar} />}
      </div>
    </li>
  );
}

/** The span of a group without a bar of its own: hatched, not dragged. */
function SpanBar({ from, to, px, bar }: { from: number; to: number; px: number; bar: Bar }) {
  const start = Math.max(bar.start, from);
  const end = Math.min(bar.end, to);
  if (end < start) return null;
  return (
    <div
      aria-hidden="true"
      className="absolute top-3 h-2 rounded-full bg-[repeating-linear-gradient(135deg,var(--color-ink-3)_0_3px,transparent_3px_6px)] opacity-60"
      style={{ left: (start - from) * px, width: (end - start + 1) * px }}
    />
  );
}

function TaskBar(p: RowProps & { task: Task; bar: Bar; label: string }) {
  const { t } = useTranslation();
  const { task, from, to, px, drag } = p;
  const bar = drag?.id === task.id ? shiftBar(p.bar, drag.mode, drag.delta) : p.bar;
  const start = Math.max(bar.start, from);
  const end = Math.min(bar.end, to);
  if (end < start) return null;
  const tone = dueTone(task);
  const closed = isClosed(task.status);
  const blocked = task.blocked_reason !== null || task.waiting_on.length > 0;
  const dates = t("tasks.gantt.dates", { start: p.dayLabel(bar.start), end: p.dayLabel(bar.end) });
  const status = t(`tasks.status.${task.status}`);
  return (
    <button
      type="button"
      data-gantt-bar=""
      aria-label={`${p.label}, ${dates}, ${status}`}
      aria-current={p.openId === task.id ? "page" : undefined}
      aria-keyshortcuts={p.canEdit ? "ArrowLeft ArrowRight Shift+ArrowLeft Shift+ArrowRight Alt+ArrowLeft Alt+ArrowRight" : undefined}
      title={`${taskRef(task)} ${task.title}\n${dates}`}
      onPointerDown={(e) => p.onPointerDown(e, task, "move")}
      onPointerMove={p.onPointerMove}
      onPointerUp={() => p.onPointerUp(task, p.bar)}
      onPointerCancel={() => p.onPointerUp(task, p.bar)}
      onClick={() => p.onOpen(task)}
      onKeyDown={(e) => p.onKey(e, task, p.bar)}
      className={cn(
        "group absolute top-1.5 flex h-5 touch-none items-center rounded-md text-left outline-none select-none",
        "focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ring aria-[current=page]:outline-2 aria-[current=page]:outline-teal",
        p.canEdit ? "cursor-grab active:cursor-grabbing" : "cursor-pointer",
        bar.start < from && "rounded-l-none",
        bar.end > to && "rounded-r-none",
        tone === "overdue" && "ring-2 ring-danger",
        tone === "soon" && "ring-2 ring-lamp",
        closed && "opacity-45",
        drag?.id === task.id && drag.moved && "shadow-pop",
      )}
      style={{ left: (start - from) * px, width: Math.max((end - start + 1) * px, 6), background: STATUS_FILL[task.status] }}
    >
      {blocked && (end - start + 1) * px >= 16 && <Lock aria-hidden="true" className="ml-1 size-3 shrink-0 text-paper" />}
      {p.canEdit && !closed && bar.start >= from && (
        <span
          aria-hidden="true"
          onPointerDown={(e) => p.onPointerDown(e, task, "start")}
          className="absolute inset-y-0 left-0 w-1.5 cursor-ew-resize rounded-l-md bg-ink/0 group-hover:bg-ink/25"
        />
      )}
      {p.canEdit && !closed && bar.end <= to && (
        <span
          aria-hidden="true"
          onPointerDown={(e) => p.onPointerDown(e, task, "end")}
          className="absolute inset-y-0 right-0 w-1.5 cursor-ew-resize rounded-r-md bg-ink/0 group-hover:bg-ink/25"
        />
      )}
    </button>
  );
}

const ARROW: Record<"late" | "done" | "ok", string> = {
  late: "var(--color-danger)",
  done: "var(--color-ink-3)",
  ok: "var(--color-ink-2)",
};

/** The blocks links: from the end of the blocker to the start of the task it blocks. */
function Arrows({
  links,
  placed,
  from,
  px,
  width,
  height,
  drag,
}: {
  links: { from: string; to: string }[];
  placed: Map<string, { task: Task; bar: Bar; row: number }>;
  from: number;
  px: number;
  width: number;
  height: number;
  drag: Drag | null;
}) {
  const id = useId();
  if (links.length === 0 || height === 0) return null;
  const at = (taskId: string) => {
    const p = placed.get(taskId);
    if (!p) return undefined;
    const bar = drag?.id === taskId ? shiftBar(p.bar, drag.mode, drag.delta) : p.bar;
    return { ...p, bar };
  };
  const live = new Map([...placed.keys()].flatMap((k) => (at(k) ? [[k, at(k)!] as const] : [])));
  return (
    <svg aria-hidden="true" className="pointer-events-none absolute top-0 left-(--name-w) overflow-visible" width={width} height={height}>
      <defs>
        {(["late", "done", "ok"] as const).map((tone) => (
          <marker key={tone} id={`${id}-${tone}`} viewBox="0 0 6 6" refX="5" refY="3" markerWidth="6" markerHeight="6" orient="auto">
            <path d="M0,0 L6,3 L0,6 z" fill={ARROW[tone]} />
          </marker>
        ))}
      </defs>
      {links.map((l) => {
        const a = live.get(l.from);
        const b = live.get(l.to);
        const tone = linkTone(l, live);
        if (!a || !b || !tone) return null;
        const x1 = (a.bar.end - from + 1) * px;
        const x2 = (b.bar.start - from) * px;
        const y1 = a.row * ROW_H + ROW_H / 2;
        const y2 = b.row * ROW_H + ROW_H / 2;
        const d =
          x2 >= x1 + 12
            ? `M${x1},${y1} H${x1 + 6} V${y2} H${x2}`
            : `M${x1},${y1} h6 V${y2 + (y2 > y1 ? -ROW_H / 2 : ROW_H / 2)} H${x2 - 8} V${y2} H${x2}`;
        return (
          <path
            key={`${l.from}-${l.to}`}
            d={d}
            fill="none"
            stroke={ARROW[tone]}
            strokeWidth={tone === "late" ? 1.75 : 1.25}
            strokeDasharray={tone === "done" ? "3 3" : undefined}
            markerEnd={`url(#${id}-${tone})`}
          />
        );
      })}
    </svg>
  );
}

/** The open tasks without a due date, with the chart's filters: dropped on a day, they get it. */
function Undated({ filter, canEdit, search }: { filter: TaskTimelineFilter; canEdit: boolean; search: TasksSearch }) {
  const { t } = useTranslation();
  const { from: _from, to: _to, state: _state, ...rest } = filter;
  const list: TaskFilter = { ...rest, state: "open", due: "none" };
  const tasks = useTasks(list);
  const items = tasks.data?.pages.flatMap((p) => p.items) ?? [];
  const more = tasks.hasNextPage;
  const [shut, setShut] = useState(false);
  const id = useId();
  return (
    <section aria-labelledby={id} className="max-h-[30%] shrink-0 overflow-y-auto border-t border-line bg-surface px-4 py-2 max-nav:px-3">
      <h2 id={id} className="m-0 flex items-center gap-2 text-[13px] font-semibold">
        <button type="button" aria-expanded={!shut} onClick={() => setShut(!shut)} className="flex items-center gap-1.5 text-ink hover:text-teal-ink">
          <ChevronRight aria-hidden="true" className={cn("size-4 transition-transform", !shut && "rotate-90")} />
          {t("tasks.gantt.undated")}
          <span className="rounded-sm bg-sunk px-1.5 font-mono text-[11px] font-normal text-ink-3">
            {items.length}
            {more ? "+" : ""}
          </span>
        </button>
        {canEdit && items.length > 0 && !shut && <span className="text-[12px] font-normal text-ink-3 max-nav:hidden">{t("tasks.gantt.undatedHint")}</span>}
      </h2>
      {!shut &&
        (items.length === 0 ? (
          tasks.isPending ? null : (
            <p className="m-0 py-1.5 text-[12.5px] text-ink-3">{t("tasks.gantt.undatedEmpty")}</p>
          )
        ) : (
          <ul className="m-0 mt-1.5 flex list-none flex-wrap gap-1.5 p-0">
            {items.map((task) => (
              <li
                key={task.id}
                draggable={canEdit}
                onDragStart={(e) => {
                  e.dataTransfer.setData(DRAG_TYPE, JSON.stringify(task));
                  e.dataTransfer.effectAllowed = "move";
                }}
                className={cn(
                  "flex max-w-72 items-center gap-1.5 rounded-md border border-line bg-paper px-2 py-1 text-[12.5px]",
                  canEdit && "cursor-grab active:cursor-grabbing",
                )}
              >
                <Link
                  to="/tasks/$taskId"
                  params={{ taskId: task.id }}
                  search={search}
                  draggable={false}
                  className="flex min-w-0 items-center gap-1.5 text-ink no-underline hover:underline"
                >
                  <span className="shrink-0 font-mono text-[11px] text-ink-3">{taskRef(task)}</span>
                  <span className="truncate">{task.title}</span>
                </Link>
              </li>
            ))}
          </ul>
        ))}
    </section>
  );
}
