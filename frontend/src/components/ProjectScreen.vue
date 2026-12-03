<script setup lang="ts">
import { computed, onMounted, onUnmounted, reactive, ref } from 'vue';
import { createCard, getBoard, type Board } from '../board';
import { ask, errorToast, toast } from '../ui';
import {
  addProjectMember, deleteProject, getProject, listProjectTasks, removeProjectMember, updateProject,
  type Project, type ProjectTask,
} from '../projects';
import AppButton from './AppButton.vue';
import AppDialog from './AppDialog.vue';
import AppIcon from './AppIcon.vue';
import AppSelect from './AppSelect.vue';
import BoardView from './BoardView.vue';
import BoardWorkflow from './BoardWorkflow.vue';
import CardDialog from './CardDialog.vue';
import RoomScreen from './RoomScreen.vue';
import type { Character, Room } from '../types';

// A project: Board and Chat views, plus a side panel with its members, folder
// and tasks. A card opens its detail; a task row opens its own thread.
const props = defineProps<{ projectId: number; chars: Character[] }>();
const emit = defineEmits<{ openTask: [id: number]; openRun: [id: number]; back: []; pick: [Character] }>();

const project = ref<Project | null>(null);
const tasks = ref<ProjectTask[]>([]);
const board = ref<Board | null>(null);
const ready = ref(false);
const loadError = ref('');
const view = ref<'board' | 'chat'>('board');
const chatOpened = ref(false); // mount the chat only when it is first shown
const inviteId = ref('');
const busy = ref(false);
const cardId = ref(0);
const workflow = ref<InstanceType<typeof BoardWorkflow>>();
const newCardDialog = ref<InstanceType<typeof AppDialog>>();
const draft = reactive({ title: '', description: '', columnId: '', assignee: '', saving: false, error: '' });
let boardTimer = 0;
let alive = true;

const members = computed(() =>
  (project.value?.room.members ?? []).map((id) => props.chars.find((c) => c.id === id)).filter((c): c is Character => !!c),
);
const outsiders = computed(() => props.chars.filter((c) => !project.value?.room.members.includes(c.id)));
const columnOptions = computed(() => (board.value?.columns ?? []).map((c) => ({ value: String(c.id), label: c.name })));
const memberOptions = computed(() => members.value.map((c) => ({ value: c.id, label: c.name })));
const firstNeed = computed(() => {
  const b = board.value;
  if (!b) return null;
  return b.cards.find((c) =>
    c.needsApproval ||
    c.state === 'stalled' ||
    b.columns.find((col) => col.id === c.columnId)?.gate,
  ) ?? null;
});

function coderName(id: string): string {
  return props.chars.find((c) => c.id === id)?.name ?? id;
}

function taskStatus(t: ProjectTask): string {
  return t.status === 'open' ? 'open' : t.status;
}

async function load() {
  loadError.value = '';
  try {
    const [p, t, b] = await Promise.all([
      getProject(props.projectId),
      listProjectTasks(props.projectId),
      getBoard(props.projectId),
    ]);
    project.value = p;
    tasks.value = t;
    board.value = b;
    ready.value = true;
  } catch {
    loadError.value = 'Could not load the project.';
  }
}

async function reload() {
  try {
    board.value = await getBoard(props.projectId);
    tasks.value = await listProjectTasks(props.projectId);
  } catch (err) {
    errorToast(err);
  }
}

onMounted(async () => {
  await load();
  if (!alive) return;
  // A working card or a card run changes on its own; keep the board and the
  // Tasks panel honest in both views, so "Needs you" does not go stale.
  boardTimer = window.setInterval(async () => {
    if (!board.value || !alive) return;
    try {
      const [freshBoard, freshTasks] = await Promise.all([
        getBoard(props.projectId),
        listProjectTasks(props.projectId),
      ]);
      if (!alive) return;
      board.value = freshBoard;
      tasks.value = freshTasks;
    } catch {
      // A closed server or a restart: the next tick retries.
    }
  }, 5000);
});
onUnmounted(() => {
  alive = false;
  clearInterval(boardTimer);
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
    await reload();
  } catch (err) {
    errorToast(err);
  } finally {
    busy.value = false;
  }
}

