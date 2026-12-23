<script setup lang="ts">
import type { TaskTypeInfo } from "~/types";

const props = withDefaults(
  defineProps<{
    types: TaskTypeInfo[];
    modelValue: string | null;
    disabled?: boolean;
    id?: string;
    // Borderless trigger for property sidebars.
    compact?: boolean;
    dense?: boolean;
  }>(),
  { compact: false, dense: false }
);

const emit = defineEmits<{
  "update:modelValue": [value: string | null];
}>();

// reka-ui Select reserves the empty string, so "No type" needs a sentinel.
const NO_TYPE = "__none__";

const value = computed({
  get: () => props.modelValue ?? NO_TYPE,
  set: (v: string) => {
    const id = v === NO_TYPE ? null : v;
    if (id !== props.modelValue) emit("update:modelValue", id);
  },
});

const current = computed(() => props.types.find((t) => t.id === props.modelValue));
</script>

<template>
  <Select v-model="value" :disabled="disabled">
    <SelectTrigger
      :id="id"
      :size="dense ? 'sm' : 'default'"
      :class="
        compact
          ? ['h-auto! gap-1.5 border-0 bg-transparent! px-0 py-0 font-medium shadow-none', dense && 'text-xs']
          : 'w-full'
      "
    >
      <span class="flex min-w-0 items-center gap-1.5">
        <span
          class="shrink-0 rounded-full"
          :class="[dense ? 'size-2' : 'size-2.5', !current && 'border border-muted-foreground/50']"
          :style="current ? { backgroundColor: current.color } : undefined"
        />
        <span class="truncate" :class="!current && 'text-muted-foreground'">
          {{ current?.name ?? "No type" }}
        </span>
      </span>
    </SelectTrigger>
    <SelectContent>
      <SelectItem :value="NO_TYPE">
        <span class="size-2.5 shrink-0 rounded-full border border-muted-foreground/50" />
        No type
      </SelectItem>
      <SelectItem v-for="t in types" :key="t.id" :value="t.id">
        <span class="size-2.5 shrink-0 rounded-full" :style="{ backgroundColor: t.color }" />
        {{ t.name }}
      </SelectItem>
    </SelectContent>
  </Select>
</template>
