<script setup lang="ts">
import { computed, onMounted, ref } from 'vue';
import { ask, errorToast, toast } from '../ui';
import {
  addProjectMember, deleteProject, getProject, listProjectTasks, removeProjectMember, updateProject,
  type Project, type ProjectTask,
} from '../projects';
import AppButton from './AppButton.vue';
import AppIcon from './AppIcon.vue';
import AppSelect from './AppSelect.vue';
import RoomScreen from './RoomScreen.vue';
import type { Character, Room } from '../types';

// A project: its chat, and a side panel with its members, folder, auto mode
// and tasks. A task row opens its own thread.
const props = defineProps<{ projectId: number; chars: Character[] }>();
const emit = defineEmits<{ openTask: [id: number]; back: []; pick: [Character] }>();

const project = ref<Project | null>(null);
const tasks = ref<ProjectTask[]>([]);
const ready = ref(false);
const inviteId = ref('');
const busy = ref(false);

const members = computed(() =>
  (project.value?.room.members ?? []).map((id) => props.chars.find((c) => c.id === id)).filter((c): c is Character => !!c),
);
const outsiders = computed(() => props.chars.filter((c) => !project.value?.room.members.includes(c.id)));

function coderName(id: string): string {
  return props.chars.find((c) => c.id === id)?.name ?? id;
}

function taskStatus(t: ProjectTask): string {
  return t.status === 'open' ? 'open' : t.status;
}

async function load() {
  project.value = await getProject(props.projectId);
  tasks.value = await listProjectTasks(props.projectId);
  ready.value = true;
}

onMounted(async () => {
  try {
    await load();
  } catch (err) {
    errorToast(err);
  }
});

function roomUpdated(r: Room) {
  if (project.value) project.value = { ...project.value, room: r };
}

async function invite() {
  const id = inviteId.value;
  if (!id || busy.value) return;
  busy.value = true;
  try {
    project.value = await addProjectMember(props.projectId, id);
    inviteId.value = '';
    toast('Invited. They join with an empty copy of the chat.');
  } catch (err) {
    errorToast(err);
  } finally {
    busy.value = false;
  }
}

async function remove(c: Character) {
  const ok = await ask({
    title: `Remove ${c.name} from ${project.value?.name}?`,
    body: `${c.name} keeps what it heard, and misses what is said from now on.`,
    confirm: 'Remove',
    danger: true,
  });
  if (!ok) return;
  try {
    project.value = await removeProjectMember(props.projectId, c.id);
    tasks.value = await listProjectTasks(props.projectId);
  } catch (err) {
    errorToast(err); // "A project needs at least one character."
  }
}

// Auto mode runs commands without asking, with your own access; each turn can
// still be undone.
async function toggleAuto(e: Event) {
  const box = e.target as HTMLInputElement;
  const on = box.checked;
  const p = project.value;
  if (!p) return;
  if (on) {
    const ok = await ask({
      title: `Auto-approve commands in ${p.name}?`,
      body: 'The coder runs commands without asking you first, with your own access. You can undo each turn.',
      confirm: 'Turn on',
    });
    if (!ok) {
      box.checked = false;
      return;
    }
  }
  try {
    project.value = await updateProject(p.id, { autoApprove: on });
  } catch (err) {
    box.checked = !on;
    errorToast(err);
  }
}

async function removeProject() {
  const p = project.value;
  if (!p) return;
  const ok = await ask({
    title: `Delete ${p.name}?`,
    body: 'Its open tasks are closed. Every member still remembers what was said here. Nothing in the folder is deleted.',
    confirm: 'Delete project',
    danger: true,
  });
  if (!ok) return;
  try {
    await deleteProject(p.id);
    toast(`${p.name} deleted.`);
    emit('back');
  } catch (err) {
    errorToast(err);
  }
}
</script>

