<script setup lang="ts">
import { computed, nextTick, onMounted, ref, watch } from 'vue';
import { play } from '../audio';
import { api } from '../api';
import { fmtDay, nameOf } from '../labels';
import { ask, errorToast, toast } from '../ui';
import CharacterPortrait from './CharacterPortrait.vue';
import GameButton from './GameButton.vue';
import GameSelect from './GameSelect.vue';
import AppIcon from './AppIcon.vue';
import type { Character, Fact, MemoryHit } from '../types';

// What one character knows about you. Every agent has its own memory; every
// request names the selected character and the server refuses one without.
const props = defineProps<{ chars: Character[]; characterId: string }>();
const emit = defineEmits<{ pick: [id: string] }>();

const character = ref(props.characterId);
const facts = ref<Fact[]>([]);
const loaded = ref(false);
const status = ref('active,superseded');
const category = ref('');
const query = ref('');
const history = ref<{ id: number; facts: Fact[] } | null>(null);
const searchQuery = ref('');
const searchHits = ref<MemoryHit[]>([]);
const searchFacts = ref<Fact[]>([]);
const searched = ref(false);
const forgetDay = ref('');
const busy = ref(false);
const editing = ref(0);
const editText = ref('');

const current = computed(() => props.chars.find((c) => c.id === character.value));
const who = computed(() => current.value?.name ?? character.value);
const options = computed(() => props.chars.map((c) => ({
  value: c.id,
  label: props.chars.some((x) => x !== c && x.name === c.name) ? `${c.name} (${c.ui.tagline})` : c.name,
})));

const categories = ['', 'preference', 'person', 'circumstance', 'goal', 'work', 'health', 'general'];
const STATUS_LABEL: Record<Fact['status'], string> = { active: '', superseded: 'outdated', forgotten: 'forgotten' };

// scoped adds the selected character to a path that has no character yet.
function scoped(path: string): string {
  const sep = path.includes('?') ? '&' : '?';
  return `${path}${sep}character=${encodeURIComponent(character.value)}`;
}

async function loadFacts() {
  if (!character.value) return;
  try {
    const params = new URLSearchParams();
    if (status.value) params.set('status', status.value);
    if (category.value) params.set('category', category.value);
    if (query.value.trim()) params.set('q', query.value.trim());
    facts.value = (await api<{ facts: Fact[] }>(scoped(`/api/memory/facts?${params}`))).facts;
  } catch (err) {
    errorToast(err);
  } finally {
    loaded.value = true;
  }
}

let typing: number | undefined;
function onQuery() {
  window.clearTimeout(typing);
  typing = window.setTimeout(() => { void loadFacts(); }, 250);
}

async function changeCharacter() {
  history.value = null;
  searchHits.value = [];
  searchFacts.value = [];
  searched.value = false;
  loaded.value = false;
  play('lock');
  emit('pick', character.value);
  await loadFacts();
}

onMounted(loadFacts);
// "What X knows" from a chat, while this screen is already open.
watch(() => props.characterId, (id) => {
  if (id && id !== character.value) {
    character.value = id;
    void changeCharacter();
  }
});

function startEdit(f: Fact) {
  editing.value = f.id;
  editText.value = f.text;
  void nextTick(() => document.getElementById(`fact-edit-${f.id}`)?.focus());
}

async function saveEdit(f: Fact) {
  const text = editText.value.trim();
  editing.value = 0;
  if (!text || text === f.text) return;
  await patchFact(f, { text });
  await loadFacts();
}

async function patchFact(f: Fact, body: Record<string, unknown>) {
  try {
    await api(scoped(`/api/memory/facts/${f.id}`), { method: 'PATCH', body: JSON.stringify(body) });
    play('lock');
  } catch (err) {
    errorToast(err);
  }
}

async function toggleCore(f: Fact) {
  await patchFact(f, { core: !f.core });
  await loadFacts();
}

async function showHistory(f: Fact) {
  try {
    const res = await api<{ history: Fact[] }>(scoped(`/api/memory/facts/${f.id}/history`));
    history.value = { id: f.id, facts: res.history };
  } catch (err) {
    errorToast(err);
  }
}

