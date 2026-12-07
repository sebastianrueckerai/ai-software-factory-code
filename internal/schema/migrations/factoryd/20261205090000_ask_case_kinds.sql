-- An ask row that names no case and no kind, of a cap's or the supervisor's source, takes the kind its reason's opening gave it before every ask named its kind: the readers of an old row read the kind it names.
UPDATE events e SET detail = e.detail || jsonb_build_object('case_kind', k.kind)
FROM (SELECT id, CASE
        WHEN src = 'cap' AND (starts_with(r, 'the agent time is used up: every finding sent to the agent so far goes to a human')
          OR starts_with(r, 'the agent time is used up: the ladder judges this stop before a human is asked')
          OR starts_with(r, 'the planner used its agent time')) THEN 'agent_time_cap'
        WHEN src = 'cap' THEN 'session_cap'
        WHEN starts_with(r, 'check-in: checkin_time_cap:') OR starts_with(r, 'check-in: checkin_call_cap:')
          OR starts_with(r, 'check-in: checkin_unreadable:') THEN 'checkin_failed'
        WHEN strpos(r, 'No reply can change this') > 0 THEN 'findings_repeated'
        WHEN starts_with(r, 'check-in call cap reached') OR starts_with(r, 'check-in time cap reached')
          OR starts_with(r, 'check-in: spend_above_policy: check-in call cap reached')
          OR starts_with(r, 'check-in: spend_above_policy: check-in time cap reached')
          OR (starts_with(r, 'check-in: ') AND strpos(r, ': check-in answer unreadable: ') > 0) THEN 'checkin_failed'
        WHEN starts_with(r, 'check-in: spend_above_policy: ') THEN 'checkin_share'
        WHEN starts_with(r, 'check-in: change_needs_human_approval:') THEN 'policy_class'
        WHEN starts_with(r, 'check-in: ') THEN 'checkin_human'
        WHEN starts_with(r, 'The gate supervisor stopped ') THEN 'gate_stop'
        WHEN starts_with(r, 'The screening finds this issue suspect: ') THEN 'screening_suspect'
        WHEN starts_with(r, 'dependency #') THEN 'dependency_closed'
        ELSE 'other' END AS kind
      FROM (SELECT id, detail->>'source' AS src,
              COALESCE(NULLIF(detail->>'reason', ''), NULLIF(detail->>'ask', ''), detail->>'question', '') AS r
            FROM events
            WHERE kind = 'question_asked' AND detail->>'source' IN ('supervisor', 'cap')
              AND NOT detail ? 'case_id' AND NOT detail ? 'case_kind'
              AND COALESCE((detail->>'revision')::numeric, 0) = 0) a) k
WHERE e.id = k.id;
