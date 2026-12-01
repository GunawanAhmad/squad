<script setup lang="ts">
import { computed, onMounted, ref } from 'vue';
import { api } from '../api';
import { errorToast, toast } from '../ui';
import AppIcon from './AppIcon.vue';
import GameButton from './GameButton.vue';
import GameSelect from './GameSelect.vue';
import type { AssistantSettings, ModelsInfo } from '../types';

// What each agent is signed into, and the one model every character falls
// back to. Detection opens a throwaway session per agent: no prompt is sent.
const info = ref<ModelsInfo | null>(null);
const settings = ref<AssistantSettings | null>(null);
const busy = ref(false);

const AGENT_NAMES: Record<string, string> = { claude: 'Claude Code', opencode: 'OpenCode' };
const STATUS_WORDS: Record<string, string> = { signed_out: 'signed out', missing: 'not installed', error: 'error', disabled: 'turned off' };

const modelOptions = computed(() => (info.value?.models ?? []).map((m) => ({ value: m.id, label: m.name })));
const jobsOptions = computed(() => [{ value: '', label: 'Same as default' }, ...modelOptions.value]);

function countFor(agent: string) {
  const n = (info.value?.models ?? []).filter((m) => m.agent === agent).length;
  return `${n} model${n === 1 ? '' : 's'}`;
}

function statusLine(a: ModelsInfo['agents'][number]) {
  return a.status === 'ok' ? `signed in · ${countFor(a.name)}` : STATUS_WORDS[a.status] ?? a.status;
}

// "2 minutes ago", for the last detection run.
function ago(iso: string): string {
  const secs = Math.max(0, Math.round((Date.now() - new Date(iso).getTime()) / 1000));
  if (secs < 60) return 'just now';
  const mins = Math.round(secs / 60);
  if (mins < 60) return `${mins} minute${mins === 1 ? '' : 's'} ago`;
  const hours = Math.round(mins / 60);
  if (hours < 24) return `${hours} hour${hours === 1 ? '' : 's'} ago`;
  const days = Math.round(hours / 24);
  return `${days} day${days === 1 ? '' : 's'} ago`;
}

async function load() {
  const [m, s] = await Promise.all([
    api<ModelsInfo>('/api/models'),
    api<AssistantSettings>('/api/assistant/settings'),
  ]);
  info.value = m;
  settings.value = s;
}

onMounted(async () => {
  try {
    await load();
  } catch (err) {
    errorToast(err);
  }
});

async function refresh() {
  if (busy.value) return;
  busy.value = true;
  try {
    info.value = await api<ModelsInfo>('/api/models/refresh', { method: 'POST' });
    settings.value = await api<AssistantSettings>('/api/assistant/settings');
  } catch (err) {
    errorToast(err);
  } finally {
    busy.value = false;
  }
}

async function save(key: 'defaultModel' | 'jobsModel', value: string) {
  try {
    settings.value = await api<AssistantSettings>('/api/assistant/settings', {
      method: 'PUT',
      body: JSON.stringify({ [key]: value }),
    });
    toast(key === 'defaultModel' ? 'Default model saved.' : 'Jobs model saved.');
  } catch (err) {
    errorToast(err);
    // Put the select back on what is stored.
    try {
      settings.value = await api<AssistantSettings>('/api/assistant/settings');
    } catch {}
  }
}

// Turning an agent off drops its models from every picker and stops its turns;
// detection runs again so the lists match at once.
async function setAgentOn(agent: string, on: boolean) {
  if (!settings.value) return;
  const off = settings.value.disabledAgents.filter((a) => a !== agent);
  if (!on) off.push(agent);
  try {
    settings.value = await api<AssistantSettings>('/api/assistant/settings', {
      method: 'PUT',
      body: JSON.stringify({ disabledAgents: off }),
    });
  } catch (err) {
    errorToast(err);
    return;
  }
  await refresh();
}

async function copy(text: string) {
  try {
    await navigator.clipboard.writeText(text);
    toast('Command copied.');
  } catch {
    toast('Could not copy; select the command and copy it.', 'error');
  }
}
</script>

