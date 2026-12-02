<script setup lang="ts">
import { computed, reactive, ref } from 'vue';
import { closeTask, decide, stopTask, turnDiff, undoPreview, undoTurn, type TaskState, type ToolItem, type UndoFile } from '../coding';
import { ask, errorToast, toast } from '../ui';
import AppButton from './AppButton.vue';

// A coding task, pinned above the chat while it is open: what the agent is
// doing, what waits for your answer, and each turn's change with its undo.
const props = defineProps<{ task: TaskState; busy: boolean }>();
const emit = defineEmits<{ closed: []; decided: [approvalId: number]; undone: [turnId: number] }>();

const open = computed(() => props.task.status === 'open');
const expanded = reactive<Record<string, boolean>>({});
const diffs = reactive<Record<number, string | undefined>>({});
const undo = ref<{ turnId: number; files: (UndoFile & { keep: boolean })[] } | null>(null);
const deciding = ref(0);

// Turns are undone newest first: only the newest one still applied can go.
const undoable = computed(() => [...props.task.turns].reverse().find((t) => t.done && !t.undone)?.id ?? 0);

function label(t: ToolItem): string {
  if (t.kind === 'execute') return t.command || t.title || 'command';
  if (t.kind === 'edit') return t.diffs.map((d) => d.path.split('/').pop()).join(', ') || t.title || 'edit';
  return t.title || t.kind;
}

function counts(d: ToolItem['diffs'][number]): string {
  const lines = (s: string | null) => (s ? s.split('\n').length : 0);
  return `+${lines(d.newText)} −${lines(d.oldText)}`;
}

async function answer(id: number, choice: 'allow' | 'allow_task' | 'reject') {
  deciding.value = id;
  try {
    await decide(id, choice);
  } catch (err) {
    errorToast(err); // "This request is no longer waiting."
  } finally {
    emit('decided', id);
    deciding.value = 0;
  }
}

async function showDiff(turnId: number) {
  if (diffs[turnId] !== undefined) {
    diffs[turnId] = undefined;
    return;
  }
  try {
    diffs[turnId] = (await turnDiff(turnId)) || 'No changes.';
  } catch (err) {
    errorToast(err);
  }
}

async function startUndo(turnId: number) {
  try {
    const files = await undoPreview(turnId);
    if (!files.length) {
      toast('That turn changed no files.');
      return;
    }
    undo.value = { turnId, files: files.map((f) => ({ ...f, keep: false })) };
  } catch (err) {
    errorToast(err);
  }
}

async function applyUndo() {
  if (!undo.value) return;
  const { turnId, files } = undo.value;
  const paths = files.filter((f) => !f.keep).map((f) => f.path);
  try {
    const res = await undoTurn(turnId, paths);
    emit('undone', turnId);
    diffs[turnId] = undefined;
    undo.value = null;
    const skipped = res.skipped ?? [];
    toast(skipped.length
      ? `Undone, except ${skipped.join(', ')}: changed since the turn, so left as they are.`
      : `Undone: ${(res.restored ?? []).length} file(s) restored.`);
  } catch (err) {
    errorToast(err);
  }
}

async function stop() {
  try {
    await stopTask(props.task.id);
  } catch (err) {
    errorToast(err);
  }
}

async function close() {
  const ok = await ask({
    title: 'Close this task?',
    body: 'The coder stops. Its changes stay in the folder; you can still undo turns while the snapshots are kept.',
    confirm: 'Close task',
  });
  if (!ok) return;
  try {
    await closeTask(props.task.id);
    emit('closed');
  } catch (err) {
    errorToast(err);
  }
}
</script>

<template>
  <section
    class="task-card"
    aria-label="Coding task"
  >
    <header class="task-head">
      <div class="task-title">
        <strong>Task #{{ task.id }}</strong> {{ task.goal }}
        <span class="tag">{{ task.mode === 'direct' ? 'Direct' : 'Isolated' }}</span>
        <span
          class="tag"
          :class="{ live: open && busy }"
        >{{ open ? (busy ? 'working…' : 'open') : task.status }}</span>
      </div>
      <div
        v-if="open"
        class="task-actions"
      >
        <AppButton
          v-if="busy"
          @click="stop"
        >
          Stop
        </AppButton>
        <AppButton
          variant="ghost"
          :disabled="busy"
          @click="close"
        >
          Close task
        </AppButton>
      </div>
    </header>

    <p
      v-if="task.summary"
      class="hint"
    >
      {{ task.summary }}
    </p>
    <p
      v-for="(n, i) in task.notices"
      :key="'n' + i"
      class="hint warn"
    >
      {{ n }}
    </p>

    <div
      v-for="a in task.approvals"
      :key="a.id"
      class="approval"
      role="alert"
    >
      <span class="label">{{ a.kind === 'execute' ? 'Wants to run' : 'Wants to' }}</span>
      <code class="approval-what">{{ a.command || a.title || a.kind }}</code>
      <span
        v-if="a.paths.length"
        class="hint"
      >{{ a.paths.join(', ') }}</span>
      <div class="approval-actions">
        <AppButton
          variant="primary"
          :disabled="deciding === a.id"
          @click="answer(a.id, 'allow')"
        >
          Approve
        </AppButton>
        <AppButton
          :disabled="deciding === a.id"
          @click="answer(a.id, 'allow_task')"
        >
          Allow for this task
        </AppButton>
        <AppButton
          variant="ghost"
          :disabled="deciding === a.id"
          @click="answer(a.id, 'reject')"
        >
          Reject
        </AppButton>
      </div>
    </div>

    <ul
      v-if="task.tools.length"
      class="tool-feed"
    >
      <li
        v-for="t in task.tools"
        :key="t.id"
        :class="['tool-item', t.kind, t.status]"
      >
        <button
          type="button"
          class="tool-line"
          :aria-expanded="!!expanded[t.id]"
          :disabled="!t.diffs.length && !t.output"
          @click="expanded[t.id] = !expanded[t.id]"
        >
          <span class="tool-kind">{{ t.kind === 'execute' ? '$' : t.kind === 'edit' ? '✎' : '·' }}</span>
          <span class="tool-label">{{ label(t) }}</span>
          <span
            v-for="d in t.diffs"
            :key="d.path"
            class="hint"
          >{{ counts(d) }}</span>
          <span
            v-if="t.exitCode !== undefined"
            class="hint"
            :class="{ error: t.exitCode !== 0 }"
          >exit {{ t.exitCode }}</span>
          <span
            v-if="t.status === 'failed'"
            class="hint error"
          >failed</span>
        </button>
        <template v-if="expanded[t.id]">
          <div
            v-for="d in t.diffs"
            :key="d.path"
            class="diff"
          >
            <code class="hint">{{ d.path }}</code>
            <pre><template v-if="d.oldText"><span
              v-for="(l, i) in d.oldText.split('\n')"
              :key="'o' + i"
              class="del"
            >- {{ l }}
