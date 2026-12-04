-- SmartDesk schema (see CIE511 document, section 3.6).

CREATE TABLE users (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name          text        NOT NULL,
    email         text        NOT NULL,
    password_hash text        NOT NULL,
    role          text        NOT NULL CHECK (role IN ('customer','technician','supervisor')),
    status        text        NOT NULL DEFAULT 'active' CHECK (status IN ('active','inactive')),
    skills        text[]      NOT NULL DEFAULT '{}',
    level         text,
    created_at    timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX users_email_key ON users (lower(email));

CREATE TABLE refresh_tokens (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id     uuid        NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    family_id   uuid        NOT NULL,
    token_hash  text        NOT NULL UNIQUE,
    expires_at  timestamptz NOT NULL,
    revoked_at  timestamptz,
    created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX refresh_tokens_family_idx ON refresh_tokens (family_id);

CREATE TABLE device_tokens (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id    uuid        NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    token      text        NOT NULL UNIQUE,
    platform   text        NOT NULL CHECK (platform IN ('android','ios')),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX device_tokens_user_idx ON device_tokens (user_id);

CREATE TABLE sla_policies (
    priority           text PRIMARY KEY CHECK (priority IN ('low','medium','high','urgent')),
    response_minutes   int  NOT NULL CHECK (response_minutes > 0),
    resolution_minutes int  NOT NULL CHECK (resolution_minutes >= response_minutes)
);
INSERT INTO sla_policies (priority, response_minutes, resolution_minutes) VALUES
    ('urgent', 15,  60),
    ('high',   60,  240),
    ('medium', 240, 480),
    ('low',    480, 1440);

CREATE TABLE tickets (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    seq          bigserial   NOT NULL UNIQUE,
    customer_id  uuid        NOT NULL REFERENCES users(id),
    subject      text        NOT NULL,
    description  text        NOT NULL,
    category     text        NOT NULL CHECK (category IN ('network_server','software','hardware','account','other')),
    priority     text        NOT NULL CHECK (priority IN ('low','medium','high','urgent')),
    status       text        NOT NULL CHECK (status IN ('open','assigned','in_progress','waiting_customer','escalated','resolved','closed')),
    probability  numeric(5,4) NOT NULL DEFAULT 0,
    needs_review boolean     NOT NULL DEFAULT false,
    version      int         NOT NULL DEFAULT 1,
    asset        text        NOT NULL DEFAULT '',
    location     text        NOT NULL DEFAULT '',
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now(),
    closed_at    timestamptz
);
CREATE INDEX tickets_customer_idx ON tickets (customer_id, created_at DESC);
CREATE INDEX tickets_status_idx   ON tickets (status, priority);
CREATE INDEX tickets_review_idx   ON tickets (created_at DESC) WHERE needs_review;

CREATE TABLE ml_predictions (
    id                 uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    ticket_id          uuid        NOT NULL REFERENCES tickets(id) ON DELETE CASCADE,
    predicted_priority text        NOT NULL,
    class_scores       jsonb       NOT NULL,
    confidence         numeric(5,4) NOT NULL,
    model_version      text        NOT NULL,
    needs_review       boolean     NOT NULL,
    active             boolean     NOT NULL DEFAULT true,
    created_at         timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX ml_predictions_active_key ON ml_predictions (ticket_id) WHERE active;

-- Supervisor corrections, kept separately as future retraining data.
CREATE TABLE priority_overrides (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    ticket_id     uuid        NOT NULL REFERENCES tickets(id) ON DELETE CASCADE,
    supervisor_id uuid        NOT NULL REFERENCES users(id),
    old_priority  text        NOT NULL,
    new_priority  text        NOT NULL,
    reason        text        NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE sla_tracking (
    ticket_id           uuid PRIMARY KEY REFERENCES tickets(id) ON DELETE CASCADE,
    response_deadline   timestamptz NOT NULL,
    resolution_deadline timestamptz NOT NULL,
    responded_at        timestamptz,
    resolved_at         timestamptz,
    -- 0 normal, 1 near breach (warned), 2 breached (auto-escalated)
    escalation_level    int         NOT NULL DEFAULT 0
);
CREATE INDEX sla_tracking_deadline_idx ON sla_tracking (resolution_deadline) WHERE resolved_at IS NULL;

CREATE TABLE assignments (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    ticket_id     uuid        NOT NULL REFERENCES tickets(id) ON DELETE CASCADE,
    technician_id uuid        NOT NULL REFERENCES users(id),
    assigned_at   timestamptz NOT NULL DEFAULT now(),
    accepted_at   timestamptz,
    status        text        NOT NULL DEFAULT 'active' CHECK (status IN ('active','reassigned','completed'))
);
CREATE UNIQUE INDEX assignments_active_key ON assignments (ticket_id) WHERE status = 'active';
CREATE INDEX assignments_tech_idx ON assignments (technician_id) WHERE status = 'active';

CREATE TABLE comments (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    ticket_id  uuid        NOT NULL REFERENCES tickets(id) ON DELETE CASCADE,
    author_id  uuid        NOT NULL REFERENCES users(id),
    body       text        NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX comments_ticket_idx ON comments (ticket_id, created_at);

CREATE TABLE attachments (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    ticket_id   uuid        NOT NULL REFERENCES tickets(id) ON DELETE CASCADE,
    uploader_id uuid        NOT NULL REFERENCES users(id),
    kind        text        NOT NULL CHECK (kind IN ('report','proof')),
    filename    text        NOT NULL,
    mime        text        NOT NULL,
    size_bytes  bigint      NOT NULL,
    object_key  text        NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX attachments_ticket_idx ON attachments (ticket_id);

CREATE TABLE surveys_csat (
    ticket_id    uuid PRIMARY KEY REFERENCES tickets(id) ON DELETE CASCADE,
    rating       smallint    NOT NULL CHECK (rating BETWEEN 1 AND 5),
    comment      text        NOT NULL DEFAULT '',
    submitted_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE notifications (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id    uuid        NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    type       text        NOT NULL,
    ticket_id  uuid        REFERENCES tickets(id) ON DELETE CASCADE,
    title      text        NOT NULL,
    body       text        NOT NULL,
    read_at    timestamptz,
    pushed_at  timestamptz,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX notifications_user_idx   ON notifications (user_id, created_at DESC);
CREATE INDEX notifications_unpushed_idx ON notifications (created_at) WHERE pushed_at IS NULL;

CREATE TABLE audit_logs (
    id             bigserial PRIMARY KEY,
    ticket_id      uuid        REFERENCES tickets(id) ON DELETE CASCADE,
    actor_id       uuid        REFERENCES users(id),
    action         text        NOT NULL,
    old_value      text        NOT NULL DEFAULT '',
    new_value      text        NOT NULL DEFAULT '',
    correlation_id text        NOT NULL DEFAULT '',
    created_at     timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX audit_logs_ticket_idx ON audit_logs (ticket_id, id);

CREATE TABLE idempotency_keys (
    user_id         uuid        NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    key             text        NOT NULL,
    request_hash    text        NOT NULL,
    response_status int,
    response_body   jsonb,
    created_at      timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, key)
);
