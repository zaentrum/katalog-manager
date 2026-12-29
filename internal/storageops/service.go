// Package storageops is what is done with the storages titles are kept on
// (changes L.C20 to L.C22 of the specification): a mounted volume is made one,
// changed and taken out, a file that arrives gets its place, and a title that
// is worked on its room.
//
// The storages are the catalog's rows (store.Storages); this service holds them
// in the configuration's Set (config.Config.Storages), by which every path of a
// title is worked out. No disk is asked while a transaction is open.
package storageops

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"path/filepath"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// How much of a storage stays free unless an admin says otherwise, in per cent:
// the first one may be nearly full already when a second is made.
const (
	leaveFree      = 5
	leaveFreeFirst = 1
)

// Service is the operations on the storages.
type Service struct {
	st  *store.Store
	cfg config.Config
	set *storage.Set
	// changing is held while this process makes, changes or takes out one.
	changing sync.Mutex
	// limit is how long trying a volume, or writing its mark, may take.
	limit time.Duration
}

// New is the operations on the storages of cfg.
func New(st *store.Store, cfg config.Config) *Service {
	return &Service{st: st, cfg: cfg, set: cfg.Storages, limit: storage.Answer}
}

// Load reads the storages the catalog has into the set. A storage whose volume
// is not mounted here is one all the same, and away.
func (s *Service) Load(ctx context.Context) error {
	if s.set == nil {
		return nil
	}
	rows, err := s.st.Storages(ctx)
	if err != nil {
		return fmt.Errorf("the storages could not be read: %w", err)
	}
	if len(rows) == 0 {
		s.set.Put("", nil)
		return nil
	}
	platform, err := s.st.PlatformID(ctx)
	if err != nil {
		return fmt.Errorf("the platform's id could not be read: %w", err)
	}
	all := make([]storage.Storage, 0, len(rows))
	for _, r := range rows {
		all = append(all, storage.Storage{ID: r.ID, Name: r.Name, Root: s.rootOf(r.Name), NewTitles: r.NewTitles,
			LeaveFree: r.LeaveFree, WhenFull: r.WhenFull, FinishedTo: r.FinishedTo})
	}
	first := s.cfg.Roots(true)
	s.set.Put(platform, all, s.cfg.Share, first.Work, first.Arrivals, first.Extras)
	for _, r := range rows {
		s.set.ByID(r.ID).Keep(storage.State{Word: r.State, Since: r.Since, Size: r.Size, Free: r.Free})
	}
	return nil
}

// rootOf is the top of the storage of the name: the library's root for the
// first one, and for a further one the folder its volume is mounted at, or
// would be.
func (s *Service) rootOf(name string) string {
	if name == storage.First {
		return filepath.Clean(s.cfg.Roots(true).Library)
	}
	return s.cfg.VolumeRoot(name)
}

// Shown is a storage as it is answered; Fields is false with one storage, which
// has none.
type Shown struct {
	storage.Storage
	Fields bool
	State  storage.State
	Use    store.StorageUse
	// Passing is how many of its titles are still to go to the storage its finished
	// ones go to, and how many stay; nil while they all stay.
	Passing *store.Passing
}

// List is every storage: with one, that one, asked for its room now.
func (s *Service) List(ctx context.Context) ([]Shown, error) {
	all := s.set.All()
	if len(all) == 0 {
		one := Shown{Storage: storage.Storage{Name: storage.First, Root: s.rootOf(storage.First)}}
		_ = storage.Within(s.limit, one.Root, func() error {
			size, free, err := storage.Measure(one.Root)
			one.State = storage.State{Size: size, Free: free}
			return err
		})
		uses, err := s.st.StorageUses(ctx, "")
		one.Use = uses[""]
		return []Shown{one}, err
	}
	s.set.AskAll(ctx)
	uses, err := s.st.StorageUses(ctx, all[0].ID)
	if err != nil {
		return nil, err
	}
	out := make([]Shown, 0, len(all))
	for _, d := range all {
		out = append(out, s.shown(d, uses))
	}
	return out, s.passing(ctx, out)
}

// passing notes of each of the storages that passes its titles on how many are to go.
func (s *Service) passing(ctx context.Context, all []Shown) error {
	var keys []string
	for _, d := range all {
		if d.PassesOn() {
			keys = append(keys, d.Key())
		}
	}
	if len(keys) == 0 {
		return nil
	}
	of, err := s.st.PassingOn(ctx, keys)
	if err != nil {
		return err
	}
	for i, d := range all {
		if d.PassesOn() {
			n := of[d.Key()]
			all[i].Passing = &n
		}
	}
	return nil
}

