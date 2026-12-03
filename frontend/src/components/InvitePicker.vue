<script setup lang="ts">
import { ref } from 'vue';
import AppIcon from './AppIcon.vue';
import CharacterPortrait from './CharacterPortrait.vue';
import type { Character } from '../types';

// Invite characters who are not in yet: their faces in a list, one click each.
defineProps<{ chars: Character[]; busy?: boolean }>();
const emit = defineEmits<{ invite: [id: string] }>();
const open = ref(false);
</script>

<template>
  <div class="invite-picker">
    <button
      type="button"
      class="invite-toggle"
      :aria-expanded="open"
      @click="open = !open"
    >
      <AppIcon name="plus" /> Invite a character
      <span class="invite-count">{{ chars.length }}</span>
    </button>
    <ul
      v-if="open"
      class="member-list"
    >
      <li
        v-for="c in chars"
        :key="c.id"
        :style="{ '--accent': c.ui.accentColor }"
      >
        <button
          type="button"
          class="member-item"
          :disabled="busy"
          :aria-label="`Invite ${c.name}`"
          @click="emit('invite', c.id)"
        >
          <span class="head-avatar"><CharacterPortrait
            :character="c"
            class="mini"
          /></span>
          <span class="invite-name">{{ c.name }}</span>
          <span class="invite-add">Invite</span>
        </button>
      </li>
    </ul>
  </div>
</template>

<style scoped>
@reference "../style.css";

.invite-picker { @apply flex flex-col gap-1; }
.invite-toggle {
  @apply flex items-center gap-2 w-full h-9 px-3 border border-dashed border-line-strong rounded-md bg-transparent text-soft text-[13px] font-medium cursor-pointer;
}
.invite-toggle:hover, .invite-toggle[aria-expanded="true"] { @apply border-accent/60 bg-hover text-text; }
.invite-count { @apply ml-auto px-1.5 rounded-full bg-hover text-muted text-[11px]; }
.head-avatar { @apply size-8; }
.invite-name { @apply flex-1 truncate text-text; }
.invite-add { @apply px-2 py-0.5 rounded-md border border-line-strong text-soft text-[12px]; }
.member-item:hover .invite-add { @apply border-accent text-accent; }
.member-item:disabled { @apply opacity-50 cursor-wait; }
</style>
