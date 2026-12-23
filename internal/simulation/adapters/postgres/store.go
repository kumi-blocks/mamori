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
	pgstore "github.com/kumi-blocks/libs/kumi-store/go/postgres"

	"github.com/kumi-blocks/mamori/internal/errcodes"
	"github.com/kumi-blocks/mamori/internal/platform/pgtx"
	"github.com/kumi-blocks/mamori/internal/simulation/domain"
)

// Store is the simulations of the tenant in ctx. Row level security keeps every query to that tenant.
type Store struct {
	pgtx.Runner
}

var (
	_ domain.Store  = (*Store)(nil)
	_ domain.Reader = (*Store)(nil)
)

func NewStore(db *pgstore.DB) *Store { return &Store{Runner: pgtx.NewRunner(db)} }

const (
	summaryColumns = `id, policy_id, policy_revision, context, mode, range_start, range_end, status, run, evaluated, failure, requested_by,
created_at, finished_at`

	insertSimulation = `INSERT INTO simulations
(tenant_id, id, policy_id, policy_revision, content, context, mode, range_start, range_end, status, requested_by, created_at)
VALUES (current_setting('kumi.tenant_id')::uuid, $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`

	claimNext = `UPDATE simulations SET status = 'running', run = run + 1, evaluated = 0, leased_until = $2
WHERE id = (SELECT id FROM simulations WHERE status = 'pending' OR (status = 'running' AND leased_until <= $1)
ORDER BY id LIMIT 1 FOR UPDATE SKIP LOCKED)
RETURNING ` + summaryColumns + `, content, report`

	updateProgress = `UPDATE simulations SET evaluated = $3, leased_until = $4 WHERE id = $1 AND run = $2 AND status = 'running'`

	updateFinished = `UPDATE simulations SET status = $3, evaluated = $4, failure = $5, report = $6, finished_at = $7, leased_until = NULL
WHERE id = $1 AND run = $2 AND status = 'running'`
)

func (s *Store) CreateSimulation(ctx context.Context, m domain.Simulation) error {
	content, err := json.Marshal(m.Draft.Content)
	if err != nil {
		return fmt.Errorf("simulation: encode draft: %w", err)
	}
	return s.Write(ctx, "create_simulation", func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, insertSimulation, m.ID, m.Draft.PolicyID, m.Draft.Revision, content, m.Context, m.Mode, m.From, m.To,
			m.Status, m.RequestedBy, m.CreatedAt)
		if pgtx.IsUniqueViolation(err) {
			return errs.New(errcodes.SimulationOpen, "wait for the simulation that is open to end")
		}
		return err
	})
}

func (s *Store) ClaimNext(ctx context.Context, now, until time.Time) (domain.Simulation, bool, error) {
	var out domain.Simulation
	err := s.Write(ctx, "claim_simulation", func(ctx context.Context, tx pgx.Tx) error {
		var err error
		out, err = scanFull(tx.QueryRow(ctx, claimNext, now, until))
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return out, false, nil
	}
	return out, err == nil, err
}

func (s *Store) SaveProgress(ctx context.Context, m domain.Simulation, until time.Time) error {
	return s.updateRun(ctx, "save_simulation_progress", updateProgress, m.ID, m.Run, m.Evaluated, until)
}

func (s *Store) FinishSimulation(ctx context.Context, m domain.Simulation) error {
	var report []byte
	if m.Report != nil {
		var err error
		if report, err = json.Marshal(m.Report); err != nil {
			return fmt.Errorf("simulation: encode report: %w", err)
		}
	}
	return s.updateRun(ctx, "finish_simulation", updateFinished, m.ID, m.Run, m.Status, m.Evaluated, m.Failure, report, m.FinishedAt)
}

func (s *Store) updateRun(ctx context.Context, operation, sql string, args ...any) error {
	return s.Write(ctx, operation, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, sql, args...)
		if err == nil && tag.RowsAffected() == 0 {
			return domain.ErrLostRun
		}
		return err
	})
}

func (s *Store) ListSimulations(ctx context.Context, policyID ids.UUID, req page.Request) ([]domain.Simulation, error) {
	args := pgx.NamedArgs{"limit": req.FetchLimit()}
	where := ` WHERE true`
	if req.After != nil {
		where += ` AND id < @after`
		args["after"] = req.After.ID
	}
	if !policyID.IsNil() {
		where += ` AND policy_id = @policy`
		args["policy"] = policyID
	}
	var out []domain.Simulation
	err := s.Read(ctx, "list_simulations", func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+summaryColumns+` FROM simulations`+where+` ORDER BY id DESC LIMIT @limit`, args)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.Simulation, error) {
			var m domain.Simulation
			scanErr := row.Scan(listSummary(&m)...)
			return m, scanErr
		})
		return err
	})
	return out, err
}

func (s *Store) FindSimulation(ctx context.Context, id ids.UUID) (domain.Simulation, error) {
	var out domain.Simulation
	err := s.Read(ctx, "find_simulation", func(ctx context.Context, tx pgx.Tx) error {
		var err error
		out, err = scanFull(tx.QueryRow(ctx, `SELECT `+summaryColumns+`, content, report FROM simulations WHERE id = $1`, id))
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return out, errs.New(errs.NotFound, "simulation not found")
	}
	return out, err
}

func listSummary(m *domain.Simulation) []any {
	return []any{
		&m.ID, &m.Draft.PolicyID, &m.Draft.Revision, &m.Context, &m.Mode, &m.From, &m.To, &m.Status, &m.Run, &m.Evaluated, &m.Failure,
		&m.RequestedBy, &m.CreatedAt, &m.FinishedAt,
	}
}

func scanFull(row pgx.Row) (domain.Simulation, error) {
	var (
		m               domain.Simulation
		content, report []byte
	)
	if err := row.Scan(append(listSummary(&m), &content, &report)...); err != nil {
		return m, err
	}
	if err := json.Unmarshal(content, &m.Draft.Content); err != nil {
		return m, fmt.Errorf("simulation: decode draft of %s: %w", m.ID, err)
	}
	if report == nil {
		return m, nil
	}
	m.Report = &domain.Report{}
	if err := json.Unmarshal(report, m.Report); err != nil {
		return m, fmt.Errorf("simulation: decode report of %s: %w", m.ID, err)
	}
	return m, nil
}
