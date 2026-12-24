-- the proof judgment's answer for a test that passed at main: claim when
-- it fails on code that breaks its claim, nothing when it would pass
-- whatever the code did; '' for a row it has not answered, which the
-- judgment judges again and the criteria gate waits for.
ALTER TABLE plan_proofs ADD COLUMN IF NOT EXISTS asserts text NOT NULL DEFAULT '' CHECK (asserts IN ('', 'claim', 'nothing'));
