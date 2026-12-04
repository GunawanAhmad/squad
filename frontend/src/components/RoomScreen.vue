<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue';
import { api } from '../api';
import { readNDJSON } from '../ndjson';
import { useStickyScroll } from '../scroll';
import { ask, errorToast } from '../ui';
import CharacterPortrait from './CharacterPortrait.vue';
import ChatMessage from './ChatMessage.vue';
import AppButton from './AppButton.vue';
import AppIcon from './AppIcon.vue';
import RoomSheet from './RoomSheet.vue';
import type { Character, Message, PortraitState, Room, StoredMessage } from '../types';

const props = defineProps<{ room: Room; chars: Character[]; shown?: boolean }>();
const emit = defineEmits<{ updated: [Room]; deleted: [id: string]; pick: [Character] }>();

const messages = ref<Message[]>([]);
const input = ref('');
const busy = ref(false);
const ready = ref(false);
const viewing = ref<number | null>(null); // a past session being read, null for the current one
const inputEl = ref<HTMLTextAreaElement | null>(null);
const logEl = ref<HTMLElement | null>(null);
const sheet = ref<InstanceType<typeof RoomSheet>>();
let controller: AbortController | null = null;
let follow = 0;
// A reply sent before the page was left runs on without this page's stream.
const following = ref(false);
const working = computed(() => busy.value || following.value);

const { unseen, onScroll, toBottom } = useStickyScroll(logEl, messages);

const members = computed(() =>
  props.room.members.map((id) => props.chars.find((c) => c.id === id)).filter((c): c is Character => Boolean(c)),
);
// One fallback for user rows and for a character that is no longer listed.
const fallbackChar = computed<Character>(() => members.value[0] ?? props.chars[0]!);
const canSend = computed(() => ready.value && viewing.value === null);

function charFor(id?: string): Character | undefined {
  return props.chars.find((c) => c.id === id);
}

// The chat links a task's start and finish lines ("Started task #3: …") to
// the task's own thread.
function linked(m: Message): Message {
  if (m.role !== 'assistant' || !m.content.includes('task #')) return m;
  const content = m.content.replace(/\btask #(\d+)\b/gi, (all, n) => `[${all}](/tasks/${n})`);
  return content === m.content ? m : { ...m, content };
}

function stateFor(i: number): PortraitState {
  if (!busy.value || i !== messages.value.length - 1) return 'idle';
  return messages.value[i]!.content ? 'talking' : 'thinking';
}

// Who answers next, as the server decides it: everyone @mentioned, in order;
// otherwise the last character who spoke; in a new room, the first member.
const nextUp = computed(() => {
  const text = input.value.toLowerCase();
  const mentioned = members.value
    .map((c) => ({ c, at: Math.min(...[c.name, c.id].map((n) => text.indexOf('@' + n.toLowerCase())).map((i) => (i < 0 ? Infinity : i))) }))
    .filter((m) => m.at !== Infinity)
    .sort((a, b) => a.at - b.at)
    .map((m) => m.c.name);
  if (mentioned.length) return mentioned;
  const last = [...messages.value].reverse().find((m) => m.role === 'assistant' && m.speaker)?.speaker;
  const who = charFor(last) ?? members.value[0];
  return who ? [who.name] : [];
});

async function load(scroll = true) {
  const q = viewing.value === null ? '' : `?session=${viewing.value}`;
  const res = await api<{ messages: StoredMessage[]; running?: boolean }>(`/api/rooms/${props.room.id}/messages${q}`);
  messages.value = res.messages
    .filter((m) => m.role === 'user' || m.role === 'assistant')
    .map((m) => ({ role: m.role as 'user' | 'assistant', content: m.content, speaker: m.speaker, at: m.createdAt }));
  if (scroll) void nextTick(toBottom);
  followTurn(!!res.running);
}

// followTurn polls a reply running without this page's stream until it ends;
// each poll shows what the room has said so far.
function followTurn(running: boolean) {
  clearTimeout(follow);
  following.value = running && viewing.value === null;
  if (!following.value) return;
  follow = window.setTimeout(async () => {
    try {
      await load(false);
    } catch {
      followTurn(true); // the app restarting: try again
    }
  }, 2000);
}

async function stop() {
  controller?.abort();
  try {
    await api<void>(`/api/rooms/${props.room.id}/stop`, { method: 'POST' });
    if (following.value) await load();
  } catch (err) {
    errorToast(err);
  }
}

onMounted(async () => {
  try {
    await load();
  } catch (err) {
    errorToast(err);
  } finally {
    ready.value = true;
    void nextTick(() => inputEl.value?.focus());
  }
});
onUnmounted(() => {
  controller?.abort(); // the reply runs on; reopening the room follows it
  clearTimeout(follow);
});

// The project screen keeps this chat mounted while Board is showing. Its first
// scroll and focus happen while hidden, so repeat them when the tab comes back.
watch(() => props.shown, (on) => {
  if (!on) return;
  void nextTick(() => {
    toBottom();
    inputEl.value?.focus();
  });
});

async function view(session: number | null) {
  if (session === props.room.session) session = null;
  controller?.abort();
  busy.value = false;
  viewing.value = session;
  try {
    await load();
  } catch (err) {
    errorToast(err);
  }
}

function resize() {
  const el = inputEl.value;
  if (!el) return;
  el.style.height = '';
  el.style.height = el.scrollHeight - el.clientHeight + el.offsetHeight + 'px';
}

// "@" picker: the "@word" just before the caret, if any. The server matches
// "@" + a member's whole name, so picking inserts the full name.
const mention = ref<{ start: number; query: string } | null>(null);
const active = ref(0);
const matches = computed(() => {
  if (!mention.value) return [];
  const q = mention.value.query.toLowerCase();
  return members.value.filter((c) => c.name.toLowerCase().startsWith(q) || c.id.startsWith(q));
});

function updateMention() {
  const el = inputEl.value;
  if (!el) return;
  const before = input.value.slice(0, el.selectionStart);
  const m = /(^|\s)@([^\s@]*)$/.exec(before);
  mention.value = m ? { start: before.length - m[2]!.length - 1, query: m[2]! } : null;
  active.value = 0;
}

function pick(c: Character) {
  const el = inputEl.value;
  if (!el || !mention.value) return;
  const text = `@${c.name} `;
  const caret = mention.value.start + text.length;
  input.value = input.value.slice(0, mention.value.start) + text + input.value.slice(el.selectionStart);
  mention.value = null;
  void nextTick(() => {
    el.focus();
    el.setSelectionRange(caret, caret);
    resize();
  });
}

// Escape closes the picker and nothing else: it never leaves the room.
function onKeydown(e: KeyboardEvent) {
  const n = matches.value.length;
  if (n && (e.key === 'ArrowDown' || e.key === 'ArrowUp')) {
    e.preventDefault();
    active.value = (active.value + (e.key === 'ArrowDown' ? 1 : n - 1)) % n;
  } else if (n && (e.key === 'Enter' || e.key === 'Tab') && !e.isComposing) {
    e.preventDefault();
    pick(matches.value[active.value]!);
  } else if (n && e.key === 'Escape') {
    e.stopPropagation();
    mention.value = null;
  } else if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) {
    e.preventDefault();
    void send();
  }
}

