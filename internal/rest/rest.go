// Package rest serves the endpoints that stay REST (SPEC §7 KEEP-REST):
// binary/byte-range (artwork, play, subtitles) and the analyzer/packager
// machine contracts (claim, putStep, segments, chapters, packaging-complete).
package rest

import (
	"context"

	"github.com/go-chi/chi/v5"
	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/events"
	"github.com/zaentrum/katalog-manager/internal/export"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// Deps are the dependencies the REST handlers need.
type Deps struct {
	Store      *store.Store
	Cfg        config.Config
	Steps      *processing.Steps
	Events     *events.Producer // nil-safe: packaged-event emit no-ops without a bus
	Packager   Packager         // nil: POST /api/items/{id}/package answers 503
	Extras     ExtraTaker       // nil: POST /api/extras answers 503
	Reencode   Reencoder        // nil: /api/library/reencode answers 503
	TakeIn     TakeIn           // nil: a title that gets no package is taken in by the sweep alone; POST /api/items/{id}/takein answers 503
	Analyses   Analyses         // nil: the steps a series' reset leaves waiting are sent by the sweep alone
	Compliance Compliance       // nil: PUT /api/analyze/rules/{worker} and GET /api/manage/compliance.csv answer 503, and only the nightly pass checks a title packaged again
	Picture    PictureAreas     // nil: /api/picture/* answers 503
	Chapters   ChapterReads     // nil: a chapters PUT keeps no read, GET /api/chapters/items/{id} and /api/chapters/claim answer 503
	Captions   ClosedCaptions   // nil: /api/captions/* answers 503
	Export     *export.Service  // nil: GET /api/manage/export/{itemId} answers 503
	Storages   Rooms            // nil: no worker is kept waiting for room
}

// Analyses sends the analyzer the steps a series' reset left waiting, and the
// transcoder the transcode that waits for an analyzer that gave up
// (retry.Service).
type Analyses interface {
	SendReset(ctx context.Context, ids []string) (int, error)
	SendWaitingTranscode(ctx context.Context, itemID string) (bool, error)
}

// Handlers groups the REST handlers.
type Handlers struct {
	d Deps
	// unrated is the setting that says whether a capped viewer is served
	// unrated titles (ratings.go).
	unrated unratedPolicy
}

func New(d Deps) *Handlers { return &Handlers{d: d} }

// Config is the configuration the routes answer by.
func (h *Handlers) Config() config.Config { return h.d.Cfg }

// Register mounts the KEEP-REST routes onto r, behind the authentication
// middleware, each for those who may call it (auth.Policy):
//
//   - viewers: the reads a player makes, artwork (chino-api proxies posters
//     and portraits here with the viewer's token or stream token; the console
//     reads them at /api/manage/artwork), playback and subtitles; a viewer
//     capped at an age (max_rating) is answered for a title rated above the
//     cap as for a title there is not (ratings.go); and the languages every
//     title of the instance is to have a subtitle in, which are no secret;
//   - workers (an admin, or the platform's service account the analyzer,
//     transcoder and packager mint tokens with): the worker protocol, which
//     hands out paths on disk and writes the pipeline's results (the titles'
//     picture areas, chapters and closed captions, and their backfills,
//     among them), and the
//     settings that are no secret;
//   - ingest (a worker, or an addon's service account): POST /api/ingest,
//     POST /api/extras, which takes a file in as a title's extra, and the
//     attach seam, /api/library/items/{itemId}/subtitles, a subtitle attached
//     to a title;
//   - admins: PUT and DELETE /api/segments/items/{itemId}/byhand/{kind}, a
//     title without a mark of a kind, and the kind given back to the
//     analyzer; POST /api/items/{id}/package, the packaging action an admin's
//     client forwards (chino-api's admin route), POST
//     /api/items/{id}/takein, a title's take-in without a package, and GET
//     /api/manage/compliance.csv (and /compliance.csv, beside /query), the
//     compliance report's rows as CSV, GET /api/manage/titles.csv (and
//     /titles.csv), the titles as CSV, GET /api/manage/gaps.csv (and
//     /gaps.csv), the missing episodes, and GET
//     /api/manage/scans/{id}/files.csv (and /scans/{id}/files.csv), the files
//     a scan lists;
//   - admins, or a ticket of requestExport: GET /api/manage/export/{itemId},
//     a title as one file, which cmd/server mounts itself (Export), as it
//     takes a request without a bearer.
//
// The workers' protocol of an extra (its record, its steps, its
// packaging-complete) is in the worker group too, and so is the workers'
// report of the rules they run with. Bodies are implemented in the per-area
// files (artwork.go, play.go, subtitles.go, analyzer.go, segments.go,
// chapters.go, packaging.go, package.go, settings.go, ingest.go, extras.go,
// migrations.go, reencode.go, takein.go, rules.go, compliance.go, scanfiles.go,
// picture.go, captions.go).
func (h *Handlers) Register(r chi.Router) {
	pol := h.d.Cfg.Policy()

	// Binary / byte-range reads, for any signed-in caller.
	r.Group(func(r chi.Router) {
		r.Use(pol.Require(auth.Viewer))
		r.Get("/api/artwork/{itemId}/{kind}", h.getArtwork)
		// Also serve artwork READS under /api/manage — the same reason GraphQL is
		// mounted twice in cmd/server/routes.go. Only /api/manage is published by a
		// Route, so the bare /api/artwork path is unreachable from a browser and
		// every image in the catalog console 404'd, in every environment.
		//
		// The PUT is deliberately NOT mirrored: it is the analyzer uploading an
		// extracted keyframe from inside the cluster, and it has no reason to be
		// reachable from outside.
		r.Get("/api/manage/artwork/{itemId}/{kind}", h.getArtwork)
		// A person's portrait, read like a title's artwork, at both mount points.
		r.Get("/api/artwork/person/{personId}/profile", h.getPersonProfile)
		r.Get("/api/manage/artwork/person/{personId}/profile", h.getPersonProfile)
		// A collection's poster or backdrop, the same.
		r.Get("/api/artwork/collection/{collectionId}/{kind}", h.getCollectionArtwork)
		r.Get("/api/manage/artwork/collection/{collectionId}/{kind}", h.getCollectionArtwork)
		r.Get("/api/play/{itemId}", h.getPlay)
		r.Get("/api/subtitles/items/{itemId}", h.listSubtitles)
		r.Get("/api/subtitles/{subId}", h.getSubtitle)
	})

	// The worker protocol, for the workers' service account and admins.
	r.Group(func(r chi.Router) {
		r.Use(pol.Require(auth.Worker))
		r.Put("/api/artwork/{itemId}/{kind}", h.putArtwork) // analyzer-extracted keyframe upload

		// Analyzer worker protocol. The batch POST /api/analyze/claim poll endpoint
		// was removed: the pipeline is now Kafka-triggered (pure event-driven), so
		// workers consume item events and fetch detail via GET /api/analyze/items/{id}.
		r.Get("/api/analyze/items/{id}", h.getAnalyzeItem)
		r.Get("/api/analyze/items/{id}/steps", h.getSteps)
		r.Post("/api/analyze/items/{id}/steps/skip", h.skipSteps)
		r.Put("/api/analyze/items/{id}/steps/{step}", h.putStep)
		r.Post("/api/analyze/items/{id}/fail", h.failItem)
		r.Get("/api/analyze/items/{id}/siblings", h.getSiblings)
		r.Post("/api/analyze/series/{id}/reset", h.resetSeries)
		// The rules the transcoder and the packager run with, which the
		// library's compliance check holds the titles against.
		r.Put("/api/analyze/rules/{worker}", h.putRules)

		// Fused analyzer output
		r.Put("/api/segments/items/{itemId}", h.putSegments)
		r.Delete("/api/segments/items/{itemId}", h.deleteSegments)
		// A title's chapters, read from its original, with what the read
		// was (chapters.go): the analyzer writes and reads them, and asks
		// the backfill for the titles that miss theirs.
		r.Put("/api/chapters/items/{itemId}", h.putChapters)
		r.Get("/api/chapters/items/{itemId}", h.getChapters)
		r.Delete("/api/chapters/items/{itemId}", h.deleteChapters)
		r.Post("/api/chapters/claim", h.postChaptersClaim)

		// Packager machine sink
		r.Post("/api/items/{id}/packaging-complete", h.packagingComplete)

		// An extra's worker protocol: its record, its steps' reports, and the
		// packager's sink for its package.
		r.Get("/api/analyze/extras/{id}", h.getAnalyzeExtra)
		r.Put("/api/analyze/extras/{id}/steps/{step}", h.putExtraStep)
		r.Post("/api/extras/{id}/packaging-complete", h.extraPackagingComplete)

		// The settings the workers read (the packager's language whitelist),
		// secrets left out.
		r.Get("/api/settings", h.getSettings)

		// The library's migration: the flip of a staged run, and its
		// reversal; the catalog's side of a run of the neutral names, of one
		// that filled the checksums an adoption left pending, and the rows of
		// a run's subtitles plan.
		r.Post("/api/library/migrations/{run}/adopt", h.adoptRun)
		r.Post("/api/library/migrations/{run}/revert", h.revertRun)
		r.Post("/api/library/migrations/{run}/names", h.namesRun)
		r.Post("/api/library/migrations/{run}/checksums", h.checksumsRun)
		r.Post("/api/library/migrations/{run}/subtitles", h.subtitlesRun)
		// The styled originals and fonts of the packages the titles play,
		// registered from the packages' records.
		r.Post("/api/library/styled", h.registerStyled)
		// The items' projections written now, as the migration's verify
		// needs them.
		r.Post("/api/library/projections", h.refreshProjections)
		// The re-encode queue: titles queued to be encoded again, and what
		// it holds.
		r.Post("/api/library/reencode", h.postReencode)
		r.Get("/api/library/reencode", h.getReencode)

		// A title's picture area (picture.go): the analyzer reads it,
		// reports what it measured, and asks the backfill for the titles
		// to measure.
		r.Get("/api/picture/items/{id}", h.getPictureArea)
		r.Put("/api/picture/items/{id}", h.putPictureArea)
		r.Get("/api/picture/extras/{id}", h.getPictureArea)
		r.Put("/api/picture/extras/{id}", h.putPictureArea)
		r.Post("/api/picture/claim", h.postPictureClaim)

		// The originals' closed captions (captions.go): the analyzer asks
		// the backfill for the originals to read, and reports what it read
		// of each.
		r.Post("/api/captions/claim", h.postCaptionsClaim)
		r.Put("/api/captions/sources/{sourceId}", h.putCaptions)
	})

	// What an admin sets by hand of a title's marks of one kind (segments.go):
	// that there is none, or that the kind is the analyzer's again.
	r.With(pol.Require(auth.Admin)).Put("/api/segments/items/{itemId}/byhand/{kind}", h.putRemovedMark)
	r.With(pol.Require(auth.Admin)).Delete("/api/segments/items/{itemId}/byhand/{kind}", h.deleteByHand)

	// An admin's packaging action, as chino-api's admin route forwards it with
	// the admin's bearer token: what GraphQL's packageItem does.
	r.With(pol.Require(auth.Admin)).Post("/api/items/{id}/package", h.postPackage)
	// An admin's take-in of a title: its original into a version of its own,
	// with no package (the library's v2 layout).
	r.With(pol.Require(auth.Admin)).Post("/api/items/{id}/takein", h.postTakeIn)
	// The compliance report's rows as CSV, every title its filter matches, for
	// admins as GraphQL's libraryCompliance is, beside each GraphQL endpoint
	// the console posts to (/api/manage/query, /query): it reads the file at
	// its endpoint's base.
	r.With(pol.Require(auth.Admin)).Get("/api/manage/compliance.csv", h.getComplianceCSV)
	r.With(pol.Require(auth.Admin)).Get("/compliance.csv", h.getComplianceCSV)
	// The titles as CSV, as GraphQL's titles picks and orders them, beside
	// each endpoint the same way.
	r.With(pol.Require(auth.Admin)).Get("/api/manage/titles.csv", h.getTitlesCSV)
	r.With(pol.Require(auth.Admin)).Get("/titles.csv", h.getTitlesCSV)
	// The missing episodes as CSV, as GraphQL's episodeGaps picks and orders
	// them, beside each endpoint the same way.
	r.With(pol.Require(auth.Admin)).Get("/api/manage/gaps.csv", h.getGapsCSV)
	r.With(pol.Require(auth.Admin)).Get("/gaps.csv", h.getGapsCSV)
	// The files of a scan as CSV, for admins as GraphQL's scanFiles is.
	r.With(pol.Require(auth.Admin)).Get("/api/manage/scans/{id}/files.csv", h.getScanFilesCSV)
	r.With(pol.Require(auth.Admin)).Get("/scans/{id}/files.csv", h.getScanFilesCSV)

	// External-file ingest: register a staged file (item + primary asset) and
	// emit discovered so it flows the pipeline. Neutral machine contract used by
	// importers/addons; the scanner's create path exposed as an API. An addon
	// calls it with its own service account, which carries the addon role.
	r.With(pol.Require(auth.Ingest)).Post("/api/ingest", h.ingest)

	// A file taken in as a title's extra (what GraphQL's addExtra does), for
	// an operator's tool, a deployment's Job or an addon.
	r.With(pol.Require(auth.Ingest)).Post("/api/extras", h.postExtra)

	// The languages every title is to have a subtitle in (attached.go), for
	// any signed-in caller: nothing in them is secret.
	r.With(pol.Require(auth.Viewer)).Get("/api/library/subtitles/languages", h.getSubtitleLanguages)

	// A subtitle attached to a title once its version is in the library,
	// packaged or taken in (the attach seam, attached.go): the title's
	// subtitles and what its original is matched by, an attach, and the
	// removal of one attached.
	r.Group(func(r chi.Router) {
		r.Use(pol.Require(auth.Ingest))
		r.Get("/api/library/items/{itemId}/subtitles", h.getItemSubtitles)
		r.Post("/api/library/items/{itemId}/subtitles", h.attachSubtitle)
		r.Delete("/api/library/items/{itemId}/subtitles/{subtitleId}", h.detachSubtitle)
	})
}
