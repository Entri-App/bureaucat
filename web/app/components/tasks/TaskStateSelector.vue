<script setup lang="ts">
import { Circle, CircleDot, CheckCircle2, XCircle, Clock, ChevronDown, Lock, Check } from "lucide-vue-next";
import type { ProjectState, WorkflowTaskRef } from "~/types";

const props = withDefaults(
  defineProps<{
    states: ProjectState[];
    modelValue: string;
    disabled?: boolean;
    compact?: boolean;
    dense?: boolean;
    // When set, states the task's workflow doesn't allow are disabled.
    task?: WorkflowTaskRef;
  }>(),
  { compact: false, dense: false }
);

const emit = defineEmits<{
  "update:modelValue": [value: string];
}>();

const open = ref(false);

const currentState = computed(() => props.states.find((s) => s.id === props.modelValue));

const { workflowForTask } = useWorkflow();
const { types, listTaskTypes } = useTaskTypes();
const { user } = useAuth();
watch(
  () => props.task?.project_key,
  (key) => {
    if (key) listTaskTypes(key);
  },
  { immediate: true }
);
// Follows the task's own workflow (its type's, else the project default).
const allowed = computed(() => {
  const task = props.task;
  if (!task) return null;
  const wf = workflowForTask(task.project_key, task, types[task.project_key] ?? []);
  return allowedTargetStateIds(wf, task, user.value?.id);
});

function getStateIcon(stateType: string) {
  switch (stateType) {
    case "backlog":
      return Clock;
    case "unstarted":
      return Circle;
    case "started":
      return CircleDot;
    case "completed":
      return CheckCircle2;
    case "cancelled":
      return XCircle;
    default:
      return Circle;
  }
}

// Group states by type
const groupedStates = computed(() => {
  const groups: Record<string, ProjectState[]> = {
    backlog: [],
    unstarted: [],
    started: [],
    completed: [],
    cancelled: [],
  };
  for (const state of props.states) {
    if (groups[state.state_type]) {
      groups[state.state_type].push(state);
    }
  }
  return groups;
});

function select(state: ProjectState) {
  open.value = false;
  if (state.id !== props.modelValue) emit("update:modelValue", state.id);
}
</script>

<template>
  <Popover v-model:open="open">
    <PopoverTrigger as-child>
      <Button
        :variant="compact ? 'ghost' : 'outline'"
        role="combobox"
        :class="[
          compact ? 'h-auto gap-1.5 px-0 py-0 font-medium hover:bg-transparent' : 'justify-between',
          dense && 'gap-1 text-xs',
        ]"
        :disabled="disabled"
      >
        <span class="flex items-center" :class="dense ? 'gap-1' : 'gap-1.5'">
          <component
            :is="getStateIcon(currentState?.state_type || 'backlog')"
            :class="dense ? 'size-3.5 stroke-[2.5]' : compact ? 'size-5 stroke-[2.5]' : 'size-4'"
            :style="{ color: currentState?.color }"
          />
          {{ currentState?.name || "Select state" }}
        </span>
        <ChevronDown :class="dense ? 'size-3 opacity-50' : 'size-3.5 opacity-50'" />
      </Button>
    </PopoverTrigger>
    <PopoverContent align="end" class="w-56 p-0">
      <Command>
        <CommandInput placeholder="Search states..." />
        <CommandList>
          <CommandEmpty>No state found.</CommandEmpty>
          <template v-for="(group, type) in groupedStates" :key="type">
            <CommandGroup v-if="group.length > 0" :heading="type" class="[&_[data-slot=command-group-heading]]:uppercase">
              <CommandItem
                v-for="state in group"
                :key="state.id"
                :value="`${state.name} ${state.id}`"
                :disabled="!!allowed && !allowed.has(state.id)"
                @select="select(state)"
              >
                <component
                  :is="getStateIcon(state.state_type)"
                  class="size-4"
                  :style="{ color: state.color }"
                />
                <span class="truncate">{{ state.name }}</span>
                <Check v-if="state.id === modelValue" class="ml-auto size-3.5" />
                <Lock
                  v-else-if="allowed && !allowed.has(state.id)"
                  class="ml-auto size-3.5 text-muted-foreground"
                  aria-label="Not allowed by this task's workflow"
                />
              </CommandItem>
            </CommandGroup>
          </template>
        </CommandList>
      </Command>
    </PopoverContent>
  </Popover>
</template>
