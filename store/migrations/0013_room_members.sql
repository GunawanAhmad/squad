-- Room membership is a row per member, with when they joined and left: a
-- newcomer's copy of the room starts at joined_at, and a member that leaves
-- keeps its copy. Rooms gain a kind: social rooms need two characters, project
-- rooms one, and the Rooms list hides project rooms.
CREATE TABLE room_members (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  room_id text NOT NULL REFERENCES rooms(id),
  character_id text NOT NULL,
  joined_at timestamptz NOT NULL DEFAULT now(),
  left_at timestamptz
);
CREATE UNIQUE INDEX room_members_current ON room_members (room_id, character_id) WHERE left_at IS NULL;

INSERT INTO room_members (room_id, character_id, joined_at)
SELECT r.id, m.character_id, r.created_at
FROM rooms r
CROSS JOIN LATERAL unnest(r.members) WITH ORDINALITY AS m(character_id, ord)
ORDER BY r.id, m.ord;

ALTER TABLE rooms DROP COLUMN members;
ALTER TABLE rooms ADD COLUMN kind text NOT NULL DEFAULT 'social' CHECK (kind IN ('social', 'project'));
