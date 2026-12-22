package bootstrap

import (
	"log/slog"

	"github.com/kumi-blocks/libs/kumi-license/go/license"
	"github.com/kumi-blocks/libs/kumi-runtime/go/app"
	tenantregistry "github.com/kumi-blocks/libs/kumi-tenancy/go/registry"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/tenancy"
)

// buildTenantRegistry loads the tenant registry from TENANCY_FEED, the only source of tenants (ADR 13, ADR 21). A tenants
// file must be the one the license was issued with: another one stops the start, and on a reload the last good registry
// stays (ADR 39 section 2).
func buildTenantRegistry(cfg Config, checker *license.Checker, logger *slog.Logger) (*tenantregistry.Registry, tenantregistry.Feed, error) {
	if err := checker.RequireRegistryMode(cfg.Registry.Feed == tenantregistry.FeedFile); err != nil {
		return nil, nil, err
	}
	reg := tenantregistry.New()
	feed, err := tenantregistry.NewFeed(cfg.Registry, reg, cfg.KafkaBrokers, logger, tenantregistry.WithFileVerifier(checker.VerifyRegistry))
	if err != nil {
		return nil, nil, err
	}
	logger.Info("reading tenants from the tenant registry", "feed", cfg.Registry.Feed, "product", productName)
	return reg, feed, nil
}

// addTenantRegistry runs the feed once per process: the API admits request tenants by the registry and the workers
// list every tenant from it, so /readyz waits for its first load either way.
func addTenantRegistry(a *app.App, cfg Config, checker *license.Checker) (*tenantregistry.Registry, error) {
	reg, feed, err := buildTenantRegistry(cfg, checker, a.Logger())
	if err != nil {
		return nil, err
	}
	if a.RunMode().RunsAPI() {
		a.AddAPI(feed)
	} else {
		a.AddWorker(feed)
	}
	a.AddReadinessCheck("tenant-registry", feed.Ready)
	return reg, nil
}

// runsHere is false for the account of a BYOC customer, whose Mamori runs in their installation, and for the tenant of
// Kumi itself (ADR 41 section 7). In that installation the tenants file has no kind, so the same tenant counts there.
func runsHere(tenant tenancy.Tenant) bool {
	return tenant.Kind != tenancy.KindBYOC && tenant.Kind != tenancy.KindPlatform
}
