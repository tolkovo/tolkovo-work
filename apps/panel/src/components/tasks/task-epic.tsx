import type { Task, TaskUpdate } from "@tolkovo/api-client";
import { useCreateTask, useTasks } from "@tolkovo/api-client/react";
import { Link } from "@tanstack/react-router";
import { Button, Label, Select, Skeleton, cn } from "@tolkovo/ui";
import { Layers } from "lucide-react";
import { useId, useState, type FormEvent } from "react";
import { useTranslation } from "react-i18next";

import { describeApiError } from "../../lib/api-errors";
import { isClosed, taskRef, type TasksSearch } from "../../lib/tasks/tasks";
import { FormMessage } from "../form/fields";
import { TaskStatusBadge, control } from "./task-bits";
import { DueChip } from "./task-due";

type Patch = Partial<Omit<TaskUpdate, "version">>;

/** The open epics of a project, to put a task in one (ADR-0023). */
export function useProjectEpics(projectId: string | undefined) {
  const list = useTasks({ ...(projectId ? { project: projectId } : {}), kind: "epic", state: "open" }, { enabled: projectId !== undefined });
  return list.data?.pages.flatMap((p) => p.items) ?? [];
}

/** The epic a subtask is in, as a plate; a hidden epic shows no name. */
export function EpicChip({ task, search, className }: { task: Pick<Task, "epic">; search?: TasksSearch; className?: string }) {
  const { t } = useTranslation();
  if (!task.epic) return null;
  const name = task.epic.ref ? `${task.epic.ref} ${task.epic.title ?? ""}`.trim() : t("tasks.epic.hidden");
  const plate = cn(
    "inline-flex max-w-[220px] min-w-0 items-center gap-1 rounded-sm bg-teal-soft px-1.5 py-px text-[11px] font-medium whitespace-nowrap text-teal",
    className,
  );
  const body = (
    <>
      <Layers aria-hidden="true" className="size-3 shrink-0" />
      <span className="truncate">{name}</span>
      <span className="sr-only">{t("tasks.epic.of")}</span>
    </>
  );
  if (!search || !task.epic.ref) {
    return (
      <span title={t("tasks.epic.title", { name })} className={plate}>
        {body}
      </span>
    );
  }
  return (
    <Link to="/tasks/$taskId" params={{ taskId: task.epic.id }} search={search} title={t("tasks.epic.title", { name })} className={cn(plate, "relative z-10 no-underline")}>
      {body}
    </Link>
  );
}

/** «Epic» plate and «closed X of Y» of an epic in lists and cards. */
export function EpicBadge({ task }: { task: Pick<Task, "kind" | "epic_progress"> }) {
  const { t } = useTranslation();
  if (task.kind !== "epic") return null;
  const p = task.epic_progress ?? { total: 0, closed: 0 };
  return (
    <span className="inline-flex shrink-0 items-center gap-1 rounded-sm bg-teal-soft px-1.5 py-px text-[11px] font-medium whitespace-nowrap text-teal">
      <Layers aria-hidden="true" className="size-3" />
      {t("tasks.epic.label")}
      {p.total > 0 && <span className="font-mono tabular-nums">· {t("tasks.epic.progressShort", { closed: p.closed, total: p.total })}</span>}
    </span>
  );
}

/** A bar of the closed share of an epic's tasks. */
export function EpicProgressBar({ closed, total }: { closed: number; total: number }) {
  const { t } = useTranslation();
  const share = total > 0 ? Math.round((closed / total) * 100) : 0;
  return (
    <div className="flex flex-col gap-1">
      <div
        role="progressbar"
        aria-valuemin={0}
        aria-valuemax={total}
        aria-valuenow={closed}
        aria-label={t("tasks.epic.progress", { closed, total })}
        className="h-1.5 overflow-hidden rounded-full bg-sunk"
      >
        <div className="h-full rounded-full bg-teal" style={{ width: `${share}%` }} />
      </div>
      <span className="text-[12px] text-ink-2">{t("tasks.epic.progress", { closed, total })}</span>
    </div>
  );
}

/**
 * Kind and epic of the open task: an epic becomes a task only without tasks in it (the server
 * says so too), a task goes into an open epic of its project or out of it.
 */
export function EpicFields({ task, disabled, onChange }: { task: Task; disabled: boolean; onChange: (patch: Patch) => void }) {
  const { t } = useTranslation();
  const ids = { kind: useId(), epic: useId() };
  const epics = useProjectEpics(task.project_id).filter((e) => e.id !== task.id);
  const holds = (task.epic_progress?.total ?? 0) > 0;
  return (
    <>
      <div className="flex flex-col gap-1.5">
        <Label htmlFor={ids.kind}>{t("tasks.fields.kind")}</Label>
        <Select
          id={ids.kind}
          value={task.kind}
          disabled={disabled || holds}
          title={holds ? t("tasks.epic.keepsKind") : undefined}
          // An epic is in no epic: a task that becomes one leaves its epic.
          onChange={(e) => onChange(e.currentTarget.value === "epic" ? { kind: "epic", epic_id: "" } : { kind: "task" })}
        >
          <option value="task">{t("tasks.kind.task")}</option>
          <option value="epic">{t("tasks.kind.epic")}</option>
        </Select>
        {holds && <span className="text-[12px] text-ink-3">{t("tasks.epic.keepsKind")}</span>}
      </div>
      {task.kind === "task" && (
        <div className="flex flex-col gap-1.5">
          <Label htmlFor={ids.epic}>{t("tasks.fields.epic")}</Label>
          <Select id={ids.epic} value={task.epic?.id ?? ""} disabled={disabled} onChange={(e) => onChange({ epic_id: e.currentTarget.value })}>
            <option value="">{t("tasks.epic.none")}</option>
            {epics.map((e) => (
              <option key={e.id} value={e.id}>
                {taskRef(e)} · {e.title}
              </option>
            ))}
            {task.epic && !epics.some((e) => e.id === task.epic?.id) && (
              <option value={task.epic.id}>{task.epic.ref ? `${task.epic.ref} · ${task.epic.title ?? ""}` : t("tasks.epic.hidden")}</option>
            )}
          </Select>
        </div>
      )}
    </>
  );
}

