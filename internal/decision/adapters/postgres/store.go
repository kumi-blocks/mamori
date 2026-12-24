package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	pgstore "github.com/kumi-blocks/libs/kumi-store/go/postgres"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/tenancy"

	"github.com/kumi-blocks/mamori/internal/decision/domain"
	"github.com/kumi-blocks/mamori/internal/platform/pgtx"
	"github.com/kumi-blocks/mamori/internal/policy/policyapi"
)

// Store is the decisions and counters of the tenant in ctx. Row level security keeps every query to that tenant.
type Store struct {
	pgtx.Runner
	policies policyapi.Policies
	timeout  time.Duration
}

var (
	_ domain.Store  = (*Store)(nil)
	_ domain.Reader = (*Store)(nil)
)

// NewStore gives up a transaction after timeout. Zero waits as long as it takes, for the workers.
func NewStore(db *pgstore.DB, policies policyapi.Policies, timeout time.Duration) *Store {
	return &Store{Runner: pgtx.NewRunner(db), policies: policies, timeout: timeout}
}

// RunInTx answers KUMI-0015 when the time is over, so that a queue on one counter does not keep every connection of the
// pool. Nothing says whether the commit got through: the caller repeats the request and gets the answer it has.
func (s *Store) RunInTx(ctx context.Context, fn func(ctx context.Context) error) error {
	if s.timeout <= 0 {
		return s.Runner.RunInTx(ctx, fn)
	}
	limited, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	err := s.Runner.RunInTx(limited, fn)
	var pgErr *pgconn.PgError
	lockTimedOut := errors.As(err, &pgErr) && pgErr.Code == codeLockNotAvailable
	if lockTimedOut || (err != nil && limited.Err() != nil && ctx.Err() == nil) {
		return errs.Wrap(errs.Unavailable, err, "the decision took too long, repeat the request")
	}
	return err
}

// queueLockTimeout ends a wait for a counter before the timeout of the transaction does: Postgres then drops the
// request from the queue, and the connection stays good. A cancelled context closes the connection, and the server
// only notices once it gets the lock.
func (s *Store) queueLockTimeout(batch *pgx.Batch) {
	if s.timeout > 0 {
		batch.Queue(setLockTimeout, strconv.FormatInt((s.timeout*3/4).Milliseconds(), 10))
	}
}