async function forgetFact(f: Fact) {
  const ok = await ask({
    title: 'Forget this fact?',
    body: `"${f.text}"\n\n${who.value} stops knowing it, and the message it came from is hidden too.`,
    confirm: 'Forget',
    danger: true,
  });
  if (!ok) return;
  try {
    await api(scoped(`/api/memory/facts/${f.id}/forget`), { method: 'POST', body: JSON.stringify({ confirm: true }) });
    if (history.value?.id === f.id) history.value = null;
    toast('Forgotten.');
    await loadFacts();
  } catch (err) {
    errorToast(err);
  }
}

async function search() {
  const q = searchQuery.value.trim();
  if (!q) return;
  busy.value = true;
  try {
    const res = await api<{ messages: MemoryHit[]; facts: Fact[] }>(
      scoped(`/api/memory/search?q=${encodeURIComponent(q)}&limit=20`),
    );
    searchHits.value = res.messages;
    searchFacts.value = res.facts;
    searched.value = true;
  } catch (err) {
    errorToast(err);
  } finally {
    busy.value = false;
  }
}

async function forgetMessage(m: MemoryHit) {
  const ok = await ask({
    title: 'Hide this message?',
    body: `${m.content}\n\n${who.value} won't find it in search or bring it into a conversation again.`,
    confirm: 'Hide message',
    danger: true,
  });
  if (!ok) return;
  try {
    await api(scoped(`/api/memory/messages/${m.id}/forget`), { method: 'POST' });
    searchHits.value = searchHits.value.filter((x) => x.id !== m.id);
  } catch (err) {
    errorToast(err);
  }
}

async function forgetWholeDay() {
  const ok = await ask({
    title: `Forget ${fmtDay(forgetDay.value)}?`,
    body: `Every message ${who.value} has from that day is hidden from its search and context.`,
    confirm: 'Forget that day',
    danger: true,
  });
  if (!ok) return;
  try {
    const res = await api<{ forgotten: number }>(scoped(`/api/memory/days/${forgetDay.value}/forget`), { method: 'POST' });
    toast(`${res.forgotten} message${res.forgotten === 1 ? '' : 's'} hidden.`);
    searchHits.value = [];
  } catch (err) {
    errorToast(err);
  }
}

// "about Ria · heard from you" in people's words, not ids.
function provenance(f: Fact) {
  const parts = [f.category, `since ${fmtDay(f.validFrom)}`];
  if (f.validTo) parts[1] += ` until ${fmtDay(f.validTo)}`;
  if (f.about && f.about !== 'me') parts.push(`about ${nameOf(props.chars, f.about)}`);
  if (f.toldBy) parts.push(`heard from ${nameOf(props.chars, f.toldBy)}`);
  return parts.join(' · ');
}
</script>