/**
 * The tasks of an epic (ADR-0023): progress, the list, a quick add; when all are closed and the
 * epic is not, the panel suggests closing it. The epic's status stays the member's to set.
 */
export function Subtasks({ task, search, disabled, onChange }: { task: Task; search: TasksSearch; disabled: boolean; onChange: (patch: Patch) => void }) {
  const { t } = useTranslation();
  const list = useTasks({ epic: task.id });
  const items = list.data?.pages.flatMap((p) => p.items) ?? [];
  const progress = task.epic_progress ?? { total: 0, closed: 0 };
  const allClosed = progress.total > 0 && progress.closed === progress.total;
  return (
    <section aria-labelledby="task-subtasks" className="flex flex-col gap-2">
      <h3 id="task-subtasks" className="m-0 text-[13px] font-semibold">
        {t("tasks.epic.subtasks")}
      </h3>
      {progress.total > 0 && <EpicProgressBar closed={progress.closed} total={progress.total} />}
      {allClosed && !isClosed(task.status) && (
        <div role="status" className="flex flex-wrap items-center gap-2 rounded-lg border border-teal/40 bg-teal-soft px-3 py-2 text-[13px]">
          <span className="mr-auto">{t("tasks.epic.allClosed")}</span>
          <Button size="sm" variant="primary" disabled={disabled} onClick={() => onChange({ status: "done" })}>
            {t("tasks.epic.close")}
          </Button>
        </div>
      )}
      {list.isPending ? (
        <Skeleton className="h-10" />
      ) : list.isError ? (
        <p role="alert" className="m-0 text-[13px] text-ink-2">
          {describeApiError(t, list.error).message}
        </p>
      ) : items.length === 0 ? (
        <p className="m-0 text-[13px] text-ink-3">{t("tasks.epic.empty")}</p>
      ) : (
        <ul className="m-0 flex list-none flex-col gap-1 p-0">
          {items.map((x) => (
            <li key={x.id}>
              <Link
                to="/tasks/$taskId"
                params={{ taskId: x.id }}
                search={search}
                className="flex min-w-0 items-center gap-2 rounded-lg border border-line bg-surface px-3 py-1.5 text-[13px] text-ink no-underline hover:bg-hover"
              >
                <span className="shrink-0 font-mono text-[12px] text-ink-3 tabular-nums">{taskRef(x)}</span>
                <span className={cn("mr-auto min-w-0 truncate", isClosed(x.status) && "text-ink-3 line-through")}>{x.title}</span>
                <DueChip task={x} />
                <TaskStatusBadge status={x.status} />
              </Link>
            </li>
          ))}
        </ul>
      )}
      {list.hasNextPage && (
        <Button variant="ghost" size="sm" className="self-start" disabled={list.isFetchingNextPage} onClick={() => void list.fetchNextPage()}>
          {t("inbox.loadMore")}
        </Button>
      )}
      {!isClosed(task.status) && <AddSubtask epic={task} />}
    </section>
  );
}

/** A task by its title straight into the epic, in the epic's project. */
function AddSubtask({ epic }: { epic: Task }) {
  const { t } = useTranslation();
  const create = useCreateTask();
  const [title, setTitle] = useState("");
  const id = useId();
  const submit = (e: FormEvent) => {
    e.preventDefault();
    const clean = title.trim();
    if (!clean) return;
    create.mutate({ title: clean, project_id: epic.project_id, epic_id: epic.id, queue_id: null, assignee_id: null }, { onSuccess: () => setTitle("") });
  };
  return (
    <form noValidate onSubmit={submit} className="flex flex-col gap-1.5">
      <Label htmlFor={id} className="sr-only">
        {t("tasks.epic.addLabel")}
      </Label>
      <div className="flex gap-2">
        <input
          id={id}
          value={title}
          maxLength={256}
          placeholder={t("tasks.epic.addPlaceholder")}
          onChange={(e) => setTitle(e.currentTarget.value.replace(/[\r\n]+/g, " "))}
          className={cn(control, "h-8")}
        />
        <Button type="submit" size="sm" disabled={create.isPending || !title.trim()}>
          {t("tasks.epic.add")}
        </Button>
      </div>
      <FormMessage tone="error" message={create.isError ? describeApiError(t, create.error).message : null} />
    </form>
  );
}
