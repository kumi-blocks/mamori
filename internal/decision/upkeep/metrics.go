package upkeep

import (
	"context"
	"errors"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

const meterName = "github.com/kumi-blocks/mamori/internal/decision/upkeep"

type MetricRecorder struct {
	expired     metric.Int64Counter
	overdue     metric.Float64Gauge
	lastSuccess metric.Int64Gauge
}

func NewMetricRecorder(provider metric.MeterProvider) (*MetricRecorder, error) {
	meter := provider.Meter(meterName)
	expired, expiredErr := meter.Int64Counter("mamori_decisions_expired_total",
		metric.WithDescription("Decisions ended by the expiry worker because nobody settled them in time."))
	overdue, overdueErr := meter.Float64Gauge("mamori_decision_expiry_overdue_seconds",
		metric.WithDescription("Seconds since the deadline of the oldest decision still open past it; 0 when none is left."))
	lastSuccess, successErr := meter.Int64Gauge("mamori_decision_expiry_last_success_timestamp_seconds",
		metric.WithDescription("Unix time of the last expiry run that finished without an error."))
	if err := errors.Join(expiredErr, overdueErr, successErr); err != nil {
		return nil, err
	}
	return &MetricRecorder{expired: expired, overdue: overdue, lastSuccess: lastSuccess}, nil
}

func (r *MetricRecorder) recordExpired(ctx context.Context, tenantID string, count int) {
	r.expired.Add(ctx, int64(count), withTenant(tenantID))
}

func (r *MetricRecorder) recordOverdue(ctx context.Context, tenantID string, overdue time.Duration) {
	r.overdue.Record(ctx, overdue.Seconds(), withTenant(tenantID))
}

func (r *MetricRecorder) recordSuccess(ctx context.Context, tenantID string, at time.Time) {
	r.lastSuccess.Record(ctx, at.Unix(), withTenant(tenantID))
}

func withTenant(tenantID string) metric.MeasurementOption {
	return metric.WithAttributes(attribute.String("tenant_id", tenantID))
}
