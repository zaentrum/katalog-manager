// Package migrations carries the catalog's SQL migrations. They apply on top of
// the base schema in the order of their numbers, and each is idempotent, so a
// migration that has already run can run again unchanged.
//
// Not every deployment runs this directory, so the service embeds the
// migrations it cannot work without and applies each one at startup when its
// objects are missing (see store.EnsureDeletionLog, store.EnsurePeople,
// store.EnsureItemLockedFields, store.EnsureCreditDetails,
// store.EnsureStepRetries, store.EnsureScanJobRunner, store.EnsureItemRatings,
// store.EnsureTrackLanguages, store.EnsureSubtitleForced,
// store.EnsureItemExtras, store.EnsureLibrary, which applies 040, 041 and
// 042, store.EnsureReencodeQueue, store.EnsureTakeIn,
// store.EnsureMultiEpisodeFiles, store.EnsureSeriesScanTitle,
// store.EnsureIdentityIndexes, store.EnsureAttachedSubtitles,
// store.EnsureLibraryWriteThrough, which applies 050 after 041,
// store.EnsureCompliance, store.EnsureRetireRuns, store.EnsureStyledSubtitles,
// store.EnsurePictureAreas, store.EnsureChapterReads,
// store.EnsureSupersededSources, store.EnsureSupersededDecisions,
// store.EnsureSourceCaptions, store.EnsureCaptionsWaiting, which applies
// 059 after 058, store.EnsureCaptionsSpan, which applies 060 after 058,
// store.EnsureLibraries, which applies 061, then 062, then 063,
// store.EnsureSourceFolders, store.EnsureLibraryScans,
// store.EnsureLibraryWatches, store.EnsureCollections,
// store.EnsureSidecarFiles, store.EnsureHandedOver,
// store.EnsureSupersededHoldCheck, store.EnsureCaptionScans, which applies 075
// after 060, store.EnsureTitleFields, which applies 076 after 071,
// store.EnsureRemovedExtras, store.EnsureHeldPackages,
// store.EnsureExportTickets, store.EnsureCommandKeys,
// store.EnsureHoldOwners, store.EnsureEpisodeLists,
// store.EnsureStorageMoves, store.EnsureRemovedMarks,
// store.EnsureFinishedTo, which applies 087 after 080 and 085,
// store.EnsureMatchChecks, which applies 090 after 040, 071, 073 and 076,
// store.EnsureStepFacts, which applies 088 after 043,
// store.EnsureOtherFacts, which applies 089 after 088,
// store.EnsureFailedChecks, which applies 091 after 089,
// store.EnsureMatchWhole, which applies 092 after 040 and 090,
// store.EnsureDescribed, which applies 093 after 092,
// store.EnsureMatchAnswers, which applies 094 after 040 and 093; without
// any of the last six the service does not start; and
// store.EnsureWrongCounts, which applies 095 after 094).
// It applies 035, which drops what is left of a retired integration, at every
// start when any of that is there (store.DropRetiredJobTables), and 049, the
// catalog search, in the background after startup, one statement at a time:
// its indexes are built CONCURRENTLY, which no transaction may hold
// (store.EnsureCatalogSearch). 067, the indexes of the list of titles, is
// built in the background the same way (store.EnsureTitleIndexes).
package migrations

import _ "embed"

// DeletedItems is 029_deleted_items.sql: the deletion log that every item
// delete writes to inside its own transaction.
//
//go:embed 029_deleted_items.sql
var DeletedItems string

// People is 030_people.sql: a person's TMDB identity and details, their
// images, and the cursors of TMDB's change lists.
//
//go:embed 030_people.sql
var People string

// ItemLockedFields is 031_item_locked_fields.sql: the fields of a title, such
// as its credits, that automation leaves alone.
//
//go:embed 031_item_locked_fields.sql
var ItemLockedFields string

// CreditDetails is 032_credit_details.sql: what a credit says besides its
// role, its job, character, order and episodes.
//
//go:embed 032_credit_details.sql
var CreditDetails string

// StepRetries is 033_step_retries.sql: what the service keeps to retry a
// processing step, its failures in a row, last error and next retry.
//
//go:embed 033_step_retries.sql
var StepRetries string

// ScanJobRunner is 034_scan_job_runner.sql: the process that runs a scan job,
// and its scanner's last word.
//
//go:embed 034_scan_job_runner.sql
var ScanJobRunner string

// RetiredJobTables is 035_retired_job_tables.sql: it drops the job tables of
// an integration the core no longer carries, each only while it is empty.
//
//go:embed 035_retired_job_tables.sql
var RetiredJobTables string

// ItemRatings is 036_item_ratings.sql: a title's certification, its country
// and the minimum age it means, an admin's override, and when TMDB was read.
//
//go:embed 036_item_ratings.sql
var ItemRatings string

// TrackLanguages is 037_track_languages.sql: a title's source tracks as the
// packager read them, and an admin's language of a track.
//
//go:embed 037_track_languages.sql
var TrackLanguages string

// SubtitleForced is 038_subtitle_forced.sql: whether a subtitle is forced.
//
//go:embed 038_subtitle_forced.sql
var SubtitleForced string

// ItemExtras is 039_item_extras.sql: a title's extras, its trailers and other
// bonus material, each packaged on its own.
//
//go:embed 039_item_extras.sql
var ItemExtras string

// LibraryV2 is 040_library_v2.sql: what the catalog keeps of the library
// record's paths, a title's originals and its versions.
//
//go:embed 040_library_v2.sql
var LibraryV2 string