const (
	codeLockNotAvailable = "55P03"

	setLockTimeout = `SELECT set_config('lock_timeout', $1, true)`

	tryLockRequest = `SELECT pg_try_advisory_xact_lock(hashtextextended($1 || ' decision ' || $2 || ' ' || $3, 0))`

	decisionColumns = `id, client_id, idempotency_key, context, operation, asset, amount, policy_id, policy_version,
mode, status, attempt, outcome, verdict, findings, late, confirmed_amount, created_at, decided_at, expires_at, settled_at,
occurred_at, unguarded_reason`

	selectDecision = `SELECT ` + decisionColumns + ` FROM decisions `

	selectOpened = `SELECT ` + decisionColumns + `,
    (SELECT q.request FROM decision_requests q WHERE q.tenant_id = d.tenant_id AND q.decision_id = d.id)
FROM decisions d WHERE client_id = $1 AND idempotency_key = $2`

	insertDecision = `INSERT INTO decisions (tenant_id, ` + decisionColumns + `)
VALUES (current_setting('kumi.tenant_id')::uuid, $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18,
$19, $20, $21, $22, $23)`

	updateAttempt = `UPDATE decisions SET policy_id = $2, policy_version = $3, mode = $4, status = $5, attempt = $6, outcome = $7,
verdict = $8, findings = $9, decided_at = $10, expires_at = $11, settled_at = $12,
operation = $13, asset = $14, amount = $15
WHERE id = $1`

	updateSettled = `UPDATE decisions SET status = $2, late = $3, confirmed_amount = $4, settled_at = $5 WHERE id = $1`

	insertRequest = `INSERT INTO decision_requests (tenant_id, decision_id, request, created_at)
VALUES (current_setting('kumi.tenant_id')::uuid, $1, $2, $3)
ON CONFLICT (tenant_id, decision_id) DO UPDATE SET request = EXCLUDED.request`

	insertReservations = `INSERT INTO decision_reservations
(tenant_id, decision_id, attempt, limit_key, subject, period_start, measure, value, ceiling)
SELECT current_setting('kumi.tenant_id')::uuid, $1::uuid, $2::bigint, r.*
FROM unnest($3::text[], $4::text[], $5::date[], $6::text[], $7::bigint[], $8::bigint[]) AS r`

	insertReview = `INSERT INTO decision_reviews (tenant_id, decision_id, attempt, resolution, reason, reviewed_by, reviewed_at)
VALUES (current_setting('kumi.tenant_id')::uuid, $1, $2, $3, $4, $5, $6)`

	selectRequest = `SELECT (SELECT request FROM decision_requests WHERE decision_id = $1)`

	selectReview = `SELECT r.resolution, r.reason, r.reviewed_by, r.reviewed_at
FROM decisions d JOIN decision_reviews r ON r.tenant_id = d.tenant_id AND r.decision_id = d.id AND r.attempt = d.attempt
WHERE d.id = $1`

	deleteReservations = `DELETE FROM decision_reservations WHERE decision_id = $1 AND attempt = $2`

	selectReservations = `SELECT r.limit_key, r.subject, r.period_start, r.measure, r.value, r.ceiling
FROM decisions d JOIN decision_reservations r ON r.tenant_id = d.tenant_id AND r.decision_id = d.id AND r.attempt = d.attempt
WHERE d.id = $1`

	whereNextLapsed = `WHERE status IN ('reserved', 'in_review') AND expires_at <= $1 AND id <> ALL($2::uuid[])
ORDER BY expires_at LIMIT 1 FOR UPDATE SKIP LOCKED`

	selectOldestLapsed = `SELECT min(expires_at) FROM decisions WHERE status IN ('reserved', 'in_review') AND expires_at <= $1`

	// A repeated key opens a new attempt under the date of the first request, so age alone does not tell that the
	// reservations are over: deleting the ones of an open decision would leave its counters taken forever.
	deleteRequests = `WITH old AS (
    SELECT q.tenant_id, q.decision_id
    FROM decision_requests q JOIN decisions d ON d.tenant_id = q.tenant_id AND d.id = q.decision_id
    WHERE q.created_at < $1 AND d.status NOT IN ('reserved', 'in_review')
    ORDER BY q.created_at LIMIT $2 FOR UPDATE SKIP LOCKED
), returned AS (
    DELETE FROM decision_reservations r USING old WHERE r.tenant_id = old.tenant_id AND r.decision_id = old.decision_id
)
DELETE FROM decision_requests q USING old WHERE q.tenant_id = old.tenant_id AND q.decision_id = old.decision_id`
)

// Open reads everything a request starts from in one round trip. The lock is a statement of its own before the read, so
// the read sees what the last holder of the key committed.
func (s *Store) Open(ctx context.Context, key domain.Key, contextName string) (domain.Opening, error) {
	var out domain.Opening
	err := s.Write(ctx, "open_decision", func(ctx context.Context, tx pgx.Tx) error {
		tenant, err := tenancy.Require(ctx)
		if err != nil {
			return err
		}
		var locked bool
		batch := &pgx.Batch{}
		s.queueLockTimeout(batch)
		batch.Queue(tryLockRequest, tenant.ID.String(), key.ClientID, key.Value).QueryRow(func(row pgx.Row) error {
			return row.Scan(&locked)
		})
		batch.Queue(selectOpened, key.ClientID, key.Value).QueryRow(func(row pgx.Row) error {
			decision, scanErr := scanDecision(row, &out.Request)
			if errors.Is(scanErr, pgx.ErrNoRows) {
				return nil
			}
			out.Existing = &decision
			return scanErr
		})
		s.policies.QueueInForce(batch, contextName, &out.InForce)
		if err = tx.SendBatch(ctx, batch).Close(); err != nil {
			return err
		}
		if !locked {
			return errs.New(errs.IdempotencyInProgress, "")
		}
		return nil
	})
	if err != nil {
		return domain.Opening{}, err
	}
	return out, nil
}

