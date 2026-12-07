BEGIN;

DROP INDEX IF EXISTS push_outbox_due_idx;
DROP TABLE IF EXISTS push_outbox;

DROP INDEX IF EXISTS device_tokens_user_idx;
DROP TABLE IF EXISTS device_tokens;

COMMIT;
