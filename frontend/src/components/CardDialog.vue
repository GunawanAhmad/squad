<script setup lang="ts">
import { computed, onMounted, onUnmounted, reactive, ref } from 'vue';
import {
  deleteCard, getCard, getCardRun, updateCard,
  type BoardColumn, type CardDetail, type CardEvent,
} from '../board';
import { api } from '../api';
import { ask, errorToast, toast } from '../ui';
import AppButton from './AppButton.vue';
import AppDialog from './AppDialog.vue';
import AppIcon from './AppIcon.vue';
import AppSelect from './AppSelect.vue';
import type { Character, StoredMessage } from '../types';

// One card in full: description, results in order, the event history, and the
// link to each coding task it ran. Edits here win over a running worker.
const props = defineProps<{ cardId: number; chars: Character[]; members: Character[]; columns: BoardColumn[] }>();
const emit = defineEmits<{ close: []; changed: []; openTask: [id: number]; openRun: [id: number] }>();

const dialog = ref<InstanceType<typeof AppDialog>>();
const card = ref<CardDetail | null>(null);
const draft = reactive({ title: '', description: '', columnId: '', assignee: '' });
const saving = ref(false);
const error = ref('');
const activity = ref('');
let live = 0;

const columnOptions = computed(() => props.columns.map((c) => ({ value: String(c.id), label: c.name })));
const memberOptions = computed(() => props.members.map((c) => ({ value: c.id, label: c.name })));
const columnName = computed(() => (id: number | null) => props.columns.find((c) => c.id === id)?.name ?? 'another column');

onMounted(async () => {
  dialog.value?.open();
  try {
    await load();
  } catch (err) {
    errorToast(err);
  }
});
onUnmounted(() => clearTimeout(live));

async function load() {
  const got = await getCard(props.cardId);
  card.value = got;
  Object.assign(draft, {
    title: got.title,
    description: got.description,
    columnId: String(got.columnId),
    assignee: got.assignee,
  });
  followRun();
}

// followRun shows the newest line of a running card run. It stops on its own
// when the run ends or the dialog closes.
function followRun() {
  clearTimeout(live);
  const run = card.value?.latestRun;
  if (!run || run.status !== 'running') return;
  live = window.setTimeout(async () => {
    try {
      const res = await api<{ messages: StoredMessage[] }>(`/api/conversations/${encodeURIComponent(run.conversationId)}/messages?limit=200`);
      const newest = [...res.messages].reverse().find((m) => (m.role === 'assistant' || m.role === 'tool') && m.content);
      if (newest) activity.value = newest.content;
      const fresh = await getCardRun(run.id);
      if (card.value?.id === fresh.card.id) {
        card.value = fresh.card;
        if (fresh.card.latestRun?.status !== 'running') {
          draft.columnId = String(fresh.card.columnId);
          draft.assignee = fresh.card.assignee;
        }
      }
    } catch {
      // The next tick retries; a stopped server should not break the card.
    }
    followRun();
  }, 2000);
}

function close() {
  emit('close');
}

async function save() {
  if (saving.value || !card.value) return;
  if (!draft.title.trim()) {
    error.value = 'Give the card a title.';
    return;
  }
  saving.value = true;
  error.value = '';
  try {
    card.value = await updateCard(card.value.id, {
      title: draft.title.trim(),
      description: draft.description,
      columnId: Number(draft.columnId),
      assignee: draft.assignee,
    });
    Object.assign(draft, {
      title: card.value.title,
      description: card.value.description,
      columnId: String(card.value.columnId),
      assignee: card.value.assignee,
    });
    toast(`Card #${card.value.id} saved.`);
    followRun();
    emit('changed');
  } catch (err) {
    error.value = (err as Error).message;
  } finally {
    saving.value = false;
  }
}

async function remove() {
  const c = card.value;
  if (!c) return;
  const ok = await ask({
    title: `Delete card #${c.id}?`,
    body: 'Its results and tasks stay in the record, but the card leaves the board.',
    confirm: 'Delete card',
    danger: true,
  });
  if (!ok) return;
  try {
    await deleteCard(c.id);
    toast(`Card #${c.id} deleted.`);
    emit('changed');
    emit('close');
  } catch (err) {
    errorToast(err);
  }
}