func (s *Store) ReadInForce(ctx context.Context, contextName string) (policyapi.InForce, error) {
	var out policyapi.InForce
	err := s.Read(ctx, "read_in_force", func(ctx context.Context, tx pgx.Tx) error {
		batch := &pgx.Batch{}
		s.policies.QueueInForce(batch, contextName, &out)
		return tx.SendBatch(ctx, batch).Close()
	})
	return out, err
}

func (s *Store) LoadPolicy(ctx context.Context, inForce policyapi.InForce) (*policyapi.Compiled, error) {
	var out *policyapi.Compiled
	err := s.Read(ctx, "load_policy", func(ctx context.Context, tx pgx.Tx) error {
		var err error
		out, err = s.policies.Load(ctx, tx, inForce)
		return err
	})
	return out, err
}

func (s *Store) LockDecision(ctx context.Context, id ids.UUID, clientID string) (domain.Decision, []domain.Reservation, error) {
	var (
		decision     domain.Decision
		reservations []domain.Reservation
	)
	err := s.Write(ctx, "lock_decision", func(ctx context.Context, tx pgx.Tx) error {
		batch := &pgx.Batch{}
		s.queueLockTimeout(batch)
		batch.Queue(selectDecision+`WHERE id = $1 AND client_id = $2 FOR UPDATE`, id, clientID).QueryRow(func(row pgx.Row) error {
			var scanErr error
			decision, scanErr = scanDecision(row)
			return scanErr
		})
		queueReservations(batch, id, &reservations)
		return tx.SendBatch(ctx, batch).Close()
	})
	return decision, reservations, toNotFound(err)
}

func (s *Store) LockReviewed(ctx context.Context, id ids.UUID) (domain.Reviewed, error) {
	var out domain.Reviewed
	err := s.Write(ctx, "lock_reviewed", func(ctx context.Context, tx pgx.Tx) error {
		batch := &pgx.Batch{}
		s.queueLockTimeout(batch)
		queueReviewed(batch, id, `WHERE id = $1 FOR UPDATE`, &out)
		return tx.SendBatch(ctx, batch).Close()
	})
	if err == nil && out.Request == nil && out.Decision.Status == domain.StatusInReview {
		err = fmt.Errorf("decision: %s is in review without its request", id)
	}
	return out, toNotFound(err)
}

func (s *Store) LockNextLapsed(ctx context.Context, now time.Time, skip []ids.UUID) (domain.Decision, []domain.Reservation, bool, error) {
	var (
		decision     domain.Decision
		reservations []domain.Reservation
	)
	if skip == nil {
		skip = []ids.UUID{}
	}
	err := s.Write(ctx, "lock_next_lapsed", func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if decision, err = scanDecision(tx.QueryRow(ctx, selectDecision+whereNextLapsed, now, skip)); err != nil {
			return err
		}
		batch := &pgx.Batch{}
		queueReservations(batch, decision.ID, &reservations)
		return tx.SendBatch(ctx, batch).Close()
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Decision{}, nil, false, nil
	}
	return decision, reservations, err == nil, err
}

func (s *Store) ReadOldestLapsed(ctx context.Context, now time.Time) (*time.Time, error) {
	var oldest *time.Time
	err := s.Read(ctx, "read_oldest_lapsed", func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, selectOldestLapsed, now).Scan(&oldest)
	})
	return oldest, err
}

func (s *Store) DeleteRequests(ctx context.Context, before time.Time, limit int) (int64, error) {
	return s.deleteRows(ctx, "delete_requests", deleteRequests, before, limit)
}

func (s *Store) DeleteCounters(ctx context.Context, before time.Time, limit int) (int64, error) {
	return s.deleteRows(ctx, "delete_counters", deleteCounters, before, limit)
}

