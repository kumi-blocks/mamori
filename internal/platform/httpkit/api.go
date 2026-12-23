package httpkit

import (
	_ "embed"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-openapi/go/apierr"

	"github.com/kumi-blocks/mamori/internal/errcodes"
)

const (
	SecurityScheme = "bearerAuth"
	DPoPScheme     = "dpopAuth"
	RoutePrefix    = "/mamori/v1"
	Title          = "Kumi Mamori Transaction Control API"

	SurfaceWrite = "write"
	SurfaceQuery = "query"
	surfaceKey   = "x-kumi-surface"
	auditKey     = "x-kumi-audit"
)

//go:embed description.md
var apiDescription string

// Registrar puts the operations of one module on the API.
type Registrar interface {
	Register(api huma.API)
}

// NewConfig turns off the docs, spec and schema routes of huma (kumi-openapi apidocs serves them) and the $schema
// link in bodies. The routes keep the /mamori prefix, so the server is the edge host alone (ADR 12).
func NewConfig() huma.Config {
	config := huma.DefaultConfig(Title, "1.0.0")
	config.Info.Description = strings.TrimSpace(apiDescription)
	config.Info.License = &huma.License{Name: "Proprietary", Identifier: "LicenseRef-Proprietary"}
	config.Servers = []*huma.Server{{URL: "https://api.kumi.dev", Description: "Edge"}}
	config.Components.SecuritySchemes = map[string]*huma.SecurityScheme{
		SecurityScheme: {Type: "http", Scheme: "bearer", BearerFormat: "JWT", Description: "The `tid` claim selects the tenant."},
		DPoPScheme:     {Type: "http", Scheme: "DPoP", Description: "A token bound to the client key (RFC 9449), sent as `Authorization: DPoP <token>` with a `DPoP` proof for the method and URL of each request. The operations on decisions take only this scheme. The `tid` claim selects the tenant."},
	}
	for _, tag := range []string{"policies", "contexts", "decisions", "reviews", "simulations"} {
		config.Tags = append(config.Tags, &huma.Tag{Name: tag})
	}
	config.Extensions = map[string]any{scopesKey: ReadScopeBlock()}
	config.DocsPath = ""
	config.OpenAPIPath = ""
	config.SchemasPath = ""
	config.CreateHooks = nil
	return config
}

// NewAPI registers the operations of routes on mux. Arrays are not nullable: a nil slice is never answered and a
// null array in a request is refused. A query parameter sent blank is refused
// before any operation runs.
func NewAPI(mux humago.Mux, routes ...Registrar) huma.API {
	huma.DefaultArrayNullable = false
	api := humago.New(mux, NewConfig())
	apierr.Install(api, errcodes.ListCatalog(), apierr.WithChain(ListChainErrors()...), apierr.WithRateLimitHeaders())
	addChallenges(api.OpenAPI())
	requireHeaderValues(api.OpenAPI())
	api.UseMiddleware(refuseBlankQueryValues(api))
	for _, r := range routes {
		r.Register(api)
	}
	return api
}

// ListChainErrors are the codes any route can answer before its handler: those of every service and the usage limit
// the tenant gate refuses with.
func ListChainErrors() []errs.Definition {
	return append(apierr.DefaultChain(), errs.UsageLimitReached)
}

// requireHeaderValues documents a response header as its type alone: an optional header is absent, never null.
func requireHeaderValues(oapi *huma.OpenAPI) {
	oapi.OnAddOperation = append(oapi.OnAddOperation, func(_ *huma.OpenAPI, op *huma.Operation) {
		for _, response := range op.Responses {
			for _, header := range response.Headers {
				if header.Schema != nil {
					header.Schema.Nullable = false
				}
			}
		}
	})
}
