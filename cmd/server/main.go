// Command server is the katalog-manager service: a GraphQL API (graph-gophers)
// for the catalog-management surface plus the retained REST endpoints for
// binary/byte-range and analyzer/packager machine contracts (SPEC §7).
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/automation"
	"github.com/zaentrum/katalog-manager/internal/capability"
	"github.com/zaentrum/katalog-manager/internal/captions"
	"github.com/zaentrum/katalog-manager/internal/chapters"
	"github.com/zaentrum/katalog-manager/internal/chaptersdb"
	"github.com/zaentrum/katalog-manager/internal/compliance"
	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/dblock"
	"github.com/zaentrum/katalog-manager/internal/enrichgate"
	"github.com/zaentrum/katalog-manager/internal/events"
	"github.com/zaentrum/katalog-manager/internal/export"
	"github.com/zaentrum/katalog-manager/internal/extras"
	"github.com/zaentrum/katalog-manager/internal/facts"
	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/itemactions"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/mediatool"
	"github.com/zaentrum/katalog-manager/internal/moves"
	"github.com/zaentrum/katalog-manager/internal/picture"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/rest"
	"github.com/zaentrum/katalog-manager/internal/retry"
	"github.com/zaentrum/katalog-manager/internal/scanner"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/storageops"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/stream"
	"github.com/zaentrum/katalog-manager/internal/tmdb"
)

// keepVolumes keeps where the volumes are mounted here (migration 083), which
// names the files to the other services. Its error is that the catalog's records
// name files where a volume is no more, or that this can't be told: the service
// does not start then. A place no record names is put right, which it says. Where
// a root of the environment lies in no volume's place, files have no name: it says
// so, writes no place, and full paths go to everybody.
func keepVolumes(ctx context.Context, st *store.Store, cfg config.Config) error {
	table, err := cfg.Table()
	if err != nil {
		return err
	}
	_, off := cfg.FileNames()
	if off != nil {
		log.Printf("file names: %v: files are named by full paths to every service, and no place is written, until MEDIA_VOLUMES has a volume there", off)
	}
	if err := st.EnsureVolumes(ctx); err != nil {
		log.Printf("catalog: migration db/migrations/083_volumes.sql is missing and could not be applied: %v; katalog-api names files by full paths until it is", err)
		return nil
	}
	right, err := st.KeepVolumes(ctx, table.Places(), off == nil)
	if errors.Is(err, store.ErrVolumesUnkept) {
		log.Printf("catalog: %v; katalog-api names files by what the table says, and by full paths where it can't read it", err)
		return nil
	}
	for _, v := range right {
		if v.Now == "" {
			log.Printf("catalog: the volume %s is not mounted, and no record names a file at %s, where it was: its place is not kept any more", v.Volume, v.Kept)
		} else {
			log.Printf("catalog: the volume %s was at %s, where no record names a file, and is kept at %s now", v.Volume, v.Kept, v.Now)
		}
	}
	return err
}

func main() {
	if err := run(); err != nil {
		log.Fatalf("fatal: %v", err)
	}
}

