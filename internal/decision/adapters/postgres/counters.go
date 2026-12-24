package postgres

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/kumi-blocks/libs/kumi-core/go/errs"

	"github.com/kumi-blocks/mamori/internal/decision/domain"
	"github.com/kumi-blocks/mamori/internal/errcodes"
)

const (
	// The rows go in ordered, so that every transaction locks the counters in the same order. The condition subtracts from
	// the bound instead of adding to the total, which could overflow.
	reserveCounters = `INSERT INTO limit_counters AS c
(tenant_id, context, limit_key, subject, period_start, reserved, confirmed, bound)
SELECT current_setting('kumi.tenant_id')::uuid, $1::text, r.limit_key, r.subject, r.period_start, r.value, 0, r.bound
FROM unnest($2::text[], $3::text[], $4::date[], $5::bigint[], $6::bigint[])
WITH ORDINALITY AS r (limit_key, subject, period_start, value, bound, ord)
ORDER BY r.ord
ON CONFLICT (tenant_id, context, limit_key, subject, period_start) DO UPDATE
SET reserved = c.reserved + EXCLUDED.reserved, bound = EXCLUDED.bound
WHERE c.reserved <= EXCLUDED.bound - EXCLUDED.reserved - c.confirmed
RETURNING c.limit_key, c.subject, c.reserved + c.confirmed`

	lockCounters = `SELECT 1
FROM unnest($2::text[], $3::text[], $4::date[]) WITH ORDINALITY AS r (limit_key, subject, period_start, ord)
JOIN limit_counters c ON c.context = $1 AND c.limit_key = r.limit_key AND c.subject = r.subject AND c.period_start = r.period_start
ORDER BY r.ord
FOR UPDATE OF c`

	moveReserved = `UPDATE limit_counters c
SET reserved = c.reserved - r.value, confirmed = c.confirmed + r.used
FROM unnest($2::text[], $3::text[], $4::date[], $5::bigint[], $6::bigint[]) AS r (limit_key, subject, period_start, value, used)
WHERE c.context = $1 AND c.limit_key = r.limit_key AND c.subject = r.subject AND c.period_start = r.period_start
AND c.confirmed <= $7::bigint - r.used - (c.reserved - r.value)
RETURNING c.limit_key, c.subject, c.reserved + c.confirmed`

	addConfirmed = `INSERT INTO limit_counters AS c
(tenant_id, context, limit_key, subject, period_start, reserved, confirmed, bound)
SELECT current_setting('kumi.tenant_id')::uuid, $1::text, r.limit_key, r.subject, r.period_start, 0, r.used, r.ceiling
FROM unnest($2::text[], $3::text[], $4::date[], $5::bigint[], $6::bigint[])
WITH ORDINALITY AS r (limit_key, subject, period_start, used, ceiling, ord)
ORDER BY r.ord
ON CONFLICT (tenant_id, context, limit_key, subject, period_start) DO UPDATE
SET confirmed = c.confirmed + EXCLUDED.confirmed
WHERE c.confirmed <= $7::bigint - EXCLUDED.confirmed - c.reserved
RETURNING c.limit_key, c.subject, c.reserved + c.confirmed`

	selectTotals = `SELECT c.limit_key, c.subject, c.reserved + c.confirmed
FROM unnest($2::text[], $3::text[], $4::date[]) AS r (limit_key, subject, period_start)
JOIN limit_counters c ON c.context = $1 AND c.limit_key = r.limit_key AND c.subject = r.subject AND c.period_start = r.period_start`

	deleteCounters = `DELETE FROM limit_counters c
USING (
    SELECT context, limit_key, subject, period_start FROM limit_counters
    WHERE period_start < $1::date AND reserved = 0 LIMIT $2 FOR UPDATE SKIP LOCKED
) dead
WHERE c.context = dead.context AND c.limit_key = dead.limit_key AND c.subject = dead.subject AND c.period_start = dead.period_start`
)

type columns struct {
	keys     []string
	subjects []string
	periods  []time.Time
	measures []string
	values   []int64
	ceilings []int64
}

func toColumns(reservations []domain.Reservation) columns {
	var c columns
	for _, r := range reservations {
		c.keys = append(c.keys, r.Key)
		c.subjects = append(c.subjects, r.Subject)
		c.periods = append(c.periods, r.Period)
		c.measures = append(c.measures, string(r.Measure))
		c.values = append(c.values, r.Value)
		c.ceilings = append(c.ceilings, r.Ceiling)
	}
	return c
}

// slot names a counter within one decision, which has one period per limit.
type slot struct {
	key     string
	subject string
}

func collectTotals(rows pgx.Rows) (map[slot]int64, error) {
	totals := map[slot]int64{}
	var (
		at    slot
		total int64
	)
	_, err := pgx.ForEachRow(rows, []any{&at.key, &at.subject, &total}, func() error {
		totals[at] = total
		return nil
	})
	return totals, err
}

