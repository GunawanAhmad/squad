<script setup lang="ts">
import { computed, ref, useId } from 'vue';
import { PARTS, avatarURL, randomAvatar, type Avatar, type Part } from '../avatar';
import AppIcon from './AppIcon.vue';
import GameButton from './GameButton.vue';
import TabBar from './TabBar.vue';

// The drawn avatar, picked from pictures of the character itself.
const props = defineProps<{ accent: string }>();
const avatar = defineModel<Avatar>({ required: true });

const LABELS: Record<Part, string> = {
  hair: 'Hair', eyes: 'Eyes', brows: 'Brows', nose: 'Nose', lips: 'Mouth',
  beard: 'Beard', glasses: 'Glasses', body: 'Clothes', bodyIcon: 'Shirt print', gesture: 'Hands',
};
const TABS: { id: string; label: string; rows: Part[] }[] = [
  { id: 'face', label: 'Face', rows: ['eyes', 'brows', 'nose', 'lips'] },
  { id: 'hair', label: 'Hair', rows: ['hair', 'beard'] },
  { id: 'outfit', label: 'Outfit', rows: ['body', 'bodyIcon'] },
  { id: 'extras', label: 'Extras', rows: ['glasses', 'gesture'] },
];
// How close each part's thumbnails zoom; the rest show the whole avatar.
const ZOOM: Partial<Record<Part, 'face' | 'head'>> = {
  eyes: 'face', brows: 'face', nose: 'face', lips: 'face', glasses: 'face', hair: 'head', beard: 'head',
};

const id = useId();
const tab = ref('face');
const locked = ref(new Set<Part>());
const prev = ref<Avatar | null>(null); // the look before the last randomize, for one undo

const rows = computed(() => TABS.find((t) => t.id === tab.value)!.rows);
// "variant07" is just a number to people; named options read as words.
const name = (v: string) => (v.startsWith('variant') ? String(Number(v.slice(7))) : (v[0]!.toUpperCase() + v.slice(1)).replace(/[A-Z]/g, (c, i) => (i ? ' ' + c.toLowerCase() : c)));
// Each option drawn on the current avatar, for the open tab only.
const thumbs = computed(() => Object.fromEntries(rows.value.map((k) => [k, PARTS[k].map((v) => ({
  v, src: avatarURL({ ...avatar.value, [k]: v }, props.accent),
}))])));

function set(k: Part, v: string) {
  prev.value = null;
  avatar.value = { ...avatar.value, [k]: v };
}

function toggleLock(k: Part) {
  if (!locked.value.delete(k)) locked.value.add(k);
}

function randomize() {
  const keep = Object.fromEntries([...locked.value].map((k) => [k, avatar.value[k]]));
  prev.value = avatar.value;
  avatar.value = randomAvatar(Math.random, keep);
}

function undo() {
  avatar.value = prev.value!;
  prev.value = null;
}
</script>

<template>
  <div class="stack avatar-editor">
    <div class="avatar-top">
      <TabBar
        v-model="tab"
        class="sub"
        :tabs="TABS"
        :id-prefix="id"
        label="Avatar parts"
      />
      <span class="avatar-actions">
        <GameButton
          v-if="prev"
          type="button"
          variant="ghost"
          @click="undo"
        ><AppIcon name="undo" /> Undo</GameButton>
        <GameButton
          type="button"
          title="New random look; locked parts stay"
          @click="randomize"
        ><AppIcon name="dice" /> Randomize</GameButton>
      </span>
    </div>

    <div
      :id="`${id}-panel-${tab}`"
      role="tabpanel"
      class="stack"
      :aria-labelledby="`${id}-tab-${tab}`"
    >
      <div
        v-for="k in rows"
        :key="k"
        class="trait"
      >
        <div class="trait-head">
          <span
            :id="`${id}-${k}`"
            class="label"
          >{{ LABELS[k] }}</span>
          <button
            type="button"
            class="icon-btn"
            :aria-pressed="locked.has(k)"
            :aria-label="`Keep ${LABELS[k].toLowerCase()} when randomizing`"
            :title="locked.has(k) ? 'Locked: Randomize keeps it' : 'Lock it so Randomize keeps it'"
            @click="toggleLock(k)"
          >
            <AppIcon
              :name="locked.has(k) ? 'lock' : 'unlock'"
              :size="16"
            />
          </button>
        </div>
        <div
          class="trait-opts"
          role="group"
          :aria-labelledby="`${id}-${k}`"
        >
          <button
            v-for="o in thumbs[k]"
            :key="o.v"
            type="button"
            class="thumb"
            :aria-pressed="avatar[k] === o.v"
            :aria-label="`${LABELS[k]} ${name(o.v)}`"
            @click="set(k, o.v)"
          >
            <span
              class="thumb-img"
              :class="ZOOM[k]"
            ><img
              :src="o.src"
              alt=""
            ></span>
            <span v-if="o.v === 'none'">None</span>
          </button>
        </div>
      </div>
    </div>
  </div>
</template>
