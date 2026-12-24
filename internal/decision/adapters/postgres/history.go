package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/kumi-blocks/mamori/internal/decision/decisionapi"
	"github.com/kumi-blocks/mamori/internal/decision/domain"
)

var _ decisionapi.History = (*Store)(nil)

const selectHistory = `SELECT q.created_at, q.request, d.id, d.decided_at, d.mode, d.verdict, d.outcome, d.status, d.late, d.confirmed_amount,
d.expires_at, d.settled_at
FROM decision_requests q JOIN decisions d ON d.tenant_id = q.tenant_id AND d.id = q.decision_id
WHERE (q.created_at, q.decision_id) > ($1, $2) AND q.created_at < $3 AND d.context = $4
ORDER BY q.created_at, q.decision_id LIMIT $5`

func (s *Store) ReadHistory(ctx context.Context, contextName string, after decisionapi.Position, until time.Time, limit int) ([]decisionapi.Past, error) {
	var out []decisionapi.Past
	err := s.Read(ctx, "read_history", func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, selectHistory, after.AskedAt, after.ID, until, contextName, limit)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, scanPast)
		return err
	})
	return out, err
}

func scanPast(row pgx.CollectableRow) (decisionapi.Past, error) {
	var (
		p         decisionapi.Past
		encoded   []byte
		decidedAt time.Time
		request   domain.Request
	)
	err := row.Scan(&p.AskedAt, &encoded, &p.ID, &decidedAt, &p.Mode, &p.Verdict, &p.Outcome, &p.Status, &p.Late, &p.ConfirmedAmount,
		&p.ExpiresAt, &p.SettledAt)
	if err != nil {
		return p, err
	}
	if err = json.Unmarshal(encoded, &request); err != nil {
		return p, fmt.Errorf("decision: decode request of %s: %w", p.ID, err)
	}
	p.Input, p.Unguarded = request.ToInput(decidedAt), request.Unguarded != nil
	return p, nil
}
