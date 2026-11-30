import { ref, watchEffect } from 'vue';

export type Theme = 'dark' | 'light';

// Saved choice wins; otherwise follow the OS on first visit.
const saved = localStorage.getItem('theme');
export const theme = ref<Theme>(
  saved === 'light' || saved === 'dark' ? saved : matchMedia('(prefers-color-scheme: light)').matches ? 'light' : 'dark',
);

watchEffect(() => {
  document.documentElement.dataset.theme = theme.value;
  try { localStorage.setItem('theme', theme.value); } catch {}
});
