import type { Task, TaskKind, TaskPriority } from "@tolkovo/api-client";
import { useCan, useCreateTask, useMembers, useTaskProjects, useTaskQueues, useTopics } from "@tolkovo/api-client/react";
import { Button, Label, Select, cn } from "@tolkovo/ui";
import { useId, useState, type FormEvent } from "react";
import { useTranslation } from "react-i18next";

import { describeApiError } from "../../lib/api-errors";
import { TASK_PRIORITIES } from "../../lib/tasks/tasks";
import { FormMessage, TextField } from "../form/fields";
import { control } from "./task-bits";
import { useProjectEpics } from "./task-epic";
import { AttachArea, useFileDrafts } from "./task-files";
import { defaultProject, projectMembers, projectQueues, projectsForNewTask } from "./task-project";
import { TaskTagsEditor } from "./task-tags";

type NewTaskFormProps = {
  /** Where the form starts: empty by hand, the draft from a conversation. */
  initial?: { title: string; body: string };
  /** The conversation the task is created from: it waits for the task. */
  conversationId?: string;
  /** The project picked at first (ADR-0022): the one the section shows. */
  projectId?: string | undefined;
  /** The epic the task goes into at first (ADR-0023). */
  epicId?: string | undefined;
  onDone: (task: Task) => void;
  onCancel: () => void;
};

/**
 * A new task (ADR-0015): title, description, topic, queue, priority, assignee and tags. A task from a
 * conversation takes the conversation's topic and the topic's queue unless they are picked here.
 */
