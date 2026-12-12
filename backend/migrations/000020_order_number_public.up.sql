-- coffeely: миграция 000020 — публичный номер заказа вида LnLn («K7M2»).
-- Сквозной счётчик выдавал объём точек и выглядел как очередь «№412».
-- Теперь номер случайный и генерируется в Go (orders.newOrderNumber), а
-- колонка хранит строку. Старые числовые номера остаются как есть.

BEGIN;

ALTER TABLE orders
    ALTER COLUMN order_number DROP DEFAULT;

ALTER TABLE orders
    ALTER COLUMN order_number TYPE text USING order_number::text;

DROP SEQUENCE IF EXISTS orders_order_number_seq;

COMMIT;
