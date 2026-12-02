import { reactive } from 'vue';
import { api } from './api';

// Coding tasks (coding/api.go): projects, the folder browser, a task's feed,
// approvals, turn diffs and undo.

export type Mode = 'direct' | 'isolated';
export interface Project { id: number; name: string; path: string; defaultMode: Mode; isGit: boolean; autoApprove: boolean }
export interface DirListing { path: string; parent: string; dirs: { name: string; git: boolean }[] }
export interface AgentStatus { signedIn: boolean; signIn: string }
export interface CodingStatus { srt: boolean; opencode: AgentStatus; claude: AgentStatus }
export interface UndoFile { path: string; byAgent: boolean }

// One tool call on the task card: the agent's tool_call, updated in place.
export interface ToolItem {
  id: string; kind: string; title: string; status: string;
  diffs: { path: string; oldText: string | null; newText: string }[];
  output: string; exitCode?: number; command?: string;
}
export interface PendingApproval { id: number; toolCallId: string; title: string; kind: string; command?: string; paths: string[] }
export interface TurnInfo { id: number; done: boolean; undone: boolean; changed?: number }
export interface TaskState {
  id: number; goal: string; mode: string; projectId: number; status: string; summary: string;
  tools: ToolItem[]; approvals: PendingApproval[]; turns: TurnInfo[]; notices: string[];
  // A turn is running on the server (it outlives the chat's stream), and when
  // it last did anything (ms; 0 when unknown).
  running: boolean; activeAt: number;
}

export const listProjects = () => api<Project[]>('/api/coding/projects');
export const addProject = (p: { path: string; name: string; defaultMode: Mode }) =>
  api<Project>('/api/coding/projects', { method: 'POST', body: JSON.stringify(p) });
export const setAutoApprove = (id: number, on: boolean) =>
  api<void>(`/api/coding/projects/${id}`, { method: 'PATCH', body: JSON.stringify({ autoApprove: on }) });
export const removeProject = (id: number) => api<void>(`/api/coding/projects/${id}`, { method: 'DELETE' });
export const projectReadList = (id: number) => api<{ read: string[] }>(`/api/coding/projects/${id}/policy`);
export const listDirs = (path: string, hidden = false) =>
  api<DirListing>(`/api/coding/dirs?path=${encodeURIComponent(path)}${hidden ? '&hidden=1' : ''}`);
export const codingStatus = () => api<CodingStatus>('/api/coding/status');
export const decide = (approvalId: number, choice: 'allow' | 'allow_task' | 'reject') =>
  api<void>(`/api/coding/approvals/${approvalId}`, { method: 'POST', body: JSON.stringify({ choice }) });
export const stopTask = (id: number) => api<void>(`/api/coding/tasks/${id}/stop`, { method: 'POST' });
export const closeTask = (id: number) => api<void>(`/api/coding/tasks/${id}/close`, { method: 'POST' });
export async function turnDiff(turnId: number): Promise<string> {
  const res = await fetch(`/api/coding/turns/${turnId}/diff`);
  if (!res.ok) throw new Error((await res.text()).trim() || res.statusText);
  return res.text();
}
export const undoPreview = (turnId: number) => api<UndoFile[]>(`/api/coding/turns/${turnId}/undo`);
export const undoTurn = (turnId: number, paths: string[]) =>
  api<{ restored: string[] | null; skipped: string[] | null }>(`/api/coding/turns/${turnId}/undo`, { method: 'POST', body: JSON.stringify({ paths }) });

// What the server sends (stored events and live "task" stream events share it).
export interface RawEvent { kind: string; toolCallId?: string; turnId?: number | null; payload: Record<string, unknown> }
interface OpenTaskResponse {
  task: { id: number; goal: string; mode: string; projectId: number; status: string; summary: string };
  events: RawEvent[];
  approvals: { id: number; toolCallId: string; request: Record<string, unknown> }[];
  turns: TurnInfo[];
  running: boolean; activeAt?: string;
}

