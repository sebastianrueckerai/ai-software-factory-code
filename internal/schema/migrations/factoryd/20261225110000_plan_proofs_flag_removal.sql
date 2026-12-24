-- plan_proofs.flag: a hidden test's outcome at main is result, judgment and
-- asserts, so nothing reads or writes the column.
ALTER TABLE plan_proofs DROP COLUMN IF EXISTS flag;
