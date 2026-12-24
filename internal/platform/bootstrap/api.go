package bootstrap

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/kumi-blocks/libs/kumi-auth/go/accessaudit"
	"github.com/kumi-blocks/libs/kumi-auth/go/auth"
	"github.com/kumi-blocks/libs/kumi-core/go/clock"
	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-ratelimit/go/ratelimit"
	pgstore "github.com/kumi-blocks/libs/kumi-store/go/postgres"
	tenantregistry "github.com/kumi-blocks/libs/kumi-tenancy/go/registry"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/tenancy"
	"go.opentelemetry.io/otel"

	decisionpg "github.com/kumi-blocks/mamori/internal/decision/adapters/postgres"
	decisioncommand "github.com/kumi-blocks/mamori/internal/decision/command"
	decisionhttp "github.com/kumi-blocks/mamori/internal/decision/httpapi"
	decisionquery "github.com/kumi-blocks/mamori/internal/decision/query"
	"github.com/kumi-blocks/mamori/internal/platform/httpkit"
	policypg "github.com/kumi-blocks/mamori/internal/policy/adapters/postgres"
	policycommand "github.com/kumi-blocks/mamori/internal/policy/command"
	policyhttp "github.com/kumi-blocks/mamori/internal/policy/httpapi"
	policyquery "github.com/kumi-blocks/mamori/internal/policy/query"
	simulationpg "github.com/kumi-blocks/mamori/internal/simulation/adapters/postgres"
	simulationhttp "github.com/kumi-blocks/mamori/internal/simulation/httpapi"
	simulationquery "github.com/kumi-blocks/mamori/internal/simulation/query"
)

const (
	productName    = "mamori"
	auditExtension = "kiroku"
)

var readSpec = sync.OnceValues(func() ([]byte, error) {
	routes, err := ListRoutes(nil, exportOptions())
	if err != nil {
		return nil, err
	}
	return httpkit.NewAPI(http.NewServeMux(), routes...).OpenAPI().YAML()
})

// ExportSpec is the OpenAPI document of every operation: the published contract, the drift gate and the route policy
// read it.
func ExportSpec() ([]byte, error) {
	return readSpec()
}

func exportOptions() RouteOptions {
	return RouteOptions{License: exportOnly{}, CompiledPolicies: 1, Clock: clock.System(), Logger: slog.New(slog.DiscardHandler)}
}

type exportOnly struct{}

func (exportOnly) RequireActive(context.Context) error {
	return errs.New(errs.Internal, "the export API serves no request")
}

type RouteOptions struct {
	// License refuses the administrative creations while it is expired (ADR 04).
	License          httpkit.LicenseGate
	CompiledPolicies int
	DecisionTimeout  time.Duration
	Clock            clock.Clock
	Logger           *slog.Logger
}

// ListRoutes are the operations of every module.
func ListRoutes(db *pgstore.DB, opts RouteOptions) ([]httpkit.Registrar, error) {
	policies := policypg.NewStore(db)
	compiled, err := policypg.NewCompiledPolicies(opts.CompiledPolicies)
	if err != nil {
		return nil, err
	}
	metrics, err := decisioncommand.NewMetrics(otel.GetMeterProvider())
	if err != nil {
		return nil, err
	}
	decisions := decisionpg.NewStore(db, compiled, opts.DecisionTimeout)
	return []httpkit.Registrar{
		policyhttp.NewRoutes(policycommand.New(policies, policies, policies, opts.Clock), policyquery.New(policies), opts.License, opts.Logger),
		decisionhttp.NewRoutes(decisioncommand.New(decisions, opts.Clock, metrics), decisionquery.New(decisions), opts.Clock, opts.Logger),
		simulationhttp.NewRoutes(newSimulationCommands(db, decisions, opts.Clock), simulationquery.New(simulationpg.NewStore(db)), opts.License, opts.Clock, opts.Logger),
	}, nil
}