func run() error {
	// The library's folders and records are written group-writable, as the
	// workers write theirs.
	setUmask()
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	// Tenant topic prefix — must be set before any Kafka producer/consumer starts.
	events.Configure(cfg.KafkaTopicPrefix)

	// Server-lifetime context. Cancelled on shutdown so background workers —
	// including the OIDC discovery retry goroutine — stop with the server
	// instead of lingering until process exit.
	bgCtx, bgCancel := context.WithCancel(context.Background())
	defer bgCancel()

	st, err := store.New(bgCtx, cfg.DatabaseURL, cfg.DatabaseUser, cfg.DatabasePassword)
	if err != nil {
		return err
	}
	defer st.Close()
	// Before that, the jobs end what they do under their locks, whose
	// connections are none of the pool's.
	defer dblock.Wait(st.Pool())

	// Before anything is done with a path of the records.
	if err := keepVolumes(bgCtx, st, cfg); err != nil {
		return err
	}

	// The deletion log (migration 029). Item deletes record themselves there in
	// their own transaction and fail without it, so a missing table must be loud;
	// reads keep working, so it does not stop the service. Where this role may
	// not create tables, apply db/migrations/029_deleted_items.sql by hand.
	if err := st.EnsureDeletionLog(bgCtx); err != nil {
		log.Printf("catalog: the deletion log (db/migrations/029_deleted_items.sql) is missing and could not be created: %v; item deletes fail until it exists", err)
	}
	// People with their TMDB identity and details (migration 030). Without it
	// the catalog works as before: credits link people by name, and nothing
	// about a person is fetched or kept. Where this role may not alter the
	// people table, apply db/migrations/030_people.sql by hand.
	if err := st.EnsurePeople(bgCtx); err != nil {
		log.Printf("catalog: the people migration (db/migrations/030_people.sql) is missing and could not be applied: %v; people keep only their names until it is", err)
	}
	// A title's locked fields (migration 031): with "credits" among them, TMDB
	// neither adds nor drops a credit of the title. Without the column only
	// metadatalocked keeps credits as they are.
	if err := st.EnsureItemLockedFields(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/031_item_locked_fields.sql is missing and could not be applied: %v; only metadataLocked keeps a title's credits until it is", err)
	}
	// What a credit says besides its role (migration 032): the job, character,
	// order and episodes TMDB gives it. Without it credits keep their roles
	// alone, as before.
	if err := st.EnsureCreditDetails(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/032_credit_details.sql is missing and could not be applied: %v; credits keep only their roles until it is", err)
	}
	// What the service keeps to retry a processing step (migration 033): its
	// failures in a row, last error and next retry. Without it the pipeline
	// runs as before, and nothing retries a step.
	if err := st.EnsureStepRetries(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/033_step_retries.sql is missing and could not be applied: %v; no step is retried until it is", err)
	}
	// Which file each name of a file with more than one is (migration 064),
	// so that what the library takes counts it once.
	if err := st.EnsureFileLinks(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/064_file_links.sql is missing and could not be applied: %v; a file with several names counts once for each until it is", err)
	}
	// Who runs a scan job, and its scanner's last word (migration 034). Without
	// it a scan a restart cuts short says running for ever, as before.
	if err := st.EnsureScanJobRunner(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/034_scan_job_runner.sql is missing and could not be applied: %v; a scan a restart cuts short says running until it is", err)
	}
	// A title's age rating (migration 036): the certification TMDB gives it,
	// its country, the minimum age it means and an admin's override. Without
	// it no title is rated, and a viewer with a rating cap is served nothing.
	if err := st.EnsureItemRatings(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/036_item_ratings.sql is missing and could not be applied: %v; no title is rated, and a capped viewer is served nothing, until it is", err)
	}
	// The language a title was made in (migration 069), as TMDB says it.
	// Without it none is kept, and no audio track is marked as the original.
	if err := st.EnsureOriginalLanguage(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/069_original_language.sql is missing and could not be applied: %v; no title's original language is kept until it is", err)
	}
	// The languages of a title's tracks (migration 037): its source's audio
	// and subtitle tracks as the packager read them, and an admin's language
	// of a track, which the packager labels it with. Without it the packager
	// labels every track as its source tags it, as before.
	if err := st.EnsureTrackLanguages(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/037_track_languages.sql is missing and could not be applied: %v; no track's language can be set until it is", err)
	}
	// Whether a subtitle is forced (migration 038), as the packager says of
	// each subtitle of a package. Without it no subtitle is kept as forced.
	if err := st.EnsureSubtitleForced(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/038_subtitle_forced.sql is missing and could not be applied: %v; no subtitle is kept as forced until it is", err)
	}
	// A title's extras (migration 039): its trailers and other bonus
	// material, each packaged on its own. Without it no extra is taken in.
	if err := st.EnsureItemExtras(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/039_item_extras.sql is missing and could not be applied: %v; no extra is taken in until it is", err)
	}
	// The library record's paths (migration 040) and the triggers that mark
	// a changed projection (041). Without them the layout stays legacy
	// whatever library.layout says.
	if err := st.EnsureLibrary(bgCtx); err != nil {
		log.Printf("catalog: migrations db/migrations/040_library_v2.sql and 041_library_projection.sql are missing and could not be applied: %v; the library layout stays legacy until they are", err)
	}
	// The titles queued to be encoded again (migration 043).
	if err := st.EnsureReencodeQueue(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/043_reencode_queue.sql is missing and could not be applied: %v; no title is queued to be encoded again until it is", err)
	}
	// A version taken in, its original in its folder and no package
	// (migration 044).
	if err := st.EnsureTakeIn(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/044_library_takein.sql is missing and could not be applied: %v; no title is taken in until it is", err)
	}
	// One file of several episodes: each episode it covers besides its first
	// names that one, whose file it is, and a scan job says what its scan
	// passed over (migration 045).
	if err := st.EnsureMultiEpisodeFiles(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/045_multi_episode_files.sql is missing and could not be applied: %v; a file covers the episode its name numbers first and no other, and a scan says what it passed over in the log alone, until it is", err)
	}
	// A series keeps the name the scanner made it under, and is found by it
	// once enrichment gave it the reference database's title (migration 046).
	if err := st.EnsureSeriesScanTitle(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/046_series_scan_title.sql is missing and could not be applied: %v; the scanner finds a series by its sort title alone, and makes another once enrichment renamed it, until it is", err)
	}
	// A title is found by its identity, and an item's ids and its children
	// by the item, through an index (migration 047).
	if err := st.EnsureIdentityIndexes(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/047_identity_indexes.sql is missing and could not be applied: %v; a read by identity, or of an item's ids or children, goes through the whole of its table until it is", err)
	}
	// A subtitle attached to a title after its package completed: its origin,
	// the version it follows, who attached it (migration 048).
	if err := st.EnsureAttachedSubtitles(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/048_attached_subtitles.sql is missing and could not be applied: %v; no subtitle can be attached to a title until it is", err)
	}
	// What else a projection shows marks it, whoever writes it: an item's
	// marks, an extra inserted or deleted, a genre's name, a person's
	// columns (migration 050).
	if err := st.EnsureLibraryWriteThrough(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/050_library_write_through.sql is missing and could not be applied: %v; a change of an item's marks reaches its projection only when its writer marks the item itself, until it is", err)
	}
	// The rules the workers report they run with, and what the library's
	// compliance check found of each title against them (migration 051).
	if err := st.EnsureCompliance(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/051_library_compliance.sql is missing and could not be applied: %v; the workers' rules are not kept and the library's compliance is not checked until it is", err)
	}
	// An admin's lists of titles whose originals are retired, and how each
	// title fared (migration 052).
	if err := st.EnsureRetireRuns(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/052_retire_runs.sql is missing and could not be applied: %v; no list of originals is retired until it is", err)
	}
	// A subtitle's styled original and the fonts a title's package carries
	// (migration 053).
	if err := st.EnsureStyledSubtitles(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/053_styled_subtitles.sql is missing and could not be applied: %v; no package's styled originals and fonts are kept until it is", err)
	}
	// Each title's picture area, the part of its frame its picture fills, as
	// the analyzer measured it (migration 054).
	if err := st.EnsurePictureAreas(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/054_picture_areas.sql is missing and could not be applied: %v; no picture area is kept, and the players fit the frame, until it is", err)
	}
	// What reading each title's chapters from its original found, and the
	// titles whose original is still needed for them (migration 055; its view
	// reads 040's originals and 051's records).
	if err := st.EnsureChapterReads(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/055_chapter_reads.sql is missing and could not be applied: %v; a read of a title's chapters writes them and keeps nothing else, and no backfill reads them again, until it is", err)
	}
	// An original another file took the place of, kept superseded until the
	// retire job retires it, and the key a replace was asked with
	// (migration 056).
	if err := st.EnsureSupersededSources(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/056_superseded_sources.sql is missing and could not be applied: %v; a replace that deletes the old file is refused, and a replace's key is not kept, until it is", err)
	}
	// What holds a superseded original for an admin, and what an admin
	// decides of it (migration 057, after 056).
	if err := st.EnsureSupersededDecisions(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/057_superseded_decisions.sql is missing and could not be applied: %v; the retire job retires no superseded original until it is", err)
	}
	// What the analyzer's reads of each original's frames found of its
	// closed captions and its fields, window by window (migration 058),
	// which the deletion gate reads; a package is not read.
	if err := st.EnsureSourceCaptions(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/058_source_captions.sql is missing and could not be applied: %v; the captions backfill hands out nothing, and no original whose captions are not read is retired, until it is", err)
	}
	// Which originals a retirement waits on for their captions alone
	// (migration 059, after 058), which the captions backfill hands out
	// first.
	if err := st.EnsureCaptionsWaiting(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/059_captions_retire_waiting.sql is missing and could not be applied: %v; the captions backfill hands out nothing until it is", err)
	}
	// The span of the picture a read says, which the gate holds it to, and
	// the finding of a picture whose captions windows alone don't tell
	// (migration 060, after 058).
	if err := st.EnsureCaptionsSpan(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/060_captions_read_span.sql is missing and could not be applied: %v; the captions backfill hands out nothing until it is", err)
	}
	// How the scan of every packet of each original stands, which the
	// captions backfill asks for (migration 075, after 060).
	if err := st.EnsureCaptionScans(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/075_caption_scans.sql is missing and could not be applied: %v; the captions backfill hands out nothing until it is", err)
	}
	// The catalog's libraries (migration 061), the first ones of a catalog
	// that holds titles, with every title in the one of its kind (062), and
	// the rules of a title moved between them (063).
	if err := st.EnsureLibraries(bgCtx); err != nil {
		log.Printf("catalog: migrations db/migrations/061_libraries.sql, 062_first_libraries.sql and 063_library_moves.sql are not all in place and could not be applied: %v; without 061 and 062 titles have no library, and without 063 no library can be changed", err)
	}
	// The library folder each original was taken in from (migration 065). The
	// rows from before it get theirs where it is certain, in the background.
	if err := st.EnsureSourceFolders(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/065_source_folders.sql is missing and could not be applied: %v; no original names the folder it came from until it is", err)
	}
	// A scan of a library lists its files, one of a library runs at a time, and
	// a title whose file is gone is marked (migration 066).
	if err := st.EnsureLibraryScans(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/066_library_scans.sql is missing and could not be applied: %v; a scan lists no files and marks none that is gone until it is", err)
	}
	// Whether the folders of a library are watched (migration 068).
	if err := st.EnsureLibraryWatches(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/068_library_watches.sql is missing and could not be applied: %v; no folder is watched until it is", err)
	}
	// The collections (migration 070).
	if err := st.EnsureCollections(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/070_collections.sql is missing and could not be applied: %v; the catalog keeps no collection until it is", err)
	}
	// Which films were asked for their series of films, of which the catalog
	// makes collections (migration 072).
	if err := st.EnsureFilmSeries(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/072_film_series.sql is missing and could not be applied: %v; the catalog makes no collection of a series of films until it is", err)
	}
	// What is kept of the files beside titles (migration 071).
	if err := st.EnsureSidecarFiles(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/071_sidecar_files.sql is missing and could not be applied: %v; no file beside a title is read until it is", err)
	}
	// Where a title's identity comes from (migration 073).
	if err := st.EnsureHandedOver(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/073_handed_over_identity.sql is missing and could not be applied: %v; a file a scan took first keeps the identity its name gave it until it is", err)
	}
	// Where the values of a title's fields come from, and its original title
	// (migration 076).
	if err := st.EnsureTitleFields(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/076_title_fields.sql is missing and could not be applied: %v; no title's field says its source, and a lock keeps all of a title's texts, until it is", err)
	}
	// The extras that left the catalog with their title (migration 077).
	if err := st.EnsureRemovedExtras(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/077_removed_extras.sql is missing and could not be applied: %v; no folder of an extra is told to be a leftover until it is", err)
	}
	// The packages a held original was held against (migration 078).
	if err := st.EnsureHeldPackages(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/078_held_packages.sql is missing and could not be applied: %v; a held original is not asked again when its package changes until it is", err)
	}
	// The tickets of exports (migration 079).
	if err := st.EnsureExportTickets(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/079_export_tickets.sql is missing and could not be applied: %v; no link to an export is made until it is", err)
	}
	// Which deletion check held a superseded original (migration 074).
	if err := st.EnsureSupersededHoldCheck(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/074_superseded_hold_check.sql is missing and could not be applied: %v; the retire job retires no superseded original until it is", err)
	}
	// The storages titles are kept on (migration 080), known before anything
	// asks where a title lies.
	if err := st.EnsureStorages(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/080_storages.sql is missing and could not be applied: %v; the catalog has one storage until it is", err)
	}
	// The episodes each matched series has, as the reference database lists
	// them (migration 084).
	if err := st.EnsureEpisodeLists(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/084_episode_lists.sql is missing and could not be applied: %v; no series' episode list is kept until it is", err)
	}
	// The titles that move to another storage (migration 085).
	if err := st.EnsureStorageMoves(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/085_storage_moves.sql is missing and could not be applied: %v; no title moves to another storage until it is", err)
	}
	// The kinds of marks an admin said a title has none of (migration 086).
	if err := st.EnsureRemovedMarks(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/086_removed_marks.sql is missing and could not be applied: %v; no mark is recorded as removed until it is", err)
	}
	// Where a storage's finished titles go (migration 087).
	if err := st.EnsureFinishedTo(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/087_finished_to.sql is missing and could not be applied: %v; no title moves to another storage until it is", err)
	}
	if err := storageops.New(st, cfg).Load(bgCtx); err != nil {
		log.Printf("catalog: %v; the titles of a further storage count as away until they are", err)
	}
	// The keys of the calls of commands (migration 081).
	if err := st.EnsureCommandKeys(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/081_command_keys.sql is missing and could not be applied: %v; no call with a key is carried out until it is", err)
	}
	// Who set a hold (migration 082).
	if err := st.EnsureHoldOwners(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/082_hold_owners.sql is missing and could not be applied: %v; no automation holds or releases a title until it is", err)
	}
	// The facts of how steps end (migration 088, after 033, 039, 040 and
	// 043). The statements that report and set back steps name its columns, so
	// the service does not start without it.
	if err := st.EnsureStepFacts(bgCtx); err != nil {
		return fmt.Errorf("migration db/migrations/088_step_facts.sql is missing and could not be applied: %w", err)
	}
	// The facts of originals, versions and scans (migration 089, after 056 and
	// 088). The retire job and the holds write with it.
	if err := st.EnsureOtherFacts(bgCtx); err != nil {
		return fmt.Errorf("migration db/migrations/089_other_facts.sql is missing and could not be applied: %w", err)
	}
	// What each match of a title was made by (migration 090, after 040, 071,
	// 073 and 076), and the rows of the titles that have an id and none.
	if err := st.EnsureMatchChecks(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/090_match_checks.sql or its rows could not be applied: %v; the next start goes on", err)
	}
	// The failed checks of titles' files (migration 091, after 089). The
	// verifier, the retire job and what deletes for good ask them.
	if err := st.EnsureFailedChecks(bgCtx); err != nil {
		return fmt.Errorf("migration db/migrations/091_failed_checks.sql is missing and could not be applied: %w", err)
	}
	// What is still to be fetched for a title's match, where a chapter came from,
	// and the fact of a match (migration 092, after 040, 089 and 090). Enrichment
	// writes with its columns, so the service does not start without it.
	if err := st.EnsureMatchWhole(bgCtx); err != nil {
		return fmt.Errorf("migration db/migrations/092_match_whole.sql is missing and could not be applied: %w", err)
	}
	// The titles an admin describes by hand (migration 093, after 092), which the
	// lists and enrichment ask for: the service does not start without it.
	if err := st.EnsureDescribed(bgCtx); err != nil {
		return fmt.Errorf("migration db/migrations/093_described_by_hand.sql is missing and could not be applied: %w", err)
	}
	// What an admin answered to a title's match (migration 094, after 093),
	// which the matches to check leave out: the service does not start without it.
	if err := st.EnsureMatchAnswers(bgCtx); err != nil {
		return fmt.Errorf("migration db/migrations/094_match_answers.sql is missing and could not be applied: %w", err)
	}
	// How many people say a title is the wrong one (migration 095, after 094).
	// Without it chino-api is told that no number is taken, and the lists count
	// nobody.
	if err := st.EnsureWrongCounts(bgCtx); err != nil {
		log.Printf("catalog: migration db/migrations/095_wrong_counts.sql is missing and could not be applied: %v; nobody can say that a title is the wrong one until it is", err)
	}
	go func() {
		if n, err := library.PathsOf(cfg).KnownFolders(bgCtx, st.Pool()); err != nil {
			log.Printf("catalog: the folders the originals came from could not all be kept, the next start goes on: %v", err)
		} else if n > 0 {
			log.Printf("catalog: %d originals name the folder they came from now", n)
		}
	}()
	// An item the scanner made before it wrote its own name into the row has
	// it in its record alone: the row follows the record (bounded, in the
	// background).
	go func() {
		if n, err := library.PathsOf(cfg).ReconcileCreators(bgCtx, st.Pool()); err != nil {
			log.Printf("catalog: the creators the records name could not all be taken into the catalog: %v", err)
		} else if n > 0 {
			log.Printf("catalog: %d items have the creator their record names", n)
		}
	}()
	if set, err := library.ReadSettings(bgCtx, st.Pool()); err != nil {
		log.Printf("catalog: the library's settings could not be read: %v", err)
	} else {
		for _, p := range set.Problems {
			log.Printf("catalog: %s", p)
		}
		log.Printf("catalog: the library layout is %s, originals: %s", set.Layout, set.Originals)
	}
	dropRetiredJobTables(bgCtx, st)
	// The catalog's search (migration 049): the functions and indexes
	// katalog-api ranks a search by. It searches as before until they are
	// all there, so they are built in the background, with the service up:
	// a build CONCURRENTLY waits for the transactions that began before it.
	go ensureCatalogSearch(bgCtx, st)

	svc, err := wire(bgCtx, cfg, st)
	if err != nil {
		return err
	}
	defer svc.close()
	svc.start(bgCtx)

	srv := newServer(":"+cfg.Port, svc.handler)

	go func() {
		log.Printf("katalog-manager listening on :%s (graphql /query, rest /api/*)", cfg.Port)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("server error: %v", err)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	log.Println("shutting down…")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	err = shutdown(shutdownCtx, srv, svc)
	// The background workers stop before the service closes and the pool
	// with it: closing the pool waits for every connection they hold.
	bgCancel()
	return err
}

// newServer is the server run serves the service with.
func newServer(addr string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ConnContext:       rest.ConnContext,
	}
}

