-- coffeely: график работы бариста по точкам.
--
-- Один бариста может работать на разных точках в разные дни. Фиксированная
-- привязка barista_points остаётся «основной точкой» (нужна для старых
-- аккаунтов и как запасной вариант, если на день графика ещё нет), а реальный
-- график живёт здесь: конкретная дата, точка и локальные часы смены.
--
-- Время хранится локальным для точки (date + time): владелец заполняет
-- календарь в часах кофейни, а не в UTC. Смена не переходит через полночь:
-- для ночных точек нужен отдельный тип смены.

BEGIN;

CREATE TABLE barista_shifts (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    barista_id uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    point_id   uuid NOT NULL REFERENCES points (id) ON DELETE CASCADE,
    work_date  date NOT NULL,
    starts_at  time NOT NULL,
    ends_at    time NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT barista_shifts_time_order CHECK (ends_at > starts_at)
);

CREATE INDEX barista_shifts_barista_date_idx ON barista_shifts (barista_id, work_date);
CREATE INDEX barista_shifts_point_date_idx ON barista_shifts (point_id, work_date);

COMMIT;