</span></template><span
              v-for="(l, i) in d.newText.split('\n')"
              :key="'n' + i"
              class="add"
            >+ {{ l }}
</span></pre>
          </div>
          <pre
            v-if="t.output"
            class="output"
          >{{ t.output }}</pre>
        </template>
      </li>
    </ul>

    <ol
      v-if="task.turns.some((t) => t.done)"
      class="turns"
    >
      <li
        v-for="(turn, i) in task.turns.filter((t) => t.done)"
        :key="turn.id"
      >
        <span>Turn {{ i + 1 }}<template v-if="turn.changed !== undefined"> · {{ turn.changed }} file(s) changed</template></span>
        <span
          v-if="turn.undone"
          class="hint"
        >undone</span>
        <button
          type="button"
          class="link-btn"
          @click="showDiff(turn.id)"
        >
          {{ diffs[turn.id] !== undefined ? 'Hide diff' : 'Diff' }}
        </button>
        <button
          v-if="turn.id === undoable"
          type="button"
          class="link-btn"
          :disabled="busy"
          @click="startUndo(turn.id)"
        >
          Undo this turn
        </button>
        <pre
          v-if="diffs[turn.id] !== undefined"
          class="output"
        >{{ diffs[turn.id] }}</pre>
      </li>
    </ol>

    <form
      v-if="undo"
      class="undo"
      @submit.prevent="applyUndo"
    >
      <span class="label">Undo puts these files back. Tick any you want to keep as they are.</span>
      <label
        v-for="f in undo.files"
        :key="f.path"
        class="field inline-field"
      >
        <input
          v-model="f.keep"
          type="checkbox"
        >
        <code>{{ f.path }}</code>
        <span class="hint">{{ f.byAgent ? 'edited by the agent' : 'changed during the turn' }}</span>
      </label>
      <div class="approval-actions">
        <AppButton
          variant="primary"
          type="submit"
        >
          Undo
        </AppButton>
        <AppButton
          variant="ghost"
          @click="undo = null"
        >
          Cancel
        </AppButton>
      </div>
    </form>
  </section>
</template>

<style scoped>
@reference "../style.css";

.task-card { @apply flex flex-col gap-2 max-h-[45vh] overflow-y-auto mx-6 mt-3 p-3 border border-line rounded-lg bg-surface text-[13.5px]; }
.task-head { @apply flex flex-wrap items-center justify-between gap-2; }
.task-title { @apply flex flex-wrap items-center gap-2 min-w-0; }
.task-actions, .approval-actions { @apply flex flex-wrap gap-2; }
.tag { @apply px-1.5 rounded-full border border-line text-muted text-[11px]; }
.tag.live { @apply border-accent text-accent; }
.approval { @apply flex flex-col gap-1.5 p-2.5 border border-accent rounded-md bg-accent/10; }
.approval-what { @apply break-all; }
.tool-feed, .turns { @apply flex flex-col gap-0.5 m-0 p-0 list-none; }
.tool-line { @apply flex w-full items-center gap-2 px-1.5 py-1 border-0 rounded-sm bg-transparent text-left text-text cursor-pointer; }
.tool-line:disabled { @apply cursor-default; }
.tool-line:not(:disabled):hover { @apply bg-hover; }
.tool-kind { @apply w-4 text-muted text-center; }
.tool-label { @apply truncate; font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: 12.5px; }
.tool-item.failed .tool-label { @apply text-danger; }
.diff, .output { @apply ml-6; }
pre { @apply max-h-60 overflow-auto m-0 p-2 rounded-sm bg-code text-[12px] whitespace-pre; }
.del { @apply text-danger; }
.add { color: var(--accent); }
.turns li { @apply flex flex-wrap items-center gap-2; }
.turns pre { @apply w-full; }
.undo { @apply flex flex-col gap-1.5 p-2.5 border border-line rounded-md; }
</style>
