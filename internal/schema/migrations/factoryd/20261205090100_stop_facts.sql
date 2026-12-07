-- A case's facts name what only the words of its stop said before the
-- stops set their facts: the cap a wait ends on by itself, the cap the
-- run's floor would wait on, the review a gate's stop overrules, a gate
-- stop's gate, try, bound and diagnosis, the sessions a stop counts in a
-- row, the check-in's time cap and whether its ask is the cap's own, the
-- tool card an image wait waits for, a red head's leaving the merge queue,
-- a model the floor cannot price, and a cap that refused a session's first
-- call at the gateway.
-- A reader of an old case reads the fact. The words an old case lacks
-- leave no fact: its face says less.

UPDATE cases SET facts = facts || jsonb_strip_nulls(jsonb_build_object(
	'cap_resumes', CASE split_part(facts->>'reason', ':', 1)
		WHEN 'the day cap is reached' THEN 'refused_day_cap'
		WHEN 'the month cap is reached' THEN 'refused_month_cap'
		WHEN 'the project''s month cap is reached' THEN 'refused_project_cap' END,
	'cap_decision', CASE split_part(facts->>'cap_wait', ':', 1)
		WHEN 'the day cap is reached' THEN 'refused_day_cap'
		WHEN 'the month cap is reached' THEN 'refused_month_cap'
		WHEN 'the project''s month cap is reached' THEN 'refused_project_cap' END))
WHERE NOT facts ? 'cap_resumes' AND facts->>'reason' ~ '^the (day cap is reached|month cap is reached|project''s month cap is reached): the card resumes on its own'
	OR NOT facts ? 'cap_decision' AND facts ? 'cap_wait';

UPDATE cases SET facts = facts || jsonb_build_object('review_refused', true)
WHERE kind = 'gate_stop' AND NOT facts ? 'review_refused'
	AND position('review: concerns' in COALESCE(facts->>'face', '') || COALESCE(facts->>'reason', '')) > 0;

UPDATE cases SET facts = facts || jsonb_build_object(
	'gate', COALESCE(facts->>'gate', substring(facts->>'reason' from '^The gate supervisor stopped (\S+) \(attempt')),
	'attempt', substring(facts->>'reason' from '^The gate supervisor stopped \S+ \(attempt (\d+)\) past its bound of')::int,
	'bound', substring(facts->>'reason' from 'past its bound of ([^:]+):'),
	'diagnosis', substring(facts->>'reason' from 'past its bound of [^:]+: ([^\n]*)'))
WHERE kind = 'gate_stop' AND NOT facts ? 'attempt'
	AND facts->>'reason' ~ '^The gate supervisor stopped \S+ \(attempt \d+\) past its bound of [^:]+: ';

UPDATE cases SET facts = facts || jsonb_build_object('left_queue', true)
WHERE kind = 'gate_stop' AND NOT facts ? 'left_queue' AND facts->>'reason' ~ '^the checks are still red after the merge queue';

UPDATE cases SET facts = facts || jsonb_build_object('floor_unread', true)
WHERE kind = 'other' AND NOT facts ? 'floor_unread' AND facts->>'reason' ~ '^the attempt''s floor on ';

UPDATE cases SET facts = facts || jsonb_build_object('cap_at_call', true)
WHERE kind IN ('day_cap', 'month_cap', 'project_cap') AND NOT facts ? 'cap_at_call'
	AND facts->>'reason' ~ '^the (day cap is reached|month cap is reached|project''s month cap is reached): the gateway refused this task''s spend';

UPDATE cases SET facts = facts || jsonb_build_object('at_cap', true)
WHERE kind = 'checkin_failed' AND facts->>'reason_kind' IN ('checkin_call_cap', 'checkin_time_cap') AND NOT facts ? 'at_cap'
	AND facts->>'reason' ~ 'check-in (call|time) cap reached';

UPDATE cases SET facts = facts || jsonb_build_object('in_a_row', substring(facts->>'reason' from '(\d+) sessions in a row')::int)
WHERE kind IN ('pod_never_started', 'provider_refused', 'no_answer') AND NOT facts ? 'in_a_row'
	AND facts->>'reason' ~ '\d+ sessions in a row';

UPDATE cases SET facts = facts || jsonb_build_object('in_a_row', substring(facts->>'reason' from '^The platform ended the card''s last sessions: (\d+) in a row\.')::int)
WHERE kind = 'platform_fault' AND NOT facts ? 'in_a_row' AND facts->>'reason' ~ '^The platform ended the card''s last sessions: \d+ in a row\.';

UPDATE cases SET facts = facts || jsonb_build_object('cap', substring(facts->>'reason' from 'check-in time cap reached after ([^\n]+)'))
WHERE kind = 'checkin_failed' AND facts->>'reason_kind' = 'checkin_time_cap' AND NOT facts ? 'cap'
	AND facts->>'reason' ~ 'check-in time cap reached after ';

UPDATE cases SET facts = facts || jsonb_build_object(
	'tool_card', substring(facts->>'reason' from 'which tool card #(\d+) adds')::int,
	'tool', substring(facts->>'reason' from 'which tool card #\d+ adds (.+?) to:'))
WHERE kind = 'image_wait' AND NOT facts ? 'tool_card' AND facts->>'reason' ~ 'which tool card #\d+ adds ';
