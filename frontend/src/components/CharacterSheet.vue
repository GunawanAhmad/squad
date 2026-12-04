<script setup lang="ts">
import { computed, ref } from 'vue';
import { api } from '../api';
import { discretionBand, fmtDay, fmtWhen } from '../labels';
import { ask, errorToast, toast } from '../ui';
import AppDialog from './AppDialog.vue';
import CharacterPortrait from './CharacterPortrait.vue';
import AppButton from './AppButton.vue';
import AppSelect from './AppSelect.vue';
import AppIcon from './AppIcon.vue';
import NewCharacterForm from './NewCharacterForm.vue';
import type { AssistantSettings, Character, Conversation } from '../types';

// Everything about one character in one place: who it is, what it knows, its
// past chats, its settings, and edit/delete for the ones made in the app.
const props = defineProps<{ character: Character; chars: Character[]; conversationId: string }>();
const emit = defineEmits<{ open: [Conversation]; memory: [id: string]; updated: [Character]; deleted: [id: string] }>();
// An uninstall reports as deleted: either way the character leaves the roster.

const c = computed(() => props.character);
const isAssistant = computed(() => c.value.daily);
const sheet = ref<InstanceType<typeof AppDialog>>();
const editor = ref<InstanceType<typeof AppDialog>>();
const convs = ref<Conversation[]>([]);
const loading = ref(false);
const editing = ref(false);
const settings = ref<AssistantSettings | null>(null);
const form = ref({ morningAt: '08:00', eveningAt: '21:00', tz: '' });
const zones = typeof Intl.supportedValuesOf === 'function' ? Intl.supportedValuesOf('timeZone') : [];

// Empty 1:1 threads ("New chat" with nothing said) are noise, unless open now.
const shown = computed(() =>
  convs.value.filter((x) => isAssistant.value || x.preview || x.id === props.conversationId),
);

async function open() {
  sheet.value?.open();
  loading.value = true;
  try {
    convs.value = await api<Conversation[]>(`/api/conversations?characterId=${encodeURIComponent(c.value.id)}&limit=50`);
    if (isAssistant.value) {
      settings.value = await api<AssistantSettings>('/api/assistant/settings');
      form.value = { morningAt: settings.value.morningAt, eveningAt: settings.value.eveningAt, tz: settings.value.tz };
    }
  } catch (err) {
    errorToast(err);
  } finally {
    loading.value = false;
  }
}
defineExpose({ open });

function pickConv(x: Conversation) {
  sheet.value?.close();
  emit('open', x);
}

async function saveSettings() {
  try {
    const saved = await api<AssistantSettings>('/api/assistant/settings', { method: 'PUT', body: JSON.stringify(form.value) });
    settings.value = saved;
    toast(`Check-ins at ${saved.morningAt} and ${saved.eveningAt}.`);
  } catch (err) {
    errorToast(err);
  }
}

function edit() {
  editing.value = true;
  editor.value?.open();
}

function saved(updated: Character) {
  editor.value?.close();
  emit('updated', updated);
  toast(`${updated.name} saved.`);
}

async function remove() {
  const ok = await ask({
    title: `Delete ${c.value.name}?`,
    body: `${c.value.name} leaves the app. Its chats and memory stay stored but out of reach, and its id is never given to another character. This can't be undone from the app.`,
    confirm: 'Delete character',
    danger: true,
  });
  if (!ok) return;
  try {
    await api(`/api/characters/${encodeURIComponent(c.value.id)}`, { method: 'DELETE' });
    sheet.value?.close();
    emit('deleted', c.value.id);
    toast(`${c.value.name} deleted.`);
  } catch (err) {
    errorToast(err); // e.g. "Mara is in office; delete those rooms first"
  }
}

async function uninstall() {
  const ok = await ask({
    title: `Uninstall ${c.value.name}?`,
    body: `${c.value.name} leaves the app. Its chats, records and memory stay stored, and come back if you install it again from the marketplace.`,
    confirm: 'Uninstall',
    danger: true,
  });
  if (!ok) return;
  try {
    await api(`/api/marketplace/${encodeURIComponent(c.value.id)}`, { method: 'DELETE' });
    sheet.value?.close();
    emit('deleted', c.value.id);
    toast(`${c.value.name} uninstalled.`);
  } catch (err) {
    errorToast(err);
  }
}
</script>

