<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue';
import { api } from '../api';
import { daily, fetchDue, markSeen, notify } from '../daily';
import { fmtDay, fmtWhen } from '../labels';
import { readNDJSON } from '../ndjson';
import { useStickyScroll } from '../scroll';
import { ask, errorToast, toast } from '../ui';
import CharacterPortrait from './CharacterPortrait.vue';
import CharacterSheet from './CharacterSheet.vue';
import ChatMessage from './ChatMessage.vue';
import AppButton from './AppButton.vue';
import AppSelect from './AppSelect.vue';
import AppIcon from './AppIcon.vue';
import TodayPanel from './TodayPanel.vue';
import type { Character, Conversation, LegacyChat, Message, ModelsInfo, PortraitState, StoredMessage } from '../types';

// conversation is the thread the URL asks for; the one actually open goes back up as `conversation`.
const props = defineProps<{ character: Character; chars: Character[]; conversation?: string }>();
const emit = defineEmits<{ memory: [id: string]; updated: [Character]; deleted: [id: string]; conversation: [id: string] }>();

const c = computed(() => props.character); // edits from the sheet arrive as a new prop
const id = props.character.id; // the screen is keyed by id, so this never changes
const isAssistant = props.character.daily; // the daily agent: today's thread and panel

const messages = ref<Message[]>([]);
const input = ref('');
const busy = ref(false);
const ready = ref(false);
const conversationId = ref('');
const threadStarted = ref(''); // when the open 1:1 thread began, if it isn't the newest
const model = ref(loadModel());
const catalog = ref<ModelsInfo | null>(null);
const inputEl = ref<HTMLTextAreaElement | null>(null);
const logEl = ref<HTMLElement | null>(null);
const sheet = ref<InstanceType<typeof CharacterSheet>>();
const panel = ref<InstanceType<typeof TodayPanel>>();
let controller: AbortController | null = null;
let follow = 0;
// A reply sent before the page was left runs on without this page's stream.
const following = ref(false);
const working = computed(() => busy.value || following.value);

// Daily loop state (assistant only). Trigger messages never reach the UI.
const lastId = ref(0);
const day = ref('');
const pastView = ref(''); // the past day being viewed, '' for today
const panelOpen = ref(isAssistant && window.matchMedia('(min-width: 1200px)').matches);

// The picker lists every detected model; the character's own is labelled.
const modelOptions = computed(() => (catalog.value?.models ?? []).map((m) => ({
  value: m.id,
  label: m.id === c.value.model ? `${m.name} (default)` : m.name,
})));
// The character's own model is gone: it chats on the default instead.
const ownModelGone = computed(() => {
  const ids = catalog.value?.models.map((m) => m.id) ?? [];
  return ids.length > 0 && !ids.includes(c.value.model);
});

const { unseen, onScroll, toBottom } = useStickyScroll(logEl, messages);

const portraitState = computed<PortraitState>(() => {
  if (!busy.value) return 'idle';
  return messages.value.at(-1)?.content ? 'talking' : 'thinking';
});
const canSend = computed(() => ready.value && !pastView.value && !!conversationId.value);

// Escape only closes things. It never leaves the chat: that used to throw away
// the draft and cancel a reply in progress.
function onKey(e: KeyboardEvent) {
  if (e.key === 'Escape' && panelOpen.value && !document.querySelector('dialog[open]')) panelOpen.value = false;
}