type APIRouterConfig struct {
	Routes         []httpkit.Registrar
	Verifier       *auth.Verifier
	Resolver       tenancy.Resolver
	RateLimit      func(http.Handler) http.Handler
	AccessRecorder auth.AccessRecorder
	DocsMode       httpkit.DocsMode
	Logger         *slog.Logger
}

// NewAPIRouter serves the routes under the route policy of the generated spec.
func NewAPIRouter(cfg APIRouterConfig) (*http.ServeMux, error) {
	spec, err := ExportSpec()
	if err != nil {
		return nil, fmt.Errorf("export the OpenAPI document: %w", err)
	}
	return httpkit.NewRouter(httpkit.RouterConfig{
		Spec:           spec,
		Register:       func(mux humago.Mux) { httpkit.NewAPI(mux, cfg.Routes...) },
		Prefix:         httpkit.RoutePrefix,
		Scheme:         httpkit.SecurityScheme,
		MoneyScheme:    httpkit.DPoPScheme,
		Title:          httpkit.Title,
		Verifier:       cfg.Verifier,
		Resolver:       cfg.Resolver,
		RateLimit:      cfg.RateLimit,
		DocsMode:       cfg.DocsMode,
		Logger:         cfg.Logger,
		AccessRecorder: cfg.AccessRecorder,
	})
}

// serviceRate is how many times the rate of the tenant Kura has in a bucket of its own: to decide, to confirm, and room
// for the scheduler, which no limit of Kura holds back (ADR 43 section 5).
const serviceRate = 3

// NewRateLimit is step 4 of the request chain (ADR 02): one bucket per tid:mamori, with the rate of the tenant's
// contract, or RATELIMIT_DEFAULT_* when the contract sets none. Without both nothing is limited (ADR 12).
func NewRateLimit(cfg ratelimit.Config, logger *slog.Logger) (func(http.Handler) http.Handler, func(), error) {
	if cfg.Product == "" {
		cfg.Product = productName
	}
	limiter, closeLimiter, err := ratelimit.NewLimiterFromConfig(cfg)
	if err != nil {
		return nil, nil, err
	}
	logger.Info("rate limiting requests", "backend", string(cfg.Backend), "default_rps", cfg.DefaultRPS, "default_burst", cfg.DefaultBurst)
	return ratelimit.NewMiddleware(limiter, cfg.Product, ratelimit.NewContractPolicy(cfg.DefaultPolicy()), logger,
		ratelimit.WithServiceBuckets(auth.ReadCallingService, serviceRate)), closeLimiter, nil
}

// NewAccessRecorder records the denials and, by the policy of AUDIT_ACCESS_READS, the reads of the API (ADR 23). With
// kiroku the policy of each tenant comes from the returned watcher, which the app runs and waits for. With off there is
// no recorder: a Mamori without Kiroku records nothing. A tenant that switched Kiroku off gives no record either, not even
// of a denial (ADR 41 section 4).
func NewAccessRecorder(cfg Config, tenants *tenantregistry.Registry, logger *slog.Logger) (auth.AccessRecorder, *accessaudit.Watcher, error) {
	if cfg.AccessAudit.AccessReads == accessaudit.ModeOff || cfg.AccessAudit.AccessReads == "" {
		return nil, nil, nil
	}
	source, watcher, err := accessaudit.NewSource(cfg.AccessAudit, cfg.KafkaBrokers, logger)
	if err != nil {
		return nil, nil, fmt.Errorf("access audit: %w", err)
	}
	recorder, err := accessaudit.NewRecorder(accessaudit.RecorderConfig{
		Product: productName, Source: source, Logger: logger,
		Enabled: func(tenantID ids.UUID) bool { return tenants.Admits(tenantID, auditExtension, time.Now()) },
	})
	if err != nil {
		return nil, nil, fmt.Errorf("access audit: %w", err)
	}
	return recorder, watcher, nil
}
