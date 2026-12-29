package library

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// The path rules (platform-library/1, 2.1). The migration's tool places an
// item by the same rules.
//
//	ItemDir(movie)   = <LIB>/movies/<id[0:2]>/<id>
//	ItemDir(series)  = <LIB>/series/<id[0:2]>/<id>
//	ItemDir(episode) = ItemDir(its series) + "/episodes/<id>"
//	SourceDir        = ItemDir + "/sources/<sourceId>"
//	VersionDir       = ItemDir + "/versions/<versionId>"
//	ExtraDir         = ItemDir(movie|series) + "/extras/<extraId>"
//	EventDir         = ItemDir + "/events/<YYYYMMDDTHHMMSSZ>-<eventId[0:8]>-<kind>"
//	PersonDir        = <LIB>/people/<id[0:2]>/<id>
//	InboxDir         = <WORK>/inbox/<itemId>, <WORK>/inbox/extra-<extraId>
//	StagingDir       = <WORK>/staging/<versionId>, <WORK>/staging/extra-<extraId>
//	MovingTop        = <WORK>/moving, in it <itemId> for each title that comes
//
// An episode's series is its parent when that is the series, else its
// parent's parent: an episode under a season sits in its series' folder.

// Paths are where the library and its work folder lie.
type Paths struct {
	Root     string // LIBRARY_ROOT: the record's movies/, series/ and people/
	Work     string // WORK_ROOT
	Arrivals string // ARRIVALS_ROOT: the files that arrive, the scan root
	Extras   string // EXTRAS_ROOT: the extras' files taken in by the API

	cfg *config.Config // where the libraries' folders lie (folders.go)
	// storage is the id of the storage they are of, "" for the first one.
	storage string
}

// PathsOf are the paths cfg configures for the v2 layout (config.Roots).
func PathsOf(cfg config.Config) Paths {
	r := cfg.Roots(true)
	return Paths{Root: r.Library, Work: r.Work, Arrivals: r.Arrivals, Extras: r.Extras, cfg: &cfg}
}

// A storage keeps titles: movies/ and series/, and beside them its own work
// folder, with its own arrivals. The first is the library's root, and people lie
// there alone; an admin may add others (internal/storageops). What walks the
// places of titles goes through Storages, what works on one title asks Of or
// OfTitle, and what starts from a file asks Holding: nothing else works out a
// folder of the record, of the arrivals or of the work folder, so that all of it
// stays on the storage of its title.

// Config is the configuration the paths are of.
func (p Paths) Config() config.Config {
	if p.cfg == nil {
		return config.Config{}
	}
	return *p.cfg
}

// Set are the storages the catalog has; it has none with one.
func (p Paths) Set() *storage.Set {
	if p.cfg == nil {
		return nil
	}
	return p.cfg.Storages
}

// Storages are the paths of every storage, the library's own first.
func (p Paths) Storages() []Paths {
	all := p.Set().All()
	if len(all) == 0 {
		return []Paths{p}
	}
	out := make([]Paths, 0, len(all))
	for _, d := range all {
		out = append(out, p.On(d))
	}
	return out
}

// On are the paths of the storage d.
func (p Paths) On(d *storage.Disk) Paths {
	if d.IsFirst() {
		return p.first()
	}
	return p.at(d.ID, d.Root)
}

// first are the paths of the first storage.
func (p Paths) first() Paths {
	if p.storage == "" || p.cfg == nil {
		return p
	}
	return PathsOf(*p.cfg)
}

// at are the paths of the further storage id, whose top is root.
func (p Paths) at(id, root string) Paths {
	work := filepath.Join(root, ".work")
	return Paths{Root: root, Work: work, Arrivals: filepath.Join(work, WorkIncoming), Extras: filepath.Join(work, WorkExtras),
		cfg: p.cfg, storage: id}
}

// StorageID is the id of the storage the paths are of, "" for the first one.
func (p Paths) StorageID() string { return p.storage }

// Of are the paths of the storage that keeps the item pl places. One this
// process does not know lies nowhere: it is never looked for on another.
func (p Paths) Of(pl Place) Paths {
	if pl.Storage == "" {
		return p.first()
	}
	if d := p.Set().ByID(pl.Storage); d != nil {
		return p.On(d)
	}
	return p.at(pl.Storage, storage.UnknownRoot(pl.Storage))
}

