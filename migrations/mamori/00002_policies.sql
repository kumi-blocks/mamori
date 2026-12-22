-- +goose Up
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '60s';

CREATE TABLE policies (
    tenant_id          uuid        NOT NULL,
    id                 uuid        NOT NULL,
    name               text        NOT NULL,
    draft              jsonb       NOT NULL,
    draft_revision     bigint      NOT NULL,
    published_version  bigint      NOT NULL DEFAULT 0,
    published_revision bigint      NOT NULL DEFAULT 0,
    created_at         timestamptz NOT NULL,
    updated_at         timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT policies_name_key UNIQUE (tenant_id, name)
);

CREATE TABLE policy_versions (
    tenant_id     uuid        NOT NULL,
    policy_id     uuid        NOT NULL,
    version       bigint      NOT NULL,
    content       jsonb       NOT NULL,
    reverted_from bigint      NOT NULL DEFAULT 0,
    published_by  text        NOT NULL,
    published_at  timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, policy_id, version),
    FOREIGN KEY (tenant_id, policy_id) REFERENCES policies (tenant_id, id)
);

CREATE TABLE contexts (
    tenant_id  uuid        NOT NULL,
    name       text        NOT NULL,
    policy_id  uuid        NOT NULL,
    mode       text        NOT NULL CHECK (mode IN ('off', 'advisory', 'enforce')),
    revision   bigint      NOT NULL,
    updated_at timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, name),
    FOREIGN KEY (tenant_id, policy_id) REFERENCES policies (tenant_id, id)
);

ALTER TABLE policies ENABLE ROW LEVEL SECURITY;
ALTER TABLE policies FORCE ROW LEVEL SECURITY;
CREATE POLICY policies_tenant ON policies
    USING (tenant_id = NULLIF(current_setting('kumi.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('kumi.tenant_id', true), '')::uuid);

ALTER TABLE policy_versions ENABLE ROW LEVEL SECURITY;
ALTER TABLE policy_versions FORCE ROW LEVEL SECURITY;
CREATE POLICY policy_versions_tenant ON policy_versions
    USING (tenant_id = NULLIF(current_setting('kumi.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('kumi.tenant_id', true), '')::uuid);

ALTER TABLE contexts ENABLE ROW LEVEL SECURITY;
ALTER TABLE contexts FORCE ROW LEVEL SECURITY;
CREATE POLICY contexts_tenant ON contexts
    USING (tenant_id = NULLIF(current_setting('kumi.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('kumi.tenant_id', true), '')::uuid);
