<script setup lang="ts">
import { computed } from 'vue';
import type { Board, BoardCard, BoardColumn } from '../board';
import type { Character } from '../types';
import CharacterPortrait from './CharacterPortrait.vue';

// The board: columns left to right, each card with its assignee, live state
// and latest result. The first column is intake and the last is Done; neither
// starts work. Clicking a card opens its detail.
const props = defineProps<{ board: Board; chars: Character[] }>();
const emit = defineEmits<{ openCard: [id: number]; newCard: [columnId: number] }>();

function cardsIn(column: BoardColumn): BoardCard[] {
  return props.board.cards.filter((c) => c.columnId === column.id);
}

function person(id: string): Character | undefined {
  return props.chars.find((c) => c.id === id);
}

function columnOf(card: BoardCard): BoardColumn | undefined {
  return props.board.columns.find((c) => c.id === card.columnId);
}

function status(card: BoardCard): string {
  if (card.needsApproval) return 'Needs approval';
  if (card.state === 'stalled') return card.stateReason || 'Waiting for you';
  if (card.state === 'working') {
    if (card.latestTaskId && card.latestTaskOpen && !card.latestTaskRunning) return `Reply in task #${card.latestTaskId}`;
    return card.latestTaskId ? `Working · task #${card.latestTaskId}` : 'Working';
  }
  if (card.state === 'queued') return card.stateReason || 'Queued';
  if (columnOf(card)?.gate) return 'Waits for you';
  return '';
}

function statusClass(card: BoardCard): string {
  if (card.needsApproval || card.state === 'stalled') return 'alert';
  if (card.state === 'working' && card.latestTaskOpen && !card.latestTaskRunning) return 'alert';
  if (card.state === 'working') return 'live';
  if (card.state === 'queued') return 'queued';
  return '';
}

const empty = computed(() => props.board.cards.length === 0);
</script>

<template>
  <div class="board-view">
    <p
      v-if="empty"
      class="board-empty muted"
    >
      No cards yet. New card puts one on the board, and a work column starts its assignee.
    </p>
    <div
      class="board"
      role="list"
      aria-label="Project board"
    >
      <section
        v-for="col in board.columns"
        :key="col.id"
        class="column"
        :class="{ gate: col.gate, edge: !col.work }"
        role="listitem"
      >
        <header class="column-head">
          <h2 class="column-name">
            {{ col.name }}
          </h2>
          <span
            v-if="col.gate"
            class="column-tag"
          >Waits for you</span>
          <span
            v-else-if="col.isFirst"
            class="column-tag"
          >Intake</span>
          <span
            v-else-if="col.isLast"
            class="column-tag"
          >Done</span>
          <span class="column-count">{{ cardsIn(col).length }}</span>
        </header>
        <p
          v-if="!cardsIn(col).length"
          class="column-empty muted"
        >
          No cards
        </p>
        <button
          v-for="card in cardsIn(col)"
          :key="card.id"
          type="button"
          class="card"
          @click="emit('openCard', card.id)"
        >
          <span class="card-title">{{ card.title }}</span>
          <span class="card-person">
            <span
              v-if="person(card.assignee)"
              class="card-avatar"
              :style="{ '--accent': person(card.assignee)!.ui.accentColor }"
            ><CharacterPortrait
              :character="person(card.assignee)!"
              class="mini"
            /></span>
            {{ card.assigneeName || card.assignee }}
          </span>
          <span
            v-if="status(card)"
            class="card-status"
            :class="statusClass(card)"
          >{{ status(card) }}</span>
          <span
            v-if="card.latestResult"
            class="card-result"
          >
            <span class="card-result-author">{{ card.latestResult.authorName }}:</span>
            {{ card.latestResult.text }}
          </span>
        </button>
        <button
          v-if="col.work"
          type="button"
          class="column-add muted"
          @click="emit('newCard', col.id)"
        >
          + New card
        </button>
      </section>
    </div>
  </div>
</template>

<style scoped>
@reference "../style.css";

.board-view { @apply flex-1 min-h-0 overflow-x-auto p-3; }
.board-empty { @apply px-2 pb-2; }
.board { @apply flex gap-3 h-full min-h-0 items-start; }
.column { @apply flex flex-col gap-2 w-64 shrink-0 max-h-full min-h-24 p-2 rounded-lg border border-line bg-surface overflow-y-auto; }
.column.gate { @apply border-dashed; }
.column.edge { @apply bg-surface-deep; }
.column-head { @apply flex items-center gap-1.5 px-1; }
.column-name { @apply m-0 text-[13px] font-semibold uppercase tracking-wide text-muted; }
.column-tag { @apply px-1.5 rounded-full border border-line text-[10.5px] text-muted; }
.column-count { @apply ml-auto text-[11px] text-muted; }
.column-empty { @apply px-1 text-[12px]; }
.card { @apply flex flex-col items-start gap-1 w-full p-2.5 border border-line rounded-md bg-bg text-left text-text cursor-pointer; }
.card:hover { @apply bg-hover; }
.card-title { @apply text-[13.5px] font-medium leading-snug; }
.card-person { @apply flex items-center gap-1 text-[11.5px] text-muted; }
.card-avatar { @apply inline-flex w-4 h-4; }
.card-status { @apply px-1.5 rounded-full border border-line text-[10.5px] text-muted; }
.card-status.live { @apply border-accent text-accent; }
.card-status.alert { @apply border-danger text-danger; }
.card-status.queued { @apply border-line text-muted; }
.card-result { @apply text-[11.5px] text-muted line-clamp-3; }
.card-result-author { @apply text-text; }
.column-add { @apply w-full p-1.5 border-0 rounded-md bg-transparent text-left text-[12px] cursor-pointer; }
.column-add:hover { @apply bg-hover text-text; }
</style>
