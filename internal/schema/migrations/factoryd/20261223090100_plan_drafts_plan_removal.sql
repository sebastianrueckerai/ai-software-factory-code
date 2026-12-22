-- plan_drafts.plan: no planner step files a whole part any more, so
-- nothing reads or writes the column.
ALTER TABLE plan_drafts DROP COLUMN IF EXISTS plan;
