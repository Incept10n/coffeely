BEGIN;

DROP TABLE IF EXISTS legal_email_outbox;

-- Восстанавливаем каскад: строки удалённых пользователей без user_id
-- вниз мигрировать нельзя (user_id снова NOT NULL).
DELETE FROM legal_acceptances WHERE user_id IS NULL;
ALTER TABLE legal_acceptances DROP CONSTRAINT legal_acceptances_user_id_fkey;
ALTER TABLE legal_acceptances DROP CONSTRAINT legal_acceptances_user_doc_uniq;
ALTER TABLE legal_acceptances ALTER COLUMN user_id SET NOT NULL;
ALTER TABLE legal_acceptances
    ADD CONSTRAINT legal_acceptances_pkey
    PRIMARY KEY (user_id, document_kind, document_version, document_hash);
ALTER TABLE legal_acceptances
    ADD CONSTRAINT legal_acceptances_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES users (id) ON DELETE CASCADE;

ALTER TABLE legal_acceptances DROP COLUMN IF EXISTS email;
ALTER TABLE legal_acceptances DROP COLUMN IF EXISTS document_sha256;

COMMIT;
