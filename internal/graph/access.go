package graph

import (
	"context"
	"strings"

	"github.com/zaentrum/katalog-manager/internal/auth"
)

// fieldAccess is who may call each root field of the schema (auth.Access).
//
// The GraphQL API is the catalog console's: katalog-manager is the catalog's
// writer, and viewers read the catalog through katalog-api and its images
// through chino-api's artwork proxy, which reaches this service only on the
// REST artwork routes. So every field is an administrator's: what the catalog
// holds down to its paths on disk and the pipeline's errors, how much it
// holds, the scan jobs, the settings, the deletion log, and every change. The
// other callers are a deployment's Jobs, with the platform's service account,
// and addons, with theirs: the scan Job calls triggerScan; a seed Job that
// brings a title a better file hands it over with replaceSource, and so does
// an addon that grabbed a better file of a title the library holds for an
// admin who asked it. Deleting the old file with it is an admin's or an
// addon's, never the platform's service account's.
//
// A root field missing here is refused to everyone (allow), and
// TestEveryRootFieldHasARule keeps the table and the schema in step.
var fieldAccess = map[string]auth.Access{
	"Query.item":                  auth.Admin,
	"Query.items":                 auth.Admin,
	"Query.titles":                auth.Admin,
	"Query.matchChecks":           auth.Admin,
	"Query.matchCandidates":       auth.Admin,
	"Query.episodeGaps":           auth.Admin,
	"Query.movies":                auth.Admin,
	"Query.series":                auth.Admin,
	"Query.episodes":              auth.Admin,
	"Query.albums":                auth.Admin,
	"Query.searchItems":           auth.Admin,
	"Query.catalogStats":          auth.Admin, // the portal's setup checklist reads it with an admin's token
	"Query.libraryStorage":        auth.Admin,
	"Query.scanJob":               auth.Admin,
	"Query.scanJobs":              auth.Admin,
	"Query.activity":              auth.Admin,
	"Query.settings":              auth.Admin,
	"Query.setting":               auth.Admin,
	"Query.extra":                 auth.Admin,
	"Query.genres":                auth.Admin,
	"Query.people":                auth.Admin,
	"Query.person":                auth.Admin,
	"Query.enrichStatus":          auth.Admin,
	"Query.enrichmentStatusCodes": auth.Admin,
	"Query.deletedItems":          auth.Admin,
	"Query.referenceSync":         auth.Admin,
	"Query.processingOverview":    auth.Admin,
	"Query.retryPolicy":           auth.Admin,
	"Query.pipelineRules":         auth.Admin,
	"Query.libraryCompliance":     auth.Admin,
	"Query.retireRun":             auth.Admin,
	"Query.pictureAreas":          auth.Admin,
	"Query.chapterReads":          auth.Admin,
	"Query.exportOptions":         auth.Admin,
	"Query.captionReads":          auth.Admin,
	"Query.supersededOriginals":   auth.Admin,
	"Query.removalPreview":        auth.Admin,
	"Query.leftovers":             auth.Admin,
	"Query.replaceSourceDone":     auth.Ingest, // whom replaceSource is for (ReplaceSourceDone)
	"Query.libraries":             auth.Admin,
	"Query.library":               auth.Admin,
	"Query.folderChoices":         auth.Admin,
	"Query.libraryCount":          auth.Admin,
	"Query.defaultFolder":         auth.Admin,
	"Query.titlesFingerprint":     auth.Admin,
	"Query.scans":                 auth.Admin,
	"Query.scanFiles":             auth.Admin,
	"Query.collections":           auth.Admin,
	"Query.collection":            auth.Admin,
	"Query.storages":              auth.Admin,
	"Query.storage":               auth.Admin,
	"Query.movePlan":              auth.Admin,
	"Query.storageMoves":          auth.Admin,

	"Mutation.triggerScan":              auth.Worker, // the scan Job's
	"Mutation.scanLibrary":              auth.Admin,
	"Mutation.scanLibraries":            auth.Admin,
	"Mutation.requestExport":            auth.Admin,
	"Mutation.acceptChapterReads":       auth.Admin,
	"Mutation.revertChapterReplacement": auth.Admin,
	"Mutation.enrichOne":                auth.Admin,
	"Mutation.identify":                 auth.Admin,
	"Mutation.describeByHand":           auth.Admin,
	"Mutation.answerMatch":              auth.Admin,
	"Mutation.enrichPending":            auth.Admin,
	"Mutation.refreshPeople":            auth.Admin,
	"Mutation.backfillRatings":          auth.Admin,
	"Mutation.setMinAgeOverride":        auth.Admin,
	"Mutation.setTrackLanguage":         auth.Admin,
	"Mutation.backfillEpisodeBackdrops": auth.Admin,
	"Mutation.backfillSourceProbes":     auth.Admin,
	"Mutation.backfillSourceSizes":      auth.Admin,
	"Mutation.backfillSourceTracks":     auth.Admin,
	"Mutation.retryNotFound":            auth.Admin,
	"Mutation.retryStep":                auth.Admin,
	"Mutation.retryFailed":              auth.Admin,
	"Mutation.retryCaptionScans":        auth.Admin,
	"Mutation.reencodeItem":             auth.Admin,
	"Mutation.replaceSource":            auth.Ingest, // a seed Job's, an addon's; deleteOldFile an admin's or an addon's (ReplaceSource)
	"Mutation.packageItem":              auth.Admin,
	"Mutation.validateItem":             auth.Admin,
	"Mutation.createItem":               auth.Admin,
	"Mutation.updateItem":               auth.Admin,
	"Mutation.updateItemFields":         auth.Admin,
	"Mutation.deleteItem":               auth.Admin,
	"Mutation.removeLeftovers":          auth.Admin,
	"Mutation.setItemGenres":            auth.Admin,
	"Mutation.setItemTags":              auth.Admin,
	"Mutation.createSetting":            auth.Admin,
	"Mutation.updateSetting":            auth.Admin,
	"Mutation.deleteSetting":            auth.Admin,
	"Mutation.setSecretSetting":         auth.Admin,
	"Mutation.clearSecretSetting":       auth.Admin,
	"Mutation.addExtra":                 auth.Admin,
	"Mutation.removeExtra":              auth.Admin,
	"Mutation.packageExtra":             auth.Admin,
	"Mutation.packageExtras":            auth.Admin,
	"Mutation.holdOriginal":             auth.Admin,
	"Mutation.decideSupersededOriginal": auth.Admin,
	"Mutation.clearReencodeQueue":       auth.Admin,
	"Mutation.queueRework":              auth.Admin,
	"Mutation.queueReworkMatching":      auth.Admin,
	"Mutation.refreshCompliance":        auth.Admin,
	"Mutation.retireOriginals":          auth.Admin,
	"Mutation.stopRetireRun":            auth.Admin,
	"Mutation.createLibrary":            auth.Admin,
	"Mutation.updateLibrary":            auth.Admin,
	"Mutation.deleteLibrary":            auth.Admin,
	"Mutation.moveTitles":               auth.Admin,
	"Mutation.addLibraryFolder":         auth.Admin,
	"Mutation.removeLibraryFolder":      auth.Admin,
	"Mutation.addStorage":               auth.Admin,
	"Mutation.updateStorage":            auth.Admin,
	"Mutation.removeStorage":            auth.Admin,
	"Mutation.moveTitle":                auth.Admin,
	"Mutation.endMove":                  auth.Admin,
	"Mutation.takePlace":                auth.Ingest, // whom replaceSource is for: who hands a file over asks where it goes
	"Mutation.createCollection":         auth.Admin,
	"Mutation.updateCollection":         auth.Admin,
	"Mutation.addToCollection":          auth.Admin,
	"Mutation.removeFromCollection":     auth.Admin,
	"Mutation.moveInCollection":         auth.Admin,
	"Mutation.releaseCollection":        auth.Admin,
	"Mutation.deleteCollection":         auth.Admin,
}

// allow returns nil when the caller in ctx may call field ("Query.items",
// "Mutation.deleteItem"), and its refusal otherwise: a FORBIDDEN error that
// names who may. Every root resolver asks it first, before it reads or
// changes anything.
func (r *Resolver) allow(ctx context.Context, field string) error {
	name := field[strings.IndexByte(field, '.')+1:]
	a, ok := fieldAccess[field]
	if !ok {
		return &auth.Forbidden{Operation: name, Requires: "an access rule, and it has none", Role: r.access.AdminRole}
	}
	// An automation is answered the fields its pass's command asks for.
	if p, _ := auth.PrincipalFrom(ctx); p != nil && p.Automation != nil && !p.Automation.Fields[field] {
		return &auth.Forbidden{Operation: name, Requires: "a command that asks for it", Role: r.access.AdminRole}
	}
	return r.access.Check(ctx, a, name)
}