onMounted(async () => {
  window.addEventListener('keydown', onKey);
  if (isAssistant) daily.viewing = true;
  try {
    if (isAssistant) {
      const due = await fetchDue();
      day.value = due.day;
      // No thread of its own today (the day changed hands): an ordinary chat.
      if (!await openFromURL()) await (due.conversationId ? openConversationByID(due.conversationId) : openConversation());
    } else {
      try {
        await importLegacy();
      } catch (err) {
        // A failed one-time import must not block chatting; retry next visit.
        toast('Could not import the old chat: ' + (err as Error).message, 'error');
      }
      if (!await openFromURL()) await openConversation();
    }
  } catch (err) {
    errorToast(err);
  }
  try {
    catalog.value = await api<ModelsInfo>('/api/models');
    const saved = localStorage.getItem(modelKey());
    if (saved && !catalog.value.models.some((m) => m.id === saved)) {
      // A saved picker value that left the catalog falls back to what a turn
      // would use now, not to the character JSON's model.
      model.value = c.value.effectiveModel;
      saveModel();
    }
  } catch {
    // Without the catalog the picker is hidden and the character's own model
    // is what the server resolves.
  } finally {
    ready.value = true;
    void nextTick(() => { toBottom(); inputEl.value?.focus(); });
  }
});

onUnmounted(() => {
  window.removeEventListener('keydown', onKey);
  if (isAssistant) daily.viewing = false;
  controller?.abort(); // leaving ends the stream; the reply runs on
  clearTimeout(follow);
});

// The assistant's thread follows the global poll: a new day, a check-in.
watch(() => daily.tick, async () => {
  const due = daily.due;
  if (!isAssistant || !due || !ready.value) return;
  day.value = due.day;
  if (!pastView.value && due.conversationId && due.conversationId !== conversationId.value) {
    await openConversationByID(due.conversationId); // a new day started
  }
  await syncMessages();
  if (due.reminders.length) void panel.value?.refresh();
});

// Reading today's thread clears the Assistant's unread badge.
watch([lastId, conversationId], () => {
  if (isAssistant && !pastView.value && conversationId.value) markSeen(conversationId.value, lastId.value);
});

function modelKey() { return 'model:' + id; }
function loadModel(): string {
  const saved = localStorage.getItem(modelKey());
  if (saved) return saved;
  try {
    const old = JSON.parse(localStorage.getItem('chat:' + id) ?? 'null') as LegacyChat | null;
    if (old?.model) {
      try { localStorage.setItem(modelKey(), old.model); } catch {}
      return old.model; // migrate the old picker value
    }
  } catch {}
  return props.character.model;
}
function saveModel() {
  try { localStorage.setItem(modelKey(), model.value); } catch {}
}

const convKey = 'conv:' + id;
const importedKey = 'imported:' + id;

// The pre-server chats lived in localStorage. Send each one to the server once;
// on failure keep it so the next visit retries.
async function importLegacy() {
  if (localStorage.getItem(importedKey)) return;
  let old: LegacyChat | null = null;
  try { old = JSON.parse(localStorage.getItem('chat:' + id) ?? 'null'); } catch {}
  if (old?.sessionId && old.messages?.length) {
    await api('/api/conversations/import', {
      method: 'POST',
      body: JSON.stringify({
        characterId: id,
        sessionId: old.sessionId,
        messages: old.messages
          .filter((m) => m.role === 'user' || m.role === 'assistant')
          .map((m) => ({ role: m.role, content: m.content })),
      }),
    });
  }
  localStorage.setItem(importedKey, '1');
  localStorage.removeItem('chat:' + id);
}

async function openConversation() {
  const saved = localStorage.getItem(convKey);
  // A saved room copy (from before the server stopped listing them) is not a 1:1 thread.
  if (saved && !saved.startsWith('room:') && await loadMessages(saved)) return useConversation(saved);

  // No usable id (first visit, cleared browser storage): show the newest thread,
  // so clearing browser storage doesn't look like losing chat.
  const list = await api<Conversation[]>(`/api/conversations?characterId=${encodeURIComponent(id)}&limit=1`);
  if (list[0] && await loadMessages(list[0].id)) return useConversation(list[0].id);

  await newConversation();
}

async function newConversation() {
  const conv = await api<Conversation>('/api/conversations', { method: 'POST', body: JSON.stringify({ characterId: id }) });
  followTurn(conv.id, false);
  messages.value = [];
  lastId.value = 0;
  threadStarted.value = '';
  useConversation(conv.id);
}

