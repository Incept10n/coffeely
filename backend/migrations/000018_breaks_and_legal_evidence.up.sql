-- coffeely: перерывы бариста на точке и доказательства акцепта документов.
--
-- 1. point_breaks — временный перерыв, который бариста включает из приложения.
--    Пока перерыв активен, точка закрыта для гостей (как и статический перерыв
--    в capacity_config), но с точным временем окончания. История перерывов
--    сохраняется: по ней видно, сколько точка стояла закрытой.
-- 2. legal_acceptances получает IP и User-Agent: при споре нужно предъявить не
--    только факт «пользователь нажал согласие», но и с какого адреса/клиента.
--    Старые записи остаются с пустыми значениями — переписывать историю нельзя.

BEGIN;

CREATE TABLE point_breaks (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    point_id   uuid NOT NULL REFERENCES points (id) ON DELETE CASCADE,
    barista_id uuid REFERENCES users (id) ON DELETE SET NULL,
    starts_at  timestamptz NOT NULL,
    ends_at    timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT point_breaks_time_order CHECK (ends_at > starts_at)
);

CREATE INDEX point_breaks_point_time_idx ON point_breaks (point_id, starts_at, ends_at);

ALTER TABLE legal_acceptances ADD COLUMN ip text NOT NULL DEFAULT '';
ALTER TABLE legal_acceptances ADD COLUMN user_agent text NOT NULL DEFAULT '';

CREATE INDEX legal_acceptances_accepted_at_idx ON legal_acceptances (accepted_at);

COMMIT;
