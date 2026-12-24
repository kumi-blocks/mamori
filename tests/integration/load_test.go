//go:build integration && load

package integration

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kumi-blocks/libs/kumi-core/go/clock"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	pgstore "github.com/kumi-blocks/libs/kumi-store/go/postgres"
	"github.com/kumi-blocks/libs/kumi-testkit/go/pgtest"
	"github.com/kumi-blocks/libs/kumi-testkit/go/tenanttest"
	"github.com/testcontainers/testcontainers-go"
)

const (
	loadRounds   = 5
	loadDuration = 5 * time.Second
	warmup       = 5 * time.Second
	loadCallers  = 32
	loadAccounts = 10_000
	// loadConns is the default of DATABASE_MAX_CONNS.
	loadConns = 10

	largeAmount  = `"rules":[{"code":"large","asset":"BRL","expression":"amount > 100000000","effect":"deny"}],"limits":[`
	accountTotal = `{"code":"account","measure":"amount","asset":"BRL","period":"month","timezone":"America/Sao_Paulo","per":"account","ceiling":"1000000000000","on_exceed":"deny"}`
	contextTotal = `{"code":"flow","measure":"count","period":"day","timezone":"America/Sao_Paulo","per":"context","ceiling":"1000000000000","on_exceed":"deny"}`
)

func init() {
	serverOptions = []testcontainers.ContainerCustomizer{testcontainers.WithCmd(
		"postgres", "-c", "fsync=on", "-c", "shared_buffers=1GB", "-c", "max_wal_size=8GB", "-c", "track_wal_io_timing=on",
		"-c", "shared_preload_libraries=pg_stat_statements", "-c", "pg_stat_statements.track_planning=on",
	)}
}

// slowConn adds a round trip of network to each message pgx sends: the containers of the suite are on loopback.
type slowConn struct {
	net.Conn
	roundTrip time.Duration
}

func (c slowConn) Write(b []byte) (int, error) {
	time.Sleep(c.roundTrip)
	return c.Conn.Write(b)
}

func openSlowDB(t *testing.T, roundTrip time.Duration) *pgstore.DB {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(appURL)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = loadConns
	if roundTrip > 0 {
		cfg.ConnConfig.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
			conn, dialErr := (&net.Dialer{}).DialContext(ctx, network, addr)
			return slowConn{Conn: conn, roundTrip: roundTrip}, dialErr
		}
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pgstore.NewDB(pool, pgstore.WithSchema(baseSchema, schemaSuffix))
}

type scenario struct {
	name    string
	api     instance
	sent    atomic.Int64
	closed  []run
	ceiling float64
	open    map[float64][]run
}

func newScenario(t *testing.T, name, limits string, roundTrip time.Duration) *scenario {
	t.Helper()
	api := instance{t: t, router: newRouter(t, openSlowDB(t, roundTrip), clock.System(), patience), tenant: tenants.AddTenant(tenanttest.NewTenant())}
	api.bind(largeAmount+limits+"]", "enforce")
	return &scenario{name: fmt.Sprintf("%s, rede %s", name, roundTrip), api: api, open: map[float64][]run{}}
}

type run struct {
	perSecond float64
	decide    []time.Duration
	confirm   []time.Duration
	waits     map[string]int
	hostBusy  float64
	failure   string
}

// transact decides and confirms one transaction, and answers when each of the two ended.
func (s *scenario) transact() (decided, confirmed time.Time, failure string) {
	n := s.sent.Add(1)
	got := s.api.decide("k"+strconv.FormatInt(n, 10), transaction("acc-"+strconv.FormatInt(n%loadAccounts, 10), "10"))
	decided = time.Now()
	if got.status != http.StatusCreated || got.read("outcome") != "allow" {
		return decided, decided, got.raw
	}
	settled := s.api.settle(got.id(), "confirm", `{"attempt":1}`)
	if settled.status != http.StatusOK {
		return decided, time.Now(), settled.raw
	}
	return decided, time.Now(), ""
}

