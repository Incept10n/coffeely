-- Пароль бариста больше не хранится обратимо: для проверки входа достаточно
-- необратимого argon2id-хеша в users.password_hash. Колонка password_enc с
-- AES-256-GCM копиями удаляется вместе со старыми шифрокопиями. Если владелец
-- забыл пароль бариста, он задаёт новый через PATCH /admin/baristas/{id}.
ALTER TABLE users DROP COLUMN IF EXISTS password_enc;
