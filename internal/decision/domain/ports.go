package domain

import (
	"context"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-core/go/page"

	"github.com/kumi-blocks/mamori/internal/policy/policyapi"
)

// Key is the Idempotency-Key of a request, which belongs to the client that sent it.
type Key struct {
	ClientID string
	Value    string
}

// Opening is what a request starts from: the decision its key already has, if any, and the policy version in force.
type Opening struct {
	Existing *Decision
	InForce  policyapi.InForce
}

// Reserved answers one reservation: the total of the counter with it, or that it did not fit.
type Reserved struct {
	Total    int64
	Accepted bool
}

// Bound says how a reservation treats the ceiling.
type Bound int

const (
	// BoundCeiling accepts what fits under the ceiling.
	BoundCeiling Bound = iota
	// BoundNone counts past the ceiling, as advisory mode does.
	BoundNone
)

// Store is the write side. Every method but RunInTx joins its transaction. A transaction locks the decision before the
// counters, and the counters in the order of the reservations.
type Store interface {
	RunInTx(ctx context.Context, fn func(ctx context.Context) error) error

	// Open takes key until the end of the transaction, or answers KUMI-0009 when another request has it.
	Open(ctx context.Context, key Key, contextName string) (Opening, error)
	ReadInForce(ctx context.Context, contextName string) (policyapi.InForce, error)
	LoadPolicy(ctx context.Context, inForce policyapi.InForce) (*policyapi.Compiled, error)

	// LockDecision finds only a decision of clientID, with the reservations of its attempt.
	LockDecision(ctx context.Context, id ids.UUID, clientID string) (Decision, []Reservation, error)
	// LockNextLapsed skips the decisions another transaction holds and those in skip.
	LockNextLapsed(ctx context.Context, now time.Time, skip []ids.UUID) (Decision, []Reservation, bool, error)
	CreateDecision(ctx context.Context, decision Decision, request Request, reservations []Reservation) error
	SaveAttempt(ctx context.Context, decision Decision, request Request, reservations []Reservation) error
	SaveSettled(ctx context.Context, decision Decision) error

	// ReadTotals answers the total of each counter, in the order of reservations.
	ReadTotals(ctx context.Context, contextName string, reservations []Reservation) ([]int64, error)
	Reserve(ctx context.Context, contextName string, reservations []Reservation, bound Bound) ([]Reserved, error)
	// ReturnReserved takes the reservations back out of the counters.
	ReturnReserved(ctx context.Context, contextName string, reservations []Reservation) error
	// Confirm adds amount to the confirmed part and answers the new totals. held says whether the counters still have
	// the reservations, which then leave the reserved part.
	Confirm(ctx context.Context, contextName string, reservations []Reservation, amount int64, held bool) ([]int64, error)

	// ReadOldestLapsed answers the earliest deadline that passed and still holds its reservation, or nil.
	ReadOldestLapsed(ctx context.Context, now time.Time) (*time.Time, error)
	// DeleteRequests and DeleteCounters answer how many rows they took, up to limit. A counter with something reserved
	// stays whatever its age, and so does the request of an open decision. A request goes with its reservations.
	DeleteRequests(ctx context.Context, before time.Time, limit int) (int64, error)
	DeleteCounters(ctx context.Context, before time.Time, limit int) (int64, error)

	// RecordOutcome writes the event and the audit fact of a deny or a review.
	RecordOutcome(ctx context.Context, decision Decision) error
}

// Filter narrows the list of decisions. An empty field does not filter.
type Filter struct {
	Context string
	Verdict policyapi.Effect
}

type Reader interface {
	ListDecisions(ctx context.Context, filter Filter, req page.Request) ([]Decision, error)
	// FindDecision answers a nil request when its retention is over.
	FindDecision(ctx context.Context, id ids.UUID) (Decision, *Request, error)
	FindOwnDecision(ctx context.Context, id ids.UUID, clientID string) (Decision, error)
}
