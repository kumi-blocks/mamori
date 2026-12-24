package httpapi

import (
	"context"
	"log/slog"
	"strings"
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
	return r.toDecisionOutput(r.commands.Decide(ctx, command.DecideInput{
		Key: domain.Key{ClientID: clientID, Value: in.IdempotencyKey}, Request: request, Service: readService(ctx),
	}))
}

func (r *Routes) createUnguardedDecision(ctx context.Context, in *createUnguardedInput) (*createDecisionOutput, error) {
	clientID, err := readClientID(ctx)
	if err != nil {
		return nil, err
	}
	request, err := readTransaction(in.Body.Transaction)
	if err != nil {
		return nil, err
	}
	request.ExpiresIn = 0
	request.Unguarded = &domain.Unguarded{
		OccurredAt: in.Body.OccurredAt.UTC().Truncate(time.Microsecond), Reason: domain.UnguardedReason(in.Body.Reason),
	}
	return r.toDecisionOutput(r.commands.RecordUnguarded(ctx, command.DecideInput{
		Key: domain.Key{ClientID: clientID, Value: in.IdempotencyKey}, Request: request, Service: readService(ctx),
	}))
}

func (r *Routes) toDecisionOutput(out command.DecideOutput, err error) (*createDecisionOutput, error) {
	if err != nil {
		return nil, err
	}
	answer := r.toAnswer(out.Decision)
	answer.OtherRequest = out.OtherRequest
	return &createDecisionOutput{IdempotentReplayed: httpkit.MarkReplayed(out.Replayed), Body: answer}, nil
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
	evaluation, err := r.commands.Evaluate(ctx, request, readService(ctx))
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
	return toPage(found), nil
}

func (r *Routes) getDecision(ctx context.Context, in *getDecisionInput) (*output[DecisionDetail], error) {
	found, err := r.queries.FindDecision(ctx, in.DecisionID)
	if err != nil {
		return nil, err
	}
	return &output[DecisionDetail]{Body: toDetail(found)}, nil
}

func (r *Routes) listReviews(ctx context.Context, in *listReviewsInput) (*output[DecisionPage], error) {
	req, err := in.ParsePage(page.Filters{"list": "reviews", "context": in.Context})
	if err != nil {
		return nil, err
	}
	found, err := r.queries.ListOpenReviews(ctx, in.Context, r.clock.Now(), req)
	if err != nil {
		return nil, err
	}
	return toPage(found), nil
}

func (r *Routes) approveReview(ctx context.Context, in *resolveReviewInput) (*output[ReviewedDecision], error) {
	return r.resolveReview(ctx, in, domain.ResolutionApproved)
}

func (r *Routes) refuseReview(ctx context.Context, in *resolveReviewInput) (*output[ReviewedDecision], error) {
	return r.resolveReview(ctx, in, domain.ResolutionRefused)
}

func (r *Routes) resolveReview(ctx context.Context, in *resolveReviewInput, resolution domain.Resolution) (*output[ReviewedDecision], error) {
	claims, ok := auth.FromContext(ctx)
	if !ok {
		return nil, errs.New(errs.Unauthenticated, "")
	}
	var problems httpkit.FieldErrors
	problems.CheckText("body.reason", in.Body.Reason)
	if strings.TrimSpace(in.Body.Reason) == "" {
		problems.Add("body.reason", "must not be blank")
	}
	if err := problems.ToError(); err != nil {
		return nil, err
	}
	reviewed, err := r.commands.Review(ctx, command.ReviewInput{
		ID: in.DecisionID, Attempt: in.Body.Attempt, Resolution: resolution, Reason: in.Body.Reason, ReviewedBy: claims.Subject,
	})
	if err != nil {
		return nil, err
	}
	return &output[ReviewedDecision]{Body: ReviewedDecision{DecisionRecord: toRecord(reviewed.Decision), Review: toReview(*reviewed.Review)}}, nil
}

func toPage(found page.Page[domain.Decision]) *output[DecisionPage] {
	items := make([]DecisionRecord, 0, len(found.Items))
	for _, decision := range found.Items {
		items = append(items, toRecord(decision))
	}
	return &output[DecisionPage]{Body: DecisionPage{Data: items, Page: httpkit.ToPageInfo(found.Info())}}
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

// readService is the service of Kumi that calls, as kumi-auth tells it, or empty for an app. It names whose contexts the
// request may use; who may call the route is in the scope.
func readService(ctx context.Context) string {
	name, ok := auth.ReadCallingService(ctx)
	if !ok {
		return ""
	}
	return name
}
