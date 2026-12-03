<script setup lang="ts">
import { computed, onMounted, onUnmounted, reactive, ref } from 'vue';
import { getNeeds } from '../board';
import { codingStatus, type CodingStatus } from '../coding';
import { createProject, listProjects, type Project } from '../projects';
import { discretionBand } from '../labels';
import { errorToast, toast } from '../ui';
import AppButton from './AppButton.vue';
import AppDialog from './AppDialog.vue';
import AppIcon from './AppIcon.vue';
import FolderBrowser from './FolderBrowser.vue';
import type { Character } from '../types';

// Projects: a name, an optional folder, and the characters you invite. Coding
// happens in a project's chat; a 1:1 chat is conversation only.
const props = defineProps<{ chars: Character[] }>();
const emit = defineEmits<{ open: [Project] }>();

const projects = ref<Project[]>([]);
const loaded = ref(false);
const status = ref<CodingStatus | null>(null);
const needs = ref<Record<number, number>>({});
const loadError = ref('');
let needsTimer = 0;
const dialog = ref<InstanceType<typeof AppDialog>>();
const draft = reactive({ path: '', name: '', members: [] as string[], saving: false, error: '' });

const memberChars = computed(() => props.chars.filter((c) => draft.members.includes(c.id)));
const defaultName = computed(() => memberChars.value.map((c) => c.name).join(', ').slice(0, 60));

// Names that more than one character has get their tagline to tell them apart.
const dupNames = computed(() => {
  const seen = new Map<string, number>();
  for (const c of props.chars) seen.set(c.name, (seen.get(c.name) ?? 0) + 1);
  return new Set([...seen].filter(([, n]) => n > 1).map(([n]) => n));
});

function membersOf(p: Project): Character[] {
  return p.room.members.map((id) => props.chars.find((c) => c.id === id)).filter((c): c is Character => !!c);
}

function needsFor(id: number): number {
  return needs.value[id] ?? 0;
}

async function refreshNeeds() {
  try {
    const n = await getNeeds();
    needs.value = Object.fromEntries(n.projects.map((p) => [p.id, p.needsYou]));
  } catch {
    // The badge is a hint; the project list stays usable.
  }
}

async function loadProjects() {
  loadError.value = '';
  try {
    projects.value = await listProjects();
    await refreshNeeds();
  } catch (err) {
    loadError.value = (err as Error).message || 'Could not load projects.';
    errorToast(err);
  } finally {
    loaded.value = true;
  }
}

onMounted(async () => {
  needsTimer = window.setInterval(() => void refreshNeeds(), 10_000);
  await loadProjects();
  try {
    status.value = await codingStatus();
  } catch {
    // The coding status banner is a hint; the projects still work without it.
  }
});
onUnmounted(() => clearInterval(needsTimer));

function startAdd() {
  Object.assign(draft, { path: '', name: '', members: [], saving: false, error: '' });
  dialog.value?.open();
}

function toggle(id: string) {
  draft.members = draft.members.includes(id) ? draft.members.filter((x) => x !== id) : [...draft.members, id];
}

async function save() {
  if (!draft.members.length) return;
  draft.saving = true;
  draft.error = '';
  try {
    const p = await createProject({
      name: draft.name.trim() || defaultName.value,
      path: draft.path.trim() || undefined,
      members: draft.members,
    });
    projects.value = [p, ...projects.value];
    dialog.value?.close();
    toast(`${p.name} created.`);
    emit('open', p);
  } catch (err) {
    draft.error = (err as Error).message;
  } finally {
    draft.saving = false;
  }
}
</script>

