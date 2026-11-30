-- Marketplace agents (agents/marketplace) the user installed. Only the id is
-- stored: the definition stays in the shipped file. Uninstalling deletes the
-- row and nothing else, so the agent's chats and memory come back on install.
CREATE TABLE installed_agents (
  id text PRIMARY KEY,
  installed_at timestamptz NOT NULL DEFAULT now()
);
-- The assistant used to ship built in: a database that already talked to it
-- keeps it installed.
INSERT INTO installed_agents (id)
SELECT 'assistant' WHERE EXISTS (SELECT 1 FROM conversations WHERE character_id = 'assistant');
