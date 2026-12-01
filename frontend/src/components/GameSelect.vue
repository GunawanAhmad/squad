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
    class="game-select"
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
.select-search { position: relative; width: 100%; max-width: 360px; }
.select-search-trigger {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  width: 100%;
  height: 36px;
  min-width: 0;
  padding: 0 12px;
  border: 1px solid var(--border-strong);
  border-radius: var(--r-md);
  background: rgb(var(--ink) / .03);
  color: var(--soft);
  font: 500 13px var(--body);
  cursor: pointer;
}
.select-search-trigger:hover { border-color: color-mix(in oklab, var(--accent) 50%, transparent); background: var(--hover); color: var(--text); }
.select-search-label { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.select-search-arrow { color: var(--muted); font-size: 10px; }
.select-search-menu {
  position: absolute;
  z-index: 20;
  top: calc(100% + 4px);
  left: 0;
  width: max(100%, 280px);
  padding: 6px;
  border: 1px solid var(--border);
  border-radius: 12px;
  background: var(--surface);
  box-shadow: 0 12px 32px #000a;
}
.select-search-input { width: 100%; }
.select-search-options { max-height: 280px; margin: 6px 0 0; padding: 0; overflow-y: auto; list-style: none; }
.select-search-options button {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  gap: 12px;
  width: 100%;
  padding: 7px 10px;
  border: 0;
  border-radius: 8px;
  background: none;
  color: var(--text);
  font: inherit;
  text-align: left;
  cursor: pointer;
}
.select-search-options button:is(:hover, :focus-visible) { outline: none; background: var(--hover); }
.select-search-options button[aria-selected="true"] { color: var(--accent); }
.select-search-value { color: var(--muted); font-size: 12px; }
.select-search-empty { padding: 7px 10px; color: var(--muted); font-size: 13px; }
</style>