function stateLabel(): string {
  const c = card.value;
  if (!c) return '';
  if (c.needsApproval) return 'Needs your approval in the task';
  if (c.state === 'stalled') return c.stateReason || 'Waiting for you';
  if (c.state === 'working') return 'Working';
  if (c.state === 'queued') return c.stateReason || 'Queued';
  const col = props.columns.find((x) => x.id === c.columnId);
  if (col?.gate) return 'Waits for you';
  return 'Waiting';
}

function actor(e: CardEvent): string {
  return e.actorName || e.actor || 'system';
}

function eventText(e: CardEvent): string {
  switch (e.kind) {
    case 'created': return `created in ${columnName.value(e.toColumnId)}`;
    case 'moved': return `moved from ${columnName.value(e.fromColumnId)} to ${columnName.value(e.toColumnId)}`;
    case 'send_back': return `sent it back to ${columnName.value(e.toColumnId)}: ${e.note}`;
    case 'assigned': return `assigned ${e.toAssignee || 'someone'}${e.fromAssignee ? ` (was ${e.fromAssignee})` : ''}`;
    case 'stalled': return e.note;
    case 'run_queued': return e.note || 'queued';
    case 'run_started': return `started${e.taskId ? ` task #${e.taskId}` : ' a run'}`;
    case 'run_finished': return `finished${e.note ? `: ${e.note}` : ''}`;
    case 'deleted': return 'deleted the card';
    default: return e.note || e.kind;
  }
}

function when(value: string): string {
  const d = new Date(value);
  return Number.isNaN(d.getTime()) ? '' : d.toLocaleString();
}
</script>

<template>
  <AppDialog
    ref="dialog"
    title="Card"
    wide
    @close="close"
  >
    <div
      v-if="card"
      class="card-detail"
    >
      <header class="card-head">
        <span class="card-number">#{{ card.id }}</span>
        <span
          class="status"
          :class="{ alert: card.state === 'stalled' || card.needsApproval, live: card.state === 'working' }"
        >{{ stateLabel() }}</span>
        <AppButton
          variant="danger"
          class="card-delete"
          @click="remove"
        >
          <AppIcon name="trash" /> Delete
        </AppButton>
      </header>

      <div class="grid">
        <label class="field">
          <span class="label">Title</span>
          <input
            v-model="draft.title"
            type="text"
            maxlength="120"
          >
        </label>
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
      <label class="field">
        <span class="label">Description</span>
        <textarea
          v-model="draft.description"
          rows="4"
          maxlength="20000"
          placeholder="What the worker needs to know"
        />
      </label>
      <p
        v-if="error"
        class="hint error"
      >
        {{ error }}
      </p>
      <div class="actions">
        <span class="muted hint">Saving a new assignee or column stops a running worker; the new one starts.</span>
        <AppButton
          variant="primary"
          :disabled="saving"
          @click="save"
        >
          {{ saving ? 'Saving…' : 'Save card' }}
        </AppButton>
      </div>

      <section class="panel stack">
        <h3 class="section-title">
          Results <span class="muted">· oldest first</span>
        </h3>
        <p
          v-if="!card.results.length"
          class="muted"
        >
          No results yet. Each finished step writes one here.
        </p>
        <article
          v-for="r in card.results"
          :key="r.eventId"
          class="result"
        >
          <header class="result-head">
            <strong>{{ r.authorName || r.author }}</strong>
            <span class="muted">{{ r.kind === 'send_back' ? 'sent it back' : 'result' }} · {{ when(r.createdAt) }}</span>
          </header>
          <p class="result-text">
            {{ r.text }}
          </p>
        </article>
      </section>

      <section class="panel stack">
        <h3 class="section-title">
          Tasks
        </h3>
        <p
          v-if="!card.tasks.length"
          class="muted"
        >
          No coding task yet. A coder's card opens one when it starts.
        </p>
        <ul class="task-links">
          <li
            v-for="t in card.tasks"
            :key="t.id"
          >
            <button
              type="button"
              class="task-link"
              @click="emit('openTask', t.id)"
            >
              <span class="tag">{{ t.status === 'open' ? 'open' : t.status }}</span>
              <strong>Task #{{ t.id }}</strong>
              <span class="muted">{{ t.goal }}</span>
              <AppIcon name="arrowRight" />
            </button>
          </li>
        </ul>
        <p
          v-if="card.needsApproval && card.latestTaskId"
          class="hint"
        >
          This card is waiting for you: answer the approval in
          <button
            type="button"
            class="link"
            @click="emit('openTask', card.latestTaskId)"
          >
            task #{{ card.latestTaskId }}
          </button>.
        </p>
      </section>

      <section class="panel stack">
        <h3 class="section-title">
          Runs <span class="muted">· non-coding steps</span>
        </h3>
        <p
          v-if="!card.runs.length"
          class="muted"
        >
          No card runs yet. A non-coder's step opens one when the card starts.
        </p>
        <ul class="run-links">
          <li
            v-for="run in card.runs"
            :key="run.id"
          >
            <span
              class="tag"
              :class="{ live: run.status === 'running', alert: run.status === 'failed' }"
            >{{ run.status }}</span>
            <strong>{{ run.characterName }}</strong>
            <span class="muted">{{ when(run.createdAt) }}</span>
            <AppButton
              variant="ghost"
              @click="emit('openRun', run.id)"
            >
              Open run <AppIcon name="arrowRight" />
            </AppButton>
          </li>
        </ul>
        <div
          v-if="card.latestRun && card.latestRun.status === 'running'"
          class="live-run"
        >
          <span class="tag live">Working</span>
          <p class="live-text">
            {{ activity || 'Reading the card…' }}
          </p>
        </div>
        <p
          v-else-if="card.latestRun && card.latestRun.status !== 'done'"
          class="muted hint"
        >
          Last run {{ card.latestRun.status }}: {{ card.latestRun.summary || 'no summary' }}
        </p>
      </section>

      <section class="panel stack">
        <h3 class="section-title">
          Events
        </h3>
        <ol class="events">
          <li
            v-for="e in card.events"
            :key="e.id"
          >
            <span class="event-kind">{{ e.kind }}</span>
            <span class="event-text"><strong>{{ actor(e) }}</strong> {{ eventText(e) }}</span>
            <span class="muted event-time">{{ when(e.createdAt) }}</span>
          </li>
        </ol>
      </section>
    </div>
    <p
      v-else
      class="muted"
    >
      Loading…
    </p>
  </AppDialog>
