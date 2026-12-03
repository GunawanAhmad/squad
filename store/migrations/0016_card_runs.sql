-- A non-coding worker's step is a card run: a background turn in its own
-- conversation (card_run:<id>), not a coding task and not a room. The run's
-- status and thread belong here; the board's append-only card_events carry the
-- run_started/run_finished events through run_id.
CREATE TABLE card_runs (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  card_id bigint NOT NULL REFERENCES cards(id),
  character_id text NOT NULL,
  conversation_id text NOT NULL,               -- card_run:<id>
  status text NOT NULL DEFAULT 'running' CHECK (status IN ('running', 'done', 'failed', 'stopped')),
  summary text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now(),
  ended_at timestamptz
);
CREATE UNIQUE INDEX card_runs_one_running ON card_runs (card_id) WHERE status = 'running';
CREATE INDEX card_runs_card ON card_runs (card_id, id);

ALTER TABLE card_events ADD COLUMN run_id bigint REFERENCES card_runs(id);
CREATE INDEX card_events_run ON card_events (run_id, kind);
