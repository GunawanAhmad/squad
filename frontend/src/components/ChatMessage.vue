<script setup lang="ts">
import { computed, onMounted, onUpdated, ref } from 'vue';
import { fmtTime } from '../labels';
import { highlight, renderDiagrams, renderMarkdown } from '../markdown';
import { theme } from '../theme';
import CharacterPortrait from './CharacterPortrait.vue';
import AppIcon from './AppIcon.vue';
import type { Character, Message, PortraitState, ToolCall } from '../types';

const props = withDefaults(
  defineProps<{ message: Message; character: Character; showName?: boolean; state?: PortraitState }>(),
  { state: 'idle' },
);
const emit = defineEmits<{ undo: [toolCallId: number]; retry: [] }>();
const root = ref<HTMLElement | null>(null);
const copied = ref(false);

const streaming = computed(() => props.state !== 'idle');
const text = computed(() => {
  const m = props.message;
  return m.content || (m.role === 'assistant' && !m.tools?.length && !m.stopped ? '…' : '');
});
const html = computed(() => (props.message.role === 'assistant' ? renderMarkdown(text.value) : null));

// Diagrams wait for the reply to finish: a half-streamed block doesn't parse.
function decorate() {
  highlight(root.value);
  if (!streaming.value) void renderDiagrams(root.value, theme.value === 'dark');
}
onMounted(decorate);
onUpdated(decorate);

async function copy() {
  try {
    await navigator.clipboard.writeText(props.message.content);
    copied.value = true;
    setTimeout(() => { copied.value = false; }, 1500);
  } catch {}
}

// Write tools carry the tool_calls row id while streaming, so their
// confirmation can offer the same undo the chat command does.
const WRITES = ['plan_tasks', 'update_task', 'complete_task', 'log_activity', 'remind_me', 'cancel_reminder', 'skip_checkin'];

function toolLabel(t: ToolCall) {
  let a: Record<string, unknown> = {};
  try { a = JSON.parse(t.args); } catch {}
  switch (t.name) {
    case 'web_search': return `Searched: ${a.query ?? ''}`;
    case 'fetch_url': return `Read: ${a.url ?? ''}`;
    case 'plan_tasks': return 'Planned';
    case 'update_task': return `Updated ${a.task ?? 'a plan'}`;
    case 'complete_task': return `${a.status === 'dropped' ? 'Dropped' : 'Completed'} ${a.task ?? 'a plan'}`;
    case 'log_activity': return `Logged ${a.description ?? ''}`;
    case 'query_activities': return 'Looked up the log';
    case 'remind_me': return `Reminder: ${a.text ?? ''}`;
    case 'list_reminders': return 'Looked up reminders';
    case 'list_tasks': return 'Looked up plans';
    case 'cancel_reminder': return 'Cancelled a reminder';
    case 'skip_checkin': return 'Skipped a check-in';
    case 'remember': return 'Remembered';
    case 'forget': return 'Forgot';
    case 'recall': return 'Searched the past';
    case 'undo': return 'Undone';
    default: return t.name;
  }
}
</script>

<template>
  <div
    v-if="message.role === 'error'"
    class="msg error"
    role="alert"
  >
    <span class="text">Couldn't get a reply: {{ message.content }}</span>
    <button
      v-if="message.retry"
      type="button"
      class="link-btn"
      @click="emit('retry')"
    >
      <AppIcon
        name="retry"
        :size="14"
      /> Try again
    </button>
  </div>
  <div
    v-else
    ref="root"
    class="msg"
    :class="message.role"
    :title="message.role === 'user' && message.at ? fmtTime(message.at) : undefined"
  >
    <div
      v-if="showName"
      class="msg-who"
    >
      <CharacterPortrait
        :character="character"
        :state="state"
        class="mini avatar"
      />
      {{ character.name }}
      <time
        v-if="message.at"
        class="msg-time"
        :datetime="message.at"
      >{{ fmtTime(message.at) }}</time>
    </div>
    <span
      v-for="(t, i) in message.tools ?? []"
      :key="i"
      class="tool"
    >
      {{ toolLabel(t) }}
      <button
        v-if="t.id && WRITES.includes(t.name)"
        type="button"
        class="link-btn"
        :aria-label="'Undo: ' + toolLabel(t)"
        @click="emit('undo', t.id!)"
      >
        undo
      </button>
    </span>
    <!-- eslint-disable vue/no-v-html -- sanitized by DOMPurify in markdown.js -->
    <div
      v-if="html !== null"
      class="text"
      v-html="html"
    />
    <!-- eslint-enable vue/no-v-html -->
    <!-- v-text, not {{ }}: user text is pre-wrap, so template whitespace would show -->
    <div
      v-else
      class="text"
      v-text="text"
    />
    <div
      v-if="message.role === 'assistant' && !streaming && (message.content || message.stopped)"
      class="msg-actions"
    >
      <span
        v-if="message.stopped"
        class="muted"
      >Stopped</span>
      <button
        v-if="message.content"
        type="button"
        class="link-btn"
        :aria-label="copied ? 'Copied' : 'Copy message'"
        @click="copy"
      >
        <AppIcon
          :name="copied ? 'check' : 'copy'"
          :size="14"
        /> {{ copied ? 'Copied' : 'Copy' }}
      </button>
    </div>
  </div>
</template>