// LibraryProjection is 041_library_projection.sql: the triggers that mark an
// item or a person whose projection changed.
//
//go:embed 041_library_projection.sql
var LibraryProjection string

// PlaybackItemIndex is 042_playback_item_index.sql: a title's playback
// assets found by the title.
//
//go:embed 042_playback_item_index.sql
var PlaybackItemIndex string

// ReencodeQueue is 043_reencode_queue.sql: the titles queued to be encoded
// again, which the sweep sends at the pace the settings allow.
//
//go:embed 043_reencode_queue.sql
var ReencodeQueue string

// TakeIn is 044_library_takein.sql: a version may be taken, its folder
// holding its original and no package.
//
//go:embed 044_library_takein.sql
var TakeIn string

// MultiEpisodeFiles is 045_multi_episode_files.sql: an episode another
// episode's file covers names that episode, and a scan job says what the scan
// passed over.
//
//go:embed 045_multi_episode_files.sql
var MultiEpisodeFiles string

// SeriesScanTitle is 046_series_scan_title.sql: a series keeps the name the
// scanner made it under, and is found by it after enrichment renamed it.
//
//go:embed 046_series_scan_title.sql
var SeriesScanTitle string

// IdentityIndexes is 047_identity_indexes.sql: a title found by its
// identity, and an item's ids and its children found by the item.
//
//go:embed 047_identity_indexes.sql
var IdentityIndexes string

// AttachedSubtitles is 048_attached_subtitles.sql: a subtitle attached to a
// title after its package completed, how it was made, the version it follows
// and who attached it.
//
//go:embed 048_attached_subtitles.sql
var AttachedSubtitles string

// CatalogSearch is 049_catalog_search.sql: the functions that normalize a
// title, a name or a plot for katalog-api's ranked search, and the indexes it
// reads them by, each built CONCURRENTLY on its own.
//
//go:embed 049_catalog_search.sql
var CatalogSearch string

// LibraryWriteThrough is 050_library_write_through.sql: the triggers that
// mark an item, or a person, for what else its projection shows: its marks,
// an extra inserted or deleted, a genre's name, a person's columns.
//
//go:embed 050_library_write_through.sql
var LibraryWriteThrough string

// Compliance is 051_library_compliance.sql: the rules the transcoder and the
// packager report they run with, and what the library's compliance check
// found of each title against them.
//
//go:embed 051_library_compliance.sql
var Compliance string

// RetireRuns is 052_retire_runs.sql: an admin's lists of titles whose
// originals are retired (retireOriginals), and how each title fared.
//
//go:embed 052_retire_runs.sql
var RetireRuns string

// StyledSubtitles is 053_styled_subtitles.sql: a subtitle's styled original
// (its script beside its WebVTT copy), and the fonts a title's package carries.
//
//go:embed 053_styled_subtitles.sql
var StyledSubtitles string

// PictureAreas is 054_picture_areas.sql: the part of each title's frame its
// picture fills, as the analyzer measured it, and the view of those of what
// each title plays now.
//
//go:embed 054_picture_areas.sql
var PictureAreas string

// ChapterReads is 055_chapter_reads.sql: what reading each title's chapters
// from its original found, and the view of the titles whose original is
// still needed for them.
//
//go:embed 055_chapter_reads.sql
var ChapterReads string

// SupersededSources is 056_superseded_sources.sql: an original another file
// took the place of as its title's (superseded), kept where it lies until the
// retire job retires it, the source that took its place, and the key a
// replace was asked with.
//
//go:embed 056_superseded_sources.sql
var SupersededSources string

// SupersededDecisions is 057_superseded_decisions.sql: what holds an original
// another file took the place of for an admin — what deleting it gives up
// against its title's master beyond library.superseded.accept — and what an
// admin decides of it (accept or keep).
//
//go:embed 057_superseded_decisions.sql
var SupersededDecisions string

// SupersededHoldCheck is 074_superseded_hold_check.sql: which deletion check
// held a superseded original.
//
//go:embed 074_superseded_hold_check.sql
var SupersededHoldCheck string

// SourceCaptions is 058_source_captions.sql: what a probe that decoded an
// original's first frames found of its closed captions.
//
//go:embed 058_source_captions.sql
var SourceCaptions string

// CaptionsWaiting is 059_captions_retire_waiting.sql: which originals a
// retirement waits on for their closed captions alone.
//
//go:embed 059_captions_retire_waiting.sql
var CaptionsWaiting string

// CaptionsSpan is 060_captions_read_span.sql: the span of the picture a read
// says, the frame step its claim noted, and the finding unscanned.
//
//go:embed 060_captions_read_span.sql
var CaptionsSpan string

// CaptionScans is 075_caption_scans.sql: how the scan of every packet of each
// original stands, which the captions backfill asks for.
//
//go:embed 075_caption_scans.sql
var CaptionScans string

// Libraries is 061_libraries.sql: the catalog's libraries and their folders,
// each title's library, and the trigger that gives a title made its own.
//
//go:embed 061_libraries.sql
var Libraries string

// FirstLibraries is 062_first_libraries.sql: the first libraries of a catalog
// that holds titles, and every title in the one of its kind.
//
//go:embed 062_first_libraries.sql
var FirstLibraries string

// LibraryMoves is 063_library_moves.sql: what moves a title between libraries,
// and what the catalog refuses of it.
//
//go:embed 063_library_moves.sql
var LibraryMoves string

// HeldPackages is 078_held_packages.sql: the packages an original was held
// against, by which the retire job asks it again once they change.
//
//go:embed 078_held_packages.sql
var HeldPackages string
