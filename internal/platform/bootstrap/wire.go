package bootstrap

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kumi-blocks/libs/kumi-auth/go/auth"
	"github.com/kumi-blocks/libs/kumi-auth/go/guard"
	"github.com/kumi-blocks/libs/kumi-core/go/clock"
	"github.com/kumi-blocks/libs/kumi-license/go/license"
	"github.com/kumi-blocks/libs/kumi-runtime/go/app"
	"github.com/kumi-blocks/libs/kumi-runtime/go/config"
	"github.com/kumi-blocks/libs/kumi-store/go/postgres"
	tenantregistry "github.com/kumi-blocks/libs/kumi-tenancy/go/registry"

	"github.com/kumi-blocks/mamori/internal/platform/httpkit"
)

const serviceName = "core-mamori"

type RunOption func(*runOptions)

type runOptions struct {
	licenseVerifier *license.Verifier
}

// WithLicenseVerifier trusts the keys of verifier instead of the embedded ones; tests sign their own licenses.
func WithLicenseVerifier(verifier *license.Verifier) RunOption {
	return func(o *runOptions) { o.licenseVerifier = verifier }
}

func Run(ctx context.Context, version string, opts ...RunOption) error {
	var options runOptions
	for _, opt := range opts {
		opt(&options)
	}
	a, err := app.New(ctx, app.Options{ServiceName: serviceName, Version: version})
	if err != nil {
		return err
	}
	cfg, err := config.Load[Config]()
	if err != nil {
		return err
	}
	if err = checkConfig(cfg); err != nil {
		return err
	}
	workers, err := selectWorkers(cfg, a.RunMode().RunsWorker())
	if err != nil {
		return err
	}
	checker, err := NewLicenseChecker(cfg.License, options.licenseVerifier, a.Logger())
	if err != nil {
		return err
	}
	if err = addLicenseCheck(a, cfg.License, checker); err != nil {
		return err
	}
	tenants, err := addTenantRegistry(a, cfg, checker)
	if err != nil {
		return err
	}
	dbs, err := openDatabases(ctx, a, cfg)
	if err != nil {
		return err
	}
	defer dbs.close()
	closeComponents, err := addComponents(a, cfg, tenants, dbs, workers, checker)
	if err != nil {
		return err
	}
	defer closeComponents()
	return a.Run(ctx)
}

func selectWorkers(cfg Config, runsWorker bool) (Workers, error) {
	if !runsWorker {
		return Workers{}, nil
	}
	return ParseWorkers(cfg.Workers)
}

type databases struct {
	api   *postgres.DB
	jobs  *postgres.DB
	pools []*pgxpool.Pool
}

// openDatabases opens the API's pool when the process serves the API, and the jobs pool when it runs the workers, which
// go through every tenant on a role of their own (ADR 07).
func openDatabases(ctx context.Context, a *app.App, cfg Config) (databases, error) {
	var dbs databases
	if a.RunMode().RunsAPI() {
		pool, err := postgres.NewPool(ctx, cfg.Database)
		if err != nil {
			return dbs, err
		}
		dbs.pools = append(dbs.pools, pool)
		a.AddReadinessCheck("postgres", postgres.NewReadinessCheck(pool))
		dbs.api = newDB(pool, cfg)
	}
	if !a.RunMode().RunsWorker() {
		return dbs, nil
	}
	if err := dbs.openJobs(ctx, a, cfg); err != nil {
		dbs.close()
		return databases{}, err
	}
	return dbs, nil
}

func (d *databases) openJobs(ctx context.Context, a *app.App, cfg Config) error {
	if cfg.JobsDatabaseURL == "" {
		return errors.New("MAMORI_JOBS_DATABASE_URL is required to run the workers")
	}
	if cfg.JobsDatabaseURL == cfg.Database.URL {
		return errors.New("MAMORI_JOBS_DATABASE_URL must use a role of its own, not the one of DATABASE_URL")
	}
	jobsCfg := cfg.Database
	jobsCfg.URL = cfg.JobsDatabaseURL
	pool, err := postgres.NewPool(ctx, jobsCfg)
	if err != nil {
		return err
	}
	d.pools = append(d.pools, pool)
	a.AddReadinessCheck("postgres-jobs", postgres.NewReadinessCheck(pool))
	d.jobs = newDB(pool, cfg)
	return nil
}

