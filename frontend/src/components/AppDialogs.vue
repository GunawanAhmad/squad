<script setup lang="ts">
import { nextTick, ref, watch } from 'vue';
import { asking, dismiss, toasts } from '../ui';
import GameButton from './GameButton.vue';
import AppIcon from './AppIcon.vue';

// Renders ui.ts: the confirm dialog and the toast stack.
const el = ref<HTMLDialogElement>();

watch(asking, (a) => { if (a) void nextTick(() => el.value?.showModal()); });

function answer(ok: boolean) {
  const a = asking.value;
  if (!a) return;
  asking.value = null;
  el.value?.close();
  a.resolve(ok);
}
</script>

<template>
  <dialog
    ref="el"
    class="dialog confirm"
    :aria-label="asking?.title"
    @close="answer(false)"
  >
    <form
      v-if="asking"
      class="dialog-body"
      @submit.prevent="answer(true)"
    >
      <h2 class="dialog-title">
        {{ asking.title }}
      </h2>
      <p
        v-if="asking.body"
        class="muted pre"
      >
        {{ asking.body }}
      </p>
      <div class="dialog-actions">
        <GameButton
          type="button"
          variant="ghost"
          @click="answer(false)"
        >
          Cancel
        </GameButton>
        <GameButton
          :variant="asking.danger ? 'danger' : 'primary'"
          autofocus
        >
          {{ asking.confirm }}
        </GameButton>
      </div>
    </form>
  </dialog>

  <div
    class="toasts"
    aria-live="polite"
  >
    <div
      v-for="t in toasts"
      :key="t.id"
      class="toast"
      :class="t.kind"
      :role="t.kind === 'error' ? 'alert' : undefined"
    >
      <span class="toast-text">{{ t.text }}</span>
      <button
        v-if="t.action"
        type="button"
        class="toast-action"
        @click="t.action.run(); dismiss(t.id)"
      >
        {{ t.action.label }}
      </button>
      <button
        type="button"
        class="icon-btn"
        aria-label="Dismiss"
        @click="dismiss(t.id)"
      >
        <AppIcon
          name="close"
          :size="14"
        />
      </button>
    </div>
  </div>
</template>
