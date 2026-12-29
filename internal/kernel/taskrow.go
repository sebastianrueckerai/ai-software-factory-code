package kernel

// heldEURSQL is the task row's holds, the calls in flight that the
// gateway's caps and the floor count before the ledger settles them. It
// binds to tasks by name: a query that selects TaskColumns gives the
// table no alias. The money the row carries is rounded to the micro-euro
// in SQL, as the floor's read is (policy.readTaskFree), so every float sits
// on the grid money compares at and the ask and the floor read one left.
const heldEURSQL = "(SELECT round(COALESCE(sum(eur), 0), 6)::float8 FROM holds WHERE holds.task_id = tasks.id)"

// TaskColumns are the tasks columns a task read selects, in scanTask's
// order (QueryTasks).
const TaskColumns = `id, priority, required_capabilities, risk_class, round(budget_eur, 6)::float8, round(spent_eur, 6)::float8, ` + heldEURSQL + `, status,
	objective, repository, sha, COALESCE(repro_base, ''), kind, issue_number, source, pr_number, carry_pr,
	agent_time_ns, attempts, extra_time_ns, retry_time_ns, extra_attempts, poster_attempts, last_uncounted, repro_command, proof_lines, raised_sessions, raised_time_s * 1000000000, COALESCE(ceiling_eur, 0)::float8, created_at, finished_at, gate, gate_since,
	author, author_writer, agent_summary, COALESCE(parent_task, ''), model_alias, reverted_at, COALESCE(track, ''), COALESCE(process, ''), COALESCE(plan_key, ''), COALESCE(plan_name, ''),
	why, summary, brief_unchecked, chat_filed, COALESCE(tool_image, ''), COALESCE(accent, ''), github_pr, github_pr_url, github_pr_state,
	COALESCE(alert_fingerprint, ''), admitted_at, rung, track_open, plan_revision, ships_ruling, ships_clauses, COALESCE(merge_commit, ''),
	image, image_digest, image_egress, COALESCE(roadmap_item, 0), queue_reason, queue_factory, queue_since, resumed_at, closing_final, closing_reason,
	hold_at, hold_by, hold_reason, COALESCE(hold_release, ''), moments, agent_repro_command, agent_repro_in_test, agent_not_reproduced, base, integration`
