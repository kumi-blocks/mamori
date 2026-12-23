package httpapi

import (
	"context"
	"log/slog"
	"time"

	"github.com/kumi-blocks/libs/kumi-auth/go/auth"
	"github.com/kumi-blocks/libs/kumi-core/go/clock"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-core/go/page"

	"github.com/kumi-blocks/mamori/internal/platform/httpkit"
	"github.com/kumi-blocks/mamori/internal/policy/policyapi"
	"github.com/kumi-blocks/mamori/internal/simulation/command"
	"github.com/kumi-blocks/mamori/internal/simulation/domain"
	"github.com/kumi-blocks/mamori/internal/simulation/query"
)

type Routes struct {
	commands *command.Commands
	queries  *query.Queries
	license  httpkit.LicenseGate
	clock    clock.Clock
	logger   *slog.Logger
}

func NewRoutes(commands *command.Commands, queries *query.Queries, license httpkit.LicenseGate, c clock.Clock, logger *slog.Logger) *Routes {
	return &Routes{commands: commands, queries: queries, license: license, clock: c, logger: logger}
}

func (r *Routes) createSimulation(ctx context.Context, in *createSimulationInput) (*output[Simulation], error) {
	now := r.clock.Now().UTC().Truncate(time.Microsecond)
	from, to := in.Body.From, now
	if in.Body.To != nil {
		to = *in.Body.To
	}
	var problems httpkit.FieldErrors
	fromProblem, toProblem := domain.CheckRange(from, to, now)
	if fromProblem != "" {
		problems.Add("body.from", fromProblem)
	}
	if toProblem != "" {
		problems.Add("body.to", toProblem)
	}
	if err := problems.ToError(); err != nil {
		return nil, err
	}
	actor, _ := auth.ReadEventActor(ctx)
	simulation, err := r.commands.Create(ctx, command.CreateInput{
		PolicyID: in.Body.PolicyID, Revision: in.Body.Revision, Context: in.Body.Context, Mode: policyapi.Mode(in.Body.Mode), From: from, To: to, RequestedBy: actor.ID,
	})
	if err != nil {
		return nil, err
	}
	return &output[Simulation]{Body: toSimulation(simulation)}, nil
}

func (r *Routes) listSimulations(ctx context.Context, in *listSimulationsInput) (*output[SimulationPage], error) {
	req, err := in.ParsePage(page.Filters{"list": "simulations", "policy_id": in.PolicyID})
	if err != nil {
		return nil, err
	}
	policyID := ids.Nil
	if in.PolicyID != "" {
		if policyID, err = ids.Parse(in.PolicyID); err != nil {
			var problems httpkit.FieldErrors
			problems.Add("query.policy_id", "must be a UUID")
			return nil, problems.ToError()
		}
	}
	found, err := r.queries.ListSimulations(ctx, policyID, req)
	if err != nil {
		return nil, err
	}
	items := make([]SimulationSummary, 0, len(found.Items))
	for _, simulation := range found.Items {
		items = append(items, toSummary(simulation))
	}
	return &output[SimulationPage]{Body: SimulationPage{Data: items, Page: httpkit.ToPageInfo(found.Info())}}, nil
}

func (r *Routes) getSimulation(ctx context.Context, in *getSimulationInput) (*output[Simulation], error) {
	simulation, err := r.queries.FindSimulation(ctx, in.SimulationID)
	if err != nil {
		return nil, err
	}
	return &output[Simulation]{Body: toSimulation(simulation)}, nil
}
