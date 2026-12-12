-- coffeely: платный доступ к точке (веха M14).
--
-- Два независимых гейта:
--   verified — адрес и пин реальные, ставит модерация (verification_status);
--   paid     — за период заплачено или идёт пробный месяц.
-- Точка работает для гостей, только когда истинны оба.
--
-- Оплата на сайте не реализуется: владелец переводит деньги вручную, а
-- суперадмин подтверждает платёж во внутренней админке. Здесь хранятся
-- только факты: код платежа точки, заявки на оплату, триал и аудит.
--
-- payment_code — короткий код вида CF-1A2B3C, который владелец пишет в
-- комментарии к переводу. Генерится из UUID точки: первые 6 hex-символов,
-- поэтому стабилен и не требует отдельного счётчика.

BEGIN;

CREATE OR REPLACE FUNCTION points_set_payment_code()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    IF NEW.payment_code IS NULL OR NEW.payment_code = '' THEN
        NEW.payment_code := 'CF-' || upper(substr(replace(NEW.id::text, '-', ''), 1, 6));
    END IF;
    RETURN NEW;
END;
$$;

ALTER TABLE points
    ADD COLUMN payment_code text,
    ADD COLUMN trial_ends_at timestamptz,
    ADD COLUMN paid_until date;

-- Существующие точки: код из id. Новым его проставит триггер ниже.
UPDATE points
SET payment_code = 'CF-' || upper(substr(replace(id::text, '-', ''), 1, 6));

ALTER TABLE points
    ALTER COLUMN payment_code SET NOT NULL;

CREATE UNIQUE INDEX points_payment_code_key ON points (payment_code);

CREATE TRIGGER points_payment_code
    BEFORE INSERT ON points
    FOR EACH ROW
    EXECUTE FUNCTION points_set_payment_code();

-- Уже работающие точки не должны исчезнуть из приложения в момент выкатки:
-- даём им 30 дней, дальше — обычная оплата. Seed-точки без владельца
-- (owner_id IS NULL) биллингу не подлежат вовсе.
UPDATE points
SET paid_until = current_date + 30
WHERE owner_id IS NOT NULL AND deleted_at IS NULL;

-- Журнал запусков триала. Отдельная таблица нужна, чтобы удаление и
-- пересоздание точки не сбрасывали «первый месяц бесплатно»: запись
-- привязана к точке и владельцу и живёт, пока жива точка.
CREATE TABLE billing_trials (
    point_id   uuid PRIMARY KEY REFERENCES points (id) ON DELETE CASCADE,
    owner_id   uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    started_at timestamptz NOT NULL DEFAULT now(),
    ends_at    timestamptz NOT NULL
);

CREATE INDEX billing_trials_owner_idx ON billing_trials (owner_id);

-- Заявки на оплату. Владелец жмёт «Я оплатил» — появляется claimed.
-- Суперадмин сверяет поступление и подтверждает: только тогда двигается
-- points.paid_until. Никогда не активируем точку по словам или скриншоту.
CREATE TABLE payments (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    point_id      uuid NOT NULL REFERENCES points (id) ON DELETE CASCADE,
    owner_id      uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    amount_minor  bigint NOT NULL CHECK (amount_minor > 0),
    period_start  date NOT NULL,
    period_end    date NOT NULL,
    status        text NOT NULL DEFAULT 'claimed'
        CHECK (status IN ('claimed', 'confirmed', 'rejected')),
    code          text NOT NULL DEFAULT '',
    comment       text NOT NULL DEFAULT '',
    receipt_no    text NOT NULL DEFAULT '',
    review_note   text NOT NULL DEFAULT '',
    reviewed_by   text NOT NULL DEFAULT '',
    claimed_at    timestamptz NOT NULL DEFAULT now(),
    reviewed_at   timestamptz
);

CREATE INDEX payments_status_idx ON payments (status, claimed_at DESC);
CREATE INDEX payments_point_idx ON payments (point_id, claimed_at DESC);
CREATE INDEX payments_owner_idx ON payments (owner_id, claimed_at DESC);

-- Очередь напоминаний: дедуп по (точка, день, тип), чтобы ежедневный крон
-- не отправлял одно и то же письмо дважды. Для разового «за 7 дней» днём
-- служит дата окончания периода, для ежедневных — дата отправки.
CREATE TABLE billing_notifications (
    point_id uuid NOT NULL REFERENCES points (id) ON DELETE CASCADE,
    day      date NOT NULL,
    kind     text NOT NULL,
    sent_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (point_id, day, kind)
);

COMMIT;
