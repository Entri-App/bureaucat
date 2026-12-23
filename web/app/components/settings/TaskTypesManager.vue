<script setup lang="ts">
import { Plus, Trash2, Loader2 } from "lucide-vue-next";
import { toast } from "vue-sonner";
import type { TaskType } from "~/types";

const props = defineProps<{
  projectKey: string;
  isAdmin: boolean;
}>();

const DEFAULT_WORKFLOW = "__default__";

const { types, listTaskTypes, createTaskType, updateTaskType, deleteTaskType } = useTaskTypes();
const { summaries, listWorkflows } = useWorkflow();

const rows = computed<TaskType[]>(() => types[props.projectKey] ?? []);
const workflows = computed(() => summaries[props.projectKey] ?? []);

const showCreateForm = ref(false);
const creating = ref(false);
const newName = ref("");
const newColor = ref("#3b82f6");
const deletingId = ref<string | null>(null);
// Bumped to force the selects to re-read their value after a rejected change.
const selectEpoch = ref(0);

watch(
  () => props.projectKey,
  (key) => {
    listTaskTypes(key);
    listWorkflows(key);
  },
  { immediate: true }
);

async function handleCreate() {
  const name = newName.value.trim();
  if (!name) return;
  creating.value = true;
  const res = await createTaskType(props.projectKey, { name, color: newColor.value });
  creating.value = false;
  if (res.success) {
    toast.success("Task type created");
    newName.value = "";
    showCreateForm.value = false;
  } else {
    toast.error(res.error || "Failed to create task type");
  }
}

async function handleRename(type: TaskType, event: Event) {
  const input = event.target as HTMLInputElement;
  const name = input.value.trim();
  if (!name || name === type.name) {
    input.value = type.name;
    return;
  }
  const res = await updateTaskType(props.projectKey, type.id, { name });
  if (!res.success) {
    input.value = type.name;
    toast.error(res.error || "Failed to rename task type");
  }
}

async function handleColor(type: TaskType, event: Event) {
  const color = (event.target as HTMLInputElement).value;
  if (color === type.color) return;
  const res = await updateTaskType(props.projectKey, type.id, { color });
  if (!res.success) {
    selectEpoch.value++;
    toast.error(res.error || "Failed to update colour");
  }
}

async function handleWorkflow(type: TaskType, value: unknown) {
  const workflowId = value === DEFAULT_WORKFLOW ? null : String(value);
  if (workflowId === type.workflow_id) return;
  const res = await updateTaskType(props.projectKey, type.id, { workflow_id: workflowId });
  if (!res.success) {
    toast.error(res.error || "Failed to change workflow");
    // The cache still holds the old mapping; re-render the select from it.
    selectEpoch.value++;
  }
}

async function handleDelete(type: TaskType) {
  if (!confirm(`Delete task type "${type.name}"?`)) return;
  deletingId.value = type.id;
  const res = await deleteTaskType(props.projectKey, type.id);
  deletingId.value = null;
  if (res.success) {
    toast.success("Task type deleted");
  } else {
    toast.error(res.error || "Failed to delete task type");
  }
}
</script>

<template>
  <div class="space-y-6">
    <div class="flex flex-wrap items-center justify-between gap-3">
      <div>
        <h3 class="font-semibold">Task types</h3>
        <p class="text-sm text-muted-foreground">
          Categorise tasks and give each type its own workflow
        </p>
      </div>
      <Button v-if="isAdmin && !showCreateForm" size="sm" @click="showCreateForm = true">
        <Plus class="mr-1.5 size-4" />
        Add Type
      </Button>
    </div>

    <Card v-if="showCreateForm" class="border-dashed">
      <CardContent class="pt-6">
        <form class="flex flex-wrap items-center gap-2" @submit.prevent="handleCreate">
          <input
            v-model="newColor"
            type="color"
            aria-label="Task type colour"
            class="size-8 cursor-pointer rounded border bg-transparent p-0.5"
            :disabled="creating"
          />
          <Input
            v-model="newName"
            placeholder="Type name (e.g. Bug)"
            class="max-w-xs flex-1"
            :disabled="creating"
          />
          <Button type="submit" size="sm" :disabled="creating || !newName.trim()">
            <Loader2 v-if="creating" class="mr-1.5 size-4 animate-spin" />
            Create
          </Button>
          <Button type="button" variant="outline" size="sm" :disabled="creating" @click="showCreateForm = false">
            Cancel
          </Button>
        </form>
      </CardContent>
    </Card>

    <div v-if="rows.length === 0" class="py-8 text-center text-sm text-muted-foreground">
      No task types yet.
    </div>
    <div v-else class="space-y-2">
      <div
        v-for="type in rows"
        :key="`${type.id}-${selectEpoch}`"
        class="flex flex-wrap items-center gap-3 rounded-lg border px-3 py-2"
      >
        <input
          v-if="isAdmin"
          type="color"
          aria-label="Task type colour"
          class="size-6 shrink-0 cursor-pointer rounded border bg-transparent p-0"
          :value="type.color"
          @change="handleColor(type, $event)"
        />
        <span v-else class="size-3 shrink-0 rounded-full" :style="{ backgroundColor: type.color }" />

        <Input
          v-if="isAdmin"
          :default-value="type.name"
          aria-label="Task type name"
          class="h-8 max-w-48"
          @blur="handleRename(type, $event)"
          @keydown.enter.prevent="($event.target as HTMLInputElement).blur()"
        />
        <span v-else class="font-medium">{{ type.name }}</span>

        <span class="text-xs text-muted-foreground">
          {{ type.task_count }} task{{ type.task_count === 1 ? "" : "s" }}
        </span>

        <div class="ml-auto flex items-center gap-2">
          <Select
            :model-value="type.workflow_id ?? DEFAULT_WORKFLOW"
            :disabled="!isAdmin"
            @update:model-value="handleWorkflow(type, $event)"
          >
            <SelectTrigger class="w-48" aria-label="Workflow">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem :value="DEFAULT_WORKFLOW">Default workflow</SelectItem>
              <SelectItem v-for="w in workflows" :key="w.id" :value="w.id">
                {{ w.name }}
              </SelectItem>
            </SelectContent>
          </Select>
          <Button
            v-if="isAdmin"
            variant="ghost"
            size="icon"
            aria-label="Delete task type"
            class="size-8 text-destructive hover:text-destructive"
            :disabled="deletingId === type.id"
            @click="handleDelete(type)"
          >
            <Loader2 v-if="deletingId === type.id" class="size-4 animate-spin" />
            <Trash2 v-else class="size-4" />
          </Button>
        </div>
      </div>
    </div>
  </div>
</template>
