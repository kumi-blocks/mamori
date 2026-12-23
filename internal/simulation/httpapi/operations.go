package httpapi

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"

	"github.com/kumi-blocks/mamori/internal/errcodes"
	"github.com/kumi-blocks/mamori/internal/platform/httpkit"
)

var createSimulationOperation = httpkit.Operation{
	ID: "createSimulation", Method: http.MethodPost, Path: "/simulations", Tags: []string{"simulations"},
	Scope: httpkit.ScopePoliciesWrite, Status: http.StatusAccepted,
	Summary: "Try a draft on the decisions of the past",
	Description: "Copies the draft and evaluates it over what a context was asked in a period, in the order it happened, so that the\n" +
		"limits add up as they would have. It changes no decision, counter or limit. The answer comes later in getSimulation.\n\n" +
		"What became of each transaction counts: one that was released or expired gives its limits back when it did, and a\n" +
		"confirmed one counts the real amount. One your app was never told to go on with is taken as done in full.\n" +
		"In `enforce` mode what the draft denies uses no limit. What it sends to review uses the limits only if a person\n" +
		"approved that transaction at the time. In `advisory` mode everything counts.\n\n" +
		"Only decisions whose request is still kept are there, 90 days by default, and only the last attempt of each one.\n" +
		"It does not know what people would have done after another answer. A tenant has one simulation open at a time:\n" +
		"another one is `409` `MAMORI-0013`. Another `revision` than the current one is `409` `MAMORI-0003`.",
	Response: "The simulation, waiting to run",
	Errors:   []errs.Definition{errs.Conflict, errcodes.UnknownPolicy, errcodes.RevisionMismatch, errcodes.SimulationOpen},
}

type createSimulationInput struct {
	Body createSimulationRequest
}

var listSimulationsOperation = httpkit.Operation{
	ID: "listSimulations", Method: http.MethodGet, Path: "/simulations", Tags: []string{"simulations"},
	Scope: httpkit.ScopeDecisionsRead, Status: http.StatusOK,
	Summary: "List simulations", Description: "From the newest to the oldest, without their reports.",
	Response: "A page of simulations", Errors: []errs.Definition{errs.InvalidCursor},
}

type listSimulationsInput struct {
	httpkit.PageQuery
	PolicyID string `query:"policy_id" format:"uuid"`
}

var getSimulationOperation = httpkit.Operation{
	ID: "getSimulation", Method: http.MethodGet, Path: "/simulations/{simulation_id}", Tags: []string{"simulations"},
	Scope: httpkit.ScopeDecisionsRead, Status: http.StatusOK,
	Summary:     "Get a simulation",
	Description: "`report` comes when `status` is `done`. While it is `running`, `evaluated` goes up.",
	Response:    "The simulation", Errors: []errs.Definition{errs.NotFound},
}

type SimulationPath struct {
	SimulationID ids.UUID `path:"simulation_id" required:"true" format:"uuid"`
}

type getSimulationInput struct {
	SimulationPath
}

type output[T any] struct {
	Body T
}

func (r *Routes) Register(api huma.API) {
	httpkit.Register(api, r.logger, createSimulationOperation.WithLicense(r.license), r.createSimulation)
	httpkit.Register(api, r.logger, listSimulationsOperation, r.listSimulations)
	httpkit.Register(api, r.logger, getSimulationOperation, r.getSimulation)
}
