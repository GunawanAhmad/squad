<script setup lang="ts">
import { computed, onMounted, ref } from 'vue';
import { api } from '../api';
import { readable } from '../color';
import { discretionBand } from '../labels';
import { DOLL_OPTIONS, SKIN, dollURL, normalizeDoll, type Doll } from '../paperDoll';
import { ask } from '../ui';
import GameButton from './GameButton.vue';
import GameSelect from './GameSelect.vue';
import type { Character, CharacterDraft } from '../types';

// Makes a character (describe → review the draft → save) or, with editId,
// edits one made in the app. Both end in the same review form.
const props = defineProps<{ chars: Character[]; editId?: string }>();
const emit = defineEmits<{ saved: [Character]; cancel: [] }>();

// Only what any non-assistant character may have; the server enforces it too.
const TOOLS = [
  { id: 'web_search', label: 'Web search' },
  { id: 'fetch_url', label: 'Read pages' },
  { id: 'remember', label: 'Remember' },
  { id: 'recall', label: 'Recall' },
  { id: 'forget', label: 'Forget' },
];

// The portrait's traits, editable after the model picks them.
const LOOK = Object.entries(DOLL_OPTIONS) as [keyof typeof DOLL_OPTIONS, readonly string[]][];
const LOOK_LABELS: Record<keyof typeof DOLL_OPTIONS, string> = {
  head: 'Head', build: 'Build', hair: 'Hair style', eyes: 'Eyes', facialHair: 'Facial hair', outfit: 'Outfit', accessory: 'Accessory',
};
const SKIN_LABELS = ['Palest', 'Light', 'Tan', 'Brown', 'Dark', 'Darkest'];
const HAIR_COLORS = ['#2b2230', '#3b2a20', '#7a4a24', '#c98a3c', '#e6d3a3', '#b8b8c0', '#9a3b3b', '#3b6fb0'];
const pick = <T,>(a: readonly T[]) => a[Math.floor(Math.random() * a.length)];
function randomDoll(): Doll {
  const d = Object.fromEntries(LOOK.map(([k, opts]) => [k, pick(opts)]));
  return { ...d, head: Math.random() < 0.15 ? 'robot' : 'human', skin: Math.floor(Math.random() * SKIN.length), hairColor: pick(HAIR_COLORS) } as Doll;
}

const description = ref('');
const tools = ref<string[]>(TOOLS.map((t) => t.id));
const draft = ref<CharacterDraft | null>(null);
const busy = ref(false);
const error = ref('');

// Every model some character already offers, as the server allows.
const models = computed(() => [...new Set(props.chars.flatMap((c) => [c.model, ...(c.models ?? [])]))]);
const shownAccent = computed(() => (draft.value ? readable(draft.value.accentColor) : ''));
const sameName = computed(() => {
  const n = draft.value?.name.trim().toLowerCase();
  return n ? props.chars.find((c) => c.id !== props.editId && c.name.toLowerCase() === n) : undefined;
});

onMounted(() => {
  if (props.editId) {
    void run(async () => {
      const d = await api<CharacterDraft>(`/api/characters/${encodeURIComponent(props.editId!)}/draft`);
      draft.value = { ...d, doll: normalizeDoll(d.doll) };
    });
  }
});

function toggleTool(list: string[], id: string) {
  return list.includes(id) ? list.filter((x) => x !== id) : [...list, id];
}

async function run(fn: () => Promise<void>) {
  busy.value = true;
  error.value = '';
  try {
    await fn();
  } catch (err) {
    error.value = (err as Error).message;
  } finally {
    busy.value = false;
  }
}

const generate = () => run(async () => {
  const d = await api<CharacterDraft>('/api/characters/draft', {
    method: 'POST',
    body: JSON.stringify({ description: description.value.trim(), tools: tools.value }),
  });
  draft.value = { ...d, doll: normalizeDoll(d.doll) }; // the selects need every trait set
});

const save = () => run(async () => {
  const c = props.editId
    ? await api<Character>(`/api/characters/${encodeURIComponent(props.editId)}`, { method: 'PATCH', body: JSON.stringify(draft.value) })
    : await api<Character>('/api/characters', { method: 'POST', body: JSON.stringify(draft.value) });
  if (!props.editId) {
    draft.value = null;
    description.value = '';
  }
  emit('saved', c);
});

async function discard() {
  if (props.editId) return emit('cancel');
  if (await ask({ title: 'Discard this draft?', body: 'You can generate a new one from the same description.', confirm: 'Discard', danger: true })) draft.value = null;
}
</script>

