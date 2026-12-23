//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/kumi-blocks/libs/kumi-core/go/clock"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-openapi/go/apierr"
	pgstore "github.com/kumi-blocks/libs/kumi-store/go/postgres"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/tenancy"
	"github.com/kumi-blocks/libs/kumi-testkit/go/authtest"
	"github.com/kumi-blocks/libs/kumi-testkit/go/tenanttest"
	"go.opentelemetry.io/otel"

	decisionpg "github.com/kumi-blocks/mamori/internal/decision/adapters/postgres"
	decisioncommand "github.com/kumi-blocks/mamori/internal/decision/command"
	"github.com/kumi-blocks/mamori/internal/platform/bootstrap"
	"github.com/kumi-blocks/mamori/internal/platform/httpkit"
	policypg "github.com/kumi-blocks/mamori/internal/policy/adapters/postgres"
)

const (
	gateway = "gateway"
	// patience lets a test queue more decisions on one counter than a caller would wait for.
	patience = time.Minute
)

type activeLicense struct{}

func (activeLicense) RequireActive(context.Context) error { return nil }

// instance is one process of the API: its own pool and its own compiled policies.
type instance struct {
	t      *testing.T
	router http.Handler
	clock  *clock.Fake
	tenant tenancy.Tenant
}

func newInstance(t *testing.T, tenant tenancy.Tenant, at *clock.Fake) instance {
	t.Helper()
	return instance{t: t, router: newRouter(t, openDB(t, appURL), at, patience), clock: at, tenant: tenant}
}

func newRouter(t *testing.T, db *pgstore.DB, at clock.Clock, timeout time.Duration) http.Handler {
	t.Helper()
	spec, err := bootstrap.ExportSpec()
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.DiscardHandler)
	routes, err := bootstrap.ListRoutes(db, bootstrap.RouteOptions{
		License: activeLicense{}, CompiledPolicies: 10, DecisionTimeout: timeout, Clock: at, Logger: logger,
	})
	if err != nil {
		t.Fatal(err)
	}
	gate, err := tenants.BuildGate()
	if err != nil {
		t.Fatal(err)
	}
	router, err := bootstrap.NewAPIRouter(bootstrap.APIRouterConfig{
		Routes: routes, Verifier: authtest.NewVerifier(), Resolver: gate, DocsMode: httpkit.DocsOff, Logger: logger,
	})
	if err != nil {
		t.Fatal(err)
	}
	recorder := apierr.NewRecorder()
	t.Cleanup(func() {
		undeclared, findErr := recorder.FindUndeclared(spec)
		if findErr != nil || len(undeclared) > 0 {
			t.Errorf("codes the contract does not declare: %v %v", undeclared, findErr)
		}
	})
	return recorder.Wrap(router)
}

func newTenantInstance(t *testing.T) instance {
	t.Helper()
	noon := clock.NewFake(time.Date(2026, 3, 10, 15, 0, 0, 0, time.UTC))
	return newInstance(t, tenants.AddTenant(tenanttest.NewTenant()), noon)
}