func (s *Service) shown(d *storage.Disk, uses map[string]store.StorageUse) Shown {
	is := d.State()
	is.Word = d.WordOf(is)
	return Shown{Storage: d.Storage, Fields: true, State: is, Use: uses[d.ID]}
}

// one is the storage of the name as it is answered.
func (s *Service) one(ctx context.Context, name string) (*Shown, error) {
	all, err := s.List(ctx)
	if err != nil {
		return nil, err
	}
	for i := range all {
		if all[i].Name == name {
			return &all[i], nil
		}
	}
	return nil, notFound(name)
}

func notFound(name string) error {
	return &storage.Refused{Status: 404, Code: storage.RefusedNotFound, Message: "unknown storage: " + name}
}

func badInput(why string) error {
	return &storage.Refused{Status: 400, Code: storage.RefusedBadInput, Message: why}
}

// checkLeaveFree refuses a share to leave free that is none.
func checkLeaveFree(n *int) error {
	if n != nil && (*n < 1 || *n > 50) {
		return badInput("leaveFree is a number from 1 to 50, in per cent.")
	}
	return nil
}

// ready refuses a change where the catalog can keep no storage.
func (s *Service) ready(ctx context.Context) error {
	ok, err := s.st.StoragesReady(ctx)
	if err != nil {
		return err
	}
	if !ok || s.set == nil {
		return storage.Refuse(storage.RefusedUnavailable)
	}
	return nil
}

// Add makes the mounted volume a storage: it is tried, marked, and kept. It
// takes no new title yet. A volume that bears this platform's mark under its
// own name is the storage it was. The first storage gets its row and its mark
// with it, once some title's folder was met there.
func (s *Service) Add(ctx context.Context, volume string, leave *int, by string) (*Shown, error) {
	if err := s.ready(ctx); err != nil {
		return nil, err
	}
	if err := checkLeaveFree(leave); err != nil {
		return nil, err
	}
	s.changing.Lock()
	defer s.changing.Unlock()
	if err := s.Load(ctx); err != nil {
		return nil, err
	}
	if volume == storage.First || s.set.Named(volume) != nil {
		return nil, storage.Refuse(storage.RefusedInUse)
	}
	root := s.cfg.LibraryVolumes[volume]
	if root == "" {
		return nil, storage.Refuse(storage.RefusedVolumeUnknown)
	}
	set, err := library.ReadSettings(ctx, s.st.Pool())
	if err != nil {
		return nil, err
	}
	if !set.V2() {
		return nil, storage.Refuse(storage.RefusedLayoutLegacy)
	}
	if err := s.unused(ctx, volume, root); err != nil {
		return nil, err
	}
	platform, err := s.st.PlatformID(ctx)
	if err != nil {
		return nil, err
	}

	first := storage.Mark{Platform: platform, Storage: storage.NewID(), Name: storage.First}
	mark := storage.Mark{Platform: platform, Storage: storage.NewID(), Name: volume}
	media := s.rootOf(storage.First)
	if d := s.set.Named(storage.First); d != nil {
		first = d.Mark()
		if err := d.Ask(ctx); err != nil {
			return nil, refusedAway(err, storage.First)
		}
	} else if err := s.meetsTitles(ctx); err != nil {
		return nil, err
	}
	others := []string{media}
	for _, d := range s.set.All() {
		if d.Root != media && d.Connected() == nil {
			others = append(others, d.Root)
		}
	}
	// The mark is looked at before anything is written: another platform's
	// volume is left as it is.
	err = storage.Within(s.limit, root, func() error {
		was, err := storage.ReadMark(root)
		if err == nil && (was.Platform != platform || was.Name != volume) {
			return storage.Refuse(storage.RefusedMarked)
		}
		if err == nil {
			mark = was
		} else if !library.NotThere(err) {
			return &storage.Unfit{Why: storage.CantWrite, Err: err}
		}
		return storage.Try(root, others...)
	})
	if err != nil {
		return nil, refusedVolume(volume, err)
	}
	// The first storage's mark, then the volume's: a volume that is marked, and
	// kept by no row, is taken up as it is the next time.
	for _, at := range []struct {
		root string
		mark *storage.Mark
	}{{media, &first}, {root, &mark}} {
		wrote := make(chan storage.Mark, 1)
		want := *at.mark
		err := storage.Within(s.limit, at.root, func() error {
			got, err := storage.WriteMark(at.root, want)
			wrote <- got
			return err
		})
		if err != nil {
			log.Printf("storages: the mark of %s could not be written: %v", want.Name, err)
			if want.Name == storage.First {
				return nil, storage.RefuseAway(storage.First)
			}
			return nil, storage.RefuseUnfit(storage.CantWrite)
		}
		got := <-wrote
		if got.Platform != platform || got.Name != want.Name {
			return nil, storage.Refuse(storage.RefusedMarked)
		}
		*at.mark = got
	}
	row := store.StorageRow{ID: mark.Storage, Name: volume, LeaveFree: leaveFree, WhenFull: storage.Wait}
	if leave != nil {
		row.LeaveFree = *leave
	}
	made, err := s.st.AddStorage(ctx, store.StorageRow{ID: first.Storage, Name: storage.First, LeaveFree: leaveFreeFirst,
		WhenFull: storage.Wait}, row, by)
	if err != nil {
		return nil, unavailable(err)
	}
	if !made {
		return nil, storage.Refuse(storage.RefusedInUse)
	}
	log.Printf("storages: the volume %s is a storage (%s), made by %s", volume, mark.Storage, by)
	if err := s.Load(ctx); err != nil {
		return nil, err
	}
	return s.one(ctx, volume)
}

