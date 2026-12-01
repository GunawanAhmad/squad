<script setup lang="ts">
// The app's button. Default is secondary; ghost has no border; danger is for
// deletes. Add class "icon" for a square icon-only button (give it aria-label).
defineProps<{ variant?: 'primary' | 'ghost' | 'danger' }>();
</script>

<template>
  <button
    class="btn"
    :class="variant"
  >
    <slot />
  </button>
</template>