// OfTitle are the paths of the storage that keeps the item id: the library's
// own for one that has no place in the tree.
func (p Paths) OfTitle(ctx context.Context, q Querier, id string) (Paths, error) {
	if p.Set() == nil {
		return p, nil
	}
	// Asked also while this process knows one storage: another may have been
	// made since it looked.
	on, err := store.StorageOf(ctx, q, id)
	if err != nil {
		return p, err
	}
	return p.Of(Place{ID: id, Storage: on}), nil
}

// Holding are the paths of the storage the file at path lies on, by its name:
// the library's own for one that lies on none.
func (p Paths) Holding(path string) Paths {
	if d := p.Set().Holding(path); d != nil {
		return p.On(d)
	}
	return p.first()
}

// The library's top folders: the record of movies, of series (and their
// episodes) and of people.
const (
	MoviesDir = "movies"
	SeriesDir = "series"
	PeopleDir = "people"
)

// uuidRE is an id as the record names one: a lower-case UUID.
var uuidRE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// ValidID reports whether id may name a folder of the record: a lower-case
// UUID.
func ValidID(id string) bool { return uuidRE.MatchString(id) }

// shard is the folder an id sits in: its first two characters.
func shard(id string) string {
	if len(id) < 2 {
		return id
	}
	return id[:2]
}

// MovieDir is the folder of the movie id.
func (p Paths) MovieDir(id string) string { return filepath.Join(p.Root, MoviesDir, shard(id), id) }

// SeriesDir is the folder of the series id.
func (p Paths) SeriesDir(id string) string { return filepath.Join(p.Root, SeriesDir, shard(id), id) }

// EpisodeDir is the folder of the episode id of the series seriesID.
func (p Paths) EpisodeDir(seriesID, id string) string {
	return filepath.Join(p.SeriesDir(seriesID), "episodes", id)
}

// PersonDir is the folder of the person id, on the first storage.
func (p Paths) PersonDir(id string) string {
	return filepath.Join(p.first().Root, PeopleDir, shard(id), id)
}

// MoviesTop is the folder of all movies' folders, SeriesTop of all series'.
func (p Paths) MoviesTop() string { return filepath.Join(p.Root, MoviesDir) }

// SeriesTop: see MoviesTop.
func (p Paths) SeriesTop() string { return filepath.Join(p.Root, SeriesDir) }

// RecordTops are the folders of the storage's record: movies/, series/ and, on
// the first one, people/.
func (p Paths) RecordTops() []string {
	if p.storage != "" {
		return []string{p.MoviesTop(), p.SeriesTop()}
	}
	return []string{p.MoviesTop(), p.SeriesTop(), filepath.Join(p.Root, PeopleDir)}
}

// InboxTop is the folder of all handoffs from the transcoder to the packager.
func (p Paths) InboxTop() string { return filepath.Join(p.Work, WorkInbox) }

// StagingTop is the folder of all the packager's folders under construction.
func (p Paths) StagingTop() string { return filepath.Join(p.Work, WorkStaging) }

// MovingTop is the folder of the copies of the titles that come to the storage
// from another, by their ids (internal/moves). It is made with the first of them.
func (p Paths) MovingTop() string { return filepath.Join(p.Work, WorkMoving) }

// MovedDir is where a folder of the title itemID that the move moveID takes from its
// place waits to be deleted, in the trash's folder of the day t: the one the title
// left, or one that lay where its copy goes to. Each time it is another
// (MovedDirs).
func (p Paths) MovedDir(t time.Time, itemID, moveID string) string {
	return filepath.Join(p.TrashDay(t), movedOf(itemID, moveID)+NewID()[:8])
}

// movedOf starts the names of the folders of the title itemID that the move moveID
// put into the trash.
func movedOf(itemID, moveID string) string {
	return movedPrefix + itemID + "-" + moveID[:min(len(moveID), 8)] + "-"
}

