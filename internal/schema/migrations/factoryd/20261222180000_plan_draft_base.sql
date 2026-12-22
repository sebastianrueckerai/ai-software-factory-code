-- The revision a planner's draft copies, 0 for none: a replan's draft
-- starts as a copy of the newest revision's cards, and a draft that
-- copied the newest already is continued, so a cut session loses nothing.
ALTER TABLE plan_drafts ADD COLUMN IF NOT EXISTS base int NOT NULL DEFAULT 0;
