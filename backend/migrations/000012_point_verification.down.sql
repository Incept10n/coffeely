BEGIN;

DROP INDEX IF EXISTS points_verification_idx;

ALTER TABLE points
    DROP COLUMN IF EXISTS verification_reviewed_at,
    DROP COLUMN IF EXISTS verification_requested_at,
    DROP COLUMN IF EXISTS verification_note,
    DROP COLUMN IF EXISTS verification_status;

COMMIT;
