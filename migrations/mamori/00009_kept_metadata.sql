-- +goose Up
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '60s';

-- The keys of the metadata that the rules read. NULL is all of them, also for what was saved before this column.
ALTER TABLE policies ADD COLUMN draft_metadata text[], ADD COLUMN published_metadata text[];
