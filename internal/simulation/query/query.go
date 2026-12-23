package query

import (
	"context"

	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-core/go/page"

	"github.com/kumi-blocks/mamori/internal/simulation/domain"
)

type Queries struct {
	reader domain.Reader
}

func New(reader domain.Reader) *Queries { return &Queries{reader: reader} }

func (q *Queries) ListSimulations(ctx context.Context, policyID ids.UUID, req page.Request) (page.Page[domain.Simulation], error) {
	items, err := q.reader.ListSimulations(ctx, policyID, req)
	if err != nil {
		return page.Page[domain.Simulation]{}, err
	}
	return page.Build(items, req, func(s domain.Simulation) page.Cursor { return page.Cursor{ID: s.ID} }), nil
}

func (q *Queries) FindSimulation(ctx context.Context, id ids.UUID) (domain.Simulation, error) {
	return q.reader.FindSimulation(ctx, id)
}
