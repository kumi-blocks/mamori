package domain

import (
	"cmp"
	"slices"
	"time"

	"github.com/kumi-blocks/mamori/internal/policy/policyapi"
)

// Reservation is what one attempt holds of one counter. It keeps the period the decision was made in, so a confirm days
// later counts there.
type Reservation struct {
	Key     string
	Subject string
	Period  time.Time
	Measure policyapi.Measure
	Value   int64
	Ceiling int64
	// OnExceed is only known while the attempt is evaluated: it is not stored.
	OnExceed policyapi.Effect
}

// ToReservations is in the order every transaction writes the counters: two decisions that share more than one never
// wait for each other in a circle.
func ToReservations(charges []policyapi.Charge) []Reservation {
	out := make([]Reservation, 0, len(charges))
	for _, c := range charges {
		out = append(out, Reservation{
			Key: c.Key, Subject: c.Subject, Period: c.Period, Measure: c.Measure, Value: c.Value, Ceiling: c.Ceiling,
			OnExceed: c.OnExceed,
		})
	}
	SortReservations(out)
	return out
}

func SortReservations(reservations []Reservation) {
	slices.SortFunc(reservations, func(a, b Reservation) int {
		return cmp.Or(cmp.Compare(a.Key, b.Key), cmp.Compare(a.Subject, b.Subject), a.Period.Compare(b.Period))
	})
}

// ReadConfirmedValue is what the reservation becomes when the transaction happened with amount.
func (r Reservation) ReadConfirmedValue(amount int64) int64 {
	if r.Measure == policyapi.MeasureAmount {
		return amount
	}
	return r.Value
}

// Fits is true when a counter at total still takes the reservation. The subtraction cannot overflow: both are positive.
func (r Reservation) Fits(total int64) bool {
	return total <= r.Ceiling-r.Value
}
