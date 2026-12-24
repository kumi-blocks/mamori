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

func TestOnlyTheMetadataARuleReadsIsKept(t *testing.T) {
	api := newTenantInstance(t)
	policyID := api.bind(channelRule, "enforce")
	body := withMetadata(`{"channel":"app","document":"` + document + `","risk":"high"}`)

	first := api.require(api.decide("k", body), http.StatusCreated)
	api.requireRequest(first.id(), map[string]any{"channel": "app"}, "document", "risk")
	api.requireField(api.require(api.decide("k", body), http.StatusCreated), "id", first.id())
	api.requireCode(api.decide("k", withMetadata(`{"channel":"app","document":"11144477736","risk":"high"}`)), http.StatusUnprocessableEntity, "KUMI-0008")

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

	api.editDraft(policyID, 2, everyKey)
	all := api.require(api.decide("all", body), http.StatusCreated)
	api.requireRequest(all.id(), map[string]any{"channel": "app", "document": document, "risk": "high"})
}

// A policy saved before the columns has them empty, and keeps everything until somebody saves it again.
func TestAPolicyNobodyLookedIntoKeepsEverything(t *testing.T) {
	api := newTenantInstance(t)
	policyID := api.bind(channelRule, "off")
	conn := connect(t, adminURL, api.tenant.ID)
	if _, err := conn.Exec(t.Context(), `UPDATE policies SET draft_metadata = NULL, published_metadata = NULL WHERE id = $1`, policyID); err != nil {
		t.Fatal(err)
	}
	old := api.require(api.decide("old", withMetadata(`{"document":"`+document+`"}`)), http.StatusCreated)
	api.requireRequest(old.id(), map[string]any{"document": document})
	api.editDraft(policyID, 1, riskRule)
	api.require(api.asPerson(http.MethodPost, "/policies/"+policyID+"/publish", `{"revision":2}`), http.StatusOK)
	now := api.require(api.decide("now", withMetadata(`{"document":"`+document+`"}`)), http.StatusCreated)
	api.requireRequest(now.id(), nil, "document")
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
