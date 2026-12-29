-- a dropped version gets one more try. first_why is why the first one failed, '' until the second one failed too, which
-- ends the version for good. moved_with names the units that the second try moved on the same card, '' for none.
ALTER TABLE bump_drops ADD COLUMN IF NOT EXISTS first_why text NOT NULL DEFAULT '';
ALTER TABLE bump_drops ADD COLUMN IF NOT EXISTS moved_with text NOT NULL DEFAULT '';
