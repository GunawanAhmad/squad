<script setup lang="ts">
import { nextTick, onMounted, ref } from 'vue';
import { api } from '../api';
import { play } from '../audio';
import { fmtDay } from '../labels';
import { ask, errorToast } from '../ui';
import AppIcon from './AppIcon.vue';
import type { Activity, Reminder, Task } from '../types';

// The Assistant's day: plans, what was logged, pending reminders. Direct edits
// go through the same validation the tools use.
const props = defineProps<{ day: string; conversationId: string }>();
const emit = defineEmits<{ close: []; changed: [] }>();

const plans = ref<Task[]>([]);
const earlier = ref<Task[]>([]);
const logged = ref<Activity[]>([]);
const reminders = ref<Reminder[]>([]);
const editing = ref(0); // the plan being renamed
const editText = ref('');

async function refresh() {
  if (!props.day) return;
  try {
    const [p, e, l, r] = await Promise.all([
      api<{ tasks: Task[] }>(`/api/assistant/tasks?plannedOn=${props.day}`),
      api<{ tasks: Task[] }>(`/api/assistant/tasks?status=open&openBefore=${props.day}&order=moved&limit=15`),
      api<{ activities: Activity[] }>(`/api/assistant/activities?from=${props.day}&to=${props.day}`),
      api<{ reminders: Reminder[] }>('/api/assistant/reminders?status=pending&limit=10'),
    ]);
    plans.value = p.tasks;
    earlier.value = e.tasks;
    logged.value = l.activities;
    reminders.value = r.reminders;
  } catch (err) {
    errorToast(err);
  }
}
defineExpose({ refresh });
onMounted(refresh);

async function patchPlan(t: Task, body: Record<string, unknown>) {
  try {
    await api(`/api/assistant/tasks/${t.id}`, { method: 'PATCH', body: JSON.stringify(body) });
    play('lock');
  } catch (err) {
    errorToast(err); // e.g. undo refused because it changed since
  }
  await refresh();
}

function startRename(t: Task) {
  editing.value = t.id;
  editText.value = t.title;
  void nextTick(() => document.getElementById(`plan-edit-${t.id}`)?.focus());
}

async function saveRename(t: Task) {
  const title = editText.value.trim();
  editing.value = 0;
  if (title && title !== t.title) await patchPlan(t, { title });
}

const plurals = { task: 'tasks', activity: 'activities', reminder: 'reminders' } as const;
type Row = { id: number; toolCallId?: number };

// A row the Assistant wrote is undone through its write (the same path as the
// chat's undo); a row made on this panel is deleted, after a confirm.
async function remove(kind: 'task' | 'activity' | 'reminder', row: Row, label: string) {
  if (!row.toolCallId && !await ask({ title: `Delete "${label}"?`, confirm: 'Delete', danger: true })) return;
  try {
    if (row.toolCallId) {
      await api('/api/assistant/undo', {
        method: 'POST',
        body: JSON.stringify({ toolCallId: row.toolCallId, kind, id: row.id, conversationId: props.conversationId }),
      });
    } else {
      await api(`/api/assistant/${plurals[kind]}/${row.id}`, { method: 'DELETE' });
    }
    play('back');
    await refresh();
    emit('changed');
  } catch (err) {
    errorToast(err); // "task #5 changed since (it is now done)"
  }
}

const removeLabel = (row: Row, what: string) => (row.toolCallId ? `Undo: ${what}` : `Delete: ${what}`);
</script>

