package query

import (
	"context"
	"strconv"

	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-core/go/page"

	"github.com/kumi-blocks/mamori/internal/policy/domain"
)

type Queries struct {
	reader domain.Reader
}

func New(reader domain.Reader) *Queries {
	return &Queries{reader: reader}
}

func (q *Queries) ListPolicies(ctx context.Context, req page.Request) (page.Page[domain.PolicySummary], error) {
	items, err := q.reader.ListPolicies(ctx, req)
	if err != nil {
		return page.Page[domain.PolicySummary]{}, err
	}
	return page.Build(items, req, func(p domain.PolicySummary) page.Cursor { return page.Cursor{ID: p.ID} }), nil
}

func (q *Queries) FindPolicy(ctx context.Context, id ids.UUID) (domain.Policy, error) {
	return q.reader.FindPolicy(ctx, id)
}

// ListVersions answers 404 for a policy that does not exist, and an empty page for one that was never published.
func (q *Queries) ListVersions(ctx context.Context, policyID ids.UUID, req page.Request) (page.Page[domain.VersionSummary], error) {
	if _, err := q.reader.FindPolicy(ctx, policyID); err != nil {
		return page.Page[domain.VersionSummary]{}, err
	}
	items, err := q.reader.ListVersions(ctx, policyID, req)
	if err != nil {
		return page.Page[domain.VersionSummary]{}, err
	}
	return page.Build(items, req, func(v domain.VersionSummary) page.Cursor {
		return page.Cursor{Key: strconv.FormatInt(v.Number, 10), ID: policyID}
	}), nil
}

func (q *Queries) FindVersion(ctx context.Context, policyID ids.UUID, number int64) (domain.Version, error) {
	return q.reader.LoadVersion(ctx, policyID, number)
}

func (q *Queries) ListContexts(ctx context.Context, req page.Request) (page.Page[domain.Binding], error) {
	items, err := q.reader.ListBindings(ctx, req)
	if err != nil {
		return page.Page[domain.Binding]{}, err
	}
	return page.Build(items, req, func(b domain.Binding) page.Cursor { return page.Cursor{Key: b.Context, ID: b.PolicyID} }), nil
}
