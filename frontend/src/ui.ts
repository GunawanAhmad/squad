import { reactive, shallowRef } from 'vue';

// One feedback channel for the whole app: short toasts for results and errors,
// and one confirm dialog in place of window.confirm (AppDialogs renders both).
export interface Toast { id: number; text: string; kind: 'info' | 'error'; action?: { label: string; run: () => void } }
export const toasts = reactive<Toast[]>([]);
let nextId = 0;

export function toast(text: string, kind: Toast['kind'] = 'info', action?: Toast['action']) {
  const id = ++nextId;
  toasts.push({ id, text, kind, action });
  if (toasts.length > 4) toasts.shift();
  setTimeout(() => dismiss(id), kind === 'error' ? 9000 : 5000);
}

export function dismiss(id: number) {
  const i = toasts.findIndex((t) => t.id === id);
  if (i >= 0) toasts.splice(i, 1);
}

export const errorToast = (err: unknown) => toast((err as Error).message || String(err), 'error');

export interface Ask { title: string; body?: string; confirm: string; danger?: boolean }
export const asking = shallowRef<(Ask & { resolve: (ok: boolean) => void }) | null>(null);

export function ask(a: Ask): Promise<boolean> {
  asking.value?.resolve(false);
  return new Promise((resolve) => { asking.value = { ...a, resolve }; });
}
