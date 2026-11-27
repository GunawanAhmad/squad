<script setup lang="ts">
import { computed, onMounted, ref } from 'vue';
import { api } from '../api';
import { errorToast, toast } from '../ui';
import GameButton from './GameButton.vue';

// The profile: notes the user writes about themselves (memory/profile.md).
// It is the one thing every character reads, so it lives apart from any
// one character's memory.
const profile = ref('');
const saved = ref('');
const loaded = ref(false);
const busy = ref(false);
const dirty = computed(() => loaded.value && profile.value !== saved.value);

onMounted(async () => {
  try {
    profile.value = saved.value = (await api<{ profile: string }>('/api/memory/profile')).profile;
    loaded.value = true;
  } catch (err) {
    errorToast(err);
  }
});

async function save() {
  busy.value = true;
  try {
    await api('/api/memory/profile', { method: 'PUT', body: JSON.stringify({ profile: profile.value }) });
    saved.value = profile.value;
    toast('Profile saved.');
  } catch (err) {
    errorToast(err);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <section class="page-screen about-screen">
    <header class="screen-head">
      <div class="who">
        <h1 class="page-title">
          About me
        </h1>
        <p>Notes about you, written by you. Every character with memory reads them in every conversation.</p>
      </div>
    </header>
    <form
      class="page-body panel stack"
      @submit.prevent="save"
    >
      <p class="muted">
        Unlike what you tell one character, this isn't private to anyone: it's in every prompt, including rooms.
        It's also the file <code>memory/profile.md</code>, so you can edit it there too.
      </p>
      <textarea
        v-model="profile"
        rows="18"
        aria-label="About me"
        :disabled="!loaded"
        placeholder="# About me&#10;Name, where you live, what you do, what you care about…"
        @keydown.meta.enter.prevent="save"
        @keydown.ctrl.enter.prevent="save"
      />
      <div class="dialog-actions">
        <span
          v-if="dirty"
          class="hint"
        >Unsaved changes</span>
        <GameButton
          variant="primary"
          :disabled="!dirty || busy"
        >
          {{ busy ? 'Saving…' : 'Save' }}
        </GameButton>
      </div>
    </form>
  </section>
</template>
