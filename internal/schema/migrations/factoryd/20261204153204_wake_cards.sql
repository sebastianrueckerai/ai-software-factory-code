-- The task ids of the cards a wake's row is about, as the Waker passed
-- them (factoryd.WakeStarter): a timer's card, a watched card, or the
-- cards of the cases handed to rung 2. NULL on every other row.
ALTER TABLE chat_messages ADD COLUMN IF NOT EXISTS cards jsonb;

-- A wake row stored before the column came named its cards in its first
-- line, by the refs the agent reads (factoryd.cardRef): "#<issue>" of a
-- card of the row's repository and a task's id "t-<id>". Each becomes the
-- task's id, once, in the order of the line. An issue number picks the
-- card factoryd.TaskByIssue picks: a live card before an ended one, the
-- newest first. A ref that names no card, a pull request's number in a
-- timer's note among them, gives none. The kinds are factoryd.WakeAsk,
-- EventCaseClimbed, WakeCard, WakeTimer and WakeRefill.
UPDATE chat_messages m
SET cards = COALESCE((
	SELECT jsonb_agg(c.tid ORDER BY c.ord)
	FROM (
		SELECT DISTINCT ON (x.tid) x.tid, r.ord
		FROM regexp_matches(split_part(m.content, E'\n', 1), '#[0-9]+\y|\yt-[0-9a-z][0-9a-z\-]*', 'g') WITH ORDINALITY AS r(ref, ord)
		CROSS JOIN LATERAL (
			SELECT t.id AS tid
			FROM tasks t
			WHERE (r.ref[1] LIKE '#%' AND t.repository = m.repository
					AND t.issue_number = CASE WHEN r.ref[1] ~ '^#[0-9]{1,15}$' THEN substr(r.ref[1], 2)::bigint END)
				OR (r.ref[1] LIKE 't-%' AND t.id = r.ref[1])
			ORDER BY t.status IN ('done', 'failed', 'closed'), t.created_at DESC, t.id DESC
			LIMIT 1
		) x
		ORDER BY x.tid, r.ord
	) c), '[]'::jsonb)
WHERE m.birth_kind IN ('wake_ask', 'case_climbed', 'wake_card', 'wake_timer', 'queue_refill') AND m.cards IS NULL;