async function remove(c: Character) {
  const ok = await ask({
    title: `Remove ${c.name} from ${project.value?.name}?`,
    body: `${c.name} keeps what it heard, and misses what is said from now on. Cards assigned to them wait for you.`,
    confirm: 'Remove',
    danger: true,
  });
  if (!ok) return;
  try {
    project.value = await removeProjectMember(props.projectId, c.id);
    await reload();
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

function openNewCard(columnId?: number) {
  const b = board.value;
  const col = b?.columns.find((c) => c.id === columnId) ??
    b?.columns.find((c) => c.work) ?? b?.columns[0];
  Object.assign(draft, {
    title: '', description: '', columnId: col ? String(col.id) : '',
    assignee: members.value[0]?.id ?? '', saving: false, error: '',
  });
  newCardDialog.value?.open();
}

function openNeed() {
  if (firstNeed.value) cardId.value = firstNeed.value.id;
}

function openChat() {
  chatOpened.value = true;
  view.value = 'chat';
}

async function saveNewCard() {
  if (draft.saving || !draft.title.trim() || !draft.columnId || !draft.assignee) return;
  draft.saving = true;
  draft.error = '';
  try {
    const card = await createCard(props.projectId, {
      title: draft.title.trim(),
      description: draft.description,
      columnId: Number(draft.columnId),
      assignee: draft.assignee,
    });
    newCardDialog.value?.close();
    toast(`Card #${card.id} created in ${columnOptions.value.find((c) => c.value === draft.columnId)?.label ?? 'the board'}.`);
    await reload();
  } catch (err) {
    draft.error = (err as Error).message;
  } finally {
    draft.saving = false;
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
    :class="{ 'view-chat': view === 'chat' }"
  >
    <div class="project-main">
      <header class="project-head">
        <AppButton
          variant="ghost"
          @click="emit('back')"
        >
          <AppIcon name="arrowLeft" /> Projects
        </AppButton>
        <h1
          v-if="view === 'board'"
          class="page-title project-title"
        >
          {{ project.name }}
        </h1>
        <div
          class="tabs"
          role="tablist"
          aria-label="Project views"
        >
          <button
            id="project-board-tab"
            type="button"
            role="tab"
            aria-controls="project-board-panel"
            :aria-selected="view === 'board'"
            :class="{ on: view === 'board' }"
            @click="view = 'board'"
          >
            Board
          </button>
          <button
            id="project-chat-tab"
            type="button"
            role="tab"
            aria-controls="project-chat-panel"
            :aria-selected="view === 'chat'"
            :class="{ on: view === 'chat' }"
            @click="openChat"
          >
            Chat
          </button>
        </div>
        <span
          class="sr-only"
          aria-live="polite"
        >{{ board?.needsYou ? `${board.needsYou} ${board.needsYou === 1 ? 'card needs' : 'cards need'} you` : '' }}</span>
        <button
          v-if="board && board.needsYou > 0"
          type="button"
          class="needs"
          :title="`${board.needsYou} ${board.needsYou === 1 ? 'card needs' : 'cards need'} you: a gate, a stall or an approval. Open the first.`"
          @click="openNeed"
        >
          Needs you: {{ board.needsYou }}
        </button>
        <span class="head-space" />
        <template v-if="view === 'board'">
          <AppButton @click="workflow?.open()">
            Workflow
          </AppButton>
          <AppButton
            variant="primary"
            @click="openNewCard()"
          >
            <AppIcon name="plus" /> New card
          </AppButton>
        </template>
      </header>

      <div
        v-show="view === 'board'"
        id="project-board-panel"
        class="project-board"
        role="tabpanel"
        aria-labelledby="project-board-tab"
        :aria-hidden="view !== 'board'"
      >
        <BoardView
          v-if="board"
          :board="board"
          :chars="chars"
          @open-card="cardId = $event"
          @new-card="openNewCard"
        />
        <p
          v-else-if="!ready"
          class="muted pad"
        >
          Loading the board…
        </p>
      </div>
      <div
        v-show="view === 'chat'"
        id="project-chat-panel"
        class="project-chat"
        role="tabpanel"
        aria-labelledby="project-chat-tab"
        :aria-hidden="view !== 'chat'"
      >
        <RoomScreen
          v-if="chatOpened"
          :room="project.room"
          :chars="chars"
          :shown="view === 'chat'"
          @updated="roomUpdated"
          @pick="emit('pick', $event)"
        />
      </div>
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
          No tasks yet. Move a card to a coder, or ask for one in the chat.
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

    <CardDialog
      v-if="cardId"
      :key="'card-' + cardId"
      :card-id="cardId"
      :chars="chars"
      :members="members"
      :columns="board?.columns ?? []"
      @close="cardId = 0"
      @changed="reload"
      @open-task="emit('openTask', $event)"
      @open-run="emit('openRun', $event)"
    />
    <BoardWorkflow
      ref="workflow"
      :project-id="projectId"
      :members="members"
      @changed="reload"
    />

    <AppDialog
      ref="newCardDialog"
      title="New card"
    >
      <form
        class="stack"
        @submit.prevent="saveNewCard"
      >
        <label class="field">
          <span class="label">Title</span>
          <input
            v-model="draft.title"
            type="text"
            maxlength="120"
            placeholder="What needs doing?"
          >
        </label>
        <label class="field">
          <span class="label">Description</span>
          <textarea
            v-model="draft.description"
            rows="4"
            maxlength="20000"
            placeholder="What the worker needs to know"
          />
        </label>
        <div class="grid2">
          <label class="field">
            <span class="label">Assignee</span>
            <AppSelect
              v-model="draft.assignee"
              :options="memberOptions"
              aria-label="Card assignee"
            />
          </label>
          <label class="field">
            <span class="label">Column</span>
            <AppSelect
              v-model="draft.columnId"
              :options="columnOptions"
              aria-label="Card column"
            />
          </label>
        </div>
        <p
          v-if="draft.error"
          class="hint error"
          role="alert"
        >
          {{ draft.error }}
        </p>
        <div class="dialog-actions">
          <span class="muted hint">A work column starts the assignee right away.</span>
          <AppButton
            variant="primary"
            :disabled="draft.saving || !draft.title.trim() || !draft.columnId || !draft.assignee"
          >
            {{ draft.saving ? 'Creating…' : 'Create card' }}
          </AppButton>
        </div>
      </form>
    </AppDialog>
  </section>
  <section
    v-else-if="loadError"
    class="page-screen load-screen"
  >
    <p
      class="hint error"
      role="alert"
    >
      {{ loadError }}
    </p>
    <AppButton
      variant="primary"
      @click="load"
    >
      Retry
    </AppButton>
  </section>
</template>

<style scoped>
@reference "../style.css";

.project-screen { @apply flex-1 flex min-h-0; }
.project-main { @apply flex-1 flex flex-col min-w-0 min-h-0; }
.project-head { @apply flex items-center gap-2 px-3 py-1.5 border-b border-line flex-wrap; }
.project-title { @apply mr-1; }
.head-space { @apply flex-1; }
.tabs { @apply flex gap-0.5 p-0.5 rounded-md border border-line; }
.tabs button { @apply px-2.5 py-1 border-0 rounded bg-transparent text-muted text-[12.5px] cursor-pointer; }
.tabs button.on { @apply bg-raised text-text; }
.needs { @apply px-2 py-0.5 rounded-full border border-warn bg-transparent text-warn text-[11.5px] cursor-pointer; }
.needs:hover { @apply bg-warn/10; }
.project-board { @apply flex-1 flex flex-col min-w-0 min-h-0; }
.project-chat { @apply flex-1 flex flex-col min-w-0 min-h-0; }
.project-chat :deep(.chat-screen) { @apply flex-1 min-h-0; }
.pad { @apply p-4; }
.load-screen { @apply items-start gap-3 p-4; }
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
.grid2 { @apply grid grid-cols-2 gap-2; }
@media (max-width: 900px) {
  .project-screen { @apply flex-col; }
  .project-side { @apply w-full max-h-72 border-l-0 border-t; }
  .project-screen.view-chat .project-side { @apply hidden; }
  .project-head { @apply gap-1.5; }
}
</style>
