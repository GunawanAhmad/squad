import { api } from './api';
import type { Room } from './types';

// Office projects (projects/api.go): a room, an optional folder, its members
// and its tasks. "Project" here never means the daily assistant's area.

export interface Project {
  id: number;
  name: string;
  path: string; // '' when the project has no folder
  isGit: boolean;
  autoApprove: boolean;
  createdAt: string;
  room: Room;
}

export interface DirListing { path: string; parent: string; dirs: { name: string; git: boolean }[] }

export interface ProjectTask {
  id: number;
  goal: string;
  mode: string;
  projectId: number;
  status: string;
  summary: string;
  createdAt: string;
  conversationId: string;
  characterId: string;
}

export const listProjects = () => api<Project[]>('/api/projects');

export const getProject = (id: number) => api<Project>(`/api/projects/${id}`);

export const createProject = (p: { name: string; path?: string; members: string[] }) =>
  api<Project>('/api/projects', { method: 'POST', body: JSON.stringify(p) });

export const updateProject = (id: number, p: { name?: string; autoApprove?: boolean }) =>
  api<Project>(`/api/projects/${id}`, { method: 'PATCH', body: JSON.stringify(p) });

export const deleteProject = (id: number) => api<void>(`/api/projects/${id}`, { method: 'DELETE' });

export const addProjectMember = (id: number, characterId: string) =>
  api<Project>(`/api/projects/${id}/members`, { method: 'POST', body: JSON.stringify({ characterId }) });

export const removeProjectMember = (id: number, characterId: string) =>
  api<Project>(`/api/projects/${id}/members/${characterId}`, { method: 'DELETE' });

export const listProjectTasks = (id: number) => api<ProjectTask[]>(`/api/projects/${id}/tasks`);

export const listDirs = (path: string, hidden = false) =>
  api<DirListing>(`/api/projects/dirs?path=${encodeURIComponent(path)}${hidden ? '&hidden=1' : ''}`);
