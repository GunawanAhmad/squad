import { reactive } from 'vue';
import { api } from './api';
import { play } from './audio';
import { toast } from './ui';
import type { DueResult, StoredMessage } from './types';

// The Assistant's day runs off this poll wherever the user is in the app. The
// server decides what is due (a check-in, a reminder, a day to close) and
// records it, so two tabs or a missed poll never fire anything twice.
const POLL_MS = 60_000;
const SEEN_KEY = 'seen:assistant';

export const daily = reactive({
  due: null as DueResult | null,
  tick: 0, // bumps after each poll; the open Assistant chat syncs on it
  unread: 0, // Assistant messages since the user last had its chat open
  viewing: false, // the Assistant's chat is on screen
  permission: (typeof Notification === 'undefined' ? 'unsupported' : Notification.permission) as NotificationPermission | 'unsupported',
});

let openAssistant = () => {};
let polling = false;
let notified = -1; // newest message id already announced; -1 until the first count

export function startDaily(open: () => void) {
  openAssistant = open;
  void poll();
  window.setInterval(() => { void poll(); }, POLL_MS);
  document.addEventListener('visibilitychange', () => { if (!document.hidden) void poll(); });
}

// fetchDue asks what is due and shows any reminders that came back. The open
// Assistant chat calls it too, so every reminder goes through here once.
export async function fetchDue(): Promise<DueResult> {
  const due = await api<DueResult>('/api/assistant/due');
  daily.due = due;
  if (due.reminders.length) play('arrive');
  for (const r of due.reminders) {
    const clock = new Date(r.at).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
    const when = r.missed ? `missed at ${clock}` : `at ${clock}`;
    notify('⏰ ' + r.text, when, true);
    toast(`⏰ ${r.text} (${when})`, 'info', daily.viewing ? undefined : { label: 'Open', run: openAssistant });
  }
  return due;
}

async function poll() {
  if (polling) return;
  polling = true;
  try {
    const due = await fetchDue();
    if (!daily.viewing && due.conversationId) await countUnread(due.conversationId);
    if (!due.conversationId) daily.unread = 0; // no daily agent installed
    daily.tick++;
  } catch (err) {
    console.warn('due poll failed:', err);
  } finally {
    polling = false;
  }
}

function seen(): { conv: string; id: number } | null {
  try { return JSON.parse(localStorage.getItem(SEEN_KEY) ?? 'null'); } catch { return null; }
}

// markSeen records how far the user has read today's thread.
export function markSeen(conv: string, id: number) {
  try { localStorage.setItem(SEEN_KEY, JSON.stringify({ conv, id })); } catch {}
  daily.unread = 0;
  notified = Math.max(notified, id);
}

async function countUnread(conv: string) {
  const s = seen();
  const after = s?.conv === conv ? s.id : 0; // a new day's thread is all unread
  const res = await api<{ messages: StoredMessage[] }>(`/api/conversations/${conv}/messages?after=${after}&limit=200`);
  const newest = res.messages.reduce((max, m) => Math.max(max, m.id), after);
  if (!s) return markSeen(conv, newest); // first run ever: nothing counts as new
  const fresh = res.messages.filter((m) => m.role === 'assistant' && m.content);
  daily.unread = fresh.length;
  const last = fresh.at(-1);
  if (notified < 0) notified = newest; // page load: the badge shows old unread, no sound
  if (last && last.id > notified) {
    notified = last.id;
    play('arrive');
    notify('Assistant', last.content, false);
    toast('Assistant: ' + clip(last.content), 'info', { label: 'Open', run: openAssistant });
  }
}

const clip = (s: string) => (s.length > 90 ? s.slice(0, 90) + '…' : s);

export async function askNotify() {
  if (daily.permission === 'unsupported') return;
  daily.permission = await Notification.requestPermission();
}

// notify shows an OS notification when the user allowed them: reminders always
// (force), messages only when the tab is hidden, since the app shows them.
export function notify(title: string, body: string, force: boolean) {
  if (daily.permission !== 'granted' || (!force && !document.hidden)) return;
  try {
    new Notification(title, { body: body.slice(0, 200), tag: 'assistant' });
  } catch {
    // Some browsers only allow notifications from a service worker.
  }
}
