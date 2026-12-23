<script setup lang="ts">
import { Loader2, MoreHorizontal, Pencil, Plus, Star, Trash2 } from "lucide-vue-next";
import { toast } from "vue-sonner";
import type { TaskType, WorkflowSummary } from "~/types";

const props = defineProps<{ projectKey: string }>();

const NO_COPY = "__none__";

const route = useRoute();
const router = useRouter();
const { summaries, listWorkflows, createWorkflow, saveWorkflowById, setDefaultWorkflow, deleteWorkflow } =
  useWorkflow();
const { types, listTaskTypes } = useTaskTypes();

const loading = ref(false);
const busyId = ref<string | null>(null);
const creatingFirst = ref(false);

const list = computed(() => summaries[props.projectKey]);
const workflows = computed(() => list.value ?? []);
const selectedId = computed(() => (typeof route.query.workflow === "string" ? route.query.workflow : undefined));

// Chips come from the list entries, which are refreshed whenever a type changes.
const typeById = computed(() => new Map((types[props.projectKey] ?? []).map((t) => [t.id, t])));
function typesOf(w: WorkflowSummary): TaskType[] {
  return w.task_type_ids.map((id) => typeById.value.get(id)).filter((t): t is TaskType => !!t);
}

watch(
  () => props.projectKey,
  async (key) => {
    loading.value = !summaries[key];
    const [res] = await Promise.all([listWorkflows(key, true), listTaskTypes(key)]);
    loading.value = false;
    if (!res.success) toast.error(res.error || "Failed to load workflows");
  },
  { immediate: true }
);

// Resolves to false when the editor's unsaved-changes guard cancels the switch.
async function select(id: string | undefined) {
  if (id === selectedId.value) return true;
  const failure = await router.replace({ query: { ...route.query, workflow: id } });
  return !failure;
}

// A missing or unknown ?workflow= falls back to the default (or first) workflow.
watch(
  [list, selectedId],
  ([l, id]) => {
    if (!l || route.query.tab !== "workflow" || l.some((w) => w.id === id)) return;
    void select((l.find((w) => w.is_default) ?? l[0])?.id);
  },
  { immediate: true }
);

async function createFirst() {
  creatingFirst.value = true;
  const res = await createWorkflow(props.projectKey, { name: "Default" });
  creatingFirst.value = false;
  if (!res.success || !res.data) {
    toast.error(res.error || "Failed to create workflow");
    return;
  }
  await select(res.data.id);
}

// One dialog serves "New workflow" and "Rename".
const dialogOpen = ref(false);
const dialogTarget = ref<WorkflowSummary | null>(null);
const dialogName = ref("");
const dialogCopyFrom = ref<string>(NO_COPY);
const dialogSaving = ref(false);

// The row's menu trigger, where focus goes back when the dialog closes.
let menuTrigger: HTMLElement | null = null;

// Runs a menu action once the menu has closed, so its focus trap and outside-pointer lock are gone
// before a dialog or confirm() takes over.
function fromMenu(w: WorkflowSummary, action: (w: WorkflowSummary) => unknown) {
  menuTrigger = document.querySelector<HTMLElement>(`[data-workflow-actions="${w.id}"]`);
  setTimeout(() => void action(w), 0);
}

function onDialogCloseAutoFocus(event: Event) {
  if (!menuTrigger?.isConnected) return;
  event.preventDefault();
  menuTrigger.focus();
}

function openCreate() {
  menuTrigger = null;
  dialogTarget.value = null;
  dialogName.value = "";
  dialogCopyFrom.value = NO_COPY;
  dialogOpen.value = true;
}

function openRename(w: WorkflowSummary) {
  dialogTarget.value = w;
  dialogName.value = w.name;
  dialogOpen.value = true;
}

async function submitDialog() {
  const name = dialogName.value.trim();
  if (!name) return;
  const target = dialogTarget.value;
  if (target && name === target.name) {
    dialogOpen.value = false;
    return;
  }
  dialogSaving.value = true;
  const res = target
    ? await saveWorkflowById(props.projectKey, target.id, { name })
    : await createWorkflow(props.projectKey, {
        name,
        copy_from_id: dialogCopyFrom.value === NO_COPY ? undefined : dialogCopyFrom.value,
      });
  dialogSaving.value = false;
  if (!res.success || !res.data) {
    toast.error(res.error || (target ? "Failed to rename workflow" : "Failed to create workflow"));
    return;
  }
  dialogOpen.value = false;
  if (target) {
    toast.success("Workflow renamed");
  } else {
    toast.success("Workflow created");
    await select(res.data.id);
  }
}

async function makeDefault(w: WorkflowSummary) {
  busyId.value = w.id;
  const res = await setDefaultWorkflow(props.projectKey, w.id);
  busyId.value = null;
  if (res.success) toast.success(`"${w.name}" is now the default workflow`);
  else toast.error(res.error || "Failed to set the default workflow");
}

async function remove(w: WorkflowSummary) {
  if (!confirm(`Delete workflow "${w.name}"? Its states' rules and transitions are lost.`)) return;
  busyId.value = w.id;
  const res = await deleteWorkflow(props.projectKey, w.id);
  busyId.value = null;
  if (res.success) toast.success("Workflow deleted");
  else toast.error(res.error || "Failed to delete workflow");
}
</script>

