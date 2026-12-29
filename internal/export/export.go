// Package export gives a title back as one file (L.C17): a movie, or an
// episode, as a Matroska file joined from the package it plays, nothing encoded
// again, or as its original while there is one. A season or a series is no one
// file.
package export

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/mediatool"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// Source is what an export is made from.
type Source string

const (
	FromPackage  Source = "package"
	FromOriginal Source = "original"
)

// The limits of an export: the joins that run at a time in one instance, how
// long a join's reader may take nothing, and how long a ticket starts a
// download.
const (
	Joins      = 2
	Idle       = 5 * time.Minute
	TicketLife = 60 * time.Second
	RetryAfter = 60 // seconds, of a refused third join
)

// Refusal is why an export is refused: the route answers Status with the
// sentence and the code, GraphQL an error with the code in its extensions.
type Refusal struct {
	Status  int
	Code    string
	Message string
}

func (r *Refusal) Error() string { return r.Message }

// Extensions are the GraphQL error's extensions.
func (r *Refusal) Extensions() map[string]any { return map[string]any{"code": r.Code} }

var (
	notOneFile = &Refusal{http.StatusBadRequest, "EXPORT_NOT_ONE_FILE",
		"A show is not one file. Export its episodes one by one."}
	noPackage = &Refusal{http.StatusConflict, "EXPORT_NO_PACKAGE",
		"This title has no package yet. Take its original instead."}
	noOriginal = &Refusal{http.StatusConflict, "EXPORT_NO_ORIGINAL",
		"This title's original is no longer kept. Take the file made from its package."}
	incomplete = &Refusal{http.StatusConflict, "EXPORT_PACKAGE_INCOMPLETE",
		"This title's package is being made or is not whole. Try again once it is ready."}
	busy        = &Refusal{http.StatusTooManyRequests, "EXPORT_BUSY", "Two exports are running. Try again in a minute."}
	unavailable = &Refusal{http.StatusServiceUnavailable, "EXPORT_UNAVAILABLE",
		"This installation's catalog can't join a package into a file."}
)

func notFound(id string) *Refusal {
	return &Refusal{http.StatusNotFound, "NOT_FOUND", "unknown item: " + id}
}

// Service makes the exports of one instance.
type Service struct {
	store *store.Store
	cfg   config.Config
	slots chan struct{}
	// stopping ends when the service stops, and with it every join.
	stopping context.Context
	stop     context.CancelFunc

	// Idle is how long a join's reader may take nothing (Idle).
	Idle time.Duration
	// Now is the clock the tickets go by.
	Now func() time.Time
	// Log takes what became of each export.
	Log func(Entry)
}

// Entry is an export in the service's log: who, which title, from what, how
// many bytes, and how it ended.
type Entry struct {
	Actor, ItemID, Name string
	Source              Source
	Bytes               int64
	End                 string
}

// New is the exports of the catalog st as cfg configures it.
func New(st *store.Store, cfg config.Config) *Service {
	stopping, stop := context.WithCancel(context.Background())
	return &Service{store: st, cfg: cfg, slots: make(chan struct{}, Joins), stopping: stopping, stop: stop,
		Idle: Idle, Now: time.Now,
		Log: func(e Entry) {
			log.Printf("export: by %s of item %s (%q) from its %s: %d bytes, %s",
				e.Actor, e.ItemID, e.Name, e.Source, e.Bytes, e.End)
		}}
}

// Take takes one of the joins that may run; release gives it back. It is
// refused while Joins run.
func (s *Service) Take() (release func(), err error) {
	select {
	case s.slots <- struct{}{}:
		return func() { <-s.slots }, nil
	default:
		return nil, busy
	}
}

// Reading notes that an export reads the files of the title itemID until over is
// called: a folder the title left when it moved to another storage stays as long
// (L.C27). It is said before the title's files are asked for, and again each
// minute; with one storage nothing moves, and nothing is said.
func (s *Service) Reading(ctx context.Context, itemID string) (over func(), err error) {
	if !s.cfg.Storages.Several() {
		return func() {}, nil
	}
	ctx, id := context.WithoutCancel(ctx), rand.Text()
	if err := s.store.ExportRuns(ctx, id, itemID); err != nil {
		return nil, err
	}
	ended := make(chan struct{})
	go func() {
		each := time.NewTicker(time.Minute)
		defer each.Stop()
		for {
			select {
			case <-ended:
				if err := s.store.ExportOver(ctx, id); err != nil {
					log.Printf("export: %v", err)
				}
				return
			case <-each.C:
				if err := s.store.ExportRuns(ctx, id, itemID); err != nil {
					log.Printf("export: %v", err)
				}
			}
		}
	}()
	return sync.OnceFunc(func() { close(ended) }), nil
}

