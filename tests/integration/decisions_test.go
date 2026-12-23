//go:build integration

package integration

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-testkit/go/tenanttest"
)

const dailyLimits = `"rules":[],"limits":[
{"code":"flow","measure":"count","period":"day","timezone":"America/Sao_Paulo","per":"context","ceiling":"100","on_exceed":"deny"},
{"code":"account","measure":"amount","asset":"BRL","period":"month","timezone":"America/Sao_Paulo","per":"account","ceiling":"1000000","on_exceed":"deny"}]`

const accountLimit = `"rules":[],"limits":[
{"code":"account","measure":"amount","asset":"BRL","period":"day","timezone":"America/Sao_Paulo","per":"account","ceiling":"1000","on_exceed":"deny"}]`

func TestConcurrentDecisionsNeverPassTheCeiling(t *testing.T) {
	api := newTenantInstance(t)
	api.bind(dailyLimits, "enforce")
	const requests, ceiling = 1000, 100
	outcomes := make([]response, requests)
	var wg sync.WaitGroup
	for n := range requests {
		wg.Go(func() {
			outcomes[n] = api.decide("k"+strconv.Itoa(n), transaction("acc-"+strconv.Itoa(n%7), "10"))
		})
	}
	wg.Wait()
	allowed := 0
	for _, got := range outcomes {
		api.require(got, http.StatusCreated)
		if got.read("outcome") == "allow" {
			allowed++
			continue
		}
		api.requireField(got, "outcome", "deny")
	}
	if allowed != ceiling {
		t.Fatalf("%d decisions were allowed, want %d", allowed, ceiling)
	}
	api.requireCounter("flow", ceiling, 0)
	api.requireCounter("account", ceiling*10, 0)
}

