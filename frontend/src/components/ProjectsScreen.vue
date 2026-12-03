<script setup lang="ts">
import { onMounted, reactive, ref } from 'vue';
import { addProject, codingStatus, listProjects, removeProject, type CodingStatus, type DirListing, type Project } from '../coding';
import { ask, errorToast, toast } from '../ui';
import AppButton from './AppButton.vue';
import AppDialog from './AppDialog.vue';
import AppIcon from './AppIcon.vue';
import FolderBrowser from './FolderBrowser.vue';

// Folders coders may work in. A coder runs like your own terminal.
const emit = defineEmits<{ added: [Project] }>();

const projects = ref<Project[]>([]);
const loaded = ref(false);
const status = ref<CodingStatus | null>(null);
const dialog = ref<InstanceType<typeof AppDialog>>();
const draft = reactive({ path: '~', name: '', saving: false, error: '' });

onMounted(async () => {
  try {
    projects.value = await listProjects();
    status.value = await codingStatus();
  } catch (err) {
    errorToast(err);
  } finally {
    loaded.value = true;
  }
});

function startAdd() {
  Object.assign(draft, { path: '~', name: '', saving: false, error: '' });
  dialog.value?.open();
}

function picked(l: DirListing) {
  draft.name = l.path.split('/').pop() ?? '';
}

async function save() {
  draft.saving = true;
  draft.error = '';
  try {
    const p = await addProject({ path: draft.path, name: draft.name, defaultMode: 'direct' });
    projects.value = [...projects.value, p].sort((a, b) => a.name.localeCompare(b.name));
    dialog.value?.close();
    emit('added', p);
    toast(`${p.name} added.`);
  } catch (err) {
    draft.error = (err as Error).message;
  } finally {
    draft.saving = false;
  }
}

async function remove(p: Project) {
  const ok = await ask({
    title: `Remove ${p.name}?`,
    body: 'Coders stop working in this folder. Nothing in the folder is deleted.',
    confirm: 'Remove',
    danger: true,
  });
  if (!ok) return;
  try {
    await removeProject(p.id);
    projects.value = projects.value.filter((x) => x.id !== p.id);
  } catch (err) {
    errorToast(err); // "A task is open on this project."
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
        <p>Folders your coders may work in. A coder runs like your own terminal: it can read and change any file you can, and use your keys and logins.</p>
      </div>
      <AppButton
        variant="primary"
        @click="startAdd"
      >
        <AppIcon name="plus" /> Add a project
      </AppButton>
    </header>
    <div
      v-if="status && !status.opencode.signedIn && !status.claude.signedIn"
      class="banner"
    >
      <span>Coding isn't signed in. For coders on OpenCode, run <code>{{ status.opencode.signIn }}</code>; for coders on Claude, run <code>{{ status.claude.signIn }}</code></span>
    </div>
    <div class="page-body">
      <p
        v-if="loaded && !projects.length"
        class="muted"
      >
        No projects yet. Add a folder to let a coder work in it.
      </p>
      <ul class="project-list">
        <li
          v-for="p in projects"
          :key="p.id"
          class="project"
        >
          <div class="project-main">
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
            <code class="project-path">{{ p.path }}</code>
          </div>
          <AppButton
            variant="ghost"
            @click="remove(p)"
          >
            Remove
          </AppButton>
        </li>
      </ul>
    </div>

    <AppDialog
      ref="dialog"
      title="Add a project"
    >
      <form
        class="stack"
        @submit.prevent="save"
      >
        <FolderBrowser
          v-model="draft.path"
          @picked="picked"
        />
        <label class="field">
          <span class="label">Name</span>
          <input
            v-model="draft.name"
            type="text"
            placeholder="my-project"
          >
        </label>
        <fieldset class="field mode">
          <legend class="label">
            Default mode
          </legend>
          <label class="field inline-field">
            <input
              type="radio"
              checked
              name="mode"
            >
            <span>Direct: the coder edits the folder itself</span>
          </label>
          <label class="field inline-field disabled">
            <input
              type="radio"
              disabled
              name="mode"
            >
            <span>Isolated: a copy on its own branch <span class="muted">· comes in the next update</span></span>
          </label>
        </fieldset>
        <p
          v-if="draft.error"
          class="hint error"
        >
          {{ draft.error }}
        </p>
        <div class="dialog-actions">
          <AppButton
            variant="primary"
            type="submit"
            :disabled="draft.saving"
          >
            {{ draft.saving ? 'Adding…' : 'Add project' }}
          </AppButton>
        </div>
      </form>
    </AppDialog>
  </section>
</template>

<style scoped>
@reference "../style.css";

.project-list { @apply flex flex-col gap-2 m-0 p-0 list-none; }
.project { @apply flex items-start gap-3 p-4 border border-line rounded-lg bg-surface; }
.project-main { @apply flex flex-col items-start gap-1 flex-1 min-w-0; }
.project-name { @apply flex items-center gap-2 m-0 text-[15px] font-semibold; }
.project-path { @apply max-w-full truncate text-muted text-[12.5px]; }
.tag { @apply px-1.5 rounded-full border border-line text-muted text-[11px] font-normal; }
.mode { @apply m-0 p-0 border-0; }
.disabled { @apply text-muted; }
</style>
