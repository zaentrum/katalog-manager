package graph

import (
	"context"
	"path/filepath"
	"sort"

	graphql "github.com/graph-gophers/graphql-go"
	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/filenames"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/store"
)

func i32fromI64(v *int64) *int32 {
	if v == nil {
		return nil
	}
	n := int32(*v)
	return &n
}

// ---- PlaybackAsset ----

type playbackAssetResolver struct {
	m   *model.PlaybackAsset
	s   *store.Store
	cfg config.Config
	// files is what the title's files hold, nil in a list
	files *titleFiles
}

func (r *playbackAssetResolver) Storage() *string {
	on, _ := onStorage(r.cfg, r.where())
	return on
}

func (r *playbackAssetResolver) StoragePath(ctx context.Context) (string, error) {
	_, within := onStorage(r.cfg, r.where())
	return filenames.Within(ctx, "PlaybackAsset.storagePath", r.where(), within)
}

func (r *playbackAssetResolver) Path(ctx context.Context) (string, error) {
	return filenames.Path(ctx, "PlaybackAsset.path", r.m.Path)
}

// where is what storage and storagePath name: the file, and of a package its
// folder, as path names the record in it.
func (r *playbackAssetResolver) where() string {
	if kindOf(r.m) == "packaged" && filepath.Base(r.m.Path) == library.PackageFile {
		return filepath.Dir(r.m.Path)
	}
	return r.m.Path
}

func (r *playbackAssetResolver) ID() graphql.ID             { return gid(r.m.ID) }
func (r *playbackAssetResolver) ItemID() graphql.ID         { return gid(r.m.ItemID) }
func (r *playbackAssetResolver) Codec() *string             { return r.m.Codec }
func (r *playbackAssetResolver) Resolution() *string        { return r.m.Resolution }
func (r *playbackAssetResolver) BitrateKbps() *int32        { return r.m.BitrateKbps }
func (r *playbackAssetResolver) SizeBytes() *float64        { return i64ptrToFloat(r.m.SizeBytes) }
func (r *playbackAssetResolver) Hash() *string              { return r.m.Hash }
func (r *playbackAssetResolver) IsPrimary() *bool           { return r.m.IsPrimary }
func (r *playbackAssetResolver) Kind() *string              { return r.m.Kind }
func (r *playbackAssetResolver) AudioCodec() *string        { return r.m.AudioCodec }
func (r *playbackAssetResolver) AudioLanguage() *string     { return r.m.AudioLanguage }
func (r *playbackAssetResolver) AudioChannels() *int32      { return r.m.AudioChannels }
func (r *playbackAssetResolver) AudioBitrateKbps() *int32   { return r.m.AudioBitrateKbps }
func (r *playbackAssetResolver) AudioTrackCount() *int32    { return r.m.AudioTrackCount }
func (r *playbackAssetResolver) SubtitleTrackCount() *int32 { return r.m.SubtitleTrackCount }
func (r *playbackAssetResolver) DurationMs() *float64       { return i64ptrToFloat(r.m.DurationMs) }
func (r *playbackAssetResolver) SizeMB() *float64           { return i64ptrToFloat(r.m.SizeMB) }

// ---- SubtitleAsset ----

type subtitleAssetResolver struct{ m *model.SubtitleAsset }

func (r *subtitleAssetResolver) Path(ctx context.Context) (string, error) {
	return filenames.Path(ctx, "SubtitleAsset.path", r.m.Path)
}

func (r *subtitleAssetResolver) ID() graphql.ID     { return gid(r.m.ID) }
func (r *subtitleAssetResolver) ItemID() graphql.ID { return gid(r.m.ItemID) }
func (r *subtitleAssetResolver) Format() *string    { return r.m.Format }
func (r *subtitleAssetResolver) Lang() *string      { return r.m.Lang }
func (r *subtitleAssetResolver) Label() *string     { return r.m.Label }
func (r *subtitleAssetResolver) IsDefault() *bool   { return r.m.IsDefault }
func (r *subtitleAssetResolver) IsForced() bool     { return r.m.IsForced }

// ---- MediaSegment ----

type mediaSegmentResolver struct{ m *model.MediaSegment }

func (r *mediaSegmentResolver) ID() graphql.ID       { return gid(r.m.ID) }
func (r *mediaSegmentResolver) ItemID() graphql.ID   { return gid(r.m.ItemID) }
func (r *mediaSegmentResolver) Kind() string         { return r.m.Kind }
func (r *mediaSegmentResolver) StartMs() float64     { return i64ToFloat(r.m.StartMs) }
func (r *mediaSegmentResolver) EndMs() float64       { return i64ToFloat(r.m.EndMs) }
func (r *mediaSegmentResolver) Source() string       { return r.m.Source }
func (r *mediaSegmentResolver) Confidence() *float64 { return r.m.Confidence }
func (r *mediaSegmentResolver) Label() *string       { return r.m.Label }

