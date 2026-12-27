-- coffeely: политика хранения доказательств акцепта — аккаунт жив + 3 года
-- после последнего акцепта.
--
-- После удаления пользователя user_id обнуляется (ON DELETE SET NULL), и по
-- нему уже не сгруппировать записи одного аккаунта. account_ref — постоянный
-- ключ субъекта (тот же user_id на момент акцепта, без FK), чтобы удалять все
-- акцепты удалённого аккаунта только после его последнего акцепта + 3 года.
-- Старые записи получают account_ref из user_id; если пользователь уже был
-- удалён (user_id NULL) — уникальный случайный ключ на строку.

BEGIN;

ALTER TABLE legal_acceptances ADD COLUMN account_ref uuid;
UPDATE legal_acceptances SET account_ref = user_id WHERE user_id IS NOT NULL;
UPDATE legal_acceptances SET account_ref = gen_random_uuid() WHERE account_ref IS NULL;
ALTER TABLE legal_acceptances ALTER COLUMN account_ref SET NOT NULL;

CREATE INDEX legal_acceptances_account_ref_idx
    ON legal_acceptances (account_ref, accepted_at);

COMMIT;
