import { api } from './api';
import type { ProjectTask } from './projects';

// The project board (projects/board.go). A card is one task; card events are
// the append-only history. "Needs you" is gate cards, stalled cards and cards
// waiting on a coding approval.

export interface BoardColumn {
  id: number;
  name: string;
  position: number;
  defaultOwner: string; // '' means keep the card's assignee
  gate: boolean;
  isFirst: boolean;
  isLast: boolean;
  work: boolean;
}

export interface CardResult {
  eventId: number;
  kind: 'result' | 'send_back';
  text: string;
  author: string;
  authorName: string;
  taskId?: number | null;
  createdAt: string;
}

export interface BoardCard {
  id: number;
  projectId: number;
  columnId: number;
  title: string;
  description: string;
  assignee: string;
  assigneeName: string;
  state: 'idle' | 'queued' | 'working' | 'stalled';
  stateReason: string;
  stallCode: string;
  needsApproval: boolean;
  latestResult: CardResult | null;
  latestTaskId: number;
  latestTaskOpen: boolean;
  latestTaskRunning: boolean;
  createdAt: string;
  updatedAt: string;
}

export interface Board {
  projectId: number;
  columns: BoardColumn[];
  cards: BoardCard[];
  needsYou: number;
}

export interface CardEvent {
  id: number;
  kind: string;
  actor: string;
  actorName: string;
  characterId: string;
  characterName: string;
  fromColumnId: number | null;
  toColumnId: number | null;
  fromAssignee: string;
  toAssignee: string;
  taskId: number | null;
  note: string;
  createdAt: string;
}

export interface CardRun {
  id: number;
  cardId: number;
  characterId: string;
  characterName: string;
  conversationId: string;
  status: 'running' | 'done' | 'failed' | 'stopped';
  summary: string;
  createdAt: string;
  endedAt: string | null;
}

export interface CardDetail extends BoardCard {
  results: CardResult[];
  events: CardEvent[];
  tasks: ProjectTask[];
  runs: CardRun[];
  latestRun: CardRun | null;
}

export interface Needs {
  total: number;
  projects: { id: number; name: string; needsYou: number }[];
}

export interface NewCard {
  title: string;
  description: string;
  columnId: number;
  assignee: string;
}

export const getBoard = (projectId: number) => api<Board>(`/api/projects/${projectId}/board`);

export const createCard = (projectId: number, card: NewCard) =>
  api<CardDetail>(`/api/projects/${projectId}/cards`, { method: 'POST', body: JSON.stringify(card) });

export const getCard = (id: number) => api<CardDetail>(`/api/cards/${id}`);

export const getCardRun = (id: number) =>
  api<{ run: CardRun; card: CardDetail }>(`/api/card-runs/${id}`);

export const updateCard = (id: number, patch: { title?: string; description?: string; columnId?: number; assignee?: string }) =>
  api<CardDetail>(`/api/cards/${id}`, { method: 'PATCH', body: JSON.stringify(patch) });

export const deleteCard = (id: number) => api<void>(`/api/cards/${id}`, { method: 'DELETE' });

export const retryCard = (id: number) =>
  api<CardDetail>(`/api/cards/${id}/retry`, { method: 'POST' });

export const createColumn = (projectId: number, name: string) =>
  api<BoardColumn>(`/api/projects/${projectId}/columns`, { method: 'POST', body: JSON.stringify({ name }) });

export const updateColumn = (id: number, patch: { name?: string; defaultOwner?: string; gate?: boolean }) =>
  api<BoardColumn>(`/api/board/columns/${id}`, { method: 'PATCH', body: JSON.stringify(patch) });

export const deleteColumn = (id: number) => api<void>(`/api/board/columns/${id}`, { method: 'DELETE' });

export const orderColumns = (projectId: number, ids: number[]) =>
  api<BoardColumn[]>(`/api/projects/${projectId}/columns/order`, { method: 'POST', body: JSON.stringify({ ids }) });

export const getNeeds = () => api<Needs>('/api/board/needs');
