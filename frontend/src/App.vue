<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue';
import { api } from './api';
import { getNeeds } from './board';
import { readable } from './color';
import { askNotify, daily, startDaily } from './daily';
import { theme, toggleTheme } from './theme';
import { errorToast } from './ui';
import AboutScreen from './components/AboutScreen.vue';
import AppDialog from './components/AppDialog.vue';
import AppDialogs from './components/AppDialogs.vue';
import CharacterPortrait from './components/CharacterPortrait.vue';
import CardRunThread from './components/CardRunThread.vue';
import ChatScreen from './components/ChatScreen.vue';
import HomeScreen from './components/HomeScreen.vue';
import AppIcon from './components/AppIcon.vue';
import MarketplaceScreen from './components/MarketplaceScreen.vue';
import ProjectScreen from './components/ProjectScreen.vue';
import ProjectsScreen from './components/ProjectsScreen.vue';
import MemoryScreen from './components/MemoryScreen.vue';
import ModelsScreen from './components/ModelsScreen.vue';
import NewCharacterForm from './components/NewCharacterForm.vue';
import NewRoomForm from './components/NewRoomForm.vue';
import RoomScreen from './components/RoomScreen.vue';
import TaskThread from './components/TaskThread.vue';
import type { Character, Room } from './types';

type Screen = 'home' | 'chat' | 'room' | 'memory' | 'about' | 'marketplace' | 'models' | 'projects' | 'project' | 'task' | 'run';
const screen = ref<Screen>('home');
const chars = ref<Character[]>([]);
const rooms = ref<Room[]>([]);
const current = ref<Character | null>(null);
const currentRoom = ref<Room | null>(null);
const currentProjectId = ref(0);
const currentTaskId = ref(0);
const currentRunId = ref(0);
const memoryId = ref('');
const needs = ref(0);
let needsTimer = 0;
const conversation = ref(''); // the chat's open thread, as the URL shows it
const chatKey = ref(0); // a new key opens a fresh chat: another character, or a thread from the URL
const charDialog = ref<InstanceType<typeof AppDialog>>();
const roomDialog = ref<InstanceType<typeof AppDialog>>();

// Accents become text on a dark background; fix unreadable ones once, here.
const withAccent = (c: Character): Character => ({ ...c, ui: { ...c.ui, accentColor: readable(c.ui.accentColor) } });

// shortcut: re-adjusts the already-adjusted colour, so hues drift slightly over many switches; keep the raw accent if that shows.
watch(theme, () => {
  chars.value = chars.value.map(withAccent);
  if (current.value) current.value = withAccent(current.value);
});

const roomMembers = (r: Room) =>
  r.members.map((id) => chars.value.find((c) => c.id === id)).filter((c): c is Character => !!c);

onUnmounted(() => { document.removeEventListener('click', onLink); clearInterval(needsTimer); });

onMounted(async () => {
  try {
    chars.value = (await api<Character[]>('/api/characters')).map(withAccent);
  } catch (err) {
    errorToast(err);
  }
  try {
    rooms.value = await api<Room[]>('/api/rooms');
  } catch {
    // Characters still work without the rooms list; a reload retries it.
  }
  route();
  window.addEventListener('popstate', route);
  document.addEventListener('click', onLink);
  void refreshNeeds();
  needsTimer = window.setInterval(() => void refreshNeeds(), 10_000);
  // The poll runs with or without a daily agent: it also drives every
  // character's day close. The daily agent may be installed later.
  startDaily(() => {
    const d = chars.value.find((c) => c.daily);
    if (d) pick(d);
  });
});

// The navigation's "needs you" badge: gate cards, stalled cards and cards
// waiting on a coding approval, across every project.
async function refreshNeeds() {
  try {
    needs.value = (await getNeeds()).total;
  } catch {
    // A closed server or a restart: the next poll retries.
  }
}

// Every page has a URL: /, /<character>/<conversation>, /rooms/<room>,
// /memory/<character>, /about, /models, /marketplace, /projects. The server keeps those
// page names out of character ids.
const path = computed(() => {
  const at = (...parts: string[]) => '/' + parts.filter(Boolean).map(encodeURIComponent).join('/');
  switch (screen.value) {
    case 'home': return '/';
    case 'chat': return current.value ? at(current.value.id, conversation.value) : '/';
    case 'room': return currentRoom.value ? at('rooms', currentRoom.value.id) : '/';
    case 'project': return currentProjectId.value ? at('projects', String(currentProjectId.value)) : '/projects';
    case 'task': return currentTaskId.value ? at('tasks', String(currentTaskId.value)) : '/projects';
    case 'run': return currentRunId.value ? at('runs', String(currentRunId.value)) : '/projects';
    case 'memory': return at('memory', memoryId.value);
    default: return at(screen.value);
  }
});

