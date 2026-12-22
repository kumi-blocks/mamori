package httpkit

import (
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-core/go/page"
)

// FieldErrors collects the rules the schema cannot express. A field is named where it is, as huma names the
// fields it validates: body.legs[0].amount, query.limit, path.account_id.
type FieldErrors []errs.FieldError

func (f *FieldErrors) Add(field, message string) {
	*f = append(*f, errs.FieldError{Field: field, Code: errs.InvalidField.Code, Message: message})
}

// CheckText refuses the NUL character, which Postgres cannot store.
func (f *FieldErrors) CheckText(field string, values ...string) {
	for _, value := range values {
		if strings.ContainsRune(value, 0) {
			f.Add(field, "must not have the NUL character")
			return
		}
	}
}

func (f FieldErrors) ToError() error {
	if len(f) == 0 {
		return nil
	}
	return errs.New(errs.ValidationFailed, "the request has invalid fields").WithFields(f...)
}

// PageQuery is the limit and cursor of a list.
type PageQuery struct {
	Limit  int32  `query:"limit" minimum:"1" maximum:"200" default:"50"`
	Cursor string "query:\"cursor\" doc:\"Opaque value of `page.next_cursor`. Only valid with the same filters.\""
}

func (q PageQuery) ParsePage(filters page.Filters) (page.Request, error) {
	return page.ParseRequest(strconv.Itoa(int(q.Limit)), q.Cursor, filters)
}

// MarkReplayed sets Idempotent-Replayed only on a replay: a first answer carries no such header.
func MarkReplayed(replayed bool) *bool {
	if !replayed {
		return nil
	}
	return &replayed
}

// refuseBlankQueryValues keeps the rule of the contract: a query parameter is absent or has a value, and a blank
// one never means "no filter".
func refuseBlankQueryValues(api huma.API) func(huma.Context, func(huma.Context)) {
	return func(ctx huma.Context, next func(huma.Context)) {
		u := ctx.URL()
		values := u.Query()
		names := make([]string, 0, len(values))
		for name := range values {
			names = append(names, name)
		}
		slices.Sort(names)
		var problems FieldErrors
		for _, name := range names {
			if slices.ContainsFunc(values[name], isBlank) {
				problems.Add("query."+name, "must not be empty when present")
			}
		}
		if err := problems.ToError(); err != nil {
			_ = huma.WriteErr(api, ctx, http.StatusBadRequest, "", err)
			return
		}
		next(ctx)
	}
}

func isBlank(value string) bool {
	return strings.TrimSpace(value) == ""
}

const (
	moneyChallenge    = "`DPoP error=\"invalid_token\"` when the token is not bound to a key or is sent as `Bearer`; `DPoP error=\"invalid_dpop_proof\"` when the `DPoP` proof is missing, signed for another method, URL or origin, or replayed; `DPoP error=\"insufficient_user_authentication\"` (RFC 9470) when a token issued to a person has no `mfa` in `amr`."
	freshMFAChallenge = "`error=\"insufficient_user_authentication\"` with `max_age=600` (RFC 9470) when the token has no `mfa` in `amr` or its `auth_time` is older than 10 minutes, in every tenant: sign in again with the second factor. The scheme is `Bearer`, or `DPoP` for a request with a proof."
	stepUpChallenge   = "`error=\"insufficient_user_authentication\"` with `max_age=600` (RFC 9470) when a token issued to a person has no `mfa` in `amr` and the tenant does not make it optional: sign in again with the second factor. The scheme is `Bearer`, or `DPoP` for a request with a proof."
)

// addChallenges documents the WWW-Authenticate of the 401 an operation that moves money (ADR 16) or takes a scope
// marked step_up or fresh_mfa (ADR 40) answers.
func addChallenges(oapi *huma.OpenAPI) {
	oapi.OnAddOperation = append(oapi.OnAddOperation, func(_ *huma.OpenAPI, op *huma.Operation) {
		if len(op.Security) != 1 {
			return
		}
		switch {
		case op.Security[0][DPoPScheme] != nil:
			documentChallenge(op, moneyChallenge)
		case slices.ContainsFunc(op.Security[0][SecurityScheme], hasMark(MarkFreshMFA)):
			documentChallenge(op, freshMFAChallenge)
		case slices.ContainsFunc(op.Security[0][SecurityScheme], hasMark(MarkStepUp)):
			documentChallenge(op, stepUpChallenge)
		}
	})
}

func documentChallenge(op *huma.Operation, description string) {
	response, ok := op.Responses[strconv.Itoa(http.StatusUnauthorized)]
	if !ok {
		return
	}
	if response.Headers == nil {
		response.Headers = map[string]*huma.Param{}
	}
	response.Headers["WWW-Authenticate"] = &huma.Param{
		Description: description,
		Schema:      &huma.Schema{Type: huma.TypeString},
	}
}
