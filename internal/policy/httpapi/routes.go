package httpapi

import (
	"context"
	"errors"
	"log/slog"

	"github.com/kumi-blocks/libs/kumi-auth/go/auth"
	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-core/go/page"

	"github.com/kumi-blocks/mamori/internal/errcodes"
	"github.com/kumi-blocks/mamori/internal/platform/httpkit"
	"github.com/kumi-blocks/mamori/internal/policy/command"
	"github.com/kumi-blocks/mamori/internal/policy/domain"
	"github.com/kumi-blocks/mamori/internal/policy/query"
)

type Routes struct {
	commands *command.Commands
	queries  *query.Queries
	license  httpkit.LicenseGate
	logger   *slog.Logger
}

func NewRoutes(commands *command.Commands, queries *query.Queries, license httpkit.LicenseGate, logger *slog.Logger) *Routes {
	return &Routes{commands: commands, queries: queries, license: license, logger: logger}
}

func (r *Routes) createPolicy(ctx context.Context, in *createPolicyInput) (*output[Policy], error) {
	var problems httpkit.FieldErrors
	problems.CheckText("body.name", in.Body.Name)
	if err := problems.ToError(); err != nil {
		return nil, err
	}
	draft, err := readContent(in.Body.Rules, in.Body.Limits, in.Body.ReviewExpiresIn)
	if err != nil {
		return nil, err
	}
	policy, err := r.commands.CreatePolicy(ctx, in.Body.Name, draft)
	if err != nil {
		return nil, describe(err)
	}
	return &output[Policy]{Body: toPolicy(policy)}, nil
}

func (r *Routes) updatePolicyDraft(ctx context.Context, in *updatePolicyDraftInput) (*output[Policy], error) {
	draft, err := readContent(in.Body.Rules, in.Body.Limits, in.Body.ReviewExpiresIn)
	if err != nil {
		return nil, err
	}
	policy, err := r.commands.UpdateDraft(ctx, command.UpdateDraftInput{PolicyID: in.PolicyID, Revision: in.Body.Revision, Draft: draft})
	if err != nil {
		return nil, describe(err)
	}
	return &output[Policy]{Body: toPolicy(policy)}, nil
}

func (r *Routes) publishPolicy(ctx context.Context, in *publishPolicyInput) (*output[PolicyVersion], error) {
	version, err := r.commands.Publish(ctx, command.PublishInput{PolicyID: in.PolicyID, Revision: in.Body.Revision, By: readActor(ctx)})
	if err != nil {
		return nil, describe(err)
	}
	return &output[PolicyVersion]{Body: toVersion(version)}, nil
}

func (r *Routes) revertPolicy(ctx context.Context, in *revertPolicyInput) (*output[PolicyVersion], error) {
	version, err := r.commands.Revert(ctx, command.RevertInput{
		PolicyID: in.PolicyID, Target: in.Body.Version, Current: in.Body.PublishedVersion, By: readActor(ctx),
	})
	if err != nil {
		return nil, describe(err)
	}
	return &output[PolicyVersion]{Body: toVersion(version)}, nil
}

func (r *Routes) putContext(ctx context.Context, in *putContextInput) (*output[Context], error) {
	binding, err := r.commands.BindContext(ctx, command.BindContextInput{
		Context: in.Context, PolicyID: in.Body.PolicyID, Mode: domain.Mode(in.Body.Mode), Revision: in.Body.Revision,
	})
	if err != nil {
		return nil, err
	}
	return &output[Context]{Body: toContext(binding)}, nil
}

func (r *Routes) listPolicies(ctx context.Context, in *listPoliciesInput) (*output[PolicyPage], error) {
	req, err := in.ParsePage(page.Filters{"list": "policies"})
	if err != nil {
		return nil, err
	}
	found, err := r.queries.ListPolicies(ctx, req)
	if err != nil {
		return nil, err
	}
	return &output[PolicyPage]{Body: PolicyPage{Data: toItems(found.Items, toPolicySummary), Page: httpkit.ToPageInfo(found.Info())}}, nil
}

func (r *Routes) getPolicy(ctx context.Context, in *getPolicyInput) (*output[Policy], error) {
	policy, err := r.queries.FindPolicy(ctx, in.PolicyID)
	if err != nil {
		return nil, err
	}
	return &output[Policy]{Body: toPolicy(policy)}, nil
}

func (r *Routes) listPolicyVersions(ctx context.Context, in *listPolicyVersionsInput) (*output[PolicyVersionPage], error) {
	req, err := in.ParsePage(page.Filters{"list": "policy_versions", "policy_id": in.PolicyID.String()})
	if err != nil {
		return nil, err
	}
	found, err := r.queries.ListVersions(ctx, in.PolicyID, req)
	if err != nil {
		return nil, err
	}
	return &output[PolicyVersionPage]{Body: PolicyVersionPage{
		Data: toItems(found.Items, toVersionSummary), Page: httpkit.ToPageInfo(found.Info()),
	}}, nil
}

func (r *Routes) getPolicyVersion(ctx context.Context, in *getPolicyVersionInput) (*output[PolicyVersion], error) {
	version, err := r.queries.FindVersion(ctx, in.PolicyID, in.Version)
	if err != nil {
		return nil, err
	}
	return &output[PolicyVersion]{Body: toVersion(version)}, nil
}

func (r *Routes) listContexts(ctx context.Context, in *listContextsInput) (*output[ContextPage], error) {
	req, err := in.ParsePage(page.Filters{"list": "contexts"})
	if err != nil {
		return nil, err
	}
	found, err := r.queries.ListContexts(ctx, req)
	if err != nil {
		return nil, err
	}
	return &output[ContextPage]{Body: ContextPage{Data: toItems(found.Items, toContext), Page: httpkit.ToPageInfo(found.Info())}}, nil
}

func readActor(ctx context.Context) string {
	actor, _ := auth.ReadEventActor(ctx)
	return actor.ID
}

// describe names each problem of the policy by where it is in the request body.
func describe(err error) error {
	var invalid *domain.InvalidContentError
	if !errors.As(err, &invalid) {
		return err
	}
	fields := make([]errs.FieldError, 0, len(invalid.Problems))
	for _, p := range invalid.Problems {
		fields = append(fields, errs.FieldError{Field: "body." + p.Field, Code: errcodes.InvalidPolicy.Code, Message: p.Message})
	}
	return errs.New(errcodes.InvalidPolicy, "the policy has rules or limits that cannot decide").WithFields(fields...)
}
