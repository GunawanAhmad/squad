<script setup lang="ts">
import { onMounted, ref, watch } from 'vue';
import { listDirs, type DirListing } from '../projects';
import AppIcon from './AppIcon.vue';

// A folder picker the server drives: a browser's own picker never tells the
// page a folder's path. It lists folder names inside the home folder only.
const path = defineModel<string>({ required: true });
const emit = defineEmits<{ picked: [listing: DirListing] }>();

const listing = ref<DirListing | null>(null);
const hidden = ref(false);
const error = ref('');
let timer: ReturnType<typeof setTimeout> | undefined;

async function load(p: string) {
  try {
    const l = await listDirs(p || '~', hidden.value);
    listing.value = l;
    error.value = '';
    emit('picked', l);
  } catch (err) {
    error.value = (err as Error).message;
  }
}

function open(name: string) {
  if (!listing.value) return;
  path.value = listing.value.path + '/' + name;
  void load(path.value);
}

function up() {
  if (!listing.value?.parent) return;
  path.value = listing.value.parent;
  void load(path.value);
}

// Typing or pasting a path follows it after a short pause.
watch(path, (p) => {
  if (p === listing.value?.path) return;
  clearTimeout(timer);
  timer = setTimeout(() => void load(p), 300);
});
watch(hidden, () => void load(listing.value?.path ?? path.value));
onMounted(() => void load(path.value));
</script>

<template>
  <div class="stack folder-browser">
    <label class="field">
      <span class="label">Folder</span>
      <input
        v-model="path"
        type="text"
        spellcheck="false"
        autocomplete="off"
        placeholder="~/code/my-project"
        aria-describedby="folder-error"
      >
    </label>
    <p
      v-if="error"
      id="folder-error"
      class="hint error"
    >
      {{ error }}
    </p>
    <ul
      class="folder-list"
      aria-label="Folders"
    >
      <li v-if="listing?.parent">
        <button
          type="button"
          @click="up"
        >
          <AppIcon
            name="arrowRight"
            class="up"
          /> ..
        </button>
      </li>
      <li
        v-for="d in listing?.dirs ?? []"
        :key="d.name"
      >
        <button
          type="button"
          @click="open(d.name)"
        >
          <AppIcon name="box" /> <span class="name">{{ d.name }}</span>
          <span
            v-if="d.git"
            class="git"
          >git</span>
        </button>
      </li>
      <li
        v-if="listing && !listing.dirs.length"
        class="muted empty"
      >
        No folders here.
      </li>
    </ul>
    <label class="field inline-field">
      <input
        v-model="hidden"
        type="checkbox"
      >
      <span class="label">Show hidden folders</span>
    </label>
  </div>
</template>

<style scoped>
@reference "../style.css";

.folder-list { @apply max-h-64 m-0 p-1 overflow-y-auto list-none border border-line rounded-md bg-surface; }
.folder-list button { @apply flex w-full items-center gap-2 px-2 py-1.5 border-0 rounded-sm bg-transparent text-left text-text text-[13.5px] cursor-pointer; }
.folder-list button:is(:hover, :focus-visible) { @apply bg-hover outline-none; }
.folder-list .name { @apply flex-1 truncate; }
.folder-list .git { @apply px-1.5 rounded-full border border-line text-muted text-[11px]; }
.folder-list .up { @apply rotate-180; }
.folder-list .empty { @apply px-2 py-1.5; }
</style>
