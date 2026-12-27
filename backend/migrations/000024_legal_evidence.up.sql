-- coffeely: доказательства акцепта — полный SHA-256, снимок email и письмо.
--
-- 1. legal_acceptances получает полный SHA-256 текста, ровно в том виде, в
--    котором он отдан клиенту (document_sha256). Короткий document_hash
--    (16 hex, revision) остаётся для сверки редакций и совместимости;
--    доказательство — полный хеш.
-- 2. email — снимок адреса на момент акцепта: письмо-подтверждение уходит на
--    него, а после смены/удаления пользователя видно, куда оно ушло.
-- 3. Удаление пользователя больше не уносит акцепты каскадом
--    (ON DELETE SET NULL вместо ON DELETE CASCADE): акцепт — доказательство.
-- 4. legal_email_outbox — очередь писем-подтверждений. Задание кладётся в той
--    же транзакции, что и акцепт; воркер отправляет с повторами.
--
-- Старые записи получают полный SHA-256 по известным редакциям (тексты
-- восстановлены из git-истории backend/internal/legal/docs). Записи
-- неизвестных редакций остаются с пустым document_sha256 — не переписываем.

BEGIN;

ALTER TABLE legal_acceptances ADD COLUMN document_sha256 text NOT NULL DEFAULT '';
ALTER TABLE legal_acceptances ADD COLUMN email text NOT NULL DEFAULT '';

-- Полные SHA-256 текстов в формате ContentMD (trimmed + "\n").
UPDATE legal_acceptances SET document_sha256 = '1246a245742ccacb590bfee98fc93ca3fe957920c02427f756fe05a668d75e2f'
WHERE document_kind = 'offer-guests' AND document_hash = '0174c7d28edc3cb0';
UPDATE legal_acceptances SET document_sha256 = '51c86770e80799b29385c2ceb573e048af23ae33f736eb96c5883f9e6dbfd83a'
WHERE document_kind = 'offer-guests' AND document_hash = 'b35617c8ee0d15d9';
UPDATE legal_acceptances SET document_sha256 = '200bd7236611def45d3b5b1237522147d72ed24359b9ccf6c0cbdd7979b2d214'
WHERE document_kind = 'offer-guests' AND document_hash = 'd35d5964f801eabb';
UPDATE legal_acceptances SET document_sha256 = '588f57703b1fe79be845bc462ff151973af4c7c9cb980f67fb21f25fd425dfea'
WHERE document_kind = 'offer-guests' AND document_hash = 'a885d46991b6203f';

UPDATE legal_acceptances SET document_sha256 = '636e6162ddd5430d9b7c9ca395a681581a9ad4dd79e0e519c793975a47257bce'
WHERE document_kind = 'offer-owners' AND document_hash = '2a1a897153d4959e';
UPDATE legal_acceptances SET document_sha256 = 'f5b43a4320034d892b66a163ce1d1f05c321a2ad7a691568673429c4c1e3aced'
WHERE document_kind = 'offer-owners' AND document_hash = 'a4cc05f5dbafa472';
UPDATE legal_acceptances SET document_sha256 = 'ab3022d6a2a9fd6c2248d65464cffcea791b85c35865ee453a1e076d97131869'
WHERE document_kind = 'offer-owners' AND document_hash = '9f43ebf6b47c5a39';

UPDATE legal_acceptances SET document_sha256 = '9904de9a2c97a0b1d9b9e486dc00a9054a33dc1c4362ae2f6097ec4774a8968f'
WHERE document_kind = 'privacy' AND document_hash = '24d4ef0c1aea22b2';
UPDATE legal_acceptances SET document_sha256 = '990666c63dd0955d5b3dc7b6226fe3508de04936acbe7d456d3678f5511f63c5'
WHERE document_kind = 'privacy' AND document_hash = 'f1c0507feeb4d30d';
UPDATE legal_acceptances SET document_sha256 = '51d14d2d63308add166b48f96f6dd1b1e1b881e0a106f722342ddeee09440835'
WHERE document_kind = 'privacy' AND document_hash = 'ba8458973599f603';
UPDATE legal_acceptances SET document_sha256 = '103cada18cd1e6cdb1ed4836a6853e2b5f4bcfe03320920851cc62a9da45bbe4'
WHERE document_kind = 'privacy' AND document_hash = '302bf53a9199f29e';

UPDATE legal_acceptances la
SET email = u.email::text
FROM users u
WHERE u.id = la.user_id AND la.email = '';

-- user_id входил в первичный ключ, поэтому NOT NULL снимается только вместе
-- с ним: PK меняем на UNIQUE (NULL допускается, ON CONFLICT по тем же
-- колонкам продолжает работать).
ALTER TABLE legal_acceptances DROP CONSTRAINT legal_acceptances_user_id_fkey;
ALTER TABLE legal_acceptances DROP CONSTRAINT legal_acceptances_pkey;
ALTER TABLE legal_acceptances ALTER COLUMN user_id DROP NOT NULL;
ALTER TABLE legal_acceptances
    ADD CONSTRAINT legal_acceptances_user_doc_uniq
    UNIQUE (user_id, document_kind, document_version, document_hash);
ALTER TABLE legal_acceptances
    ADD CONSTRAINT legal_acceptances_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES users (id) ON DELETE SET NULL;

CREATE TABLE legal_email_outbox (
    id         bigserial   PRIMARY KEY,
    to_email   text        NOT NULL,
    payload    jsonb       NOT NULL,
    attempts   integer     NOT NULL DEFAULT 0,
    next_at    timestamptz NOT NULL DEFAULT now(),
    sent_at    timestamptz,
    failed_at  timestamptz,
    last_error text        NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX legal_email_outbox_pending_idx
    ON legal_email_outbox (next_at)
    WHERE sent_at IS NULL AND failed_at IS NULL;

COMMIT;