function retry(i: number) {
  const text = messages.value[i]?.retry;
  if (!text || working.value) return;
  const before = messages.value[i - 1];
  const dropUser = before?.role === 'user' && before.content === text;
  messages.value.splice(dropUser ? i - 1 : i, dropUser ? 2 : 1);
  void send(text);
}

async function send(again?: string) {
  const text = (again ?? input.value).trim();
  if (!text || working.value || !canSend.value) return;
  if (again === undefined) {
    input.value = '';
    if (inputEl.value) inputEl.value.style.height = '';
  }

  // The user may start a new session or leave mid-stream, so keep this list.
  const list = messages.value;
  list.push({ role: 'user', content: text, at: new Date().toISOString() });
  busy.value = true;
  toBottom();
  controller = new AbortController();
  let reply: Message | null = null;
  let failed = '';

  try {
    const res = await fetch(`/api/rooms/${props.room.id}/messages`, {
      method: 'POST',
      signal: controller.signal,
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ content: text }),
    });
    if (!res.ok) throw new Error((await res.text()).trim() || res.statusText);

    for await (const e of readNDJSON(res)) {
      if (e.type === 'speaker') {
        list.push({ role: 'assistant', content: '', tools: [], speaker: e.name, at: new Date().toISOString() });
        reply = list.at(-1)!; // the reactive proxy, so streamed edits re-render
      } else if (e.type === 'text') {
        if (!reply) { // a model that never announced itself still gets a bubble
          list.push({ role: 'assistant', content: '', tools: [], speaker: fallbackChar.value.id });
          reply = list.at(-1)!;
        }
        reply.content += e.delta;
      } else if (e.type === 'tool' && reply) {
        reply.tools!.push({ name: e.name, args: e.args, id: e.id });
      } else if (e.type === 'error') {
        throw new Error(e.message);
      }
    }
  } catch (err) {
    const e = err as Error;
    if (e.name === 'AbortError') {
      if (reply) reply.stopped = true;
    } else {
      failed = e.message;
    }
  } finally {
    // A speaker event with no text (a failed turn) leaves an empty bubble.
    // After a new session the list is stale: don't bring it back.
    if (messages.value === list) {
      const kept = list.filter((m) => m.role !== 'assistant' || m.content || m.tools?.length || m.stopped);
      if (failed) kept.push({ role: 'error', content: failed, retry: text });
      messages.value = kept;
      busy.value = false;
    }
  }
}