// Stopping ends when the service stops: whoever runs a join breaks it off then.
func (s *Service) Stopping() context.Context { return s.stopping }

// Stop breaks off the joins that run, and waits until they are, or ctx ends;
// none is started afterwards. The service stops only after it: a process that
// ends with a join running closes an HTTP/1.0 connection as a whole answer's
// is closed.
func (s *Service) Stop(ctx context.Context) {
	s.stop()
	for range Joins { // every turn taken: no join runs, and none will
		select {
		case s.slots <- struct{}{}:
		case <-ctx.Done():
			return
		}
	}
}

// Running is how many joins run.
func (s *Service) Running() int { return len(s.slots) }

// Title is what an export is of: a movie, or an episode, of a file of several
// episodes the first one.
type Title struct {
	// ItemID is the title the file is of.
	ItemID string
	// Name is the file's name without its extension.
	Name string
	// Heading is the title the file says of itself.
	Heading string
}

// Title reads the title the export of the item id is of. A season and a series
// are refused (EXPORT_NOT_ONE_FILE), and what is no title is not found.
func (s *Service) Title(ctx context.Context, id string) (Title, error) {
	var t Title
	var kind, title string
	var year, season, episode *int
	var holder *string
	read := func(id string) error {
		return s.store.Pool().QueryRow(ctx, `SELECT id, lower(btrim(COALESCE(type, ''))), title, year, seasonnumber,
			episodenumber, coveredby FROM com_nalet_katalog_items WHERE id = $1`, id).
			Scan(&t.ItemID, &kind, &title, &year, &season, &episode, &holder)
	}
	err := read(id)
	if err == nil && kind == "episode" && holder != nil && *holder != "" {
		err = read(*holder)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return t, notFound(id)
	}
	if err != nil {
		return t, err
	}
	switch kind {
	case "movie":
		t.Heading, t.Name = title, title
		if year != nil && *year > 0 {
			t.Heading = fmt.Sprintf("%s (%d)", title, *year)
			t.Name = t.Heading
		}
	case "episode":
		var show *string
		err := s.store.Pool().QueryRow(ctx, `SELECT COALESCE(
				CASE WHEN lower(p.type) = 'series' THEN p.title END, CASE WHEN lower(g.type) = 'series' THEN g.title END)
			FROM com_nalet_katalog_items i
			LEFT JOIN com_nalet_katalog_items p ON p.id = i.parent_id
			LEFT JOIN com_nalet_katalog_items g ON g.id = p.parent_id
			WHERE i.id = $1`, t.ItemID).Scan(&show)
		if err != nil {
			return t, err
		}
		var last *int
		err = s.store.Pool().QueryRow(ctx, `SELECT max(episodenumber) FROM com_nalet_katalog_items
			WHERE coveredby = $1 AND seasonnumber IS NOT DISTINCT FROM $2`, t.ItemID, season).Scan(&last)
		if err != nil {
			return t, err
		}
		var number string
		if season != nil && episode != nil {
			number = fmt.Sprintf("S%02dE%02d", *season, *episode)
		}
		var several bool
		if number != "" && last != nil && *last > *episode {
			number, several = fmt.Sprintf("%s-E%02d", number, *last), true
		}
		name := title
		if several { // a file of several episodes is named by their numbers
			name = ""
		}
		var showName string
		if show != nil {
			showName = *show
		}
		t.Heading = join(" ", showName, number, name)
		t.Name = join(" - ", showName, number, name)
	case "series", "season":
		return t, notOneFile
	default:
		return t, notFound(id)
	}
	if t.Name = FileName(t.Name); t.Name == "" {
		t.Name = t.ItemID
	}
	return t, nil
}

func join(sep string, parts ...string) string {
	var out []string
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, sep)
}

// nameBytes is how long a file's name may be before its extension.
const nameBytes = 200

