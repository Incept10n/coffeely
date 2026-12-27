BEGIN;

DROP INDEX IF EXISTS legal_acceptances_account_ref_idx;

ALTER TABLE legal_acceptances DROP COLUMN IF EXISTS account_ref;

COMMIT;
