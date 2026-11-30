<script setup lang="ts">
import { computed, ref } from 'vue';
import { avatarFor, avatarURL, normalizeAvatar } from '../avatar';
import type { Character, PortraitState } from '../types';

const props = withDefaults(defineProps<{ character: Character; state?: PortraitState }>(), { state: 'idle' });
const failed = ref(''); // portrait image that failed to load; draw the avatar instead
const painted = computed(() => {
  const p = props.character.ui.portrait?.[props.state];
  return p && failed.value !== p ? p : '';
});
const src = computed(() => painted.value || avatarURL(
  normalizeAvatar(props.character.ui.avatar, avatarFor(props.character.id)),
  props.character.ui.accentColor,
));
</script>

<template>
  <div
    class="portrait"
    :class="[state, { drawn: !painted }]"
    :style="{ '--accent': character.ui.accentColor }"
  >
    <img
      :src="src"
      :alt="character.name"
      draggable="false"
      @error="failed = src"
    >
  </div>
</template>
