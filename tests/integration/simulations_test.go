//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/clock"
	"github.com/kumi-blocks/libs/kumi-testkit/go/tenanttest"

	decisionpg "github.com/kumi-blocks/mamori/internal/decision/adapters/postgres"
	policypg "github.com/kumi-blocks/mamori/internal/policy/adapters/postgres"
	simulationpg "github.com/kumi-blocks/mamori/internal/simulation/adapters/postgres"
	simulationcommand "github.com/kumi-blocks/mamori/internal/simulation/command"
	simulationdomain "github.com/kumi-blocks/mamori/internal/simulation/domain"
)

const triedPolicy = `"rules":[{"code":"high","asset":"BRL","expression":"amount > 80","effect":"deny"}],"limits":[
{"code":"day","measure":"amount","asset":"BRL","period":"day","timezone":"America/Sao_Paulo","per":"account","ceiling":"200","on_exceed":"deny"},
{"code":"week","measure":"count","period":"week","timezone":"America/Sao_Paulo","per":"context","ceiling":"25","on_exceed":"review"}]`

func newSimulations(t *testing.T, at clock.Clock) *simulationcommand.Commands {
	t.Helper()
	db := openDB(t, jobsURL)
	return simulationcommand.New(simulationpg.NewStore(db), policypg.NewStore(db), decisionpg.NewStore(db, nil, 0), at)
}

func (i instance) simulate(policyID, mode string, from time.Time) response {
	i.t.Helper()
	return i.simulateRevision(policyID, 1, mode, from)
}

func (i instance) simulateRevision(policyID string, revision int, mode string, from time.Time) response {
	i.t.Helper()
	return i.asPerson(http.MethodPost, "/simulations", fmt.Sprintf(`{"policy_id":"%s","revision":%d,"context":"pix","mode":"%s","from":"%s"}`,
		policyID, revision, mode, from.Format(time.RFC3339Nano)))
}

func (i instance) runSimulation() simulationdomain.Simulation {
	i.t.Helper()
	simulation, found, err := newSimulations(i.t, i.clock).RunNext(tenanttest.NewContext(i.tenant))
	if err != nil || !found {
		i.t.Fatalf("run = %v, %v", found, err)
	}
	return simulation
}

// live sends the same transactions to any policy. What the app does after an allow comes from the numbers of the
// transaction alone, so two policies see the same past.
func (i instance) live(seed uint64) {
	i.t.Helper()
	random := rand.New(rand.NewPCG(seed, 1))
	jobs := newJobs(i.t, i.clock)
	type open struct{ id, body string }
	var waiting []open
	for n := range 120 {
		amount, fate := 1+random.IntN(100), random.IntN(5)
		got := i.require(i.decide(strconv.Itoa(n), transaction(strconv.Itoa(random.IntN(3)), strconv.Itoa(amount))), http.StatusCreated)
		allowed := got.read("outcome") == "allow"
		switch {
		case !allowed || fate == 4:
		case fate == 0:
			i.require(i.settle(got.id(), "release", `{"attempt":1}`), http.StatusOK)
		case fate == 1:
			waiting = append(waiting, open{got.id(), fmt.Sprintf(`{"attempt":1,"amount":"%d"}`, 1+amount/2)})
		default:
			i.require(i.settle(got.id(), "confirm", `{"attempt":1}`), http.StatusOK)
		}
		i.clock.Advance(time.Duration(1+random.IntN(50)) * time.Minute)
		if _, err := jobs.ExpireLapsed(tenanttest.NewContext(i.tenant), 100); err != nil {
			i.t.Fatal(err)
		}
		if n%7 == 0 {
			for _, late := range waiting {
				i.require(i.settle(late.id, "confirm", late.body), http.StatusOK)
			}
			waiting = nil
		}
	}
}

func (i instance) countVerdicts() (map[string]int64, map[string]int64) {
	i.t.Helper()
	page := i.require(i.asPerson(http.MethodGet, "/decisions?limit=200", ""), http.StatusOK)
	var body struct {
		Data []struct {
			Verdict  string
			Findings []struct{ Code string }
		}
	}
	if err := json.Unmarshal([]byte(page.raw), &body); err != nil {
		i.t.Fatal(err)
	}
	verdicts, findings := map[string]int64{}, map[string]int64{}
	for _, d := range body.Data {
		verdicts[d.Verdict]++
		for _, f := range d.Findings {
			findings[f.Code]++
		}
	}
	return verdicts, findings
}

