package bootstrap

import (
	"context"
	"log/slog"

	"github.com/kumi-blocks/libs/kumi-core/go/clock"
	pgstore "github.com/kumi-blocks/libs/kumi-store/go/postgres"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/tenancy"
	"go.opentelemetry.io/otel"

	decisionpg "github.com/kumi-blocks/mamori/internal/decision/adapters/postgres"
	decisioncommand "github.com/kumi-blocks/mamori/internal/decision/command"
	"github.com/kumi-blocks/mamori/internal/decision/upkeep"
	policypg "github.com/kumi-blocks/mamori/internal/policy/adapters/postgres"
)

const (
	expiryName  = "decision-expiry"
	cleanupName = "decision-cleanup"
)

func newUpkeepRunner(db *pgstore.DB, cfg Config, c clock.Clock, logger *slog.Logger) (*upkeep.Runner, error) {
	provider := otel.GetMeterProvider()
	metrics, err := decisioncommand.NewMetrics(provider)
	if err != nil {
		return nil, err
	}
	recorder, err := upkeep.NewMetricRecorder(provider)
	if err != nil {
		return nil, err
	}
	compiled, err := policypg.NewCompiledPolicies(cfg.CompiledPolicies)
	if err != nil {
		return nil, err
	}
	return upkeep.NewRunner(upkeep.Options{
		Commands: decisioncommand.New(decisionpg.NewStore(db, compiled, 0), c, metrics), Recorder: recorder, Clock: c, Logger: logger,
		Batch: cfg.ExpiryBatch, Retention: cfg.RequestRetention,
	}), nil
}

func newExpiryWorker(runner *upkeep.Runner, tenants tenantLister, cfg Config, logger *slog.Logger) *tenantSupervisor {
	return newTenantSupervisor(expiryName, tenants, cfg.TenantScanInterval, cfg.ExpiryInterval, bindTenant(runner.ExpireTenant), logger)
}

func newCleanupWorker(runner *upkeep.Runner, tenants tenantLister, cfg Config, logger *slog.Logger) *tenantSupervisor {
	return newTenantSupervisor(cleanupName, tenants, cfg.TenantScanInterval, cfg.CleanupInterval, bindTenant(runner.CleanTenant), logger)
}

func bindTenant(run func(context.Context, tenancy.Tenant) error) tenantLoop {
	return func(tenant tenancy.Tenant) (func(context.Context) error, error) {
		return func(ctx context.Context) error { return run(ctx, tenant) }, nil
	}
}
