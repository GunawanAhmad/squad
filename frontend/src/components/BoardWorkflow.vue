<script setup lang="ts">
import { computed, reactive, ref } from 'vue';
import {
  createColumn, deleteColumn, getBoard, orderColumns, updateColumn,
  type BoardColumn,
} from '../board';
import { ask, errorToast, toast } from '../ui';
import AppButton from './AppButton.vue';
import AppDialog from './AppDialog.vue';
import AppIcon from './AppIcon.vue';
import AppSelect from './AppSelect.vue';
import type { Character } from '../types';

// The workflow is yours: add, rename, reorder and delete empty columns, set a
// default owner and toggle a gate. Characters have no tools for any of this.
const props = defineProps<{ projectId: number; members: Character[] }>();
const emit = defineEmits<{ changed: [] }>();

const dialog = ref<InstanceType<typeof AppDialog>>();
const columns = ref<BoardColumn[]>([]);
const names = reactive<Record<number, string>>({});
const newName = ref('');
const error = ref('');
const ownerOptions = computed(() => [
  { value: '', label: 'Keep assignee' },
  ...props.members.map((m) => ({ value: m.id, label: m.name })),
]);

async function open() {
  dialog.value?.open();
  await load();
}

defineExpose({ open });

async function load() {
  try {
    const board = await getBoard(props.projectId);
    columns.value = board.columns;
    for (const c of board.columns) names[c.id] = c.name;
  } catch (err) {
    errorToast(err);
  }
}

function changed() {
  emit('changed');
}

async function add() {
  const name = newName.value.trim();
  if (!name) return;
  try {
    await createColumn(props.projectId, name);
    newName.value = '';
    await load();
    changed();
  } catch (err) {
    errorToast(err);
  }
}

async function rename(col: BoardColumn) {
  const name = (names[col.id] ?? '').trim();
  if (!name || name === col.name) {
    names[col.id] = col.name;
    return;
  }
  try {
    await updateColumn(col.id, { name });
    await load();
    changed();
  } catch (err) {
    errorToast(err);
    names[col.id] = col.name;
  }
}

async function toggleGate(col: BoardColumn, e: Event) {
  const on = (e.target as HTMLInputElement).checked;
  try {
    await updateColumn(col.id, { gate: on });
    await load();
    changed();
  } catch (err) {
    errorToast(err);
    (e.target as HTMLInputElement).checked = col.gate;
  }
}

async function setOwner(col: BoardColumn, owner: string) {
  try {
    await updateColumn(col.id, { defaultOwner: owner });
    await load();
    changed();
  } catch (err) {
    errorToast(err);
  }
}

async function move(index: number, by: number) {
  const ids = columns.value.map((c) => c.id);
  const at = index + by;
  if (at < 0 || at >= ids.length) return;
  [ids[index], ids[at]] = [ids[at]!, ids[index]!];
  try {
    columns.value = await orderColumns(props.projectId, ids);
    changed();
  } catch (err) {
    errorToast(err);
    await load();
  }
}

async function remove(col: BoardColumn) {
  const ok = await ask({
    title: `Delete the ${col.name} column?`,
    body: 'Only an empty column can go. Cards never disappear with a column.',
    confirm: 'Delete column',
    danger: true,
  });
  if (!ok) return;
  try {
    await deleteColumn(col.id);
    toast(`${col.name} deleted.`);
    await load();
    changed();
  } catch (err) {
    errorToast(err);
  }
}
</script>

<template>
  <AppDialog
    ref="dialog"
    title="Workflow"
    wide
  >
    <div class="workflow">
      <p class="muted hint">
        Cards start work in the columns between the first (intake) and last (Done).
        A gate waits for you. A column's default owner reassigns a card as it enters.
      </p>
      <p
        v-if="error"
        class="hint error"
      >
        {{ error }}
      </p>
      <ol class="columns">
        <li
          v-for="(col, i) in columns"
          :key="col.id"
          class="column"
        >
          <div class="order">
            <AppButton
              variant="ghost"
              class="icon"
              :disabled="i === 0"
              :aria-label="`Move ${col.name} left`"
              title="Move left"
              @click="move(i, -1)"
            >
              ↑
            </AppButton>
            <AppButton
              variant="ghost"
              class="icon"
              :disabled="i === columns.length - 1"
              :aria-label="`Move ${col.name} right`"
              title="Move right"
              @click="move(i, 1)"
            >
              ↓
            </AppButton>
          </div>
          <label class="field name">
            <span class="label">Name</span>
            <input
              v-model="names[col.id]"
              type="text"
              maxlength="60"
              @change="rename(col)"
              @keydown.enter.prevent="rename(col)"
            >
          </label>
          <label class="field">
            <span class="label">Default owner</span>
            <AppSelect
              :model-value="col.defaultOwner"
              :options="ownerOptions"
              :aria-label="`Default owner of ${col.name}`"
              @change="setOwner(col, $event)"
            />
          </label>
          <label
            class="field gate"
            :class="{ disabled: col.isFirst || col.isLast }"
          >
            <span class="label">Gate</span>
            <input
              type="checkbox"
              :checked="col.gate"
              :disabled="col.isFirst || col.isLast"
              :title="col.isFirst || col.isLast ? 'The first and last columns never start work.' : 'Cards wait here for you.'"
              @change="toggleGate(col, $event)"
            >
            <span class="muted">{{ col.isFirst ? 'Intake' : col.isLast ? 'Done' : 'Waits for you' }}</span>
          </label>
          <AppButton
            variant="danger"
            class="remove"
            :aria-label="`Delete ${col.name}`"
            @click="remove(col)"
          >
            <AppIcon name="trash" />
          </AppButton>
        </li>
      </ol>
      <form
        class="add"
        @submit.prevent="add"
      >
        <label class="field">
          <span class="label">New column</span>
          <input
            v-model="newName"
            type="text"
            maxlength="60"
            placeholder="Review"
          >
        </label>
        <AppButton
          :disabled="!newName.trim()"
        >
          <AppIcon name="plus" /> Add before Done
        </AppButton>
      </form>
    </div>
  </AppDialog>
</template>

<style scoped>
@reference "../style.css";

.workflow { @apply flex flex-col gap-3; }
.columns { @apply flex flex-col gap-2 m-0 p-0 list-none; }
.column { @apply grid grid-cols-[auto_1.4fr_1fr_auto_auto] items-end gap-2 p-2 border border-line rounded-md bg-surface; }
.order { @apply flex gap-0.5; }
.name { @apply min-w-0; }
.gate { @apply flex-row items-center gap-1.5 pb-1; }
.gate.disabled { @apply opacity-60; }
.remove { @apply justify-self-end; }
.add { @apply flex items-end gap-2 pt-2 border-t border-line; }
@media (max-width: 700px) {
  .column { @apply grid-cols-1 items-stretch; }
  .gate { @apply flex-row; }
  .add { @apply flex-col items-stretch; }
}
</style>
