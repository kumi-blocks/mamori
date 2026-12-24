package domain

import (
	"cmp"
	"maps"
	"math/big"
	"slices"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/ids"

	"github.com/kumi-blocks/mamori/internal/decision/decisionapi"
	"github.com/kumi-blocks/mamori/internal/policy/policyapi"
)

const (
	maxAssets  = 200
	maxLargest = 10
)

// Report compares what the policy of the time said with what the draft says. Amounts of two assets never add up.
type Report struct {
	Decisions int64 `json:"decisions"`
	Changed   int64 `json:"changed"`
	// WithoutData are the decisions left out of the others: the draft reads metadata of them that was not kept, some of it
	// under MissingKeys.
	WithoutData int64          `json:"without_data"`
	MissingKeys []string       `json:"missing_keys"`
	Assets      []AssetReport  `json:"assets"`
	Findings    []FindingCount `json:"findings"`
}

type AssetReport struct {
	Asset     string     `json:"asset"`
	Decisions int64      `json:"decisions"`
	Changed   int64      `json:"changed"`
	Verdicts  []Movement `json:"verdicts"`
	// Largest are the changed decisions with the highest amounts.
	Largest []Change `json:"largest"`
}

// Movement is how many decisions had one verdict and get another, or the same.
type Movement struct {
	From   policyapi.Effect `json:"from"`
	To     policyapi.Effect `json:"to"`
	Count  int64            `json:"count"`
	Amount string           `json:"amount"`
}

type Change struct {
	DecisionID ids.UUID            `json:"decision_id"`
	DecidedAt  time.Time           `json:"decided_at"`
	Amount     int64               `json:"amount"`
	From       policyapi.Effect    `json:"from"`
	To         policyapi.Effect    `json:"to"`
	Findings   []policyapi.Finding `json:"findings"`
}

type FindingCount struct {
	policyapi.Finding
	Count int64 `json:"count"`
}

type verdicts struct {
	from, to policyapi.Effect
}

type movement struct {
	count  int64
	amount big.Int
}

type assetTally struct {
	decisions int64
	changed   int64
	moved     map[verdicts]*movement
	largest   []Change
}

type tally struct {
	assets   map[string]*assetTally
	findings map[policyapi.Finding]int64
	missing  map[string]bool
	// withoutData counts the decisions with something missing.
	withoutData int64
}

func newTally() tally {
	return tally{missing: map[string]bool{}, assets: map[string]*assetTally{}, findings: map[policyapi.Finding]int64{}}
}

func (t tally) add(past decisionapi.Past, simulated policyapi.Assessment) error {
	asset := t.assets[past.Input.Asset]
	if asset == nil {
		if len(t.assets) == maxAssets {
			return ErrTooLarge
		}
		asset = &assetTally{moved: map[verdicts]*movement{}}
		t.assets[past.Input.Asset] = asset
	}
	for _, finding := range simulated.Findings {
		t.findings[finding]++
	}
	key := verdicts{from: past.Verdict, to: simulated.Verdict}
	moved := asset.moved[key]
	if moved == nil {
		moved = &movement{}
		asset.moved[key] = moved
	}
	moved.count++
	moved.amount.Add(&moved.amount, big.NewInt(past.Input.Amount))
	asset.decisions++
	if key.from != key.to {
		asset.changed++
		asset.keepLargest(Change{
			DecisionID: past.ID, DecidedAt: past.Input.At, Amount: past.Input.Amount, From: key.from, To: key.to, Findings: simulated.Findings,
		})
	}
	return nil
}

func (t *tally) addMissing(keys []string) {
	t.withoutData++
	for _, key := range keys {
		t.missing[key] = true
	}
}

func (a *assetTally) keepLargest(change Change) {
	at, _ := slices.BinarySearchFunc(a.largest, change, func(kept, added Change) int {
		if kept.Amount >= added.Amount {
			return -1
		}
		return 1
	})
	if at == maxLargest {
		return
	}
	a.largest = slices.Insert(a.largest, at, change)
	a.largest = a.largest[:min(len(a.largest), maxLargest)]
}

func (t tally) build() Report {
	out := Report{WithoutData: t.withoutData, MissingKeys: slices.AppendSeq([]string{}, maps.Keys(t.missing)), Assets: make([]AssetReport, 0, len(t.assets)), Findings: make([]FindingCount, 0, len(t.findings))}
	slices.Sort(out.MissingKeys)
	for _, name := range slices.Sorted(maps.Keys(t.assets)) {
		asset := t.assets[name]
		report := AssetReport{
			Asset: name, Decisions: asset.decisions, Changed: asset.changed, Largest: append([]Change{}, asset.largest...),
			Verdicts: make([]Movement, 0, len(asset.moved)),
		}
		for key, moved := range asset.moved {
			report.Verdicts = append(report.Verdicts, Movement{From: key.from, To: key.to, Count: moved.count, Amount: moved.amount.String()})
		}
		slices.SortFunc(report.Verdicts, func(a, b Movement) int { return cmp.Or(cmp.Compare(a.From, b.From), cmp.Compare(a.To, b.To)) })
		out.Assets = append(out.Assets, report)
		out.Decisions += asset.decisions
		out.Changed += asset.changed
	}
	for finding, count := range t.findings {
		out.Findings = append(out.Findings, FindingCount{Finding: finding, Count: count})
	}
	slices.SortFunc(out.Findings, func(a, b FindingCount) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Code, b.Code), cmp.Compare(a.Reason, b.Reason))
	})
	return out
}
