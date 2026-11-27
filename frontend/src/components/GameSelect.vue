<script setup lang="ts">
import { computed } from 'vue';

// The themed select. Options are values, or {value, label} when they differ.
const props = defineProps<{ options: (string | { value: string; label: string })[] }>();
const model = defineModel<string>();
const items = computed(() => props.options.map((o) => (typeof o === 'string' ? { value: o, label: o } : o)));
</script>

<template>
  <select
    v-model="model"
    class="game-select"
  >
    <option
      v-for="o in items"
      :key="o.value"
      :value="o.value"
    >
      {{ o.label }}
    </option>
  </select>
</template>
