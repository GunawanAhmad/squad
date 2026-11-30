<script setup lang="ts">
import { computed, ref, useId } from 'vue';
import { DOLL_OPTIONS, SKIN, dollThumbURL, type Doll } from '../paperDoll';
import AppIcon from './AppIcon.vue';
import GameButton from './GameButton.vue';
import TabBar from './TabBar.vue';

// The drawn portrait's traits, picked from pictures of the doll itself.
const props = defineProps<{ accent: string }>();
const doll = defineModel<Doll>({ required: true });

type Opt = keyof typeof DOLL_OPTIONS;
type Trait = Opt | 'skin' | 'hairColor';
const LABELS: Record<Trait, string> = {
  head: 'Head', skin: 'Skin', eyes: 'Eyes', facialHair: 'Facial hair',
  hair: 'Hair style', hairColor: 'Hair colour', build: 'Build', outfit: 'Outfit', accessory: 'Accessory',
};
const TABS: { id: string; label: string; rows: Trait[] }[] = [
  { id: 'face', label: 'Face', rows: ['head', 'skin', 'eyes', 'facialHair'] },
  { id: 'hair', label: 'Hair', rows: ['hair', 'hairColor'] },
  { id: 'outfit', label: 'Outfit', rows: ['build', 'outfit'] },
  { id: 'extras', label: 'Extras', rows: ['accessory'] },
];
const BODY: Trait[] = ['build', 'outfit']; // shown as the whole figure; the rest close on the head
const HUMAN_ONLY: Trait[] = ['skin', 'eyes', 'facialHair', 'hair', 'hairColor']; // renderDoll skips them on a robot
const SKIN_LABELS = ['Palest', 'Light', 'Tan', 'Brown', 'Dark', 'Darkest'];
const HAIR_COLORS = ['#2b2230', '#3b2a20', '#7a4a24', '#c98a3c', '#e6d3a3', '#b8b8c0', '#9a3b3b', '#3b6fb0'];

const id = useId();
const tab = ref('face');
const locked = ref(new Set<Trait>());
const prev = ref<Doll | null>(null); // the look before the last randomize, for one undo

const rows = computed(() => TABS.find((t) => t.id === tab.value)!.rows);
const robot = computed(() => doll.value.head === 'robot');
const off = (k: Trait) => robot.value && HUMAN_ONLY.includes(k);
const isOpt = (k: Trait): k is Opt => k in DOLL_OPTIONS;
const nice = (v: string) => v[0].toUpperCase() + v.slice(1);
// Each option drawn on the current doll, for the open tab only.
const thumbs = computed(() => Object.fromEntries(rows.value.filter(isOpt).map((k) => [k, DOLL_OPTIONS[k].map((v) => ({
  v, src: dollThumbURL({ ...doll.value, [k]: v }, props.accent, BODY.includes(k) ? 'body' : 'head'),
}))])));

function set(k: Trait, v: string | number) {
  prev.value = null;
  doll.value = { ...doll.value, [k]: v };
}

function toggleLock(k: Trait) {
  if (!locked.value.delete(k)) locked.value.add(k);
}

const pick = <T,>(a: readonly T[]) => a[Math.floor(Math.random() * a.length)];
function randomize() {
  const d: Record<string, unknown> = { ...doll.value };
  const roll: Record<Trait, () => unknown> = {
    ...Object.fromEntries(Object.entries(DOLL_OPTIONS).map(([k, opts]) => [k, () => pick(opts)])) as Record<Opt, () => unknown>,
    head: () => (Math.random() < 0.15 ? 'robot' : 'human'),
    skin: () => Math.floor(Math.random() * SKIN.length),
    hairColor: () => pick(HAIR_COLORS),
  };
  for (const k of Object.keys(roll) as Trait[]) if (!locked.value.has(k)) d[k] = roll[k]();
  prev.value = doll.value;
  doll.value = d as Doll;
}

function undo() {
  doll.value = prev.value!;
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
        label="Look"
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
          title="New random look; locked traits stay"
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
      <p
        v-if="robot && rows.some((k) => HUMAN_ONLY.includes(k))"
        class="hint"
      >
        Robots don't have these. Your picks come back if you switch to a human head.
      </p>
      <div
        v-for="k in rows"
        :key="k"
        class="trait"
        :class="{ off: off(k) }"
      >
        <span
          :id="`${id}-${k}`"
          class="label"
        >{{ LABELS[k] }}</span>
        <div
          class="trait-opts"
          role="group"
          :aria-labelledby="`${id}-${k}`"
        >
          <template v-if="k === 'skin'">
            <button
              v-for="(c, i) in SKIN"
              :key="c"
              type="button"
              class="swatch"
              :style="{ background: c }"
              :aria-label="SKIN_LABELS[i]"
              :title="SKIN_LABELS[i]"
              :aria-pressed="doll.skin === i"
              :disabled="off(k)"
              @click="set(k, i)"
            />
          </template>
          <template v-else-if="k === 'hairColor'">
            <button
              v-for="c in HAIR_COLORS"
              :key="c"
              type="button"
              class="swatch"
              :style="{ background: c }"
              :aria-label="c"
              :aria-pressed="doll.hairColor === c"
              :disabled="off(k)"
              @click="set(k, c)"
            />
            <label
              class="swatch custom"
              :class="{ on: !HAIR_COLORS.includes(doll.hairColor) }"
              :style="HAIR_COLORS.includes(doll.hairColor) ? {} : { background: doll.hairColor }"
              title="Custom colour"
            >
              <input
                type="color"
                aria-label="Custom hair colour"
                :value="doll.hairColor"
                :disabled="off(k)"
                @input="set(k, ($event.target as HTMLInputElement).value)"
              >
              <AppIcon
                name="plus"
                :size="14"
              />
            </label>
          </template>
          <template v-else-if="isOpt(k)">
            <button
              v-for="o in thumbs[k]"
              :key="o.v"
              type="button"
              class="thumb"
              :class="{ tall: BODY.includes(k) }"
              :aria-pressed="doll[k] === o.v"
              :disabled="off(k)"
              @click="set(k, o.v)"
            >
              <img
                :src="o.src"
                alt=""
              >
              <span>{{ nice(o.v) }}</span>
            </button>
          </template>
        </div>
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
    </div>
  </div>
</template>
