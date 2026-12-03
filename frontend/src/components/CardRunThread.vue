<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue';
import { api } from '../api';
import { getCardRun, type CardDetail, type CardRun } from '../board';
import { errorToast } from '../ui';
import AppButton from './AppButton.vue';
import AppIcon from './AppIcon.vue';
import CharacterPortrait from './CharacterPortrait.vue';
import ChatMessage from './ChatMessage.vue';
import type { Character, Message, StoredMessage } from '../types';

// A card run's own thread: what the non-coding worker said and read, and the
// run's status. It is read-only; the result is on the card, not in a composer.
const props = defineProps<{ runId: number; chars: Character[] }>();
const emit = defineEmits<{ project: [id: number] }>();

const run = ref<CardRun | null>(null);
const card = ref<CardDetail | null>(null);
const messages = ref<{ id: number; role: 'assistant' | 'tool'; content: string; at: string }[]>([]);
const ready = ref(false);
const loadError = ref('');
let timer = 0;
let loading = false;
let stopped = false;

const worker = computed(() => props.chars.find((c) => c.id === run.value?.characterId));
const status = computed(() => run.value?.status ?? 'loading');

onMounted(async () => {
  await load();
  ready.value = true;
});
onUnmounted(() => {
  stopped = true;
  clearTimeout(timer);
});

function schedule() {
  clearTimeout(timer);
  if (!stopped && run.value?.status === 'running') timer = window.setTimeout(load, 2000);
}

async function load() {
  if (loading) return;
  loading = true;
  try {
    loadError.value = '';
    const out = await getCardRun(props.runId);
    run.value = out.run;
    card.value = out.card;
    const res = await api<{ messages: StoredMessage[] }>(
      `/api/conversations/${encodeURIComponent(out.run.conversationId)}/messages?limit=1000`,
    );
    messages.value = res.messages
      .filter((m) => (m.role === 'assistant' || m.role === 'tool') && m.content)
      .map((m) => ({ id: m.id, role: m.role as 'assistant' | 'tool', content: m.content, at: m.createdAt }));
  } catch (err) {
    loadError.value = (err as Error).message || 'Could not load the run.';
    if (!ready.value) errorToast(err);
  } finally {
    loading = false;
    // A failed poll must not freeze the thread: try again while it is running.
    schedule();
  }
}

function message(m: { role: 'assistant' | 'tool'; content: string; at: string }): Message {
  return { role: 'assistant', content: m.content, at: m.at };
}

function when(value?: string | null): string {
  if (!value) return '';
  const d = new Date(value);
  return Number.isNaN(d.getTime()) ? '' : d.toLocaleString();
}
</script>

<template>
  <section class="chat-screen run-screen">
    <main>
      <header class="screen-head">
        <AppButton
          variant="ghost"
          @click="card && emit('project', card.projectId)"
        >
          <AppIcon name="arrowLeft" /> Project
        </AppButton>
        <span
          v-if="worker"
          class="head-avatar"
        ><CharacterPortrait
          :character="worker"
          class="mini"
        /></span>
        <div class="who">
          <h1 class="page-title">
            Card run #{{ runId }}
          </h1>
          <p>{{ card?.title ?? run?.characterName ?? 'Loading…' }}</p>
        </div>
        <span
          class="tag"
          :class="{ live: status === 'running', alert: status === 'failed' }"
        >{{ status }}</span>
      </header>

      <div
        id="log"
        class="run-log"
        role="log"
        aria-label="Card run conversation"
        :aria-busy="status === 'running'"
      >
        <div
          v-if="!messages.length"
          class="empty"
        >
          <p
            v-if="loadError"
            class="hint error"
            role="alert"
          >
            {{ loadError }}
          </p>
          <p
            v-else
            class="muted"
          >
            {{ ready ? (status === 'running' ? 'The worker is reading the card…' : 'This run left no messages.') : 'Loading…' }}
          </p>
          <AppButton
            v-if="loadError"
            variant="primary"
            @click="load"
          >
            Retry
          </AppButton>
        </div>
        <template
          v-for="m in messages"
          :key="m.id"
        >
          <ChatMessage
            v-if="m.role === 'assistant' && worker"
            :message="message(m)"
            :character="worker"
            :state="'idle'"
          />
          <details
            v-else
            class="tool-line"
          >
            <summary>Tool result · {{ when(m.at) }}</summary>
            <pre>{{ m.content }}</pre>
          </details>
        </template>
      </div>

      <p
        v-if="run && run.status !== 'running'"
        class="hint ended"
      >
        <strong>{{ run.status }}</strong>
        <span v-if="run.summary">: {{ run.summary }}</span>
        <span
          v-if="run.endedAt"
          class="muted"
        > · {{ when(run.endedAt) }}</span>
        <span class="muted"> The result is on the card; this run is read-only.</span>
      </p>
      <p
        v-else
        class="hint ended muted"
      >
        This run is read-only. The result is written on the card.
      </p>
    </main>
  </section>
</template>

<style scoped>
@reference "../style.css";

.run-screen .screen-head { @apply gap-2.5; }
.tag { @apply px-2 py-0.5 rounded-full border border-line text-muted text-[12px]; }
.tag.live { @apply border-accent text-accent; }
.tag.alert { @apply border-danger text-danger; }
.run-log { @apply flex flex-col gap-2 px-[max(24px,calc((100%-720px)/2))] py-3 overflow-y-auto; }
.tool-line { @apply text-[12px] text-muted; }
.tool-line summary { @apply cursor-pointer; }
.tool-line pre { @apply mt-1 p-2 max-h-48 overflow-auto rounded bg-code whitespace-pre-wrap text-[11.5px] text-soft; }
.ended { @apply mx-[max(24px,calc((100%-720px)/2))] mt-3; }
</style>
