package query

import (
	"context"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-core/go/page"

	"github.com/kumi-blocks/mamori/internal/decision/domain"
)

type Queries struct {
	reader domain.Reader
}

func New(reader domain.Reader) *Queries {
	return &Queries{reader: reader}
}

func (q *Queries) ListDecisions(ctx context.Context, filter domain.Filter, req page.Request) (page.Page[domain.Decision], error) {
	items, err := q.reader.ListDecisions(ctx, filter, req)
	if err != nil {
		return page.Page[domain.Decision]{}, err
	}
	return page.Build(items, req, toCursor), nil
}

func (q *Queries) ListOpenReviews(ctx context.Context, contextName string, now time.Time, req page.Request) (page.Page[domain.Decision], error) {
	items, err := q.reader.ListOpenReviews(ctx, contextName, now, req)
	if err != nil {
		return page.Page[domain.Decision]{}, err
	}
	return page.Build(items, req, toCursor), nil
}

func toCursor(d domain.Decision) page.Cursor { return page.Cursor{ID: d.ID} }

func (q *Queries) FindDecision(ctx context.Context, id ids.UUID) (domain.Reviewed, error) {
	return q.reader.FindDecision(ctx, id)
}

// FindOwnDecision finds only a decision that clientID asked for.
func (q *Queries) FindOwnDecision(ctx context.Context, id ids.UUID, clientID string) (domain.Decision, error) {
	return q.reader.FindOwnDecision(ctx, id, clientID)
}