<template>
  <section
    v-if="project"
    class="project-screen"
  >
    <div class="project-chat">
      <div class="project-head">
        <AppButton
          variant="ghost"
          @click="emit('back')"
        >
          <AppIcon name="arrowRight" /> Projects
        </AppButton>
      </div>
      <RoomScreen
        :room="project.room"
        :chars="chars"
        @updated="roomUpdated"
        @pick="emit('pick', $event)"
      />
    </div>

    <aside
      class="project-side"
      aria-label="Project settings"
    >
      <section class="panel stack">
        <h2 class="section-title">
          Members
        </h2>
        <ul class="side-members">
          <li
            v-for="m in members"
            :key="m.id"
          >
            <span>{{ m.name }}</span>
            <AppButton
              variant="ghost"
              :disabled="members.length < 2"
              :title="members.length < 2 ? 'A project needs at least one character.' : `Remove ${m.name}`"
              :aria-label="`Remove ${m.name}`"
              @click="remove(m)"
            >
              Remove
            </AppButton>
          </li>
        </ul>
        <div
          v-if="outsiders.length"
          class="invite"
        >
          <AppSelect
            v-model="inviteId"
            :options="outsiders.map((c) => ({ value: c.id, label: c.name }))"
            aria-label="Invite a character"
          />
          <AppButton
            :disabled="!inviteId || busy"
            @click="invite"
          >
            Invite
          </AppButton>
        </div>
      </section>

      <section class="panel stack">
        <h2 class="section-title">
          Folder
        </h2>
        <code
          v-if="project.path"
          class="project-path"
        >{{ project.path }}</code>
        <p
          v-else
          class="muted"
        >
          No folder. Coders talk here but have nowhere to work.
        </p>
        <label class="field inline-field">
          <input
            type="checkbox"
            :checked="project.autoApprove"
            @change="toggleAuto"
          >
          <span>Auto-approve commands</span>
        </label>
        <AppButton
          variant="danger"
          @click="removeProject"
        >
          <AppIcon name="trash" /> Delete project
        </AppButton>
      </section>

      <section class="panel stack">
        <h2 class="section-title">
          Tasks
        </h2>
        <p
          v-if="ready && !tasks.length"
          class="muted"
        >
          No tasks yet. Ask a coder for a change in the project chat.
        </p>
        <ul class="task-list">
          <li
            v-for="t in tasks"
            :key="t.id"
          >
            <button
              type="button"
              class="task-row"
              @click="emit('openTask', t.id)"
            >
              <span class="task-line">
                <span
                  class="tag"
                  :class="{ live: t.status === 'open' }"
                >{{ taskStatus(t) }}</span>
                <strong>#{{ t.id }}</strong>
                <span class="task-goal">{{ t.goal }}</span>
              </span>
              <span class="muted">{{ coderName(t.characterId) }}</span>
            </button>
          </li>
        </ul>
      </section>
    </aside>
  </section>
</template>

<style scoped>
@reference "../style.css";

.project-screen { @apply flex-1 flex min-h-0; }
.project-chat { @apply flex-1 flex flex-col min-w-0 min-h-0; }
.project-chat :deep(.chat-screen) { @apply flex-1 min-h-0; }
.project-head { @apply px-4 py-1.5 border-b border-line; }
.project-side { @apply flex flex-col gap-3 w-80 shrink-0 p-3 overflow-y-auto border-l border-line bg-surface; }
.project-side .section-title { @apply m-0; }
.side-members { @apply flex flex-col gap-1 m-0 p-0 list-none; }
.side-members li { @apply flex items-center justify-between gap-2; }
.invite { @apply flex gap-2 items-center; }
.project-path { @apply break-all text-muted text-[12.5px]; }
.task-list { @apply flex flex-col gap-1 m-0 p-0 list-none; }
.task-row { @apply flex flex-col items-start gap-0.5 w-full p-2 border-0 rounded-md bg-transparent text-left text-text cursor-pointer; }
.task-row:hover { @apply bg-hover; }
.task-line { @apply flex items-center gap-1.5 w-full min-w-0; }
.task-goal { @apply truncate; }
.tag { @apply px-1.5 rounded-full border border-line text-muted text-[11px]; }
.tag.live { @apply border-accent text-accent; }
</style>
