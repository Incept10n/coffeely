-- Откат 000027: вернуть колонки адреса и телефона (пустые значения).
BEGIN;

ALTER TABLE owner_applications ADD COLUMN IF NOT EXISTS address text NOT NULL DEFAULT '';
ALTER TABLE owner_applications ADD COLUMN IF NOT EXISTS phone text NOT NULL DEFAULT '';
ALTER TABLE owner_applications ALTER COLUMN address DROP DEFAULT;
ALTER TABLE owner_applications ALTER COLUMN phone DROP DEFAULT;

COMMIT;