// unused refuses the volume while a library has a folder on it, while the
// catalog knows a file on it, and where it lies in or holds a place of the
// platform's own.
func (s *Service) unused(ctx context.Context, volume, root string) error {
	added, err := store.AddedFolders(ctx, s.st.Pool())
	if err != nil {
		return err
	}
	for _, f := range added {
		if f.Volume == volume {
			return storage.Refuse(storage.RefusedInUse)
		}
	}
	r := s.cfg.Roots(true)
	places := []string{s.cfg.Share, s.cfg.NFSRoot, s.cfg.PackagesRoot, r.Library, r.Work, r.Arrivals, r.Extras}
	for _, d := range s.set.All() {
		places = append(places, d.Root)
	}
	for name, at := range s.cfg.LibraryVolumes {
		if name != volume {
			places = append(places, at)
		}
	}
	for _, at := range places {
		if at != "" && (filepath.Clean(at) == root || library.Within(at, root) || library.Within(root, at)) {
			return storage.Refuse(storage.RefusedInUse)
		}
	}
	some, err := library.KnowsFilesIn(ctx, s.st.Pool(), root)
	if err != nil {
		return err
	}
	if some {
		return storage.Refuse(storage.RefusedInUse)
	}
	return nil
}

// meetsTitles refuses to mark the first storage while none of its titles'
// folders is there, though the catalog has some: its volume may be away, or be
// another.
func (s *Service) meetsTitles(ctx context.Context) error {
	some, err := library.RecordedTitles(ctx, s.st.Pool(), 20)
	if err != nil || len(some) == 0 {
		return err
	}
	p := library.PathsOf(s.cfg)
	err = storage.Within(s.limit, p.Root, func() error {
		for _, pl := range some {
			if there, err := library.IsFolder(p.ItemDir(pl)); err != nil || there {
				return err
			}
		}
		return fs.ErrNotExist
	})
	if err != nil {
		log.Printf("storages: the first storage is not marked, as no folder of its titles is met on it: %v", err)
		return storage.RefuseAway(storage.First)
	}
	return nil
}

// refusedVolume is why the volume can't be a storage, as it is answered.
func refusedVolume(volume string, err error) error {
	var no *storage.Refused
	var unfit *storage.Unfit
	switch {
	case errors.As(err, &no):
		return no
	case errors.Is(err, storage.ErrNotMounted):
		return storage.Refuse(storage.RefusedVolumeUnknown)
	case errors.Is(err, storage.ErrSameVolume):
		return storage.Refuse(storage.RefusedInUse)
	case errors.As(err, &unfit):
		log.Printf("storages: the volume %s: %v", volume, err)
		return storage.RefuseUnfit(unfit.Why)
	}
	log.Printf("storages: the volume %s: %v", volume, err)
	return storage.RefuseUnfit(storage.CantWrite)
}