async function newSession() {
  const ok = await ask({
    title: `Start a new session in ${props.room.name}?`,
    body: 'The transcript starts empty. Everything said so far stays in each member\'s memory, and you can reread it from the room\'s Sessions.',
    confirm: 'New session',
  });
  if (!ok) return;
  controller?.abort();
  busy.value = false;
  followTurn(false);
  try {
    // The old session's reply would hold the room: end it first.
    await api<void>(`/api/rooms/${props.room.id}/stop`, { method: 'POST' });
    const room = await api<Room>(`/api/rooms/${props.room.id}/sessions`, { method: 'POST' });
    emit('updated', room);
    viewing.value = null;
    messages.value = [];
  } catch (err) {
    errorToast(err);
  }
}
</script>

<template>
  <section class="chat-screen room-screen">
    <main>
      <header class="screen-head">
        <span class="head-stack">
          <span
            v-for="m in members.slice(0, 3)"
            :key="m.id"
            class="head-avatar"
            :style="{ '--accent': m.ui.accentColor }"
          ><CharacterPortrait
            :character="m"
            class="mini"
          /></span>
        </span>
        <div class="who">
          <h1 class="page-title">
            {{ room.name }}
          </h1>
          <p>{{ members.map((m) => m.name).join(' · ') }}</p>
        </div>
        <AppButton @click="newSession">
          <AppIcon name="plus" /> <span class="hide-narrow">New session</span>
        </AppButton>
        <AppButton
          class="icon"
          :aria-label="`About ${room.name}: members, sessions, settings`"
          title="Members, sessions, settings"
          @click="sheet?.open()"
        >
          <AppIcon name="info" />
        </AppButton>
      </header>

      <div
        v-if="viewing !== null"
        class="banner"
      >
        <span>Session {{ viewing + 1 }} of {{ room.session + 1 }}. Past sessions are read-only.</span>
        <AppButton @click="view(null)">
          Back to the current session
        </AppButton>
      </div>

      <div
        id="log"
        ref="logEl"
        role="log"
        aria-label="Room conversation"
        :aria-busy="working"
        @scroll="onScroll"
      >
        <div
          v-if="!messages.length"
          class="empty"
        >
          <p class="muted">
            {{ !ready ? 'Loading…' : viewing !== null ? 'Nothing was said in this session.' : 'Say something, or type @ to pick who should answer.' }}
          </p>
        </div>
        <ChatMessage
          v-for="(m, i) in messages"
          :key="i"
          :message="linked(m)"
          :character="charFor(m.speaker) ?? fallbackChar"
          :show-name="m.role === 'assistant' && (messages[i - 1]?.speaker !== m.speaker || messages[i - 1]?.role !== 'assistant')"
          :state="stateFor(i)"
          :style="m.role === 'assistant' ? { '--accent': (charFor(m.speaker) ?? fallbackChar).ui.accentColor } : undefined"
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

      <p
        v-if="canSend && nextUp.length && !working"
        class="next-up"
        aria-live="polite"
      >
        <AppIcon
          name="arrowRight"
          :size="14"
        /> {{ nextUp.join(', then ') }} will reply
      </p>
      <form
        class="composer"
        @submit.prevent="send()"
      >
        <ul
          v-if="matches.length"
          id="mention-list"
          class="mention-list"
          role="listbox"
          aria-label="Mention a member"
        >
          <li
            v-for="(c, i) in matches"
            :id="`mention-${c.id}`"
            :key="c.id"
            role="option"
            :aria-selected="i === active"
            :style="{ '--accent': c.ui.accentColor }"
            @mousedown.prevent="pick(c)"
            @mouseenter="active = i"
          >
            <span class="mention-name">{{ c.name }}</span>
            <span class="muted">{{ c.ui.tagline }}</span>
          </li>
        </ul>
        <textarea
          ref="inputEl"
          v-model="input"
          rows="1"
          :placeholder="!ready ? 'Loading…' : viewing !== null ? 'Go back to the current session to chat' : 'Message the room… (@ to mention)'"
          aria-label="Message the room"
          aria-controls="mention-list"
          :aria-expanded="matches.length > 0"
          :aria-activedescendant="matches.length ? `mention-${matches[active]?.id}` : undefined"
          :disabled="!canSend"
          @input="resize(); updateMention()"
          @click="updateMention"
          @keydown="onKeydown"
          @blur="mention = null"
        />
        <AppButton
          v-if="working"
          type="button"
          class="icon"
          aria-label="Stop the replies"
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

    <RoomSheet
      ref="sheet"
      :room="room"
      :chars="chars"
      :viewing="viewing"
      @renamed="emit('updated', $event)"
      @updated="emit('updated', $event)"
      @deleted="emit('deleted', $event)"
      @view="view"
      @pick="emit('pick', $event)"
    />
  </section>
</template>
