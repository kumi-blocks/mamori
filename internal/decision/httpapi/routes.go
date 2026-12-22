package httpapi

import (
	"context"
	"log/slog"
	"time"

	"github.com/kumi-blocks/libs/kumi-auth/go/auth"
	"github.com/kumi-blocks/libs/kumi-core/go/clock"
	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-core/go/page"

	"github.com/kumi-blocks/mamori/internal/decision/command"
	"github.com/kumi-blocks/mamori/internal/decision/domain"
	"github.com/kumi-blocks/mamori/internal/decision/query"
	"github.com/kumi-blocks/mamori/internal/platform/httpkit"
	"github.com/kumi-blocks/mamori/internal/policy/policyapi"
)

type Routes struct {
	commands *command.Commands
	queries  *query.Queries
	clock    clock.Clock
	logger   *slog.Logger
}

func NewRoutes(commands *command.Commands, queries *query.Queries, c clock.Clock, logger *slog.Logger) *Routes {
	return &Routes{commands: commands, queries: queries, clock: c, logger: logger}
}

func (r *Routes) createDecision(ctx context.Context, in *createDecisionInput) (*createDecisionOutput, error) {
	clientID, err := readClientID(ctx)
	if err != nil {
		return nil, err
	}
	request, err := readTransaction(in.Body.Transaction)
	if err != nil {
		return nil, err
	}
	request.ExpiresIn = time.Duration(in.Body.ExpiresIn) * time.Second
	out, err := r.commands.Decide(ctx, command.DecideInput{Key: domain.Key{ClientID: clientID, Value: in.IdempotencyKey}, Request: request})
	if err != nil {
		return nil, err
	}
	return &createDecisionOutput{IdempotentReplayed: httpkit.MarkReplayed(out.Replayed), Body: r.toAnswer(out.Decision)}, nil
}

func (r *Routes) confirmDecision(ctx context.Context, in *confirmDecisionInput) (*output[DecisionAnswer], error) {
	clientID, err := readClientID(ctx)
	if err != nil {
		return nil, err
	}
	confirm := command.ConfirmInput{ID: in.DecisionID, ClientID: clientID, Attempt: in.Body.Attempt}
	if in.Body.Amount != nil {
		amount, amountErr := readAmount(*in.Body.Amount)
		if amountErr != nil {
			return nil, amountErr
		}
		confirm.Amount = &amount
	}
	decision, err := r.commands.Confirm(ctx, confirm)
	if err != nil {
		return nil, err
	}
	return &output[DecisionAnswer]{Body: r.toAnswer(decision)}, nil
}

func (r *Routes) releaseDecision(ctx context.Context, in *releaseDecisionInput) (*output[DecisionAnswer], error) {
	clientID, err := readClientID(ctx)
	if err != nil {
		return nil, err
	}
	decision, err := r.commands.Release(ctx, command.ReleaseInput{ID: in.DecisionID, ClientID: clientID, Attempt: in.Body.Attempt})
	if err != nil {
		return nil, err
	}
	return &output[DecisionAnswer]{Body: r.toAnswer(decision)}, nil
}

func (r *Routes) getDecisionOutcome(ctx context.Context, in *getDecisionOutcomeInput) (*output[DecisionAnswer], error) {
	clientID, err := readClientID(ctx)
	if err != nil {
		return nil, err
	}
	decision, err := r.queries.FindOwnDecision(ctx, in.DecisionID, clientID)
	if err != nil {
		return nil, err
	}
	return &output[DecisionAnswer]{Body: r.toAnswer(decision)}, nil
}

func (r *Routes) createEvaluation(ctx context.Context, in *createEvaluationInput) (*output[Evaluation], error) {
	request, err := readTransaction(in.Body)
	if err != nil {
		return nil, err
	}
	evaluation, err := r.commands.Evaluate(ctx, request)
	if err != nil {
		return nil, err
	}
	return &output[Evaluation]{Body: toEvaluation(evaluation)}, nil
}

func (r *Routes) listDecisions(ctx context.Context, in *listDecisionsInput) (*output[DecisionPage], error) {
	req, err := in.ParsePage(page.Filters{"list": "decisions", "context": in.Context, "verdict": in.Verdict})
	if err != nil {
		return nil, err
	}
	found, err := r.queries.ListDecisions(ctx, domain.Filter{Context: in.Context, Verdict: policyapi.Effect(in.Verdict)}, req)
	if err != nil {
		return nil, err
	}
	items := make([]DecisionRecord, 0, len(found.Items))
	for _, decision := range found.Items {
		items = append(items, toRecord(decision))
	}
	return &output[DecisionPage]{Body: DecisionPage{Items: items, Page: httpkit.ToPageInfo(found.Info())}}, nil
}

func (r *Routes) getDecision(ctx context.Context, in *getDecisionInput) (*output[DecisionDetail], error) {
	decision, request, err := r.queries.FindDecision(ctx, in.DecisionID)
	if err != nil {
		return nil, err
	}
	return &output[DecisionDetail]{Body: toDetail(decision, request)}, nil
}

func (r *Routes) toAnswer(decision domain.Decision) DecisionAnswer {
	return toAnswer(decision, r.clock.Now())
}

// readClientID is the app a decision belongs to. Postgres matches it: no handler compares it.
func readClientID(ctx context.Context) (string, error) {
	claims, ok := auth.FromContext(ctx)
	if !ok {
		return "", errs.New(errs.Unauthenticated, "")
	}
	return claims.ClientID, nil
}
