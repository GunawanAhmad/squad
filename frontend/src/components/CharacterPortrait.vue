<script setup lang="ts">
import { computed } from 'vue';
import { avatarFor, avatarURL, normalizeAvatar } from '../avatar';
import type { Character, PortraitState } from '../types';

const props = withDefaults(defineProps<{ character: Character; state?: PortraitState }>(), { state: 'idle' });
const src = computed(() => avatarURL(
  normalizeAvatar(props.character.ui.avatar, avatarFor(props.character.id)),
  props.character.ui.accentColor,
));
</script>

<template>
  <div
    class="portrait"
    :class="state"
  >
    <img
      :src="src"
      :alt="character.name"
      draggable="false"
    >
  </div>
</template>
