<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref } from 'vue';
import { api } from '../api';
import { applyEvent, getTask, stopTask, type TaskState } from '../coding';
import { readNDJSON } from '../ndjson';
import { useStickyScroll } from '../scroll';
import { errorToast } from '../ui';
import AppButton from './AppButton.vue';
import AppIcon from './AppIcon.vue';
import CharacterPortrait from './CharacterPortrait.vue';
import ChatMessage from './ChatMessage.vue';
import TaskCard from './TaskCard.vue';
import type { Character, Message, PortraitState, StoredMessage } from '../types';

// A task's own thread: the coder's conversation for one task, with the task
// card above it. The project chat links here; the thread ends with the task.
const props = defineProps<{ taskId: number; chars: Character[] }>();
const emit = defineEmits<{ project: [id: number]; pick: [Character] }>();

const task = ref<TaskState | null>(null);
const messages = ref<Message[]>([]);
const input = ref('');
const busy = ref(false);
const ready = ref(false);
const inputEl = ref<HTMLTextAreaElement | null>(null);
const logEl = ref<HTMLElement | null>(null);
let controller: AbortController | null = null;
let follow = 0;

const conversationId = computed(() => task.value?.conversationId ?? `task:${props.taskId}`);
const coder = computed(() => props.chars.find((c) => c.id === task.value?.characterId) ?? props.chars[0]!);
const working = computed(() => busy.value || !!task.value?.running);
const canSend = computed(() => ready.value && task.value?.status === 'open');
const { unseen, onScroll, toBottom } = useStickyScroll(logEl, messages);

const portraitState = computed<PortraitState>(() => {
  if (!busy.value) return 'idle';
  return messages.value.at(-1)?.content ? 'talking' : 'thinking';
});

onMounted(async () => {
  try {
    await loadAll();
  } catch (err) {
    errorToast(err);
  } finally {
    ready.value = true;
    void nextTick(() => {
      toBottom();
      inputEl.value?.focus();
    });
  }
});
onUnmounted(() => {
  controller?.abort();
  clearTimeout(follow);
});

async function loadAll() {
  task.value = await getTask(props.taskId);
  await loadMessages();
  followTask();
}

function rpcID(): string {
  return conversationId.value;
}

async function loadMessages() {
  const res = await api<{ messages: StoredMessage[] }>(`/api/conversations/${rpcID()}/messages?limit=1000`);
  messages.value = res.messages
    .filter((m) => (m.role === 'user' || m.role === 'assistant') && m.content)
    .map((m) => ({ role: m.role as 'user' | 'assistant', content: m.content, at: m.createdAt }));
}

// followTask polls a turn that runs without this thread's stream until it
// ends, then loads what it wrote.
function followTask() {
  clearTimeout(follow);
  const t = task.value;
  if (!t?.running || busy.value) return;
  follow = window.setTimeout(async () => {
    try {
      const now = await getTask(t.id);
      if (task.value?.id !== t.id || busy.value) return;
      task.value = now;
      if (!now.running) await loadMessages();
    } catch {
      // the app restarting: try again on the next tick
    }
    followTask();
  }, 2000);
}

function resize() {
  const el = inputEl.value;
  if (!el) return;
  el.style.height = '';
  el.style.height = el.scrollHeight - el.clientHeight + el.offsetHeight + 'px';
}

function onEnter(e: KeyboardEvent) {
  if (e.shiftKey || e.isComposing) return;
  e.preventDefault();
  void send();
}

async function send() {
  const text = input.value.trim();
  if (!text || working.value || !canSend.value) return;
  input.value = '';
  if (inputEl.value) inputEl.value.style.height = '';

  const list = messages.value;
  list.push({ role: 'user', content: text, at: new Date().toISOString() });
  const reply: Message = { role: 'assistant', content: '', tools: [], at: new Date().toISOString() };
  list.push(reply);
  busy.value = true;
  toBottom();
  controller = new AbortController();
  let failed = '';

  try {
    const res = await fetch(`/api/conversations/${rpcID()}/messages`, {
      method: 'POST',
      signal: controller.signal,
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ content: text }),
    });
    if (!res.ok) throw new Error((await res.text()).trim() || res.statusText);

    for await (const e of readNDJSON(res)) {
      if (e.type === 'text') reply.content += e.delta;
      else if (e.type === 'tool') reply.tools!.push({ name: e.name, args: e.args, id: e.id });
      else if (e.type === 'task' && task.value) applyEvent(task.value, e.data);
      else if (e.type === 'done') task.value = await getTask(props.taskId);
      else if (e.type === 'error') throw new Error(e.message);
    }
  } catch (err) {
    const e = err as Error;
    if (e.name === 'AbortError') reply.stopped = true;
    else failed = e.message;
  } finally {
    if (messages.value === list) {
      if (!reply.tools?.length) delete reply.tools;
      if (!reply.content && !reply.tools && !reply.stopped) list.splice(list.indexOf(reply), 1);
      if (failed) list.push({ role: 'error', content: failed, retry: text });
      busy.value = false;
      toBottom();
    }
    try {
      await loadMessages();
      task.value = await getTask(props.taskId);
    } catch {
      // the stream's copy stays; the next load catches up
    }
    followTask();
  }
}

