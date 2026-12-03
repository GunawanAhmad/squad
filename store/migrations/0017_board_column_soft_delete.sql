-- A column that any card has passed through is referenced by cards and by the
-- append-only card_events, so deleting the row would break the record. Delete
-- a column softly instead: it leaves every board read, and its negative
-- position frees the unique (project_id, position) slot.
ALTER TABLE board_columns ADD COLUMN deleted_at timestamptz;
CREATE INDEX board_columns_project_active ON board_columns (project_id, position) WHERE deleted_at IS NULL;
