package main

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	graphql "github.com/graph-gophers/graphql-go"

	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/capability"
	"github.com/zaentrum/katalog-manager/internal/export"
	"github.com/zaentrum/katalog-manager/internal/filenames"
	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/querylimit"
	"github.com/zaentrum/katalog-manager/internal/rest"
)

// routes mounts the authenticated surface on r, behind authn: GraphQL, whose
// root fields refuse whom they are not for (graph/access.go); the console's
// live catalog stream, for admins; and the REST routes, each for whom it is
// (rest.Register). Without a sign-in it serves what the service declares of
// itself to the CLI (capability).
func routes(r chi.Router, authn func(http.Handler) http.Handler, pol auth.Policy, schema *graphql.Schema,
	stream http.HandlerFunc, api *rest.Handlers) {
	r.Get(capability.Path, capability.Handler)
	r.Get(capability.FactPath, capability.FactSchema)
	// A title as one file: an admin's by the bearer, or by a ticket, which a
	// browser follows without one, so the route sees to both itself.
	r.Get(export.Path+"{itemId}", api.Export(func(next http.Handler) http.Handler {
		return authn(pol.Require(auth.Admin)(next))
	}))
	// How many people say a title is the wrong one: chino-api's signature alone
	// opens it, no sign-in.
	api.RegisterWrongCounts(r)
	r.Group(func(pr chi.Router) {
		pr.Use(authn)
		// Who asks for file names gets them (L.C38).
		pr.Use(filenames.Answers(api.Config()))
		// Within the limits of a request's size, of what its document asks for
		// and of a query's time (querylimit). What an error says of a file
		// leaves with its volume and the path within it (K.C39); the REST
		// routes of the workers and services answer as they did.
		gqlHandler := &querylimit.Handler{Schema: schema, Limits: querylimit.Default, Said: graph.Said(api.Config())}
		pr.Handle("/query", gqlHandler)
		pr.Handle("/graphql", gqlHandler)
		// Also serve GraphQL under the /api/manage prefix so it resolves behind
		// the demo's path-routing (the portal's katalog console posts there).
		pr.Handle("/api/manage/query", gqlHandler)
		pr.Handle("/api/manage/graphql", gqlHandler)
		// What the pipeline does to which title, as it happens: the console's.
		pr.With(pol.Require(auth.Admin)).Get("/api/manage/stream", stream)
		api.Register(pr)
	})
}
