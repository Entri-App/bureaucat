export interface WorkflowStateConfig {
  state_id: string;
  is_entry: boolean;
  pos_x: number;
  pos_y: number;
  add_assignees: string[];
  remove_assignees: string[];
  requires_due_date: boolean;
  requires_assignee: boolean;
  requires_estimate: boolean;
}

export interface WorkflowTransitionConfig {
  from_state_id: string;
  to_state_id: string;
  allow_assignees: boolean;
  allow_creator: boolean;
  mover_ids: string[];
  is_auto: boolean;
  required_state_ids: string[];
}

export interface Workflow {
  configured: boolean;
  enabled: boolean;
  states: WorkflowStateConfig[];
  transitions: WorkflowTransitionConfig[];
}

export interface SaveWorkflowRequest {
  states: WorkflowStateConfig[];
  transitions: WorkflowTransitionConfig[];
}

// One entry of a project's workflow list.
export interface WorkflowSummary {
  id: string;
  name: string;
  is_default: boolean;
  enabled: boolean;
  task_type_ids: string[];
  state_count: number;
}

// A single workflow of a project, with its graph.
export interface WorkflowDetail extends Workflow {
  id: string;
  name: string;
  is_default: boolean;
  task_type_ids: string[];
}

export interface CreateWorkflowRequest {
  name: string;
  copy_from_id?: string;
}

// Omit states and transitions to rename only.
export interface UpdateWorkflowRequest {
  name?: string;
  states?: WorkflowStateConfig[];
  transitions?: WorkflowTransitionConfig[];
}

// The task fields the workflow rules look at.
export interface WorkflowTaskRef {
  project_key: string;
  state_id: string;
  created_by?: string;
  assignees?: { user_id: string }[];
  task_type_id?: string | null;
  task_type?: { id: string } | null;
}