func (d databases) close() {
	for _, pool := range d.pools {
		pool.Close()
	}
}

func newDB(pool *pgxpool.Pool, cfg Config) *postgres.DB {
	return postgres.NewDB(pool, postgres.WithSchema(cfg.Schema, schemaSuffix))
}

func addComponents(a *app.App, cfg Config, tenants *tenantregistry.Registry, dbs databases, workers Workers, checker *license.Checker) (func(), error) {
	closeAPI := func() {}
	if a.RunMode().RunsAPI() {
		closer, err := addAPI(a, cfg, tenants, dbs.api, checker)
		if err != nil {
			return nil, err
		}
		closeAPI = closer
	}
	closeWorkers, err := addWorkers(a, cfg, tenants, dbs.jobs, workers)
	if err != nil {
		closeAPI()
		return nil, err
	}
	return func() {
		closeWorkers()
		closeAPI()
	}, nil
}

func addAPI(a *app.App, cfg Config, tenants *tenantregistry.Registry, db *postgres.DB, checker *license.Checker) (func(), error) {
	docsMode, err := httpkit.ParseDocsMode(cfg.APIDocsMode)
	if err != nil {
		return nil, err
	}
	access, err := guard.New(guard.Config{Auth: cfg.Auth, Revocation: cfg.Revocation, Brokers: cfg.KafkaBrokers}, a.Logger())
	if err != nil {
		return nil, err
	}
	a.AddAPI(access)
	a.AddReadinessCheck(access.Name(), access.Ready)
	gate, err := tenantregistry.NewGate(tenants, productName)
	if err != nil {
		return nil, err
	}
	routes, err := ListRoutes(db, RouteOptions{
		License: checker, CompiledPolicies: cfg.CompiledPolicies, DecisionTimeout: cfg.DecisionTimeout,
		Clock: clock.System(), Logger: a.Logger(),
	})
	if err != nil {
		return nil, err
	}
	accessRecorder, err := addAccessRecorder(a, cfg, tenants)
	if err != nil {
		return nil, err
	}
	rateLimit, closeLimiter, err := NewRateLimit(cfg.RateLimit, a.Logger())
	if err != nil {
		return nil, err
	}
	router, err := NewAPIRouter(APIRouterConfig{
		Routes: routes, Verifier: access.Verifier(), Resolver: gate, RateLimit: rateLimit, AccessRecorder: accessRecorder,
		DocsMode: docsMode, Logger: a.Logger(),
	})
	if err != nil {
		closeLimiter()
		return nil, err
	}
	a.AddHTTPAPI("http-api", router)
	return closeLimiter, nil
}

func addWorkers(a *app.App, cfg Config, tenants *tenantregistry.Registry, db *postgres.DB, workers Workers) (func(), error) {
	if workers.Expiry || workers.Cleanup {
		runner, err := newUpkeepRunner(db, cfg, clock.System(), a.Logger())
		if err != nil {
			return nil, err
		}
		if workers.Expiry {
			a.AddWorker(newExpiryWorker(runner, tenants, cfg, a.Logger()))
		}
		if workers.Cleanup {
			a.AddWorker(newCleanupWorker(runner, tenants, cfg, a.Logger()))
		}
	}
	if workers.Simulation {
		a.AddWorker(newSimulationWorker(db, tenants, cfg, clock.System(), a.Logger()))
	}
	if !workers.Relay {
		return func() {}, nil
	}
	producer, err := newProducer(cfg.KafkaBrokers)
	if err != nil {
		return nil, err
	}
	a.AddWorker(newRelayWorker(db, tenants, producer, cfg.TenantScanInterval, a.Logger()))
	return producer.Close, nil
}

// addAccessRecorder holds /readyz, with AUDIT_ACCESS_READS=kiroku, until the audit settings of every tenant are read.
func addAccessRecorder(a *app.App, cfg Config, tenants *tenantregistry.Registry) (auth.AccessRecorder, error) {
	recorder, watcher, err := NewAccessRecorder(cfg, tenants, a.Logger())
	if err != nil {
		return nil, err
	}
	if watcher != nil {
		a.AddAPI(watcher)
		a.AddReadinessCheck("audit-settings", watcher.Ready)
	}
	return recorder, nil
}
