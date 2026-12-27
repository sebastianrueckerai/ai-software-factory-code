-- the pause of every project for the move of a part of the cluster that can change stored data or restarts the nodes: one
-- row at most. While its card is open and ended is null, no session, no CI job, no gate's pod and no pod of the factory's own upkeep starts,
-- and no card merges. The cards and jobs of the project canary and the jobs of the card's own repository go on.
CREATE TABLE IF NOT EXISTS factory_pause (
    one boolean PRIMARY KEY DEFAULT true CHECK (one),
    card_id text NOT NULL REFERENCES tasks (id) ON DELETE CASCADE,
    part text NOT NULL,
    since timestamptz NOT NULL DEFAULT now(),
    ended timestamptz
);
