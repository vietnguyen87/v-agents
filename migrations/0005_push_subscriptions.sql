-- Web Push subscriptions: one row per device, owned by the client token that registered it.
-- endpoint is a capability URL (never listed back to clients); p256dh and auth are base64url.
-- key_hash identifies the VAPID key the subscription was made with.
CREATE TABLE push_subscriptions (
    id              TEXT PRIMARY KEY,
    token_id        TEXT NOT NULL REFERENCES client_tokens(id) ON DELETE CASCADE,
    endpoint        TEXT NOT NULL UNIQUE,
    p256dh          TEXT NOT NULL,
    auth            TEXT NOT NULL,
    key_hash        TEXT NOT NULL,
    created_at      DATETIME NOT NULL,
    last_success_at DATETIME,
    last_error      TEXT NOT NULL DEFAULT '',
    last_error_at   DATETIME
);
CREATE INDEX idx_push_subscriptions_token ON push_subscriptions(token_id);
