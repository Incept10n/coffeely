BEGIN;

DROP INDEX IF EXISTS legal_acceptances_accepted_at_idx;
ALTER TABLE legal_acceptances DROP COLUMN IF EXISTS user_agent;
ALTER TABLE legal_acceptances DROP COLUMN IF EXISTS ip;

DROP TABLE IF EXISTS point_breaks;

COMMIT;
