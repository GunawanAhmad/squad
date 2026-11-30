<script setup lang="ts">
import { onMounted, ref } from 'vue';
import { api } from '../api';
import { ask, errorToast, toast } from '../ui';
import AppIcon from './AppIcon.vue';
import CharacterPortrait from './CharacterPortrait.vue';
import GameButton from './GameButton.vue';
import type { Character, MarketAgent } from '../types';

// Agents that ship with the app but join only when installed (agents/marketplace).
// Uninstalling keeps everything they stored, so a reinstall picks up where it left off.
const emit = defineEmits<{ installed: [Character]; uninstalled: [id: string]; pick: [id: string] }>();

const agents = ref<MarketAgent[]>([]);
const loaded = ref(false);
const busy = ref('');

onMounted(async () => {
  try {
    agents.value = await api<MarketAgent[]>('/api/marketplace');
  } catch (err) {
    errorToast(err);
  } finally {
    loaded.value = true;
  }
});

async function install(a: MarketAgent) {
  busy.value = a.id;
  try {
    const c = await api<Character>(`/api/marketplace/${encodeURIComponent(a.id)}`, { method: 'POST' });
    a.installed = true;
    emit('installed', c);
    toast(`${a.name} installed.`);
  } catch (err) {
    errorToast(err);
  } finally {
    busy.value = '';
  }
}

async function uninstall(a: MarketAgent) {
  const ok = await ask({
    title: `Uninstall ${a.name}?`,
    body: `${a.name} leaves the app. Its chats, records and memory stay stored, and come back if you install it again.`,
    confirm: 'Uninstall',
    danger: true,
  });
  if (!ok) return;
  busy.value = a.id;
  try {
    await api(`/api/marketplace/${encodeURIComponent(a.id)}`, { method: 'DELETE' });
    a.installed = false;
    emit('uninstalled', a.id);
    toast(`${a.name} uninstalled.`);
  } catch (err) {
    errorToast(err); // e.g. "Assistant is in office; delete those rooms first"
  } finally {
    busy.value = '';
  }
}
</script>

<template>
  <section class="page-screen">
    <header class="screen-head">
      <div class="who">
        <h1 class="page-title">
          Marketplace
        </h1>
        <p>More agents for your squad. Install one to add it; uninstall keeps what it knows.</p>
      </div>
    </header>
    <div class="page-body">
      <p
        v-if="loaded && !agents.length"
        class="muted"
      >
        Nothing to install yet.
      </p>
      <div class="home-grid">
        <article
          v-for="a in agents"
          :key="a.id"
          class="home-card market-card"
          :style="{ '--accent': a.ui.accentColor }"
        >
          <CharacterPortrait
            :character="a"
            class="home-art"
          />
          <div class="home-info">
            <h2 class="home-name">
              {{ a.name }}
              <span
                v-if="a.installed"
                class="badge"
              >Installed</span>
            </h2>
            <span class="home-tagline">{{ a.ui.tagline }}</span>
            <span class="home-desc">{{ a.ui.description }}</span>
          </div>
          <div class="market-foot">
            <template v-if="a.installed">
              <GameButton
                type="button"
                variant="primary"
                @click="emit('pick', a.id)"
              >
                Open
              </GameButton>
              <GameButton
                type="button"
                variant="ghost"
                :disabled="busy === a.id"
                @click="uninstall(a)"
              >
                Uninstall
              </GameButton>
            </template>
            <GameButton
              v-else
              type="button"
              variant="primary"
              :disabled="busy === a.id"
              @click="install(a)"
            >
              <AppIcon name="plus" /> {{ busy === a.id ? 'Installing…' : 'Install' }}
            </GameButton>
          </div>
        </article>
      </div>
    </div>
  </section>
</template>
