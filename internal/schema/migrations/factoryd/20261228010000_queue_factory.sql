-- whether the card that queue_reason describes waits for the factory itself, a node's room or the pause of a part's move,
-- and for no agent, slot or human
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS queue_factory boolean NOT NULL DEFAULT false;
UPDATE tasks SET queue_factory = true WHERE queue_reason LIKE 'waits for a node: %' OR queue_reason LIKE 'waits for the update of %';
