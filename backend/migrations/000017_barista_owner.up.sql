-- coffeely: владелец бариста вместо фиксированной точки.
--
-- Раньше рабочий аккаунт создавался с обязательной привязкой к точке
-- (barista_points). С графиком смен это лишнее: бариста работает там, где
-- стоит его смена. Добавляем users.owner_id — кому принадлежит рабочий
-- аккаунт. barista_points остаётся для старых аккаунтов и как необязательный
-- запасной вариант, но новые бариста создаются без него.

BEGIN;

ALTER TABLE users ADD COLUMN owner_id uuid REFERENCES users (id) ON DELETE CASCADE;

CREATE INDEX users_owner_idx ON users (owner_id)
    WHERE owner_id IS NOT NULL;

-- Старые бариста: владельца восстанавливаем из точки, к которой они были
-- привязаны. Если привязок несколько (аномалия), берётся любая.
UPDATE users u
SET owner_id = src.owner_id
FROM (
    SELECT DISTINCT bp.user_id, p.owner_id
    FROM barista_points bp
    JOIN points p ON p.id = bp.point_id
    WHERE p.owner_id IS NOT NULL
) src
WHERE u.id = src.user_id AND u.role = 'barista' AND u.owner_id IS NULL;

COMMIT;
