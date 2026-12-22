-- +goose Up
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '60s';

CREATE TABLE decisions (
    tenant_id        uuid        NOT NULL,
    id               uuid        NOT NULL,
    client_id        text        NOT NULL,
    idempotency_key  text        NOT NULL,
    request_hash     bytea       NOT NULL,
    context          text        NOT NULL,
    operation        text        NOT NULL,
    asset            text        NOT NULL,
    amount           bigint      NOT NULL CHECK (amount > 0),
    policy_id        uuid        NOT NULL,
    policy_version   bigint      NOT NULL,
    mode             text        NOT NULL CHECK (mode IN ('off', 'advisory', 'enforce')),
    status           text        NOT NULL CHECK (status IN ('reserved', 'in_review', 'denied', 'confirmed', 'released', 'expired')),
    attempt          bigint      NOT NULL,
    outcome          text        NOT NULL CHECK (outcome IN ('allow', 'review', 'deny')),
    verdict          text        NOT NULL CHECK (verdict IN ('allow', 'review', 'deny')),
    findings         jsonb       NOT NULL,
    late             boolean     NOT NULL DEFAULT false,
    confirmed_amount bigint      CHECK (confirmed_amount > 0),
    created_at       timestamptz NOT NULL,
    decided_at       timestamptz NOT NULL,
    expires_at       timestamptz,
    settled_at       timestamptz,
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT decisions_request_key UNIQUE (tenant_id, client_id, idempotency_key)
);

CREATE INDEX decisions_context_idx ON decisions (tenant_id, context, id);
CREATE INDEX decisions_verdict_idx ON decisions (tenant_id, verdict, id) WHERE verdict <> 'allow';
CREATE INDEX decisions_open_idx ON decisions (tenant_id, expires_at) WHERE status IN ('reserved', 'in_review');

CREATE TABLE decision_requests (
    tenant_id   uuid        NOT NULL,
    decision_id uuid        NOT NULL,
    request     jsonb       NOT NULL,
    created_at  timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, decision_id)
);

CREATE INDEX decision_requests_age_idx ON decision_requests (tenant_id, created_at);

CREATE TABLE decision_reservations (
    tenant_id    uuid   NOT NULL,
    decision_id  uuid   NOT NULL,
    attempt      bigint NOT NULL,
    limit_key    text   NOT NULL,
    subject      text   NOT NULL,
    period_start date   NOT NULL,
    measure      text   NOT NULL CHECK (measure IN ('amount', 'count')),
    value        bigint NOT NULL CHECK (value > 0),
    ceiling      bigint NOT NULL CHECK (ceiling >= 0),
    PRIMARY KEY (tenant_id, decision_id, attempt, limit_key, subject)
);

-- bound is the ceiling of the last reservation: the DO UPDATE of a reservation reads it from EXCLUDED, which only has
-- the columns of the table. Half of each page is free so that the update of a busy counter stays in its page.
CREATE TABLE limit_counters (
    tenant_id    uuid   NOT NULL,
    context      text   NOT NULL,
    limit_key    text   NOT NULL,
    subject      text   NOT NULL,
    period_start date   NOT NULL,
    reserved     bigint NOT NULL CHECK (reserved >= 0),
    confirmed    bigint NOT NULL CHECK (confirmed >= 0),
    bound        bigint NOT NULL,
    PRIMARY KEY (tenant_id, context, limit_key, subject, period_start)
) WITH (fillfactor = 50);

CREATE INDEX limit_counters_age_idx ON limit_counters (tenant_id, period_start);

ALTER TABLE decisions ENABLE ROW LEVEL SECURITY;
ALTER TABLE decisions FORCE ROW LEVEL SECURITY;
CREATE POLICY decisions_tenant ON decisions
    USING (tenant_id = NULLIF(current_setting('kumi.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('kumi.tenant_id', true), '')::uuid);

ALTER TABLE decision_requests ENABLE ROW LEVEL SECURITY;
ALTER TABLE decision_requests FORCE ROW LEVEL SECURITY;
CREATE POLICY decision_requests_tenant ON decision_requests
    USING (tenant_id = NULLIF(current_setting('kumi.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('kumi.tenant_id', true), '')::uuid);

ALTER TABLE decision_reservations ENABLE ROW LEVEL SECURITY;
ALTER TABLE decision_reservations FORCE ROW LEVEL SECURITY;
CREATE POLICY decision_reservations_tenant ON decision_reservations
    USING (tenant_id = NULLIF(current_setting('kumi.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('kumi.tenant_id', true), '')::uuid);

ALTER TABLE limit_counters ENABLE ROW LEVEL SECURITY;
ALTER TABLE limit_counters FORCE ROW LEVEL SECURITY;
CREATE POLICY limit_counters_tenant ON limit_counters
    USING (tenant_id = NULLIF(current_setting('kumi.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('kumi.tenant_id', true), '')::uuid);
