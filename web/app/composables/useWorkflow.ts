import type {
  CreateWorkflowRequest,
  SaveWorkflowRequest,
  TaskType,
  UpdateWorkflowRequest,
  Workflow,
  WorkflowDetail,
  WorkflowSummary,
  WorkflowTaskRef,
} from "~/types";

type Result<T> = { success: boolean; data?: T; error?: string };

// The project's default workflow, by project key.
const workflows = reactive<Record<string, Workflow>>({});
const inflight = new Map<string, Promise<Result<Workflow>>>();

// Every workflow of a project (list entries), by project key.
const summaries = reactive<Record<string, WorkflowSummary[]>>({});
// Full workflows by workflow id.
const details = reactive<Record<string, WorkflowDetail>>({});
const summaryInflight = new Map<string, Promise<Result<WorkflowSummary[]>>>();
const detailInflight = new Map<string, Promise<Result<WorkflowDetail>>>();
// Ids whose load failed, so a reactive lookup does not retry forever.
const failedDetails = new Set<string>();
const failedSummaries = new Set<string>();

export function useWorkflow() {
  const { getAuthHeader } = useAuth();

  async function call<T>(url: string, init: RequestInit, fallback: string): Promise<Result<T>> {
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

  async function request(
    url: string,
    init: RequestInit,
    projectKey: string,
    fallback: string
  ): Promise<Result<Workflow>> {
    const res = await call<Workflow>(url, init, fallback);
    if (res.success && res.data) {
      workflows[projectKey] = res.data;
      if (init.method !== "GET") {
        // The default workflow's detail and the list entry are now stale.
        const def = summaries[projectKey]?.find((s) => s.is_default);
        if (def) delete details[def.id];
        void listWorkflows(projectKey, true);
      }
    }
    return res;
  }

  function getWorkflow(projectKey: string, force = false): Promise<Result<Workflow>> {
    const cached = workflows[projectKey];
    if (cached && !force) return Promise.resolve({ success: true, data: cached });
    const pending = inflight.get(projectKey);
    if (pending && !force) return pending;
    const p = request(
      `/api/v1/projects/${projectKey}/workflow`,
      { method: "GET" },
      projectKey,
      "Failed to load workflow"
    ).finally(() => inflight.delete(projectKey));
    inflight.set(projectKey, p);
    return p;
  }

  function saveWorkflow(projectKey: string, data: SaveWorkflowRequest) {
    return request(
      `/api/v1/projects/${projectKey}/workflow`,
      { method: "PUT", body: JSON.stringify(data) },
      projectKey,
      "Failed to save workflow"
    );
  }

  function setWorkflowEnabled(projectKey: string, enabled: boolean) {
    return request(
      `/api/v1/projects/${projectKey}/workflow/enabled`,
      { method: "PUT", body: JSON.stringify({ enabled }) },
      projectKey,
      "Failed to update workflow"
    );
  }

  function listWorkflows(projectKey: string, force = false): Promise<Result<WorkflowSummary[]>> {
    const cached = summaries[projectKey];
    if (cached && !force) return Promise.resolve({ success: true, data: cached });
    const pending = summaryInflight.get(projectKey);
    if (pending && !force) return pending;
    const p = call<WorkflowSummary[]>(
      `/api/v1/projects/${projectKey}/workflows`,
      { method: "GET" },
      "Failed to load workflows"
    )
      .then((res) => {
        if (res.success && res.data) {
          summaries[projectKey] = res.data;
          failedSummaries.delete(projectKey);
        } else {
          failedSummaries.add(projectKey);
        }
        return res;
      })
      .finally(() => summaryInflight.delete(projectKey));
    summaryInflight.set(projectKey, p);
    return p;
  }

  function getWorkflowDetail(
    projectKey: string,
    id: string,
    force = false
  ): Promise<Result<WorkflowDetail>> {
    const cached = details[id];
    if (cached && !force) return Promise.resolve({ success: true, data: cached });
    const pending = detailInflight.get(id);
    if (pending && !force) return pending;
    const p = call<WorkflowDetail>(
      `/api/v1/projects/${projectKey}/workflows/${id}`,
      { method: "GET" },
      "Failed to load workflow"
    )
      .then((res) => {
        if (res.success && res.data) {
          details[id] = res.data;
          failedDetails.delete(id);
        } else {
          failedDetails.add(id);
        }
        return res;
      })
      .finally(() => detailInflight.delete(id));
    detailInflight.set(id, p);
    return p;
  }

  // Stores a changed workflow's detail and refreshes the project's list.
  async function afterChange(projectKey: string, res: Result<WorkflowDetail>) {
    if (res.success && res.data) details[res.data.id] = res.data;
    if (res.success) await listWorkflows(projectKey, true);
    return res;
  }

  async function createWorkflow(projectKey: string, req: CreateWorkflowRequest) {
    const res = await call<WorkflowDetail>(
      `/api/v1/projects/${projectKey}/workflows`,
      { method: "POST", body: JSON.stringify(req) },
      "Failed to create workflow"
    );
    return afterChange(projectKey, res);
  }

  async function saveWorkflowById(projectKey: string, id: string, req: UpdateWorkflowRequest) {
    const res = await call<WorkflowDetail>(
      `/api/v1/projects/${projectKey}/workflows/${id}`,
      { method: "PUT", body: JSON.stringify(req) },
      "Failed to save workflow"
    );
    if (res.success && res.data?.is_default) workflows[projectKey] = res.data;
    return afterChange(projectKey, res);
  }

  async function setEnabledById(projectKey: string, id: string, enabled: boolean) {
    const res = await call<WorkflowDetail>(
      `/api/v1/projects/${projectKey}/workflows/${id}/enabled`,
      { method: "PUT", body: JSON.stringify({ enabled }) },
      "Failed to update workflow"
    );
    if (res.success && res.data?.is_default) workflows[projectKey] = res.data;
    return afterChange(projectKey, res);
  }

  async function setDefaultWorkflow(projectKey: string, id: string) {
    const res = await call<WorkflowDetail>(
      `/api/v1/projects/${projectKey}/workflows/${id}/default`,
      { method: "PUT" },
      "Failed to set default workflow"
    );
    if (res.success) {
      // The old default's flag and the new one's type list changed.
      for (const s of summaries[projectKey] ?? []) delete details[s.id];
      delete workflows[projectKey];
    }
    return afterChange(projectKey, res);
  }

  async function deleteWorkflow(projectKey: string, id: string) {
    const res = await call<void>(
      `/api/v1/projects/${projectKey}/workflows/${id}`,
      { method: "DELETE" },
      "Failed to delete workflow"
    );
    if (res.success) {
      delete details[id];
      failedDetails.delete(id);
      await listWorkflows(projectKey, true);
    }
    return res;
  }

  /**
   * The workflow a task follows: its type's workflow, else the project default.
   * Reactive; loads what is missing in the background and returns undefined
   * until it has arrived.
   */
  function workflowForTask(
    projectKey: string,
    task: WorkflowTaskRef,
    taskTypes: TaskType[]
  ): WorkflowDetail | undefined {
    const list = summaries[projectKey];
    if (!list) {
      if (!failedSummaries.has(projectKey)) void listWorkflows(projectKey);
      return undefined;
    }
    const typeId = task.task_type_id ?? task.task_type?.id ?? null;
    const typeWorkflowId = typeId ? taskTypes.find((t) => t.id === typeId)?.workflow_id : null;
    const id = typeWorkflowId ?? list.find((s) => s.is_default)?.id;
    if (!id) return undefined;
    const detail = details[id];
    if (!detail && !failedDetails.has(id)) void getWorkflowDetail(projectKey, id);
    return detail;
  }

  return {
    workflows,
    summaries,
    details,
    getWorkflow,
    saveWorkflow,
    setWorkflowEnabled,
    listWorkflows,
    getWorkflowDetail,
    createWorkflow,
    saveWorkflowById,
    setEnabledById,
    setDefaultWorkflow,
    deleteWorkflow,
    workflowForTask,
  };
}