// shutdown stops serving: the scans and the exports first, then the requests.
func shutdown(ctx context.Context, srv *http.Server, svc *service) error {
	// The scans this process runs end now, each saying that the service stopped,
	// while the database is there to say it to.
	svc.stopScans()
	// A join is broken off, not left to end with the process (L.C17).
	svc.exports.Stop(ctx)
	return srv.Shutdown(ctx)
}

// service is katalog-manager as run wires it: the handler it serves, the
// work it sets going at its start, and what it closes once it stops.
type service struct {
	handler http.Handler
	// start fails the scans a previous process left running, then sets the
	// background workers going, for as long as ctx lasts.
	start func(ctx context.Context)
	// stopScans ends the scans this process runs, before the service stops.
	stopScans func()
	close     func()
	// exports are the exports the service makes, which its tests watch.
	exports *export.Service
}

// wire builds the service of cfg over st as run serves it: its auth, its
// event producer, the integrations, the pipeline's retries and the library's
// compliance check, GraphQL and the REST routes behind the router's health
// routes. Nothing runs before start. A test serves what wire builds, so the
// wiring it tests is run's.
func wire(ctx context.Context, cfg config.Config, st *store.Store) (*service, error) {
	if cfg.Storages == nil {
		cfg.Storages = &storage.Set{}
	}
	storages := storageops.New(st, cfg)
	mover := moves.New(st, cfg)
	// No writer makes a folder in the mount point of a library that is away.
	library.Guard(cfg)
	// The image carries ffmpeg; the service starts without it too (L.C16).
	if _, ok := mediatool.Find(); !ok {
		log.Printf("media tool: no %s on the PATH — no package is joined into a file", mediatool.Name)
	}
	steps := processing.New(st.Pool()).WithPolicy(cfg.RetryPolicy())

	// Auth: bearer JWT (issuer-only MVP) + stream-token (artwork only).
	streamVerifier, err := auth.NewStreamVerifier(cfg.StreamSigningKey)
	if err != nil {
		return nil, err
	}
	jwtVerifier, err := auth.NewJWTVerifier(ctx, cfg.OIDCIssuer, cfg.Audience, cfg.AudienceRequired, cfg.AuthDisabled)
	if err != nil {
		return nil, err
	}
	authMW := auth.NewMiddleware(jwtVerifier, streamVerifier)
	if cfg.AuthDisabled {
		log.Printf("auth: OFF (AUTH_DISABLED) — every caller may do anything")
	} else {
		log.Printf("auth: admins carry the %s role and addons the %s role (at %s); the service account is %v",
			cfg.AdminRole, cfg.AddonRole, cfg.RolesClaim, cfg.ServiceClients)
	}

	// Catalog pipeline event producer (nil-safe no-op when no brokers). The
	// scanner emits discovered through it; the enricher emits enriched.
	// factProducer is the one the sender of the facts writes through.
	var eventProducer, factProducer *events.Producer
	if cfg.CatalogEventsEnabled {
		brokers := events.SplitBrokers(cfg.KafkaBrokers)
		tlsCfg, err := events.MaybeTLS(cfg.KafkaCertDir)
		if err != nil {
			log.Printf("catalog events: certs present but unreadable (%v); producing over PLAINTEXT", err)
			tlsCfg = nil
		}
		eventProducer = events.NewProducer(brokers, tlsCfg)
		factProducer = events.NewFactProducer(brokers, tlsCfg)
	}

	// Integration services. Each no-ops cleanly when its feature is unconfigured.
	chaptersDB := chaptersdb.New(cfg)
	// Resolve enrichment API keys from the settings table at runtime (the
	// `tmdb.api_key` / `omdb.api_key` / `fanart.api_key` / `fanart.client_key`
	// settings override the env/build defaults, so the settings editor can change
	// them without a restart).
	settingLookup := func(ctx context.Context, key string) (string, bool) {
		row, err := st.GetSettingByKey(ctx, key)
		if err != nil || row == nil {
			return "", false
		}
		return row.ValueText, true
	}
	enricher := tmdb.New(st, cfg, steps, chaptersDB, settingLookup)
	// A title's extras: taken in by an operator or the scanner, and packaged
	// on a chain of their own (catalog.extra.*), retried by the same policy.
	extrasSvc := extras.New(st, cfg, cfg.RetryPolicy(), eventProducer)
	// The scanner takes a title's extras in by their names behind the
	// setting extras.scan, and sends their triggers.
	scan := scanner.New(st, cfg, steps, eventProducer).WithExtras(extrasSvc).WithEnrichment(enricher)
	actions := itemactions.New(st, cfg, steps, eventProducer)
	// The library's compliance check: every movie and episode held against
	// the rules the transcoder and the packager report, in the background,
	// reading the library's records a few at a time. It queues nothing: an
	// admin has what it finds processed again through the re-encode queue.
	check := compliance.New(st, cfg)
	// An admin's list of titles whose originals are retired
	// (retireOriginals): library.originals stays as it is; each title is
	// held against every condition, the compliance check's word among them,
	// and its original retired through the retire job's own path, one at a
	// time, at the job's pace, in the background.
	retireList := library.NewRetireList(st.Pool(), cfg, steps, check)
	// The pipeline heals itself: a failed step is retried by sending its
	// trigger event again, after a backoff, a bounded number of times, and a
	// step whose worker went silent past its timeout is reaped into a failure.
	// The same sweep runs the library's retire job once a minute: with
	// library.layout=v2 and library.originals=delete-after-package it deletes
	// a title's original once its package is recorded and verified, and it
	// removes superseded versions and empties the trash after their grace.
	retries := retry.New(st, cfg.RetryPolicy(), eventProducer, cfg.RetryInterval).WithExtras(extrasSvc).
		WithLibrary(library.NewRetirer(st.Pool(), cfg, steps)).WithCompliance(check).WithRooms(storages).In(cfg)
	// A title given another file (replaceSource) has it analysed, and is
	// encoded again from it as reencodeItem encodes one.
	actions.WithReencoder(retries)

	// A title as one file (L.C17): the route and GraphQL share the joins
	// that may run at a time.
	exports := export.New(st, cfg)

	// GraphQL.
	resolver := graph.NewResolver(st, cfg, graph.Services{
		Scanner:   scan,
		Enricher:  enricher,
		Matches:   enricher,
		Fields:    enricher,
		Names:     scan,
		People:    enricher,
		Ratings:   enricher,
		Packager:  actions,
		Validator: actions,
		Remover:   actions,
		Leftovers: actions,
		Pipeline:  retries,
		// setSecretSetting checks a TMDB token with TMDB before it stores it.
		Secrets: enricher,
		Extras:  extrasSvc,
		Sources: actions,
		// The library's compliance, and the queue that processes again what it finds.
		Compliance: check,
		Rework:     retries,
		// An admin's list of originals to retire.
		Retirement: retireList,
		Export:     exports,
		Storages:   storages,
		Moves:      mover,
	})
	schema := graph.MustSchema(resolver)

	// Router.
	r := chi.NewRouter()
	r.Use(middleware.RealIP)
	r.Use(middleware.Recoverer)

	// Health (public — also whitelisted in the auth middleware).
	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) { writeText(w, "ok\n") })
	r.Get("/actuator/health/liveness", func(w http.ResponseWriter, _ *http.Request) { writeText(w, "{\"status\":\"UP\"}") })
	r.Get("/actuator/health/readiness", func(w http.ResponseWriter, req *http.Request) {
		if err := st.Ping(req.Context()); err != nil {
			http.Error(w, "{\"status\":\"DOWN\"}", http.StatusServiceUnavailable)
			return
		}
		writeText(w, "{\"status\":\"UP\"}")
	})

	// Live catalog stream: a per-pod Kafka tail (latest offset) fans thin
	// catalog.updated notifications out to the console over SSE, so it refreshes
	// the moment the pipeline moves instead of polling. No brokers => inert.
	// An extra's package recorded is a note of its title, phase extra. Its
	// tail starts with start.
	broker := stream.NewBroker()

	// Each title's picture area: the analyzer reports what it measured, and
	// the backfill hands it the titles that have none, at the pace of the
	// settings picture.backfill*.
	pictures := picture.New(st, cfg)
	// Each title's chapters: the analyzer reports every read of an original
	// with the chapters it found, and the backfill hands it the titles that
	// miss theirs, at the pace of the settings chapters.backfill*.
	chapterReads := chapters.New(st, cfg)
	// The originals' closed captions: the backfill hands the analyzer the
	// originals to read, at the pace of the settings captions.backfill*, and
	// keeps what it read; nothing here reads media.
	closedCaptions := captions.New(st).In(cfg)

	// Before the sign-in: an automation's pass in its place, and the key of a
	// call of a command that declares one.
	gate, err := automation.New(capability.Descriptor(), cfg.PortalAPIURL, st, cfg.Policy())
	if err != nil {
		return nil, err
	}

	// Authenticated surface.
	routes(r, gate.Authenticate(authMW.Handler), cfg.Policy(), schema, broker.Handler,
		rest.New(rest.Deps{Store: st, Cfg: cfg, Steps: steps, Events: eventProducer, Packager: actions, Extras: extrasSvc,
			Reencode: retries, TakeIn: retries, Analyses: retries, Compliance: check, Picture: pictures, Chapters: chapterReads,
			Captions: closedCaptions, Export: exports, Storages: storages}))

	start := func(ctx context.Context) {
		// The facts of how steps end are written while there is a bus, and
		// sent by one instance at a time.
		if err := st.SetFactBus(ctx, factProducer.Enabled()); err != nil {
			log.Printf("catalog: whether there is an event bus for the facts could not be noted: %v", err)
		}
		go facts.NewSender(st, factProducer).Run(ctx)
		// A scan runs in the process that started it, so one a previous process
		// left running never ends: it is failed now, saying so, before this
		// process starts a scan of its own. A scan another host runs is left to
		// the reaper, which fails it once it is silent past the scan's timeout.
		if n, err := scan.FailInterrupted(ctx); err != nil {
			log.Printf("catalog: the scans a previous process left running could not be failed: %v", err)
		} else if n > 0 {
			log.Printf("catalog: %d scans a previous process left running are failed (%s)", n, scanner.InterruptedReason)
		}
		// Each storage is asked for its mark and its free space every 15 s;
		// with one storage, none is.
		go storages.Watch(ctx)
		// The titles ordered to another storage go there, one after the other, in
		// one instance at a time; with one storage nothing is asked.
		go mover.Run(ctx)
		// The v2 layout's work folder is made where it is missing, before
		// anything is scanned. Where a volume of a catalog in use is away,
		// nothing is made on it, and it is made once the volume is back.
		tree := library.NewWorkTree(st.Pool(), cfg)
		tree.Looked = scan.ReachDefault
		tree.Start(ctx)
		// The indexes the list of titles reads its pages from (migration 067),
		// built with the service up: the list answers without them.
		go ensureTitleIndexes(ctx, st)
		// Background workers (lifetime = server) share ctx, cancelled on shutdown.
		// Keep the people and titles the catalog holds fresh from TMDB's change
		// lists, without crawling TMDB: every TMDB_REFRESH_INTERVAL (default 24h),
		// idle while there is no TMDB key.
		go enricher.RunChangeSync(ctx, cfg.TMDBRefreshInterval)
		// The titles matched before the catalog kept an original language are
		// read for it once.
		go enricher.RunOriginalLanguageBackfill(ctx)
		// The collections of the series of films follow the films, and the
		// films matched before the catalog kept their series are asked for it,
		// a few a minute.
		go enricher.RunFilmSeries(ctx)
		// What a match still has to fetch (pictures, credits, trailers and
		// chapters) is fetched, tried until it is there.
		go enricher.RunDueMatches(ctx)
		// The episode lists of the matched series are read, and read again as
		// they age, one series after another in one instance at a time; not at
		// all with TMDB_REFRESH_INTERVAL 0.
		go enricher.RunEpisodeLists(ctx, cfg.TMDBRefreshInterval)
		go retries.Run(ctx)
		// The scans of more than 90 days ago go, in small steps.
		go scan.DropOldScans(ctx)
		// The scans the catalog starts by itself, in one instance at a time.
		go scan.RunSchedule(ctx)
		go check.Run(ctx)
		// A list of originals to retire runs here, one a restart
		// interrupted too, in one instance at a time.
		go retireList.Run(ctx)
		// The library's projections (metadata.json, person.json) follow the
		// database, with library.layout=v2, in one instance at a time.
		go library.NewProjector(st.Pool(), cfg).Run(ctx)
		// Each new version is verified in full once (library.verify.new), so
		// that a list of originals to retire may take it, and each title's
		// files are read again once their check is old (library.verify.again),
		// with library.layout=v2, in one instance at a time.
		go library.NewVerifier(st.Pool(), cfg).Run(ctx)
		// Event-driven enrichment: consume stube.catalog.item.discovered, enrich the
		// item synchronously, then emit stube.catalog.item.enriched to trigger analyze.
		// This replaces the old 60s enrichment poll ticker (pure-Kafka triggers).
		// The consumer runs only while there is a TMDB key, the setting's
		// included: without one the events wait on the bus.
		if cfg.CatalogEventsEnabled {
			go enrichgate.Consume(ctx, enricher.HasKey, events.SplitBrokers(cfg.KafkaBrokers), cfg.KafkaCertDir,
				cfg.KafkaEnricherGroup, []string{events.TopicDiscovered},
				onDiscovered(st, cfg, steps, enricher, eventProducer))
		}
		// The live catalog stream's Kafka tail (broker).
		if cfg.CatalogEventsEnabled {
			host, _ := os.Hostname()
			if host == "" {
				host = "unknown"
			}
			go events.ConsumeLatest(ctx, events.SplitBrokers(cfg.KafkaBrokers), cfg.KafkaCertDir,
				"katalog-stream-"+host,
				[]string{events.TopicDiscovered, events.TopicEnriched, events.TopicAnalyzed, events.TopicTranscoded, events.TopicPackaged,
					events.TopicRemoved, events.TopicExtraPackaged},
				func(_ context.Context, topic string, ev events.ItemEvent) error {
					phase := stream.PhaseOf(topic)
					if topic == events.TopicExtraPackaged {
						phase = "extra"
					}
					broker.Publish(stream.Note{ItemID: ev.ItemID, ItemType: ev.Type, Phase: phase})
					return nil
				})
		}
	}

	stop := func() {
		if eventProducer != nil {
			eventProducer.Close()
		}
		// A broker that answers nothing does not hold up the stop: the facts
		// that were not removed are sent again.
		if !factProducer.CloseWithin(5 * time.Second) {
			log.Printf("catalog facts: the producer is not closed after 5 s, and is left behind")
		}
	}
	return &service{exports: exports, handler: r, start: start, stopScans: func() { scan.Stop(5 * time.Second) }, close: stop}, nil
}