// openFromURL opens the thread the URL names, as if picked from the sheet.
// One that isn't this character's falls back to the usual thread.
async function openFromURL(): Promise<boolean> {
  const cid = props.conversation;
  if (!cid) return false;
  const list = await api<Conversation[]>(`/api/conversations?characterId=${encodeURIComponent(id)}&limit=200`);
  const conv = list.find((x) => x.id === cid);
  if (!conv) return false;
  await openFromSheet(conv);
  if (conv === list[0] && !isAssistant) threadStarted.value = ''; // the newest thread isn't "an older chat"
  return conversationId.value === cid;
}

function useConversation(cid: string) {
  conversationId.value = cid;
  emit('conversation', cid);
  try { localStorage.setItem(convKey, cid); } catch {}
}

async function loadMessages(cid: string): Promise<boolean> {
  const res = await fetch(`/api/conversations/${cid}/messages?limit=1000`);
  if (res.status === 404) return false;
  if (!res.ok) throw new Error(await res.text());
  const data = (await res.json()) as { messages: StoredMessage[]; running?: boolean };
  messages.value = toUI(data.messages);
  lastId.value = maxId(data.messages);
  followTurn(cid, !!data.running);
  return true;
}

// followTurn polls a reply running without this page's stream until it ends,
// then shows what it wrote. Opening another thread replaces the poll.
function followTurn(cid: string, running: boolean) {
  clearTimeout(follow);
  if (following.value && !running && isAssistant) void panel.value?.refresh();
  following.value = running;
  if (!running) return;
  follow = window.setTimeout(async () => {
    try {
      if (!await loadMessages(cid)) followTurn(cid, false);
    } catch {
      followTurn(cid, true); // the app restarting: try again
    }
  }, 2000);
}

function maxId(stored: StoredMessage[]): number {
  return stored.reduce((max, m) => Math.max(max, m.id), 0);
}

// Tool-only assistant rows and tool results are internal; the trigger messages
// the check-in engine stores are instructions, never shown. Fold the tool labels
// into the assistant bubble that follows them.
function toUI(stored: StoredMessage[]): Message[] {
  const out: Message[] = [];
  let pending: { name: string; args: string }[] = [];
  for (const m of stored) {
    if (m.role === 'tool' || m.role === 'trigger') continue;
    const calls = (m.toolCalls ?? []).map((t) => ({ name: t.name, args: t.arguments }));
    if (m.role === 'assistant' && m.content === '' && calls.length) {
      pending.push(...calls);
      continue;
    }
    const msg: Message = { role: m.role, content: m.content, at: m.createdAt };
    if (calls.length) pending.push(...calls);
    if (pending.length) {
      msg.tools = pending;
      pending = [];
    }
    if (m.content === '' && !msg.tools?.length) continue; // system rows with no text
    out.push(msg);
  }
  if (pending.length) out.push({ role: 'assistant', content: '', tools: pending });
  return out;
}

async function newChat() {
  const ok = await ask({
    title: `Start a new chat with ${c.value.name}?`,
    body: `This chat stays in ${c.value.name}'s memory. Reopen it any time from About ${c.value.name} › Conversations.`,
    confirm: 'New chat',
  });
  if (!ok) return;
  controller?.abort();
  busy.value = false;
  try {
    await newConversation();
  } catch (err) {
    errorToast(err);
  }
}

// openFromSheet switches to a past thread: a past day for the assistant
// (read-only), any older 1:1 thread otherwise (it continues where it left off).
async function openFromSheet(conv: Conversation) {
  if (conv.id === conversationId.value) return;
  controller?.abort();
  busy.value = false;
  try {
    if (isAssistant) {
      const today = daily.due?.conversationId ?? '';
      // An ordinary thread (from a day it changed hands) stays writable.
      pastView.value = conv.id === today || !conv.id.startsWith('daily:') ? '' : conv.day ?? conv.createdAt;
      await openConversationByID(conv.id);
      return;
    }
    if (await loadMessages(conv.id)) {
      useConversation(conv.id);
      threadStarted.value = conv.createdAt;
      void nextTick(toBottom);
    }
  } catch (err) {
    errorToast(err);
  }
}

