import type { Task } from "@tolkovo/api-client";
import { Label, cn } from "@tolkovo/ui";
import type { TFunction } from "i18next";
import { CalendarClock, X } from "lucide-react";
import { useId } from "react";
import { useTranslation } from "react-i18next";

import { isClosed } from "../../lib/tasks/tasks";

/** How urgent a due date is (ADR-0023): past it, today or tomorrow, later; a closed task is calm. */
export type DueTone = "overdue" | "soon" | "later" | "closed";

export function dueTone(task: Pick<Task, "due_on" | "due_in_days" | "status">): DueTone | null {
  if (!task.due_on) return null;
  if (isClosed(task.status) || task.due_in_days === null) return "closed";
  if (task.due_in_days < 0) return "overdue";
  return task.due_in_days <= 1 ? "soon" : "later";
}

/** A due date as a day, without a time zone shift: 2026-12-15 is the 15th everywhere. */
export function formatDue(day: string, language: string, withYear = false): string {
  const [y, m, d] = day.split("-").map(Number);
  const date = new Date(Date.UTC(y ?? 1970, (m ?? 1) - 1, d ?? 1));
  return new Intl.DateTimeFormat(language, { day: "numeric", month: "short", ...(withYear ? { year: "numeric" } : {}), timeZone: "UTC" }).format(date);
}

/** What the due date says: overdue by N days, today, tomorrow, or the day. */
export function dueText(t: TFunction, task: Pick<Task, "due_on" | "due_in_days" | "status">, language: string): string {
  if (!task.due_on) return "";
  const tone = dueTone(task);
  const days = task.due_in_days ?? 0;
  if (tone === "overdue") return t("tasks.due.overdue", { count: -days });
  if (tone === "soon") return t(days === 0 ? "tasks.due.today" : "tasks.due.tomorrow");
  return t("tasks.due.on", { date: formatDue(task.due_on, language) });
}

const TONE: Record<DueTone, string> = {
  overdue: "bg-danger-soft text-danger",
  soon: "bg-lamp-soft text-lamp-ink",
  later: "bg-sunk text-ink-2",
  closed: "bg-sunk text-ink-3",
};

/** The due date of a card or a row: red when overdue, amber today and tomorrow. */
export function DueChip({ task, className }: { task: Pick<Task, "due_on" | "due_in_days" | "status">; className?: string }) {
  const { t, i18n } = useTranslation();
  const tone = dueTone(task);
  if (!tone || !task.due_on) return null;
  const full = t("tasks.due.title", { date: formatDue(task.due_on, i18n.language, true) });
  return (
    <span
      title={full}
      className={cn("inline-flex shrink-0 items-center gap-1 rounded-sm px-1.5 py-px text-[11px] font-medium whitespace-nowrap", TONE[tone], className)}
    >
      <CalendarClock aria-hidden="true" className="size-3" />
      {dueText(t, task, i18n.language)}
      <span className="sr-only">, {full}</span>
    </span>
  );
}

/** A day of the open task with a clear button; each change is saved at once. */
function DayField({
  label,
  clearLabel,
  value,
  min = "2000-01-01",
  max = "2100-12-31",
  disabled,
  danger,
  onChange,
}: {
  label: string;
  clearLabel: string;
  value: string;
  min?: string;
  max?: string;
  disabled: boolean;
  danger?: boolean;
  onChange: (day: string) => void;
}) {
  const id = useId();
  return (
    <>
      <Label htmlFor={id}>{label}</Label>
      <div className="flex items-center gap-1.5">
        <input
          id={id}
          type="date"
          min={min}
          max={max}
          value={value}
          disabled={disabled}
          onChange={(e) => {
            const v = e.currentTarget.value;
            if (v !== value) onChange(v);
          }}
          className={cn(
            "h-9 w-full min-w-0 rounded-lg border border-input bg-surface px-2.5 text-sm text-ink",
            "focus-visible:border-ring focus-visible:outline-2 focus-visible:outline-offset-1 focus-visible:outline-ring disabled:opacity-55",
            danger && "border-danger text-danger",
          )}
        />
        {value && (
          <button
            type="button"
            disabled={disabled}
            aria-label={clearLabel}
            title={clearLabel}
            onClick={() => onChange("")}
            className="grid size-9 shrink-0 place-items-center rounded-lg text-ink-3 hover:bg-hover hover:text-ink"
          >
            <X aria-hidden="true" className="size-4" />
          </button>
        )}
      </div>
    </>
  );
}

/** The due date of the open task: a day picker and a clear button, never before the start. */
export function DueField({ task, disabled, onChange }: { task: Task; disabled: boolean; onChange: (due: string) => void }) {
  const { t } = useTranslation();
  return (
    <div className="flex flex-col gap-1.5">
      <DayField
        label={t("tasks.fields.due")}
        clearLabel={t("tasks.due.clear")}
        value={task.due_on ?? ""}
        min={task.start_on ?? undefined}
        disabled={disabled}
        danger={dueTone(task) === "overdue"}
        onChange={onChange}
      />
      {task.due_on && !isClosed(task.status) && <DueChip task={task} className="self-start" />}
    </div>
  );
}

/** The start of the open task (ADR-0024): where its bar on the Gantt chart begins, never after the due date. */
export function StartField({ task, disabled, onChange }: { task: Task; disabled: boolean; onChange: (start: string) => void }) {
  const { t } = useTranslation();
  return (
    <div className="flex flex-col gap-1.5">
      <DayField
        label={t("tasks.fields.start")}
        clearLabel={t("tasks.start.clear")}
        value={task.start_on ?? ""}
        max={task.due_on ?? undefined}
        disabled={disabled}
        onChange={onChange}
      />
    </div>
  );
}
