// Character avatars drawn with DiceBear's Notionists style (design by Zoish,
// CC0 1.0; see CREDITS.md). Every part is stored as an explicit pick, so a
// saved avatar never changes with DiceBear's random seeding.
import { createAvatar } from '@dicebear/core';
import * as notionists from '@dicebear/notionists';

// The schema is loosely typed JSON Schema: each part is an array of enum strings.
const props = notionists.schema.properties as Record<string, { items?: { enum?: string[] } } | undefined>;
const variants = (k: string) => [...(props[k]?.items?.enum ?? [])].sort();

// The parts a character picks; the optional ones can also be 'none'.
export const PARTS = {
  hair: variants('hair'), eyes: variants('eyes'), brows: variants('brows'), nose: variants('nose'), lips: variants('lips'),
  beard: ['none', ...variants('beard')], glasses: ['none', ...variants('glasses')],
  body: variants('body'), bodyIcon: ['none', ...variants('bodyIcon')], gesture: ['none', ...variants('gesture')],
};
export type Part = keyof typeof PARTS;
export type Avatar = Record<Part, string>;
const OPTIONAL: Part[] = ['beard', 'glasses', 'bodyIcon', 'gesture'];

// Pick every part with rand (0 ≤ n < 1). Optional parts show up about as
// often as DiceBear's own defaults have them.
const ODDS: Partial<Record<Part, number>> = { beard: 0.15, glasses: 0.25, bodyIcon: 0.4, gesture: 0.15 };
export function randomAvatar(rand: () => number = Math.random, keep: Partial<Avatar> = {}): Avatar {
  const pick = (k: Part) => {
    const opts = PARTS[k].filter((v) => v !== 'none');
    if (OPTIONAL.includes(k) && rand() >= ODDS[k]!) return 'none';
    return opts[Math.floor(rand() * opts.length)]!;
  };
  return Object.fromEntries((Object.keys(PARTS) as Part[]).map((k) => [k, keep[k] ?? pick(k)])) as Avatar;
}

// A stable avatar for a character that never picked one (made before avatars).
export function avatarFor(id: string): Avatar {
  let h = 2166136261;
  for (const ch of id) h = Math.imul(h ^ ch.charCodeAt(0), 16777619);
  return randomAvatar(() => {
    h = Math.imul(h ^ (h >>> 15), 2246822507) ^ Math.imul(h ^ (h >>> 13), 3266489909);
    return ((h ^= h >>> 16) >>> 0) / 4294967296;
  });
}

// Saved data comes from the server or a hand-edited file: keep known values, fill the rest from fallback.
export function normalizeAvatar(raw: unknown, fallback: Avatar): Avatar {
  const r = (raw && typeof raw === 'object' ? raw : {}) as Record<string, unknown>;
  return Object.fromEntries((Object.keys(PARTS) as Part[]).map((k) =>
    [k, PARTS[k].includes(r[k] as string) ? r[k] : fallback[k]])) as Avatar;
}

// The tile behind the line drawing: a pastel of the accent, so black lines stay legible.
function tint(accent: string) {
  const m = /^#([0-9a-f]{6})$/i.exec(accent);
  if (!m) return 'e6e6ee';
  return [0, 2, 4].map((i) => Math.round(parseInt(m[1]!.slice(i, i + 2), 16) * 0.35 + 255 * 0.65).toString(16).padStart(2, '0')).join('');
}

export function avatarURL(a: Avatar, accent: string) {
  const opts: Record<string, unknown> = { backgroundColor: [tint(accent)] };
  for (const k of Object.keys(PARTS) as Part[]) {
    const none = a[k] === 'none';
    opts[k] = none ? [] : [a[k]];
    if (OPTIONAL.includes(k)) opts[`${k}Probability`] = none ? 0 : 100;
  }
  return createAvatar(notionists, opts as notionists.Options).toDataUri();
}
