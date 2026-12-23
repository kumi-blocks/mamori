package bootstrap

import (
	"errors"
	"fmt"
	"time"

	"github.com/kumi-blocks/libs/kumi-auth/go/accessaudit"
	"github.com/kumi-blocks/libs/kumi-auth/go/auth"
	"github.com/kumi-blocks/libs/kumi-auth/go/revocation"
	"github.com/kumi-blocks/libs/kumi-license/go/license"
	"github.com/kumi-blocks/libs/kumi-ratelimit/go/ratelimit"
	"github.com/kumi-blocks/libs/kumi-store/go/postgres"
	tenantregistry "github.com/kumi-blocks/libs/kumi-tenancy/go/registry"
)

const schemaSuffix = "mamori"

type Config struct {
	KafkaBrokers []string `env:"KAFKA_BROKERS"`
	// KafkaGroupSuffix keeps a developer's local run out of the deployed service's consumer groups.
	KafkaGroupSuffix string   `env:"KAFKA_GROUP_SUFFIX"`
	Workers          []string `env:"MAMORI_WORKERS" envDefault:"relay,expiry,cleanup,simulation"`
	Database         postgres.Config
	// Schema is the base of the product's schema, <base>_mamori; every tenant shares it under row level security (ADR 21).
	Schema     string `env:"DATABASE_SCHEMA" envDefault:"mamori"`
	Registry   tenantregistry.Config
	Auth       auth.Config
	Revocation revocation.Config
	RateLimit  ratelimit.Config
	License    license.Config
	// AccessAudit is where the policy of which reads go to the audit trail comes from; off by default (ADR 23).
	AccessAudit accessaudit.Config
	// APIDocsMode is protected (token required), public or off.
	APIDocsMode string `env:"API_DOCS_MODE" envDefault:"protected"`
	// JobsDatabaseURL is the role of the workers, which go through every tenant. It is never the API's role: RLS holds
	// it to one tenant per transaction like the API (ADR 07).
	JobsDatabaseURL string `env:"MAMORI_JOBS_DATABASE_URL"`
	// TenantScanInterval is how often the workers look for tenants the registry got since they started.
	TenantScanInterval time.Duration `env:"MAMORI_TENANT_SCAN_INTERVAL" envDefault:"5s"`
	// CompiledPolicies caps the policy versions each instance keeps compiled.
	CompiledPolicies int `env:"MAMORI_COMPILED_POLICIES" envDefault:"1000"`
	// DecisionTimeout ends the transaction of a decision, a confirm or a release before the caller, who waits 250 ms
	// (ADR 43), gives up on it.
	DecisionTimeout time.Duration `env:"MAMORI_DECISION_TIMEOUT" envDefault:"200ms"`
	ExpiryInterval  time.Duration `env:"MAMORI_EXPIRY_INTERVAL" envDefault:"5s"`
	// ExpiryBatch caps the decisions one tenant expires per tick, so one tenant does not hold the loop.
	ExpiryBatch     int           `env:"MAMORI_EXPIRY_BATCH" envDefault:"500"`
	CleanupInterval time.Duration `env:"MAMORI_CLEANUP_INTERVAL" envDefault:"10m"`
	// RequestRetention is how long the full request of a decision is kept. The decision itself stays.
	RequestRetention time.Duration `env:"MAMORI_REQUEST_RETENTION" envDefault:"2160h"`
}

// checkConfig refuses a schema that would not give a usable <base>_mamori and settings that would stop a worker.
func checkConfig(cfg Config) error {
	var problems []error
	for _, name := range []string{cfg.Schema, cfg.Schema + "_" + schemaSuffix} {
		if err := postgres.ValidateSchema(name); err != nil {
			problems = append(problems, fmt.Errorf("DATABASE_SCHEMA: %w", err))
			break
		}
	}
	for name, value := range map[string]time.Duration{
		"MAMORI_TENANT_SCAN_INTERVAL": cfg.TenantScanInterval, "MAMORI_EXPIRY_INTERVAL": cfg.ExpiryInterval,
		"MAMORI_CLEANUP_INTERVAL": cfg.CleanupInterval, "MAMORI_REQUEST_RETENTION": cfg.RequestRetention,
		"MAMORI_DECISION_TIMEOUT": cfg.DecisionTimeout,
	} {
		if value <= 0 {
			problems = append(problems, fmt.Errorf("%s must be positive", name))
		}
	}
	for name, value := range map[string]int{"MAMORI_COMPILED_POLICIES": cfg.CompiledPolicies, "MAMORI_EXPIRY_BATCH": cfg.ExpiryBatch} {
		if value <= 0 {
			problems = append(problems, fmt.Errorf("%s must be positive", name))
		}
	}
	return errors.Join(problems...)
}
