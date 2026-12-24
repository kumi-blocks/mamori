package httpapi

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"

	"github.com/kumi-blocks/mamori/internal/errcodes"
	"github.com/kumi-blocks/mamori/internal/platform/httpkit"
)

var createPolicyOperation = httpkit.Operation{
	ID: "createPolicy", Method: http.MethodPost, Path: "/policies", Tags: []string{"policies"},
	Scope: httpkit.ScopePoliciesWrite, Status: http.StatusCreated,
	Summary: "Create a policy",
	Description: "Creates the policy as a draft at `revision` 1. Nothing uses it before publishPolicy and putContext.\n\n" +
		"Every rule runs on each decision and the most severe effect wins: `deny`, then `review`, then `allow`. When no\n" +
		"rule applies and no limit is exceeded, the answer is `allow`. A rule that reads a field the request does not\n" +
		"have is inconclusive and gives `review`; test the field with `has()` when its absence is expected.\n\n" +
		"The draft is checked when it is saved: a rule must compile to true or false, read only the documented fields,\n" +
		"name its asset when it reads `amount`, and stay under the cost ceiling.",
	Response: "Policy created",
	Errors:   []errs.Definition{errcodes.InvalidPolicy, errcodes.AlreadyExists},
}

type createPolicyInput struct {
	Body createPolicyRequest
}

var listPoliciesOperation = httpkit.Operation{
	ID: "listPolicies", Method: http.MethodGet, Path: "/policies", Tags: []string{"policies"},
	Scope: httpkit.ScopePoliciesRead, Status: http.StatusOK,
	Summary: "List policies", Description: "From the oldest to the newest, without the drafts.",
	Response: "A page of policies", Errors: []errs.Definition{errs.InvalidCursor},
}

type listPoliciesInput struct {
	httpkit.PageQuery
}

var getPolicyOperation = httpkit.Operation{
	ID: "getPolicy", Method: http.MethodGet, Path: "/policies/{policy_id}", Tags: []string{"policies"},
	Scope: httpkit.ScopePoliciesRead, Status: http.StatusOK,
	Summary: "Get a policy", Description: "The policy with its draft. getPolicyVersion answers what is in force.",
	Response: "The policy", Errors: []errs.Definition{errs.NotFound},
}

type PolicyPath struct {
	PolicyID ids.UUID `path:"policy_id" required:"true" format:"uuid"`
}

type getPolicyInput struct {
	PolicyPath
}

var updatePolicyDraftOperation = httpkit.Operation{
	ID: "updatePolicyDraft", Method: http.MethodPut, Path: "/policies/{policy_id}/draft", Tags: []string{"policies"},
	Scope: httpkit.ScopePoliciesWrite, Status: http.StatusOK,
	Summary: "Replace the draft of a policy",
	Description: "Replaces every rule and limit of the draft and adds 1 to `revision`. `revision` in the request is the one you\n" +
		"read: when somebody changed the draft since then, the answer is `409` `MAMORI-0003` and nothing is overwritten.\n" +
		"The version in force does not change until publishPolicy.",
	Response: "The policy with the new draft",
	Errors:   []errs.Definition{errs.NotFound, errs.Conflict, errcodes.InvalidPolicy, errcodes.RevisionMismatch},
}

type updatePolicyDraftInput struct {
	PolicyPath
	Body updateDraftRequest
}

var publishPolicyOperation = httpkit.Operation{
	ID: "publishPolicy", Method: http.MethodPost, Path: "/policies/{policy_id}/publish", Tags: []string{"policies"},
	Scope: httpkit.ScopePoliciesPublish, Status: http.StatusOK,
	Summary: "Publish the draft of a policy",
	Description: "Makes the draft at `revision` the next version. A version never changes, and the next decision of every context\n" +
		"that uses the policy already uses it. Publishing a revision that is in force answers the same version again.\n\n" +
		"A limit that keeps its code, measure, asset, period, timezone, window and `per` keeps what it already counted:\n" +
		"only the ceiling and `on_exceed` change under it. Changing any of the others starts its count from zero.",
	Response: "The version in force",
	Errors:   []errs.Definition{errs.NotFound, errs.Conflict, errcodes.InvalidPolicy, errcodes.RevisionMismatch},
}

type publishPolicyInput struct {
	PolicyPath
	Body publishPolicyRequest
}