type collector struct {
	mu sync.Mutex
	run
}

func (c *collector) add(decide, confirm time.Duration, failure string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if failure != "" {
		c.failure = failure
		return
	}
	c.decide = append(c.decide, decide)
	c.confirm = append(c.confirm, confirm)
}

// runClosed keeps loadCallers transactions in flight, to find how many fit in a second.
func (s *scenario) runClosed(duration time.Duration) run {
	var (
		out collector
		wg  sync.WaitGroup
	)
	start := time.Now()
	for range loadCallers {
		wg.Go(func() {
			for time.Since(start) < duration {
				began := time.Now()
				decided, confirmed, failure := s.transact()
				out.add(decided.Sub(began), confirmed.Sub(decided), failure)
			}
		})
	}
	wg.Wait()
	out.perSecond = float64(len(out.decide)) / time.Since(start).Seconds()
	return out.run
}

// runOpen starts transactions at a fixed rate, whatever the answers take. The latency counts from the moment each one
// was due, so a stall shows in every transaction it delayed.
func (s *scenario) runOpen(rate float64, duration time.Duration) run {
	var (
		out collector
		wg  sync.WaitGroup
	)
	start := time.Now()
	for n := range int(rate * duration.Seconds()) {
		due := start.Add(time.Duration(float64(n) / rate * float64(time.Second)))
		time.Sleep(time.Until(due))
		wg.Go(func() {
			decided, confirmed, failure := s.transact()
			out.add(decided.Sub(due), confirmed.Sub(decided), failure)
		})
	}
	wg.Wait()
	out.perSecond = float64(len(out.decide)) / time.Since(start).Seconds()
	return out.run
}

const selectWaits = `SELECT CASE WHEN wait_event IS NULL THEN 'CPU' ELSE wait_event_type || ':' || wait_event END, count(*)
FROM pg_stat_activity WHERE usename = $1 AND state <> 'idle' GROUP BY 1`

// observe runs measure and records what the busy connections waited for meanwhile.
func observe(t *testing.T, admin *pgx.Conn, measure func() run) run {
	t.Helper()
	waits := map[string]int{}
	stop, stopped := make(chan struct{}), make(chan error, 1)
	go func() {
		for {
			select {
			case <-stop:
				stopped <- nil
				return
			case <-time.After(20 * time.Millisecond):
			}
			rows, err := admin.Query(context.Background(), selectWaits, pgtest.AppRole)
			if err != nil {
				stopped <- err
				return
			}
			var (
				name  string
				count int
			)
			if _, err = pgx.ForEachRow(rows, []any{&name, &count}, func() error {
				waits[name] += count
				return nil
			}); err != nil {
				stopped <- err
				return
			}
		}
	}()
	busy, total := readHostCPU()
	out := measure()
	busyAfter, totalAfter := readHostCPU()
	close(stop)
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	if totalAfter > total {
		out.hostBusy = (busyAfter - busy) / (totalAfter - total)
	}
	out.waits = waits
	if out.failure != "" {
		t.Fatalf("a transaction failed: %s", out.failure)
	}
	if len(out.decide) == 0 {
		t.Fatal("no transaction ran")
	}
	return out
}

// readHostCPU is zero where there is no /proc/stat.
func readHostCPU() (busy, total float64) {
	raw, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0, 0
	}
	line, _, _ := strings.Cut(string(raw), "\n")
	for i, field := range strings.Fields(line)[1:] {
		value, _ := strconv.ParseFloat(field, 64)
		// Guest time, from the ninth column on, is already in user time.
		if i > 7 {
			break
		}
		total += value
		if i != 3 && i != 4 {
			busy += value
		}
	}
	return busy, total
}

func TestLoad(t *testing.T) {
	for _, roundTrip := range []time.Duration{0, time.Millisecond} {
		t.Run("network="+roundTrip.String(), func(t *testing.T) { measureLoad(t, roundTrip) })
	}
}

