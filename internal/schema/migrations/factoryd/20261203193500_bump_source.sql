-- The card a run of a routine of pass bump files has source bump: the factory's pull request card, which no
-- session works on, known from its own row. Each open card the weekly bump filed with its pull request takes it,
-- so no run of a factoryd from now on starts a session on one.
UPDATE tasks SET source = 'bump'
WHERE source = 'routine' AND pr_number > 0 AND status NOT IN ('done', 'failed', 'closed')
	AND id IN (SELECT task_id FROM routine_runs WHERE routine = 'weekly-bump' AND task_id <> '');
