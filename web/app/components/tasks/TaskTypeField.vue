<script setup lang="ts">
import { Check, Loader2 } from "lucide-vue-next";
import { toast } from "vue-sonner";
import type { ProjectState, Task } from "~/types";

// The type picker on a task's detail views. Changing the type moves the task to
// another workflow; when its state isn't in that workflow, the server refuses
// and the user picks one of the new workflow's start states instead.
const props = withDefaults(
  defineProps<{
    projectKey: string;
    task: Task;
    states: ProjectState[];
    disabled?: boolean;
    dense?: boolean;
  }>(),
  { dense: false }
);

const emit = defineEmits<{ updated: [task: Task] }>();

const { updateTask } = useTasks();
const { workflowForTask, listWorkflows, getWorkflowDetail } = useWorkflow();
const { types, listTaskTypes } = useTaskTypes();
watch(
  () => props.projectKey,
  (key) => {
    if (key) listTaskTypes(key);
  },
  { immediate: true }
);

const projectTypes = computed(() => types[props.projectKey] ?? []);
// A deleted type can still be on a task until it reloads; keep it listed.
const options = computed(() => {
  const current = props.task.task_type;
  if (!current || projectTypes.value.some((t) => t.id === current.id)) return projectTypes.value;
  return [...projectTypes.value, current];
});

const saving = ref(false);
const choosing = ref(false);
const pendingTypeId = ref<string | null>(null);
const chosenStateId = ref("");
const loadError = ref<string | null>(null);

const pendingWorkflow = computed(() =>
  choosing.value
    ? workflowForTask(
        props.projectKey,
        { project_key: props.projectKey, state_id: "", task_type_id: pendingTypeId.value },
        projectTypes.value
      )
    : undefined
);
const pendingTypeName = computed(
  () => projectTypes.value.find((t) => t.id === pendingTypeId.value)?.name ?? "No type"
);
const startStates = computed(() => {
  const wf = pendingWorkflow.value;
  if (!wf) return [];
  const entry = entryStateIds(wf);
  return entry ? props.states.filter((s) => entry.has(s.id)) : props.states;
});
// Preselect a start state, but always ask, even when there is only one.
watch(startStates, (list) => {
  if (!list.some((s) => s.id === chosenStateId.value)) {
    chosenStateId.value = (list.find((s) => s.is_default) ?? list[0])?.id ?? "";
  }
});

// workflowForTask stays undefined when a load fails, so load the pending
// workflow here too and keep its error for the dialog.
async function loadPendingWorkflow(typeId: string | null) {
  const key = props.projectKey;
  const stale = () => !choosing.value || pendingTypeId.value !== typeId;
  const list = await listWorkflows(key);
  if (stale()) return;
  if (!list.success || !list.data) {
    loadError.value = list.error || "Failed to load workflow";
    return;
  }
  const typeWorkflowId = typeId ? projectTypes.value.find((t) => t.id === typeId)?.workflow_id : null;
  const id = typeWorkflowId ?? list.data.find((s) => s.is_default)?.id;
  if (!id) {
    loadError.value = "Failed to load workflow";
    return;
  }
  const res = await getWorkflowDetail(key, id);
  if (!stale() && !res.success) loadError.value = res.error || "Failed to load workflow";
}

async function patch(data: { task_type_id: string | null; state_id?: string }) {
  saving.value = true;
  const res = await updateTask(props.projectKey, props.task.task_number, data);
  saving.value = false;
  if (res.success && res.data) {
    toast.success("Type updated");
    emit("updated", res.data);
  }
  return res;
}

async function change(typeId: string | null) {
  if (typeId === (props.task.task_type?.id ?? null)) return;
  const res = await patch({ task_type_id: typeId });
  if (res.success) return;
  if (res.error?.includes("pick one of its start states")) {
    pendingTypeId.value = typeId;
    chosenStateId.value = "";
    loadError.value = null;
    choosing.value = true;
    void loadPendingWorkflow(typeId);
    return;
  }
  toast.error(res.error || "Failed to update type");
}

async function confirm() {
  if (!chosenStateId.value) return;
  const res = await patch({ task_type_id: pendingTypeId.value, state_id: chosenStateId.value });
  if (res.success) choosing.value = false;
  else toast.error(res.error || "Failed to update type");
}
</script>

<template>
  <TaskTypeSelect
    :types="options"
    :model-value="task.task_type?.id ?? null"
    :disabled="disabled || saving"
    compact
    :dense="dense"
    @update:model-value="change"
  />

  <Dialog v-model:open="choosing">
    <DialogContent class="sm:max-w-md">
      <DialogHeader>
        <DialogTitle>Pick a start state</DialogTitle>
        <DialogDescription>
          <template v-if="pendingWorkflow">
            {{ pendingTypeName }} tasks follow the "{{ pendingWorkflow.name }}" workflow, which doesn't use
            the state {{ task.state_name }}. Choose where this task starts in it.
          </template>
          <template v-else-if="loadError">Couldn't load the workflow for {{ pendingTypeName }}.</template>
          <template v-else>Loading the workflow for {{ pendingTypeName }}…</template>
        </DialogDescription>
      </DialogHeader>

      <p v-if="!pendingWorkflow && loadError" class="rounded-md bg-destructive/10 p-3 text-sm text-destructive">
        {{ loadError }}
      </p>
      <div v-else-if="!pendingWorkflow" class="flex justify-center py-6">
        <Loader2 class="size-5 animate-spin text-muted-foreground" />
      </div>
      <p v-else-if="startStates.length === 0" class="text-sm text-muted-foreground">
        This workflow has no start states. Ask a project admin to add one.
      </p>
      <div v-else class="space-y-1" role="radiogroup" aria-label="Start state">
        <button
          v-for="s in startStates"
          :key="s.id"
          type="button"
          role="radio"
          :aria-checked="chosenStateId === s.id"
          class="flex w-full items-center gap-2.5 rounded-md px-2 py-2 text-left text-sm transition-colors hover:bg-muted focus-visible:bg-muted focus-visible:outline-none"
          :class="chosenStateId === s.id ? 'bg-accent' : ''"
          @click="chosenStateId = s.id"
        >
          <span class="size-2.5 shrink-0 rounded-full" :style="{ backgroundColor: s.color }" />
          <span class="min-w-0 flex-1 truncate">{{ s.name }}</span>
          <Check v-if="chosenStateId === s.id" class="size-4 shrink-0 text-primary" />
        </button>
      </div>

      <DialogFooter>
        <Button type="button" variant="outline" :disabled="saving" @click="choosing = false">
          Cancel
        </Button>
        <Button :disabled="saving || !chosenStateId" @click="confirm">
          <Loader2 v-if="saving" class="mr-2 size-4 animate-spin" />
          Change type
        </Button>
      </DialogFooter>
    </DialogContent>
  </Dialog>
</template>