func measureLoad(t *testing.T, roundTrip time.Duration) {
	admin := connect(t, adminURL, ids.Nil)
	if _, err := admin.Exec(context.Background(), "CREATE EXTENSION IF NOT EXISTS pg_stat_statements SCHEMA public"); err != nil {
		t.Fatal(err)
	}
	scenarios := []*scenario{
		newScenario(t, "limite por conta", accountTotal, roundTrip),
		newScenario(t, "limite do contexto", contextTotal+","+accountTotal, roundTrip),
	}
	for _, s := range scenarios {
		if warm := s.runClosed(warmup); warm.failure != "" {
			t.Fatalf("%s: %s", s.name, warm.failure)
		}
	}
	// Autovacuum gets to the new tables after about a minute. Until then the plans are the ones of empty tables.
	for _, statement := range []string{"ANALYZE", "SELECT public.pg_stat_statements_reset()"} {
		if _, err := admin.Exec(context.Background(), statement); err != nil {
			t.Fatal(err)
		}
	}
	for range loadRounds {
		for _, s := range scenarios {
			s.closed = append(s.closed, observe(t, admin, func() run { return s.runClosed(loadDuration) }))
		}
	}
	for _, s := range scenarios {
		s.ceiling = readMedian(s.closed, func(r run) float64 { return r.perSecond })
	}
	shares := []float64{0.5, 0.8}
	for range loadRounds {
		for _, s := range scenarios {
			for _, share := range shares {
				s.open[share] = append(s.open[share], observe(t, admin, func() run { return s.runOpen(s.ceiling*share, loadDuration) }))
			}
		}
	}
	for _, s := range scenarios {
		s.requireEveryTransaction(t)
	}
	report(t, admin, scenarios, shares)
}

// requireEveryTransaction proves that the work happened: each answer has its decision and its place in the counters.
func (s *scenario) requireEveryTransaction(t *testing.T) {
	t.Helper()
	conn := connect(t, appURL, s.api.tenant.ID)
	sent := s.sent.Load()
	if got := queryInt(t, conn, `SELECT count(*) FROM decisions WHERE status = 'confirmed'`); got != sent {
		t.Fatalf("%s: %d decisions are confirmed, want %d", s.name, got, sent)
	}
	s.api.requireCounter("account", 0, sent*10)
}

