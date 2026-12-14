import type { Task } from "@tolkovo/api-client";
import { describe, expect, it } from "vitest";

import { barChange, barOf, dayNumber, dayString, defaultFrom, dropChange, ganttRows, linkTone, shiftBar, weekday } from "./gantt";

function task(id: string, over: Partial<Task> = {}): Task {
  return {
    id,
    project_id: "p1",
    project_key: "TSK",
    number: Number(id.replace(/\D/g, "")) || 1,
    ref: `TSK-${id.replace(/\D/g, "") || 1}`,
    queue_id: null,
    topic_id: null,
    title: `Задача ${id}`,
    body: "",
    status: "open",
    priority: "normal",
    assignee_id: null,
    created_by: "u1",
    created_at: "2026-12-01T10:00:00Z",
    updated_at: "2026-12-01T10:00:00Z",
    closed_at: null,
    status_changed_at: "2026-12-01T10:00:00Z",
    blocked_reason: null,
    waiting_on: [],
    version: 1,
    conversation_ids: [],
    conversation_count: 0,
    files: [],
    tag_ids: [],
    due_on: null,
    due_in_days: null,
    start_on: null,
    kind: "task",
    epic: null,
    epic_progress: null, people: { reporter: [], assignee: [], tester: [], responsible: [] }, turn: [],
    ...over,
  };
}

const labels = { noEpic: "Вне эпиков", hiddenEpic: "Эпик скрыт", unassigned: "Без исполнителя", member: (id: string) => ({ u1: "Яна", u2: "Антон" })[id] ?? id };

describe("days", () => {
  it("counts whole days in UTC both ways", () => {
    expect(dayString(dayNumber("2026-12-14"))).toBe("2026-12-14");
    expect(dayNumber("2026-12-15") - dayNumber("2026-12-14")).toBe(1);
    expect(dayNumber("2027-01-01") - dayNumber("2026-12-31")).toBe(1);
    expect(weekday(dayNumber("2026-12-14"))).toBe(0); // a Monday
    expect(weekday(dayNumber("2026-12-20"))).toBe(6);
  });

  it("starts the window on a Monday in the past, or on the first of a month", () => {
    const today = dayNumber("2026-12-17"); // Thursday
    expect(dayString(defaultFrom(today, "day"))).toBe("2026-12-07");
    expect(dayString(defaultFrom(today, "week"))).toBe("2026-11-30");
    expect(dayString(defaultFrom(today, "month"))).toBe("2026-11-01");
  });
});

describe("bars", () => {
  it("runs from the start, or the day of creation, to the due date", () => {
    expect(barOf(task("t1"))).toBeNull();
    expect(barOf(task("t1", { due_on: "2026-12-10" }))).toEqual({ start: dayNumber("2026-12-01"), end: dayNumber("2026-12-10") });
    expect(barOf(task("t1", { start_on: "2026-12-05", due_on: "2026-12-10" }))?.start).toBe(dayNumber("2026-12-05"));
    // Created after its due date: one day.
    expect(barOf(task("t1", { due_on: "2026-11-20" }))).toEqual({ start: dayNumber("2026-11-20"), end: dayNumber("2026-11-20") });
  });

  it("moves, or moves one edge without passing the other", () => {
    const bar = { start: 10, end: 14 };
    expect(shiftBar(bar, "move", -3)).toEqual({ start: 7, end: 11 });
    expect(shiftBar(bar, "start", 2)).toEqual({ start: 12, end: 14 });
    expect(shiftBar(bar, "start", 9)).toEqual({ start: 14, end: 14 });
    expect(shiftBar(bar, "end", -9)).toEqual({ start: 10, end: 10 });
  });

  it("sends the due date, and the start only when it is set or moved", () => {
    const fresh = task("t1", { due_on: "2026-12-10" });
    const bar = barOf(fresh)!;
    expect(barChange(fresh, bar, shiftBar(bar, "end", 2))).toEqual({ due_on: "2026-12-12" });
    expect(barChange(fresh, bar, shiftBar(bar, "move", 1))).toEqual({ start_on: "2026-12-02", due_on: "2026-12-11" });
    expect(barChange(fresh, bar, bar)).toEqual({});
    const started = task("t2", { start_on: "2026-12-05", due_on: "2026-12-10" });
    expect(barChange(started, barOf(started)!, shiftBar(barOf(started)!, "start", -1))).toEqual({ start_on: "2026-12-04" });
  });

  it("drops a task on a day: that day is due, a later start goes", () => {
    expect(dropChange(task("t1"), dayNumber("2026-12-20"))).toEqual({ due_on: "2026-12-20" });
    expect(dropChange(task("t1", { start_on: "2026-12-25" }), dayNumber("2026-12-20"))).toEqual({ due_on: "2026-12-20", start_on: "" });
    expect(dropChange(task("t1", { start_on: "2026-12-15" }), dayNumber("2026-12-20"))).toEqual({ due_on: "2026-12-20" });
  });
});

