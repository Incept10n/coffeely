-- coffeely: push-уведомления (веха M13).
--
-- 1. device_tokens — токены устройств от провайдера (FCM сейчас, RuStore/APNs
--    позже). Токен привязан к установке приложения, а не к пользователю:
--    на один аккаунт их может быть несколько, при входе другим аккаунтом
--    токен перепривязывается, при выходе — отзывается.
--    UNIQUE(provider, token) — один и тот же токен не может жить у двух людей.
-- 2. push_outbox — очередь на отправку. Пишется в той же транзакции, что и
--    изменение заказа, поэтому «заказ готов» не теряется при падении процесса
--    между коммитом и отправкой. dedup_key + ON CONFLICT гасят дубли при
--    ретраях и при работе двух реплик (у каждой свой воркер, SKIP LOCKED).
--    payload — факты события; текст уведомления собирает отправитель, чтобы
--    правка формулировок не требовала переписывать очередь.

BEGIN;

CREATE TABLE device_tokens (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id      uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    provider     text NOT NULL,
    platform     text NOT NULL,
    token        text NOT NULL,
    app_version  text NOT NULL DEFAULT '',
    device_model text NOT NULL DEFAULT '',
    created_at   timestamptz NOT NULL DEFAULT now(),
    last_seen_at timestamptz NOT NULL DEFAULT now(),
    revoked_at   timestamptz,
    CONSTRAINT device_tokens_provider_check CHECK (provider IN ('fcm', 'rustore', 'apns')),
    CONSTRAINT device_tokens_platform_check CHECK (platform IN ('android', 'ios')),
    CONSTRAINT device_tokens_unique UNIQUE (provider, token)
);

CREATE INDEX device_tokens_user_idx ON device_tokens (user_id) WHERE revoked_at IS NULL;

CREATE TABLE push_outbox (
    id         bigserial PRIMARY KEY,
    user_id    uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    kind       text NOT NULL,
    dedup_key  text NOT NULL,
    payload    jsonb NOT NULL DEFAULT '{}'::jsonb,
    attempts   int NOT NULL DEFAULT 0,
    next_at    timestamptz NOT NULL DEFAULT now(),
    sent_at    timestamptz,
    failed_at  timestamptz,
    last_error text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT push_outbox_dedup UNIQUE (dedup_key)
);

-- Индекс ровно под запрос воркера: «что пора отправить».
CREATE INDEX push_outbox_due_idx ON push_outbox (next_at)
    WHERE sent_at IS NULL AND failed_at IS NULL;

COMMIT;