// refusedAway is err as it is answered where the storage of the name is away.
func refusedAway(err error, name string) error {
	var away *storage.Away
	if errors.As(err, &away) {
		return storage.RefuseAway(name)
	}
	return err
}

func unavailable(err error) error {
	if errors.Is(err, store.ErrNoStorages) {
		return storage.Refuse(storage.RefusedUnavailable)
	}
	return err
}

// Update changes the storage of the name. New titles go to a storage that is
// there alone.
func (s *Service) Update(ctx context.Context, name string, c store.StorageChange, by string) (*Shown, error) {
	if err := s.ready(ctx); err != nil {
		return nil, err
	}
	if err := checkLeaveFree(c.LeaveFree); err != nil {
		return nil, err
	}
	s.changing.Lock()
	defer s.changing.Unlock()
	if err := s.Load(ctx); err != nil {
		return nil, err
	}
	d := s.set.Named(name)
	if d == nil {
		return nil, notFound(name)
	}
	if c.WhenFull != nil && *c.WhenFull != storage.Wait && (*c.WhenFull == name || s.set.Named(*c.WhenFull) == nil) {
		return nil, notFound(*c.WhenFull)
	}
	was := d.FinishedTo
	if err := s.mayPassOn(d, c.FinishedTo); err != nil {
		return nil, err
	}
	if err := d.Ask(ctx); err != nil && c.NewTitles {
		return nil, refusedAway(err, name)
	}
	switch err := s.st.UpdateStorage(ctx, name, c); {
	case errors.Is(err, store.ErrNoStorage): // it, or one of those it names, was taken out a moment ago
		return nil, notFound(name)
	case err != nil:
		return nil, unavailable(err)
	}
	if c.FinishedTo == nil || c.NewTitles || c.LeaveFree != nil || c.WhenFull != nil {
		log.Printf("storages: %s changed by %s", name, by)
	}
	if err := s.Load(ctx); err != nil {
		return nil, err
	}
	is, err := s.one(ctx, name)
	if err == nil && c.FinishedTo != nil {
		var n int32
		if is.Passing != nil {
			n = is.Passing.ToGo
		}
		log.Printf("storages: the finished titles of %s: from %q to %q by %s, %d titles to go", name, was, *c.FinishedTo, by, n)
	}
	return is, err
}

// mayPassOn refuses to have the finished titles of the storage d go to the one named
// to, nil for no change: one there is not, itself, one that passes its own on, and any
// while another storage's go to d.
func (s *Service) mayPassOn(d *storage.Disk, to *string) error {
	if to == nil || *to == storage.Stay {
		return nil
	}
	other := s.set.Named(*to)
	if other == nil || other == d {
		return notFound(*to)
	}
	if other.PassesOn() {
		return storage.RefusePassesOn(other.Name, other.FinishedTo)
	}
	for _, o := range s.set.All() {
		if o.FinishedTo == d.Name {
			return storage.RefusePassesOn(o.Name, d.Name)
		}
	}
	return nil
}

// PassPlan is what a storage's finished titles going to the storage To would come to:
// how many titles lie on it, how much is on record of them, what is free on To, and
// whether they fit there beside what is promised and what it leaves free. All that
// aren't finished yet are among them: they go too, later.
type PassPlan struct {
	To          string
	Titles      int32
	Bytes, Free int64
	Fits        bool
}

// PassPlan is what Update with FinishedTo to would come to, and refuses what that does;
// nil for storage.Stay, by which nothing goes.
func (s *Service) PassPlan(ctx context.Context, name, to string) (*PassPlan, error) {
	d := s.set.Named(name)
	if d == nil {
		return nil, notFound(name)
	}
	if err := s.mayPassOn(d, &to); err != nil || to == storage.Stay {
		return nil, err
	}
	n, bytes, err := s.st.TitlesBytes(ctx, d.Key())
	if err != nil {
		return nil, err
	}
	uses, err := s.st.StorageUses(ctx, s.set.All()[0].ID)
	if err != nil {
		return nil, err
	}
	other := s.set.Named(to)
	if other == nil { // it was taken out a moment ago
		return nil, notFound(to)
	}
	return &PassPlan{To: to, Titles: n, Bytes: bytes, Free: other.State().Free, Fits: s.room(other, bytes)(uses[other.ID].Promised)}, nil
}