export async function openTask(conversationId: string): Promise<TaskState | null> {
  const res = await api<OpenTaskResponse | undefined>(`/api/coding/tasks/open?conversation=${encodeURIComponent(conversationId)}`);
  return res ? taskState(res) : null;
}

// getTask is one task in any state: a reopened chat follows a running turn with it.
export const getTask = async (id: number) => taskState(await api<OpenTaskResponse>(`/api/coding/tasks/${id}`));

function taskState(res: OpenTaskResponse): TaskState {
  const state: TaskState = reactive({
    ...res.task, tools: [], approvals: [], turns: res.turns, notices: [],
    running: res.running, activeAt: res.activeAt ? Date.parse(res.activeAt) : 0,
  });
  for (const e of res.events) applyEvent(state, e, false);
  state.approvals = res.approvals.map((a) => approvalFrom(a.id, a.toolCallId, a.request));
  return state;
}

function str(v: unknown): string { return typeof v === 'string' ? v : ''; }

function approvalFrom(id: number, toolCallId: string, call: Record<string, unknown>): PendingApproval {
  const raw = (call.rawInput ?? {}) as Record<string, unknown>;
  const locations = (call.locations ?? []) as { path: string }[];
  return {
    id, toolCallId, title: str(call.title), kind: str(call.kind),
    command: str(raw.command) || undefined,
    paths: locations.map((l) => l.path),
  };
}

// applyEvent folds one feed event into the card. live is false while
// replaying stored events, so approvals come only from the pending list.
export function applyEvent(state: TaskState, e: RawEvent, live = true) {
  const p = e.payload ?? {};
  switch (e.kind) {
    case 'tool_call':
    case 'tool_update': {
      const id = e.toolCallId ?? str(p.toolCallId);
      let item = state.tools.find((t) => t.id === id);
      if (!item) {
        item = { id, kind: 'other', title: '', status: 'pending', diffs: [], output: '' };
        state.tools.push(item);
      }
      if (str(p.kind)) item.kind = str(p.kind);
      if (str(p.title)) item.title = str(p.title);
      if (str(p.status)) item.status = str(p.status);
      const raw = (p.rawInput ?? {}) as Record<string, unknown>;
      if (str(raw.command)) item.command = str(raw.command);
      for (const c of (p.content ?? []) as Record<string, unknown>[]) {
        if (c.type === 'diff') {
          item.diffs = item.diffs.filter((d) => d.path !== c.path);
          item.diffs.push({ path: str(c.path), oldText: (c.oldText as string | null) ?? null, newText: str(c.newText) });
        } else if (c.type === 'content') {
          const inner = (c.content ?? {}) as Record<string, unknown>;
          if (str(inner.text)) item.output = str(inner.text);
        }
      }
      const out = (p.rawOutput ?? {}) as Record<string, unknown>;
      if (str(out.output)) item.output = str(out.output);
      const meta = (out.metadata ?? {}) as Record<string, unknown>;
      if (typeof meta.exit === 'number') item.exitCode = meta.exit;
      break;
    }
    case 'approval':
      if (live && !state.approvals.some((a) => a.id === Number(p.approvalId))) {
        state.approvals.push(approvalFrom(Number(p.approvalId), e.toolCallId ?? '', (p.toolCall ?? {}) as Record<string, unknown>));
      }
      break;
    case 'approval_done':
      state.approvals = state.approvals.filter((a) => a.id !== Number(p.approvalId));
      break;
    case 'turn_done': {
      const id = Number(p.turnId);
      const turn = state.turns.find((t) => t.id === id);
      if (turn) Object.assign(turn, { done: true, changed: Number(p.changed) });
      else state.turns.push({ id, done: true, undone: false, changed: Number(p.changed) });
      break;
    }
    case 'notice':
      if (!state.notices.includes(str(p.text))) state.notices.push(str(p.text));
      break;
    case 'task_end':
      state.status = str(p.status);
      state.summary = str(p.summary);
      state.approvals = [];
      break;
  }
}
