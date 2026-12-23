-- +goose NO TRANSACTION
-- +goose Up
SET lock_timeout = '5s';
SET statement_timeout = '30min';

-- reason: goose runs this file outside a transaction
-- squawk-ignore ban-concurrent-index-creation-in-transaction
DROP INDEX CONCURRENTLY IF EXISTS decisions_review_idx;

-- reason: goose runs this file outside a transaction
-- squawk-ignore ban-concurrent-index-creation-in-transaction
CREATE INDEX CONCURRENTLY IF NOT EXISTS decisions_review_idx ON decisions (tenant_id, id) WHERE status = 'in_review';

RESET lock_timeout;
RESET statement_timeout;
