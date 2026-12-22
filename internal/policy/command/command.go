package command

import (
	"context"

	"github.com/kumi-blocks/libs/kumi-core/go/clock"
	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"

	"github.com/kumi-blocks/mamori/internal/errcodes"
	"github.com/kumi-blocks/mamori/internal/policy/domain"
)

// Commands are the writes of a policy and of the contexts that use one.
type Commands struct {
	uow     domain.UnitOfWork
	repo    domain.Repository
	journal domain.Journal
	clock   clock.Clock
	ids     *ids.Generator
}

func New(uow domain.UnitOfWork, repo domain.Repository, journal domain.Journal, c clock.Clock) *Commands {
	return &Commands{uow: uow, repo: repo, journal: journal, clock: c, ids: ids.NewGenerator(c)}
}

func (c *Commands) CreatePolicy(ctx context.Context, name string, draft domain.Content) (domain.Policy, error) {
	id, err := c.ids.NewV7()
	if err != nil {
		return domain.Policy{}, err
	}
	policy, err := domain.NewPolicy(id, name, draft, c.clock.Now())
	if err != nil {
		return domain.Policy{}, err
	}
	err = c.uow.RunInTx(ctx, func(ctx context.Context) error { return c.repo.CreatePolicy(ctx, policy) })
	if err != nil {
		return domain.Policy{}, err
	}
	return policy, nil
}

func runInTx[T any](ctx context.Context, uow domain.UnitOfWork, fn func(ctx context.Context) (T, error)) (T, error) {
	var out T
	err := uow.RunInTx(ctx, func(ctx context.Context) error {
		var fnErr error
		out, fnErr = fn(ctx)
		return fnErr
	})
	return out, err
}

type UpdateDraftInput struct {
	PolicyID ids.UUID
	Revision int64
	Draft    domain.Content
}

func (c *Commands) UpdateDraft(ctx context.Context, in UpdateDraftInput) (domain.Policy, error) {
	return runInTx(ctx, c.uow, func(ctx context.Context) (domain.Policy, error) {
		policy, err := c.repo.LockPolicy(ctx, in.PolicyID)
		if err != nil {
			return domain.Policy{}, err
		}
		if err = policy.EditDraft(in.Draft, in.Revision, c.clock.Now()); err != nil {
			return domain.Policy{}, err
		}
		return policy, c.repo.SavePolicy(ctx, policy)
	})
}

type PublishInput struct {
	PolicyID ids.UUID
	Revision int64
	By       string
}

// Publish makes the draft the version in force. The next decision of every instance uses it.
func (c *Commands) Publish(ctx context.Context, in PublishInput) (domain.Version, error) {
	return runInTx(ctx, c.uow, func(ctx context.Context) (domain.Version, error) {
		policy, err := c.repo.LockPolicy(ctx, in.PolicyID)
		if err != nil {
			return domain.Version{}, err
		}
		version, changed, err := policy.Publish(in.Revision, in.By, c.clock.Now())
		if err != nil {
			return domain.Version{}, err
		}
		if !changed {
			return c.repo.LoadVersion(ctx, policy.ID, policy.Version)
		}
		return version, c.saveVersion(ctx, policy, version)
	})
}

type RevertInput struct {
	PolicyID ids.UUID
	Target   int64
	Current  int64
	By       string
}

// Revert publishes an earlier version again. Repeating a revert that already happened answers the version it made.
func (c *Commands) Revert(ctx context.Context, in RevertInput) (domain.Version, error) {
	return runInTx(ctx, c.uow, func(ctx context.Context) (domain.Version, error) {
		policy, err := c.repo.LockPolicy(ctx, in.PolicyID)
		if err != nil {
			return domain.Version{}, err
		}
		target, err := c.repo.LoadVersion(ctx, policy.ID, in.Target)
		if err != nil {
			return domain.Version{}, err
		}
		if policy.Version == in.Current+1 {
			latest, loadErr := c.repo.LoadVersion(ctx, policy.ID, policy.Version)
			if loadErr != nil {
				return domain.Version{}, loadErr
			}
			if latest.RevertedFrom == in.Target {
				return latest, nil
			}
		}
		version, err := policy.Revert(target, in.Current, in.By, c.clock.Now())
		if err != nil {
			return domain.Version{}, err
		}
		return version, c.saveVersion(ctx, policy, version)
	})
}

func (c *Commands) saveVersion(ctx context.Context, policy domain.Policy, version domain.Version) error {
	if err := c.repo.CreateVersion(ctx, version); err != nil {
		return err
	}
	if err := c.repo.SavePolicy(ctx, policy); err != nil {
		return err
	}
	return c.journal.RecordPublished(ctx, policy, version)
}

type BindContextInput struct {
	Context  string
	PolicyID ids.UUID
	Mode     domain.Mode
	Revision int64
}

func (c *Commands) BindContext(ctx context.Context, in BindContextInput) (domain.Binding, error) {
	if err := domain.CheckContext(in.Context); err != nil {
		return domain.Binding{}, err
	}
	return runInTx(ctx, c.uow, func(ctx context.Context) (domain.Binding, error) {
		if err := c.requirePublished(ctx, in.PolicyID); err != nil {
			return domain.Binding{}, err
		}
		before, err := c.repo.LockBinding(ctx, in.Context)
		if err != nil {
			return domain.Binding{}, err
		}
		after, changed, err := before.Bind(in.PolicyID, in.Mode, in.Revision, c.clock.Now())
		if err != nil || !changed {
			return after, err
		}
		if err = c.repo.SaveBinding(ctx, after); err != nil {
			return domain.Binding{}, err
		}
		return after, c.journal.RecordBinding(ctx, before, after)
	})
}

func (c *Commands) requirePublished(ctx context.Context, id ids.UUID) error {
	policy, err := c.repo.LockPolicy(ctx, id)
	if errs.HasCode(err, errs.NotFound) {
		return errs.New(errcodes.UnknownPolicy, "policy_id is not a policy of this tenant")
	}
	if err != nil {
		return err
	}
	if policy.Version == 0 {
		return errs.New(errcodes.PolicyNotPublished, "publish the policy before a context uses it")
	}
	return nil
}