func (s *Store) deleteRows(ctx context.Context, operation, sql string, before time.Time, limit int) (int64, error) {
	var deleted int64
	err := s.Write(ctx, operation, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, sql, before, limit)
		deleted = tag.RowsAffected()
		return err
	})
	return deleted, err
}

func queueReservations(batch *pgx.Batch, decisionID ids.UUID, out *[]domain.Reservation) {
	batch.Queue(selectReservations, decisionID).Query(func(rows pgx.Rows) error {
		found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.Reservation, error) {
			var r domain.Reservation
			err := row.Scan(&r.Key, &r.Subject, &r.Period, &r.Measure, &r.Value, &r.Ceiling)
			return r, err
		})
		domain.SortReservations(found)
		*out = found
		return err
	})
}

func (s *Store) CreateDecision(ctx context.Context, d domain.Decision, request domain.Request, hold domain.Hold) ([]domain.Reserved, error) {
	findings, err := encodeFindings(d)
	if err != nil {
		return nil, err
	}
	var (
		occurredAt      *time.Time
		unguardedReason *domain.UnguardedReason
	)
	if d.Unguarded != nil {
		occurredAt, unguardedReason = &d.Unguarded.OccurredAt, &d.Unguarded.Reason
	}
	return s.save(ctx, "create_decision", d, request, hold, func(batch *pgx.Batch) {
		batch.Queue(insertDecision, d.ID, d.ClientID, d.IdempotencyKey, d.Context, d.Operation, d.Asset, d.Amount,
			d.PolicyID, d.PolicyVersion, d.Mode, d.Status, d.Attempt, d.Outcome, d.Verdict, findings, d.Late, d.ConfirmedAmount,
			d.CreatedAt, d.DecidedAt, d.ExpiresAt, d.SettledAt, occurredAt, unguardedReason)
	})
}

func (s *Store) SaveAttempt(ctx context.Context, d domain.Decision, request domain.Request, hold domain.Hold) ([]domain.Reserved, error) {
	findings, err := encodeFindings(d)
	if err != nil {
		return nil, err
	}
	return s.save(ctx, "save_attempt", d, request, hold, func(batch *pgx.Batch) { queueAttempt(batch, d, findings) })
}

func (s *Store) TakeBack(ctx context.Context, contextName string, held, next []domain.Reservation) error {
	both := slices.Concat(held, next)
	domain.SortReservations(both)
	c := toColumns(both)
	batch := &pgx.Batch{}
	batch.Queue(lockCounters, contextName, c.keys, c.subjects, c.periods)
	queueReturn(batch, contextName, held)
	return s.send(ctx, "take_back", batch)
}

func (s *Store) ReviseAttempt(ctx context.Context, d domain.Decision, accepted []domain.Reservation) error {
	findings, err := encodeFindings(d)
	if err != nil {
		return err
	}
	batch := &pgx.Batch{}
	queueAttempt(batch, d, findings)
	if d.Outcome != policyapi.EffectAllow {
		batch.Queue(deleteReservations, d.ID, d.Attempt)
		queueReturn(batch, d.Context, accepted)
	}
	return s.send(ctx, "revise_attempt", batch)
}

func encodeFindings(d domain.Decision) ([]byte, error) {
	findings, err := json.Marshal(d.Findings)
	if err != nil {
		return nil, fmt.Errorf("decision: encode findings: %w", err)
	}
	return findings, nil
}

func queueAttempt(batch *pgx.Batch, d domain.Decision, findings []byte) {
	batch.Queue(updateAttempt, d.ID, d.PolicyID, d.PolicyVersion, d.Mode, d.Status, d.Attempt, d.Outcome, d.Verdict, findings,
		d.DecidedAt, d.ExpiresAt, d.SettledAt, d.Operation, d.Asset, d.Amount)
}

