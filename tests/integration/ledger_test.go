//go:build integration

package integration

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/clock"
	"github.com/kumi-blocks/libs/kumi-testkit/go/authtest"
	"github.com/kumi-blocks/libs/kumi-testkit/go/tenanttest"

	"github.com/kumi-blocks/mamori/internal/platform/httpkit"
)

const (
	ledger      = "kura:01993f1a-7b20-7c10-8a5e-1f6a2b3c4d01"
	otherLedger = "kura:01993f1a-7b20-7c10-8a5e-1f6a2b3c4d02"
)

// asKura calls with the token of the connection of the tenant, as Kagi gives it.
func (i instance) asKura(method, path, body, key string) response {
	client := i.tenant.ID.String() + ".kura-connection"
	header := map[string]string{}
	if key != "" {
		header["Idempotency-Key"] = key
	}
	return i.send(method, path, body, authtest.Token{
		ClientID: client, Subject: client, Caller: "service:kura", Scopes: []string{string(httpkit.ScopeDecisionsWrite)},
	}, header)
}

func (i instance) decideAsKura(key, body string) response {
	return i.asKura(http.MethodPost, "/decisions", body, key)
}

func (i instance) settleAsKura(id, action, body string) response {
	return i.asKura(http.MethodPost, "/decisions/"+id+"/"+action, body, "")
}

func (i instance) bindTo(contextName, policyID, mode string) response {
	return i.asPerson(http.MethodPut, "/contexts/"+contextName, `{"policy_id":"`+policyID+`","mode":"`+mode+`","revision":0}`)
}

// bindLedger gives the policy that bind published also to the ledger.
func (i instance) bindLedger(content, mode string) string {
	i.t.Helper()
	policyID := i.bind(content, mode)
	i.require(i.bindTo(ledger, policyID, mode), http.StatusOK)
	return policyID
}

func inLedger(body string) string { return strings.Replace(body, `"pix"`, `"`+ledger+`"`, 1) }

func unguarded(body, occurredAt, reason string) string {
	return strings.TrimSuffix(body, "}") + `,"occurred_at":"` + occurredAt + `","reason":"` + reason + `"}`
}

// TestTheKuraGetsNoDataOfTheCustomer proves the x-kumi-service of each operation: Kura touches only the decisions it
// asked for, and an answer has nothing of the request, not even of its own.
func TestTheKuraGetsNoDataOfTheCustomer(t *testing.T) {
	api, neighbour := newTenantInstance(t), newTenantInstance(t)
	api.bindLedger(reviewedLimits, "enforce")
	neighbour.bindLedger(reviewedLimits, "enforce")
	const secret = "holder-of-the-customer"
	request := inLedger(`{"context":"pix","operation":"transfer","asset":"BRL","amount":"10","source":{"account":"` + secret + `","group":"` + secret +
		`"},"destination":{"account":"` + secret + `"},"initiator":{"id":"` + secret + `"},"metadata":{"note":"` + secret + `"}}`)
	own := api.require(api.decideAsKura("k", request), http.StatusCreated)
	report := unguarded(request, "2026-03-10T14:00:00Z", "observed")
	answers := map[string]response{
		"createDecision":          own,
		"createUnguardedDecision": api.require(api.asKura(http.MethodPost, "/decisions/unguarded", report, "tx"), http.StatusCreated),
		"createEvaluation":        api.require(api.asKura(http.MethodPost, "/evaluations", request, ""), http.StatusOK),
		"getDecisionOutcome":      api.require(api.asKura(http.MethodGet, "/decisions/"+own.id()+"/outcome", "", ""), http.StatusOK),
		"confirmDecision":         api.require(api.settleAsKura(own.id(), "confirm", `{"attempt":1}`), http.StatusOK),
	}
	released := api.require(api.decideAsKura("released", request), http.StatusCreated)
	answers["releaseDecision"] = api.require(api.settleAsKura(released.id(), "release", `{"attempt":1}`), http.StatusOK)
	known := []string{"id", "attempt", "outcome", "verdict", "status", "mode", "policy", "findings", "expires_at", "confirmed_amount", "late", "other_request"}
	for operation, answer := range answers {
		if strings.Contains(answer.raw, secret) {
			t.Errorf("%s repeats what was asked: %s", operation, answer.raw)
		}
		for field := range answer.body {
			if !slices.Contains(known, field) {
				t.Errorf("%s answers %s: say why it is no data of the customer in the x-kumi-service, and list it here", operation, field)
			}
		}
	}

	strangers := map[string]string{
		"an app of the tenant":     api.require(api.decide("k", transaction("a", "10")), http.StatusCreated).id(),
		"the Kura in a neighbour":  neighbour.require(neighbour.decideAsKura("k", request), http.StatusCreated).id(),
		"an app of the neighbour":  neighbour.require(neighbour.decide("k", transaction("a", "10")), http.StatusCreated).id(),
		"nobody, as it is made up": "01993f1a-7b20-7c10-8a5e-1f6a2b3c4dff",
	}
	for owner, id := range strangers {
		api.requireCode(api.asKura(http.MethodGet, "/decisions/"+id+"/outcome", "", ""), http.StatusNotFound, "KUMI-0005")
		for _, action := range []string{"confirm", "release"} {
			if got := api.settleAsKura(id, action, `{"attempt":1}`); got.status != http.StatusNotFound {
				t.Errorf("the Kura could %s the decision of %s: %s", action, owner, got.raw)
			}
		}
	}
	api.requireCode(api.asApp(gateway, http.MethodGet, "/decisions/"+own.id()+"/outcome", "", nil), http.StatusNotFound, "KUMI-0005")
	for _, path := range []string{"/decisions", "/decisions/" + own.id(), "/reviews", "/policies", "/contexts"} {
		api.requireCode(api.asKura(http.MethodGet, path, "", ""), http.StatusForbidden, "KUMI-0004")
	}
}

