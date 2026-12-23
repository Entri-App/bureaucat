import type { CreateTaskTypeRequest, TaskType, UpdateTaskTypeRequest } from "~/types";

type Result<T> = { success: boolean; data?: T; error?: string };

const types = reactive<Record<string, TaskType[]>>({});
const inflight = new Map<string, Promise<Result<TaskType[]>>>();

export function useTaskTypes() {
  const { getAuthHeader } = useAuth();
  const { listWorkflows } = useWorkflow();

  async function call<T>(
    url: string,
    init: RequestInit,
    fallback: string
  ): Promise<Result<T>> {
    try {
      const response = await fetch(url, {
        ...init,
        headers: { "Content-Type": "application/json", ...getAuthHeader() },
      });
      if (!response.ok) {
        const error = await response.json().catch(() => ({}));
        return { success: false, error: error.message || fallback };
      }
      if (response.status === 204) return { success: true };
      const data: T = await response.json();
      return { success: true, data };
    } catch {
      return { success: false, error: "Network error" };
    }
  }

  function listTaskTypes(projectKey: string, force = false): Promise<Result<TaskType[]>> {
    const cached = types[projectKey];
    if (cached && !force) return Promise.resolve({ success: true, data: cached });
    const pending = inflight.get(projectKey);
    if (pending && !force) return pending;
    const p = call<TaskType[]>(
      `/api/v1/projects/${projectKey}/task-types`,
      { method: "GET" },
      "Failed to load task types"
    )
      .then((res) => {
        if (res.success && res.data) types[projectKey] = res.data;
        return res;
      })
      .finally(() => inflight.delete(projectKey));
    inflight.set(projectKey, p);
    return p;
  }

  // A workflow's task_type_ids change whenever a type is created, retargeted or deleted.
  async function refresh(projectKey: string) {
    await Promise.all([listTaskTypes(projectKey, true), listWorkflows(projectKey, true)]);
  }

  async function createTaskType(projectKey: string, req: CreateTaskTypeRequest) {
    const res = await call<TaskType>(
      `/api/v1/projects/${projectKey}/task-types`,
      { method: "POST", body: JSON.stringify(req) },
      "Failed to create task type"
    );
    if (res.success) await refresh(projectKey);
    return res;
  }

  async function updateTaskType(projectKey: string, id: string, patch: UpdateTaskTypeRequest) {
    const res = await call<TaskType>(
      `/api/v1/projects/${projectKey}/task-types/${id}`,
      { method: "PATCH", body: JSON.stringify(patch) },
      "Failed to update task type"
    );
    if (res.success) await refresh(projectKey);
    return res;
  }

  async function deleteTaskType(projectKey: string, id: string) {
    const res = await call<void>(
      `/api/v1/projects/${projectKey}/task-types/${id}`,
      { method: "DELETE" },
      "Failed to delete task type"
    );
    if (res.success) await refresh(projectKey);
    return res;
  }

  return { types, listTaskTypes, createTaskType, updateTaskType, deleteTaskType };
}
