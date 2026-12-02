-- Coding characters: folders the user registered, the tasks a coder works on
-- in them, each task's turns (shadow snapshots before and after), the agent's
-- tool activity, and the approvals the user answered. Code-prefixed because
-- the daily routine already owns projects and tasks.
CREATE TABLE code_projects (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  name text NOT NULL,
  path text NOT NULL,                          -- absolute, symlinks resolved
  default_mode text NOT NULL DEFAULT 'direct', -- direct | isolated
  is_git boolean NOT NULL DEFAULT false,
  created_at timestamptz NOT NULL DEFAULT now(),
  removed_at timestamptz
);
CREATE UNIQUE INDEX code_projects_path ON code_projects (path) WHERE removed_at IS NULL;

CREATE TABLE code_tasks (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  character_id text NOT NULL,
  conversation_id text NOT NULL,
  project_id bigint NOT NULL REFERENCES code_projects(id),
  mode text NOT NULL,                          -- direct | isolated
  status text NOT NULL DEFAULT 'open',         -- open | done | closed | failed
  goal text NOT NULL,
  agent text NOT NULL DEFAULT '', model text NOT NULL DEFAULT '',
  session_id text NOT NULL DEFAULT '',         -- the agent's ACP session, for resume
  cwd text NOT NULL DEFAULT '',
  branch text NOT NULL DEFAULT '', base_commit text NOT NULL DEFAULT '', worktree_path text NOT NULL DEFAULT '',
  summary text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now(),
  ended_at timestamptz
);
CREATE UNIQUE INDEX code_tasks_open_per_conversation ON code_tasks (conversation_id) WHERE status = 'open';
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
