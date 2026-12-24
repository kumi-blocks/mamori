package bootstrap

import (
	"bytes"
	"flag"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/kumi-blocks/libs/kumi-auth/go/auth"
	"github.com/kumi-blocks/libs/kumi-openapi/go/apierr"
	"github.com/kumi-blocks/libs/kumi-ratelimit/go/ratelimit"
	"github.com/kumi-blocks/libs/kumi-testkit/go/authtest"
	"github.com/kumi-blocks/libs/kumi-testkit/go/tenanttest"
	"go.yaml.in/yaml/v3"

	"github.com/kumi-blocks/mamori/internal/errcodes"
	"github.com/kumi-blocks/mamori/internal/platform/httpkit"
)

const (
	committedSpec   = "../../../api/openapi/mamori.v1.yaml"
	committedMatrix = "../../../api/openapi/mamori.v1.access.csv"
)

var update = flag.Bool("update", false, "rewrite the committed OpenAPI document and the access matrix from the code")

func exportTestSpec(t *testing.T) []byte {
	t.Helper()
	spec, err := ExportSpec()
	if err != nil {
		t.Fatal(err)
	}
	return spec
}

func buildTestPolicy(t *testing.T) *auth.RoutePolicy {
	t.Helper()
	policy, err := auth.NewRoutePolicyFromOpenAPI(exportTestSpec(t), httpkit.SecurityScheme, httpkit.DPoPScheme)
	if err != nil {
		t.Fatal(err)
	}
	return policy
}

func TestCommittedSpecIsWhatTheCodeServes(t *testing.T) {
	spec := exportTestSpec(t)
	if *update {
		if err := os.WriteFile(committedSpec, spec, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	committed, err := os.ReadFile(committedSpec)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(spec, committed) {
		t.Fatalf("%s is out of date: run make openapi and commit", committedSpec)
	}
}

func TestCommittedAccessMatrixIsWhatTheContractSays(t *testing.T) {
	if err := authtest.CheckMatrixFile(committedMatrix, buildTestPolicy(t), *update); err != nil {
		t.Fatal(err)
	}
}

// TestEveryRouteRefusesWhoItsScopeDoesNotTake sends each refused request of the contract to every route (ADR 42).
func TestEveryRouteRefusesWhoItsScopeDoesNotTake(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	gate, err := tenanttest.NewFixture(productName, 0).BuildGate()
	if err != nil {
		t.Fatal(err)
	}
	routes, err := ListRoutes(nil, exportOptions())
	if err != nil {
		t.Fatal(err)
	}
	router, err := NewAPIRouter(APIRouterConfig{
		Routes: routes, Verifier: authtest.NewVerifier(), Resolver: gate, DocsMode: httpkit.DocsProtected, Logger: logger,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range authtest.FindUndeniedRoutes(router, buildTestPolicy(t)) {
		t.Error(route)
	}
}

// TestOnlyKumiAuthTellsCallersApart keeps the rule of who calls in the scopes (ADR 42).
func TestOnlyKumiAuthTellsCallersApart(t *testing.T) {
	findings, err := authtest.FindCallerChecks("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, finding := range findings {
		t.Error(finding)
	}
}

// TestTheAppsOfATenantDoNotUseUpWhatTheKuraNeeds follows ADR 43 section 5: Kura has a bucket of its own.
func TestTheAppsOfATenantDoNotUseUpWhatTheKuraNeeds(t *testing.T) {
	limit, closeLimiter, err := NewRateLimit(ratelimit.Config{Backend: ratelimit.BackendMemory, DefaultPlan: "default", DefaultRPS: 1, DefaultBurst: 2, MaxEntries: 10}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeLimiter)
	handler := limit(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	tenant := tenanttest.NewContext(tenanttest.NewTenant())
	count := func(caller auth.Caller) int {
		served := 0
		for range 20 {
			rec := httptest.NewRecorder()
			ctx := auth.WithClaims(tenant, auth.Claims{Caller: caller})
			handler.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodPost, "/mamori/v1/decisions", nil))
			if rec.Code == http.StatusOK {
				served++
			}
		}
		return served
	}
	if apps, kura := count(auth.CallerApp), count("service:kura"); apps < 2 || apps > 3 || kura < 3*2 || kura > 3*3 {
		t.Fatalf("the apps got %d requests and then Kura %d, want about 2 and 6", apps, kura)
	}
}

type specOperation struct {
	OperationID string                `yaml:"operationId"`
	Security    []map[string][]string `yaml:"security"`
}

func readContract(t *testing.T) (map[string]specOperation, map[string]bool) {
	t.Helper()
	var doc struct {
		Paths  map[string]map[string]specOperation `yaml:"paths"`
		Scopes struct {
			Scopes []struct {
				Name string `yaml:"name"`
			} `yaml:"scopes"`
		} `yaml:"x-kumi-scopes"`
	}
	if err := yaml.Unmarshal(exportTestSpec(t), &doc); err != nil {
		t.Fatal(err)
	}
	operations, declared := map[string]specOperation{}, map[string]bool{}
	for _, item := range doc.Paths {
		for _, op := range item {
			operations[op.OperationID] = op
		}
	}
	for _, scope := range doc.Scopes.Scopes {
		declared[scope.Name] = true
	}
	return operations, declared
}

func TestScopeBlockDeclaresExactlyTheScopesTheRoutesRequire(t *testing.T) {
	operations, declared := readContract(t)
	required := map[string]bool{}
	for id, op := range operations {
		if len(op.Security) != 1 {
			t.Errorf("%s has %d security requirements, want 1", id, len(op.Security))
		}
		for _, requirement := range op.Security {
			for _, scopes := range requirement {
				for _, scope := range scopes {
					required[scope] = true
					if !declared[scope] {
						t.Errorf("%s requires %s, which x-kumi-scopes does not declare", id, scope)
					}
				}
			}
		}
	}
	for scope := range declared {
		if !required[scope] {
			t.Errorf("%s is declared and no route requires it", scope)
		}
	}
}

func TestEveryCatalogCodeIsDeclaredByARoute(t *testing.T) {
	undocumented, err := apierr.FindUndocumented(exportTestSpec(t), append(errcodes.ListCatalog(), httpkit.ListChainErrors()...)...)
	if err != nil || len(undocumented) > 0 {
		t.Errorf("catalog codes no route declares: %v %v", undocumented, err)
	}
}

func TestEveryDocumentedExampleBelongsToAnOperation(t *testing.T) {
	operations, _ := readContract(t)
	for _, id := range httpkit.ListExampleOperations() {
		if _, ok := operations[id]; !ok {
			t.Errorf("examples of %s, which is not an operation", id)
		}
	}
}
