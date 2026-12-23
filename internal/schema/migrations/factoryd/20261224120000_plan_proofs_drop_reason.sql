-- why a hold-out was dropped: a human's note, the review model's judgment
-- that the plan's cards cannot make its test pass, or that no decision
-- came before a newer revision; '' for a row never dropped. The hold-out
-- proposer reads it beside each standing hold-out.
ALTER TABLE plan_proofs ADD COLUMN IF NOT EXISTS drop_reason text NOT NULL DEFAULT '';
