-- coffeely: онбординг владельцев по заявке, одноразовые приглашения и
-- автоматическое подтверждение точек.
--
-- Публичная регистрация владельцев закрыта: владелец оставляет заявку на
-- сайте, мы проверяем данные и заключаем договор (шаблон — оферта для
-- владельцев), после чего суперадмин создаёт аккаунт и отправляет одноразовую
-- ссылку-приглашение. До активации приглашения пароля у владельца нет.
-- Точки такого (проверенного) владельца больше не проходят модерацию адреса:
-- новая точка сразу approved.

BEGIN;

-- Владелец может существовать без пароля до принятия приглашения.
ALTER TABLE users DROP CONSTRAINT IF EXISTS users_has_auth;
ALTER TABLE users ADD CONSTRAINT users_has_auth CHECK (
    password_hash IS NOT NULL OR yandex_id IS NOT NULL OR role = 'owner'
);

-- Заявки с публичной формы «Оставить заявку» для кофеен.
CREATE TABLE owner_applications (
    id                    uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    brand_name            text NOT NULL,
    city                  text NOT NULL,
    address               text NOT NULL,
    contact_name          text NOT NULL,
    phone                 text NOT NULL,
    email                 citext NOT NULL,
    legal_status          text NOT NULL CHECK (legal_status IN ('ip', 'ooo', 'self_employed')),
    inn                   text NOT NULL,
    consent_at            timestamptz NOT NULL DEFAULT now(),
    ip                    text NOT NULL DEFAULT '',
    user_agent            text NOT NULL DEFAULT '',
    status                text NOT NULL DEFAULT 'new' CHECK (status IN ('new', 'invited', 'rejected')),
    admin_note            text NOT NULL DEFAULT '',
    owner_id              uuid REFERENCES users (id) ON DELETE SET NULL,
    contract_confirmed_at timestamptz,
    processed_at          timestamptz,
    created_at            timestamptz NOT NULL DEFAULT now(),
    updated_at            timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX owner_applications_status_idx ON owner_applications (status, created_at DESC);
CREATE INDEX owner_applications_email_idx ON owner_applications (email);

-- Одноразовые приглашения владельца: в БД только SHA-256 токена.
CREATE TABLE owner_invites (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id    uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    token_hash text NOT NULL UNIQUE,
    expires_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    used_at    timestamptz,
    revoked_at timestamptz
);

CREATE INDEX owner_invites_user_idx ON owner_invites (user_id);

-- Верификация точки для новых владельцев не блокирует: они уже проверены
-- по заявке и договору. Старые pending/rejected остаются для ручного разбора.
ALTER TABLE points ALTER COLUMN verification_status SET DEFAULT 'approved';

COMMIT;
