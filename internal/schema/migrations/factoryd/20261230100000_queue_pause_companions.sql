-- companions is, by companion repository, the head of its main that the pause of a red main
-- last judged. rerun holds the pause's repair card while main's red runs run again, since
-- one of those heads moved. reran says that they did once: a later move holds no card.
ALTER TABLE queue_pauses ADD COLUMN IF NOT EXISTS companions jsonb NOT NULL DEFAULT '{}', ADD COLUMN IF NOT EXISTS rerun boolean NOT NULL DEFAULT false,
	ADD COLUMN IF NOT EXISTS reran boolean NOT NULL DEFAULT false;