// ---- daily loop -----------------------------------------------------------

async function syncMessages() {
  if (!conversationId.value || busy.value) return;
  const res = await api<{ messages: StoredMessage[] }>(
    `/api/conversations/${conversationId.value}/messages?after=${lastId.value}&limit=200`,
  );
  let lastText = '';
  for (const m of res.messages) {
    lastId.value = Math.max(lastId.value, m.id);
    if (m.role === 'tool' || m.role === 'trigger' || !m.content) continue;
    messages.value.push({ role: m.role === 'assistant' ? 'assistant' : 'user', content: m.content, at: m.createdAt });
    if (m.role === 'assistant') lastText = m.content;
  }
  if (lastText) {
    notify('Assistant', lastText, false);
    void panel.value?.refresh(); // a check-in may have recorded plans
  }
}

async function openConversationByID(cid: string) {
  const res = await api<{ messages: StoredMessage[]; running?: boolean }>(`/api/conversations/${cid}/messages?limit=1000`);
  messages.value = toUI(res.messages);
  lastId.value = maxId(res.messages);
  followTurn(cid, !!res.running);
  useConversation(cid);
  void nextTick(toBottom);
}

async function backToToday() {
  pastView.value = '';
  try {
    const due = await fetchDue();
    day.value = due.day;
    await (due.conversationId ? openConversationByID(due.conversationId) : openConversation());
  } catch (err) {
    errorToast(err);
  }
}

async function undoFromChat(toolCallId: number) {
  try {
    const res = await api<{ undone: string }>('/api/assistant/undo', {
      method: 'POST',
      body: JSON.stringify({ toolCallId, conversationId: conversationId.value }),
    });
    toast('Undone: ' + res.undone);
    void panel.value?.refresh();
    await syncMessages();
  } catch (err) {
    errorToast(err);
  }
}

// ---- composing ------------------------------------------------------------

function resize() {
  const el = inputEl.value;
  if (!el) return;
  el.style.height = '';
  el.style.height = el.scrollHeight - el.clientHeight + el.offsetHeight + 'px'; // include borders, or it overflows and shows a scrollbar
}

function onEnter(e: KeyboardEvent) {
  if (e.shiftKey || e.isComposing) return;
  e.preventDefault();
  void send();
}

async function stop() {
  controller?.abort();
  const cid = conversationId.value;
  try {
    await api<void>(`/api/conversations/${cid}/stop`, { method: 'POST' });
    if (following.value) await loadMessages(cid);
  } catch (err) {
    errorToast(err);
  }
}

// retry drops the failed turn (its bubble and the error) and sends it again.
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

  // The user may start a new chat mid-stream, so pin the list.
  const list = messages.value;
  const at = new Date().toISOString();
  list.push({ role: 'user', content: text, at }, { role: 'assistant', content: '', tools: [], at });
  const reply = list.at(-1)!; // reactive proxy, so edits re-render
  busy.value = true;
  toBottom();
  controller = new AbortController();
  let failed = '';

  try {
    const res = await fetch(`/api/conversations/${conversationId.value}/messages`, {
      method: 'POST',
      signal: controller.signal,
      headers: { 'Content-Type': 'application/json' },
      // The character's own model is the default: no override for it, so a
      // character whose model disappeared still runs on the default model.
      body: JSON.stringify({
        content: text, model: model.value === c.value.model ? '' : model.value, // history lives on the server
      }),
    });
    if (!res.ok) throw new Error((await res.text()).trim() || res.statusText);

    for await (const e of readNDJSON(res)) {
      if (e.type === 'text') reply.content += e.delta;
      else if (e.type === 'tool') reply.tools!.push({ name: e.name, args: e.args, id: e.id });
      else if (e.type === 'done') {
        lastId.value = Math.max(lastId.value, e.assistantMessageId ?? 0);
      } else if (e.type === 'error') throw new Error(e.message);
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
    }
    if (isAssistant) void panel.value?.refresh();
  }
}
</script>

