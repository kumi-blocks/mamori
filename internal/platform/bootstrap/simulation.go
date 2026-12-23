package bootstrap

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/clock"
	pgstore "github.com/kumi-blocks/libs/kumi-store/go/postgres"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/tenancy"

	decisionpg "github.com/kumi-blocks/mamori/internal/decision/adapters/postgres"
	policypg "github.com/kumi-blocks/mamori/internal/policy/adapters/postgres"
	simulationpg "github.com/kumi-blocks/mamori/internal/simulation/adapters/postgres"
	simulationcommand "github.com/kumi-blocks/mamori/internal/simulation/command"
)

const (
	simulationName     = "simulation"
	simulationInterval = 5 * time.Second
)

func newSimulationCommands(db *pgstore.DB, history *decisionpg.Store, c clock.Clock) *simulationcommand.Commands {
	return simulationcommand.New(simulationpg.NewStore(db), policypg.NewStore(db), history, c)
}

func newSimulationWorker(db *pgstore.DB, tenants tenantLister, cfg Config, c clock.Clock, logger *slog.Logger) *tenantSupervisor {
	commands := newSimulationCommands(db, decisionpg.NewStore(db, nil, 0), c)
	// One simulation at a time keeps the memory and the processor of the other workers.
	var busy sync.Mutex
	run := func(ctx context.Context, tenant tenancy.Tenant) error {
		if !busy.TryLock() {
			return nil
		}
		defer busy.Unlock()
		simulation, found, err := commands.RunNext(tenancy.WithTenant(ctx, tenant))
		if found && err == nil {
			logger.InfoContext(ctx, "simulation ended", "tenant_id", tenant.ID.String(), "simulation_id", simulation.ID.String(),
				"status", string(simulation.Status), "evaluated", simulation.Evaluated)
		}
		return err
	}
	return newTenantSupervisor(simulationName, tenants, cfg.TenantScanInterval, simulationInterval, bindTenant(run), logger)
}