watch(path, (p) => {
  if (p === location.pathname) return;
  // The chat naming its thread is the same page, so it replaces instead of adding a back step.
  if (p.startsWith(location.pathname + '/')) history.replaceState(null, '', p);
  else history.pushState(null, '', p);
});

// route opens the page the address bar names: on load, and on back/forward.
function route() {
  const [first = '', second = ''] = location.pathname.split('/').filter(Boolean).map(decodeURIComponent);
  const c = chars.value.find((x) => x.id === first);
  const r = rooms.value.find((x) => x.id === second);
  const id = Number(second);
  if (first === 'rooms' && r) openRoom(r);
  else if (first === 'tasks' && id > 0) openTask(id);
  else if (first === 'runs' && id > 0) openRun(id);
  else if (first === 'projects' && id > 0) openProject(id);
  else if (first === 'memory') openMemory(second || undefined);
  else if (first === 'about' || first === 'models' || first === 'marketplace' || first === 'projects') go(first);
  else if (c) pick(c, second);
  else home();
  // An address that names nothing (a deleted character) shows home without a dead back step.
  if (path.value !== location.pathname && screen.value === 'home') history.replaceState(null, '', path.value);
}

function go(next: Screen) {
  screen.value = next;
}

function pick(c: Character, conv = '') {
  if (screen.value === 'chat' && current.value?.id === c.id && (!conv || conv === conversation.value)) return;
  current.value = c;
  conversation.value = conv;
  chatKey.value++;
  go('chat');
}

function openRoom(r: Room) {
  if (screen.value === 'room' && currentRoom.value?.id === r.id) return;
  if (!rooms.value.some((x) => x.id === r.id)) rooms.value.unshift(r);
  currentRoom.value = r;
  go('room');
}

function home() {
  screen.value = 'home';
}

function openProject(id: number) {
  currentProjectId.value = id;
  go('project');
}

function openTask(id: number) {
  currentTaskId.value = id;
  go('task');
}

function openRun(id: number) {
  currentRunId.value = id;
  go('run');
}

// Markdown replies link "task #N" to /tasks/N; keep those links inside the app
// instead of opening a new tab.
function onLink(e: MouseEvent) {
  const a = (e.target as HTMLElement | null)?.closest('a');
  const href = a?.getAttribute('href') ?? '';
  const m = /^\/(tasks|projects)\/(\d+)$/.exec(href);
  if (!m) return;
  e.preventDefault();
  if (m[1] === 'tasks') openTask(Number(m[2]));
  else openProject(Number(m[2]));
}

// Memory opens on whoever you're talking to; otherwise the last one viewed.
function openMemory(id?: string) {
  memoryId.value = id ?? (screen.value === 'chat' ? current.value?.id : undefined) ?? (memoryId.value || chars.value[0]?.id || '');
  go('memory');
}

function newCharacter() {
  charDialog.value?.open(); // the form stays mounted, so closing keeps a half-made draft
}

function created(c: Character) {
  charDialog.value?.close();
  const fixed = withAccent(c);
  chars.value.push(fixed);
  pick(fixed);
}

function characterUpdated(c: Character) {
  const fixed = withAccent(c);
  chars.value = chars.value.map((x) => (x.id === c.id ? fixed : x));
  if (current.value?.id === c.id) current.value = fixed;
}

function characterDeleted(id: string) {
  chars.value = chars.value.filter((x) => x.id !== id);
  home();
}

function installed(c: Character) {
  chars.value.push(withAccent(c));
}

function uninstalled(id: string) {
  chars.value = chars.value.filter((x) => x.id !== id);
  if (current.value?.id === id) current.value = null;
}

function openInstalled(id: string) {
  const c = chars.value.find((x) => x.id === id);
  if (c) pick(c);
}

function roomCreated(r: Room) {
  roomDialog.value?.close();
  openRoom(r);
}

function roomUpdated(r: Room) {
  rooms.value = rooms.value.map((x) => (x.id === r.id ? r : x));
  if (currentRoom.value?.id === r.id) currentRoom.value = r;
}