describe("rows", () => {
  const epic = task("e1", { kind: "epic", title: "Оплата", start_on: "2026-12-03", due_on: "2026-12-20" });
  const a = task("t2", { due_on: "2026-12-12", epic: { id: "e1", ref: "TSK-1", title: "Оплата" }, assignee_id: "u2" });
  const b = task("t3", { start_on: "2026-12-02", due_on: "2026-12-08", epic: { id: "e9", ref: null, title: null }, assignee_id: "u1" });
  const c = task("t4", { start_on: "2026-12-06", due_on: "2026-12-09" });
  const undated = task("t5");
  const all = [epic, a, b, c, undated];

  it("by epic: each epic, its tasks under it, the rest last", () => {
    const rows = ganttRows(all, "epic", labels);
    expect(rows.map((r) => (r.kind === "group" ? `[${r.label} ${r.count}]` : r.task.id))).toEqual([
      "[Эпик скрыт 1]",
      "t3",
      "[TSK-1 Оплата 1]",
      "t2",
      "[Вне эпиков 1]",
      "t4",
    ]);
    const hidden = rows[0];
    expect(hidden?.kind === "group" && hidden.span).toEqual({ start: dayNumber("2026-12-02"), end: dayNumber("2026-12-08") });
    const own = rows[2];
    expect(own?.kind === "group" && own.task?.id).toBe("e1");
  });

  it("in one list by the start of the bars", () => {
    expect(ganttRows(all, "none", labels).map((r) => (r.kind === "task" ? r.task.id : r.key))).toEqual(["t2", "t3", "e1", "t4"]);
  });

  it("by assignee by name, the unassigned last", () => {
    const rows = ganttRows(all, "assignee", labels);
    expect(rows.map((r) => (r.kind === "group" ? `[${r.label}]` : r.task.id))).toEqual(["[Антон]", "t2", "[Яна]", "t3", "[Без исполнителя]", "e1", "t4"]);
  });

  it("colours an arrow red when the blocked task starts before its open blocker ends", () => {
    const placed = new Map(
      [a, b, c].map((t) => [t.id, { task: t, bar: barOf(t)! }] as const),
    );
    expect(linkTone({ from: "t3", to: "t4" }, placed)).toBe("late");
    expect(linkTone({ from: "t4", to: "t2" }, placed)).toBe("late");
    const later = new Map([...placed, ["t2", { task: a, bar: { start: dayNumber("2026-12-10"), end: dayNumber("2026-12-12") } }]]);
    expect(linkTone({ from: "t4", to: "t2" }, later)).toBe("ok");
    const done = new Map([...placed, ["t3", { task: { ...b, status: "done" as const }, bar: barOf(b)! }]]);
    expect(linkTone({ from: "t3", to: "t4" }, done)).toBe("done");
    expect(linkTone({ from: "t3", to: "nope" }, placed)).toBeNull();
  });
});
