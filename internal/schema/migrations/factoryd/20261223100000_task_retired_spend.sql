-- the spend LiteLLM had recorded on the keys of a task that factoryd
-- deleted once the task's spend was settled: a reopened task's next
-- settlement counts it beside the keys that are left
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS retired_spend_eur numeric NOT NULL DEFAULT 0;
