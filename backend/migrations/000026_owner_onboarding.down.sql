-- Откат 000026: вернуть прежнюю проверку владельца и default модерации.
BEGIN;

ALTER TABLE points ALTER COLUMN verification_status SET DEFAULT 'pending';

DROP TABLE IF EXISTS owner_invites;
DROP TABLE IF EXISTS owner_applications;

-- Владельцы без пароля (не активировавшие приглашение) не пройдут старую
-- проверку users_has_auth: ставим пустой хеш (вход по нему невозможен).
UPDATE users SET password_hash = '' WHERE role = 'owner' AND password_hash IS NULL;
ALTER TABLE users DROP CONSTRAINT IF EXISTS users_has_auth;
ALTER TABLE users ADD CONSTRAINT users_has_auth CHECK (
    password_hash IS NOT NULL OR yandex_id IS NOT NULL
);

COMMIT;
