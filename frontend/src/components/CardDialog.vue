<script setup lang="ts">
import { computed, onMounted, onUnmounted, reactive, ref } from 'vue';
import {
  deleteCard, getCard, retryCard, updateCard,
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
// baseline is the last state the server confirmed. Saving sends only fields
// the user actually changed: a card that moved while this dialog was open must
// not be moved back by a stale column/assignee.
const baseline = reactive({ title: '', description: '', columnId: '', assignee: '' });
const saving = ref(false);
const error = ref('');
const loadError = ref('');
const activity = ref('');
let pollTimer = 0;
let version = 0;
let mutating = false;
let mounted = false;

const columnOptions = computed(() => props.columns.map((c) => ({ value: String(c.id), label: c.name })));
const memberOptions = computed(() => props.members.map((c) => ({ value: c.id, label: c.name })));
const columnName = computed(() => (id: number | null) => props.columns.find((c) => c.id === id)?.name ?? 'another column');
const replyTaskId = computed(() => {
  const c = card.value;
  if (!c || c.state !== 'working' || !c.latestTaskOpen || c.latestTaskRunning) return 0;
  return c.latestTaskId;
});
const nextColumn = computed(() => {
  const c = card.value;
  if (!c || c.state !== 'idle') return null;
  const at = props.columns.findIndex((x) => x.id === c.columnId);
  if (at < 0 || !props.columns[at]?.gate) return null;
  return props.columns[at + 1] ?? null;
});

onMounted(async () => {
  mounted = true;
  dialog.value?.open();
  await load();
});
onUnmounted(() => {
  mounted = false;
  clearTimeout(pollTimer);
});

async function load() {
  loadError.value = '';
  try {
    const got = await getCard(props.cardId);
    applyCard(got, false);
    schedulePoll();
  } catch (err) {
    loadError.value = (err as Error).message || 'Could not load the card.';
    errorToast(err);
  }
}

function applyCard(got: CardDetail, preserveDraft: boolean) {
  const old = { ...baseline };
  card.value = got;
  Object.assign(baseline, {
    title: got.title,
    description: got.description,
    columnId: String(got.columnId),
    assignee: got.assignee,
  });
  if (!preserveDraft) {
    Object.assign(draft, baseline);
    return;
  }
  // Keep what the user typed; refresh fields they had not touched.
  if (draft.title === old.title) draft.title = got.title;
  if (draft.description === old.description) draft.description = got.description;
  if (draft.columnId === old.columnId) draft.columnId = String(got.columnId);
  if (draft.assignee === old.assignee) draft.assignee = got.assignee;
}

// One poll loop for the whole dialog: coder cards, card runs and hand-offs all
// change behind it. A mutation (Save/Move/Retry) bumps version and pauses the
// loop, so an older in-flight response cannot overwrite the new state.
function schedulePoll() {
  clearTimeout(pollTimer);
  if (!mounted) return;
  pollTimer = window.setTimeout(poll, 2000);
}

async function poll() {
  if (!mounted) return;
  if (mutating) {
    schedulePoll();
    return;
  }
  const at = version;
  try {
    const fresh = await getCard(props.cardId);
    if (!mounted || mutating || at !== version) return;
    applyCard(fresh, true);
    const run = fresh.latestRun;
    if (run?.status === 'running') {
      const res = await api<{ messages: StoredMessage[] }>(`/api/conversations/${encodeURIComponent(run.conversationId)}/messages?limit=200`);
      if (!mounted || mutating || at !== version) return;
      const newest = [...res.messages].reverse().find((m) => (m.role === 'assistant' || m.role === 'tool') && m.content);
      activity.value = newest?.content ?? '';
    }
  } catch {
    // The next tick retries; a stopped server should not break the card.
  } finally {
    schedulePoll();
  }
}

function close() {
  emit('close');
}

function textPatch(): { title?: string; description?: string } {
  const patch: { title?: string; description?: string } = {};
  const title = draft.title.trim();
  if (title !== baseline.title) patch.title = title;
  if (draft.description !== baseline.description) patch.description = draft.description;
  return patch;
}

function hasTitle(): boolean {
  if (draft.title.trim()) return true;
  error.value = 'Give the card a title.';
  return false;
}

function reportState(saved: CardDetail, action: string) {
  if (saved.state === 'stalled') {
    errorToast(saved.stateReason || `${action}, but the card stalled again.`);
  } else if (saved.state === 'working') {
    toast(`${action}.`);
  } else if (saved.state === 'queued') {
    toast(saved.stateReason || `Card #${saved.id} is queued.`);
  } else {
    toast(`Card #${saved.id} is ready.`);
  }
}

async function save() {
  if (saving.value || !card.value) return;
  if (!hasTitle()) return;
  const patch: { title?: string; description?: string; columnId?: number; assignee?: string } = textPatch();
  if (Number(draft.columnId) !== Number(baseline.columnId)) patch.columnId = Number(draft.columnId);
  if (draft.assignee !== baseline.assignee) patch.assignee = draft.assignee;
  if (!Object.keys(patch).length) {
    toast('Nothing changed.');
    return;
  }
  saving.value = true;
  mutating = true;
  version++;
  error.value = '';
  try {
    const saved = await updateCard(card.value.id, patch);
    applyCard(saved, false);
    toast(`Card #${saved.id} saved.`);
    emit('changed');
  } catch (err) {
    error.value = (err as Error).message;
  } finally {
    mutating = false;
    saving.value = false;
    schedulePoll();
  }
}

async function moveNext() {
  const c = card.value;
  const next = nextColumn.value;
  if (!c || !next || saving.value) return;
  if (!hasTitle()) return;
  saving.value = true;
  mutating = true;
  version++;
  error.value = '';
  try {
    // A note typed at the gate belongs to the next step; move and save together.
    const patch: { title?: string; description?: string; columnId: number; assignee?: string } = {
      ...textPatch(),
      columnId: next.id,
    };
    if (draft.assignee !== baseline.assignee) patch.assignee = draft.assignee;
    const saved = await updateCard(c.id, patch);
    applyCard(saved, false);
    reportState(saved, `Card #${saved.id} moved to ${next.name}`);
    emit('changed');
  } catch (err) {
    error.value = (err as Error).message;
  } finally {
    mutating = false;
    saving.value = false;
    schedulePoll();
  }
}

async function retry() {
  const c = card.value;
  if (!c || c.state !== 'stalled' || saving.value) return;
  if (!hasTitle()) return;
  // A changed assignee or column is a move, not a retry: use Save, which stops
  // the old step and starts the new one.
  if (draft.assignee !== baseline.assignee || Number(draft.columnId) !== Number(baseline.columnId)) {
    await save();
    return;
  }
  saving.value = true;
  mutating = true;
  version++;
  error.value = '';
  try {
    // The worker must see edits made while the card was stalled.
    const text = textPatch();
    if (Object.keys(text).length) {
      const updated = await updateCard(c.id, text);
      applyCard(updated, true);
    }
    const saved = await retryCard(c.id);
    applyCard(saved, false);
    reportState(saved, `Card #${saved.id} is trying again`);
    emit('changed');
  } catch (err) {
    error.value = (err as Error).message;
  } finally {
    mutating = false;
    saving.value = false;
    schedulePoll();
  }
}

async function remove() {
  const c = card.value;
  if (!c) return;
  const ok = await ask({
    title: `Delete card #${c.id}?`,
    body: 'A running worker is stopped and its task closed. Its results and tasks stay in the record, but the card leaves the board.',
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
  if (c.state === 'working') {
    if (c.latestTaskId && c.latestTaskOpen && !c.latestTaskRunning) return `Reply in task #${c.latestTaskId}`;
    return c.latestTaskId ? `Working · task #${c.latestTaskId}` : 'Working';
  }
  if (c.state === 'queued') return c.stateReason || 'Queued';
  const col = props.columns.find((x) => x.id === c.columnId);
  if (col?.gate) return 'Waits for you';
  return 'Waiting';
}

function actor(e: CardEvent): string {
  return e.actorName || e.actor || 'system';
}

function personName(id: string): string {
  if (!id) return 'someone';
  return props.chars.find((c) => c.id === id)?.name ?? id;
}

function eventText(e: CardEvent): string {
  switch (e.kind) {
    case 'created': return `created in ${columnName.value(e.toColumnId)}`;
    case 'moved': return `moved from ${columnName.value(e.fromColumnId)} to ${columnName.value(e.toColumnId)}`;
    case 'send_back': return `sent it back to ${columnName.value(e.toColumnId)}: ${e.note}`;
    case 'assigned': return `assigned ${personName(e.toAssignee)}${e.fromAssignee ? ` (was ${personName(e.fromAssignee)})` : ''}`;
    case 'stalled': return e.note;
    case 'run_queued': return e.note || 'queued';
    case 'run_started': return `started${e.taskId ? ` task #${e.taskId}` : ' a run'}`;
    case 'run_finished': return e.note.startsWith('stopped:') ? e.note : `finished${e.note ? `: ${e.note}` : ''}`;
    case 'deleted': return 'deleted the card';
    default: return e.note || e.kind.replaceAll('_', ' ');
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
        <button
          v-if="replyTaskId"
          type="button"
          class="status alert link-status"
          @click="emit('openTask', replyTaskId)"
        >
          {{ stateLabel() }}
        </button>
        <span
          v-else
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
        role="alert"
      >
        {{ error }}
      </p>
      <div
        v-if="card.state === 'stalled' || nextColumn"
        class="actions quick"
      >
        <AppButton
          v-if="card.state === 'stalled'"
          :disabled="saving"
          @click="retry"
        >
          Retry
        </AppButton>
        <AppButton
          v-if="nextColumn"
          variant="primary"
          :disabled="saving"
          @click="moveNext"
        >
          Move to {{ nextColumn.name }}
        </AppButton>
      </div>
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
            <span class="event-kind">{{ e.kind.replaceAll('_', ' ') }}</span>
            <span class="event-text"><strong>{{ actor(e) }}</strong> {{ eventText(e) }}</span>
            <span class="muted event-time">{{ when(e.createdAt) }}</span>
          </li>
        </ol>
      </section>
    </div>
    <div
      v-else-if="loadError"
      class="stack"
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
.link-status { @apply bg-transparent cursor-pointer; }
.card-delete { @apply ml-auto; }
.grid { @apply grid grid-cols-1 sm:grid-cols-3 gap-2; }
.actions { @apply flex flex-wrap items-center justify-between gap-2; }
.quick { @apply justify-start; }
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
@media (max-width: 560px) {
  .actions { @apply flex-col items-stretch; }
  .card-head { @apply flex-wrap; }
}
</style>
