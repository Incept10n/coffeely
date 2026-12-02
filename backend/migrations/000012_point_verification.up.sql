-- Проверка существования точки (модерация адресов).
--
-- Фантомные точки — главный риск каталога: владелец создаёт точку по адресу,
-- которого нет, и гость едет в пустоту. Поэтому точка попадает в приложение
-- только после того, как мы вручную сверили адрес и пин на карте.
--
-- pending  — заявка: точка видна владельцу в кабинете, но не гостям;
-- approved — проверена, живёт в приложении;
-- rejected — отклонена с причиной, владелец может исправить и отправить снова.
--
-- Правка адреса или координат уже подтверждённой точки снова переводит её в
-- pending: иначе фантом можно было бы протащить редактированием.

BEGIN;

ALTER TABLE points
    ADD COLUMN verification_status text NOT NULL DEFAULT 'pending'
        CHECK (verification_status IN ('pending', 'approved', 'rejected')),
    ADD COLUMN verification_note text NOT NULL DEFAULT '',
    ADD COLUMN verification_requested_at timestamptz NOT NULL DEFAULT now(),
    ADD COLUMN verification_reviewed_at timestamptz;

-- Точки, которые уже работают в проде, считаем проверенными: иначе после
-- выкатки они исчезнут из приложения и у гостей, и у баристы.
UPDATE points SET verification_status = 'approved';

-- Очередь модерации: pending-точки в порядке подачи заявки.
CREATE INDEX points_verification_idx
    ON points (verification_status, verification_requested_at);

COMMIT;