// dropRetiredJobTables applies migration 035 at startup: the job tables of an
// integration the core no longer carries go while they are empty. One that
// holds rows is kept, and the log says so, once, with the tables it dropped.
func dropRetiredJobTables(ctx context.Context, st *store.Store) {
	dropped, kept, err := st.DropRetiredJobTables(ctx)
	if err != nil {
		log.Printf("catalog: migration db/migrations/035_retired_job_tables.sql could not be applied: %v; the retired job tables stay until it is", err)
		return
	}
	if len(dropped) > 0 {
		log.Printf("catalog: dropped the empty job tables of a retired integration (migration 035): %s", strings.Join(dropped, ", "))
	}
	if len(kept) > 0 {
		held := make([]string, 0, len(kept))
		for _, t := range kept {
			held = append(held, fmt.Sprintf("%s (%d rows)", t.Name, t.Rows))
		}
		log.Printf("catalog: kept the job tables of a retired integration that hold rows: %s; nothing reads or writes them, "+
			"and migration 035 drops a table only once it is empty", strings.Join(held, ", "))
	}
}

// catalogSearchRetry is how long a build of migration 049 that failed waits
// before it is tried again.
const catalogSearchRetry = 10 * time.Minute

// ensureTitleIndexes applies migration 067 (store.EnsureTitleIndexes) and,
// when it fails, tries again as ensureCatalogSearch does. Until then a page of
// titles is sorted anew each time.
func ensureTitleIndexes(ctx context.Context, st *store.Store) {
	for {
		err := st.EnsureTitleIndexes(ctx, log.Printf)
		if err == nil || ctx.Err() != nil {
			return
		}
		log.Printf("catalog: migration db/migrations/067_title_pages.sql could not be applied: %v; "+
			"a page of titles is sorted anew until it is, tried again in %s", err, catalogSearchRetry)
		select {
		case <-ctx.Done():
			return
		case <-time.After(catalogSearchRetry):
		}
	}
}

