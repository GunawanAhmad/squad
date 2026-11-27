<script setup lang="ts">
import { ref } from 'vue';
import AppIcon from './AppIcon.vue';

// A modal: centered, or a drawer from the right with `side`. Escape, the close
// button and a click on the backdrop close it.
defineProps<{ title: string; side?: boolean; wide?: boolean }>();
const emit = defineEmits<{ close: [] }>();
const el = ref<HTMLDialogElement>();
let downOnBackdrop = false; // a drag that starts inside and ends outside is not a backdrop click
const onDown = (e: MouseEvent) => { downOnBackdrop = e.target === e.currentTarget; };
const onClick = (e: MouseEvent) => { if (downOnBackdrop && e.target === e.currentTarget) el.value?.close(); };

defineExpose({ open: () => el.value?.showModal(), close: () => el.value?.close() });
</script>

<template>
  <dialog
    ref="el"
    class="dialog"
    :class="{ side, wide }"
    :aria-label="title"
    @mousedown="onDown"
    @click="onClick"
    @close="emit('close')"
  >
    <div class="dialog-body">
      <h2 class="dialog-title">
        {{ title }}
      </h2>
      <slot />
    </div>
    <!-- After the body in the DOM so opening focuses the first field, not this. -->
    <button
      type="button"
      class="icon-btn dialog-close"
      aria-label="Close"
      @click="el?.close()"
    >
      <AppIcon name="close" />
    </button>
  </dialog>
</template>
