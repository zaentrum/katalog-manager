package filenames

// Which fields of the answers say where a file lies. A new route, and a new
// field that holds a path, has to be written down here: the tests walk the
// routes, the keys of their answers and the GraphQL schema, and fail otherwise.

// fields are what an answer has of files: the values that are a full path each,
// and the sentences a path may stand in, by where they lie in it; * is each
// element of a list. The sentence of a refusal, error or message, is one on every
// route.
type fields struct{ paths, texts []string }

// graphRoutes are the routes of GraphQL, whose resolvers name their fields
// themselves (graphPaths, graphTexts).
var graphRoutes = map[string]bool{"/query": true, "/graphql": true, "/api/manage/query": true, "/api/manage/graphql": true}

// routes are the routes that answer JSON.
var routes = map[string]fields{
	// a title's record, for the workers
	"GET /api/analyze/items/{id}": {paths: []string{"path", "subtitleFiles.*.path", "library.root", "library.storage.root",
		"library.itemDir", "library.source.recordDir", "library.inboxDir", "library.build.stagingDir", "library.build.versionDir",
		"library.current.dir"}, texts: []string{"library.blocked"}},
	"GET /api/analyze/items/{id}/steps":        {},
	"POST /api/analyze/items/{id}/steps/skip":  {},
	"PUT /api/analyze/items/{id}/steps/{step}": {},
	"POST /api/analyze/items/{id}/fail":        {},
	"GET /api/analyze/items/{id}/siblings":     {paths: []string{"items.*.path"}},
	"POST /api/analyze/series/{id}/reset":      {texts: []string{"message"}},
	"PUT /api/analyze/rules/{worker}":          {},

	// an extra's
	"GET /api/analyze/extras/{id}": {paths: []string{"path", "library.storage.root", "library.itemDir", "library.inboxDir",
		"library.stagingDir", "library.extraDir"}},
	"PUT /api/analyze/extras/{id}/steps/{step}": {},
	"POST /api/extras/{id}/packaging-complete":  {},

	"POST /api/items/{id}/packaging-complete":           {},
	"PUT /api/artwork/{itemId}/{kind}":                  {},
	"PUT /api/segments/items/{itemId}":                  {},
	"DELETE /api/segments/items/{itemId}":               {},
	"PUT /api/segments/items/{itemId}/byhand/{kind}":    {},
	"DELETE /api/segments/items/{itemId}/byhand/{kind}": {},

	"PUT /api/chapters/items/{itemId}":    chaptersRead,
	"GET /api/chapters/items/{itemId}":    chaptersRead,
	"DELETE /api/chapters/items/{itemId}": {},
	"POST /api/chapters/claim":            {paths: []string{"items.*.path"}},

	"GET /api/picture/items/{id}":  pictureArea,
	"PUT /api/picture/items/{id}":  pictureArea,
	"GET /api/picture/extras/{id}": pictureArea,
	"PUT /api/picture/extras/{id}": pictureArea,
	"POST /api/picture/claim":      {paths: []string{"items.*.path"}},

	"POST /api/captions/claim":             {paths: []string{"items.*.path"}},
	"PUT /api/captions/sources/{sourceId}": {texts: []string{"original.reason"}},

	"GET /api/settings":                                         {},
	"POST /api/library/migrations/{run}/adopt":                  migration,
	"POST /api/library/migrations/{run}/revert":                 migration,
	"POST /api/library/migrations/{run}/names":                  migration,
	"POST /api/library/migrations/{run}/checksums":              migration,
	"POST /api/library/migrations/{run}/subtitles":              migration,
	"POST /api/library/styled":                                  migration,
	"POST /api/library/projections":                             migration,
	"POST /api/library/reencode":                                {texts: []string{"skipped.*.reason"}},
	"GET /api/library/reencode":                                 {},
	"POST /api/items/{id}/package":                              {texts: []string{"message"}},
	"POST /api/items/{id}/takein":                               {texts: []string{"message"}},
	"POST /api/ingest":                                          {},
	"POST /api/extras":                                          {},
	"GET /api/library/subtitles/languages":                      {},
	"GET /api/library/items/{itemId}/subtitles":                 {texts: []string{"reason", "embeddedNote", "originalNote"}},
	"POST /api/library/items/{itemId}/subtitles":                {},
	"DELETE /api/library/items/{itemId}/subtitles/{subtitleId}": {},
	"GET /api/subtitles/items/{itemId}":                         {},
}

var (
	pictureArea  = fields{paths: []string{"path"}, texts: []string{"reason"}}
	chaptersRead = fields{paths: []string{"read.path"}, texts: []string{"read.reason", "read.recordNote"}}
	// what a run of the library's migration did. A row of its plan is named by the
	// path in the library, and one that lies outside by the whole path.
	migration = fields{texts: []string{"stopped", "units.*.reason", "items.*.reason", "skipped.*.path", "skipped.*.reason"}}
)

// graphPaths are the GraphQL fields that say where a file lies: the full path
// (Path), or, marked within, the path within its storage, and the whole one for a
// file on none (Within).
var graphPaths = map[string]bool{
	"PlaybackAsset.path": true, "SubtitleAsset.path": true, "ItemTrailerLink.localPath": true, "ItemDiagnostics.sourcePath": true,
	"ScanNote.path": true, "Extra.sourcePath": true, "Extra.recordPath": true, "Extra.packagePath": true,
	"ItemLibrary.dir": true, "LibraryVersion.dir": true, "LibrarySource.arrivalPath": true, "SidecarFile.path": true,
	"PictureArea.path": true, "ReplaceSourceResult.oldPath": true, "ReplaceSourceResult.path": true,
	"ValidateResult.sourcePath": true, "ValidateResult.packagePath": true, "StoragePlace.folder": true,
	"Leftover.path": true, "LeftoverPage.unread": true, "LeftoverRemoval.unread": true,

	"PlaybackAsset.storagePath": within, "Leftover.storagePath": within, "ItemDiagnostics.sourceStoragePath": within,
	"ValidateResult.sourceStoragePath": within, "ValidateResult.packageStoragePath": within,
	"LeftoverPage.unreadFolders": within, "LeftoverRemoval.unreadFolders": within,
}

const within = false

// graphTexts are the GraphQL fields that are a text the service or a tool wrote
// with full paths in it. Every other sentence has the storage and the path in it
// already, for everybody (config.InText).
var graphTexts = map[string]bool{
	"ItemDiagnostics.ffprobeData": true, "ItemDiagnostics.folderListing": true, "ItemDiagnostics.notes": true,
	"ScanNote.reason": true, "ReplaceSourceResult.message": true, "PictureArea.reason": true, "LibraryEvent.reason": true,
	"ItemProcessingStep.details": true, "RetireItem.reason": true,
}
