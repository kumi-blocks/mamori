package command

import (
	"context"
	"errors"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/kumi-blocks/mamori/internal/decision/domain"
)

const meterName = "github.com/kumi-blocks/mamori/internal/decision"

// Metrics show the confirms that broke the plan of a limit: those that came late, and how far over the ceiling they
// left the counters. They also show what happened without a decision, by reason.
type Metrics struct {
	late      metric.Int64Counter
	unguarded metric.Int64Counter
	overrun   metric.Float64Histogram
}

func NewMetrics(provider metric.MeterProvider) (*Metrics, error) {
	meter := provider.Meter(meterName)
	late, lateErr := meter.Int64Counter("mamori_confirms_late_total",
		metric.WithDescription("Decisions confirmed after their reservation expired."))
	unguarded, unguardedErr := meter.Int64Counter("mamori_unguarded_total",
		metric.WithDescription("Transactions reported after they happened without a decision, by reason."))
	overrun, overrunErr := meter.Float64Histogram("mamori_limit_overrun_ratio",
		metric.WithDescription("How far over its ceiling a confirm left a limit: 0.1 is 10% over."),
		metric.WithExplicitBucketBoundaries(0.001, 0.01, 0.05, 0.1, 0.25, 0.5, 1, 5))
	if err := errors.Join(lateErr, unguardedErr, overrunErr); err != nil {
		return nil, err
	}
	return &Metrics{late: late, unguarded: unguarded, overrun: overrun}, nil
}

func (m *Metrics) recordConfirmed(ctx context.Context, decision domain.Decision, overruns []float64) {
	mode := metric.WithAttributes(attribute.String("mode", string(decision.Mode)))
	if decision.Late {
		m.late.Add(ctx, 1, mode)
	}
	if decision.Unguarded != nil {
		m.unguarded.Add(ctx, 1, mode, metric.WithAttributes(attribute.String("reason", string(decision.Unguarded.Reason))))
	}
	for _, ratio := range overruns {
		m.overrun.Record(ctx, ratio, mode)
	}
}
