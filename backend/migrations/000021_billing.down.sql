BEGIN;

DROP TABLE IF EXISTS billing_notifications;
DROP TABLE IF EXISTS payments;
DROP TABLE IF EXISTS billing_trials;

DROP TRIGGER IF EXISTS points_payment_code ON points;
DROP FUNCTION IF EXISTS points_set_payment_code();

DROP INDEX IF EXISTS points_payment_code_key;

ALTER TABLE points
    DROP COLUMN IF EXISTS paid_until,
    DROP COLUMN IF EXISTS trial_ends_at,
    DROP COLUMN IF EXISTS payment_code;

COMMIT;
