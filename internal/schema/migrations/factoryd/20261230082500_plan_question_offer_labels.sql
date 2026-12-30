-- A plan question's choices each hold the intent check's label of a plan that follows them, in the
-- choices' order, "" for a check that gave none. NULL: the choices were not checked.
ALTER TABLE plan_questions ADD COLUMN IF NOT EXISTS offer_labels jsonb;