// MovedDirs are the folders of the title itemID that the move moveID put into the
// trash (MovedDir), whichever day it did.
func (p Paths) MovedDirs(itemID, moveID string) ([]string, error) {
	days, err := storage.ReadDir(p.TrashTop())
	if NotThere(err) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var out []string
	for _, day := range days {
		if _, err := time.Parse("20060102", day.Name()); err != nil || !day.IsDir() {
			continue
		}
		dir := filepath.Join(p.TrashTop(), day.Name())
		all, err := storage.ReadDir(dir)
		if NotThere(err) {
			continue
		} else if err != nil {
			return nil, err
		}
		for _, e := range all {
			if e.IsDir() && strings.HasPrefix(e.Name(), movedOf(itemID, moveID)) {
				out = append(out, filepath.Join(dir, e.Name()))
			}
		}
	}
	return out, nil
}

// movedPrefix starts the name of a folder in the trash that a move put there.
const movedPrefix = "moved-"

// movedAside is the title whose folder the folder of the name in the trash was,
// put there by a move; false for any other.
func movedAside(name string) (itemID string, ok bool) {
	rest, ok := strings.CutPrefix(name, movedPrefix)
	if !ok || len(rest) < 36 || !ValidID(rest[:36]) {
		return "", false
	}
	return rest[:36], true
}

// TrashTop is the folder of the retired originals' days (TrashDay).
func (p Paths) TrashTop() string { return filepath.Join(p.Work, WorkTrash) }

// SourceDir is the folder of an item's source record.
func SourceDir(itemDir, sourceID string) string { return filepath.Join(itemDir, "sources", sourceID) }

// VersionDir is the folder of an item's version.
func VersionDir(itemDir, versionID string) string {
	return filepath.Join(itemDir, "versions", versionID)
}

// ExtraDir is the folder of a movie's or a series' extra.
func ExtraDir(itemDir, extraID string) string { return filepath.Join(itemDir, "extras", extraID) }

// EventStamp is the moment an event's folder is named by: UTC, to the second.
func EventStamp(at time.Time) string { return at.UTC().Format("20060102T150405Z") }

// EventDir is the folder of an item's event: its moment, the first eight
// characters of its id and its kind.
func EventDir(itemDir string, at time.Time, eventID, kind string) string {
	id8 := eventID
	if len(id8) > 8 {
		id8 = id8[:8]
	}
	return filepath.Join(itemDir, "events", EventStamp(at)+"-"+id8+"-"+kind)
}

// InboxDir is where the transcoder hands the item's encode to the packager.
func (p Paths) InboxDir(itemID string) string { return filepath.Join(p.InboxTop(), itemID) }

// ExtraInboxDir is where the transcoder hands the extra's encode to the
// packager.
func (p Paths) ExtraInboxDir(extraID string) string {
	return filepath.Join(p.InboxTop(), "extra-"+extraID)
}

// StagingDir is where the packager builds a version.
func (p Paths) StagingDir(versionID string) string {
	return filepath.Join(p.StagingTop(), versionID)
}

// ExtraStagingDir is where the packager builds an extra's folder.
func (p Paths) ExtraStagingDir(extraID string) string {
	return filepath.Join(p.StagingTop(), "extra-"+extraID)
}

// TrashDay is the trash's folder of the day t: <WORK>/trash/<YYYYMMDD>.
func (p Paths) TrashDay(t time.Time) string {
	return filepath.Join(p.TrashTop(), t.UTC().Format("20060102"))
}

// TrashDir is where a retired original and its sidecars wait out their
// grace: <WORK>/trash/<YYYYMMDD>/<sourceId>.
func (p Paths) TrashDir(t time.Time, sourceID string) string {
	return filepath.Join(p.TrashDay(t), sourceID)
}

// ExtraTrashDir is where an extra's retired original waits out its grace.
func (p Paths) ExtraTrashDir(t time.Time, extraID string) string {
	return filepath.Join(p.TrashDay(t), "extra-"+extraID)
}

// ReplaceDir is where a file handed to replaceSource waits.
func (p Paths) ReplaceDir() string { return filepath.Join(p.Work, WorkReplace) }

// MigrationTop is the folder of the migrations' runs, MigrationDir that of one.
func (p Paths) MigrationTop() string { return filepath.Join(p.Work, WorkMigration) }

