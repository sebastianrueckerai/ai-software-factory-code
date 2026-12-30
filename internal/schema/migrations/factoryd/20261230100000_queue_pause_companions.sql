-- companions is, by companion repository, the head of its main that the pause of a red main
-- last judged. rerun holds the pause's repair card while main's red run runs again, since
-- one of those heads moved.
ALTER TABLE queue_pauses ADD COLUMN IF NOT EXISTS companions jsonb NOT NULL DEFAULT '{}', ADD COLUMN IF NOT EXISTS rerun boolean NOT NULL DEFAULT false;
