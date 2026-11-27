-- Deleting a character or a room hides it instead of dropping the row: memory
-- is keyed by character id, so an id must never be handed out again, and each
-- room member keeps its copies the way it keeps an old 1:1 chat.
ALTER TABLE characters ADD COLUMN deleted_at timestamptz;
ALTER TABLE rooms ADD COLUMN deleted_at timestamptz;