func TestOnlyTheKuraAsksInTheContextOfALedger(t *testing.T) {
	api := newTenantInstance(t)
	policyID := api.bindLedger(accountLimit, "enforce")
	report := unguarded(transaction("a", "1"), "2026-03-10T14:00:00Z", "observed")
	for _, refused := range []response{
		api.decide("app", inLedger(transaction("a", "1"))),
		api.asApp(gateway, http.MethodPost, "/evaluations", inLedger(transaction("a", "1")), nil),
		api.asApp(gateway, http.MethodPost, "/decisions/unguarded", inLedger(report), map[string]string{"Idempotency-Key": "app"}),
		api.decideAsKura("kura", transaction("a", "1")),
		api.asKura(http.MethodPost, "/evaluations", transaction("a", "1"), ""),
		api.asKura(http.MethodPost, "/decisions/unguarded", report, "kura"),
		api.bindTo("kura:main", policyID, "enforce"),
	} {
		api.requireCode(refused, http.StatusUnprocessableEntity, "MAMORI-0006")
	}
	unbound := strings.Replace(transaction("a", "1"), `"pix"`, `"`+otherLedger+`"`, 1)
	api.requireCode(api.decideAsKura("unbound", unbound), http.StatusUnprocessableEntity, "MAMORI-0007")
	api.requireCounter("account", 0, 0)
	api.requireField(api.require(api.decideAsKura("ok", inLedger(transaction("a", "1"))), http.StatusCreated), "outcome", "allow")
}

func TestAnotherRequestOfTheKuraTakesThePlaceOfAReservedOne(t *testing.T) {
	api := newTenantInstance(t)
	policyID := api.bindLedger(reviewedLimits, "enforce")
	pay := func(key, account, amount string) response {
		t.Helper()
		return api.require(api.decideAsKura(key, inLedger(transaction(account, amount))), http.StatusCreated)
	}
	first := pay("fee", "a", "90")
	second := pay("fee", "a", "95")
	if second.id() != first.id() || second.read("other_request") != nil {
		t.Fatalf("the new request answered %s after %s", second.raw, first.raw)
	}
	api.requireField(second, "attempt", float64(2))
	api.requireField(second, "outcome", "allow")
	api.requireCounter("hard", 95, 0)
	moved := pay("fee", "b", "20")
	api.requireField(moved, "attempt", float64(3))
	api.requireCounter("hard", 20, 0)
	detail := api.require(api.asPerson(http.MethodGet, "/decisions/"+first.id(), ""), http.StatusOK)
	api.requireField(detail, "amount", "20")
	if !strings.Contains(detail.raw, `"source":{"account":"b"}`) {
		t.Fatalf("the detail does not show the new request: %s", detail.raw)
	}
	api.requireCode(api.settleAsKura(first.id(), "confirm", `{"attempt":2}`), http.StatusConflict, "MAMORI-0008")

	confirmed := api.require(api.settleAsKura(first.id(), "confirm", `{"attempt":3}`), http.StatusOK)
	api.requireField(confirmed, "confirmed_amount", "20")
	inReview, denied := pay("review", "c", "500"), pay("denied", "d", "5000")
	for key, want := range map[string]struct{ id, outcome string }{
		"fee": {first.id(), "settled"}, "review": {inReview.id(), "review"}, "denied": {denied.id(), "deny"},
	} {
		got := pay(key, "z", "1")
		api.requireField(got, "id", want.id)
		api.requireField(got, "outcome", want.outcome)
		api.requireField(got, "other_request", true)
	}
	if same := pay("denied", "d", "5000"); same.read("other_request") != nil {
		t.Fatalf("the same request is told as another: %s", same.raw)
	}
	api.requireCounter("hard", 0, 20)

	pay("released", "e", "10")
	released := pay("released", "e", "10")
	api.require(api.settleAsKura(released.id(), "release", `{"attempt":1}`), http.StatusOK)
	api.requireField(pay("released", "e", "30"), "attempt", float64(2))
	api.requireCounter("hard", 30, 20)

	api.require(api.bindTo(otherLedger, policyID, "enforce"), http.StatusOK)
	elsewhere := strings.Replace(transaction("e", "30"), `"pix"`, `"`+otherLedger+`"`, 1)
	api.requireCode(api.decideAsKura("released", elsewhere), http.StatusUnprocessableEntity, "KUMI-0008")
}

