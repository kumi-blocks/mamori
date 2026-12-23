//go:build integration

package integration

import (
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kumi-blocks/libs/kumi-testkit/go/tenanttest"
)

const reviewedLimits = `"review_expires_in":3600,"rules":[],"limits":[
{"code":"soft","measure":"amount","asset":"BRL","period":"day","timezone":"America/Sao_Paulo","per":"account","ceiling":"100","on_exceed":"review"},
{"code":"hard","measure":"amount","asset":"BRL","period":"day","timezone":"America/Sao_Paulo","per":"account","ceiling":"1000","on_exceed":"deny"}]`

func (i instance) review(id, action string) response {
	return i.asPerson(http.MethodPost, "/reviews/"+id+"/"+action, `{"attempt":1,"reason":"checked by phone"}`)
}

func (i instance) requireQueue(ids ...string) {
	i.t.Helper()
	page := i.require(i.asPerson(http.MethodGet, "/reviews?context=pix", ""), http.StatusOK)
	waiting, _ := page.read("data").([]any)
	if len(waiting) != len(ids) {
		i.t.Fatalf("%d reviews wait, want %d: %s", len(waiting), len(ids), page.raw)
	}
	for n, item := range waiting {
		if record, _ := item.(map[string]any); record["id"] != ids[n] {
			i.t.Fatalf("review %d = %v, want %s", n, record["id"], ids[n])
		}
	}
}

func TestAPersonAnswersAReviewAndTheCallerGoesOn(t *testing.T) {
	api := newTenantInstance(t)
	api.bind(reviewedLimits, "enforce")
	first := api.require(api.decide("first", transaction("a", "600")), http.StatusCreated)
	second := api.require(api.decide("second", transaction("a", "700")), http.StatusCreated)
	third := api.require(api.decide("third", transaction("a", "300")), http.StatusCreated)
	for _, got := range []response{first, second, third} {
		api.requireField(got, "outcome", "review")
	}
	api.requireCounter("hard", 0, 0)
	api.requireQueue(first.id(), second.id(), third.id())

	approvals := make([]response, 5)
	var wg sync.WaitGroup
	for n := range approvals {
		wg.Go(func() { approvals[n] = api.review(first.id(), "approve") })
	}
	wg.Wait()
	for _, got := range approvals {
		api.requireField(api.require(got, http.StatusOK), "outcome", "allow")
	}
	api.requireCounter("soft", 600, 0)
	api.requireCounter("hard", 600, 0)
	api.requireCode(api.review(first.id(), "refuse"), http.StatusConflict, "MAMORI-0009")

	api.requireCode(api.review(second.id(), "approve"), http.StatusConflict, "MAMORI-0011")
	api.requireCounter("hard", 600, 0)
	api.requireQueue(second.id(), third.id())
	api.requireField(api.require(api.review(second.id(), "refuse"), http.StatusOK), "status", "denied")
	api.requireField(api.require(api.decide("second", transaction("a", "700")), http.StatusCreated), "outcome", "deny")

	outcome := api.require(api.asApp(gateway, http.MethodGet, "/decisions/"+first.id()+"/outcome", "", nil), http.StatusOK)
	api.requireField(outcome, "outcome", "allow")
	api.requireField(outcome, "verdict", "review")
	api.requireField(api.require(api.settle(first.id(), "confirm", `{"attempt":1}`), http.StatusOK), "outcome", "settled")
	api.requireCounter("hard", 0, 600)

	api.clock.Advance(time.Hour)
	api.requireQueue()
	api.requireCode(api.review(third.id(), "approve"), http.StatusConflict, "MAMORI-0009")
	if out, err := newJobs(t, api.clock).ExpireLapsed(tenanttest.NewContext(api.tenant), 10); err != nil || out.Expired != 1 {
		t.Fatalf("expire = %+v, %v", out, err)
	}

	detail := api.require(api.asPerson(http.MethodGet, "/decisions/"+second.id(), ""), http.StatusOK)
	review, _ := detail.read("review").(map[string]any)
	if review["resolution"] != "refused" || review["reviewed_by"] != "ana" || review["reason"] != "checked by phone" {
		t.Fatalf("review = %v", review)
	}
}

func TestAnApprovalCountsInThePeriodOfTheDecision(t *testing.T) {
	api := newTenantInstance(t)
	api.bind(strings.Replace(reviewedLimits, "3600", "172800", 1), "enforce")
	yesterday := api.require(api.decide("yesterday", transaction("a", "600")), http.StatusCreated)
	api.clock.Advance(24 * time.Hour)
	today := api.require(api.decide("today", transaction("a", "900")), http.StatusCreated)
	for _, got := range []response{yesterday, today} {
		api.require(api.review(got.id(), "approve"), http.StatusOK)
	}
	api.requireCounter("hard", 1500, 0)
}

func TestWhoStartedATransactionDoesNotApproveIt(t *testing.T) {
	api := newTenantInstance(t)
	api.bind(reviewedLimits, "enforce")
	own := strings.Replace(transaction("a", "600"), `"context"`, `"initiator":{"id":"ana"},"context"`, 1)
	got := api.require(api.decide("own", own), http.StatusCreated)
	api.requireCode(api.review(got.id(), "approve"), http.StatusForbidden, "MAMORI-0012")
	api.requireCode(newTenantInstance(t).review(got.id(), "refuse"), http.StatusNotFound, "KUMI-0005")
	api.require(api.review(got.id(), "refuse"), http.StatusOK)
}
