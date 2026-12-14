import type { Session, Task } from "@tolkovo/api-client";
import { act, createEvent, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";

import { fakeApi, json, ownerSession, problem, type FakeRoutes } from "../../test/fake-api";
import { renderApp } from "../../test/render-app";

/** «Сроки» (ADR-0024): bars by epic, in one list or by assignee; dates changed from the keyboard and by a drop; the start field. */

const admin: Session = { ...ownerSession, permissions: [...ownerSession.permissions, "tasks.edit", "tasks.manage", "tasks.view"] };

const task = (id: string, patch: Partial<Task>): Task => ({
  id,
  project_id: "p1",
  project_key: "TSK",
  number: 2,
  ref: "TSK-2",
  queue_id: null,
  topic_id: null,
  title: "Форма карты",
  body: "",
  status: "open",
  priority: "normal",
  assignee_id: null,
  created_by: admin.user.id,
  created_at: "2026-12-07T10:00:00Z",
  updated_at: "2026-12-07T10:00:00Z",
  closed_at: null,
  status_changed_at: "2026-12-07T10:00:00Z",
  blocked_reason: null,
  due_on: null,
  due_in_days: null,
  start_on: null,
  kind: "task",
  epic: null,
  epic_progress: null, people: { reporter: [], assignee: [], tester: [], responsible: [] }, turn: [],
  waiting_on: [],
  version: 3,
  conversation_ids: [],
  conversation_count: 0,
  tag_ids: [],
  files: [],
  ...patch,
});

const epic = task("e1", { number: 1, ref: "TSK-1", title: "Оплата картой", kind: "epic", start_on: "2026-12-08", due_on: "2026-12-20", due_in_days: 6 });
const form = task("t2", { epic: { id: "e1", ref: "TSK-1", title: "Оплата картой" }, start_on: "2026-12-09", due_on: "2026-12-12", due_in_days: -2 });
const check = task("t3", {
  number: 3,
  ref: "TSK-3",
  title: "Проверка чека",
  epic: form.epic,
  start_on: "2026-12-10",
  due_on: "2026-12-16",
  due_in_days: 2,
  assignee_id: admin.user.id,
});
const docs = task("t4", { number: 4, ref: "TSK-4", title: "Описание API", due_on: "2026-12-18", due_in_days: 4 });
const undated = task("t5", { number: 5, ref: "TSK-5", title: "Логи оплаты" });

function server(routes: FakeRoutes = {}) {
  return fakeApi({
    session: admin,
    routes: {
      "GET /tasks/timeline": () =>
        json(200, { tasks: [form, check, epic, docs], links: [{ from: "t2", to: "t3" }], today: "2026-12-14", truncated: false }),
      "GET /tasks": () => json(200, { items: [undated], next_cursor: null }),
      "GET /tasks/summary": () => json(200, { assigned_open: 0, projects: [] }),
      "GET /task-queues": () => json(200, { items: [] }),
      "GET /task-board-settings": () => json(200, { rules: [] }),
      "GET /task-settings": () =>
        json(200, {
          settings: { enabled: true, conversation_button: "both", reply_ru: "Готово", reply_en: "Done" },
          defaults: { reply_ru: "Готово", reply_en: "Done" },
          placeholders: ["name"],
        }),
      ...routes,
    },
  });
}

const firstLook = { timeout: 3000 };
const url = "/tasks?layout=gantt&from=2026-12-07";
const rowsOf = () => within(screen.getByRole("list", { name: "Задачи на шкале" })).getAllByRole("listitem");

describe("the Gantt chart", () => {
  it("groups the bars by epic, in one list or by assignee, and draws the blocks links", async () => {
    const user = userEvent.setup();
    const { container } = renderApp(url, { api: server() });
    await screen.findByRole("region", { name: "Диаграмма сроков" }, firstLook);
    await waitFor(() => expect(rowsOf()).toHaveLength(5));
    expect(rowsOf().map((r) => r.textContent)).toEqual([
      expect.stringContaining("Оплата картой2"),
      expect.stringContaining("TSK-2Форма карты"),
      expect.stringContaining("TSK-3Проверка чека"),
      expect.stringContaining("Вне эпиков1"),
      expect.stringContaining("TSK-4Описание API"),
    ]);
    // The bar says its dates and status; the overdue one is ringed red.
    const bar = screen.getByRole("button", { name: "TSK-2 Форма карты, 9 дек. — 12 дек., Новая" });
    expect(bar.className).toContain("ring-danger");
    // TSK-3 starts before TSK-2, which blocks it, is due: the arrow is red.
    const arrows = container.querySelectorAll("svg path[marker-end]");
    expect(arrows).toHaveLength(1);
    expect(arrows[0]?.getAttribute("stroke")).toBe("var(--color-danger)");

    await user.selectOptions(screen.getByLabelText("Группировка"), "assignee");
    await waitFor(() => expect(rowsOf()[0]?.textContent).toContain(admin.user.name));
    expect(rowsOf().at(-4)?.textContent).toContain("Без исполнителя");

    await user.selectOptions(screen.getByLabelText("Группировка"), "none");
    await waitFor(() => expect(rowsOf()).toHaveLength(4));

    // The tasks without a due date wait below.
    expect(await screen.findByRole("link", { name: /TSK-5\s*Логи оплаты/ })).toBeInTheDocument();
  });

  it("moves a bar with the arrows and its due date with Shift, and says so", async () => {
    const user = userEvent.setup();
    const api = server({ "PUT /tasks/t4": () => json(200, { ...docs, version: 4 }) });
    renderApp(url, { api });
    const bar = await screen.findByRole("button", { name: /^TSK-4 Описание API/ }, firstLook);
    bar.focus();
    await user.keyboard("{ArrowRight}");
    await waitFor(() => expect(api.calls.filter((c) => c.method === "PUT")).toHaveLength(1));
    // Created on the 7th without a start: moving the bar sets both.
    expect(api.calls.find((c) => c.method === "PUT")?.body).toMatchObject({ version: 3, start_on: "2026-12-08", due_on: "2026-12-19" });
    expect(await screen.findByText("TSK-4: 8 дек. — 19 дек.")).toBeInTheDocument();

    await waitFor(() => expect(bar).toBeEnabled());
    await user.keyboard("{Shift>}{ArrowLeft}{/Shift}");
    await waitFor(() => expect(api.calls.filter((c) => c.method === "PUT")).toHaveLength(2));
    expect(api.calls.filter((c) => c.method === "PUT")[1]?.body).not.toHaveProperty("start_on");
    expect(api.calls.filter((c) => c.method === "PUT")[1]?.body).toMatchObject({ due_on: "2026-12-17" });
  });

  it("puts a bar back and says why when the task changed meanwhile", async () => {
    const user = userEvent.setup();
    renderApp(url, { api: server({ "PUT /tasks/t4": () => problem(409, "task_conflict") }) });
    const bar = await screen.findByRole("button", { name: /^TSK-4 Описание API/ }, firstLook);
    const before = bar.getAttribute("aria-label");
    bar.focus();
    await user.keyboard("{Alt>}{ArrowLeft}{/Alt}");
    expect(await screen.findByRole("alert")).toHaveTextContent("Задачу успели изменить");
    await waitFor(() => expect(screen.getByRole("button", { name: /^TSK-4 Описание API/ })).toHaveAttribute("aria-label", before));
  });

  it("gives a task without a due date the day it is dropped on", async () => {
    const api = server({ "PUT /tasks/t5": () => json(200, { ...undated, due_on: "2026-12-09", version: 4 }) });
    renderApp(url, { api });
    const item = (await screen.findByRole("link", { name: /TSK-5\s*Логи оплаты/ }, firstLook)).closest("li")!;
    const data = new Map<string, string>();
    const dataTransfer = {
      setData: (k: string, v: string) => data.set(k, v),
      getData: (k: string) => data.get(k) ?? "",
      get types() {
        return [...data.keys()];
      },
      effectAllowed: "",
    };
    fireEvent.dragStart(item, { dataTransfer });
    const rows = screen.getByRole("list", { name: "Задачи на шкале" }).parentElement!;
    // jsdom lays nothing out: the scale starts at 0, a day is 32px, so x=70 is the third day.
    // jsdom's drag events carry no position: give the drop one.
    const at = (make: typeof createEvent.drop) => {
      const ev = make(rows, { dataTransfer });
      Object.defineProperty(ev, "clientX", { value: 70 });
      return ev;
    };
    act(() => {
      fireEvent(rows, at(createEvent.dragOver));
      fireEvent(rows, at(createEvent.drop));
    });
    await waitFor(() => expect(api.calls.filter((c) => c.method === "PUT")).toHaveLength(1));
    expect(api.calls.find((c) => c.method === "PUT")?.body).toMatchObject({ version: 3, due_on: "2026-12-09" });
  });

  it("sets the start of a task in the open task, never after its due date", async () => {
    const user = userEvent.setup();
    const api = server({
      "GET /tasks/t2": () => json(200, form),
      "GET /tasks/t2/activity": () =>
        json(200, { items: [{ id: "a1", actor_id: admin.user.id, kind: "start", from: "", to: "2026-12-09", created_at: "2026-12-10T11:00:00Z" }] }),
      "PUT /tasks/t2": () => json(200, form),
    });
    renderApp("/tasks/t2", { api });
    const article = await screen.findByRole("article", {}, firstLook);
    const start = within(article).getByLabelText("Начало");
    expect(start).toHaveValue("2026-12-09");
    expect(start).toHaveAttribute("max", "2026-12-12");
    expect(within(article).getByLabelText("Срок")).toHaveAttribute("min", "2026-12-09");
    expect(await within(article).findByText(/Начало: 9 дек\.? 2026/)).toBeInTheDocument();
    await user.click(within(article).getByRole("button", { name: "Убрать начало" }));
    await waitFor(() => expect(api.calls.filter((c) => c.method === "PUT")).toHaveLength(1));
    expect(api.calls.find((c) => c.method === "PUT")?.body).toMatchObject({ start_on: "", version: 3 });
  });
});
