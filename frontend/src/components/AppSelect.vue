<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref } from 'vue';

// The themed select. Options are values, or {value, label} when they differ.
// searchable opens a filter box instead of the native list: OpenRouter alone
// can list 300 or more models.
const props = defineProps<{ options: (string | { value: string; label: string })[]; searchable?: boolean }>();
const model = defineModel<string>();
const emit = defineEmits<{ change: [value: string] }>();
defineOptions({ inheritAttrs: false });

const items = computed(() => props.options.map((o) => (typeof o === 'string' ? { value: o, label: o } : o)));
const open = ref(false);
const query = ref('');
const box = ref<HTMLElement | null>(null);
const search = ref<HTMLInputElement | null>(null);

const current = computed(() => items.value.find((o) => o.value === model.value)?.label ?? model.value ?? 'Select…');
const shown = computed(() => {
  const q = query.value.trim().toLowerCase();
  if (!q) return items.value;
  return items.value.filter((o) => o.label.toLowerCase().includes(q) || o.value.toLowerCase().includes(q));
});

function toggle() {
  if (!props.searchable) return;
  open.value = !open.value;
  if (open.value) {
    query.value = '';
    void nextTick(() => search.value?.focus());
  }
}

function choose(value: string) {
  model.value = value;
  open.value = false;
  emit('change', value);
}

// The native select updates the model before it tells the parent, so a
// @change handler reads the new value (as it did before this component could
// open a filter box).
function onSelect(e: Event) {
  const value = (e.target as HTMLSelectElement).value;
  model.value = value;
  emit('change', value);
}

function close() {
  open.value = false;
}

// A click anywhere else closes the list, like a native select.
function onPointer(e: PointerEvent) {
  if (open.value && box.value && !box.value.contains(e.target as Node)) close();
}

onMounted(() => document.addEventListener('pointerdown', onPointer));
onBeforeUnmount(() => document.removeEventListener('pointerdown', onPointer));
</script>

<template>
  <select
    v-if="!searchable"
    :value="model ?? ''"
    v-bind="$attrs"
    class="app-select"
    @change="onSelect"
  >
    <option
      v-for="o in items"
      :key="o.value"
      :value="o.value"
    >
      {{ o.label }}
    </option>
  </select>

  <div
    v-else
    ref="box"
    class="select-search"
  >
    <button
      type="button"
      v-bind="$attrs"
      class="select-search-trigger"
      aria-haspopup="listbox"
      :aria-expanded="open"
      @click="toggle"
      @keydown.esc="close"
    >
      <span class="select-search-label">{{ current }}</span>
      <span
        class="select-search-arrow"
        aria-hidden="true"
      >▾</span>
    </button>
    <div
      v-if="open"
      class="select-search-menu"
    >
      <input
        ref="search"
        v-model="query"
        type="search"
        class="select-search-input"
        placeholder="Search…"
        aria-label="Search options"
        @keydown.esc="close"
      >
      <ul
        class="select-search-options"
        role="listbox"
      >
        <li
          v-for="o in shown"
          :key="o.value"
        >
          <button
            type="button"
            role="option"
            :aria-selected="o.value === model"
            @click="choose(o.value)"
          >
            <span>{{ o.label }}</span>
            <span
              v-if="o.label !== o.value"
              class="select-search-value"
            >{{ o.value }}</span>
          </button>
        </li>
        <li
          v-if="!shown.length"
          class="select-search-empty"
        >
          No matches.
        </li>
      </ul>
    </div>
  </div>
</template>

<style scoped>
@reference "../style.css";

.select-search { @apply relative w-full max-w-90; }
.select-search-trigger {
  @apply flex items-center justify-between gap-2 w-full h-9 min-w-0 px-3 py-0 border border-line-strong rounded-md bg-ink/3 text-soft cursor-pointer;
  @apply font-body font-medium text-[13px] leading-[normal];
}
.select-search-trigger:hover { @apply border-accent/50 bg-hover text-text; }
.select-search-label { @apply truncate; }
.select-search-arrow { @apply text-muted text-[10px]; }
.select-search-menu {
  @apply absolute z-20 top-[calc(100%+4px)] left-0 w-[max(100%,280px)] p-1.5 border border-line rounded-[12px] bg-surface shadow-[0_12px_32px_#000a];
}
.select-search-input { @apply w-full; }
.select-search-options { @apply max-h-70 mt-1.5 mx-0 mb-0 p-0 overflow-y-auto list-none; }
.select-search-options button {
  @apply flex items-baseline justify-between gap-3 w-full px-2.5 py-1.75 border-0 rounded-[8px] bg-transparent text-text text-left cursor-pointer;
  font: inherit;
}
.select-search-options button:is(:hover, :focus-visible) { @apply outline-none bg-hover; }
.select-search-options button[aria-selected="true"] { @apply text-accent; }
.select-search-value { @apply text-muted text-[12px]; }
.select-search-empty { @apply px-2.5 py-1.75 text-muted text-[13px]; }
</style>