func (s *Store) save(ctx context.Context, operation string, d domain.Decision, request domain.Request, hold domain.Hold, queueDecision func(*pgx.Batch)) ([]domain.Reserved, error) {
	encoded, err := json.Marshal(request)
	if err != nil {
		return nil, fmt.Errorf("decision: encode request: %w", err)
	}
	out := make([]domain.Reserved, len(hold.Reservations))
	batch := &pgx.Batch{}
	queueDecision(batch)
	batch.Queue(insertRequest, d.ID, encoded, d.DecidedAt)
	queueHold(batch, d, hold, out)
	return out, s.send(ctx, operation, batch)
}

func queueHold(batch *pgx.Batch, d domain.Decision, hold domain.Hold, out []domain.Reserved) {
	if len(hold.Reservations) == 0 {
		return
	}
	c := toColumns(hold.Reservations)
	batch.Queue(insertReservations, d.ID, d.Attempt, c.keys, c.subjects, c.periods, c.measures, c.values, c.ceilings)
	if hold.Used {
		queueUse(batch, d.Context, hold.Reservations, out)
		return
	}
	queueReserve(batch, d.Context, hold, out)
}

func (s *Store) SaveReviewed(ctx context.Context, reviewed domain.Reviewed, hold domain.Hold) ([]domain.Reserved, error) {
	d, review := reviewed.Decision, reviewed.Review
	findings, err := encodeFindings(d)
	if err != nil {
		return nil, err
	}
	out := make([]domain.Reserved, len(hold.Reservations))
	batch := &pgx.Batch{}
	queueAttempt(batch, d, findings)
	batch.Queue(insertReview, d.ID, d.Attempt, review.Resolution, review.Reason, review.ReviewedBy, review.ReviewedAt)
	queueHold(batch, d, hold, out)
	return out, s.send(ctx, "save_reviewed", batch)
}

func (s *Store) SaveReturned(ctx context.Context, d domain.Decision, reservations []domain.Reservation) error {
	batch := &pgx.Batch{}
	queueSettled(batch, d)
	queueReturn(batch, d.Context, reservations)
	return s.send(ctx, "save_returned", batch)
}

func (s *Store) SaveConfirmed(ctx context.Context, d domain.Decision, reservations []domain.Reservation, held bool) ([]int64, error) {
	var totals []int64
	batch := &pgx.Batch{}
	queueSettled(batch, d)
	queueConfirm(batch, d.Context, reservations, *d.ConfirmedAmount, held, &totals)
	err := s.send(ctx, "save_confirmed", batch)
	return totals, err
}

func queueSettled(batch *pgx.Batch, d domain.Decision) {
	batch.Queue(updateSettled, d.ID, d.Status, d.Late, d.ConfirmedAmount, d.SettledAt)
}

func (s *Store) send(ctx context.Context, operation string, batch *pgx.Batch) error {
	return s.Write(ctx, operation, func(ctx context.Context, tx pgx.Tx) error {
		return tx.SendBatch(ctx, batch).Close()
	})
}

// scanDecision reads decisionColumns, and into more what the query selects after them.
func scanDecision(row pgx.Row, more ...any) (domain.Decision, error) {
	var (
		d               domain.Decision
		findings        []byte
		occurredAt      *time.Time
		unguardedReason *domain.UnguardedReason
	)
	err := row.Scan(append([]any{&d.ID, &d.ClientID, &d.IdempotencyKey, &d.Context, &d.Operation, &d.Asset, &d.Amount,
		&d.PolicyID, &d.PolicyVersion, &d.Mode, &d.Status, &d.Attempt, &d.Outcome, &d.Verdict, &findings, &d.Late, &d.ConfirmedAmount,
		&d.CreatedAt, &d.DecidedAt, &d.ExpiresAt, &d.SettledAt, &occurredAt, &unguardedReason}, more...)...)
	if err != nil {
		return domain.Decision{}, err
	}
	if occurredAt != nil && unguardedReason != nil {
		d.Unguarded = &domain.Unguarded{OccurredAt: *occurredAt, Reason: *unguardedReason}
	}
	if err = json.Unmarshal(findings, &d.Findings); err != nil {
		return domain.Decision{}, fmt.Errorf("decision: decode findings of %s: %w", d.ID, err)
	}
	return d, nil
}