func (i instance) readReport(id string) (map[string]int64, map[string]int64) {
	i.t.Helper()
	got := i.require(i.asPerson(http.MethodGet, "/simulations/"+id, ""), http.StatusOK)
	var body struct {
		Report struct {
			Assets   []struct{ Verdicts []simulationdomain.Movement }
			Findings []struct {
				Code  string
				Count int64
			}
		}
	}
	if err := json.Unmarshal([]byte(got.raw), &body); err != nil {
		i.t.Fatal(err)
	}
	verdicts, findings := map[string]int64{}, map[string]int64{}
	for _, asset := range body.Report.Assets {
		for _, v := range asset.Verdicts {
			verdicts[string(v.To)] += v.Count
		}
	}
	for _, f := range body.Report.Findings {
		findings[f.Code] += f.Count
	}
	return verdicts, findings
}

func TestASimulationSaysWhatThePolicyWouldHaveSaid(t *testing.T) {
	for _, mode := range []string{"advisory", "enforce"} {
		for seed := range uint64(3) {
			t.Run(fmt.Sprintf("%s/%d", mode, seed), func(t *testing.T) { compareWithLive(t, mode, seed) })
		}
	}
}

func compareWithLive(t *testing.T, mode string, seed uint64) {
	t.Helper()
	watched, controlled := newTenantInstance(t), newTenantInstance(t)
	start := watched.clock.Now()
	watched.bind(`"rules":[],"limits":[]`, "advisory")
	watched.live(seed)
	controlled.bind(triedPolicy, mode)
	controlled.live(seed)

	draft := watched.require(watched.asPerson(http.MethodPost, "/policies", `{"name":"draft",`+triedPolicy+`}`), http.StatusCreated)
	created := watched.require(watched.simulate(draft.id(), mode, start), http.StatusAccepted)
	watched.requireField(created, "status", "pending")
	watched.requireCode(watched.simulate(draft.id(), mode, start), http.StatusConflict, "MAMORI-0013")
	if done := watched.runSimulation(); done.Status != simulationdomain.StatusDone || done.Evaluated != 120 {
		t.Fatalf("simulation = %+v", done)
	}
	verdicts, findings := watched.readReport(created.id())
	wantVerdicts, wantFindings := controlled.countVerdicts()
	if !maps.Equal(verdicts, wantVerdicts) || !maps.Equal(findings, wantFindings) {
		t.Fatalf("simulated %v %v, live %v %v", verdicts, findings, wantVerdicts, wantFindings)
	}
	if len(verdicts) != 3 || findings["day"] == 0 || findings["week"] == 0 {
		t.Fatalf("the past does not exercise the policy: %v %v", verdicts, findings)
	}
}

func TestASimulationWhoseProcessStoppedStartsOver(t *testing.T) {
	api := newTenantInstance(t)
	policyID := api.bind(accountLimit, "enforce")
	api.require(api.decide("k", transaction("a", "10")), http.StatusCreated)
	from := api.clock.Now().Add(-time.Hour)
	api.clock.Advance(time.Minute)
	api.requireCode(api.simulateRevision(policyID, 2, "enforce", from), http.StatusConflict, "MAMORI-0003")
	created := api.require(api.simulate(policyID, "enforce", from), http.StatusAccepted)

	ctx, store := tenanttest.NewContext(api.tenant), simulationpg.NewStore(openDB(t, jobsURL))
	conn := connect(t, appURL, api.tenant.ID)
	if _, err := conn.Exec(ctx, `UPDATE simulations SET status = 'running', run = 1, leased_until = $1`, api.clock.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, found, err := newSimulations(t, api.clock).RunNext(ctx); err != nil || found {
		t.Fatalf("took a simulation that is running: %v, %v", found, err)
	}
	api.clock.Advance(2 * time.Minute)
	done := api.runSimulation()
	if done.Status != simulationdomain.StatusDone || done.Run != 2 || done.Report.Decisions != 1 {
		t.Fatalf("simulation = %+v", done)
	}
	stale := done
	stale.Run = 1
	if err := store.RunInTx(ctx, func(ctx context.Context) error { return store.FinishSimulation(ctx, stale) }); !errors.Is(err, simulationdomain.ErrLostRun) {
		t.Fatalf("a run that was taken over wrote its end: %v", err)
	}

	other := newTenantInstance(t)
	other.requireCode(other.asPerson(http.MethodGet, "/simulations/"+created.id(), ""), http.StatusNotFound, "KUMI-0005")
	other.requireCode(other.simulate(policyID, "enforce", from), http.StatusUnprocessableEntity, "MAMORI-0004")
	api.requireCode(api.simulate(policyID, "enforce", api.clock.Now()), http.StatusBadRequest, "KUMI-0001")
}
