<script setup lang="ts">
import { nextTick } from 'vue';

// A tab strip (WAI-ARIA tabs). The panels are the caller's: give each
// id `${idPrefix}-panel-${tab.id}` and aria-labelledby `${idPrefix}-tab-${tab.id}`.
const props = defineProps<{ tabs: readonly { id: string; label: string }[]; idPrefix: string; label: string }>();
const model = defineModel<string>({ required: true });

function onKey(e: KeyboardEvent) {
  const step = { ArrowRight: 1, ArrowLeft: -1 }[e.key];
  if (!step) return;
  e.preventDefault();
  const n = props.tabs.length;
  const next = props.tabs[(props.tabs.findIndex((t) => t.id === model.value) + step + n) % n];
  model.value = next.id;
  void nextTick(() => document.getElementById(`${props.idPrefix}-tab-${next.id}`)?.focus());
}
</script>

<template>
  <div
    class="tabs"
    role="tablist"
    :aria-label="label"
    @keydown="onKey"
  >
    <button
      v-for="t in tabs"
      :id="`${idPrefix}-tab-${t.id}`"
      :key="t.id"
      type="button"
      role="tab"
      :aria-selected="model === t.id"
      :aria-controls="`${idPrefix}-panel-${t.id}`"
      :tabindex="model === t.id ? 0 : -1"
      @click="model = t.id"
    >
      {{ t.label }}
    </button>
  </div>
</template>
