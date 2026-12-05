-- Откат статуса «утилизирован». В PostgreSQL нельзя удалить значение enum,
-- поэтому пересоздаём тип. Утилизированные заказы переводим в «отменён» с
-- системной причиной: без этого UPDATE на новый тип упадёт.

BEGIN;

UPDATE orders
SET status = 'cancelled',
    cancel_reason = CASE
        WHEN cancel_reason = '' THEN 'Утилизирован: гость не забрал заказ вовремя'
        ELSE cancel_reason
    END
WHERE status = 'utilized';

ALTER TYPE order_status RENAME TO order_status_with_utilized;
CREATE TYPE order_status AS ENUM (
    'created',
    'paid',
    'in_production',
    'ready',
    'given_out',
    'cancelled'
);
ALTER TABLE orders ALTER COLUMN status DROP DEFAULT;
ALTER TABLE orders
    ALTER COLUMN status TYPE order_status
    USING status::text::order_status;
ALTER TABLE orders ALTER COLUMN status SET DEFAULT 'created';
DROP TYPE order_status_with_utilized;

COMMIT;