<template>
  <form
    class="stack char-form"
    @submit.prevent="draft ? save() : generate()"
  >
    <template v-if="!draft && !editId">
      <p class="muted">
        Describe who you want to talk to. The Assistant drafts the character, and you review it before anything is saved.
      </p>
      <label class="field">
        <span class="label">Description</span>
        <textarea
          v-model="description"
          rows="3"
          maxlength="1000"
          placeholder="e.g. a retired sea captain who explains economics through storms and cargo"
        />
      </label>
      <div
        class="chips"
        role="group"
        aria-labelledby="draft-tools"
      >
        <span
          id="draft-tools"
          class="label"
        >Tools</span>
        <button
          v-for="t in TOOLS"
          :key="t.id"
          type="button"
          class="chip"
          :aria-pressed="tools.includes(t.id)"
          @click="tools = toggleTool(tools, t.id)"
        >
          {{ t.label }}
        </button>
      </div>
      <div class="dialog-actions">
        <GameButton
          variant="primary"
          :disabled="busy || !description.trim()"
        >
          {{ busy ? 'Drafting…' : 'Draft character' }}
        </GameButton>
      </div>
    </template>

    <p
      v-else-if="!draft"
      class="muted"
    >
      Loading…
    </p>

    <template v-else>
      <fieldset class="group">
        <legend class="section-title">
          Identity
        </legend>
        <div class="row">
          <label class="field grow">
            <span class="label">Name</span>
            <input
              v-model="draft.name"
              type="text"
              maxlength="40"
              required
            >
          </label>
          <label class="field">
            <span class="label">Colour</span>
            <input
              v-model="draft.accentColor"
              type="color"
            >
          </label>
        </div>
        <p
          v-if="sameName"
          class="hint warn"
        >
          {{ sameName.name }} already exists ("{{ sameName.ui.tagline }}"). Two characters with one name are hard to tell apart.
        </p>
        <p
          v-if="shownAccent !== draft.accentColor.toLowerCase()"
          class="hint"
        >
          This colour is too dark to read on the dark background, so it's shown lighter: <span :style="{ color: shownAccent }">{{ draft.name || 'Name' }}</span>
        </p>
        <div class="char-look">
          <img
            class="char-doll"
            :src="dollURL(draft.doll, 'idle', shownAccent)"
            alt="Portrait preview"
          >
          <div class="stack">
            <GameButton
              type="button"
              @click="draft.doll = randomDoll()"
            >
              Randomize look
            </GameButton>
            <details>
              <summary>Adjust look</summary>
              <div class="char-look-fields">
                <label
                  v-for="[k, opts] in LOOK"
                  :key="k"
                  class="field"
                ><span class="label">{{ LOOK_LABELS[k] }}</span>
                  <GameSelect
                    v-model="draft.doll[k]"
                    :options="[...opts]"
                  />
                </label>
                <label class="field"><span class="label">Skin</span>
                  <select v-model.number="draft.doll.skin">
                    <option
                      v-for="(_, i) in SKIN"
                      :key="i"
                      :value="i"
                    >{{ SKIN_LABELS[i] }}</option>
                  </select>
                </label>
                <label class="field"><span class="label">Hair colour</span>
                  <input
                    v-model="draft.doll.hairColor"
                    type="color"
                  >
                </label>
              </div>
            </details>
          </div>
        </div>
      </fieldset>

      <fieldset class="group">
        <legend class="section-title">
          Personality
        </legend>
        <label class="field">
          <span class="label">Tagline <span class="muted">· one line under the name</span></span>
          <input
            v-model="draft.tagline"
            type="text"
            maxlength="80"
          >
        </label>
        <label class="field">
          <span class="label">Card description</span>
          <textarea
            v-model="draft.description"
            rows="2"
            maxlength="300"
          />
        </label>
        <label class="field">
          <span class="label">Greeting <span class="muted">· shown when a chat is empty</span></span>
          <input
            v-model="draft.selectLine"
            type="text"
            maxlength="160"
          >
        </label>
        <details :open="!!editId">
          <summary>Persona (the instructions it follows)</summary>
          <label class="field">
            <span class="label muted">Memory instructions are added for you.</span>
            <textarea
              v-model="draft.persona"
              rows="7"
              maxlength="4000"
              required
            />
          </label>
        </details>
      </fieldset>

      <fieldset class="group">
        <legend class="section-title">
          Behaviour
        </legend>
        <div
          class="chips"
          role="group"
          aria-labelledby="edit-tools"
        >
          <span
            id="edit-tools"
            class="label"
          >Tools</span>
          <button
            v-for="t in TOOLS"
            :key="t.id"
            type="button"
            class="chip"
            :aria-pressed="draft.tools.includes(t.id)"
            @click="draft.tools = toggleTool(draft.tools, t.id)"
          >
            {{ t.label }}
          </button>
        </div>
        <label class="field">
          <span class="label">Model</span>
          <GameSelect
            v-model="draft.model"
            :options="models"
          />
        </label>
        <label class="field">
          <span class="label">Discretion in rooms: {{ draft.discretion }}/10</span>
          <input
            v-model.number="draft.discretion"
            type="range"
            min="0"
            max="10"
            :aria-valuetext="`${draft.discretion} of 10: ${discretionBand(draft.discretion)}`"
          >
          <span class="hint">{{ discretionBand(draft.discretion) }}</span>
        </label>
      </fieldset>

      <div class="dialog-actions">
        <GameButton
          type="button"
          variant="ghost"
          :disabled="busy"
          @click="discard"
        >
          {{ editId ? 'Cancel' : 'Discard draft' }}
        </GameButton>
        <GameButton
          variant="primary"
          :disabled="busy"
        >
          {{ busy ? 'Saving…' : editId ? 'Save changes' : 'Save character' }}
        </GameButton>
      </div>
    </template>

    <p
      v-if="error"
      class="hint error"
      role="alert"
    >
      {{ error }}
    </p>
  </form>
</template>
