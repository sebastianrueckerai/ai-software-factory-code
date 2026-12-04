-- When the session's agent time began: its pod running, moved past a
-- start check-in. A reattach counts its running time from it; null while
-- the pod is Pending. A row whose pod ran before the column took its
-- creation.
ALTER TABLE live_sessions ADD COLUMN IF NOT EXISTS running_at timestamptz;
UPDATE live_sessions SET running_at = started_at WHERE pod_uid <> '' AND running_at IS NULL;