// TestConcurrentRequestsWithOneKeyKeepOneReservation has other keys on the same counters, so that a wrong order of locks
// would also show.
func TestConcurrentRequestsWithOneKeyKeepOneReservation(t *testing.T) {
	api := newTenantInstance(t)
	api.bindLedger(dailyLimits, "enforce")
	const keys, tries = 5, 40
	answers := make([]response, keys*tries)
	var wg sync.WaitGroup
	for n := range answers {
		wg.Go(func() {
			account, amount := "acc-"+strconv.Itoa(n%3), strconv.Itoa(100+n)
			answers[n] = api.decideAsKura("k"+strconv.Itoa(n%keys), inLedger(transaction(account, amount)))
		})
	}
	wg.Wait()
	for _, got := range answers {
		if got.status != http.StatusCreated && (got.status != http.StatusConflict || got.read("code") != "KUMI-0009") {
			t.Fatalf("a request answered %d: %s", got.status, got.raw)
		}
	}
	conn := connect(t, appURL, api.tenant.ID)
	total := queryInt(t, conn, `SELECT sum(amount)::bigint FROM decisions WHERE status = 'reserved'`)
	api.requireCounter("flow", keys, 0)
	api.requireCounter("account", total, 0)
}

func TestARequestThatFailsHalfWayLeavesTheReservedOne(t *testing.T) {
	api := newTenantInstance(t)
	api.bindLedger(accountLimit, "advisory")
	first := api.require(api.decideAsKura("k", inLedger(transaction("a", "10"))), http.StatusCreated)
	api.require(api.decideAsKura("other", inLedger(transaction("a", "7"))), http.StatusCreated)

	overflow := inLedger(transaction("a", "9223372036854775807"))
	api.requireCode(api.decideAsKura("k", overflow), http.StatusUnprocessableEntity, "MAMORI-0010")
	api.requireCounter("account", 17, 0)

	patient := api.router
	api.router = newRouter(t, openDB(t, appURL), api.clock, 200*time.Millisecond)
	ctx := context.Background()
	blocker, err := connect(t, appURL, api.tenant.ID).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = blocker.Exec(ctx, `SELECT 1 FROM limit_counters FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	api.requireCode(api.decideAsKura("k", inLedger(transaction("a", "20"))), http.StatusServiceUnavailable, "KUMI-0015")
	if err = blocker.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	api.router = patient
	kept := api.require(api.asKura(http.MethodGet, "/decisions/"+first.id()+"/outcome", "", ""), http.StatusOK)
	api.requireField(kept, "attempt", float64(1))
	api.require(api.settleAsKura(first.id(), "confirm", `{"attempt":1}`), http.StatusOK)
	api.requireCounter("account", 7, 10)
}

// TestATransactionWhoseDecisionGaveWayStillCounts is the race of two tries of one transaction with different fees: the
// first posts after the second took its place.
func TestATransactionWhoseDecisionGaveWayStillCounts(t *testing.T) {
	api := newTenantInstance(t)
	api.bindLedger(accountLimit, "enforce")
	first := api.require(api.decideAsKura("k", inLedger(transaction("a", "100"))), http.StatusCreated)
	api.require(api.decideAsKura("k", inLedger(transaction("a", "101"))), http.StatusCreated)
	api.requireCode(api.settleAsKura(first.id(), "confirm", `{"attempt":1}`), http.StatusConflict, "MAMORI-0008")
	report := unguarded(inLedger(transaction("a", "100")), "2026-03-10T15:00:00Z", "superseded")
	api.require(api.asKura(http.MethodPost, "/decisions/unguarded", report, "tx"), http.StatusCreated)
	api.require(api.settleAsKura(first.id(), "release", `{"attempt":2}`), http.StatusOK)
	api.requireCounter("account", 0, 100)
}

func TestAnUnguardedTransactionCountsOncePastTheCeiling(t *testing.T) {
	api := newTenantInstance(t)
	api.bindLedger(accountLimit, "enforce")
	send := func(key, body string) response {
		return api.asKura(http.MethodPost, "/decisions/unguarded", inLedger(body), key)
	}
	body := unguarded(transaction("a", "700"), "2026-03-10T14:00:00Z", "unavailable")
	first := api.require(send("tx-1", body), http.StatusCreated)
	api.requireField(first, "outcome", "settled")
	api.requireField(first, "verdict", "allow")
	again := api.require(send("tx-1", body), http.StatusCreated)
	if again.raw != first.raw || again.header.Get("Idempotent-Replayed") != "true" {
		t.Fatalf("the repeat answered %s, want %s", again.raw, first.raw)
	}
	api.requireCode(send("tx-1", unguarded(transaction("a", "701"), "2026-03-10T14:00:00Z", "unavailable")), http.StatusUnprocessableEntity, "KUMI-0008")
	past := api.require(send("tx-2", body), http.StatusCreated)
	api.requireField(past, "verdict", "deny")
	api.requireField(past, "status", "confirmed")
	api.requireCounter("account", 0, 1400)
	api.requireField(api.require(api.decideAsKura("next", inLedger(transaction("a", "1"))), http.StatusCreated), "outcome", "deny")

	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() { send("tx-3", body) })
	}
	wg.Wait()
	api.requireCounter("account", 0, 2100)

	detail := api.require(api.asPerson(http.MethodGet, "/decisions/"+past.id(), ""), http.StatusOK)
	if !strings.Contains(detail.raw, `"unguarded":{"occurred_at":"2026-03-10T14:00:00Z","reason":"unavailable"}`) {
		t.Fatalf("the record does not say when and why: %s", detail.raw)
	}
	api.requireField(detail, "created_at", "2026-03-10T15:00:00Z")
	api.requireCode(api.settleAsKura(past.id(), "release", `{"attempt":1}`), http.StatusConflict, "MAMORI-0009")

	for occurredAt, status := range map[string]int{
		"2026-03-10T15:00:30Z": http.StatusCreated, "2026-03-10T15:02:00Z": http.StatusBadRequest,
		"2026-02-07T15:00:00Z": http.StatusCreated, "2026-02-07T14:59:59Z": http.StatusBadRequest,
	} {
		api.require(send("at "+occurredAt, unguarded(transaction("b", "1"), occurredAt, "observed")), status)
	}
	api.clock.Advance(40 * 24 * time.Hour)
	if late := api.require(send("tx-1", body), http.StatusCreated); late.raw != first.raw {
		t.Fatalf("a repeat after the 31 days answered %s, want %s", late.raw, first.raw)
	}
}

// TestAnUnguardedTransactionCountsInThePeriodItHappenedIn turns the day and the month in the timezone of the limit, three
// hours behind UTC.
func TestAnUnguardedTransactionCountsInThePeriodItHappenedIn(t *testing.T) {
	at := clock.NewFake(time.Date(2026, 3, 2, 15, 0, 0, 0, time.UTC))
	api := newInstance(t, tenants.AddTenant(tenanttest.NewTenant()), at)
	api.bindLedger(dailyLimits, "enforce")
	for n, occurredAt := range []string{
		"2026-03-01T02:59:59Z", "2026-03-01T03:00:00Z", "2026-03-02T02:59:59Z", "2026-03-02T03:00:00Z",
	} {
		body := unguarded(inLedger(transaction("a", strconv.Itoa(10*(n+1)))), occurredAt, "unavailable")
		api.require(api.asKura(http.MethodPost, "/decisions/unguarded", body, fmt.Sprintf("tx-%d", n)), http.StatusCreated)
	}
	conn := connect(t, appURL, api.tenant.ID)
	const read = `SELECT coalesce(sum(confirmed), 0)::bigint FROM limit_counters WHERE limit_key LIKE $1 || ':%' AND period_start = $2::text::date`
	for _, want := range []struct {
		code, period string
		confirmed    int64
	}{
		{"flow", "2026-02-28", 1}, {"flow", "2026-03-01", 2}, {"flow", "2026-03-02", 1}, {"account", "2026-02-01", 10}, {"account", "2026-03-01", 90},
	} {
		if got := queryInt(t, conn, read, want.code, want.period); got != want.confirmed {
			t.Errorf("%s of %s = %d, want %d", want.code, want.period, got, want.confirmed)
		}
	}

	jobs, ctx := newJobs(t, at), tenanttest.NewContext(api.tenant)
	at.Advance(time.Date(2026, 5, 1, 2, 0, 0, 0, time.UTC).Sub(at.Now()))
	if _, err := jobs.Cleanup(ctx, 90*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	last := unguarded(inLedger(transaction("a", "5")), "2026-04-01T02:30:00Z", "unavailable")
	api.require(api.asKura(http.MethodPost, "/decisions/unguarded", last, "tx-last"), http.StatusCreated)
	if got := queryInt(t, conn, read, "account", "2026-03-01"); got != 95 {
		t.Errorf("the month whose last transaction came 30 days late has %d, want 95: its counter was deleted", got)
	}
}