// Remove takes the storage of the name out, where no title lies on it, and its
// mark with it. Its folders and what else lies on the volume stay.
func (s *Service) Remove(ctx context.Context, name, by string) error {
	if err := s.ready(ctx); err != nil {
		return err
	}
	s.changing.Lock()
	defer s.changing.Unlock()
	if err := s.Load(ctx); err != nil {
		return err
	}
	d := s.set.Named(name)
	if d == nil {
		return notFound(name)
	}
	if d.IsFirst() {
		return storage.Refuse(storage.RefusedInUse)
	}
	if err := d.Ask(ctx); err != nil {
		return refusedAway(err, name)
	}
	var holds *store.StorageHolds
	switch err := s.st.RemoveStorage(ctx, name); {
	case errors.Is(err, store.ErrNoStorage):
		return notFound(name)
	case errors.As(err, &holds) && holds.Titles == 0:
		return storage.RefuseOnTheWay(holds.OnTheWay)
	case errors.As(err, &holds):
		return storage.RefuseHolds(holds.Titles)
	case err != nil:
		return unavailable(err)
	}
	log.Printf("storages: %s taken out by %s", name, by)
	mark := d.Mark()
	if err := storage.Within(s.limit, d.Root, func() error { return storage.RemoveMark(d.Root, mark) }); err != nil {
		// The volume is no storage any more; with its mark it is taken up as this
		// one again.
		log.Printf("storages: the mark of %s stays on its volume: %v", name, err)
	}
	return s.Load(ctx)
}

// ---- places and room ----

// What a file is for, that a place is asked for.
const (
	UseNew     = "new"
	UseReplace = "replace"
	UseExtra   = "extra"
)

// Wanted is a place asked for: for a file of Bytes of a new title of Kind, or of
// the title ItemID.
type Wanted struct {
	Kind, ItemID, Use string
	Bytes             int64
	Promise           bool   // false: to ask alone
	Renew             string // a place's id
	By                string
}

// place is the room w asks for on the storage of the id: three times the file,
// itself, what is encoded of it and its package.
func (w Wanted) place(storage string) store.StoragePlace {
	return store.StoragePlace{Storage: storage, ItemID: w.ItemID, AskedFor: w.Use, AskedBy: w.By, Bytes: 3 * w.Bytes}
}

// mostBytes is more than any file holds, and three times it is a number still.
const mostBytes = int64(1) << 60

// Place is where a file goes: on Storage into Folder; or what it Waits for
// (storage.WaitsNoRoom, storage.WaitsAway). ID is the promise's, "" where none
// was made. With one storage it is the folder alone.
type Place struct {
	ID, Storage, Folder, Waits string
}

// kinds are the titles a file is of.
var kinds = map[string]bool{"movie": true, "series": true, "episode": true, "track": true, "album": true, "artist": true}