func TestABusyCounterRefusesInTimeAndKeepsTheKeyUsable(t *testing.T) {
	api := newTenantInstance(t)
	api.bind(accountLimit, "enforce")
	open := api.require(api.decide("open", transaction("busy", "10")), http.StatusCreated)
	api.router = newRouter(t, openDB(t, appURL), api.clock, 200*time.Millisecond)

	ctx := context.Background()
	blocker, err := connect(t, appURL, api.tenant.ID).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = blocker.Exec(ctx, `SELECT 1 FROM limit_counters FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	const requests = 40
	outcomes := make([]response, requests)
	var wg sync.WaitGroup
	for n := range requests {
		wg.Go(func() { outcomes[n] = api.decide("k"+strconv.Itoa(n), transaction("busy", "10")) })
	}
	wg.Wait()
	for _, got := range outcomes {
		api.requireCode(got, http.StatusServiceUnavailable, "KUMI-0015")
	}
	api.requireCode(api.settle(open.id(), "confirm", `{"attempt":1}`), http.StatusServiceUnavailable, "KUMI-0015")
	api.requireField(api.require(api.decide("free", transaction("free", "10")), http.StatusCreated), "outcome", "allow")

	if err = blocker.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	api.requireField(api.require(api.decide("k0", transaction("busy", "10")), http.StatusCreated), "outcome", "allow")
	api.require(api.settle(open.id(), "confirm", `{"attempt":1}`), http.StatusOK)
	api.requireCounter("account", 20, 10)
}

func TestARepeatedKeyAnswersByTheState(t *testing.T) {
	api := newTenantInstance(t)
	api.bind(accountLimit, "enforce")
	first := api.require(api.decide("k1", transaction("a", "600")), http.StatusCreated)
	api.requireField(first, "outcome", "allow")
	again := api.require(api.decide("k1", transaction("a", "600")), http.StatusCreated)
	if again.raw != first.raw || again.header.Get("Idempotent-Replayed") != "true" {
		t.Fatalf("the repeated request answered %s, want %s", again.raw, first.raw)
	}
	api.requireCounter("account", 600, 0)
	api.requireCode(api.decide("k1", transaction("a", "601")), http.StatusUnprocessableEntity, "KUMI-0008")

	denied := api.require(api.decide("k2", transaction("a", "500")), http.StatusCreated)
	api.requireField(denied, "outcome", "deny")
	api.requireCounter("account", 600, 0)

	stranger := api.asApp("other", http.MethodPost, "/decisions/"+first.id()+"/confirm", `{"attempt":1}`, nil)
	api.requireCode(stranger, http.StatusNotFound, "KUMI-0005")

	released := api.require(api.settle(first.id(), "release", `{"attempt":1}`), http.StatusOK)
	if twice := api.require(api.settle(first.id(), "release", `{"attempt":1}`), http.StatusOK); twice.raw != released.raw {
		t.Fatalf("the second release answered %s, want %s", twice.raw, released.raw)
	}
	api.requireCounter("account", 0, 0)
	second := api.require(api.decide("k1", transaction("a", "600")), http.StatusCreated)
	api.requireField(second, "attempt", float64(2))
	api.requireField(second, "outcome", "allow")
	api.requireCode(api.settle(first.id(), "confirm", `{"attempt":1}`), http.StatusConflict, "MAMORI-0008")

	confirmed := api.require(api.settle(first.id(), "confirm", `{"attempt":2,"amount":"450"}`), http.StatusOK)
	if twice := api.require(api.settle(first.id(), "confirm", `{"attempt":2,"amount":"450"}`), http.StatusOK); twice.raw != confirmed.raw {
		t.Fatalf("the second confirm answered %s, want %s", twice.raw, confirmed.raw)
	}
	api.requireCounter("account", 0, 450)
	api.requireField(api.require(api.decide("k1", transaction("a", "600")), http.StatusCreated), "outcome", "settled")
}

func TestExpiredReservationsReturnAndCanStillBeConfirmed(t *testing.T) {
	api := newTenantInstance(t)
	api.bind(accountLimit, "enforce")
	jobs := newJobs(t, api.clock)
	ctx := tenanttest.NewContext(api.tenant)

	swept := api.require(api.decide("swept", transaction("a", "600")), http.StatusCreated)
	api.clock.Advance(16 * time.Minute)
	if out, err := jobs.ExpireLapsed(ctx, 10); err != nil || out.Expired != 1 || len(out.Failed) != 0 || out.Overdue != 0 {
		t.Fatalf("expire = %+v, %v", out, err)
	}
	api.requireCounter("account", 0, 0)
	outcome := api.require(api.asApp(gateway, http.MethodGet, "/decisions/"+swept.id()+"/outcome", "", nil), http.StatusOK)
	api.requireField(outcome, "outcome", "none")

	unswept := api.require(api.decide("unswept", transaction("a", "700")), http.StatusCreated)
	api.clock.Advance(16 * time.Minute)
	renewed := api.require(api.decide("unswept", transaction("a", "700")), http.StatusCreated)
	api.requireField(renewed, "attempt", float64(2))
	api.requireField(renewed, "outcome", "allow")
	if renewed.id() != unswept.id() {
		t.Fatalf("a new attempt made another decision: %s", renewed.raw)
	}
	api.requireCounter("account", 700, 0)

	late := api.require(api.settle(swept.id(), "confirm", `{"attempt":1}`), http.StatusOK)
	api.requireField(late, "late", true)
	api.requireField(late, "outcome", "settled")
	api.requireCounter("account", 700, 600)
	api.requireField(api.require(api.decide("next", transaction("a", "1")), http.StatusCreated), "outcome", "deny")
}

func TestAPublishedVersionDecidesTheNextRequestOnEveryInstance(t *testing.T) {
	first := newTenantInstance(t)
	second := newInstance(t, first.tenant, first.clock)
	policyID := first.bind(`"rules":[{"code":"large","asset":"BRL","expression":"amount > 1000","effect":"deny"}],"limits":[]`, "enforce")
	second.requireField(second.require(second.decide("a", transaction("a", "900")), http.StatusCreated), "outcome", "allow")

	draft := `{"revision":1,"rules":[{"code":"large","asset":"BRL","expression":"amount > 500","effect":"deny"}],"limits":[]}`
	first.require(first.asPerson(http.MethodPut, "/policies/"+policyID+"/draft", draft), http.StatusOK)
	first.requireCode(first.asPerson(http.MethodPut, "/policies/"+policyID+"/draft", draft), http.StatusConflict, "MAMORI-0003")
	published := first.require(first.asPerson(http.MethodPost, "/policies/"+policyID+"/publish", `{"revision":2}`), http.StatusOK)
	if twice := first.require(first.asPerson(http.MethodPost, "/policies/"+policyID+"/publish", `{"revision":2}`), http.StatusOK); twice.raw != published.raw {
		t.Fatalf("publishing twice answered %s, want %s", twice.raw, published.raw)
	}
	second.requireField(second.require(second.decide("b", transaction("a", "900")), http.StatusCreated), "outcome", "deny")

	first.require(first.asPerson(http.MethodPost, "/policies/"+policyID+"/revert", `{"version":1,"published_version":2}`), http.StatusOK)
	second.requireField(second.require(second.decide("c", transaction("a", "900")), http.StatusCreated), "outcome", "allow")
}

func TestAdvisoryCountsPastTheCeilingAndTellsTheTruth(t *testing.T) {
	api := newTenantInstance(t)
	api.bind(accountLimit, "advisory")
	for n, verdict := range []string{"allow", "deny"} {
		got := api.require(api.decide("k"+strconv.Itoa(n), transaction("a", "800")), http.StatusCreated)
		api.requireField(got, "outcome", "allow")
		api.requireField(got, "verdict", verdict)
	}
	api.requireCounter("account", 1600, 0)
	unbound := strings.Replace(transaction("a", "1"), `"pix"`, `"card"`, 1)
	api.requireCode(api.decide("unbound", unbound), http.StatusUnprocessableEntity, "MAMORI-0007")
	ledger := strings.Replace(transaction("a", "1"), `"pix"`, `"kura:main"`, 1)
	api.requireCode(api.decide("ledger", ledger), http.StatusUnprocessableEntity, "MAMORI-0006")
}

func TestADenyIsPublishedWithoutWhatTheCallerSent(t *testing.T) {
	api := newTenantInstance(t)
	api.bind(`"rules":[{"code":"risk","expression":"metadata.risk == \"high\"","effect":"deny"}],"limits":[]`, "enforce")
	body := strings.Replace(transaction("secret-account", "10"), `"context"`, `"metadata":{"risk":"high","note":"secret-note"},"context"`, 1)
	api.requireField(api.require(api.decide("k", body), http.StatusCreated), "outcome", "deny")
	missing := api.require(api.decide("silent", transaction("a", "10")), http.StatusCreated)
	api.requireField(missing, "outcome", "review")

	conn := connect(t, appURL, api.tenant.ID)
	for eventType, want := range map[string]int64{
		"mamori.decision.denied.v1": 1, "mamori.decision.review_opened.v1": 1, "mamori.policy.published.v1": 1, "mamori.audit.recorded.v1": 3,
	} {
		if got := queryInt(t, conn, `SELECT count(*) FROM outbox WHERE event_type = $1`, eventType); got != want {
			t.Errorf("%d events %s, want %d", got, eventType, want)
		}
	}
	if leaked := queryInt(t, conn, `SELECT count(*) FROM outbox WHERE convert_from(payload, 'UTF8') LIKE '%secret%'`); leaked != 0 {
		t.Errorf("%d events have what the caller sent", leaked)
	}
}

func TestCleanupForgetsTheRequestAndKeepsTheDecision(t *testing.T) {
	api := newTenantInstance(t)
	api.bind(accountLimit, "enforce")
	id := api.require(api.decide("k", transaction("a", "10")), http.StatusCreated).id()
	api.require(api.settle(id, "confirm", `{"attempt":1}`), http.StatusOK)
	renewed := api.require(api.decide("renewed", transaction("a", "20")), http.StatusCreated).id()
	api.require(api.settle(renewed, "release", `{"attempt":1}`), http.StatusOK)
	jobs, ctx := newJobs(t, api.clock), tenanttest.NewContext(api.tenant)
	const retention = 90 * 24 * time.Hour

	api.clock.Advance(retention - time.Hour)
	if out, err := jobs.Cleanup(ctx, retention); err != nil || out.Requests != 0 || out.Counters != 1 {
		t.Fatalf("cleanup before the retention = %+v, %v", out, err)
	}
	if kept := api.require(api.asPerson(http.MethodGet, "/decisions/"+id, ""), http.StatusOK); kept.read("request") == nil {
		t.Fatalf("the request is gone too early: %s", kept.raw)
	}
	api.requireField(api.require(api.decide("renewed", transaction("a", "20")), http.StatusCreated), "attempt", float64(2))
	api.clock.Advance(2 * time.Hour)
	if out, err := jobs.Cleanup(ctx, retention); err != nil || out.Requests != 1 {
		t.Fatalf("cleanup after the retention = %+v, %v", out, err)
	}
	if kept := api.require(api.asPerson(http.MethodGet, "/decisions/"+id, ""), http.StatusOK); kept.read("request") != nil {
		t.Fatalf("the request is still there: %s", kept.raw)
	}
	conn := connect(t, appURL, api.tenant.ID)
	if left := queryInt(t, conn, `SELECT count(*) FROM decision_reservations WHERE decision_id = $1`, id); left != 0 {
		t.Fatalf("%d reservations of a decision that is over are still there", left)
	}
	api.require(api.settle(renewed, "confirm", `{"attempt":2}`), http.StatusOK)
	api.requireCounter("account", 0, 20)
}

func TestTenantsDoNotSeeEachOther(t *testing.T) {
	owner, other := newTenantInstance(t), newTenantInstance(t)
	policyID := owner.bind(accountLimit, "enforce")
	id := owner.require(owner.decide("k", transaction("a", "10")), http.StatusCreated).id()
	for _, path := range []string{"/decisions/" + id, "/policies/" + policyID} {
		other.requireCode(other.asPerson(http.MethodGet, path, ""), http.StatusNotFound, "KUMI-0005")
	}
	for _, path := range []string{"/decisions", "/policies", "/contexts"} {
		if found, ok := other.require(other.asPerson(http.MethodGet, path, ""), http.StatusOK).read("data").([]any); !ok || len(found) != 0 {
			t.Errorf("%s shows %v of another tenant", path, found)
		}
	}
	other.requireCode(other.settle(id, "confirm", `{"attempt":1}`), http.StatusNotFound, "KUMI-0005")

	admin := connect(t, adminURL, ids.Nil)
	rows, err := admin.Query(context.Background(), `SELECT c.relname, c.relrowsecurity AND c.relforcerowsecurity
FROM pg_class c JOIN pg_attribute a ON a.attrelid = c.oid AND a.attname = 'tenant_id'
WHERE c.relkind IN ('r', 'p') AND c.relnamespace = (current_schema())::regnamespace`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seen := map[string]bool{}
	for rows.Next() {
		var (
			table  string
			forced bool
		)
		if err = rows.Scan(&table, &forced); err != nil {
			t.Fatal(err)
		}
		if !forced {
			t.Errorf("%s has no forced row level security", table)
		}
		seen[table] = true
	}
	if len(seen) != 8 {
		t.Fatalf("tables with a tenant = %v, want 8", seen)
	}
	for _, tenantID := range []ids.UUID{other.tenant.ID, ids.Nil} {
		conn := connect(t, appURL, tenantID)
		for table := range seen {
			if visible := queryInt(t, conn, `SELECT count(*) FROM `+table); visible != 0 {
				t.Errorf("tenant %s sees %d rows of %s", tenantID, visible, table)
			}
		}
	}
}