<template>
  <div v-if="loading" class="flex h-32 w-full items-center justify-center xl:w-60 xl:shrink-0">
    <Loader2 class="size-5 animate-spin text-muted-foreground" />
  </div>

  <div
    v-else-if="list && workflows.length === 0"
    class="flex w-full flex-col items-center gap-3 rounded-lg border border-dashed px-6 py-12 text-center"
  >
    <h2 class="text-lg font-semibold">No workflows yet</h2>
    <p class="max-w-md text-sm text-muted-foreground">
      A workflow decides which state changes are allowed and who can make them. The first one becomes the project's
      default; later ones can be given to task types.
    </p>
    <Button size="sm" class="gap-1.5" :disabled="creatingFirst" @click="createFirst">
      <Loader2 v-if="creatingFirst" class="size-3.5 animate-spin" />
      <Plus v-else class="size-3.5" />
      Create workflow
    </Button>
  </div>

  <div v-else-if="list" class="w-full space-y-2 xl:w-60 xl:shrink-0">
    <div class="flex items-center justify-between gap-2">
      <h3 class="text-sm font-semibold">Workflows</h3>
      <Button size="sm" variant="outline" class="h-7 gap-1 px-2" @click="openCreate">
        <Plus class="size-3.5" />
        New
      </Button>
    </div>

    <ul class="space-y-1">
      <li
        v-for="w in workflows"
        :key="w.id"
        class="group flex items-start gap-1 rounded-md border px-2 py-1.5 transition-colors"
        :class="w.id === selectedId ? 'border-primary/40 bg-muted' : 'border-transparent hover:bg-muted/60'"
      >
        <button
          type="button"
          class="min-w-0 flex-1 space-y-1 text-left"
          :aria-current="w.id === selectedId ? 'true' : undefined"
          @click="select(w.id)"
        >
          <span class="flex items-center gap-1.5">
            <span
              class="size-2 shrink-0 rounded-full"
              :class="w.enabled ? 'bg-emerald-500' : 'bg-muted-foreground/30'"
              :title="w.enabled ? 'Enforced' : 'Not enforced'"
            />
            <span class="sr-only">{{ w.enabled ? "Enforced" : "Not enforced" }}</span>
            <span class="truncate text-sm font-medium">{{ w.name }}</span>
            <Badge v-if="w.is_default" variant="secondary" class="px-1.5 py-0 text-[10px]">Default</Badge>
          </span>
          <span v-if="typesOf(w).length" class="flex flex-wrap gap-1">
            <span
              v-for="t in typesOf(w)"
              :key="t.id"
              class="inline-flex max-w-full items-center gap-1 rounded-full border px-1.5 text-[11px] text-muted-foreground"
            >
              <span class="size-1.5 shrink-0 rounded-full" :style="{ backgroundColor: t.color }" />
              <span class="truncate">{{ t.name }}</span>
            </span>
          </span>
          <span v-else-if="w.is_default" class="block text-[11px] text-muted-foreground">Tasks with no type</span>
        </button>

        <Loader2 v-if="busyId === w.id" class="mt-1 size-4 shrink-0 animate-spin text-muted-foreground" />
        <DropdownMenu v-else>
          <DropdownMenuTrigger as-child>
            <Button
              variant="ghost"
              size="icon"
              class="size-6 shrink-0"
              :aria-label="`Actions for ${w.name}`"
              :data-workflow-actions="w.id"
            >
              <MoreHorizontal class="size-4" />
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end" class="w-44">
            <DropdownMenuItem class="gap-2" @select="fromMenu(w, openRename)">
              <Pencil class="size-3.5" />
              Rename
            </DropdownMenuItem>
            <template v-if="!w.is_default">
              <DropdownMenuItem class="gap-2" @select="fromMenu(w, makeDefault)">
                <Star class="size-3.5" />
                Make default
              </DropdownMenuItem>
              <DropdownMenuSeparator />
              <DropdownMenuItem class="gap-2 text-destructive focus:text-destructive" @select="fromMenu(w, remove)">
                <Trash2 class="size-3.5" />
                Delete
              </DropdownMenuItem>
            </template>
          </DropdownMenuContent>
        </DropdownMenu>
      </li>
    </ul>

    <Dialog v-model:open="dialogOpen">
      <DialogContent class="sm:max-w-md" @close-auto-focus="onDialogCloseAutoFocus">
        <DialogHeader>
          <DialogTitle>{{ dialogTarget ? "Rename workflow" : "New workflow" }}</DialogTitle>
          <DialogDescription v-if="!dialogTarget">
            Start from the suggested chain of states, or copy another workflow's transitions and rules. New workflows
            are not enforced until you turn them on.
          </DialogDescription>
        </DialogHeader>
        <form class="space-y-4" @submit.prevent="submitDialog">
          <div class="space-y-2">
            <Label for="workflow_name">Name</Label>
            <Input
              id="workflow_name"
              v-model="dialogName"
              placeholder="Bug workflow"
              maxlength="100"
              :disabled="dialogSaving"
            />
          </div>
          <div v-if="!dialogTarget" class="space-y-2">
            <Label for="workflow_copy_from">Copy from</Label>
            <Select v-model="dialogCopyFrom" :disabled="dialogSaving">
              <SelectTrigger id="workflow_copy_from" class="w-full">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem :value="NO_COPY">Nothing (suggested chain)</SelectItem>
                <SelectItem v-for="w in workflows" :key="w.id" :value="w.id">{{ w.name }}</SelectItem>
              </SelectContent>
            </Select>
          </div>
          <DialogFooter>
            <Button type="button" variant="outline" :disabled="dialogSaving" @click="dialogOpen = false">
              Cancel
            </Button>
            <Button type="submit" :disabled="dialogSaving || !dialogName.trim()">
              <Loader2 v-if="dialogSaving" class="mr-1.5 size-4 animate-spin" />
              {{ dialogTarget ? "Rename" : "Create" }}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  </div>
</template>