var revertPolicyOperation = httpkit.Operation{
	ID: "revertPolicy", Method: http.MethodPost, Path: "/policies/{policy_id}/revert", Tags: []string{"policies"},
	Scope: httpkit.ScopePoliciesPublish, Status: http.StatusOK,
	Summary: "Go back to an earlier version of a policy",
	Description: "Publishes the content of an earlier version as the next version, with `reverted_from`. The draft stays as it is.\n" +
		"`published_version` is the version in force you read: when it is another one, the answer is `409` `MAMORI-0003`.",
	Response: "The version in force",
	Errors:   []errs.Definition{errs.NotFound, errs.Conflict, errcodes.InvalidPolicy, errcodes.RevisionMismatch},
}

type revertPolicyInput struct {
	PolicyPath
	Body revertPolicyRequest
}

var listPolicyVersionsOperation = httpkit.Operation{
	ID: "listPolicyVersions", Method: http.MethodGet, Path: "/policies/{policy_id}/versions", Tags: []string{"policies"},
	Scope: httpkit.ScopePoliciesRead, Status: http.StatusOK,
	Summary: "List the versions of a policy", Description: "From the newest to the oldest, without rules and limits.",
	Response: "A page of versions", Errors: []errs.Definition{errs.NotFound, errs.InvalidCursor},
}

type listPolicyVersionsInput struct {
	PolicyPath
	httpkit.PageQuery
}

var getPolicyVersionOperation = httpkit.Operation{
	ID: "getPolicyVersion", Method: http.MethodGet, Path: "/policies/{policy_id}/versions/{version}", Tags: []string{"policies"},
	Scope: httpkit.ScopePoliciesRead, Status: http.StatusOK,
	Summary: "Get a version of a policy", Description: "The rules and limits of a published version.",
	Response: "The version", Errors: []errs.Definition{errs.NotFound},
}

type getPolicyVersionInput struct {
	PolicyPath
	Version int64 `path:"version" required:"true" minimum:"1"`
}

var listContextsOperation = httpkit.Operation{
	ID: "listContexts", Method: http.MethodGet, Path: "/contexts", Tags: []string{"contexts"},
	Scope: httpkit.ScopePoliciesRead, Status: http.StatusOK,
	Summary: "List contexts", Description: "Each context with its policy and mode, by name.",
	Response: "A page of contexts", Errors: []errs.Definition{errs.InvalidCursor},
}

type listContextsInput struct {
	httpkit.PageQuery
}

var putContextOperation = httpkit.Operation{
	ID: "putContext", Method: http.MethodPut, Path: "/contexts/{context}", Tags: []string{"contexts"},
	Scope: httpkit.ScopePoliciesPublish, Status: http.StatusOK,
	Summary: "Choose the policy and mode of a context",
	Description: "A context is a name you choose for a flow, such as `pix-out`, and createDecision names it. The policy must be\n" +
		"published (`MAMORI-0005`). `revision` is the one you read, or 0 for a new context; when it changed since then,\n" +
		"the answer is `409` `MAMORI-0003`. Repeating the same change answers the same context.\n\n" +
		"`kura:<ledger id>` is the context of a ledger of Kura, which only Kura asks about. Any other name that starts with\n" +
		"`kura:` is `422` `MAMORI-0006`.",
	Response: "The context",
	Errors:   []errs.Definition{errs.Conflict, errcodes.RevisionMismatch, errcodes.UnknownPolicy, errcodes.PolicyNotPublished, errcodes.ContextReserved},
}

type putContextInput struct {
	Context string `path:"context" required:"true" pattern:"^[a-z0-9][a-z0-9_.:-]{0,127}$"`
	Body    bindContextRequest
}

type output[T any] struct {
	Body T
}

func (r *Routes) Register(api huma.API) {
	httpkit.Register(api, r.logger, createPolicyOperation.WithLicense(r.license), r.createPolicy)
	httpkit.Register(api, r.logger, listPoliciesOperation, r.listPolicies)
	httpkit.Register(api, r.logger, getPolicyOperation, r.getPolicy)
	httpkit.Register(api, r.logger, updatePolicyDraftOperation, r.updatePolicyDraft)
	httpkit.Register(api, r.logger, publishPolicyOperation, r.publishPolicy)
	httpkit.Register(api, r.logger, revertPolicyOperation, r.revertPolicy)
	httpkit.Register(api, r.logger, listPolicyVersionsOperation, r.listPolicyVersions)
	httpkit.Register(api, r.logger, getPolicyVersionOperation, r.getPolicyVersion)
	httpkit.Register(api, r.logger, listContextsOperation, r.listContexts)
	httpkit.Register(api, r.logger, putContextOperation, r.putContext)
}
