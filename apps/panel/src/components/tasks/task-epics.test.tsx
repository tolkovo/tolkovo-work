import type { Session, Task } from "@tolkovo/api-client";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";

import { fakeApi, json, ownerSession, problem, type FakeRoutes } from "../../test/fake-api";
import { renderApp } from "../../test/render-app";

/** Due dates and epics (ADR-0023): the chips, the fields, the tasks of an epic, the feed. */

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
  created_at: "2026-12-10T10:00:00Z",
  updated_at: "2026-12-10T10:00:00Z",
  closed_at: null,
  status_changed_at: "2026-12-10T10:00:00Z",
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

const epic = task("e1", { number: 1, ref: "TSK-1", title: "Оплата картой", kind: "epic", epic_progress: { total: 2, closed: 1 } });
const sub = task("t2", { epic: { id: "e1", ref: "TSK-1", title: "Оплата картой" }, due_on: "2026-12-12", due_in_days: -2 });
const done = task("t3", { number: 3, ref: "TSK-3", title: "Чек", status: "done", closed_at: "2026-12-11T10:00:00Z", epic: sub.epic });

function server(routes: FakeRoutes = {}) {
  return fakeApi({
    session: admin,
    routes: {
      "GET /tasks": (r) => {
        const q = new URL(r.url).searchParams;
        if (q.get("epic") === "e1") return json(200, { items: [sub, done], next_cursor: null });
        if (q.get("kind") === "epic") return json(200, { items: [epic], next_cursor: null });
        return json(200, { items: [epic, sub], next_cursor: null });
      },
      "GET /tasks/summary": () => json(200, { assigned_open: 0, projects: [] }),
      "GET /tasks/e1": () => json(200, epic),
      "GET /tasks/t2": () => json(200, sub),
      "GET /tasks/e1/activity": () => json(200, { items: [] }),
      "GET /tasks/t2/activity": () =>
        json(200, {
          items: [
            { id: "a1", actor_id: admin.user.id, kind: "due", from: "", to: "2026-12-12", created_at: "2026-12-10T11:00:00Z" },
            { id: "a2", actor_id: admin.user.id, kind: "epic", from: "", to: "e1", created_at: "2026-12-10T12:00:00Z" },
            { id: "a3", actor_id: admin.user.id, kind: "kind", from: "epic", to: "task", created_at: "2026-12-10T13:00:00Z" },
          ],
        }),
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

describe("due dates and epics", () => {
  it("shows an overdue subtask with its epic in the list and in the open task, and the feed lines", async () => {
    renderApp("/tasks/t2", { api: server() });
    const article = await screen.findByRole("article", {}, firstLook);
    expect(within(article).getAllByText("Просрочена на 2 д")[0]).toBeInTheDocument();
    expect(within(article).getAllByRole("link", { name: /TSK-1 Оплата картой/ })[0]).toHaveAttribute("href", expect.stringContaining("/tasks/e1"));
    expect(within(article).getByLabelText("Срок")).toHaveValue("2026-12-12");
    expect(within(article).getByLabelText("Эпик")).toHaveValue("e1");
    const feed = within(article).getByRole("region", { name: "Комментарии и история" });
    expect(await within(feed).findByText(/Срок: 12 дек\.? 2026/, {}, firstLook)).toBeInTheDocument();
    expect(within(feed).getByText(/Добавлена в эпик/)).toBeInTheDocument();
    expect(within(feed).getByText(/Стала задачей/)).toBeInTheDocument();

    const list = screen.getByRole("region", { name: "Список задач" });
    expect(await within(list).findByText("· 1/2")).toBeInTheDocument();
  });

  it("changes and clears the due date and takes a task out of its epic", async () => {
    const user = userEvent.setup();
    const api = server({ "PUT /tasks/t2": () => json(200, sub) });
    renderApp("/tasks/t2", { api });
    const article = await screen.findByRole("article", {}, firstLook);
    await user.click(within(article).getByRole("button", { name: "Убрать срок" }));
    await waitFor(() => expect(api.calls.filter((c) => c.method === "PUT")).toHaveLength(1));
    expect(api.calls.find((c) => c.method === "PUT")?.body).toMatchObject({ due_on: "", version: 3 });

    const epicSelect = within(article).getByLabelText("Эпик");
    await waitFor(() => expect(epicSelect).toBeEnabled(), { timeout: 3000 });
    await user.selectOptions(epicSelect, "");
    await waitFor(() => expect(api.calls.filter((c) => c.method === "PUT")).toHaveLength(2));
    expect(api.calls.filter((c) => c.method === "PUT")[1]?.body).toMatchObject({ epic_id: "" });
  });

  it("shows the tasks of an epic, adds one, and asks before closing it with open tasks", async () => {
    const user = userEvent.setup();
    const api = server({
      "POST /tasks": () => json(201, task("t4", { number: 4, ref: "TSK-4", title: "Возврат", epic: sub.epic })),
      "PUT /tasks/e1": () => json(200, { ...epic, status: "done" }),
    });
    renderApp("/tasks/e1", { api });
    const section = await screen.findByRole("region", { name: "Задачи эпика" }, firstLook);
    expect(within(section).getByRole("progressbar", { name: "Закрыто 1 из 2" })).toBeInTheDocument();
    expect(await within(section).findByRole("link", { name: /TSK-2\s*Форма карты/ })).toBeInTheDocument();
    expect(within(section).getByRole("link", { name: /TSK-3\s*Чек/ })).toBeInTheDocument();
    // An epic with tasks keeps its kind.
    expect(screen.getByLabelText("Тип")).toBeDisabled();

    await user.type(within(section).getByLabelText("Новая задача эпика"), "Возврат");
    await user.click(within(section).getByRole("button", { name: "Добавить" }));
    await waitFor(() => expect(api.calls.some((c) => c.method === "POST")).toBe(true));
    expect(api.calls.find((c) => c.method === "POST")?.body).toMatchObject({ title: "Возврат", epic_id: "e1", project_id: "p1" });

    await user.selectOptions(screen.getByLabelText("Статус"), "done");
    const confirm = await screen.findByRole("group", { name: "Закрыть эпик" });
    expect(confirm).toHaveTextContent("В эпике ещё открыто задач: 1");
    expect(api.calls.some((c) => c.method === "PUT")).toBe(false);
    await user.click(within(confirm).getByRole("button", { name: "Готово" }));
    await waitFor(() => expect(api.calls.find((c) => c.method === "PUT")?.body).toMatchObject({ status: "done" }));
  });

  it("suggests closing an epic whose tasks are all closed, and tells why the server refused", async () => {
    const user = userEvent.setup();
    const closedEpic = { ...epic, epic_progress: { total: 2, closed: 2 } };
    const api = server({
      "GET /tasks/e1": () => json(200, closedEpic),
      "PUT /tasks/e1": () => problem(409, "epic_has_tasks"),
    });
    renderApp("/tasks/e1", { api });
    const hint = (await screen.findByText("Все задачи эпика закрыты. Закрыть эпик?", {}, firstLook)).closest("[role=status]") as HTMLElement;
    await user.click(within(hint).getByRole("button", { name: "Закрыть эпик" }));
    await waitFor(() => expect(api.calls.find((c) => c.method === "PUT")?.body).toMatchObject({ status: "done" }));
    expect(await screen.findByText(/В эпике есть задачи: уберите их из эпика/)).toBeInTheDocument();
  });

  it("creates an epic with a due date from the form", async () => {
    const user = userEvent.setup();
    const api = server({ "POST /tasks": () => json(201, task("t9", { kind: "epic" })) });
    renderApp("/tasks/new", { api });
    const titleInput = await screen.findByLabelText("Название", {}, firstLook);
    const form = within(titleInput.closest("form") as HTMLElement);
    await user.type(titleInput, "Импорт клиентов");
    await user.type(form.getByLabelText("Срок"), "2026-12-31");
    expect(form.getByLabelText("Эпик")).toHaveValue("");
    await user.selectOptions(form.getByLabelText("Тип"), "epic");
    expect(form.queryByLabelText("Эпик")).not.toBeInTheDocument();
    await user.click(form.getByRole("button", { name: "Создать задачу" }));
    await waitFor(() => expect(api.calls.find((c) => c.method === "POST")?.body).toMatchObject({ title: "Импорт клиентов", due_on: "2026-12-31", kind: "epic" }));
  });
});