export function NewTaskForm({ initial, conversationId, projectId, epicId, onDone, onCancel }: NewTaskFormProps) {
  const { t } = useTranslation();
  const create = useCreateTask();
  const { data: members } = useMembers();
  const { data: queues } = useTaskQueues();
  const { data: topics } = useTopics();
  const { data: projects } = useTaskProjects();
  const [project, setProject] = useState(projectId ?? "");
  const [topic, setTopic] = useState("");
  const [title, setTitle] = useState(initial?.title ?? "");
  const [body, setBody] = useState(initial?.body ?? "");
  const [queue, setQueue] = useState("");
  const [priority, setPriority] = useState<TaskPriority>("normal");
  const [assignee, setAssignee] = useState("");
  const [tags, setTags] = useState<string[]>([]);
  const [due, setDue] = useState("");
  const [start, setStart] = useState("");
  const [kind, setKind] = useState<TaskKind>("task");
  const [epic, setEpic] = useState(epicId ?? "");
  const [titleError, setTitleError] = useState<string | undefined>();
  const files = useFileDrafts();
  const ids = {
    body: useId(),
    project: useId(),
    topic: useId(),
    queue: useId(),
    priority: useId(),
    assignee: useId(),
    due: useId(),
    start: useId(),
    kind: useId(),
    epic: useId(),
  };
  const choices = projectsForNewTask(projects, useCan("tasks.manage"));
  // Without a pick the task goes to the topic's project, or to the default one; a conversation's
  // topic is known to the server only, so its queues are those of the default project here.
  const topicProject = topics?.find((x) => x.id === topic)?.task_project_id ?? undefined;
  const target = projects?.find((p) => p.id === (project || topicProject)) ?? defaultProject(projects);
  const queueChoices = projectQueues(queues, target?.id);
  const assignees = projectMembers(members, target);
  // An epic is of the task's project; a task from a conversation goes to a project the server picks.
  const epics = useProjectEpics(conversationId && !project ? undefined : target?.id);

  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!title.trim()) {
      setTitleError(t("tasks.titleRequired"));
      document.getElementById("task-title-input")?.focus();
      return;
    }
    setTitleError(undefined);
    create.mutate(
      {
        title: title.trim(),
        body,
        priority,
        ...(project ? { project_id: project } : {}),
        queue_id: queue || null,
        ...(topic ? { topic_id: topic } : {}),
        assignee_id: assignee || null,
        ...(conversationId ? { conversation_id: conversationId } : {}),
        ...(files.ids.length > 0 ? { file_ids: files.ids } : {}),
        ...(tags.length > 0 ? { tag_ids: tags } : {}),
        ...(due ? { due_on: due } : {}),
        ...(start ? { start_on: start } : {}),
        ...(kind === "epic" ? { kind } : epic ? { epic_id: epic } : {}),
      },
      { onSuccess: onDone },
    );
  };

  return (
    <form noValidate onSubmit={submit} className="flex max-w-[760px] flex-col gap-4">
      <TextField
        id="task-title-input"
        name="title"
        label={t("tasks.fields.title")}
        value={title}
        maxLength={256}
        error={titleError}
        onChange={(e) => setTitle(e.currentTarget.value.replace(/[\r\n]+/g, " "))}
      />
      <div className="flex flex-col gap-1.5">
        <Label htmlFor={ids.body}>{t("tasks.fields.body")}</Label>
        <AttachArea drafts={files}>
          <textarea
            id={ids.body}
            value={body}
            rows={10}
            maxLength={20000}
            onChange={(e) => setBody(e.currentTarget.value)}
            className={cn(control, "py-2 leading-relaxed")}
          />
        </AttachArea>
      </div>
      <div className="grid grid-cols-2 gap-3 max-nav:grid-cols-1">
        {choices.length > 1 && (
          <div className="flex flex-col gap-1.5">
            <Label htmlFor={ids.project}>{t("tasks.fields.project")}</Label>
            <Select
              id={ids.project}
              value={project}
              onChange={(e) => {
                setProject(e.currentTarget.value);
                // A queue and an assignee belong to a project: the picks start over.
                setQueue("");
                setAssignee("");
                setEpic("");
              }}
            >
              <option value="">{t(topic || conversationId ? "tasks.projectOfTopic" : "tasks.projectDefault")}</option>
              {choices.map((p) => (
                <option key={p.id} value={p.id}>
                  {p.name} · {p.key}
                </option>
              ))}
            </Select>
          </div>
        )}
        {(topics?.length ?? 0) > 0 && (
          <div className="flex flex-col gap-1.5">
            <Label htmlFor={ids.topic}>{t("tasks.fields.topic")}</Label>
            <Select id={ids.topic} value={topic} onChange={(e) => setTopic(e.currentTarget.value)}>
              <option value="">{t(conversationId ? "tasks.topicOfConversation" : "inbox.topic.none")}</option>
              {topics?.map((x) => (
                <option key={x.id} value={x.id}>
                  {x.name}
                </option>
              ))}
            </Select>
          </div>
        )}
        <div className="flex flex-col gap-1.5">
          <Label htmlFor={ids.queue}>{t("tasks.fields.queue")}</Label>
          <Select id={ids.queue} value={queue} onChange={(e) => setQueue(e.currentTarget.value)}>
            <option value="">{t(topic || conversationId ? "tasks.queueOfTopic" : "tasks.noQueue")}</option>
            {queueChoices.map((q) => (
              <option key={q.id} value={q.id}>
                {q.name}
              </option>
            ))}
          </Select>
        </div>
        <div className="flex flex-col gap-1.5">
          <Label htmlFor={ids.priority}>{t("tasks.fields.priority")}</Label>
          <Select id={ids.priority} value={priority} onChange={(e) => setPriority(e.currentTarget.value as TaskPriority)}>
            {TASK_PRIORITIES.map((p) => (
              <option key={p} value={p}>
                {t(`tasks.priority.${p}`)}
              </option>
            ))}
          </Select>
        </div>
        <div className="flex flex-col gap-1.5">
          <Label htmlFor={ids.assignee}>{t("tasks.fields.assignee")}</Label>
          <Select id={ids.assignee} value={assignee} onChange={(e) => setAssignee(e.currentTarget.value)}>
            <option value="">{t("tasks.unassigned")}</option>
            {assignees.map((m) => (
              <option key={m.user_id} value={m.user_id}>
                {m.name}
              </option>
            ))}
          </Select>
        </div>
        <div className="flex flex-col gap-1.5">
          <Label htmlFor={ids.start}>{t("tasks.fields.start")}</Label>
          <input
            id={ids.start}
            type="date"
            min="2000-01-01"
            max={due || "2100-12-31"}
            value={start}
            onChange={(e) => setStart(e.currentTarget.value)}
            className={cn(control, "h-9")}
          />
        </div>
        <div className="flex flex-col gap-1.5">
          <Label htmlFor={ids.due}>{t("tasks.fields.due")}</Label>
          <input
            id={ids.due}
            type="date"
            min={start || "2000-01-01"}
            max="2100-12-31"
            value={due}
            onChange={(e) => setDue(e.currentTarget.value)}
            className={cn(control, "h-9")}
          />
        </div>
        <div className="flex flex-col gap-1.5">
          <Label htmlFor={ids.kind}>{t("tasks.fields.kind")}</Label>
          <Select id={ids.kind} value={kind} onChange={(e) => setKind(e.currentTarget.value as TaskKind)}>
            <option value="task">{t("tasks.kind.task")}</option>
            <option value="epic">{t("tasks.kind.epic")}</option>
          </Select>
        </div>
        {kind === "task" && epics.length > 0 && (
          <div className="flex flex-col gap-1.5">
            <Label htmlFor={ids.epic}>{t("tasks.fields.epic")}</Label>
            <Select id={ids.epic} value={epic} onChange={(e) => setEpic(e.currentTarget.value)}>
              <option value="">{t("tasks.epic.none")}</option>
              {epics.map((x) => (
                <option key={x.id} value={x.id}>
                  {x.ref} · {x.title}
                </option>
              ))}
            </Select>
          </div>
        )}
      </div>
      <div role="group" aria-labelledby="task-form-tags" className="flex flex-col gap-1.5">
        <span id="task-form-tags" className="text-[13px] font-medium">
          {t("tasks.tags.label")}
        </span>
        <TaskTagsEditor selected={tags} onChange={setTags} />
      </div>
      <p className="m-0 text-[12.5px] text-ink-3">{t(assignee ? "tasks.notifyAssignee" : "tasks.notifyQueue")}</p>
      <FormMessage tone="error" message={create.isError ? describeApiError(t, create.error).message : null} />
      <div className="flex flex-wrap gap-2">
        <Button type="submit" variant="primary" disabled={create.isPending || files.uploading}>
          {create.isPending ? t("tasks.creating") : t("tasks.create")}
        </Button>
        <Button type="button" onClick={onCancel}>
          {t("tasks.cancel")}
        </Button>
      </div>
    </form>
  );
}
