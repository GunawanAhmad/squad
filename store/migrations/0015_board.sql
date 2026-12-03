-- The board: columns are the workflow, cards are work items, and card_events
-- is the append-only record of every move, assignment, result, stall and run.
-- A card's coding task points back through code_tasks.card_id. Existing live
-- projects get the default four columns; new projects get them in the same
-- transaction that creates the project (store/projects.go).
CREATE TABLE board_columns (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  project_id bigint NOT NULL REFERENCES projects(id),
  name text NOT NULL,
  position int NOT NULL,
  default_owner text,                          -- NULL = keep the card's assignee
  gate boolean NOT NULL DEFAULT false,         -- waits for the user
  created_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE (project_id, position),
  UNIQUE (id, project_id)                      -- lets cards reference both together
);

CREATE TABLE cards (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  project_id bigint NOT NULL REFERENCES projects(id),
  column_id bigint NOT NULL,
  title text NOT NULL,
  description text NOT NULL DEFAULT '',
  assignee text NOT NULL,
  state text NOT NULL DEFAULT 'idle' CHECK (state IN ('idle', 'queued', 'working', 'stalled')),
  state_reason text NOT NULL DEFAULT '',
  stall_code text NOT NULL DEFAULT '',
  queued_at timestamptz,
  created_by text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  deleted_at timestamptz,
  FOREIGN KEY (column_id, project_id) REFERENCES board_columns (id, project_id)
);
CREATE INDEX cards_project ON cards (project_id, column_id) WHERE deleted_at IS NULL;
CREATE INDEX cards_state ON cards (state) WHERE deleted_at IS NULL;

ALTER TABLE code_tasks ADD COLUMN card_id bigint REFERENCES cards(id);
CREATE INDEX code_tasks_card ON code_tasks (card_id);

CREATE TABLE card_events (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  card_id bigint NOT NULL REFERENCES cards(id),
  kind text NOT NULL,
  actor text NOT NULL DEFAULT '',              -- me | a character id | system
  character_id text NOT NULL DEFAULT '',       -- the worker for a run event
  from_column_id bigint REFERENCES board_columns(id),
  to_column_id bigint REFERENCES board_columns(id),
  from_assignee text NOT NULL DEFAULT '',
  to_assignee text NOT NULL DEFAULT '',
  task_id bigint REFERENCES code_tasks(id),
  note text NOT NULL DEFAULT '',
  payload jsonb NOT NULL DEFAULT '{}',
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX card_events_card ON card_events (card_id, id);
CREATE INDEX card_events_task ON card_events (task_id, kind);

INSERT INTO board_columns (project_id, name, position, gate)
SELECT p.id, v.name, v.position, v.gate
FROM projects p
CROSS JOIN (VALUES
  ('To do', 0, false),
  ('Doing', 1, false),
  ('Sign off', 2, true),
  ('Done', 3, false)
) AS v(name, position, gate)
WHERE p.deleted_at IS NULL;
