-- coffeely: акцепт юридических документов.
--
-- Каждый документ (оферта для гостей, оферта для владельцев, политика
-- обработки ПД) имеет версию и хеш текста. Хеш гарантирует запрос повторного
-- акцепта даже если версию забыли поднять: изменился текст — изменился хеш.
-- Храним факт акцепта конкретной редакции: истории не удаляем.

BEGIN;

CREATE TABLE legal_acceptances (
    user_id          uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    document_kind    text        NOT NULL,
    document_version text        NOT NULL,
    document_hash    text        NOT NULL,
    accepted_at      timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, document_kind, document_version, document_hash)
);

CREATE INDEX legal_acceptances_user_idx ON legal_acceptances (user_id);

COMMIT;