// FileName is name as a file may be named: the characters / \ : * ? " < > |
// and control characters become a space, runs of spaces one space, and it is
// cut to 200 bytes.
func FileName(name string) string {
	name = strings.Map(func(r rune) rune {
		if strings.ContainsRune(`/\:*?"<>|`, r) || unicode.IsControl(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(name, " "))
	name = strings.Join(strings.FieldsFunc(name, func(r rune) bool { return r == ' ' }), " ")
	if len(name) > nameBytes {
		cut := nameBytes
		for !utf8.RuneStart(name[cut]) {
			cut--
		}
		name = strings.TrimRight(name[:cut], " ")
	}
	return name
}

// Original is a title's original as an export gives it.
type Original struct {
	Path, Ext string
	Size      int64
}

// Original is the original of the title id, while there is one
// (EXPORT_NO_ORIGINAL otherwise).
func (s *Service) Original(ctx context.Context, id string) (*Original, error) {
	of, err := library.OriginalOf(ctx, s.store.Pool(), id)
	if err != nil {
		return nil, err
	}
	if of.Gone() {
		return nil, noOriginal
	}
	var path string
	err = s.store.Pool().QueryRow(ctx, `SELECT path FROM com_nalet_katalog_playbackassets
		WHERE item_id = $1 AND COALESCE(kind, 'primary') = 'primary' ORDER BY isprimary DESC NULLS LAST, path LIMIT 1`, id).
		Scan(&path)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, noOriginal
	}
	if err != nil {
		return nil, err
	}
	fi, err := storage.Stat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return nil, noOriginal
	}
	return &Original{Path: path, Ext: filepath.Ext(path), Size: fi.Size()}, nil
}

// Options are what can be had of a title.
type Options struct {
	Title Title
	// Package is the package the title plays, nil when none could be read;
	// PackageRefused says why it can't be had, nil when it can.
	Package        *Plan
	PackageRefused *Refusal
	Original       *Original
	// OriginalRefused says why the original can't be had, nil when it can.
	OriginalRefused *Refusal
	// Lacks are the deletion gate's names of what the package lacks against
	// the original; nil where the library keeps no record of the title.
	Lacks []string
}

// Options reads what can be had of the item id.
func (s *Service) Options(ctx context.Context, id string) (*Options, error) {
	t, err := s.Title(ctx, id)
	if err != nil {
		return nil, err
	}
	o := &Options{Title: t}
	plan, err := s.plan(ctx, t)
	if o.PackageRefused, err = refusalOf(err); err != nil {
		return nil, err
	}
	o.Package = plan
	if _, ok := mediatool.Find(); !ok {
		o.PackageRefused = unavailable
	}
	o.Original, err = s.Original(ctx, t.ItemID)
	if o.OriginalRefused, err = refusalOf(err); err != nil {
		return nil, err
	}
	o.Lacks = s.lacks(ctx, t.ItemID)
	return o, nil
}

func refusalOf(err error) (*Refusal, error) {
	var r *Refusal
	if errors.As(err, &r) {
		return r, nil
	}
	return nil, err
}

// Plan reads the package of the title t to be joined, refused while there is
// no media tool to join it with (EXPORT_UNAVAILABLE), while it has none
// (EXPORT_NO_PACKAGE) and while it is not whole (EXPORT_PACKAGE_INCOMPLETE).
func (s *Service) Plan(ctx context.Context, t Title) (*Plan, error) {
	tool, ok := mediatool.Find()
	if !ok {
		return nil, unavailable
	}
	p, err := s.plan(ctx, t)
	if err != nil {
		return nil, err
	}
	p.tool = tool
	return p, nil
}

// lacks is what the deletion gate names of the version the title plays against
// its originals, from the library's records; nil where the library keeps none,
// or they can't tell.
func (s *Service) lacks(ctx context.Context, id string) []string {
	v, err := library.Current(ctx, s.store.Pool(), id)
	if err != nil || v == nil || len(v.SourceIDs) == 0 {
		return nil
	}
	place, err := library.PlaceOf(ctx, s.store.Pool(), id)
	if err != nil {
		return nil
	}
	dir := library.PathsOf(s.cfg).ItemDir(place)
	for _, source := range v.SourceIDs {
		if _, err := storage.Stat(filepath.Join(library.SourceDir(dir, source), "source.json")); err != nil {
			return nil
		}
	}
	gate, err := library.ReadGate(dir, v.ID, v.SourceIDs...)
	if err != nil || (gate.Unknown != "" && len(gate.Lost) == 0) {
		return nil
	}
	return append([]string{}, gate.Lost...)
}
