<script setup lang="ts">
import { computed, ref } from 'vue';
import { api } from '../api';
import { discretionBand } from '../labels';
import { ask, errorToast, toast } from '../ui';
import AppDialog from './AppDialog.vue';
import CharacterPortrait from './CharacterPortrait.vue';
import AppButton from './AppButton.vue';
import AppIcon from './AppIcon.vue';
import AppSelect from './AppSelect.vue';
import type { Character, Room } from '../types';

// A room's settings: its name, who is in it and how discreet each one is, its
// past sessions, and delete.
const props = defineProps<{ room: Room; chars: Character[]; viewing: number | null }>();
const emit = defineEmits<{ renamed: [Room]; updated: [Room]; deleted: [id: string]; view: [session: number | null]; pick: [Character] }>();

const sheet = ref<InstanceType<typeof AppDialog>>();
const name = ref(props.room.name);
const members = computed(() => props.room.members.map((id) => props.chars.find((c) => c.id === id)).filter((c): c is Character => !!c));
// A project's room is managed from the project screen: it has its own delete
// and its own member list.
const isProject = computed(() => props.room.kind === 'project');
// Characters who could be invited: not in the room yet.
const outsiders = computed(() => props.chars.filter((c) => !props.room.members.includes(c.id)));
const inviteId = ref('');
const inviteBusy = ref(false);
// Newest first: session numbers are 0-based in the API, 1-based for people.
const past = computed(() => Array.from({ length: props.room.session }, (_, i) => props.room.session - 1 - i));

defineExpose({ open: () => { name.value = props.room.name; sheet.value?.open(); } });

async function rename() {
  const n = name.value.trim();
  if (!n || n === props.room.name) return;
  try {
    emit('renamed', await api<Room>(`/api/rooms/${props.room.id}`, { method: 'PATCH', body: JSON.stringify({ name: n }) }));
    toast('Room renamed.');
  } catch (err) {
    errorToast(err);
  }
}

function view(session: number | null) {
  sheet.value?.close();
  emit('view', session);
}

// A newcomer joins with an empty copy; it hears only what is said from now on.
async function invite() {
  const id = inviteId.value;
  if (!id || inviteBusy.value) return;
  inviteBusy.value = true;
  try {
    emit('updated', await api<Room>(`/api/rooms/${props.room.id}/members`, {
      method: 'POST',
      body: JSON.stringify({ characterId: id }),
    }));
    inviteId.value = '';
    toast('Invited. They join with an empty copy of the chat.');
  } catch (err) {
    errorToast(err);
  } finally {
    inviteBusy.value = false;
  }
}

// A removed member keeps what it heard; the server refuses to go under two.
async function removeMember(m: Character) {
  const ok = await ask({
    title: `Remove ${m.name} from ${props.room.name}?`,
    body: `${m.name} keeps what it heard, and misses what is said from now on.`,
    confirm: 'Remove',
    danger: true,
  });
  if (!ok) return;
  try {
    emit('updated', await api<Room>(`/api/rooms/${props.room.id}/members/${m.id}`, { method: 'DELETE' }));
  } catch (err) {
    errorToast(err); // "A room needs at least two characters."
  }
}

async function remove() {
  const ok = await ask({
    title: `Delete ${props.room.name}?`,
    body: 'The room leaves the app. Each member still remembers what was said there, the way it remembers an old 1:1 chat.',
    confirm: 'Delete room',
    danger: true,
  });
  if (!ok) return;
  try {
    await api(`/api/rooms/${props.room.id}`, { method: 'DELETE' });
    sheet.value?.close();
    emit('deleted', props.room.id);
    toast(`${props.room.name} deleted.`);
  } catch (err) {
    errorToast(err);
  }
}
</script>

<template>
  <AppDialog
    ref="sheet"
    :title="room.name"
    side
  >
    <form
      class="row"
      @submit.prevent="rename"
    >
      <label class="field grow">
        <span class="label">Name</span>
        <input
          v-model="name"
          type="text"
          maxlength="60"
        >
      </label>
      <AppButton :disabled="!name.trim() || name.trim() === room.name">
        Rename
      </AppButton>
    </form>

    <section class="stack">
      <h3 class="section-title">
        Members
      </h3>
      <p class="muted">
        Everyone here hears your messages and each other's replies, never each other's tool calls or web reads.
        Mention someone with @ to choose who answers.
      </p>
      <ul class="member-list">
        <li
          v-for="m in members"
          :key="m.id"
          :style="{ '--accent': m.ui.accentColor }"
          class="member-row"
        >
          <button
            type="button"
            class="member-item"
            :aria-label="`Open a 1:1 chat with ${m.name}`"
            @click="sheet?.close(); emit('pick', m)"
          >
            <span class="head-avatar"><CharacterPortrait
              :character="m"
              class="mini"
            /></span>
            <span class="stack tight">
              <strong>{{ m.name }}</strong>
              <span class="muted">Discretion {{ m.discretion }}/10 · {{ discretionBand(m.discretion) }}</span>
            </span>
          </button>
          <AppButton
            v-if="!isProject"
            variant="ghost"
            :disabled="members.length <= 2"
            :title="members.length <= 2 ? 'A room needs at least two characters.' : `Remove ${m.name}`"
            :aria-label="`Remove ${m.name}`"
            @click="removeMember(m)"
          >
            Remove
          </AppButton>
        </li>
      </ul>
      <div
        v-if="!isProject && outsiders.length"
        class="invite"
      >
        <AppSelect
          v-model="inviteId"
          :options="outsiders.map((c) => ({ value: c.id, label: c.name }))"
          aria-label="Invite a character"
        />
        <AppButton
          :disabled="!inviteId || inviteBusy"
          @click="invite"
        >
          Invite
        </AppButton>
      </div>
    </section>

    <section class="stack">
      <h3 class="section-title">
        Sessions
      </h3>
      <ul class="conv-list">
        <li>
          <button
            type="button"
            class="conv-item"
            :aria-current="viewing === null"
            @click="view(null)"
          >
            <span class="conv-when">Session {{ room.session + 1 }}</span>
            <span class="conv-preview">Current</span>
          </button>
        </li>
        <li
          v-for="s in past"
          :key="s"
        >
          <button
            type="button"
            class="conv-item"
            :aria-current="viewing === s"
            @click="view(s)"
          >
            <span class="conv-when">Session {{ s + 1 }}</span>
            <span class="conv-preview">Read-only</span>
          </button>
        </li>
      </ul>
    </section>

    <section
      v-if="!isProject"
      class="sheet-foot"
    >
      <div class="dialog-actions">
        <AppButton
          type="button"
          variant="danger"
          @click="remove"
        >
          <AppIcon name="trash" /> Delete room
        </AppButton>
      </div>
    </section>
  </AppDialog>
</template>

<style scoped>
@reference "../style.css";

.member-row { @apply flex items-center gap-1; }
.member-row .member-item { @apply flex-1 min-w-0; }
.invite { @apply flex items-center gap-2 pt-1; }
</style>