<template>
  <section class="page-screen models-screen">
    <header class="screen-head">
      <div class="who">
        <h1 class="page-title">
          Models
        </h1>
        <p>What your agents are signed into. A character whose own model is missing runs on the default.</p>
      </div>
      <GameButton
        type="button"
        :disabled="busy"
        @click="refresh"
      >
        <AppIcon name="retry" /> {{ busy ? 'Refreshing…' : 'Refresh' }}
      </GameButton>
    </header>

    <div class="page-body stack">
      <p
        v-if="!info || !settings"
        class="muted"
      >
        Loading…
      </p>
      <template v-else>
        <section class="panel stack">
          <div
            v-for="a in info.agents"
            :key="a.name"
            class="agent-row"
          >
            <div class="agent-head">
              <span class="agent-name">{{ AGENT_NAMES[a.name] ?? a.name }}</span>
              <span class="agent-side">
                <span
                  class="agent-status"
                  :class="a.status"
                >{{ statusLine(a) }}</span>
                <input
                  type="checkbox"
                  role="switch"
                  :aria-label="`Use ${AGENT_NAMES[a.name] ?? a.name}`"
                  :checked="!settings.disabledAgents.includes(a.name)"
                  :disabled="busy"
                  @change="setAgentOn(a.name, ($event.target as HTMLInputElement).checked)"
                >
              </span>
            </div>
            <template v-if="a.status !== 'ok' && a.status !== 'disabled'">
              <p
                v-if="a.detail"
                class="hint"
              >
                {{ a.detail }}
              </p>
              <div
                v-if="a.signIn"
                class="cmd-row"
              >
                <code class="cmd">{{ a.signIn }}</code>
                <GameButton
                  type="button"
                  variant="ghost"
                  @click="copy(a.signIn)"
                >
                  <AppIcon name="copy" /> Copy
                </GameButton>
              </div>
            </template>
          </div>
          <p
            v-if="!info.agents.length"
            class="muted"
          >
            No agents to ask yet.
          </p>
        </section>

        <section class="panel stack">
          <label class="field">
            <span class="label">Default model</span>
            <GameSelect
              v-if="modelOptions.length"
              v-model="settings.defaultModel"
              searchable
              :options="modelOptions"
              @change="save('defaultModel', settings.defaultModel)"
            />
            <span
              v-else
              class="hint"
            >No models detected yet. Sign an agent in, then press Refresh.</span>
            <span
              v-if="!settings.defaultModel && info.defaultModel"
              class="hint"
            >Using {{ info.defaultModel }} until you pick one.</span>
          </label>
          <label class="field">
            <span class="label">Jobs model</span>
            <GameSelect
              v-model="settings.jobsModel"
              searchable
              :options="jobsOptions"
              @change="save('jobsModel', settings.jobsModel)"
            />
            <span class="hint">Same as default unless you pick another one for background work.</span>
          </label>
        </section>

        <p class="muted models-when">
          {{ info.detectedAt ? `Detected ${ago(info.detectedAt)}.` : 'Detecting…' }}
        </p>
      </template>
    </div>
  </section>
</template>

<style scoped>
.models-screen .page-body { max-width: 820px; }
.agent-row { display: flex; flex-direction: column; gap: 8px; padding-bottom: 12px; border-bottom: 1px solid var(--border); }
.agent-row:last-of-type { padding-bottom: 0; border-bottom: 0; }
.agent-head { display: flex; flex-wrap: wrap; align-items: baseline; justify-content: space-between; gap: 6px 12px; }
.agent-name { font: 600 15px var(--display); }
.agent-side { display: flex; align-items: center; gap: 10px; }
.agent-status { color: var(--muted); font-size: 13px; }
.agent-status.ok { color: var(--accent); }
.cmd-row { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; }
.cmd {
  flex: 1 1 320px;
  min-width: 0;
  padding: 7px 10px;
  overflow-x: auto;
  border-radius: 8px;
  background: var(--surface-deep);
  font: 12px ui-monospace, SFMono-Regular, Menlo, monospace;
  white-space: nowrap;
  user-select: all;
}
.models-when { margin: 0; }
.field .hint { margin: 0; }
</style>
