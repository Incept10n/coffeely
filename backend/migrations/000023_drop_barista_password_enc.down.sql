-- Откат структуры: колонка возвращается пустой. Старые шифрокопии не
-- восстанавливаются — они удалены миграцией up безвозвратно.
ALTER TABLE users ADD COLUMN IF NOT EXISTS password_enc bytea;