func report(t *testing.T, admin *pgx.Conn, scenarios []*scenario, shares []float64) {
	t.Helper()
	var out strings.Builder
	fmt.Fprintf(&out, "## Carga: decidir e confirmar\n\nMediana de %d rodadas de %s [mínimo a máximo]. Pool de %d conexões, fsync ligado.\n\n", loadRounds, loadDuration, loadConns)
	out.WriteString("| Cenário | Carga | Transações/s | Decidir p50 (ms) | Decidir p95 (ms) | Decidir p99 (ms) | Confirmar p95 (ms) | Confirmar p99 (ms) | CPU da máquina | Esperas das conexões |\n|---|---|---|---|---|---|---|---|---|---|\n")
	for _, s := range scenarios {
		writeRow(&out, s.name, fmt.Sprintf("teto, %d chamadores", loadCallers), s.closed)
		for _, share := range shares {
			writeRow(&out, s.name, fmt.Sprintf("%.0f%% do teto", share*100), s.open[share])
		}
	}
	var fsyncs int64
	var fsyncTime float64
	if err := admin.QueryRow(context.Background(), `SELECT coalesce(sum(fsyncs), 0)::bigint, coalesce(sum(fsync_time), 0)
FROM pg_stat_io WHERE object = 'wal'`).Scan(&fsyncs, &fsyncTime); err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(&out, "\n%d fsyncs do WAL, %.2f ms em média.\n", fsyncs, fsyncTime/float64(max(fsyncs, 1)))
	writeStatements(t, &out, admin)
	t.Log("\n" + out.String())
	if path := os.Getenv("GITHUB_STEP_SUMMARY"); path != "" {
		if err := os.WriteFile(path, []byte(out.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

const selectStatements = `SELECT calls, mean_plan_time, mean_exec_time, total_plan_time + total_exec_time,
shared_blks_hit / calls, left(regexp_replace(query, '\s+', ' ', 'g'), 110)
FROM public.pg_stat_statements s JOIN pg_roles r ON r.oid = s.userid
WHERE r.rolname = $1 ORDER BY 4 DESC LIMIT 12`

// writeStatements shows where the database spent its time, waits for locks included.
func writeStatements(t *testing.T, out *strings.Builder, admin *pgx.Conn) {
	t.Helper()
	rows, err := admin.Query(context.Background(), selectStatements, pgtest.AppRole)
	if err != nil {
		t.Fatal(err)
	}
	out.WriteString("\n| Chamadas | Planejar (ms) | Executar (ms) | Total (ms) | Blocos por chamada | Consulta |\n|---|---|---|---|---|---|\n")
	var (
		calls, blocks     int64
		plan, exec, total float64
		query             string
	)
	if _, err = pgx.ForEachRow(rows, []any{&calls, &plan, &exec, &total, &blocks, &query}, func() error {
		fmt.Fprintf(out, "| %d | %.3f | %.3f | %.0f | %d | `%s` |\n", calls, plan, exec, total, blocks, strings.ReplaceAll(query, "|", "\\|"))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func writeRow(out *strings.Builder, name, load string, runs []run) {
	quantile := func(latencies func(run) []time.Duration, q float64) string {
		return describe(runs, "%.1f", func(r run) float64 { return readQuantile(latencies(r), q) })
	}
	decide, confirm := func(r run) []time.Duration { return r.decide }, func(r run) []time.Duration { return r.confirm }
	fmt.Fprintf(out, "| %s | %s | %s | %s | %s | %s | %s | %s | %.0f%% | %s |\n", name, load,
		describe(runs, "%.0f", func(r run) float64 { return r.perSecond }), quantile(decide, 0.5), quantile(decide, 0.95), quantile(decide, 0.99),
		quantile(confirm, 0.95), quantile(confirm, 0.99),
		100*readMedian(runs, func(r run) float64 { return r.hostBusy }), describeWaits(runs))
}

func describe(runs []run, format string, read func(run) float64) string {
	values := readSorted(runs, read)
	return fmt.Sprintf(format+" ["+format+" a "+format+"]", values[len(values)/2], values[0], values[len(values)-1])
}

func describeWaits(runs []run) string {
	totals, sum := map[string]int{}, 0
	for _, r := range runs {
		for name, count := range r.waits {
			totals[name] += count
			sum += count
		}
	}
	names := make([]string, 0, len(totals))
	for name := range totals {
		names = append(names, name)
	}
	slices.SortFunc(names, func(a, b string) int { return cmp.Compare(totals[b], totals[a]) })
	parts := make([]string, 0, 4)
	for _, name := range names[:min(4, len(names))] {
		parts = append(parts, fmt.Sprintf("%s %.0f%%", name, 100*float64(totals[name])/float64(sum)))
	}
	return strings.Join(parts, ", ")
}

func readSorted(runs []run, read func(run) float64) []float64 {
	values := make([]float64, 0, len(runs))
	for _, r := range runs {
		values = append(values, read(r))
	}
	slices.Sort(values)
	return values
}

func readMedian(runs []run, read func(run) float64) float64 {
	return readSorted(runs, read)[len(runs)/2]
}

// readQuantile is in milliseconds, by nearest rank.
func readQuantile(latencies []time.Duration, q float64) float64 {
	sorted := slices.Sorted(slices.Values(latencies))
	return float64(sorted[int(math.Ceil(q*float64(len(sorted))))-1]) / float64(time.Millisecond)
}