func (s *Store) ReadTotals(ctx context.Context, contextName string, reservations []domain.Reservation) ([]int64, error) {
	out := make([]int64, len(reservations))
	err := s.Read(ctx, "read_totals", func(ctx context.Context, tx pgx.Tx) error {
		c := toColumns(reservations)
		rows, err := tx.Query(ctx, selectTotals, contextName, c.keys, c.subjects, c.periods)
		if err != nil {
			return err
		}
		totals, err := collectTotals(rows)
		if err != nil {
			return err
		}
		for i, r := range reservations {
			out[i] = totals[slot{key: r.Key, subject: r.Subject}]
		}
		return nil
	})
	return out, err
}

// queueReserve puts the reservations in batch and answers each one in out.
func queueReserve(batch *pgx.Batch, contextName string, hold domain.Hold, out []domain.Reserved) {
	sent := make([]domain.Reservation, 0, len(hold.Reservations))
	bounds := make([]int64, 0, len(hold.Reservations))
	for _, r := range hold.Reservations {
		limit := hold.ReadBound(r)
		// A new counter goes in without the condition of the update, so one that is alone over the bound is never sent.
		if r.Value <= limit {
			sent = append(sent, r)
			bounds = append(bounds, limit)
		}
	}
	if len(sent) == 0 {
		return
	}
	c := toColumns(sent)
	batch.Queue(reserveCounters, contextName, c.keys, c.subjects, c.periods, c.values, bounds).Query(readReservedInto(hold.Reservations, out))
}

// queueUse counts the reservations as confirmed, past any ceiling. One whose total does not fit in 64 bits is not
// accepted.
func queueUse(batch *pgx.Batch, contextName string, reservations []domain.Reservation, out []domain.Reserved) {
	c := toColumns(reservations)
	batch.Queue(addConfirmed, contextName, c.keys, c.subjects, c.periods, c.values, c.ceilings, int64(math.MaxInt64)).Query(readReservedInto(reservations, out))
}

func readReservedInto(reservations []domain.Reservation, out []domain.Reserved) func(pgx.Rows) error {
	return func(rows pgx.Rows) error {
		totals, err := collectTotals(rows)
		if err != nil {
			return err
		}
		for i, r := range reservations {
			total, accepted := totals[slot{key: r.Key, subject: r.Subject}]
			out[i] = domain.Reserved{Total: total, Accepted: accepted}
		}
		return nil
	}
}

// queueMove takes the reservations out of the reserved part and puts used in the confirmed one.
func queueMove(batch *pgx.Batch, contextName string, reservations []domain.Reservation, used []int64, out *[]int64) {
	if len(reservations) == 0 {
		return
	}
	c := toColumns(reservations)
	batch.Queue(lockCounters, contextName, c.keys, c.subjects, c.periods)
	batch.Queue(moveReserved, contextName, c.keys, c.subjects, c.periods, c.values, used, int64(math.MaxInt64)).Query(readTotalsInto(reservations, out))
}

func queueReturn(batch *pgx.Batch, contextName string, reservations []domain.Reservation) {
	var totals []int64
	queueMove(batch, contextName, reservations, make([]int64, len(reservations)), &totals)
}

func queueConfirm(batch *pgx.Batch, contextName string, reservations []domain.Reservation, amount int64, held bool, out *[]int64) {
	used := make([]int64, len(reservations))
	for i, r := range reservations {
		used[i] = r.ReadConfirmedValue(amount)
	}
	if held {
		queueMove(batch, contextName, reservations, used, out)
		return
	}
	if len(reservations) == 0 {
		return
	}
	c := toColumns(reservations)
	batch.Queue(addConfirmed, contextName, c.keys, c.subjects, c.periods, used, c.ceilings, int64(math.MaxInt64)).Query(readTotalsInto(reservations, out))
}

func readTotalsInto(reservations []domain.Reservation, out *[]int64) func(pgx.Rows) error {
	return func(rows pgx.Rows) error {
		totals, err := collectTotals(rows)
		if err != nil {
			return err
		}
		*out, err = readEvery(reservations, totals)
		return err
	}
}

// readEvery refuses a change that left a counter out: its new total did not fit.
func readEvery(reservations []domain.Reservation, totals map[slot]int64) ([]int64, error) {
	out := make([]int64, len(reservations))
	for i, r := range reservations {
		total, ok := totals[slot{key: r.Key, subject: r.Subject}]
		if !ok {
			return nil, errs.New(errcodes.AmountOverflow, fmt.Sprintf("the total of limit %s does not fit in a 64-bit integer", r.Key))
		}
		out[i] = total
	}
	return out, nil
}