// TakePlace says where a file goes, and promises the room it and what is made
// of it need: on its title's storage, or, of a new title, on the one for new
// titles, and while that is full where its whenFull says.
func (s *Service) TakePlace(ctx context.Context, w Wanted) (*Place, error) {
	switch {
	case w.Use != UseNew && w.Use != UseReplace && w.Use != UseExtra:
		return nil, badInput("use is new, replace or extra.")
	case w.Bytes < 0 || w.Bytes > mostBytes:
		return nil, badInput("bytes is the file's size.")
	case w.ItemID == "" && !kinds[w.Kind]:
		return nil, badInput("Name the kind of the file, or the title it is of.")
	case w.ItemID == "" && w.Use != UseNew:
		return nil, badInput("A file that replaces another, and an extra, name their title.")
	}
	var on string
	if w.ItemID != "" {
		var there bool
		if err := s.st.Pool().QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_items WHERE id = $1)`, w.ItemID).
			Scan(&there); err != nil {
			return nil, err
		} else if !there {
			return nil, &storage.Refused{Status: 404, Code: storage.RefusedNotFound, Message: "unknown item: " + w.ItemID}
		}
		var err error
		if on, err = store.StorageOf(ctx, s.st.Pool(), w.ItemID); err != nil {
			return nil, err
		}
	}
	p, err := s.folders(ctx)
	if err != nil {
		return nil, err
	}
	if !s.set.Several() {
		if on != "" {
			return &Place{Waits: storage.WaitsAway}, nil // this instance does not know it yet
		}
		return &Place{Folder: folderFor(p, w.Use)}, nil
	}
	d := s.set.ByID(on)
	if w.ItemID == "" {
		d = s.forNew()
		// A place asked for again stays on its storage while that has the room: a
		// part of the file may lie there.
		had, err := s.st.PlaceStorage(ctx, w.place(""), w.Renew)
		if err != nil {
			return nil, err
		}
		if at := s.set.ByID(had); had != "" && at != nil && at != d {
			if got, err := s.placeOn(ctx, at, w); err != nil || got.Waits != storage.WaitsNoRoom {
				return got, err
			}
		}
	}
	if d == nil {
		return &Place{Waits: storage.WaitsAway}, nil
	}
	got, err := s.placeOn(ctx, d, w)
	if err != nil || got.Waits != storage.WaitsNoRoom || w.ItemID != "" {
		return got, err
	}
	if other := s.set.Named(d.WhenFull); d.WhenFull != storage.Wait && other != nil {
		return s.placeOn(ctx, other, w)
	}
	return got, nil
}

// forNew is the storage for new titles.
func (s *Service) forNew() *storage.Disk {
	for _, d := range s.set.All() {
		if d.NewTitles {
			return d
		}
	}
	return nil
}

// folders are the library's paths, those of the layout legacy with it.
func (s *Service) folders(ctx context.Context) (library.Paths, error) {
	set, err := library.ReadSettings(ctx, s.st.Pool())
	if err != nil {
		return library.Paths{}, err
	}
	p := library.PathsOf(s.cfg)
	if !set.V2() {
		p.Arrivals, p.Work, p.Extras = s.cfg.NFSRoot, "", s.cfg.Roots(false).Extras
	}
	return p, nil
}

// folderFor is the folder of p a file goes to for its use.
func folderFor(p library.Paths, use string) string {
	switch {
	case use == UseExtra:
		return p.Extras
	case use == UseReplace && p.Work != "":
		return p.ReplaceDir()
	}
	return p.Arrivals
}

func (s *Service) placeOn(ctx context.Context, d *storage.Disk, w Wanted) (*Place, error) {
	out := &Place{Storage: d.Name, Folder: folderFor(library.PathsOf(s.cfg).On(d), w.Use)}
	if err := d.Ask(ctx); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return &Place{Storage: d.Name, Waits: storage.WaitsAway}, nil
	}
	id, fits, err := s.st.Promise(ctx, w.place(d.ID), w.Renew, w.Promise, s.room(d, 3*w.Bytes))
	if err != nil {
		return nil, err
	}
	if !fits {
		return &Place{Storage: d.Name, Waits: storage.WaitsNoRoom}, nil
	}
	out.ID = id
	return out, nil
}

// room is whether the storage has room for needs bytes more, with what is
// promised on it, as it was when it was asked last.
func (s *Service) room(d *storage.Disk, needs int64) func(promised int64) bool {
	is := d.State()
	return func(promised int64) bool {
		return is.Free-promised-needs >= storage.LeftFree(d.LeaveFree, is.Size)
	}
}

// Taken gives the title item, whose file at path of bytes was handed over in
// tx, the place that was asked for it: it holds what the title needs from here
// on, twice the file. extra is the extra the file is, "" for none.
func (s *Service) Taken(ctx context.Context, tx pgx.Tx, use, item, extra, path, by string, bytes int64) error {
	return Taken(ctx, tx, s.cfg, use, item, extra, path, by, bytes)
}

// Taken is Service.Taken for who has the configuration alone.
func Taken(ctx context.Context, tx pgx.Tx, cfg config.Config, use, item, extra, path, by string, bytes int64) error {
	d := cfg.Storages.Holding(path)
	if d == nil {
		return nil
	}
	return store.PlaceTaken(ctx, tx, store.StoragePlace{Storage: d.ID, ItemID: item, AskedFor: use, AskedBy: by, Bytes: 3 * bytes},
		extra, 2*bytes)
}

// TakenAgain is Taken of a new title's file that the title item plays already,
// as a scan came before the hand-over (store.PlaceTakenAgain).
func TakenAgain(ctx context.Context, tx pgx.Tx, cfg config.Config, item, path, by string, bytes int64) error {
	d := cfg.Storages.Holding(path)
	if d == nil {
		return nil
	}
	return store.PlaceTakenAgain(ctx, tx, store.StoragePlace{Storage: d.ID, ItemID: item, AskedFor: UseNew, AskedBy: by, Bytes: 3 * bytes},
		2*bytes)
}

// StepRoom asks for the room the next step of the title item needs, before a
// worker is given its folders: what it waits for, "" where it has it, and the
// step that waits. A transcode needs the hand-off and the package, twice the
// original, a package of an encode that is there the package alone. The
// analysis before those writes nothing, and a take-in moves the original within
// its storage: neither asks for room, and no step is named, only that the
// title's storage is away.
func (s *Service) StepRoom(ctx context.Context, item string) (step, waits string, err error) {
	if !s.set.Several() {
		return "", "", nil
	}
	var asks, encoded bool
	var bytes int64
	if err := s.st.Pool().QueryRow(ctx, `SELECT
			COALESCE(bool_or(step IN ('transcode', 'package') OR step = ANY($2::text[])), false)
				AND NOT COALESCE(bool_or(step = ANY($2::text[]) AND status IN ('pending', 'in_progress')
					OR step = 'takein' AND status IN ('pending', 'in_progress') OR step = 'package' AND ended), false),
			COALESCE(bool_or(step = 'transcode' AND ended), false),
			COALESCE((SELECT max(p.sizebytes) FROM com_nalet_katalog_playbackassets p WHERE p.item_id = $1
				AND COALESCE(p.kind, 'primary') <> 'packaged'), 0)::bigint
		FROM (SELECT step, status, status IN ('done', 'skipped', 'not_applicable') AS ended
			FROM com_nalet_katalog_itemprocessingsteps WHERE item_id = $1) s`, item, processing.AnalyzerSteps).
		Scan(&asks, &encoded, &bytes); err != nil {
		return "", "", err
	}
	if !asks {
		if _, err := s.askOf(ctx, item); library.StorageAway(err) != nil {
			return "", storage.WaitsAway, nil
		} else if err != nil {
			return "", "", err
		}
		return "", "", nil
	}
	if encoded {
		waits, err = s.roomFor(ctx, item, "", bytes)
		return "package", waits, err
	}
	waits, err = s.roomFor(ctx, item, "", 2*bytes)
	return "transcode", waits, err
}

// Waiting reports whether the storage of the title item was away when it was
// asked last. It asks none.
func (s *Service) Waiting(ctx context.Context, item string) (bool, error) {
	if !s.set.Several() {
		return false, nil
	}
	on, err := store.StorageOf(ctx, s.st.Pool(), item)
	if err != nil {
		return false, err
	}
	d := s.set.ByID(on)
	return d == nil || d.Connected() != nil, nil
}

// ExtraRoom is StepRoom of the title's extra, of bytes, encoded already or not.
func (s *Service) ExtraRoom(ctx context.Context, item, extra string, bytes int64, encoded bool) (waits string, err error) {
	if !s.set.Several() {
		return "", nil
	}
	if !encoded {
		bytes *= 2
	}
	return s.roomFor(ctx, item, store.ExtraPlace(extra), bytes)
}

// askOf asks the storage of the title item for its mark; an Away names it where
// it is away.
func (s *Service) askOf(ctx context.Context, item string) (*storage.Disk, error) {
	on, err := store.StorageOf(ctx, s.st.Pool(), item)
	if err != nil {
		return nil, err
	}
	d := s.set.ByID(on)
	if d == nil {
		return nil, &library.Away{Storage: on, Why: "no storage of the title's is known", Fix: "bring the storage back"}
	}
	if err := d.Ask(ctx); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	return d, nil
}

// roomFor promises the room that needs bytes on the storage of the title item,
// for what askedFor says: "" where it is there, else what it waits for. A
// title's step waits behind those that wait longer (store.WaitsBehind).
func (s *Service) roomFor(ctx context.Context, item, askedFor string, needs int64) (waits string, err error) {
	d, err := s.askOf(ctx, item)
	if library.StorageAway(err) != nil {
		return storage.WaitsAway, nil
	}
	if err != nil {
		return "", err
	}
	if askedFor == "" {
		if behind, err := s.st.WaitsBehind(ctx, item); err != nil {
			return "", err
		} else if behind {
			return storage.WaitsNoRoom, nil
		}
	}
	_, fits, err := s.st.Promise(ctx, store.StoragePlace{Storage: d.ID, ItemID: item, AskedFor: askedFor,
		AskedBy: "katalog-manager", Bytes: needs}, "", true, s.room(d, needs))
	if err != nil || fits {
		return "", err
	}
	return storage.WaitsNoRoom, nil
}
