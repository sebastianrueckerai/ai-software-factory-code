-- An ask's binding lives as long as its ask stands open, so the factory
-- stores it with no expiry: expires_at NULL. A proposal and an undo keep
-- theirs.
ALTER TABLE chat_proposals ALTER COLUMN expires_at DROP NOT NULL;
