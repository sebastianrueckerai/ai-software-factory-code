-- the branch a card starts from and its pull request merges into
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS base text NOT NULL DEFAULT 'main';
