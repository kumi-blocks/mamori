package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-core/go/page"

	"github.com/kumi-blocks/mamori/internal/decision/domain"
)

func (s *Store) ListDecisions(ctx context.Context, filter domain.Filter, req page.Request) ([]domain.Decision, error) {
	args := pgx.NamedArgs{"limit": req.FetchLimit()}
	where := `WHERE true`
	if req.After != nil {
		where += ` AND id < @after`
		args["after"] = req.After.ID
	}
	if filter.Context != "" {
		where += ` AND context = @context`
		args["context"] = filter.Context
	}
	if filter.Verdict != "" {
		where += ` AND verdict = @verdict`
		args["verdict"] = string(filter.Verdict)
		if filter.Verdict != "allow" {
			where += ` AND verdict <> 'allow'`
		}
	}
	var out []domain.Decision
	err := s.Read(ctx, "list_decisions", func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, selectDecision+where+` ORDER BY id DESC LIMIT @limit`, args)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.Decision, error) { return scanDecision(row) })
		return err
	})
	return out, err
}

func (s *Store) FindDecision(ctx context.Context, id ids.UUID) (domain.Decision, *domain.Request, error) {
	var (
		decision domain.Decision
		request  *domain.Request
	)
	err := s.Read(ctx, "find_decision", func(ctx context.Context, tx pgx.Tx) error {
		var encoded []byte
		batch := &pgx.Batch{}
		batch.Queue(selectDecision+`WHERE id = $1`, id).QueryRow(func(row pgx.Row) error {
			var err error
			decision, err = scanDecision(row)
			return err
		})
		batch.Queue(`SELECT (SELECT request FROM decision_requests WHERE decision_id = $1)`, id).QueryRow(func(row pgx.Row) error {
			return row.Scan(&encoded)
		})
		if err := tx.SendBatch(ctx, batch).Close(); err != nil {
			return err
		}
		if encoded == nil {
			return nil
		}
		request = &domain.Request{}
		if err := json.Unmarshal(encoded, request); err != nil {
			return fmt.Errorf("decision: decode request of %s: %w", id, err)
		}
		return nil
	})
	return decision, request, toNotFound(err)
}

func (s *Store) FindOwnDecision(ctx context.Context, id ids.UUID, clientID string) (domain.Decision, error) {
	var decision domain.Decision
	err := s.Read(ctx, "find_own_decision", func(ctx context.Context, tx pgx.Tx) error {
		var err error
		decision, err = scanDecision(tx.QueryRow(ctx, selectDecision+`WHERE id = $1 AND client_id = $2`, id, clientID))
		return err
	})
	return decision, toNotFound(err)
}

func toNotFound(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return errs.New(errs.NotFound, "decision not found")
	}
	return err
}
