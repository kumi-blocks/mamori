-- +goose Up
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '60s';

-- A repeat is compared with the request that was kept. The hash covered the metadata that was not, and a short value could
-- be found from it by trying them all.
-- reason: no environment runs a version that writes it, the first installation starts after this one
-- squawk-ignore ban-drop-column
ALTER TABLE decisions DROP COLUMN request_hash;

-- From here on NULL means that a rule goes through the whole map, and never that nobody looked. SQL cannot tell which keys
-- an expression reads, so a policy older than 00009 that may read metadata has to be created again.
--
-- The owner is held by row level security too, so it is lifted to see the policies of every tenant.
ALTER TABLE policies NO FORCE ROW LEVEL SECURITY;
ALTER TABLE policy_versions NO FORCE ROW LEVEL SECURITY;

UPDATE policies SET draft_metadata = '{}' WHERE draft_metadata IS NULL AND position('metadata' IN draft::text) = 0;

UPDATE policies p SET published_metadata = '{}'
WHERE p.published_metadata IS NULL
  AND NOT EXISTS (SELECT 1 FROM policy_versions v
                  WHERE v.tenant_id = p.tenant_id AND v.policy_id = p.id AND v.version = p.published_version
                    AND position('metadata' IN v.content::text) > 0);

-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM policies WHERE draft_metadata IS NULL OR published_metadata IS NULL) THEN
        RAISE EXCEPTION 'mamori: a policy reads metadata and may be older than the columns that say which'
            USING HINT = 'Only a local environment can have one. Create the environment again.';
    END IF;
END
$$;
-- +goose StatementEnd

ALTER TABLE policies FORCE ROW LEVEL SECURITY;
ALTER TABLE policy_versions FORCE ROW LEVEL SECURITY;
