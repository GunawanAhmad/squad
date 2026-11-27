<script setup lang="ts">
import { daily } from '../daily';
import CharacterPortrait from './CharacterPortrait.vue';
import AppIcon from './AppIcon.vue';
import type { Character, Room } from '../types';

// The pick-or-create screen. Rooms come first once there are any, so a
// returning user doesn't scroll past every card to reach them.
const props = defineProps<{ chars: Character[]; rooms: Room[] }>();
const emit = defineEmits<{ pick: [Character]; openRoom: [Room]; newCharacter: []; newRoom: [] }>();

function members(room: Room) {
  return room.members.map((id) => props.chars.find((c) => c.id === id)).filter((c): c is Character => !!c);
}
</script>

<template>
  <section class="page-screen home-screen">
    <div class="home-head">
      <p class="wordmark">
        SQUAD
      </p>
      <h1>Who do you want to talk to?</h1>
    </div>

    <section
      v-if="rooms.length"
      class="home-section"
      aria-labelledby="home-rooms"
    >
      <h2
        id="home-rooms"
        class="section-title"
      >
        Rooms
      </h2>
      <ul class="room-list">
        <li
          v-for="r in rooms"
          :key="r.id"
        >
          <button
            type="button"
            class="room-card"
            @click="emit('openRoom', r)"
          >
            <span class="head-stack">
              <span
                v-for="m in members(r).slice(0, 3)"
                :key="m.id"
                class="head-avatar"
                :style="{ '--accent': m.ui.accentColor }"
              ><CharacterPortrait
                :character="m"
                class="mini"
              /></span>
            </span>
            <span class="stack tight">
              <span class="room-name">{{ r.name }}</span>
              <span class="muted">{{ members(r).map((m) => m.name).join(', ') }}</span>
            </span>
          </button>
        </li>
        <li>
          <button
            type="button"
            class="room-card dashed"
            @click="emit('newRoom')"
          >
            <AppIcon name="plus" /> New room
          </button>
        </li>
      </ul>
    </section>

    <section
      class="home-section"
      aria-labelledby="home-chars"
    >
      <h2
        id="home-chars"
        class="section-title"
      >
        Characters
      </h2>
      <div class="home-grid">
        <button
          v-for="c in chars"
          :key="c.id"
          type="button"
          class="home-card"
          :style="{ '--accent': c.ui.accentColor }"
          @click="emit('pick', c)"
        >
          <CharacterPortrait
            :character="c"
            class="home-art"
          />
          <span class="home-info">
            <span class="home-name">
              {{ c.name }}
              <span
                v-if="c.id === 'assistant' && daily.unread"
                class="badge"
              >{{ daily.unread }} new</span>
            </span>
            <span class="home-tagline">{{ c.ui.tagline }}</span>
            <span class="home-desc">{{ c.ui.description }}</span>
          </span>
        </button>
        <button
          type="button"
          class="home-card dashed"
          @click="emit('newCharacter')"
        >
          <AppIcon
            name="plus"
            :size="36"
          />
          New character
        </button>
      </div>
    </section>

    <section
      v-if="!rooms.length"
      class="home-section"
    >
      <h2 class="section-title">
        Rooms
      </h2>
      <button
        type="button"
        class="room-card dashed"
        @click="emit('newRoom')"
      >
        <AppIcon name="plus" /> New room <span class="muted">· talk to two or more characters at once</span>
      </button>
    </section>
  </section>
</template>
