<script setup lang="ts">
import { computed, onMounted, ref, useId } from 'vue';
import { api } from '../api';
import { readable } from '../color';
import { discretionBand } from '../labels';
import { avatarFor, avatarURL, normalizeAvatar, randomAvatar } from '../avatar';
import { ask } from '../ui';
import AppIcon from './AppIcon.vue';
import AvatarEditor from './AvatarEditor.vue';
import AppButton from './AppButton.vue';
import AppSelect from './AppSelect.vue';
import TabBar from './TabBar.vue';
import type { Character, CharacterDraft, JobPreset, ModelsInfo } from '../types';

// Makes a character (describe → shape the draft → save) or, with editId,
// edits one made in the app. Both end in the same tabbed form beside a preview.
const props = defineProps<{ chars: Character[]; editId?: string }>();
const emit = defineEmits<{ saved: [Character]; cancel: [] }>();

// The abilities this form can switch (character.Abilities; the server enforces
// all-or-nothing too, and that only one character keeps your day).
const ABILITIES = [
  { icon: 'globe', title: 'Looks things up online', body: 'Searches the web and reads links you share.', tools: ['web_search', 'fetch_url'] },
  {
    icon: 'memory', title: 'Remembers you', tools: ['remember', 'recall', 'forget'],
    body: "Keeps notes about you across chats, checks them before saying it doesn't know, and forgets things when you ask.",
  },
  { icon: 'box', title: 'Writes code', body: 'Takes coding tasks in a project folder.', tools: ['start_task', 'finish_task'] },
  {
    icon: 'calendar', title: 'Keeps your day',
    body: 'Plans your day, records what you did, sends reminders and checks in morning and evening.',
    tools: ['plan_tasks', 'update_task', 'complete_task', 'list_tasks', 'log_activity', 'query_activities',
      'remind_me', 'list_reminders', 'cancel_reminder', 'skip_checkin', 'undo', 'get_overview', 'get_summary'],
  },
] as const;
// The generate button drafts with web and memory only; the job step adds the rest.
const ALL_TOOLS = ABILITIES.slice(0, 2).flatMap((a) => a.tools);
const DAY_TOOLS: readonly string[] = ABILITIES[3].tools;
const NO_JOB = { title: '', description: '' };
type Ability = (typeof ABILITIES)[number];

// The three bands discretionBand describes; a click writes the band's middle.
const BANDS = [
  { label: 'Open', value: 2, max: 3 },
  { label: 'Discreet', value: 5, max: 7 },
  { label: 'Vault', value: 9, max: 10 },
];

const EXAMPLES = [
  { label: 'Japanese tutor', text: 'A strict but kind Japanese tutor who corrects my mistakes and quizzes me on vocabulary' },
  { label: 'Grumpy chef', text: 'A grumpy chef who secretly loves teaching home cooks and roasts my recipes' },
  { label: 'Stoic coach', text: 'A stoic philosopher who coaches me through stress with practical exercises' },
  { label: 'Gym buddy', text: 'A cheerful gym buddy who plans my workouts and keeps me honest about them' },
];

const TABS = [
  { id: 'profile', label: 'Profile' },
  { id: 'look', label: 'Look' },
  { id: 'abilities', label: 'Abilities' },
  { id: 'advanced', label: 'Advanced' },
];

const id = useId();
const tab = ref('profile');
const description = ref('');
const draft = ref<CharacterDraft | null>(null);
const busy = ref(false);
const error = ref('');

// Every detected model; the draft's model comes from the server's default.
const modelOptions = ref<string[]>([]);
const presets = ref<JobPreset[]>([]);
const shownAccent = computed(() => (draft.value ? readable(draft.value.accentColor) : ''));
const sameName = computed(() => {
  const n = draft.value?.name.trim().toLowerCase();
  return n ? props.chars.find((c) => c.id !== props.editId && c.name.toLowerCase() === n) : undefined;
});
const band = computed(() => BANDS.find((b) => (draft.value?.discretion ?? 0) <= b.max));
// Only one character keeps your day: another one that has it locks the switch.
const dayKeeper = computed(() => props.chars.find((c) => c.daily && c.id !== props.editId));
const locked = (a: Ability) => !!dayKeeper.value && a === ABILITIES[3] && !has(a);

