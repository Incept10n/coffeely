-- coffeely: заявка кофейни без адреса и телефона.
--
-- Улицу и телефон в заявке не спрашиваем: в городе много кофеен, а отвечаем
-- заявителю на указанную почту. Контактные данные заявки — ФИО и email.

BEGIN;

ALTER TABLE owner_applications DROP COLUMN IF EXISTS address;
ALTER TABLE owner_applications DROP COLUMN IF EXISTS phone;

COMMIT;
