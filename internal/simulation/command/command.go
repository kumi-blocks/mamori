package command

import (
	"context"
	"errors"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/clock"
	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"

	"github.com/kumi-blocks/mamori/internal/decision/decisionapi"
	"github.com/kumi-blocks/mamori/internal/errcodes"
	"github.com/kumi-blocks/mamori/internal/policy/policyapi"
	"github.com/kumi-blocks/mamori/internal/simulation/domain"
)

const (
	historyBatch = 2000
	// runLease is how long a run may go without saving its progress before another process starts it over.
	runLease = 5 * time.Minute
)

type Commands struct {
	store   domain.Store
	drafts  policyapi.Drafts
	history decisionapi.History
	clock   clock.Clock
	ids     *ids.Generator
}

func New(store domain.Store, drafts policyapi.Drafts, history decisionapi.History, c clock.Clock) *Commands {
	return &Commands{store: store, drafts: drafts, history: history, clock: c, ids: ids.NewGenerator(c)}
}

func (c *Commands) readNow() time.Time { return c.clock.Now().UTC().Truncate(time.Microsecond) }

type CreateInput struct {
	PolicyID    ids.UUID
	Revision    int64
	Context     string
	Mode        policyapi.Mode
	From        time.Time
	To          time.Time
	RequestedBy string
}

// Create copies the draft that was read at a revision, so that editing it later does not change what the simulation answers about.
func (c *Commands) Create(ctx context.Context, in CreateInput) (domain.Simulation, error) {
	id, err := c.ids.NewV7()
	if err != nil {
		return domain.Simulation{}, err
	}
	out := domain.Simulation{
		ID: id, Context: in.Context, Mode: in.Mode, From: in.From, To: in.To, Status: domain.StatusPending, RequestedBy: in.RequestedBy,
		CreatedAt: c.readNow(),
	}
	err = c.store.RunInTx(ctx, func(ctx context.Context) error {
		if out.Draft, err = c.drafts.LoadDraft(ctx, in.PolicyID); err != nil {
			return err
		}
		if out.Draft.Revision != in.Revision {
			return errs.Newf(errcodes.RevisionMismatch, "the current revision is %d", out.Draft.Revision)
		}
		return c.store.CreateSimulation(ctx, out)
	})
	return out, err
}

// RunNext runs the simulation of the tenant in ctx that waits, to the end. It answers false when there is none. After an
// error the simulation starts over when its lease ends.
func (c *Commands) RunNext(ctx context.Context) (domain.Simulation, bool, error) {
	var (
		simulation domain.Simulation
		found      bool
	)
	err := c.store.RunInTx(ctx, func(ctx context.Context) error {
		var claimErr error
		now := c.readNow()
		simulation, found, claimErr = c.store.ClaimNext(ctx, now, now.Add(runLease))
		return claimErr
	})
	if err != nil || !found {
		return simulation, false, err
	}
	if simulation.IsOutOfRuns() {
		simulation.Fail(domain.FailureInternal, c.readNow())
		return simulation, true, c.finish(ctx, simulation)
	}
	report, err := c.replay(ctx, &simulation)
	switch {
	case errors.Is(err, domain.ErrTooLarge):
		simulation.Fail(domain.FailureTooLarge, c.readNow())
	case err != nil:
		return simulation, true, err
	default:
		simulation.Complete(report, c.readNow())
	}
	return simulation, true, c.finish(ctx, simulation)
}

func (c *Commands) finish(ctx context.Context, simulation domain.Simulation) error {
	return c.store.RunInTx(ctx, func(ctx context.Context) error { return c.store.FinishSimulation(ctx, simulation) })
}

func (c *Commands) replay(ctx context.Context, simulation *domain.Simulation) (domain.Report, error) {
	replay, err := domain.NewReplay(*simulation)
	if err != nil {
		return domain.Report{}, err
	}
	position := decisionapi.Position{AskedAt: simulation.ReadStart()}
	for {
		batch, err := c.readBatch(ctx, *simulation, position)
		if err != nil {
			return domain.Report{}, err
		}
		for _, past := range batch {
			if err = replay.Add(past); err != nil {
				return domain.Report{}, err
			}
		}
		if len(batch) < historyBatch {
			simulation.Evaluated += int64(len(batch))
			return replay.Finish()
		}
		last := batch[len(batch)-1]
		position = decisionapi.Position{AskedAt: last.AskedAt, ID: last.ID}
		simulation.Evaluated += int64(len(batch))
	}
}

// readBatch saves the progress and reads what comes next in one transaction, so a run that was taken over stops.
func (c *Commands) readBatch(ctx context.Context, simulation domain.Simulation, position decisionapi.Position) ([]decisionapi.Past, error) {
	var batch []decisionapi.Past
	err := c.store.RunInTx(ctx, func(ctx context.Context) error {
		err := c.store.SaveProgress(ctx, simulation, c.readNow().Add(runLease))
		if err != nil {
			return err
		}
		batch, err = c.history.ReadHistory(ctx, simulation.Context, position, simulation.To, historyBatch)
		return err
	})
	return batch, err
}
