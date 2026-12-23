package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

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
	return s.collectDecisions(ctx, "list_decisions", selectDecision+where+` ORDER BY id DESC LIMIT @limit`, args)
}

// ListOpenReviews leaves out a review past its deadline, which nobody can answer, before the worker gets to it.
func (s *Store) ListOpenReviews(ctx context.Context, contextName string, now time.Time, req page.Request) ([]domain.Decision, error) {
	args := pgx.NamedArgs{"limit": req.FetchLimit(), "now": now}
	where := `WHERE status = 'in_review' AND expires_at > @now`
	if req.After != nil {
		where += ` AND id > @after`
		args["after"] = req.After.ID
	}
	if contextName != "" {
		where += ` AND context = @context`
		args["context"] = contextName
	}
	return s.collectDecisions(ctx, "list_open_reviews", selectDecision+where+` ORDER BY id LIMIT @limit`, args)
}

func (s *Store) collectDecisions(ctx context.Context, operation, sql string, args pgx.NamedArgs) ([]domain.Decision, error) {
	var out []domain.Decision
	err := s.Read(ctx, operation, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, sql, args)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.Decision, error) { return scanDecision(row) })
		return err
	})
	return out, err
}

func (s *Store) FindDecision(ctx context.Context, id ids.UUID) (domain.Reviewed, error) {
	var out domain.Reviewed
	err := s.Read(ctx, "find_decision", func(ctx context.Context, tx pgx.Tx) error {
		batch := &pgx.Batch{}
		queueReviewed(batch, id, `WHERE id = $1`, &out)
		return tx.SendBatch(ctx, batch).Close()
	})
	return out, toNotFound(err)
}

func queueReviewed(batch *pgx.Batch, id ids.UUID, where string, out *domain.Reviewed) {
	batch.Queue(selectDecision+where, id).QueryRow(func(row pgx.Row) error {
		var err error
		out.Decision, err = scanDecision(row)
		return err
	})
	batch.Queue(selectRequest, id).QueryRow(func(row pgx.Row) error {
		var encoded []byte
		if err := row.Scan(&encoded); err != nil || encoded == nil {
			return err
		}
		out.Request = &domain.Request{}
		if err := json.Unmarshal(encoded, out.Request); err != nil {
			return fmt.Errorf("decision: decode request of %s: %w", id, err)
		}
		return nil
	})
	batch.Queue(selectReview, id).QueryRow(func(row pgx.Row) error {
		var review domain.Review
		err := row.Scan(&review.Resolution, &review.Reason, &review.ReviewedBy, &review.ReviewedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		out.Review = &review
		return err
	})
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
