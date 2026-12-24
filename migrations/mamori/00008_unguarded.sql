-- +goose Up
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '60s';

-- Both are set only for a transaction that happened without a decision: occurred_at is when the caller says it did, and
-- created_at stays when Mamori learned of it.
ALTER TABLE decisions
    ADD COLUMN occurred_at timestamptz,
    ADD COLUMN unguarded_reason text;
