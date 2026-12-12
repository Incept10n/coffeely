-- Откат: буквенные номера в bigint не представимы, поэтому каждому заказу
-- выдаётся новый сквозной номер. Исходные значения теряются — это осознанно:
-- без них схема 000003 не восстанавливается.

BEGIN;

CREATE SEQUENCE IF NOT EXISTS orders_order_number_seq;

ALTER TABLE orders
    ALTER COLUMN order_number DROP DEFAULT;

ALTER TABLE orders
    ALTER COLUMN order_number TYPE bigint USING nextval('orders_order_number_seq');

ALTER TABLE orders
    ALTER COLUMN order_number SET DEFAULT nextval('orders_order_number_seq');

COMMIT;
