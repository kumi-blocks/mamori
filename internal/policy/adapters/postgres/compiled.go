package postgres

import (
	"context"
	"errors"

	lru "github.com/hashicorp/golang-lru/v2"
	"github.com/jackc/pgx/v5"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/tenancy"

	"github.com/kumi-blocks/mamori/internal/policy/domain"
	"github.com/kumi-blocks/mamori/internal/policy/policyapi"
)

const selectInForce = `SELECT c.mode, c.policy_id, p.published_version, p.published_metadata, p.draft_metadata
FROM contexts c JOIN policies p ON p.tenant_id = c.tenant_id AND p.id = c.policy_id
WHERE c.name = $1`

type versionKey struct {
	tenantID ids.UUID
	policyID ids.UUID
	version  int64
}

// CompiledPolicies keeps the versions this instance compiled. A version never changes, so an entry is never stale;
// which version is in force is read from the database every time.
type CompiledPolicies struct {
	versions *lru.Cache[versionKey, *domain.Compiled]
}

var _ policyapi.Policies = (*CompiledPolicies)(nil)

func NewCompiledPolicies(size int) (*CompiledPolicies, error) {
	versions, err := lru.New[versionKey, *domain.Compiled](size)
	if err != nil {
		return nil, err
	}
	return &CompiledPolicies{versions: versions}, nil
}

func (c *CompiledPolicies) QueueInForce(batch *pgx.Batch, name string, out *policyapi.InForce) {
	batch.Queue(selectInForce, name).QueryRow(func(row pgx.Row) error {
		var published, draft []string
		err := row.Scan(&out.Mode, &out.PolicyID, &out.Version, &published, &draft)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		out.Keeps = toReads(published).Join(toReads(draft))
		return err
	})
}

func (c *CompiledPolicies) Load(ctx context.Context, tx pgx.Tx, inForce policyapi.InForce) (*policyapi.Compiled, error) {
	tenant, err := tenancy.Require(ctx)
	if err != nil {
		return nil, err
	}
	key := versionKey{tenantID: tenant.ID, policyID: inForce.PolicyID, version: inForce.Version}
	if compiled, ok := c.versions.Get(key); ok {
		return compiled, nil
	}
	version, err := loadVersion(ctx, tx, inForce.PolicyID, inForce.Version)
	if err != nil {
		return nil, err
	}
	compiled, err := version.Content.Compile()
	if err != nil {
		return nil, err
	}
	c.versions.Add(key, compiled)
	return compiled, nil
}