// ---- ItemChapter ----

type itemChapterResolver struct{ m *model.ItemChapter }

func (r *itemChapterResolver) ID() graphql.ID     { return gid(r.m.ID) }
func (r *itemChapterResolver) ItemID() graphql.ID { return gid(r.m.ItemID) }
func (r *itemChapterResolver) StartMs() float64   { return i64ToFloat(r.m.StartMs) }
func (r *itemChapterResolver) EndMs() float64     { return i64ToFloat(r.m.EndMs) }
func (r *itemChapterResolver) Title() *string     { return r.m.Title }
func (r *itemChapterResolver) Ordinal() *int32    { return r.m.Ordinal }

// ---- ItemProcessingStep ----

type processingStepResolver struct {
	m   *model.ItemProcessingStep
	cfg config.Config
}

func (r *processingStepResolver) ID() graphql.ID            { return gid(r.m.ID) }
func (r *processingStepResolver) ItemID() graphql.ID        { return gid(r.m.ItemID) }
func (r *processingStepResolver) Step() string              { return r.m.Step }
func (r *processingStepResolver) Status() string            { return r.m.Status }
func (r *processingStepResolver) StartedAt() *graphql.Time  { return gtime(r.m.StartedAt) }
func (r *processingStepResolver) FinishedAt() *graphql.Time { return gtime(r.m.FinishedAt) }
func (r *processingStepResolver) Attempts() *int32          { return r.m.Attempts }
func (r *processingStepResolver) Error() *string            { return sentenceOf(r.cfg, r.m.Error) }
func (r *processingStepResolver) Details(ctx context.Context) *string {
	return filenames.TextOf(ctx, "ItemProcessingStep.details", r.m.Details)
}
func (r *processingStepResolver) StatusCriticality() *int32 { return r.m.StatusCriticality }
func (r *processingStepResolver) Failures() int32           { return r.m.Failures }
func (r *processingStepResolver) LastError() *string        { return sentenceOf(r.cfg, r.m.LastError) }
func (r *processingStepResolver) NextRetryAt() *graphql.Time {
	return gtime(r.m.NextRetryAt)
}
func (r *processingStepResolver) DispatchedAt() *graphql.Time {
	return gtime(r.m.DispatchedAt)
}
func (r *processingStepResolver) UpdatedAt() *graphql.Time { return gtime(r.m.ModifiedAt) }

// ---- ItemOverallStatus ----

type overallStatusResolver struct{ m *model.ItemOverallStatus }

func (r *overallStatusResolver) ItemID() graphql.ID      { return gid(r.m.ItemID) }
func (r *overallStatusResolver) OverallStatus() *string  { return r.m.OverallStatus }
func (r *overallStatusResolver) DoneCount() *int32       { return i32fromI64(r.m.DoneCount) }
func (r *overallStatusResolver) PendingCount() *int32    { return i32fromI64(r.m.PendingCount) }
func (r *overallStatusResolver) FailedCount() *int32     { return i32fromI64(r.m.FailedCount) }
func (r *overallStatusResolver) InProgressCount() *int32 { return i32fromI64(r.m.InProgressCount) }
func (r *overallStatusResolver) NotApplicableCount() *int32 {
	return i32fromI64(r.m.NotApplicableCount)
}
func (r *overallStatusResolver) TotalSteps() *int32 { return i32fromI64(r.m.TotalSteps) }
func (r *overallStatusResolver) LastStepFinishedAt() *graphql.Time {
	return gtime(r.m.LastStepFinishedAt)
}

// ---- Genre / Person / ItemPerson ----

type genreResolver struct{ m *model.Genre }

func (r *genreResolver) ID() graphql.ID { return gid(r.m.ID) }
func (r *genreResolver) Name() string   { return r.m.Name }

type personResolver struct {
	m   *model.Person
	s   *store.Store
	lib library.Paths
}

