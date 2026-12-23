-- a session_time row names its tools' time by its unit, as tool_calls names their count
UPDATE events SET detail = (detail - 'tools') || jsonb_build_object('tool_ms', detail -> 'tools')
WHERE kind = 'session_time' AND detail ? 'tools';
