package httpapi

import (
	"strconv"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/ids"

	"github.com/kumi-blocks/mamori/internal/platform/httpkit"
	"github.com/kumi-blocks/mamori/internal/policy/policyapi"
	"github.com/kumi-blocks/mamori/internal/simulation/domain"
)

type createSimulationRequest struct {
	PolicyID ids.UUID   `json:"policy_id" doc:"The policy whose draft to try" format:"uuid"`
	Revision int64      `json:"revision" doc:"The revision of the draft that was read" minimum:"1"`
	Context  string     `json:"context" doc:"The flow whose decisions to go through" pattern:"^[a-z0-9][a-z0-9_.:-]{0,127}$" example:"pix-out"`
	Mode     string     `json:"mode,omitempty" doc:"The mode the draft would be in" enum:"advisory,enforce" default:"enforce"`
	From     time.Time  `json:"from" doc:"The first moment"`
	To       *time.Time `json:"to,omitempty" doc:"The first moment left out, at most 92 days after the first one. Now when absent."`
}

type PolicyDraftRef struct {
	ID       ids.UUID `json:"id" format:"uuid"`
	Revision int64    `json:"revision" doc:"The revision of the draft that was copied"`
}

type SimulationSummary struct {
	ID          ids.UUID       `json:"id" format:"uuid"`
	Policy      PolicyDraftRef `json:"policy"`
	Context     string         `json:"context"`
	Mode        string         `json:"mode" enum:"advisory,enforce"`
	From        time.Time      `json:"from"`
	To          time.Time      `json:"to"`
	Status      string         `json:"status" enum:"pending,running,done,failed"`
	Evaluated   int64          `json:"evaluated" doc:"Decisions gone through so far. It has the ones before the period, which only fill the limits."`
	Failure     *string        "json:\"failure,omitempty\" doc:\"Why it failed. `too_large` is more accounts, assets or transactions still open than a simulation takes: ask for a shorter period.\" enum:\"too_large,internal\""
	RequestedBy string         `json:"requested_by" doc:"Id of who asked"`
	CreatedAt   time.Time      `json:"created_at"`
	FinishedAt  *time.Time     `json:"finished_at,omitempty"`
}

type Simulation struct {
	SimulationSummary
	Report *Report `json:"report,omitempty"`
}

type Report struct {
	Decisions       int64          `json:"decisions" doc:"Decisions of the period that the draft could judge, by the last attempt of each request"`
	Changed         int64          `json:"changed" doc:"The ones that would have another verdict"`
	WithoutData     int64          `json:"without_data" doc:"Decisions of the period that are in no other number here: the draft reads metadata of them that was not kept. When it is not 0, the report is partial."`
	MissingMetadata []string       `json:"missing_metadata" doc:"Keys the draft reads that were not kept in some decision. They are kept from the moment the draft of the policy of the context reads them."`
	Assets          []AssetReport  `json:"assets"`
	Findings        []FindingCount `json:"findings" doc:"How many times each rule and limit of the draft applied. In enforce mode the limits are not checked when a rule already denies."`
}

type AssetReport struct {
	Asset     string          `json:"asset"`
	Decisions int64           `json:"decisions"`
	Changed   int64           `json:"changed"`
	Verdicts  []VerdictCount  `json:"verdicts" doc:"From the verdict of the time to the one of the draft, with the ones that stay"`
	Largest   []ChangedRecord `json:"largest" doc:"The 10 changed decisions with the highest amounts"`
}

type VerdictCount struct {
	From   string `json:"from" enum:"allow,review,deny"`
	To     string `json:"to" enum:"allow,review,deny"`
	Count  int64  `json:"count"`
	Amount string `json:"amount" doc:"Sum in the asset's minor unit. It may not fit in 64 bits." pattern:"^[0-9]+$"`
}

type ChangedRecord struct {
	DecisionID ids.UUID            `json:"decision_id" format:"uuid"`
	DecidedAt  time.Time           `json:"decided_at"`
	Amount     string              `json:"amount"`
	From       string              `json:"from" enum:"allow,review,deny"`
	To         string              `json:"to" enum:"allow,review,deny"`
	Findings   []SimulationFinding `json:"findings" doc:"What the draft says"`
}

type SimulationFinding struct {
	Kind   string `json:"kind" enum:"rule,limit"`
	Code   string `json:"code"`
	Effect string `json:"effect" enum:"allow,review,deny"`
	Reason string `json:"reason" enum:"matched,exceeded,inconclusive"`
}

type FindingCount struct {
	SimulationFinding
	Count int64 `json:"count"`
}

type SimulationPage struct {
	Data []SimulationSummary `json:"data"`
	Page httpkit.PageInfo    `json:"page"`
}

func toSummary(m domain.Simulation) SimulationSummary {
	out := SimulationSummary{
		ID: m.ID, Policy: PolicyDraftRef{ID: m.Draft.PolicyID, Revision: m.Draft.Revision}, Context: m.Context, Mode: string(m.Mode),
		From: httpkit.ToTimestamp(m.From), To: httpkit.ToTimestamp(m.To), Status: string(m.Status), Evaluated: m.Evaluated,
		Failure: httpkit.ToOptional(string(m.Failure)), RequestedBy: m.RequestedBy, CreatedAt: httpkit.ToTimestamp(m.CreatedAt),
	}
	if m.FinishedAt != nil {
		finished := httpkit.ToTimestamp(*m.FinishedAt)
		out.FinishedAt = &finished
	}
	return out
}

func toSimulation(m domain.Simulation) Simulation {
	out := Simulation{SimulationSummary: toSummary(m)}
	if m.Report == nil {
		return out
	}
	out.Report = &Report{
		Decisions: m.Report.Decisions, Changed: m.Report.Changed, WithoutData: m.Report.WithoutData,
		MissingMetadata: append([]string{}, m.Report.MissingKeys...), Assets: make([]AssetReport, 0, len(m.Report.Assets)),
		Findings: make([]FindingCount, 0, len(m.Report.Findings)),
	}
	for _, asset := range m.Report.Assets {
		out.Report.Assets = append(out.Report.Assets, toAssetReport(asset))
	}
	for _, f := range m.Report.Findings {
		out.Report.Findings = append(out.Report.Findings, FindingCount{SimulationFinding: toFinding(f.Finding), Count: f.Count})
	}
	return out
}

func toAssetReport(asset domain.AssetReport) AssetReport {
	out := AssetReport{
		Asset: asset.Asset, Decisions: asset.Decisions, Changed: asset.Changed, Verdicts: make([]VerdictCount, 0, len(asset.Verdicts)),
		Largest: make([]ChangedRecord, 0, len(asset.Largest)),
	}
	for _, v := range asset.Verdicts {
		out.Verdicts = append(out.Verdicts, VerdictCount{From: string(v.From), To: string(v.To), Count: v.Count, Amount: v.Amount})
	}
	for _, change := range asset.Largest {
		record := ChangedRecord{
			DecisionID: change.DecisionID, DecidedAt: httpkit.ToTimestamp(change.DecidedAt), Amount: strconv.FormatInt(change.Amount, 10),
			From: string(change.From), To: string(change.To), Findings: make([]SimulationFinding, 0, len(change.Findings)),
		}
		for _, f := range change.Findings {
			record.Findings = append(record.Findings, toFinding(f))
		}
		out.Largest = append(out.Largest, record)
	}
	return out
}

func toFinding(f policyapi.Finding) SimulationFinding {
	return SimulationFinding{Kind: string(f.Kind), Code: f.Code, Effect: string(f.Effect), Reason: string(f.Reason)}
}