function retry(i: number) {
  const text = messages.value[i]?.retry;
  if (!text || working.value) return;
  const before = messages.value[i - 1];
  const dropUser = before?.role === 'user' && before.content === text;
  messages.value.splice(dropUser ? i - 1 : i, dropUser ? 2 : 1);
  input.value = text;
  void send();
}

async function stop() {
  const t = task.value;
  if (t?.status === 'open' && working.value) await stopTask(t.id).catch(errorToast);
  controller?.abort();
}
</script>

<template>
  <section class="chat-screen task-screen">
    <main>
      <header class="screen-head">
        <AppButton
          variant="ghost"
          @click="task && emit('project', task.projectId)"
        >
          <AppIcon name="arrowRight" /> Project
        </AppButton>
        <span class="head-avatar"><CharacterPortrait
          :character="coder"
          class="mini"
        /></span>
        <div class="who">
          <h1 class="page-title">
            Task #{{ taskId }}
          </h1>
          <p>{{ task?.goal ?? 'Loading…' }}</p>
        </div>
        <span
          v-if="task"
          class="tag"
          :class="{ live: task.status === 'open' }"
        >{{ task.status === 'open' ? 'Open' : task.status }}</span>
      </header>

      <div
        id="log"
        ref="logEl"
        role="log"
        aria-label="Task conversation"
        :aria-busy="busy"
        @scroll="onScroll"
      >
        <div
          v-if="!messages.length"
          class="empty"
        >
          <p class="muted">
            {{ ready ? 'No messages in this task yet. The task card above shows its work.' : 'Loading…' }}
          </p>
        </div>
        <ChatMessage
          v-for="(m, i) in messages"
          :key="i"
          :message="m"
          :character="coder"
          :show-name="m.role === 'assistant' && messages[i - 1]?.role !== 'assistant'"
          :state="i === messages.length - 1 ? portraitState : 'idle'"
          @retry="retry(i)"
        />
      </div>
      <button
        v-if="unseen"
        type="button"
        class="new-pill"
        @click="toBottom"
      >
        <AppIcon
          name="arrowDown"
          :size="14"
        /> New messages
      </button>

      <TaskCard
        v-if="task"
        :task="task"
        :busy="working"
        @closed="task && (task.status = 'closed')"
        @decided="(aid) => { if (task) task.approvals = task.approvals.filter((a) => a.id !== aid) }"
        @undone="(tid) => { const t = task?.turns.find((x) => x.id === tid); if (t) t.undone = true }"
      />

      <p
        v-if="task && task.status !== 'open'"
        class="hint ended"
      >
        This task has ended. Ask for the next change in the project chat.
      </p>
      <form
        v-else
        class="composer"
        @submit.prevent="send()"
      >
        <textarea
          ref="inputEl"
          v-model="input"
          rows="1"
          :placeholder="!ready ? 'Loading…' : `Message ${coder.name} about this task…`"
          aria-label="Message about this task"
          :disabled="!canSend"
          @input="resize"
          @keydown.enter="onEnter"
        />
        <AppButton
          v-if="working"
          type="button"
          class="icon"
          aria-label="Stop the turn"
          title="Stop"
          @click="stop"
        >
          <AppIcon name="stop" />
        </AppButton>
        <AppButton
          v-else
          variant="primary"
          class="icon"
          aria-label="Send"
          title="Send (Enter)"
          :disabled="!canSend || !input.trim()"
        >
          <AppIcon name="send" />
        </AppButton>
      </form>
    </main>
  </section>
</template>

<style scoped>
@reference "../style.css";

.task-screen .screen-head { @apply gap-2.5; }
.tag { @apply px-2 py-0.5 rounded-full border border-line text-muted text-[12px]; }
.tag.live { @apply border-accent text-accent; }
.ended { @apply mx-[max(24px,calc((100%-720px)/2))] mt-3; }
</style>
