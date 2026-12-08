-- The card editor's three levels of a case at the human, and the mark of an editor that failed.
ALTER TABLE cases
  ADD COLUMN IF NOT EXISTS edit jsonb,
  ADD COLUMN IF NOT EXISTS edit_error text NOT NULL DEFAULT '';
