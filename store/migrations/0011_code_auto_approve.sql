-- Auto mode: a project's tasks run commands without asking. The sandbox still
-- bounds what they can touch, and every turn can still be undone.
ALTER TABLE code_projects ADD COLUMN auto_approve boolean NOT NULL DEFAULT false;
