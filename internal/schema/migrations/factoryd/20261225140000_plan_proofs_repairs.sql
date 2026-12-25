-- repairs: how many times the proof judgment sent the row's test back to
-- the prover, which files it again. A test goes back once, so a second
-- broken_test or beyond_the_claim is settled as one that never went back.
ALTER TABLE plan_proofs ADD COLUMN IF NOT EXISTS repairs integer NOT NULL DEFAULT 0;