<template>
  <section class="page-screen">
    <header class="screen-head">
      <div class="who">
        <h1 class="page-title">
          Projects
        </h1>
        <p>Work happens in projects: a chat with the characters you invite, and an optional folder your coders work in. A coder runs like your own terminal.</p>
      </div>
      <AppButton
        variant="primary"
        @click="startAdd"
      >
        <AppIcon name="plus" /> New project
      </AppButton>
    </header>
    <div
      v-if="status && !status.opencode.signedIn && !status.claude.signedIn"
      class="banner"
    >
      <span>Coding isn't signed in. For coders on OpenCode, run <code>{{ status.opencode.signIn }}</code>; for coders on Claude, run <code>{{ status.claude.signIn }}</code></span>
    </div>
    <div class="page-body">
      <div
        v-if="loadError"
        class="stack"
        role="alert"
      >
        <p class="hint error">
          {{ loadError }}
        </p>
        <AppButton
          variant="primary"
          @click="loadProjects"
        >
          Retry
        </AppButton>
      </div>
      <p
        v-else-if="loaded && !projects.length"
        class="muted"
      >
        No projects yet. Create one to give your characters a place to work.
      </p>
      <ul class="project-list">
        <li
          v-for="p in projects"
          :key="p.id"
          class="project"
        >
          <button
            type="button"
            class="project-main"
            @click="emit('open', p)"
          >
            <h2 class="project-name">
              {{ p.name }}
              <span
                v-if="p.isGit"
                class="tag"
              >git</span>
              <span class="tag">Direct</span>
              <span
                v-if="p.autoApprove"
                class="tag"
                title="Commands run without asking"
              >Auto</span>
            </h2>
            <code
              v-if="p.path"
              class="project-path"
            >{{ p.path }}</code>
            <span
              v-else
              class="muted project-path"
            >No folder</span>
            <span class="project-members">{{ membersOf(p).map((m) => m.name).join(' · ') || 'No members' }}</span>
            <span
              v-if="needsFor(p.id)"
              class="needs"
            >Needs you: {{ needsFor(p.id) }}</span>
          </button>
          <AppButton @click="emit('open', p)">
            Open
          </AppButton>
        </li>
      </ul>
    </div>

    <AppDialog
      ref="dialog"
      title="New project"
    >
      <form
        class="stack"
        @submit.prevent="save"
      >
        <div
          class="chips"
          role="group"
          aria-labelledby="project-members"
        >
          <span
            id="project-members"
            class="label"
          >Members · one or more</span>
          <button
            v-for="c in chars"
            :key="c.id"
            type="button"
            class="chip"
            :style="{ '--accent': c.ui.accentColor }"
            :aria-pressed="draft.members.includes(c.id)"
            :title="`${c.ui.tagline} · discretion ${c.discretion}/10: ${discretionBand(c.discretion)}`"
            @click="toggle(c.id)"
          >
            <span class="dot" />
            {{ c.name }}<span
              v-if="dupNames.has(c.name)"
              class="muted"
            >· {{ c.ui.tagline }}</span>
          </button>
        </div>
        <label class="field">
          <span class="label">Name <span class="muted">· optional</span></span>
          <input
            v-model="draft.name"
            type="text"
            maxlength="60"
            :placeholder="defaultName || 'Named after its members if left blank'"
          >
        </label>
        <details class="field">
          <summary class="label">
            Folder <span class="muted">· optional; coders work in it</span>
          </summary>
          <FolderBrowser v-model="draft.path" />
        </details>
        <p
          v-if="draft.error"
          class="hint error"
        >
          {{ draft.error }}
        </p>
        <div class="dialog-actions">
          <span
            v-if="!draft.members.length"
            class="hint"
          >Pick at least one member</span>
          <AppButton
            variant="primary"
            :disabled="draft.saving || !draft.members.length"
          >
            {{ draft.saving ? 'Creating…' : 'Create project' }}
          </AppButton>
        </div>
      </form>
    </AppDialog>
  </section>
</template>

<style scoped>
@reference "../style.css";

.project-list { @apply flex flex-col gap-2 m-0 p-0 list-none; }
.project { @apply flex items-start gap-3 p-2 border border-line rounded-lg bg-surface; }
.project-main { @apply flex flex-col items-start gap-1 flex-1 min-w-0 p-2 border-0 rounded-md bg-transparent text-left text-text cursor-pointer; }
.project-main:hover { @apply bg-hover; }
.project-name { @apply flex items-center gap-2 m-0 text-[15px] font-semibold; }
.project-path { @apply max-w-full truncate text-muted text-[12.5px]; }
.project-members { @apply text-muted text-[12.5px]; }
.tag { @apply px-1.5 rounded-full border border-line text-muted text-[11px] font-normal; }
.needs { @apply px-1.5 py-0.5 rounded-full border border-warn text-warn text-[11px]; }
</style>