// MigrationDir: see MigrationTop.
func (p Paths) MigrationDir(run string) string { return filepath.Join(p.MigrationTop(), run) }

// LegacyDir is where what is left of the old layout waits to be deleted.
func (p Paths) LegacyDir() string { return filepath.Join(p.Work, WorkLegacy) }

// Within reports whether path lies strictly inside root, both cleaned.
func Within(root, path string) bool {
	root = filepath.Clean(strings.TrimSpace(root))
	path = filepath.Clean(strings.TrimSpace(path))
	if root == "" || root == "." || root == "/" || !filepath.IsAbs(root) {
		return false
	}
	return strings.HasPrefix(path, root+string(filepath.Separator))
}

// ErrNoItem is the answer for an item there is not.
var ErrNoItem = errors.New("no such item")

// Unplaced says why an item has no folder in the tree.
type Unplaced struct{ Reason string }

func (e *Unplaced) Error() string { return e.Reason }

// notPlaced reports whether err is PlaceOf's word that an item has no folder
// in the tree (Unplaced, ErrNoItem), not an error of the catalog's (a context
// that ended among them).
func notPlaced(err error) bool {
	var u *Unplaced
	return errors.As(err, &u) || errors.Is(err, ErrNoItem)
}

// Place is what puts an item in the tree: its id and type, and an episode's
// series.
type Place struct {
	ID, Type string
	SeriesID string // an episode's series
	// Storage is the id of the storage it is kept on, "" for the first one. An
	// episode's may be another than its series'.
	Storage string
}

// PlaceOf reads where the item id goes in the tree: a movie, a series, or an
// episode of a series, under its season maybe. Anything else is Unplaced, an
// item there is not ErrNoItem.
func PlaceOf(ctx context.Context, q Querier, id string) (Place, error) {
	var pl Place
	var parent, parentType, grandparent, grandType *string
	err := q.QueryRow(ctx, `SELECT i.id, i.type, COALESCE(`+store.StorageIDSQL("i")+`, ''), p.id, p.type, g.id, g.type
		FROM com_nalet_katalog_items i
		LEFT JOIN com_nalet_katalog_items p ON p.id = i.parent_id
		LEFT JOIN com_nalet_katalog_items g ON g.id = p.parent_id
		WHERE i.id = $1`, id).Scan(&pl.ID, &pl.Type, &pl.Storage, &parent, &parentType, &grandparent, &grandType)
	if errors.Is(err, pgx.ErrNoRows) {
		return pl, ErrNoItem
	}
	if err != nil {
		return pl, err
	}
	pl.Type = strings.ToLower(strings.TrimSpace(pl.Type))
	switch pl.Type {
	case "movie", "series":
	case "episode":
		switch {
		case parent != nil && strings.EqualFold(deref(parentType), "series"):
			pl.SeriesID = *parent
		case grandparent != nil && strings.EqualFold(deref(grandType), "series"):
			pl.SeriesID = *grandparent
		case parent == nil:
			return pl, &Unplaced{Reason: "an episode needs its series before it is recorded"}
		default:
			return pl, &Unplaced{Reason: fmt.Sprintf("an episode is recorded in its series' folder, and its parent %s "+
				"(a %s) is no series nor a season of one", *parent, deref(parentType))}
		}
	default:
		return pl, &Unplaced{Reason: fmt.Sprintf("a %s is not recorded in the library: only a movie, a series and an episode are",
			pl.Type)}
	}
	if !ValidID(pl.ID) || (pl.SeriesID != "" && !ValidID(pl.SeriesID)) {
		return pl, &Unplaced{Reason: fmt.Sprintf("item %s is not recorded: the library names a folder by a lower-case UUID", pl.ID)}
	}
	return pl, nil
}

// ItemDir is the folder of the item pl places, on its storage.
func (p Paths) ItemDir(pl Place) string {
	p = p.Of(pl)
	switch pl.Type {
	case "movie":
		return p.MovieDir(pl.ID)
	case "series":
		return p.SeriesDir(pl.ID)
	}
	return p.EpisodeDir(pl.SeriesID, pl.ID)
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
