-- the reason a hand-up of the project agent at full auto names: intent,
-- money or credential; '' for every other step. The human's card says it.
ALTER TABLE case_steps ADD COLUMN IF NOT EXISTS reason text NOT NULL DEFAULT '' CHECK (reason IN ('', 'intent', 'money', 'credential'));
