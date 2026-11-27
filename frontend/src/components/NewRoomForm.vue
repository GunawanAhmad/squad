<script setup lang="ts">
import { computed, ref } from 'vue';
import { api } from '../api';
import { discretionBand } from '../labels';
import GameButton from './GameButton.vue';
import type { Character, Room } from '../types';

const props = defineProps<{ chars: Character[] }>();
const emit = defineEmits<{ created: [Room] }>();

const name = ref('');
const selected = ref<string[]>([]);
const creating = ref(false);
const error = ref('');

// Names that more than one character has get their tagline to tell them apart.
const dupNames = computed(() => {
  const seen = new Map<string, number>();
  for (const c of props.chars) seen.set(c.name, (seen.get(c.name) ?? 0) + 1);
  return new Set([...seen].filter(([, n]) => n > 1).map(([n]) => n));
});

// Used when the name is left blank: "Ria, Bob, Claude".
const defaultName = computed(() =>
  props.chars.filter((c) => selected.value.includes(c.id)).map((c) => c.name).join(', ').slice(0, 60),
);

function toggle(id: string) {
  selected.value = selected.value.includes(id) ? selected.value.filter((x) => x !== id) : [...selected.value, id];
}

async function create() {
  if (selected.value.length < 2) return;
  creating.value = true;
  error.value = '';
  try {
    const room = await api<Room>('/api/rooms', {
      method: 'POST',
      body: JSON.stringify({ name: name.value.trim() || defaultName.value, members: selected.value }),
    });
    name.value = '';
    selected.value = [];
    emit('created', room);
  } catch (err) {
    error.value = (err as Error).message;
  } finally {
    creating.value = false;
  }
}
</script>

<template>
  <form
    class="stack"
    @submit.prevent="create"
  >
    <p class="muted">
      Everyone in a room hears your messages and each other's replies. What each one repeats about you depends on its discretion.
    </p>
    <div
      class="chips"
      role="group"
      aria-labelledby="room-members"
    >
      <span
        id="room-members"
        class="label"
      >Members · pick two or more</span>
      <button
        v-for="c in chars"
        :key="c.id"
        type="button"
        class="chip"
        :style="{ '--accent': c.ui.accentColor }"
        :aria-pressed="selected.includes(c.id)"
        :title="`${c.ui.tagline} · discretion ${c.discretion}/10: ${discretionBand(c.discretion)}`"
        @click="toggle(c.id)"
      >
        <span class="dot" />
        {{ c.name }}<span
          v-if="dupNames.has(c.name)"
          class="muted"
        >· {{ c.ui.tagline }}</span>
      </button>
    </div>
    <label class="field">
      <span class="label">Name <span class="muted">· optional</span></span>
      <input
        v-model="name"
        type="text"
        maxlength="60"
        :placeholder="defaultName || 'Named after its members if left blank'"
      >
    </label>
    <div class="dialog-actions">
      <span
        v-if="selected.length === 1"
        class="hint"
      >Pick one more</span>
      <GameButton
        variant="primary"
        :disabled="creating || selected.length < 2"
      >
        {{ creating ? 'Creating…' : 'Create room' }}
      </GameButton>
    </div>
    <p
      v-if="error"
      class="hint error"
      role="alert"
    >
      {{ error }}
    </p>
  </form>
</template>
