import { USER_SPEAKER, type Character } from './types';

// The three discretion bands the room share gate uses (README "Discretion").
export function discretionBand(n: number) {
  if (n <= 3) return 'Shares freely unless something is obviously private';
  if (n <= 7) return 'Keeps your health, money, relationships and confidences to itself';
  return "Doesn't repeat what you told it and points others to you";
}

export const fmtTime = (iso: string) => new Date(iso).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });

// A "2026-11-25" day string, read as a local date (not UTC midnight).
export const fmtDay = (day: string) =>
  new Date(day.length === 10 ? day + 'T00:00' : day).toLocaleDateString([], { weekday: 'short', day: 'numeric', month: 'short' });

export const fmtWhen = (iso: string) =>
  new Date(iso).toLocaleString([], { day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit' });

// Who an id is, for people: "you" for the user, a name for a character.
export function nameOf(chars: Character[], id: string | undefined) {
  if (!id || id === USER_SPEAKER) return 'you';
  return chars.find((c) => c.id === id)?.name ?? id;
}
