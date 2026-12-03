-- Projects become a first-class thing: a project owns a room, and an optional
-- folder where its coders work. The coding tables carry no data worth keeping
-- (nobody uses the app yet), so they are dropped and recreated; messages,
-- facts and daily data stay.
DROP TABLE IF EXISTS code_approvals, code_events, code_turns, code_tasks, code_projects;

CREATE TABLE projects (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  room_id text NOT NULL REFERENCES rooms(id),
  path text,                                   -- absolute, symlinks resolved; NULL = no folder
  is_git boolean NOT NULL DEFAULT false,
  default_mode text NOT NULL DEFAULT 'direct', -- direct | isolated
  auto_approve boolean NOT NULL DEFAULT false,
  created_at timestamptz NOT NULL DEFAULT now(),
  deleted_at timestamptz
);
CREATE UNIQUE INDEX projects_path ON projects (path) WHERE path IS NOT NULL AND deleted_at IS NULL;

CREATE TABLE code_tasks (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  character_id text NOT NULL,
  conversation_id text NOT NULL,               -- the task's own thread: task:<id>
  project_id bigint NOT NULL REFERENCES projects(id),
  mode text NOT NULL,                          -- direct | isolated
  status text NOT NULL DEFAULT 'open',         -- open | done | closed | failed
  goal text NOT NULL,
  agent text NOT NULL DEFAULT '', model text NOT NULL DEFAULT '',
  session_id text NOT NULL DEFAULT '',         -- the agent's ACP session, for resume
  cwd text NOT NULL DEFAULT '',
  branch text NOT NULL DEFAULT '', base_commit text NOT NULL DEFAULT '', worktree_path text NOT NULL DEFAULT '',
  summary text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now(),
  started_at timestamptz,                      -- claimed to start; NULL = waiting
  ended_at timestamptz
);
CREATE UNIQUE INDEX code_tasks_open_per_coder ON code_tasks (project_id, character_id) WHERE status = 'open';
CREATE UNIQUE INDEX code_tasks_open_direct_per_project ON code_tasks (project_id) WHERE status = 'open' AND mode = 'direct';

CREATE TABLE code_turns (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  task_id bigint NOT NULL REFERENCES code_tasks(id),
  run_id bigint REFERENCES runs(id),
  before_commit text NOT NULL,
  after_commit text NOT NULL DEFAULT '',
  undone_at timestamptz
);
CREATE INDEX code_turns_task ON code_turns (task_id);

CREATE TABLE code_events (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  task_id bigint NOT NULL REFERENCES code_tasks(id),
  turn_id bigint REFERENCES code_turns(id),
  kind text NOT NULL,                          -- tool_call | tool_update | approval | notice | ...
  tool_call_id text NOT NULL DEFAULT '',
  payload jsonb NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX code_events_task ON code_events (task_id);

CREATE TABLE code_approvals (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  task_id bigint NOT NULL REFERENCES code_tasks(id),
  tool_call_id text NOT NULL DEFAULT '',
  request jsonb NOT NULL,
  status text NOT NULL DEFAULT 'pending',      -- pending | allowed | rejected | cancelled | stale
  decided_by text NOT NULL DEFAULT '',         -- policy | user
  created_at timestamptz NOT NULL DEFAULT now(),
  decided_at timestamptz
);
CREATE INDEX code_approvals_task ON code_approvals (task_id);
