//go:build integration

package integration

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	channelRule = `"rules":[{"code":"channel","expression":"has(metadata.channel) && metadata.channel == \"agent\"","effect":"deny"}],"limits":[]`
	riskRule    = `"rules":[{"code":"risk","expression":"metadata.risk == \"high\"","effect":"deny"}],"limits":[]`
	everyKey    = `"rules":[{"code":"any","expression":"metadata.exists(k, k == \"blocked\")","effect":"deny"}],"limits":[]`

	document = "11144477735"
)

func withMetadata(metadata string) string {
	return strings.TrimSuffix(transaction("a", "10"), "}") + `,"metadata":` + metadata + `}`
}

// requireRequest reads what was kept of a decision.
func (i instance) requireRequest(id string, metadata map[string]any, dropped ...any) {
	i.t.Helper()
	got := i.require(i.asPerson(http.MethodGet, "/decisions/"+id, ""), http.StatusOK)
	request, _ := got.read("request").(map[string]any)
	kept, _ := request["metadata"].(map[string]any)
	names, _ := request["dropped_metadata"].([]any)
	if fmt.Sprint(kept) != fmt.Sprint(metadata) || !slices.Equal(names, dropped) {
		i.t.Fatalf("kept %v and dropped %v, want %v and %v", kept, names, metadata, dropped)
	}
}

func (i instance) editDraft(policyID string, revision int, content string) {
	i.t.Helper()
	i.require(i.asPerson(http.MethodPut, "/policies/"+policyID+"/draft", fmt.Sprintf(`{"revision":%d,%s}`, revision, content)), http.StatusOK)
}

// publishDraft puts content in force over the first version.
func (i instance) publishDraft(policyID, content string) {
	i.t.Helper()
	i.editDraft(policyID, 1, content)
	i.require(i.asPerson(http.MethodPost, "/policies/"+policyID+"/publish", `{"revision":2}`), http.StatusOK)
}

func TestOnlyTheMetadataARuleReadsIsKept(t *testing.T) {
	api := newTenantInstance(t)
	policyID := api.bind(channelRule, "enforce")
	body := withMetadata(`{"channel":"app","document":"` + document + `","risk":"high"}`)

	first := api.require(api.decide("k", body), http.StatusCreated)
	api.requireRequest(first.id(), map[string]any{"channel": "app"}, "document", "risk")
	api.requireField(api.require(api.decide("k", body), http.StatusCreated), "id", first.id())

	unguarded := api.require(api.asApp(gateway, http.MethodPost, "/decisions/unguarded", strings.TrimSuffix(body, "}")+
		`,"occurred_at":"`+api.clock.Now().Format(time.RFC3339Nano)+`","reason":"observed"}`, map[string]string{"Idempotency-Key": "u"}), http.StatusCreated)
	api.requireRequest(unguarded.id(), map[string]any{"channel": "app"}, "document", "risk")

	// A dropped key still decides: the evaluation has all of them.
	api.editDraft(policyID, 1, riskRule)
	drafted := api.require(api.decide("drafted", body), http.StatusCreated)
	api.requireField(drafted, "verdict", "allow")
	api.requireRequest(drafted.id(), map[string]any{"channel": "app", "risk": "high"}, "document")
	api.require(api.asPerson(http.MethodPost, "/policies/"+policyID+"/publish", `{"revision":2}`), http.StatusOK)
	published := api.require(api.decide("published", body), http.StatusCreated)
	api.requireField(published, "verdict", "deny")
	api.requireRequest(published.id(), map[string]any{"risk": "high"}, "channel", "document")

	conn := connect(t, appURL, api.tenant.ID)
	for _, table := range []string{"decisions", "decision_requests", "outbox"} {
		if found := queryInt(t, conn, `SELECT count(*) FROM `+table+` x WHERE x::text LIKE '%' || $1 || '%'`, document); found != 0 {
			t.Errorf("%s has the value of a key no rule reads in %d rows", table, found)
		}
	}

	// Not even something to find the value from: the only copy of the request is the one that was cut.
	if found := queryInt(t, conn, `SELECT count(*) FROM information_schema.columns
WHERE table_schema = current_schema() AND table_name LIKE 'decision%' AND data_type = 'bytea'`); found != 0 {
		t.Errorf("%d columns of the decisions may have a hash of the request", found)
	}

	api.editDraft(policyID, 2, everyKey)
	all := api.require(api.decide("all", body), http.StatusCreated)
	api.requireRequest(all.id(), map[string]any{"channel": "app", "document": document, "risk": "high"})
}

