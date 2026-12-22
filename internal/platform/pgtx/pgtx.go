package pgtx

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	pgstore "github.com/kumi-blocks/libs/kumi-store/go/postgres"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

const codeUniqueViolation = "23505"

var (
	tracer = otel.Tracer("github.com/kumi-blocks/mamori/internal/platform/pgtx")

	errOutsideTx = errors.New("pgtx: a write joins the transaction of its use case")
)

type txKey struct{}

// Runner lets the use cases of a module share one transaction without knowing pgx.
type Runner struct {
	db *pgstore.DB
}

func NewRunner(db *pgstore.DB) Runner {
	return Runner{db: db}
}

// RunInTx runs fn in one transaction, which Read and Write then join. fn may run again after a deadlock, so it must
// have no effect outside the transaction.
func (r Runner) RunInTx(ctx context.Context, fn func(ctx context.Context) error) error {
	return r.db.InTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return fn(context.WithValue(ctx, txKey{}, tx))
	})
}

// Read joins the transaction in ctx, or opens a read-only one.
func (r Runner) Read(ctx context.Context, operation string, fn func(ctx context.Context, tx pgx.Tx) error) error {
	return runTraced(ctx, operation, func(ctx context.Context) error {
		if tx, ok := ctx.Value(txKey{}).(pgx.Tx); ok {
			return fn(ctx, tx)
		}
		return r.db.InTx(ctx, fn, pgstore.WithReadOnly())
	})
}

// Write needs the transaction of RunInTx.
func (r Runner) Write(ctx context.Context, operation string, fn func(ctx context.Context, tx pgx.Tx) error) error {
	return runTraced(ctx, operation, func(ctx context.Context) error {
		tx, ok := ctx.Value(txKey{}).(pgx.Tx)
		if !ok {
			return errOutsideTx
		}
		return fn(ctx, tx)
	})
}

func runTraced(ctx context.Context, operation string, fn func(ctx context.Context) error) error {
	ctx, span := tracer.Start(ctx, "postgres."+operation, trace.WithSpanKind(trace.SpanKindClient))
	defer span.End()
	err := fn(ctx)
	if err == nil {
		return nil
	}
	if _, expected := errs.As(err); expected {
		span.AddEvent(err.Error())
		return err
	}
	span.RecordError(err)
	span.SetStatus(codes.Error, operation)
	return err
}

func IsUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == codeUniqueViolation
}