</template>

<style scoped>
@reference "../style.css";

.card-detail { @apply flex flex-col gap-4 min-w-0; }
.card-head { @apply flex items-center gap-2; }
.card-number { @apply text-muted text-[13px]; }
.status { @apply px-2 py-0.5 rounded-full border border-line text-muted text-[11.5px]; }
.status.live { @apply border-accent text-accent; }
.status.alert { @apply border-danger text-danger; }
.card-delete { @apply ml-auto; }
.grid { @apply grid grid-cols-1 sm:grid-cols-3 gap-2; }
.actions { @apply flex items-center justify-between gap-2; }
.section-title { @apply m-0; }
.result { @apply p-2 border border-line rounded-md bg-surface; }
.result-head { @apply flex items-center justify-between gap-2 text-[12px]; }
.result-text { @apply m-0 mt-1 whitespace-pre-wrap text-[13px]; }
.task-links { @apply flex flex-col gap-1 m-0 p-0 list-none; }
.task-link { @apply flex items-center gap-2 w-full p-1.5 border-0 rounded-md bg-transparent text-left text-text cursor-pointer; }
.task-link:hover { @apply bg-hover; }
.task-link .muted { @apply truncate; }
.task-link :deep(.icon) { @apply ml-auto; }
.run-links { @apply flex flex-col gap-1 m-0 p-0 list-none; }
.run-links li { @apply flex items-center gap-2; }
.run-links li .muted { @apply text-[11px]; }
.run-links li :deep(.btn) { @apply ml-auto; }
.live-run { @apply flex items-start gap-2 p-2 rounded-md border border-accent/40 bg-accent/5; }
.live-text { @apply m-0 text-[12px] whitespace-pre-wrap line-clamp-4; }
.events { @apply flex flex-col gap-1 m-0 p-0 list-none text-[12px]; }
.events li { @apply grid grid-cols-[7rem_1fr] gap-x-2 items-baseline; }
.event-kind { @apply text-muted text-[11px]; }
.event-text { @apply min-w-0; }
.event-time { @apply col-start-2 text-[11px]; }
.link { @apply p-0 border-0 bg-transparent text-accent underline cursor-pointer; }
</style>