onMounted(() => {
  void api<ModelsInfo>('/api/models')
    .then((m) => { modelOptions.value = m.models.map((x) => x.id); })
    .catch(() => {});
  void api<JobPreset[]>('/api/jobs')
    .then((j) => { presets.value = j; })
    .catch(() => {});
  if (props.editId) {
    void run(async () => {
      const d = await api<CharacterDraft>(`/api/characters/${encodeURIComponent(props.editId!)}/draft`);
      draft.value = { ...d, job: d.job ?? { ...NO_JOB }, avatar: normalizeAvatar(d.avatar, avatarFor(props.editId!)) };
    });
  }
});

const has = (a: Ability) => a.tools.some((t) => draft.value!.tools.includes(t));
const partial = (a: Ability) => has(a) && !a.tools.every((t) => draft.value!.tools.includes(t));
// All of an ability or none of it; a partial one from an older character stays as is until toggled.
function toggleAbility(a: Ability) {
  const rest = draft.value!.tools.filter((t) => !(a.tools as readonly string[]).includes(t));
  draft.value!.tools = has(a) ? rest : [...rest, ...a.tools];
}

// A preset fills the job and switches its abilities on; keeping the day is
// left out while another character has it, and the hint says so.
const picked = ref('');
const skipped = computed(() => !!dayKeeper.value && !!presets.value.find((p) => p.id === picked.value)?.tools.includes('plan_tasks'));
function pickJob(p?: JobPreset) {
  picked.value = p?.id ?? '';
  draft.value!.job = p ? { title: p.title, description: p.description } : { ...NO_JOB };
  if (p) draft.value!.tools = p.tools.filter((t) => !dayKeeper.value || !DAY_TOOLS.includes(t));
}

async function run(fn: () => Promise<void>) {
  busy.value = true;
  error.value = '';
  try {
    await fn();
  } catch (err) {
    error.value = (err as Error).message;
  } finally {
    busy.value = false;
  }
}

// Drafted with every tool: the abilities tab narrows them.
const generate = () => run(async () => {
  const d = await api<CharacterDraft>('/api/characters/draft', {
    method: 'POST',
    body: JSON.stringify({ description: description.value.trim(), tools: ALL_TOOLS }),
  });
  draft.value = { ...d, job: { ...NO_JOB }, avatar: randomAvatar() }; // the model can't see the parts; the user picks from pictures
  tab.value = 'profile';
});

async function redraft() {
  if (await ask({ title: 'Replace this draft?', body: 'Your edits to this draft will be lost.', confirm: 'Redraft', danger: true })) await generate();
}

// Fields live on different tabs, so check here and open the tab with the problem.
function save() {
  const d = draft.value!;
  const missing = !d.name.trim() ? ['profile', 'Give your character a name.'] : !d.persona.trim() ? ['advanced', "The persona can't be empty."] : null;
  if (missing) {
    [tab.value, error.value] = missing;
    return;
  }
  return run(async () => {
    const c = props.editId
      ? await api<Character>(`/api/characters/${encodeURIComponent(props.editId)}`, { method: 'PATCH', body: JSON.stringify(d) })
      : await api<Character>('/api/characters', { method: 'POST', body: JSON.stringify(d) });
    if (!props.editId) {
      draft.value = null;
      description.value = '';
    }
    emit('saved', c);
  });
}

async function discard() {
  if (props.editId) return emit('cancel');
  if (await ask({ title: 'Discard this draft?', body: 'You can generate a new one from the same description.', confirm: 'Discard', danger: true })) draft.value = null;
}
</script>

