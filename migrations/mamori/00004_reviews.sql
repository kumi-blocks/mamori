-- +goose Up
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '60s';

CREATE TABLE decision_reviews (
    tenant_id   uuid        NOT NULL,
    decision_id uuid        NOT NULL,
    attempt     bigint      NOT NULL,
    resolution  text        NOT NULL CHECK (resolution IN ('approved', 'refused')),
    reason      text        NOT NULL,
    reviewed_by text        NOT NULL,
    reviewed_at timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, decision_id, attempt)
);

ALTER TABLE decision_reviews ENABLE ROW LEVEL SECURITY;
ALTER TABLE decision_reviews FORCE ROW LEVEL SECURITY;
CREATE POLICY decision_reviews_tenant ON decision_reviews
    USING (tenant_id = NULLIF(current_setting('kumi.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('kumi.tenant_id', true), '')::uuid);
