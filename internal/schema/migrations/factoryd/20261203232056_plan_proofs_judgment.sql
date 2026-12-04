-- the review model's judgment of a filed proof against its plan's cards:
-- judgment is can_pass, cannot_pass or unclear ('' for none), blocker what
-- stands in the way of a cannot_pass (outside_the_plan,
-- contradicts_the_plan or broken_test), judgment_reason its reason and
-- recommendation what it recommends.
ALTER TABLE plan_proofs
	ADD COLUMN IF NOT EXISTS judgment text NOT NULL DEFAULT '',
	ADD COLUMN IF NOT EXISTS blocker text NOT NULL DEFAULT '',
	ADD COLUMN IF NOT EXISTS judgment_reason text NOT NULL DEFAULT '',
	ADD COLUMN IF NOT EXISTS recommendation text NOT NULL DEFAULT '';
