-- coffeely: миграция 000022 — одинаковый первый месяц для старых и новых точек.
--
-- 000021 выдала уже работающим точкам 30 дней paid_until, чтобы они не пропали
-- из приложения в момент выкатки. Для новых точек первый месяц — это триал,
-- и в кабинете у них кнопка «Первый месяц бесплатно», а у старых — «Оплата»
-- и статус «оплачена». Разное поведение при одинаковой сути путает владельцев.
--
-- Здесь переводим выданный запас в тот же пробный месяц: 30 дней остаются,
-- но теперь это официальный первый месяц на точку, и после него точка просит
-- оплату так же, как новая. Точки с подтверждённым платежом не трогаем —
-- у них paid_until заработан, а не выдан миграцией.

BEGIN;

WITH gifted AS (
    INSERT INTO billing_trials (point_id, owner_id, started_at, ends_at)
    SELECT p.id,
           p.owner_id,
           now(),
           (p.paid_until + time '23:59:59')::timestamptz
    FROM points p
    WHERE p.owner_id IS NOT NULL
      AND p.deleted_at IS NULL
      AND p.paid_until IS NOT NULL
      AND p.trial_ends_at IS NULL
      AND NOT EXISTS (SELECT 1 FROM billing_trials bt WHERE bt.point_id = p.id)
      AND NOT EXISTS (
          SELECT 1 FROM payments pm
          WHERE pm.point_id = p.id AND pm.status = 'confirmed'
      )
    ON CONFLICT (point_id) DO NOTHING
    RETURNING point_id, ends_at
)
UPDATE points p
SET trial_ends_at = g.ends_at,
    paid_until = NULL
FROM gifted g
WHERE p.id = g.point_id;

COMMIT;
