package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/kumi-blocks/libs/kumi-events/go/cloudevent"
	"github.com/kumi-blocks/libs/kumi-events/go/relay"
	pgstore "github.com/kumi-blocks/libs/kumi-store/go/postgres"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/tenancy"
	"github.com/twmb/franz-go/pkg/kgo"
)

const (
	relayName     = "outbox-relay"
	relayInterval = time.Second
)

func newProducer(brokers []string) (*kgo.Client, error) {
	if len(brokers) == 0 {
		return nil, errors.New("KAFKA_BROKERS is required to run the relay worker")
	}
	producer, err := relay.NewProducer(brokers)
	if err != nil {
		return nil, fmt.Errorf("create kafka producer: %w", err)
	}
	return producer, nil
}

func newRelayWorker(db *pgstore.DB, tenants tenantLister, producer relay.Producer, scan time.Duration, logger *slog.Logger) *tenantSupervisor {
	build := func(tenant tenancy.Tenant) (func(context.Context) error, error) {
		r, err := relay.New(relay.NewPostgresSource(db, tenant), producer, relay.Config{
			Source: cloudevent.BuildSource(productName), Logger: logger.With("component", relayName),
		})
		if err != nil {
			return nil, err
		}
		return r.RelayPending, nil
	}
	return newTenantSupervisor(relayName, tenants, scan, relayInterval, build, logger)
}
