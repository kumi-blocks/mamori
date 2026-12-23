-- +goose Up
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '60s';

CREATE TABLE simulations (
    tenant_id       uuid        NOT NULL,
    id              uuid        NOT NULL,
    policy_id       uuid        NOT NULL,
    policy_revision bigint      NOT NULL,
    content         jsonb       NOT NULL,
    context         text        NOT NULL,
    mode            text        NOT NULL CHECK (mode IN ('advisory', 'enforce')),
    range_start     timestamptz NOT NULL,
    range_end       timestamptz NOT NULL,
    status          text        NOT NULL CHECK (status IN ('pending', 'running', 'done', 'failed')),
    run             bigint      NOT NULL DEFAULT 0,
    evaluated       bigint      NOT NULL DEFAULT 0,
    leased_until    timestamptz,
    failure         text        NOT NULL DEFAULT '',
    report          jsonb,
    requested_by    text        NOT NULL,
    created_at      timestamptz NOT NULL,
    finished_at     timestamptz,
    PRIMARY KEY (tenant_id, id)
);

CREATE UNIQUE INDEX simulations_open_key ON simulations (tenant_id) WHERE status IN ('pending', 'running');

ALTER TABLE simulations ENABLE ROW LEVEL SECURITY;
ALTER TABLE simulations FORCE ROW LEVEL SECURITY;
CREATE POLICY simulations_tenant ON simulations
    USING (tenant_id = NULLIF(current_setting('kumi.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('kumi.tenant_id', true), '')::uuid);