<template>
  <form
    class="stack char-form"
    @submit.prevent="draft ? save() : generate()"
  >
    <template v-if="!draft && !editId">
      <label class="field">
        <span class="label">Who do you want to talk to?</span>
        <textarea
          v-model="description"
          rows="3"
          maxlength="1000"
          placeholder="e.g. a retired sea captain who explains economics through storms and cargo"
        />
      </label>
      <div
        class="chips"
        role="group"
        aria-label="Examples"
      >
        <span class="hint">Try:</span>
        <button
          v-for="e in EXAMPLES"
          :key="e.label"
          type="button"
          class="chip"
          :title="e.text"
          @click="description = e.text"
        >
          {{ e.label }}
        </button>
      </div>
      <div class="dialog-actions">
        <p class="hint">
          The Assistant drafts it. You review everything before it's saved.
        </p>
        <AppButton
          variant="primary"
          :disabled="busy || !description.trim()"
        >
          {{ busy ? 'Drafting…' : 'Draft character' }}
        </AppButton>
      </div>
    </template>

    <p
      v-else-if="!draft"
      class="muted"
    >
      Loading…
    </p>

    <template v-else>
      <div
        class="char-shape"
        :style="{ '--accent': shownAccent }"
      >
        <aside
          class="char-preview"
          aria-label="Preview"
        >
          <span class="section-title">How it appears</span>
          <button
            type="button"
            class="char-preview-art"
            title="Change the look"
            @click="tab = 'look'"
          >
            <img
              :src="avatarURL(draft.avatar, shownAccent)"
              alt="Portrait preview"
            >
          </button>
          <span class="char-preview-text">
            <span class="home-name">{{ draft.name || 'Name' }}</span>
            <span class="home-tagline">{{ draft.tagline }}</span>
          </span>
          <p
            v-if="draft.selectLine"
            class="char-preview-greeting"
          >
            “{{ draft.selectLine }}”
          </p>
          <span class="home-desc">{{ draft.description }}</span>
        </aside>

        <div class="stack char-edit">
          <TabBar
            v-model="tab"
            :tabs="TABS"
            :id-prefix="id"
            label="Character"
          />

          <div
            v-show="tab === 'profile'"
            :id="`${id}-panel-profile`"
            role="tabpanel"
            class="stack"
            :aria-labelledby="`${id}-tab-profile`"
          >
            <details
              v-if="!editId"
              class="redraft"
            >
              <summary>Not quite right? Redraft from your description</summary>
              <div class="stack">
                <textarea
                  v-model="description"
                  rows="3"
                  maxlength="1000"
                  aria-label="Description"
                />
                <AppButton
                  type="button"
                  :disabled="busy || !description.trim()"
                  @click="redraft"
                >
                  <AppIcon name="retry" /> {{ busy ? 'Drafting…' : 'Redraft' }}
                </AppButton>
              </div>
            </details>
            <div class="row">
              <label class="field grow">
                <span class="label">Name</span>
                <input
                  v-model="draft.name"
                  type="text"
                  maxlength="40"
                >
              </label>
              <label class="field">
                <span class="label">Colour</span>
                <input
                  v-model="draft.accentColor"
                  type="color"
                >
              </label>
            </div>
            <p
              v-if="sameName"
              class="hint warn"
            >
              {{ sameName.name }} already exists ("{{ sameName.ui.tagline }}"). Two characters with one name are hard to tell apart.
            </p>
            <p
              v-if="shownAccent !== draft.accentColor.toLowerCase()"
              class="hint"
            >
              This colour is too dark to read on the dark background, so it's shown lighter.
            </p>
            <label class="field">
              <span class="label">Tagline <span class="muted">· under the name in the sidebar and home</span></span>
              <input
                v-model="draft.tagline"
                type="text"
                maxlength="80"
              >
            </label>
            <label class="field">
              <span class="label">About <span class="muted">· on the home card and profile</span></span>
              <textarea
                v-model="draft.description"
                rows="4"
                maxlength="300"
              />
            </label>
            <label class="field">
              <span class="label">Greeting <span class="muted">· the first thing you see in a new chat</span></span>
              <textarea
                v-model="draft.selectLine"
                rows="2"
                maxlength="160"
              />
            </label>
          </div>

          <div
            v-show="tab === 'look'"
            :id="`${id}-panel-look`"
            role="tabpanel"
            :aria-labelledby="`${id}-tab-look`"
          >
            <AvatarEditor
              v-model="draft.avatar"
              :accent="shownAccent"
            />
          </div>

          <div
            v-show="tab === 'abilities'"
            :id="`${id}-panel-abilities`"
            role="tabpanel"
            class="stack"
            :aria-labelledby="`${id}-tab-abilities`"
          >
            <fieldset class="group">
              <legend class="section-title">
                Job
              </legend>
              <div
                class="chips"
                role="group"
                aria-label="Job presets"
              >
                <button
                  type="button"
                  class="chip"
                  :aria-pressed="!draft.job.title"
                  @click="pickJob()"
                >
                  No job
                </button>
                <button
                  v-for="p in presets"
                  :key="p.id"
                  type="button"
                  class="chip"
                  :aria-pressed="draft.job.title === p.title"
                  @click="pickJob(p)"
                >
                  {{ p.title }}
                </button>
              </div>
              <p
                v-if="skipped"
                class="hint"
              >
                {{ dayKeeper?.name }} keeps your day, so it was left out.
              </p>
              <label class="field">
                <span class="label">Title</span>
                <input
                  v-model="draft.job.title"
                  type="text"
                  maxlength="60"
                >
              </label>
              <label class="field">
                <span class="label">What it does <span class="muted">· added to its instructions for you</span></span>
                <textarea
                  v-model="draft.job.description"
                  rows="3"
                  maxlength="600"
                />
              </label>
            </fieldset>
            <label
              v-for="a in ABILITIES"
              :key="a.icon"
              class="ability"
            >
              <AppIcon :name="a.icon" />
              <span class="ability-text">
                <span class="ability-title">{{ a.title }}</span>
                <span class="hint">{{ a.body }}</span>
                <span
                  v-if="partial(a)"
                  class="hint warn"
                >Partly on. Switch it off and on to turn all of it on.</span>
                <span
                  v-if="locked(a)"
                  class="hint"
                >{{ dayKeeper?.name }} keeps your day. Only one character can.</span>
              </span>
              <input
                type="checkbox"
                role="switch"
                :checked="has(a)"
                :disabled="locked(a)"
                @change="toggleAbility(a)"
              >
            </label>
            <fieldset class="group">
              <legend class="section-title">
                In group rooms
              </legend>
              <p class="hint">
                How much it repeats what you told it privately.
              </p>
              <div
                class="chips"
                role="group"
                aria-label="Discretion in rooms"
              >
                <button
                  v-for="b in BANDS"
                  :key="b.label"
                  type="button"
                  class="chip"
                  :aria-pressed="band === b"
                  @click="draft.discretion = b.value"
                >
                  {{ b.label }}
                </button>
              </div>
              <p class="hint">
                {{ discretionBand(draft.discretion) }}
              </p>
            </fieldset>
          </div>

          <div
            v-show="tab === 'advanced'"
            :id="`${id}-panel-advanced`"
            role="tabpanel"
            class="stack"
            :aria-labelledby="`${id}-tab-advanced`"
          >
            <label class="field">
              <span class="label">Persona <span class="muted">· the instructions it follows; memory instructions are added for you</span></span>
              <textarea
                v-model="draft.persona"
                rows="10"
                maxlength="4000"
              />
            </label>
            <label class="field">
              <span class="label">Model <span class="muted">· leave as is unless you want a different one</span></span>
              <AppSelect
                v-model="draft.model"
                searchable
                :options="modelOptions"
              />
            </label>
          </div>
        </div>
      </div>

      <div class="dialog-actions">
        <AppButton
          type="button"
          variant="ghost"
          :disabled="busy"
          @click="discard"
        >
          {{ editId ? 'Cancel' : 'Discard draft' }}
        </AppButton>
        <AppButton
          variant="primary"
          :disabled="busy"
        >
          {{ busy ? 'Saving…' : editId ? 'Save changes' : 'Save character' }}
        </AppButton>
      </div>
    </template>

    <p
      v-if="error"
      class="hint error"
      role="alert"
    >
      {{ error }}
    </p>
  </form>
</template>