function roomDeleted(id: string) {
  rooms.value = rooms.value.filter((x) => x.id !== id);
  home();
}

const notifyLabel = computed(() => ({
  unsupported: 'Not supported in this browser',
  default: '',
  granted: 'On',
  denied: 'Blocked in browser settings',
})[daily.permission]);
</script>

<template>
  <div class="shell">
    <nav
      class="sidebar"
      aria-label="Characters and rooms"
    >
      <div class="side-scroll">
        <button
          type="button"
          class="side-item"
          :aria-current="screen === 'home' ? 'page' : undefined"
          @click="home"
        >
          <span class="side-icon"><AppIcon name="grid" /></span>
          <span class="side-label">All characters</span>
        </button>

        <h2 class="side-heading">
          Characters
        </h2>
        <button
          v-for="c in chars"
          :key="c.id"
          type="button"
          class="side-item"
          :aria-label="c.name + (c.daily && daily.unread ? `, ${daily.unread} new` : '')"
          :title="`${c.name}: ${c.ui.tagline}`"
          :aria-current="screen === 'chat' && current?.id === c.id ? 'page' : undefined"
          :style="{ '--accent': c.ui.accentColor }"
          @click="pick(c)"
        >
          <span class="side-avatar"><CharacterPortrait
            :character="c"
            class="mini"
          /></span>
          <span class="side-label">
            <span class="side-name">{{ c.name }}</span>
            <span class="side-sub">{{ c.ui.tagline }}</span>
          </span>
          <span
            v-if="c.daily && daily.unread"
            class="badge"
            aria-hidden="true"
          >{{ daily.unread }}</span>
        </button>
        <button
          type="button"
          class="side-item quiet"
          title="New character"
          aria-label="New character"
          @click="newCharacter"
        >
          <span class="side-icon"><AppIcon name="plus" /></span>
          <span class="side-label">New character</span>
        </button>
        <button
          type="button"
          class="side-item quiet"
          title="Marketplace: install more agents"
          aria-label="Marketplace"
          :aria-current="screen === 'marketplace' ? 'page' : undefined"
          @click="go('marketplace')"
        >
          <span class="side-icon"><AppIcon name="box" /></span>
          <span class="side-label">Marketplace</span>
        </button>
        <button
          type="button"
          class="side-item quiet"
          title="Projects: boards, cards and chats"
          :aria-label="needs ? `Projects, ${needs} need you` : 'Projects'"
          :aria-current="screen === 'projects' ? 'page' : undefined"
          @click="go('projects')"
        >
          <span class="side-icon"><AppIcon name="grid" /></span>
          <span class="side-label">Projects</span>
          <span
            v-if="needs"
            class="badge"
            aria-hidden="true"
          >{{ needs }}</span>
        </button>

        <h2 class="side-heading">
          Rooms
        </h2>
        <button
          v-for="r in rooms"
          :key="r.id"
          type="button"
          class="side-item"
          :aria-label="`${r.name} (room)`"
          :title="`${r.name}: ${roomMembers(r).map((m) => m.name).join(', ')}`"
          :aria-current="screen === 'room' && currentRoom?.id === r.id ? 'page' : undefined"
          @click="openRoom(r)"
        >
          <span class="side-avatar room">
            <span
              v-for="m in roomMembers(r).slice(0, 2)"
              :key="m.id"
              :style="{ '--accent': m.ui.accentColor }"
            ><CharacterPortrait
              :character="m"
              class="mini"
            /></span>
          </span>
          <span class="side-label">
            <span class="side-name">{{ r.name }}</span>
            <span class="side-sub">{{ roomMembers(r).map((m) => m.name).join(', ') }}</span>
          </span>
        </button>
        <button
          type="button"
          class="side-item quiet"
          title="New room"
          aria-label="New room"
          @click="roomDialog?.open()"
        >
          <span class="side-icon"><AppIcon name="plus" /></span>
          <span class="side-label">New room</span>
        </button>
      </div>

      <div class="side-foot">
        <button
          type="button"
          class="side-item"
          title="About me"
          aria-label="About me"
          :aria-current="screen === 'about' ? 'page' : undefined"
          @click="go('about')"
        >
          <span class="side-icon"><AppIcon name="user" /></span>
          <span class="side-label">About me</span>
        </button>
        <button
          type="button"
          class="side-item"
          title="Memory: what each character knows"
          aria-label="Memory"
          :aria-current="screen === 'memory' ? 'page' : undefined"
          @click="openMemory()"
        >
          <span class="side-icon"><AppIcon name="memory" /></span>
          <span class="side-label">Memory</span>
        </button>
        <button
          type="button"
          class="side-item"
          title="Models: what your agents are signed into"
          aria-label="Models"
          :aria-current="screen === 'models' ? 'page' : undefined"
          @click="go('models')"
        >
          <span class="side-icon"><AppIcon name="globe" /></span>
          <span class="side-label">Models</span>
        </button>
        <button
          type="button"
          class="side-item"
          popovertarget="settings-pop"
          title="Notifications"
          aria-label="Notifications"
        >
          <span class="side-icon"><AppIcon name="bell" /></span>
          <span class="side-label">Notifications</span>
        </button>
        <button
          type="button"
          class="side-item"
          :title="theme === 'dark' ? 'Switch to light mode' : 'Switch to dark mode'"
          :aria-label="theme === 'dark' ? 'Switch to light mode' : 'Switch to dark mode'"
          @click="toggleTheme"
        >
          <span class="side-icon"><AppIcon :name="theme === 'dark' ? 'sun' : 'moon'" /></span>
          <span class="side-label">{{ theme === 'dark' ? 'Light mode' : 'Dark mode' }}</span>
        </button>
      </div>
    </nav>

    <div
      id="settings-pop"
      popover
      class="popover stack"
    >
      <div class="field">
        <span class="label">Desktop notifications</span>
        <span
          v-if="notifyLabel"
          class="muted"
        >{{ notifyLabel }}</span>
        <button
          v-else
          type="button"
          class="btn"
          @click="askNotify"
        >
          <AppIcon name="bell" /> Turn on for reminders
        </button>
      </div>
    </div>

    <Transition
      name="screen"
      mode="out-in"
    >
      <HomeScreen
        v-if="screen === 'home'"
        :chars="chars"
        :rooms="rooms"
        @pick="pick"
        @open-room="openRoom"
        @new-character="newCharacter"
        @new-room="roomDialog?.open()"
      />
      <ChatScreen
        v-else-if="screen === 'chat' && current"
        :key="chatKey"
        :character="current"
        :chars="chars"
        :conversation="conversation"
        @conversation="conversation = $event"
        @memory="openMemory"
        @updated="characterUpdated"
        @deleted="characterDeleted"
      />
      <RoomScreen
        v-else-if="screen === 'room' && currentRoom"
        :key="currentRoom.id"
        :room="currentRoom"
        :chars="chars"
        @updated="roomUpdated"
        @deleted="roomDeleted"
        @pick="pick"
      />
      <MemoryScreen
        v-else-if="screen === 'memory' && memoryId"
        :key="'memory'"
        :chars="chars"
        :character-id="memoryId"
        @pick="memoryId = $event"
      />
      <AboutScreen v-else-if="screen === 'about'" />
      <ModelsScreen v-else-if="screen === 'models'" />
      <ProjectsScreen
        v-else-if="screen === 'projects'"
        :chars="chars"
        @open="openProject($event.id)"
      />
      <ProjectScreen
        v-else-if="screen === 'project' && currentProjectId"
        :key="'project-' + currentProjectId"
        :project-id="currentProjectId"
        :chars="chars"
        @open-task="openTask"
        @open-run="openRun"
        @back="go('projects')"
        @pick="pick"
      />
      <TaskThread
        v-else-if="screen === 'task' && currentTaskId"
        :key="'task-' + currentTaskId"
        :task-id="currentTaskId"
        :chars="chars"
        @project="openProject"
        @pick="pick"
      />
      <CardRunThread
        v-else-if="screen === 'run' && currentRunId"
        :key="'run-' + currentRunId"
        :run-id="currentRunId"
        :chars="chars"
        @project="openProject"
      />
      <MarketplaceScreen
        v-else-if="screen === 'marketplace'"
        @installed="installed"
        @uninstalled="uninstalled"
        @pick="openInstalled"
      />
    </Transition>

    <AppDialog
      ref="charDialog"
      title="New character"
      wide
    >
      <NewCharacterForm
        :chars="chars"
        @saved="created"
      />
    </AppDialog>
    <AppDialog
      ref="roomDialog"
      title="New room"
    >
      <NewRoomForm
        :chars="chars"
        @created="roomCreated"
      />
    </AppDialog>
    <AppDialogs />
  </div>
</template>
