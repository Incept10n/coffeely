-- coffeely: отмена заказа владельцем, удаление точки и окно выдачи.
--
-- 1) users.cancel_enabled — настройка кофейни «бариста может отменять заказы».
--    По умолчанию выключена: кнопки отмены в KDS нет, пока владелец её не
--    включит. Отмена всегда требует причину (orders.cancel_reason).
-- 2) points.deleted_at — мягкое удаление точки. Жёсткое удаление невозможно:
--    на точку ссылаются заказы и журнал событий, а историю продаж терять нельзя.
-- 3) orders.ready_at — момент, когда бариста нажал «Готов». От него считается
--    окно выдачи 10 минут и метрика дедлайна: промах — это «не успели
--    приготовить к началу окна», а не «гость поздно забрал».
-- 4) orders.cancel_reason — обязательный комментарий баристы при отмене.

BEGIN;

ALTER TABLE users ADD COLUMN cancel_enabled boolean NOT NULL DEFAULT false;

ALTER TABLE points ADD COLUMN deleted_at timestamptz;

CREATE INDEX points_owner_alive_idx
    ON points (owner_id) WHERE deleted_at IS NULL;

ALTER TABLE orders ADD COLUMN cancel_reason text NOT NULL DEFAULT '';
ALTER TABLE orders ADD COLUMN ready_at timestamptz;

-- Старые заказы: восстанавливаем момент готовности из журнала событий, чтобы
-- метрика не считала их промахом из-за отсутствия ready_at.
UPDATE orders o
SET ready_at = r.at
FROM (
    SELECT order_id, max(at) AS at
    FROM order_events
    WHERE event = 'ready'
    GROUP BY order_id
) r
WHERE r.order_id = o.id AND o.ready_at IS NULL;

COMMIT;