// ensureCatalogSearch applies migration 049 (store.EnsureCatalogSearch) and,
// when it fails, tries again every catalogSearchRetry until it is in place or
// the service stops. Until then katalog-api searches as before.
func ensureCatalogSearch(ctx context.Context, st *store.Store) {
	for {
		err := st.EnsureCatalogSearch(ctx, log.Printf)
		if err == nil || ctx.Err() != nil {
			return
		}
		log.Printf("catalog: migration db/migrations/049_catalog_search.sql could not be applied: %v; "+
			"katalog-api searches as before until it is, tried again in %s", err, catalogSearchRetry)
		select {
		case <-ctx.Done():
			return
		case <-time.After(catalogSearchRetry):
		}
	}
}

// recordItem writes the item's record, item.json, with the library's v2
// layout, once it is enriched; an item that cannot be recorded yet is said in
// the log, and its worker record says why (the packager's to fail with). It
// holds the item's lock, as whoever moves the item to another series does: the
// record is of the series the item is in.
func recordItem(ctx context.Context, st *store.Store, cfg config.Config, itemID string) {
	set, err := library.ReadSettings(ctx, st.Pool())
	if err != nil || !set.V2() {
		return
	}
	if err := pgx.BeginFunc(ctx, st.Pool(), func(tx pgx.Tx) error {
		if err := library.LockItem(ctx, tx, itemID); err != nil {
			return err
		}
		_, err := library.PathsOf(cfg).EnsureItemRecord(ctx, tx, itemID)
		return err
	}); err != nil {
		log.Printf("catalog: item %s is not recorded in the library: %v", itemID, err)
	}
}