func (r *personResolver) ID() graphql.ID              { return gid(r.m.ID) }
func (r *personResolver) Name() string                { return r.m.Name }
func (r *personResolver) SortName() *string           { return r.m.SortName }
func (r *personResolver) AlsoKnownAs() []string       { return nonNil(r.m.AlsoKnownAs) }
func (r *personResolver) BirthDate() *string          { return r.m.BirthDate }
func (r *personResolver) DeathDate() *string          { return r.m.DeathDate }
func (r *personResolver) BirthPlace() *string         { return r.m.BirthPlace }
func (r *personResolver) TmdbPersonID() *string       { return r.m.TmdbPersonID }
func (r *personResolver) ImdbID() *string             { return r.m.ImdbID }
func (r *personResolver) KnownForDepartment() *string { return r.m.KnownForDepartment }
func (r *personResolver) MetadataLocked() bool        { return r.m.MetadataLocked }
func (r *personResolver) LockedFields() []string      { return nonNil(r.m.LockedFields) }
func (r *personResolver) TmdbFetchedAt() *graphql.Time {
	return gtime(r.m.TmdbFetchedAt)
}
func (r *personResolver) TmdbChangedAt() *string    { return r.m.TmdbChangedAt }
func (r *personResolver) CreatedAt() *graphql.Time  { return gtime(r.m.CreatedAt) }
func (r *personResolver) ModifiedAt() *graphql.Time { return gtime(r.m.ModifiedAt) }

func (r *personResolver) Biography() []*localizedTextResolver {
	out := []*localizedTextResolver{}
	for _, lang := range sortedKeys(r.m.Biography) {
		out = append(out, &localizedTextResolver{language: lang, text: r.m.Biography[lang]})
	}
	return out
}

func (r *personResolver) FieldOrigins() []*fieldOriginResolver {
	out := []*fieldOriginResolver{}
	for _, f := range sortedKeys(r.m.FieldOrigins) {
		out = append(out, &fieldOriginResolver{field: f, origin: r.m.FieldOrigins[f]})
	}
	return out
}

// Credits reads the person's credits with their titles, in one query; the
// titles are one page of sizes (itemSizes).
func (r *personResolver) Credits(ctx context.Context) ([]*personCreditResolver, error) {
	cs, err := r.s.CreditsByPerson(ctx, r.m.ID)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(cs))
	for _, c := range cs {
		ids = append(ids, c.Item.ID)
	}
	page := pageOf(r.s, ids...)
	out := make([]*personCreditResolver, 0, len(cs))
	for _, c := range cs {
		out = append(out, &personCreditResolver{m: c, s: r.s, lib: r.lib, sizes: page})
	}
	return out, nil
}

// personCreditResolver is a person's credit; its title comes with its parent,
// read with the credit, and reads its sizes with the person's other titles.
type personCreditResolver struct {
	m     *model.PersonCredit
	s     *store.Store
	lib   library.Paths
	sizes *itemSizes
}

func (r *personCreditResolver) ID() graphql.ID       { return gid(r.m.ID) }
func (r *personCreditResolver) Role() string         { return r.m.Role }
func (r *personCreditResolver) Job() *string         { return r.m.Job }
func (r *personCreditResolver) Character() *string   { return r.m.Character }
func (r *personCreditResolver) Order() *int32        { return r.m.Order }
func (r *personCreditResolver) EpisodeCount() *int32 { return r.m.EpisodeCount }
func (r *personCreditResolver) Item() *itemResolver {
	return &itemResolver{m: &r.m.Item, s: r.s, lib: r.lib, parent: r.m.Parent, parentRead: true, sizes: r.sizes}
}

type localizedTextResolver struct{ language, text string }

func (r *localizedTextResolver) Language() string { return r.language }
func (r *localizedTextResolver) Text() string     { return r.text }

type fieldOriginResolver struct{ field, origin string }

func (r *fieldOriginResolver) Field() string  { return r.field }
func (r *fieldOriginResolver) Origin() string { return r.origin }

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

type itemPersonResolver struct {
	m      *model.ItemPerson
	person *model.Person
	s      *store.Store
	lib    library.Paths
}

func (r *itemPersonResolver) ID() graphql.ID       { return gid(r.m.ID) }
func (r *itemPersonResolver) Role() string         { return r.m.Role }
func (r *itemPersonResolver) Job() *string         { return r.m.Job }
func (r *itemPersonResolver) Character() *string   { return r.m.Character }
func (r *itemPersonResolver) Order() *int32        { return r.m.Order }
func (r *itemPersonResolver) EpisodeCount() *int32 { return r.m.EpisodeCount }
func (r *itemPersonResolver) Person() *personResolver {
	if r.person == nil {
		return &personResolver{m: &model.Person{ID: r.m.PersonID}, s: r.s, lib: r.lib}
	}
	return &personResolver{m: r.person, s: r.s, lib: r.lib}
}

// ---- ItemArtwork / ItemExternalId ----

type artworkResolver struct{ m *model.ItemArtwork }