// The same request has to get the same answer whatever happened to the policy meanwhile, so the keys that were kept with
// the first one say what is compared.
func TestARepeatIsComparedByWhatWasKeptOfTheFirst(t *testing.T) {
	const (
		sent         = `{"channel":"app","risk":"low"}`
		otherRisk    = `{"channel":"app","risk":"medium"}`
		otherChannel = `{"channel":"web","risk":"low"}`
		newKey       = `{"channel":"app","risk":"low","document":"` + document + `"}`
	)
	tests := []struct {
		name string
		// first is what the policy reads when the request comes, and change what happens before it is repeated.
		first   string
		change  func(api instance, policyID string)
		same    []string
		another []string
	}{
		{
			name: "nothing changed", first: channelRule,
			change: func(instance, string) {},
			same:   []string{sent, otherRisk, newKey}, another: []string{otherChannel, `{"risk":"low"}`},
		},
		{
			name: "a draft reads another key", first: channelRule,
			change: func(api instance, policyID string) { api.editDraft(policyID, 1, riskRule) },
			same:   []string{sent, otherRisk, newKey}, another: []string{otherChannel},
		},
		{
			name: "the version reads another key and not the first anymore", first: channelRule,
			change: func(api instance, policyID string) { api.publishDraft(policyID, riskRule) },
			same:   []string{sent, otherRisk, newKey}, another: []string{otherChannel},
		},
		{
			name: "the version reads every key now", first: channelRule,
			change: func(api instance, policyID string) { api.publishDraft(policyID, everyKey) },
			same:   []string{sent, otherRisk, newKey}, another: []string{otherChannel},
		},
		{
			name: "the version read every key", first: everyKey,
			change: func(api instance, policyID string) { api.publishDraft(policyID, channelRule) },
			same:   []string{sent}, another: []string{otherRisk, otherChannel, newKey},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := newTenantInstance(t)
			policyID := api.bind(tt.first, "advisory")
			unguarded := func(metadata string) response {
				return api.asApp(gateway, http.MethodPost, "/decisions/unguarded", strings.TrimSuffix(withMetadata(metadata), "}")+
					`,"occurred_at":"2026-03-10T11:00:00.5-03:00","reason":"observed"}`, map[string]string{"Idempotency-Key": "u"})
			}
			decided := api.require(api.decide("k", withMetadata(sent)), http.StatusCreated).id()
			reported := api.require(unguarded(sent), http.StatusCreated).id()
			tt.change(api, policyID)
			for _, metadata := range tt.same {
				api.requireField(api.require(api.decide("k", withMetadata(metadata)), http.StatusCreated), "id", decided)
				api.requireField(api.require(unguarded(metadata), http.StatusCreated), "id", reported)
			}
			for _, metadata := range tt.another {
				api.requireCode(api.decide("k", withMetadata(metadata)), http.StatusUnprocessableEntity, "KUMI-0008")
				api.requireCode(unguarded(metadata), http.StatusUnprocessableEntity, "KUMI-0008")
			}
		})
	}
}

// A new attempt is a new evaluation, so it is kept by the policy of its own time.
func TestANewAttemptIsKeptByThePolicyInForce(t *testing.T) {
	api := newTenantInstance(t)
	policyID := api.bind(channelRule, "enforce")
	id := api.require(api.decide("k", withMetadata(`{"channel":"app","risk":"low"}`)), http.StatusCreated).id()
	api.require(api.settle(id, "release", `{"attempt":1}`), http.StatusOK)
	api.publishDraft(policyID, riskRule)

	again := api.require(api.decide("k", withMetadata(`{"channel":"app","risk":"medium"}`)), http.StatusCreated)
	api.requireField(again, "attempt", 2.0)
	api.requireRequest(id, map[string]any{"risk": "medium"}, "channel")
	api.requireField(api.require(api.decide("k", withMetadata(`{"channel":"web","risk":"medium"}`)), http.StatusCreated), "attempt", 2.0)
	api.requireCode(api.decide("k", withMetadata(`{"channel":"app","risk":"low"}`)), http.StatusUnprocessableEntity, "KUMI-0008")
}

func TestASimulationSaysWhatItCannotKnow(t *testing.T) {
	api := newTenantInstance(t)
	from := api.clock.Now()
	policyID := api.bind(channelRule, "enforce")
	send := func(key, metadata string) {
		t.Helper()
		api.clock.Advance(time.Minute)
		api.require(api.decide(key, withMetadata(metadata)), http.StatusCreated)
	}
	send("dropped-high", `{"risk":"high"}`)
	send("dropped-low", `{"risk":"low"}`)
	send("never-sent", `{"channel":"app"}`)
	api.editDraft(policyID, 1, riskRule)
	send("kept", `{"risk":"high"}`)
	api.clock.Advance(time.Minute)

	created := api.require(api.simulateRevision(policyID, 2, "enforce", from), http.StatusAccepted)
	api.runSimulation()
	got := api.require(api.asPerson(http.MethodGet, "/simulations/"+created.id(), ""), http.StatusOK)
	report, _ := got.read("report").(map[string]any)
	if report["without_data"] != 2.0 || fmt.Sprint(report["missing_metadata"]) != "[risk]" || report["decisions"] != 2.0 {
		t.Fatalf("report = %s", got.raw)
	}
	verdicts, _ := api.readReport(created.id())
	if verdicts["deny"] != 1 || verdicts["review"] != 1 || verdicts["allow"] != 0 {
		t.Fatalf("verdicts = %v, want the kept one denied and the one that never had the key in review", verdicts)
	}
}