// hasPrimaryAsset reports whether an item has a primary playback asset (a
// playable file). Series parents are metadata-only and have none, so this gates
// them out of the analyze/transcode/package pipeline.
//
// Error handling is deliberately fail-OPEN: only a clean ErrNoRows (the genuine
// metadata-only series-parent case) blocks advancement. Any OTHER DB fault
// (pool exhaustion, deadline, reset) must NOT silently strand a playable item —
// enrichment is one-shot per discovered event (no retry/poll), so a movie that
// missed its analyze emission would never become playable. A spurious analyze on
// a series parent is far cheaper, so on an unexpected error we log and advance.
func hasPrimaryAsset(ctx context.Context, st *store.Store, itemID string) bool {
	var one int
	err := st.Pool().QueryRow(ctx,
		`SELECT 1 FROM com_nalet_katalog_playbackassets WHERE item_id = $1 AND isprimary = true LIMIT 1`,
		itemID).Scan(&one)
	switch {
	case err == nil:
		return true
	case errors.Is(err, pgx.ErrNoRows):
		return false
	default:
		log.Printf("catalog: hasPrimaryAsset(%s) errored (%v); advancing to analyze (fail-open)", itemID, err)
		return true
	}
}

// discImage reports whether the file of the item is a disc image, and then
// fails its steps that read it, for good, saying why
// (processing.FailDiscImage): the pipeline runs nothing of a disc image. An
// error reading it is no disc image (fail-open, as hasPrimaryAsset).
func discImage(ctx context.Context, st *store.Store, steps *processing.Steps, itemID string) bool {
	disc, err := library.IsDiscImageTitle(ctx, st.Pool(), itemID)
	if err != nil {
		log.Printf("catalog: whether the file of %s is a disc image could not be read (%v); advancing", itemID, err)
		return false
	}
	if !disc {
		return false
	}
	if err := steps.FailDiscImage(ctx, itemID); err != nil {
		log.Printf("catalog: the steps of %s, whose file is a disc image, could not be failed: %v", itemID, err)
	}
	log.Printf("catalog: item %s is not analyzed: its file is a %s", itemID, processing.DiscImageReason)
	return true
}

func writeText(w http.ResponseWriter, s string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte(s))
}
