-- An ask's binding lives as long as its ask stands open: its row has no
-- expiry, so expires_at is NULL for it. A proposal and an undo keep their
-- expiry. A binding that expired unused before this change is gone, and
-- its ask row names no binding: it stands as an unbound ask.
ALTER TABLE chat_proposals ALTER COLUMN expires_at DROP NOT NULL;
DELETE FROM chat_proposals WHERE kind = 'ask' AND used_at IS NULL AND expires_at < now();
UPDATE chat_messages m SET proposal = '' WHERE m.kind = 'ask' AND m.proposal <> ''
	AND NOT EXISTS (SELECT 1 FROM chat_proposals p WHERE p.token = m.proposal);
UPDATE chat_proposals SET expires_at = NULL WHERE kind = 'ask';
ALTER TABLE chat_proposals DROP CONSTRAINT IF EXISTS chat_proposals_expiry_check;
ALTER TABLE chat_proposals ADD CONSTRAINT chat_proposals_expiry_check CHECK ((kind = 'ask') = (expires_at IS NULL));