func openDB(t *testing.T, databaseURL string) *pgstore.DB {
	t.Helper()
	pool, err := pgstore.NewPool(context.Background(), pgstore.Config{URL: databaseURL, MaxConns: 20, MaxConnLifetime: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pgstore.NewDB(pool, pgstore.WithSchema(baseSchema, schemaSuffix))
}

// newJobs is the use cases of the workers, on their own role.
func newJobs(t *testing.T, at clock.Clock) *decisioncommand.Commands {
	t.Helper()
	compiled, err := policypg.NewCompiledPolicies(10)
	if err != nil {
		t.Fatal(err)
	}
	metrics, err := decisioncommand.NewMetrics(otel.GetMeterProvider())
	if err != nil {
		t.Fatal(err)
	}
	return decisioncommand.New(decisionpg.NewStore(openDB(t, jobsURL), compiled, 0), at, metrics)
}

type response struct {
	status int
	header http.Header
	body   map[string]any
	raw    string
}

func (r response) read(field string) any { return r.body[field] }

func (r response) id() string {
	id, _ := r.body["id"].(string)
	return id
}

// send is safe to call from any goroutine.
func (i instance) send(method, path, body string, token authtest.Token, header map[string]string) response {
	req := httptest.NewRequest(method, "http://mamori.test/mamori/v1"+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for name, value := range header {
		req.Header.Set(name, value)
	}
	key := authtest.DefaultProofKey()
	token.TenantID, token.ProofKeyThumbprint = i.tenant.ID, key.ToThumbprint()
	raw := authtest.Default().SignToken(token)
	req.Header.Set("Authorization", "DPoP "+raw)
	req.Header.Set("DPoP", key.SignProof(req, raw))
	rec := httptest.NewRecorder()
	i.router.ServeHTTP(rec, req)
	out := response{status: rec.Code, header: rec.Header(), raw: rec.Body.String()}
	_ = json.Unmarshal(rec.Body.Bytes(), &out.body)
	return out
}

func (i instance) asPerson(method, path, body string) response {
	return i.send(method, path, body, authtest.Token{
		Subject: "ana", AuthMethods: []string{"pwd", "mfa"}, AuthTime: time.Now(),
		Scopes: []string{
			string(httpkit.ScopePoliciesRead), string(httpkit.ScopePoliciesWrite), string(httpkit.ScopePoliciesPublish), string(httpkit.ScopeDecisionsRead),
			string(httpkit.ScopeReviewsWrite),
		},
	}, nil)
}

func (i instance) asApp(clientID, method, path, body string, header map[string]string) response {
	return i.send(method, path, body, authtest.Token{
		ClientID: clientID, Subject: clientID, Scopes: []string{string(httpkit.ScopeDecisionsWrite)},
	}, header)
}

func (i instance) decide(key, body string) response {
	return i.asApp(gateway, http.MethodPost, "/decisions", body, map[string]string{"Idempotency-Key": key})
}

func (i instance) settle(id, action, body string) response {
	return i.asApp(gateway, http.MethodPost, "/decisions/"+id+"/"+action, body, nil)
}

func (i instance) require(got response, status int) response {
	i.t.Helper()
	if got.status != status {
		i.t.Fatalf("status = %d, want %d: %s", got.status, status, got.raw)
	}
	return got
}

func (i instance) requireField(got response, field string, want any) {
	i.t.Helper()
	if got.read(field) != want {
		i.t.Fatalf("%s = %v, want %v: %s", field, got.read(field), want, got.raw)
	}
}

func (i instance) requireCode(got response, status int, code string) {
	i.t.Helper()
	i.requireField(i.require(got, status), "code", code)
}

// bind publishes a policy with content and gives it to the context pix.
func (i instance) bind(content, mode string) string {
	i.t.Helper()
	policy := i.require(i.asPerson(http.MethodPost, "/policies", `{"name":"pix",`+content+`}`), http.StatusCreated)
	i.require(i.asPerson(http.MethodPost, "/policies/"+policy.id()+"/publish", `{"revision":1}`), http.StatusOK)
	i.require(i.asPerson(http.MethodPut, "/contexts/pix", `{"policy_id":"`+policy.id()+`","mode":"`+mode+`","revision":0}`), http.StatusOK)
	return policy.id()
}

func transaction(account, amount string) string {
	return `{"context":"pix","operation":"transfer","asset":"BRL","amount":"` + amount + `","source":{"account":"` + account + `"}}`
}

func connect(t *testing.T, databaseURL string, tenantID ids.UUID) *pgx.Conn {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(ctx) })
	setting := ""
	if !tenantID.IsNil() {
		setting = tenantID.String()
	}
	_, err = conn.Exec(ctx, "SELECT set_config('kumi.tenant_id', $1, false), set_config('search_path', $2, false)", setting, baseSchema+"_"+schemaSuffix)
	if err != nil {
		t.Fatal(err)
	}
	return conn
}

func queryInt(t *testing.T, conn *pgx.Conn, sql string, args ...any) int64 {
	t.Helper()
	var out int64
	if err := conn.QueryRow(context.Background(), sql, args...).Scan(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

// requireCounter reads the single counter of the limit whose code is code.
func (i instance) requireCounter(code string, reserved, confirmed int64) {
	i.t.Helper()
	conn := connect(i.t, appURL, i.tenant.ID)
	gotReserved := queryInt(i.t, conn, `SELECT coalesce(sum(reserved), 0)::bigint FROM limit_counters WHERE limit_key LIKE $1 || ':%'`, code)
	gotConfirmed := queryInt(i.t, conn, `SELECT coalesce(sum(confirmed), 0)::bigint FROM limit_counters WHERE limit_key LIKE $1 || ':%'`, code)
	if gotReserved != reserved || gotConfirmed != confirmed {
		i.t.Fatalf("%s = %d reserved and %d confirmed, want %d and %d", code, gotReserved, gotConfirmed, reserved, confirmed)
	}
}
