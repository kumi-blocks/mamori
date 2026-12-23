// Package upkeep is what the workers do for the decisions of one tenant on every tick.
package upkeep

import (
	"context"
	"log/slog"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/clock"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/tenancy"

	"github.com/kumi-blocks/mamori/internal/decision/command"
)

type Options struct {
	Commands  *command.Commands
	Recorder  *MetricRecorder
	Clock     clock.Clock
	Logger    *slog.Logger
	Batch     int
	Retention time.Duration
}

type Runner struct {
	opts Options
}

func NewRunner(opts Options) *Runner {
	return &Runner{opts: opts}
}

// ExpireTenant returns the reservations nobody settled in time and ends the reviews nobody answered, at most one batch
// per call.
func (r *Runner) ExpireTenant(ctx context.Context, tenant tenancy.Tenant) error {
	ctx = tenancy.WithTenant(ctx, tenant)
	tenantID := tenant.ID.String()
	out, err := r.opts.Commands.ExpireLapsed(ctx, r.opts.Batch)
	if out.Expired > 0 {
		r.opts.Recorder.recordExpired(ctx, tenantID, out.Expired)
		r.opts.Logger.InfoContext(ctx, "decisions expired", "tenant_id", tenantID, "count", out.Expired)
	}
	for id, failure := range out.Failed {
		r.opts.Logger.ErrorContext(ctx, "expire decision failed", "tenant_id", tenantID, "decision_id", id.String(), "error", failure)
	}
	if err != nil {
		return err
	}
	r.opts.Recorder.recordOverdue(ctx, tenantID, out.Overdue)
	if len(out.Failed) == 0 {
		r.opts.Recorder.recordSuccess(ctx, tenantID, r.opts.Clock.Now())
	}
	return nil
}

// CleanTenant deletes the requests past their retention, with their reservations, and the counters no decision will read again.
func (r *Runner) CleanTenant(ctx context.Context, tenant tenancy.Tenant) error {
	out, err := r.opts.Commands.Cleanup(tenancy.WithTenant(ctx, tenant), r.opts.Retention)
	if out.Requests+out.Counters > 0 {
		r.opts.Logger.InfoContext(ctx, "old rows deleted",
			"tenant_id", tenant.ID.String(), "requests", out.Requests, "counters", out.Counters)
	}
	return err
}