<template>
  <AppDialog
    ref="sheet"
    :title="c.name"
    side
    :style="{ '--accent': c.ui.accentColor }"
  >
    <div class="sheet-hero">
      <CharacterPortrait
        :character="c"
        class="sheet-art"
      />
      <div class="stack">
        <p class="sheet-tagline">
          {{ c.ui.tagline }}
        </p>
        <p
          v-if="c.job?.title"
          class="muted"
        >
          {{ c.job.title }}
        </p>
        <p
          v-if="c.ui.description"
          class="muted"
        >
          {{ c.ui.description }}
        </p>
      </div>
    </div>
    <blockquote
      v-if="c.ui.selectLine"
      class="greeting-quote"
    >
      “{{ c.ui.selectLine }}”
    </blockquote>

    <dl class="facts">
      <template v-if="c.job?.description">
        <dt>Job</dt>
        <dd>{{ c.job.description }}</dd>
      </template>
      <dt>Model</dt>
      <dd>{{ c.effectiveModel }}<span v-if="c.effectiveModel !== c.model"> (own model {{ c.model }} isn't available)</span></dd>
      <dt>Discretion in rooms</dt>
      <dd>{{ c.discretion }}/10 · {{ discretionBand(c.discretion) }}</dd>
    </dl>

    <AppButton
      type="button"
      @click="sheet?.close(); emit('memory', c.id)"
    >
      <AppIcon name="memory" /> What {{ c.name }} knows about you
    </AppButton>

    <section class="stack">
      <h3 class="section-title">
        {{ isAssistant ? 'Past days' : 'Conversations' }}
      </h3>
      <p
        v-if="loading"
        class="muted"
      >
        Loading…
      </p>
      <p
        v-else-if="!shown.length"
        class="muted"
      >
        No conversations yet.
      </p>
      <ul class="conv-list">
        <li
          v-for="x in shown"
          :key="x.id"
        >
          <button
            type="button"
            class="conv-item"
            :aria-current="x.id === conversationId"
            @click="pickConv(x)"
          >
            <span class="conv-when">{{ x.day ? fmtDay(x.day) : fmtWhen(x.updatedAt) }}</span>
            <span class="conv-preview">{{ x.preview || (isAssistant ? 'Check-ins only' : 'Nothing said yet') }}</span>
            <span
              v-if="x.id === conversationId"
              class="tag"
            >open</span>
          </button>
        </li>
      </ul>
    </section>

    <section
      v-if="isAssistant && settings"
      class="stack"
    >
      <h3 class="section-title">
        Check-ins
      </h3>
      <form
        class="stack"
        @submit.prevent="saveSettings"
      >
        <div class="row">
          <label class="field grow"><span class="label">Morning</span>
            <input
              v-model="form.morningAt"
              type="time"
            >
          </label>
          <label class="field grow"><span class="label">Evening</span>
            <input
              v-model="form.eveningAt"
              type="time"
            >
          </label>
        </div>
        <label class="field"><span class="label">Time zone</span>
          <AppSelect
            v-if="zones.length"
            v-model="form.tz"
            :options="zones"
          />
          <input
            v-else
            v-model="form.tz"
            type="text"
          >
        </label>
        <div class="dialog-actions">
          <AppButton variant="primary">
            Save check-ins
          </AppButton>
        </div>
      </form>
    </section>

    <section class="stack sheet-foot">
      <template v-if="c.custom">
        <div class="dialog-actions">
          <AppButton
            type="button"
            variant="danger"
            @click="remove"
          >
            <AppIcon name="trash" /> Delete
          </AppButton>
          <AppButton
            type="button"
            @click="edit"
          >
            <AppIcon name="edit" /> Edit {{ c.name }}
          </AppButton>
        </div>
      </template>
      <div
        v-else-if="c.marketplace"
        class="dialog-actions"
      >
        <AppButton
          type="button"
          variant="danger"
          @click="uninstall"
        >
          <AppIcon name="trash" /> Uninstall
        </AppButton>
      </div>
      <p
        v-else
        class="muted"
      >
        {{ c.name }} ships with the app and is defined in <code>agents/builtin/{{ c.id }}.json</code>. Edit that file to change it.
      </p>
    </section>
  </AppDialog>

  <AppDialog
    ref="editor"
    :title="`Edit ${c.name}`"
    wide
    @close="editing = false"
  >
    <NewCharacterForm
      v-if="editing"
      :chars="chars"
      :edit-id="c.id"
      @saved="saved"
      @cancel="editor?.close()"
    />
  </AppDialog>
</template>