func (r *artworkResolver) ID() graphql.ID     { return gid(r.m.ID) }
func (r *artworkResolver) ItemID() graphql.ID { return gid(r.m.ItemID) }
func (r *artworkResolver) Kind() string       { return r.m.Kind }
func (r *artworkResolver) URL() string        { return r.m.URL }

type externalIDResolver struct{ m *model.ItemExternalID }

func (r *externalIDResolver) ID() graphql.ID     { return gid(r.m.ID) }
func (r *externalIDResolver) ItemID() graphql.ID { return gid(r.m.ItemID) }
func (r *externalIDResolver) Source() string     { return r.m.Source }
func (r *externalIDResolver) ExternalID() string { return r.m.ExternalID }

// ---- ItemTrailerLink ----

type trailerLinkResolver struct{ m *model.ItemTrailerLink }

func (r *trailerLinkResolver) ID() graphql.ID              { return gid(r.m.ID) }
func (r *trailerLinkResolver) ItemID() graphql.ID          { return gid(r.m.ItemID) }
func (r *trailerLinkResolver) Source() string              { return r.m.Source }
func (r *trailerLinkResolver) Site() *string               { return r.m.Site }
func (r *trailerLinkResolver) ExternalID() *string         { return r.m.ExternalID }
func (r *trailerLinkResolver) URL() string                 { return r.m.URL }
func (r *trailerLinkResolver) Title() *string              { return r.m.Title }
func (r *trailerLinkResolver) DurationSec() *int32         { return r.m.DurationSec }
func (r *trailerLinkResolver) PublishedAt() *graphql.Time  { return gtime(r.m.PublishedAt) }
func (r *trailerLinkResolver) DownloadedAt() *graphql.Time { return gtime(r.m.DownloadedAt) }
func (r *trailerLinkResolver) LocalPath(ctx context.Context) (*string, error) {
	return filenames.PathOf(ctx, "ItemTrailerLink.localPath", r.m.LocalPath)
}

// ---- ItemDiagnostics ----

type diagnosticsResolver struct {
	m   *model.ItemDiagnostics
	cfg config.Config
}

func (r *diagnosticsResolver) SourceStorage() *string {
	on, _ := onStorageOf(r.cfg, r.m.SourcePath)
	return on
}

func (r *diagnosticsResolver) SourceStoragePath(ctx context.Context) (*string, error) {
	return withinStorage(ctx, r.cfg, "ItemDiagnostics.sourceStoragePath", r.m.SourcePath)
}

func (r *diagnosticsResolver) SourcePath(ctx context.Context) (*string, error) {
	return filenames.PathOf(ctx, "ItemDiagnostics.sourcePath", r.m.SourcePath)
}

func (r *diagnosticsResolver) FfprobeData(ctx context.Context) *string {
	return filenames.TextOf(ctx, "ItemDiagnostics.ffprobeData", r.m.FfprobeData)
}

func (r *diagnosticsResolver) FolderListing(ctx context.Context) *string {
	return filenames.TextOf(ctx, "ItemDiagnostics.folderListing", r.m.FolderListing)
}

func (r *diagnosticsResolver) Notes(ctx context.Context) *string {
	return filenames.TextOf(ctx, "ItemDiagnostics.notes", r.m.Notes)
}

func (r *diagnosticsResolver) ID() graphql.ID             { return gid(r.m.ID) }
func (r *diagnosticsResolver) ItemID() graphql.ID         { return gid(r.m.ItemID) }
func (r *diagnosticsResolver) GeneratedAt() *graphql.Time { return gtime(r.m.GeneratedAt) }
func (r *diagnosticsResolver) SourceSize() *float64       { return i64ptrToFloat(r.m.SourceSize) }
func (r *diagnosticsResolver) SourceMtime() *graphql.Time { return gtime(r.m.SourceMtime) }

// ---- ScanJob ----

type scanJobResolver struct {
	cfg    config.Config
	m      *model.ScanJob
	s      *store.Store
	access auth.Policy
}

func (r *scanJobResolver) ID() graphql.ID            { return gid(r.m.ID) }
func (r *scanJobResolver) Source() string            { return r.m.Source }
func (r *scanJobResolver) Status() string            { return r.m.Status }
func (r *scanJobResolver) StartedAt() *graphql.Time  { return gtime(r.m.StartedAt) }
func (r *scanJobResolver) FinishedAt() *graphql.Time { return gtime(r.m.FinishedAt) }
func (r *scanJobResolver) ErrorMessage() *string     { return sentenceOf(r.cfg, r.m.ErrorMessage) }
func (r *scanJobResolver) FilesSeen() *int32         { return r.m.FilesSeen }
func (r *scanJobResolver) ItemsInserted() *int32     { return r.m.ItemsInserted }
func (r *scanJobResolver) ItemsUpdated() *int32      { return r.m.ItemsUpdated }

