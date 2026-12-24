package httpkit

import (
	"slices"

	"github.com/kumi-blocks/libs/kumi-auth/go/auth"
)

const (
	scopesKey  = "x-kumi-scopes"
	serviceKey = "x-kumi-service"
	module     = "mamori"

	MarkMoney    = "money"
	MarkStepUp   = auth.MarkStepUp
	MarkFreshMFA = auth.MarkFreshMFA
)

// The scopes of the public contract.
const (
	ScopePoliciesRead    auth.Permission = "mamori:policies:read"
	ScopePoliciesWrite   auth.Permission = "mamori:policies:write"
	ScopePoliciesPublish auth.Permission = "mamori:policies:publish"
	ScopeDecisionsRead   auth.Permission = "mamori:decisions:read"
	ScopeDecisionsWrite  auth.Permission = "mamori:decisions:write"
	ScopeReviewsWrite    auth.Permission = "mamori:reviews:write"
)

// PageLabel names the console page a scope serves, in both languages of the profile editor (ADR 32, 2.1).
type PageLabel struct {
	EN string `json:"en"`
	PT string `json:"pt"`
}

// customerCallers act on the tenant of their token only. An operator is a person there, in its own tenant (ADR 42).
var (
	customerCallers = []auth.Caller{auth.CallerPerson, auth.CallerApp}
	peopleOnly      = []auth.Caller{auth.CallerPerson}
	// decisionCallers has Kura, which acts in a tenant through the connection its people made (ADR 43 section 7).
	decisionCallers = []auth.Caller{auth.CallerApp, "service:kura"}
)

var (
	pagePolicies  = PageLabel{EN: "Policies", PT: "Políticas"}
	pageDecisions = PageLabel{EN: "Decisions", PT: "Decisões"}
	pageReviews   = PageLabel{EN: "Reviews", PT: "Revisões"}
)

// ScopeDeclaration is one scope of the contract. Kagi builds its catalog from it (ADR 32, 2.2) and gives the scope only to
// Callers; kumi-auth refuses everybody else on its routes (ADR 42).
type ScopeDeclaration struct {
	Name        auth.Permission `json:"name"`
	Description string          `json:"description"`
	Label       PageLabel       `json:"label"`
	Callers     []auth.Caller   `json:"callers"`
	Tenant      auth.Reach      `json:"tenant"`
	Marks       []string        `json:"marks,omitempty"`
}

// ScopeBlock is the x-kumi-scopes extension at the root of the contract.
type ScopeBlock struct {
	Module string             `json:"module"`
	Scopes []ScopeDeclaration `json:"scopes"`
}

var declaredScopes = ScopeBlock{Module: module, Scopes: []ScopeDeclaration{
	{
		Name: ScopeDecisionsRead, Label: pageDecisions, Callers: customerCallers, Tenant: auth.ReachOwn,
		Description: "Read decisions and what was asked in each one",
	},
	{
		Name: ScopeDecisionsWrite, Label: pageDecisions, Callers: decisionCallers, Tenant: auth.ReachOwn,
		Description: "Ask for decisions, confirm and release them", Marks: []string{MarkMoney},
	},
	{
		Name: ScopePoliciesRead, Label: pagePolicies, Callers: customerCallers, Tenant: auth.ReachOwn,
		Description: "Read policies, their versions and the contexts that use them",
	},
	{
		Name: ScopePoliciesWrite, Label: pagePolicies, Callers: customerCallers, Tenant: auth.ReachOwn,
		Description: "Create policies and edit their drafts", Marks: []string{MarkStepUp},
	},
	{
		Name: ScopePoliciesPublish, Label: pagePolicies, Callers: peopleOnly, Tenant: auth.ReachOwn,
		Description: "Publish and revert policies, and choose the policy and mode of a context", Marks: []string{MarkFreshMFA},
	},
	{
		Name: ScopeReviewsWrite, Label: pageReviews, Callers: peopleOnly, Tenant: auth.ReachOwn,
		Description: "Approve and refuse the transactions that wait for a review", Marks: []string{MarkStepUp},
	},
}}

// ReadScopeBlock is the x-kumi-scopes block of the contract: every scope an operation of Mamori requires.
func ReadScopeBlock() ScopeBlock {
	return declaredScopes
}

func listMarkedScopes(mark string) []auth.Permission {
	var marked []auth.Permission
	for _, scope := range declaredScopes.Scopes {
		if slices.Contains(scope.Marks, mark) {
			marked = append(marked, scope.Name)
		}
	}
	return marked
}

func hasMark(mark string) func(scope string) bool {
	return func(scope string) bool { return slices.Contains(listMarkedScopes(mark), auth.Permission(scope)) }
}

// ListMoneyScopes are the declared scopes marked money: they take only a DPoP-bound token (ADR 16, ADR 32).
func ListMoneyScopes() []auth.Permission {
	return listMarkedScopes(MarkMoney)
}

// IsMoneyScope answers whether scope moves money, by its mark here or by the floor of kumi-auth.
func IsMoneyScope(scope auth.Permission) bool {
	return slices.Contains(ListMoneyScopes(), scope) || auth.IsMoneyPermission(scope)
}
