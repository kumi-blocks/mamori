package bootstrap

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-runtime/go/app"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/tenancy"
)

// tenantLister is the tenant registry: every tenant in any status, until its tombstone (ADR 21 section 3).
type tenantLister interface {
	ListTenants() []tenancy.Tenant
}

// tenantLoop builds the work one tenant's polling loop runs on every tick.
type tenantLoop func(tenant tenancy.Tenant) (func(context.Context) error, error)

// tenantSupervisor runs one polling loop per tenant and starts a loop for every tenant that shows up in the
// registry later, so a tenant created at runtime is served without a restart. It skips the tenants that do not run here.
type tenantSupervisor struct {
	name     string
	tenants  tenantLister
	scan     time.Duration
	interval time.Duration
	build    tenantLoop
	logger   *slog.Logger

	running map[ids.UUID]bool
}

func newTenantSupervisor(name string, tenants tenantLister, scan, interval time.Duration, build tenantLoop, logger *slog.Logger) *tenantSupervisor {
	return &tenantSupervisor{
		name: name, tenants: tenants, scan: scan, interval: interval, build: build,
		logger: logger.With("component", name), running: map[ids.UUID]bool{},
	}
}

func (s *tenantSupervisor) Name() string { return s.name }

func (s *tenantSupervisor) Run(ctx context.Context) error {
	var wg sync.WaitGroup
	defer wg.Wait()
	ticker := time.NewTicker(s.scan)
	defer ticker.Stop()
	for {
		s.startNewTenants(ctx, &wg)
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func (s *tenantSupervisor) startNewTenants(ctx context.Context, wg *sync.WaitGroup) {
	for _, tenant := range s.tenants.ListTenants() {
		if s.running[tenant.ID] || !runsHere(tenant) {
			continue
		}
		fn, err := s.build(tenant)
		if err != nil {
			s.logger.ErrorContext(ctx, "start tenant loop failed", "tenant_id", tenant.ID.String(), "error", err)
			continue
		}
		s.running[tenant.ID] = true
		loop := app.NewPollingLoop(s.name+"-"+tenant.ID.String(), s.interval, s.logger, fn)
		wg.Go(func() {
			if err := loop.Run(ctx); err != nil {
				s.logger.ErrorContext(ctx, "tenant loop stopped", "tenant_id", tenant.ID.String(), "error", err)
			}
		})
		s.logger.InfoContext(ctx, "tenant loop started", "tenant_id", tenant.ID.String())
	}
}
