package httpkit

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/kumi-blocks/libs/kumi-auth/go/auth"
	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-openapi/go/apierr"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace"
)

const headerIdempotencyKey = "Idempotency-Key"

var handlerTracer = otel.Tracer("github.com/kumi-blocks/mamori/internal/platform/httpkit")

// LicenseGate refuses the administrative operations while the license is expired (kumi-license Checker).
type LicenseGate interface {
	RequireActive(ctx context.Context) error
}

// Operation is one operation of the Mamori contract. Path is under RoutePrefix; Errors are the codes the handler can
// answer besides the chain every route has.
type Operation struct {
	ID          string
	Method      string
	Path        string
	Tags        []string
	Scope       auth.Permission
	Status      int
	Summary     string
	Description string
	Response    string
	Errors      []errs.Definition
	// IdempotencyKey makes the Idempotency-Key header required: without it the answer is KUMI-0007.
	IdempotencyKey bool
	// Sensitive marks a read of what the caller sent about a transaction: the audit trail keeps who read it when the
	// tenant asks for sensitive reads (x-kumi-audit, ADR 23).
	Sensitive bool
	// ServiceReason is why a service of Kumi may call the operation in a customer: what keeps the data of the customer from
	// it (ADR 42 section 3). kumi-auth stops the start of a contract without it, and a test of tests/integration proves it.
	ServiceReason string
	license       LicenseGate
}

// WithLicense makes op refuse with KUMI-0017 while the license is expired, and documents it: a route cannot block
// without documenting it nor document without blocking.
func (op Operation) WithLicense(gate LicenseGate) Operation {
	op.license = gate
	op.Errors = append(append([]errs.Definition(nil), op.Errors...), errs.LicenseExpired)
	return op
}

// Build is the huma operation: one bearerAuth scope, the CQRS surface the edge routes by (every GET is a query and
// the rest a write), the audit class, the declared errors and the documented examples.
func (op Operation) Build(api huma.API) huma.Operation {
	surface := SurfaceWrite
	if op.Method == http.MethodGet {
		surface = SurfaceQuery
	}
	extensions := map[string]any{surfaceKey: surface}
	if op.Sensitive {
		extensions[auditKey] = auth.AuditSensitive
	}
	if op.ServiceReason != "" {
		extensions[serviceKey] = op.ServiceReason
	}
	built := apierr.Declare(huma.Operation{
		OperationID:   op.ID,
		Method:        op.Method,
		Path:          RoutePrefix + op.Path,
		Summary:       op.Summary,
		Description:   op.Description,
		Tags:          op.Tags,
		DefaultStatus: op.Status,
		Security:      []map[string][]string{{readSecurityScheme(op.Scope): {string(op.Scope)}}},
		Extensions:    extensions,
	}, op.Errors...)
	addExamples(&built, op.Status, op.Response)
	if op.IdempotencyKey {
		built.Middlewares = append(built.Middlewares, requireIdempotencyKey(api))
	}
	if op.license != nil {
		built.Middlewares = append(built.Middlewares, requireActiveLicense(api, op.license))
	}
	return built
}

// readSecurityScheme puts the money scopes under the DPoP scheme, the only one they accept (ADR 16).
func readSecurityScheme(scope auth.Permission) string {
	if IsMoneyScope(scope) {
		return DPoPScheme
	}
	return SecurityScheme
}

// Register puts handler on api under op, in a span named after the operation; a failure the client did not cause
// is logged.
func Register[I, O any](api huma.API, logger *slog.Logger, op Operation, handler func(context.Context, *I) (*O, error)) {
	built := op.Build(api)
	huma.Register(api, built, func(ctx context.Context, in *I) (*O, error) {
		ctx, span := handlerTracer.Start(ctx, "handler."+op.ID, trace.WithSpanKind(trace.SpanKindServer))
		defer span.End()
		out, err := handler(ctx, in)
		if err != nil {
			logFailure(ctx, logger, op.ID, err)
		}
		return out, err
	})
}

func logFailure(ctx context.Context, logger *slog.Logger, operation string, err error) {
	if kerr, ok := errs.As(err); ok && kerr.Definition().Status < http.StatusInternalServerError {
		return
	}
	logger.ErrorContext(ctx, "request failed", "operation", operation, "error", err)
}

// requireIdempotencyKey answers KUMI-0007 when a decision comes without Idempotency-Key, before huma reads
// the request: a missing required header would otherwise be a plain KUMI-0001.
func requireIdempotencyKey(api huma.API) func(huma.Context, func(huma.Context)) {
	return func(ctx huma.Context, next func(huma.Context)) {
		if ctx.Header(headerIdempotencyKey) == "" {
			_ = huma.WriteErr(api, ctx, http.StatusBadRequest, "", errs.New(errs.IdempotencyKeyRequired, ""))
			return
		}
		next(ctx)
	}
}

// requireActiveLicense runs after the token, the scope and the tenant (the huma middlewares run inside the auth mux):
// a caller without a token gets 401 and learns nothing about the license.
func requireActiveLicense(api huma.API, gate LicenseGate) func(huma.Context, func(huma.Context)) {
	return func(ctx huma.Context, next func(huma.Context)) {
		if err := gate.RequireActive(ctx.Context()); err != nil {
			_ = huma.WriteErr(api, ctx, http.StatusForbidden, "", err)
			return
		}
		next(ctx)
	}
}
