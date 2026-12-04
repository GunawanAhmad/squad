// Shapes of the Go API (handlers.go).
import type { Avatar } from './avatar';
// A reply's state: the speaker's avatar pulses while it is thinking.
export type PortraitState = 'idle' | 'thinking' | 'talking';
// The speaker id for the user in rooms and fact provenance.
export const USER_SPEAKER = 'me';
export interface Character {
  id: string; name: string; model: string;
  effectiveModel: string; // the model a turn would use now (model when it is available)
  discretion: number; // 0-10, how much the character shares about you in a room
  custom: boolean; // made in the app: editable and deletable (shipped agents are not)
  marketplace: boolean; // installed from the marketplace: can be uninstalled
  daily: boolean; // keeps the day: daily thread, check-ins, Today panel
  coding?: boolean; // a coder: takes coding tasks in a project folder
  job?: Job;
  ui: {
    tagline: string; description: string; accentColor: string; selectLine: string;
    avatar?: Avatar; // the Notionists face; a stable one is derived from the id when missing
    stats: { label: string; value: number }[]; // value out of 10
  };
}
export interface Job { title: string; description: string }
// A job preset with its abilities expanded to tools (GET /api/jobs).
export interface JobPreset extends Job { id: string; abilities: string[]; tools: string[] }
// A marketplace listing (marketplace.go).
export type MarketAgent = Character & { installed: boolean };
// The editable part of a new character (handlers_characters.go charDraft).
export interface CharacterDraft {
  name: string; tagline: string; description: string; selectLine: string; accentColor: string;
  persona: string; job: Job; discretion: number; tools: string[]; model: string;
  stats: { label: string; value: number }[];
  avatar: Avatar;
}
export interface ToolCall { name: string; args: string; id?: number }
// An 'error' row is a failed turn: content is the error, retry the text to resend.
export interface Message {
  role: 'user' | 'assistant' | 'error'; content: string; tools?: ToolCall[];
  at?: string; speaker?: string; stopped?: boolean; retry?: string;
}

// preview is the thread's first user message.
export interface Conversation { id: string; characterId: string; createdAt: string; updatedAt: string; day?: string; preview?: string }

// A group conversation (handlers_rooms.go). Members are character ids; you are
// always in it but never listed.
// session is the current session number; older ones (0..session-1) stay readable.
export interface Room { id: string; name: string; kind: 'social' | 'project'; members: string[]; session: number; createdAt: string }

// One row from GET /api/conversations/{id}/messages.
export interface StoredMessage {
  id: number;
  role: 'user' | 'assistant' | 'tool' | 'trigger';
  content: string;
  speaker?: string; // who said it in a room: a character id or 'me'
  createdAt: string;
  toolCalls?: { id: string; name: string; arguments: string }[];
  toolCallId?: string;
  runId?: number;
}

// The pre-server chat saved in localStorage, imported once.
export interface LegacyChat { sessionId: string; messages: Message[]; model?: string }

export type StreamEvent =
  | { type: 'text'; delta: string }
  | { type: 'tool'; name: string; args: string; id?: number }
  | { type: 'error'; message: string }
  | { type: 'speaker'; name: string } // room: a new character bubble starts
  | { type: 'task'; data: import('./coding').RawEvent } // a coding task's feed (coding/engine.go)
  | { type: 'done'; runId?: number; userMessageId?: number; assistantMessageId?: number; taskId?: number };

// Phase 1: the daily loop (handlers_records.go, handlers_due.go).
export interface Task {
  id: number; title: string; notes: string; status: 'open' | 'done' | 'dropped';
  plannedOn?: string; dueOn?: string; timesMoved: number;
  completedAt?: string; updatedAt: string; toolCallId?: number;
  projectId?: number;
}
export interface Activity {
  id: number; day: string; description: string; minutes?: number;
  createdAt: string; toolCallId?: number; projectId?: number;
}
export interface Reminder {
  id: number; text: string; remindAt: string; localTime: string; status: string;
  repeat?: string; firedAt?: string; toolCallId?: number;
}
export interface AssistantSettings {
  tz: string; dayStartsAt: string; morningAt: string; eveningAt: string; jobsModel: string; defaultModel: string;
  disabledAgents: string[];
}

// GET /api/models: each agent's status, the models it offers, and the resolved
// default and jobs choices (/api/models).
export interface ModelsInfo {
  agents: { name: string; status: 'ok' | 'signed_out' | 'missing' | 'error' | 'disabled'; detail: string; signIn: string }[];
  models: { id: string; name: string; agent: string }[];
  defaultModel: string; jobsModel: string; detectedAt: string;
}
export interface DueResult {
  day: string; conversationId: string;
  reminders: { id: number; text: string; at: string; missed: boolean }[];
  checkin: string; busy: boolean;
}

// Memory screen (handlers_memory.go).
export interface Fact {
  id: number; text: string; category: string; core: boolean;
  status: 'active' | 'superseded' | 'forgotten';
  sourceKind: string; validFrom: string; validTo?: string;
  about: string; toldBy?: string; // who it is about (an id or 'me') and who said it
  supersededBy?: number; sourceMessageId?: number; useCount: number; createdAt: string;
}
export interface MemoryHit {
  id: number; conversationId: string; characterId: string; role: string;
  content: string; day: string; createdAt: string;
}