<template>
  <section
    class="chat-screen"
    :class="{ 'with-panel': panelOpen }"
    :style="{ '--accent': c.ui.accentColor }"
  >
    <main>
      <header class="screen-head">
        <span class="head-avatar"><CharacterPortrait
          :character="c"
          class="mini"
        /></span>
        <div class="who">
          <h1 class="page-title">
            {{ c.name }}
          </h1>
          <p>{{ c.ui.tagline }}</p>
        </div>
        <AppSelect
          v-if="catalog && catalog.models.length > 1"
          v-model="model"
          searchable
          :options="modelOptions"
          aria-label="Model"
          title="Model for this chat"
          @change="saveModel"
        />
        <AppButton
          v-if="isAssistant"
          :variant="panelOpen ? 'primary' : undefined"
          :aria-pressed="panelOpen"
          @click="panelOpen = !panelOpen"
        >
          <AppIcon name="calendar" /> Today
        </AppButton>
        <AppButton
          v-else
          @click="newChat"
        >
          <AppIcon name="plus" /> <span class="hide-narrow">New chat</span>
        </AppButton>
        <AppButton
          class="icon"
          :aria-label="`About ${c.name}`"
          :title="`About ${c.name}: memory, conversations, settings`"
          @click="sheet?.open()"
        >
          <AppIcon name="info" />
        </AppButton>
      </header>

      <div
        v-if="pastView"
        class="banner"
      >
        <span>Viewing {{ fmtDay(pastView) }}. Past days are read-only.</span>
        <AppButton @click="backToToday">
          Back to today
        </AppButton>
      </div>
      <div
        v-else-if="threadStarted"
        class="banner"
      >
        <span>An older chat, from {{ fmtWhen(threadStarted) }}. New messages continue it.</span>
      </div>
      <div
        v-else-if="ownModelGone"
        class="banner"
      >
        <span>Using {{ c.effectiveModel }} ({{ c.model }} isn't available)</span>
      </div>

      <div
        id="log"
        ref="logEl"
        role="log"
        aria-label="Conversation"
        :aria-busy="working"
        @scroll="onScroll"
      >
        <div
          v-if="!messages.length"
          class="empty"
        >
          <template v-if="ready">
            <CharacterPortrait
              :character="c"
              class="empty-art"
            />
            <p
              v-if="c.ui.selectLine"
              class="greeting"
            >
              “{{ c.ui.selectLine }}”
            </p>
            <p class="muted">
              {{ pastView ? 'Nothing was said that day.' : `Say hello to ${c.name}.` }}
            </p>
          </template>
          <p
            v-else
            class="muted"
          >
            Loading…
          </p>
        </div>
        <ChatMessage
          v-for="(m, i) in messages"
          :key="i"
          :message="m"
          :character="c"
          :show-name="m.role === 'assistant' && messages[i - 1]?.role !== 'assistant'"
          :state="i === messages.length - 1 ? portraitState : 'idle'"
          @undo="undoFromChat"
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

      <form
        class="composer"
        @submit.prevent="send()"
      >
        <textarea
          ref="inputEl"
          v-model="input"
          rows="1"
          :placeholder="!ready ? 'Loading…' : pastView ? 'Go back to today to chat' : `Message ${c.name}…`"
          aria-label="Message"
          :disabled="!canSend"
          @input="resize"
          @keydown.enter="onEnter"
        />
        <AppButton
          v-if="working"
          type="button"
          class="icon"
          aria-label="Stop the reply"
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

    <TodayPanel
      v-if="isAssistant && panelOpen && day"
      ref="panel"
      :day="day"
      :conversation-id="conversationId"
      @close="panelOpen = false"
      @changed="syncMessages"
    />

    <CharacterSheet
      ref="sheet"
      :character="c"
      :chars="chars"
      :conversation-id="conversationId"
      @open="openFromSheet"
      @memory="emit('memory', $event)"
      @updated="emit('updated', $event)"
      @deleted="emit('deleted', $event)"
    />
  </section>
</template>
