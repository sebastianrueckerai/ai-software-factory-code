-- return_note: the note of the ask's answer that sent the row's test back
-- to the prover, which its next brief reads; '' for the judgment's own.
ALTER TABLE plan_proofs ADD COLUMN IF NOT EXISTS return_note text NOT NULL DEFAULT '';
