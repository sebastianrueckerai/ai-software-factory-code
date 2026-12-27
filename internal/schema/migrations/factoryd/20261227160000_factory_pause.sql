-- the pause of a part's move that can change stored data: one row at most. While its card is open, no session starts and
-- no card of any project but canary takes its merge turn, so the backup before the move misses nothing.
CREATE TABLE IF NOT EXISTS factory_pause (
    one boolean PRIMARY KEY DEFAULT true CHECK (one),
    card_id text NOT NULL REFERENCES tasks (id) ON DELETE CASCADE,
    part text NOT NULL,
    since timestamptz NOT NULL DEFAULT now()
);