<template>
  <aside
    class="today-panel"
    aria-label="Today"
  >
    <header class="panel-head">
      <h2 class="section-title">
        Today · {{ fmtDay(day) }}
      </h2>
      <button
        type="button"
        class="icon-btn"
        aria-label="Close the Today panel"
        @click="emit('close')"
      >
        <AppIcon name="close" />
      </button>
    </header>

    <section>
      <h3 class="label">
        Plans
      </h3>
      <p
        v-if="!plans.length"
        class="muted"
      >
        Nothing planned yet. Tell the Assistant what you want to get done.
      </p>
      <ul class="rows">
        <li
          v-for="t in plans"
          :key="t.id"
          :class="{ done: t.status === 'done' }"
        >
          <input
            type="checkbox"
            :checked="t.status === 'done'"
            :aria-label="'Done: ' + t.title"
            @change="patchPlan(t, { status: t.status === 'done' ? 'open' : 'done' })"
          >
          <input
            v-if="editing === t.id"
            :id="`plan-edit-${t.id}`"
            v-model="editText"
            class="row-edit"
            aria-label="Plan title"
            @keydown.enter.prevent="saveRename(t)"
            @keydown.esc.stop="editing = 0"
            @blur="saveRename(t)"
          >
          <span
            v-else
            class="title"
          >{{ t.title }}</span>
          <span
            v-if="t.timesMoved"
            class="tag"
            :title="'Moved ' + t.timesMoved + ' times'"
          >moved ×{{ t.timesMoved }}</span>
          <button
            type="button"
            class="icon-btn"
            :aria-label="'Rename: ' + t.title"
            :title="'Rename'"
            @click="startRename(t)"
          >
            <AppIcon name="edit" />
          </button>
          <button
            type="button"
            class="icon-btn"
            :aria-label="removeLabel(t, t.title)"
            :title="t.toolCallId ? 'Undo' : 'Delete'"
            @click="remove('task', t, t.title)"
          >
            <AppIcon :name="t.toolCallId ? 'undo' : 'trash'" />
          </button>
        </li>
      </ul>
      <details v-if="earlier.length">
        <summary>Still open from earlier ({{ earlier.length }})</summary>
        <ul class="rows">
          <li
            v-for="t in earlier"
            :key="t.id"
          >
            <input
              type="checkbox"
              :checked="false"
              :aria-label="'Done: ' + t.title"
              @change="patchPlan(t, { status: 'done' })"
            >
            <span class="title">{{ t.title }}</span>
            <span
              v-if="t.plannedOn"
              class="muted"
            >{{ fmtDay(t.plannedOn) }}</span>
            <button
              type="button"
              class="icon-btn"
              :aria-label="'Move to today: ' + t.title"
              title="Move to today"
              @click="patchPlan(t, { plannedOn: day })"
            >
              <AppIcon name="arrowRight" />
            </button>
            <button
              type="button"
              class="icon-btn"
              :aria-label="removeLabel(t, t.title)"
              :title="t.toolCallId ? 'Undo' : 'Delete'"
              @click="remove('task', t, t.title)"
            >
              <AppIcon :name="t.toolCallId ? 'undo' : 'trash'" />
            </button>
          </li>
        </ul>
      </details>
    </section>

    <section>
      <h3 class="label">
        Logged today
      </h3>
      <p
        v-if="!logged.length"
        class="muted"
      >
        Nothing logged yet.
      </p>
      <ul class="rows">
        <li
          v-for="a in logged"
          :key="a.id"
        >
          <span class="title">{{ a.description }}</span>
          <span
            v-if="a.minutes"
            class="muted"
          >{{ a.minutes }} min</span>
          <button
            type="button"
            class="icon-btn"
            :aria-label="removeLabel(a, a.description)"
            :title="a.toolCallId ? 'Undo' : 'Delete'"
            @click="remove('activity', a, a.description)"
          >
            <AppIcon :name="a.toolCallId ? 'undo' : 'trash'" />
          </button>
        </li>
      </ul>
    </section>

    <section>
      <h3 class="label">
        Reminders
      </h3>
      <p
        v-if="!reminders.length"
        class="muted"
      >
        None pending.
      </p>
      <ul class="rows">
        <li
          v-for="r in reminders"
          :key="r.id"
        >
          <span class="muted">{{ r.localTime }}</span>
          <span class="title">{{ r.text }}</span>
          <span
            v-if="r.repeat"
            class="tag"
          >{{ r.repeat }}</span>
          <button
            type="button"
            class="icon-btn"
            :aria-label="removeLabel(r, r.text)"
            :title="r.toolCallId ? 'Undo' : 'Delete'"
            @click="remove('reminder', r, r.text)"
          >
            <AppIcon :name="r.toolCallId ? 'undo' : 'trash'" />
          </button>
        </li>
      </ul>
    </section>
  </aside>
</template>
