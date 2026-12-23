//go:build integration

package integration

import (
	"context"
	"log/slog"
	"net/url"
	"os"
	"sync"
	"testing"
	_ "time/tzdata"

	"github.com/kumi-blocks/libs/kumi-testkit/go"
	"github.com/kumi-blocks/libs/kumi-testkit/go/kafkatest"
	"github.com/kumi-blocks/libs/kumi-testkit/go/pgtest"
	"github.com/kumi-blocks/libs/kumi-testkit/go/tenanttest"
	"github.com/testcontainers/testcontainers-go"

	"github.com/kumi-blocks/mamori/internal/platform/migrate"
	"github.com/kumi-blocks/mamori/migrations"
)

const (
	baseSchema      = "mamori"
	schemaSuffix    = "mamori"
	jobsRole        = "mamori_jobs"
	topicPartitions = 3
)

var (
	appURL   string
	jobsURL  string
	adminURL string
	// serverOptions changes the Postgres of the suite, which testcontainers starts without fsync.
	serverOptions []testcontainers.ContainerCustomizer
	// tenants contracted mamori alone: nothing here has a ledger.
	tenants = tenanttest.NewFixture("mamori", 0)
	// startBroker starts the one Kafka of the suite for the first test that asks: the others and the load run do without.
	startBroker func() (*kafkatest.Broker, error)
)

func TestMain(m *testing.M) {
	os.Exit(testkit.Run(m, setUp))
}

func setUp(ctx context.Context, teardown *testkit.Teardown) error {
	startBroker = sync.OnceValues(func() (*kafkatest.Broker, error) {
		broker, err := kafkatest.Start(ctx)
		if err != nil {
			return nil, err
		}
		teardown.Add(broker.Terminate)
		return broker, broker.CreateTopics(ctx, topicPartitions, decisionTopic, reviewTopic, policyTopic, auditTopic)
	})
	server, err := pgtest.Start(ctx, serverOptions...)
	if server != nil {
		teardown.Add(server.Terminate)
	}
	if err != nil {
		return err
	}
	if err = server.Exec(ctx, "CREATE ROLE "+jobsRole+" LOGIN NOSUPERUSER NOBYPASSRLS PASSWORD '"+jobsRole+"'"); err != nil {
		return err
	}
	db, err := server.CreateDatabase(ctx, "mamori")
	if err != nil {
		return err
	}
	appURL, adminURL = db.AppURL, db.AdminURL
	jobs, err := url.Parse(db.AppURL)
	if err != nil {
		return err
	}
	jobs.User = url.UserPassword(jobsRole, jobsRole)
	jobsURL = jobs.String()
	migrator, err := migrate.New(slog.New(slog.DiscardHandler), migrate.Options{
		DatabaseURL: adminURL, AppRole: pgtest.AppRole, JobsRole: jobsRole, Source: migrations.FS, BaseSchema: baseSchema,
	})
	if err != nil {
		return err
	}
	return migrator.Up(ctx)
}