// Report is what the scan passed over and left alone.
func (r *scanJobResolver) Report() []*scanNoteResolver {
	out := make([]*scanNoteResolver, 0, len(r.m.Report))
	for i := range r.m.Report {
		out = append(out, &scanNoteResolver{m: r.m.Report[i]})
	}
	return out
}

type scanNoteResolver struct{ m model.ScanNote }

func (r *scanNoteResolver) Kind() string        { return r.m.Kind }
func (r *scanNoteResolver) ItemID() *graphql.ID { return gidptr(r.m.ItemID) }

func (r *scanNoteResolver) Path(ctx context.Context) (string, error) {
	return filenames.Path(ctx, "ScanNote.path", r.m.Path)
}

func (r *scanNoteResolver) Reason(ctx context.Context) string {
	return filenames.Text(ctx, "ScanNote.reason", r.m.Reason)
}

// ---- ActivityEvent ----

type activityEventResolver struct {
	m   *store.ActivityRow
	cfg config.Config
}

func (r *activityEventResolver) ID() graphql.ID            { return gid(r.m.ID) }
func (r *activityEventResolver) ItemID() graphql.ID        { return gid(r.m.ItemID) }
func (r *activityEventResolver) ItemTitle() string         { return r.m.ItemTitle }
func (r *activityEventResolver) ItemType() string          { return r.m.ItemType }
func (r *activityEventResolver) Step() string              { return r.m.Step }
func (r *activityEventResolver) Status() string            { return r.m.Status }
func (r *activityEventResolver) Attempts() *int32          { return r.m.Attempts }
func (r *activityEventResolver) Error() *string            { return sentenceOf(r.cfg, r.m.Error) }
func (r *activityEventResolver) StartedAt() *graphql.Time  { return gtime(r.m.StartedAt) }
func (r *activityEventResolver) FinishedAt() *graphql.Time { return gtime(r.m.FinishedAt) }
func (r *activityEventResolver) UpdatedAt() *graphql.Time  { return gtime(r.m.UpdatedAt) }

// ---- CatalogStats ----

type catalogStatsResolver struct{ m store.CatalogCounts }

func (r *catalogStatsResolver) Movies() int32   { return r.m.Movies }
func (r *catalogStatsResolver) Series() int32   { return r.m.Series }
func (r *catalogStatsResolver) Episodes() int32 { return r.m.Episodes }
func (r *catalogStatsResolver) People() int32   { return r.m.People }

// ---- DeletedItem ----

type deletedItemResolver struct{ m *model.DeletedItem }

func (r *deletedItemResolver) ID() graphql.ID          { return gid(r.m.ID) }
func (r *deletedItemResolver) Type() string            { return r.m.Type }
func (r *deletedItemResolver) Title() string           { return r.m.Title }
func (r *deletedItemResolver) DeletedAt() graphql.Time { return graphql.Time{Time: r.m.DeletedAt} }
func (r *deletedItemResolver) DeletedBy() string       { return r.m.DeletedBy }
func (r *deletedItemResolver) Reason() *string         { return r.m.Reason }

// ---- ReferenceSync ----

type referenceSyncResolver struct{ m *model.ReferenceSync }

func (r *referenceSyncResolver) Kind() string             { return r.m.Kind }
func (r *referenceSyncResolver) Cursor() string           { return r.m.Cursor }
func (r *referenceSyncResolver) LastRunAt() *graphql.Time { return gtime(r.m.LastRunAt) }
func (r *referenceSyncResolver) LastRunChanges() *int32   { return r.m.LastRunChanges }
func (r *referenceSyncResolver) LastRunMatched() *int32   { return r.m.LastRunMatched }
func (r *referenceSyncResolver) LastRunRefreshed() *int32 { return r.m.LastRunRefreshed }
func (r *referenceSyncResolver) LastRunSkipped() *int32   { return r.m.LastRunSkipped }
func (r *referenceSyncResolver) LastRunFailed() *int32    { return r.m.LastRunFailed }
func (r *referenceSyncResolver) LastRunError() *string    { return r.m.LastRunError }

// ---- EnrichmentStatusCode ----

type enrichmentStatusCodeResolver struct{ m *model.EnrichmentStatusCode }

func (r *enrichmentStatusCodeResolver) Code() string  { return r.m.Code }
func (r *enrichmentStatusCodeResolver) Name() *string { return r.m.Name }