<template>
  <section
    class="page-screen memory-screen"
    :style="{ '--accent': current?.ui.accentColor }"
  >
    <header class="screen-head">
      <span
        v-if="current"
        class="head-avatar"
      ><CharacterPortrait
        :character="current"
        class="mini"
      /></span>
      <div class="who">
        <h1 class="page-title">
          What {{ who }} knows
        </h1>
        <p>Each character keeps its own memory of you. Nothing here is shared with the others.</p>
      </div>
      <label class="field inline">
        <span class="label">Character</span>
        <GameSelect
          v-model="character"
          :options="options"
          @change="changeCharacter"
        />
      </label>
    </header>

    <div class="page-body memory-grid">
      <section class="panel">
        <h2 class="section-title">
          Facts
        </h2>
        <div class="filters">
          <GameSelect
            v-model="status"
            aria-label="Which facts"
            :options="[
              { value: 'active,superseded', label: 'Current and outdated' },
              { value: 'active', label: 'Current' },
              { value: 'superseded', label: 'Outdated' },
              { value: 'forgotten', label: 'Forgotten' },
              { value: 'all', label: 'Everything' },
            ]"
            @change="loadFacts"
          />
          <GameSelect
            v-model="category"
            aria-label="Category"
            :options="categories.map((c) => ({ value: c, label: c || 'All categories' }))"
            @change="loadFacts"
          />
          <input
            v-model="query"
            type="search"
            aria-label="Search facts"
            placeholder="Search facts…"
            @input="onQuery"
          >
        </div>

        <p
          v-if="loaded && !facts.length"
          class="muted"
        >
          <template v-if="query || category || status !== 'active,superseded'">
            No facts match these filters.
          </template>
          <template v-else>
            {{ who }} hasn't saved anything about you yet. Facts appear when you tell it something worth keeping,
            and the nightly close adds more from each day's chats.
          </template>
        </p>
        <ul class="fact-list">
          <li
            v-for="f in facts"
            :key="f.id"
            :class="f.status"
          >
            <div class="fact-text">
              <input
                v-if="editing === f.id"
                :id="`fact-edit-${f.id}`"
                v-model="editText"
                class="row-edit"
                aria-label="Fact"
                @keydown.enter.prevent="saveEdit(f)"
                @keydown.esc.stop="editing = 0"
                @blur="saveEdit(f)"
              >
              <span v-else>{{ f.text }}</span>
              <span class="fact-meta">
                <span
                  v-if="f.core"
                  class="tag accent"
                >always in mind</span>
                <span
                  v-if="STATUS_LABEL[f.status]"
                  class="tag"
                >{{ STATUS_LABEL[f.status] }}</span>
                {{ provenance(f) }}
              </span>
            </div>
            <div class="fact-actions">
              <button
                type="button"
                class="icon-btn"
                :aria-pressed="f.core"
                :aria-label="f.core ? 'Always in mind (click to stop)' : 'Keep always in mind'"
                :title="f.core ? 'In every prompt. Click to only use it when it comes up' : 'Put it in every prompt'"
                @click="toggleCore(f)"
              >
                <AppIcon
                  name="star"
                  :filled="f.core"
                />
              </button>
              <button
                type="button"
                class="icon-btn"
                :aria-label="'Edit: ' + f.text"
                title="Edit"
                @click="startEdit(f)"
              >
                <AppIcon name="edit" />
              </button>
              <button
                type="button"
                class="icon-btn"
                :aria-label="'History of: ' + f.text"
                title="History"
                @click="showHistory(f)"
              >
                <AppIcon name="history" />
              </button>
              <button
                v-if="f.status !== 'forgotten'"
                type="button"
                class="icon-btn"
                :aria-label="'Forget: ' + f.text"
                title="Forget (also hides its source message)"
                @click="forgetFact(f)"
              >
                <AppIcon name="trash" />
              </button>
            </div>
          </li>
        </ul>

        <div
          v-if="history"
          class="history"
        >
          <div class="row">
            <h3 class="label grow">
              How this fact changed
            </h3>
            <button
              type="button"
              class="icon-btn"
              aria-label="Close history"
              @click="history = null"
            >
              <AppIcon name="close" />
            </button>
          </div>
          <ol>
            <li
              v-for="h in history.facts"
              :key="h.id"
            >
              {{ h.text }}
              <span class="fact-meta"><span
                v-if="STATUS_LABEL[h.status]"
                class="tag"
              >{{ STATUS_LABEL[h.status] }}</span> {{ provenance(h) }}</span>
            </li>
          </ol>
        </div>
      </section>

      <section class="panel">
        <h2 class="section-title">
          Search {{ who }}'s chats
        </h2>
        <form
          class="filters"
          @submit.prevent="search"
        >
          <input
            v-model="searchQuery"
            type="search"
            aria-label="Search chats"
            :placeholder="`Words from your chats with ${who}…`"
          >
          <GameButton
            variant="primary"
            :disabled="busy || !searchQuery.trim()"
          >
            Search
          </GameButton>
        </form>
        <p
          v-if="searched && !searchHits.length && !searchFacts.length"
          class="muted"
        >
          Nothing found.
        </p>
        <ul class="fact-list">
          <li
            v-for="m in searchHits"
            :key="'m' + m.id"
          >
            <div class="fact-text">
              <span class="fact-meta">{{ fmtDay(m.day) }} · {{ m.role === 'assistant' ? who : `to ${who}` }}</span>
              {{ m.content }}
            </div>
            <button
              type="button"
              class="icon-btn"
              aria-label="Hide this message"
              title="Hide this message"
              @click="forgetMessage(m)"
            >
              <AppIcon name="trash" />
            </button>
          </li>
          <li
            v-for="f in searchFacts"
            :key="'f' + f.id"
          >
            <div class="fact-text">
              <span class="fact-meta">Fact · {{ f.category }}</span>
              {{ f.text }}
            </div>
          </li>
        </ul>

        <h2 class="section-title spaced">
          Forget a whole day
        </h2>
        <div class="filters">
          <input
            v-model="forgetDay"
            type="date"
            aria-label="Day to forget"
          >
          <GameButton
            variant="danger"
            :disabled="!forgetDay"
            @click="forgetWholeDay"
          >
            Forget that day
          </GameButton>
        </div>
      </section>
    </div>
  </section>
</template>
