import { nextTick, ref, watchEffect } from 'vue';

export type Theme = 'dark' | 'light';

// Saved choice wins; otherwise follow the OS on first visit, light when it has no preference.
const saved = localStorage.getItem('theme');
export const theme = ref<Theme>(
  saved === 'light' || saved === 'dark' ? saved : matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light',
);

watchEffect(() => {
  document.documentElement.dataset.theme = theme.value;
  try { localStorage.setItem('theme', theme.value); } catch {}
});

// Crossfades the whole page; browsers without View Transitions, or with reduced motion, just switch.
export function toggleTheme() {
  const flip = () => { theme.value = theme.value === 'dark' ? 'light' : 'dark'; return nextTick(); };
  if (!document.startViewTransition || matchMedia('(prefers-reduced-motion: reduce)').matches) return void flip();
  document.startViewTransition(flip);
}
