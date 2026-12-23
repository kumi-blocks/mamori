package domain

import (
	"context"
	"errors"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-core/go/page"

	"github.com/kumi-blocks/mamori/internal/policy/policyapi"
)

// ErrLostRun is a simulation another process took over, because this one took too long to report.
var ErrLostRun = errors.New("simulation: another run took over")

type Status string

const (
	StatusPending Status = "pending"
	StatusRunning Status = "running"
	StatusDone    Status = "done"
	StatusFailed  Status = "failed"
)

type Failure string

const (
	// FailureTooLarge is a range with more accounts or assets than a simulation keeps in memory.
	FailureTooLarge Failure = "too_large"
	FailureInternal Failure = "internal"
)

// MaxRange is the most a simulation covers.
const MaxRange = 92 * 24 * time.Hour

// maxRuns is how many times a simulation starts over after the process that ran it stopped.
const maxRuns = 5

// Simulation runs a copy of a draft over what was asked in [From, To).
type Simulation struct {
	ID          ids.UUID
	Draft       policyapi.Draft
	Context     string
	Mode        policyapi.Mode
	From        time.Time
	To          time.Time
	Status      Status
	Run         int64
	Evaluated   int64
	Failure     Failure
	Report      *Report
	RequestedBy string
	CreatedAt   time.Time
	FinishedAt  *time.Time
}

func (s *Simulation) Complete(report Report, now time.Time) {
	s.Status, s.Report, s.FinishedAt = StatusDone, &report, &now
}

func (s *Simulation) Fail(reason Failure, now time.Time) {
	s.Status, s.Failure, s.FinishedAt = StatusFailed, reason, &now
}

func (s Simulation) IsOutOfRuns() bool { return s.Run > maxRuns }

// CheckRange answers the problem of each end, or empty texts.
func CheckRange(from, to, now time.Time) (fromProblem, toProblem string) {
	switch {
	case to.After(now):
		return "", "must not be in the future"
	case !from.Before(to):
		return "must be before the end", ""
	case to.Sub(from) > MaxRange:
		return "must be at most 92 days before the end", ""
	}
	return "", ""
}

type Store interface {
	RunInTx(ctx context.Context, fn func(ctx context.Context) error) error
	// CreateSimulation refuses a second open simulation of the tenant.
	CreateSimulation(ctx context.Context, simulation Simulation) error
	// ClaimNext starts a run of the oldest simulation nobody is running, until a deadline each SaveProgress moves. It
	// answers false when there is none.
	ClaimNext(ctx context.Context, now, until time.Time) (Simulation, bool, error)
	// SaveProgress and FinishSimulation answer ErrLostRun when another run took over.
	SaveProgress(ctx context.Context, simulation Simulation, until time.Time) error
	FinishSimulation(ctx context.Context, simulation Simulation) error
}

type Reader interface {
	// ListSimulations answers from the newest to the oldest, without reports. A nil policy is every policy.
	ListSimulations(ctx context.Context, policyID ids.UUID, req page.Request) ([]Simulation, error)
	FindSimulation(ctx context.Context, id ids.UUID) (Simulation, error)
}
