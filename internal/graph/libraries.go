package graph

import (
	"context"
	"errors"
	"log"
	"net/http"
	"path/filepath"
	"strings"

	graphql "github.com/graph-gophers/graphql-go"

	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// The operations on libraries (change L.C3 of the specification): every one
// an admin's, and none deletes a title or a file.

// libraryRefusals are the sentences of the refusals (the specification's
// section Words), "{}" for what the refusal names, and the status a REST route
// would answer them with.
var libraryRefusals = map[string]struct {
	status   int
	sentence string
}{
	store.RefusedLibraryName:      {http.StatusBadRequest, "Give the library a name of 1 to 60 characters."},
	store.RefusedLibraryNameTaken: {http.StatusConflict, "A library with this name already exists. Choose another name."},
	store.RefusedLibraryID: {http.StatusBadRequest,
		"A library's id has 1 to 32 lowercase letters, digits and hyphens, and starts with a letter."},
	store.RefusedLibraryIDTaken: {http.StatusConflict, "This id is in use, or was a deleted library's. Choose another id."},
	store.RefusedLibraryLimit:   {http.StatusConflict, "The catalog keeps 50 libraries at most."},
	store.RefusedLibraryNotEmpty: {http.StatusConflict,
		"This library still holds titles. Move them to another library of its kind first."},
	store.RefusedLibraryKind:     {http.StatusBadRequest, "Movies go into a movies library, and shows into a shows library."},
	store.RefusedTitleNotMovable: {http.StatusBadRequest, "An episode moves with its series. Move the series."},
	store.RefusedScanInterval:    {http.StatusBadRequest, "Use an interval from 1 minute to 7 days."},
	store.RefusedVolumeUnknown:   {http.StatusBadRequest, "No volume with this name is mounted."},
	store.RefusedFolderNotFound:  {http.StatusBadRequest, "This folder isn't there. Choose another one."},
	store.RefusedFolderTaken:     {http.StatusConflict, "This folder is already in a library."},
	store.RefusedFolderNested: {http.StatusConflict,
		"This folder holds, or lies inside, a folder of the library “{}”. Choose a folder beside it."},
	store.RefusedFolderReserved: {http.StatusBadRequest,
		"The platform keeps its own files here. Choose a folder that holds only movies or shows."},
	store.RefusedFolderOutside: {http.StatusBadRequest, "This folder leads out of its volume. Choose a folder inside the volume."},
	store.RefusedFolderArrivals: {http.StatusBadRequest,
		"With the library layout, files arrive in one folder. Choose a folder inside it."},
	store.RefusedFolderLimit: {http.StatusConflict, "A library has 20 folders at most."},
	store.RefusedFolderDefault: {http.StatusConflict,
		"A first library keeps the default folder. Delete the library instead, once it is empty."},
	store.RefusedLibraryChanged: {http.StatusConflict,
		"This library was changed meanwhile. Nothing was changed now. Look at it again."},
	store.RefusedTitlesChanged: {http.StatusConflict,
		"These titles were moved meanwhile. Nothing was changed now. Look at them again."},
	store.RefusedLibraryItself: {http.StatusBadRequest,
		"A library's titles can't move to the library itself. Choose another one of its kind."},
	store.RefusedLayoutFolders: {http.StatusConflict,
		"The library layout takes files from the arrivals folder alone. Take these folders out of their libraries first: “{}”."},
}

// folderUnread is the sentence of FOLDER_NESTED where another library's folder
// can't be read: whether the folder holds it or lies inside it is not known.
const folderUnread = "A folder of the library “{}” can't be read, so this folder can't be compared with it. " +
	"Try again once that folder can be read."

// libraryLoose is the sentence of LIBRARY_NOT_EMPTY where the library counts no
// title: a series alone is one, and moveTitles moves no episode by itself.
const libraryLoose = "This library still holds seasons or episodes without their series. " +
	"Name another library of its kind that they move to."

// libraryError is err as the API answers it: a refusal with its code and
// sentence.
func libraryError(err error) error {
	var no *store.LibraryRefused
	switch {
	case errors.As(err, &no) && no.Code == store.RefusedNotFound:
		return Refused(http.StatusNotFound, no.Code, "%s", no.What)
	case errors.As(err, &no):
		r := libraryRefusals[no.Code]
		if no.Unread {
			r.sentence = folderUnread
		}
		if no.Loose {
			r.sentence = libraryLoose
		}
		return Refused(r.status, no.Code, "%s", strings.ReplaceAll(r.sentence, "{}", no.What))
	case errors.Is(err, store.ErrNoLibraries):
		log.Print(err)
		return Refused(http.StatusServiceUnavailable, "UNAVAILABLE", "The catalog's libraries can't be changed until its database is updated.")
	}
	return busyError(err)
}

// busyError is err, and a write of titles that others held up (store.ErrBusy)
// refused with a code and a sentence.
func busyError(err error) error {
	if errors.Is(err, store.ErrBusy) {
		log.Print(err)
		return Refused(http.StatusConflict, "CATALOG_BUSY", "The catalog is busy. Nothing was changed. Try again.")
	}
	return err
}

// ---- Library ----

type libraryOpResolver struct {
	m *store.Library
	r *Resolver
	// times is shared by the libraries of one answer.
	times *scanTimes
}

func (l *libraryOpResolver) ID() graphql.ID      { return gid(l.m.ID) }
func (l *libraryOpResolver) Name() string        { return l.m.Name }
func (l *libraryOpResolver) Kind() string        { return strings.ToUpper(l.m.Kind) }
func (l *libraryOpResolver) ScanMode() string    { return strings.ToUpper(l.m.ScanMode) }
func (l *libraryOpResolver) ScanInterval() int32 { return l.m.ScanInterval }
func (l *libraryOpResolver) IsFirst() bool       { return l.m.First }
func (l *libraryOpResolver) Titles() int32       { return l.m.Titles }

func (l *libraryOpResolver) Folders() []*libraryFolderResolver {
	out := make([]*libraryFolderResolver, 0, len(l.m.Folders))
	for i := range l.m.Folders {
		out = append(out, &libraryFolderResolver{f: l.m.Folders[i], l: l})
	}
	return out
}

// FolderNames are the names of the folders.
func (l *libraryOpResolver) FolderNames(ctx context.Context) ([]string, error) {
	out := make([]string, 0, len(l.m.Folders))
	for _, f := range l.Folders() {
		name, err := f.Name(ctx)
		if err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, nil
}

// Folder is the library's folder of that id, else of that name; null for none.
func (l *libraryOpResolver) Folder(ctx context.Context, args struct{ Folder string }) (*libraryFolderResolver, error) {
	folders := l.Folders()
	for _, f := range folders {
		if f.f.ID == args.Folder {
			return f, nil
		}
	}
	for _, f := range folders {
		name, err := f.Name(ctx)
		if err != nil {
			return nil, err
		}
		if name == args.Folder {
			return f, nil
		}
	}
	return nil, nil
}

func (l *libraryOpResolver) Fingerprint() string { return l.m.Fingerprint() }

// UnchangedSince reports whether the library still has the fingerprint.
func (l *libraryOpResolver) UnchangedSince(args struct{ Fingerprint *string }) bool {
	return args.Fingerprint != nil && *args.Fingerprint == l.m.Fingerprint()
}

// AddedFolder is the folder addLibraryFolder gave it, in its answer alone.
func (l *libraryOpResolver) AddedFolder() *libraryFolderResolver {
	for _, f := range l.Folders() {
		if f.f.ID == l.m.Added {
			return f
		}
	}
	return nil
}

// Deletion is what deleteLibrary would do with moveTitlesTo.
func (l *libraryOpResolver) Deletion(ctx context.Context, args struct{ MoveTitlesTo *graphql.ID }) (*libraryDeletionResolver, error) {
	d := &libraryDeletionResolver{l: l}
	moveTo := idStr(args.MoveTitlesTo)
	var to *store.Library
	if moveTo != nil && *moveTo != "" {
		all, err := l.r.store.Libraries(ctx, *moveTo)
		if err != nil {
			return nil, err
		}
		if len(all) > 0 {
			to = all[0]
		}
	}
	var no *ExtraRefused
	if errors.As(libraryError(l.m.WhyNotDeleted(moveTo, to)), &no) {
		d.reason = &no.Message
	} else if to != nil {
		d.to = &libraryOpResolver{m: to, r: l.r, times: &scanTimes{}}
	}
	return d, nil
}

type libraryDeletionResolver struct {
	l, to  *libraryOpResolver
	reason *string
}

func (d *libraryDeletionResolver) CanDelete() bool        { return d.reason == nil }
func (d *libraryDeletionResolver) Reason() *string        { return d.reason }
func (d *libraryDeletionResolver) To() *libraryOpResolver { return d.to }
func (d *libraryDeletionResolver) FreesDefaultFolder() bool {
	return d.reason == nil && d.to == nil && d.l.m.First
}

type libraryFolderResolver struct {
	f store.LibraryFolder
	l *libraryOpResolver
}

// defaultFolder is the volume and the path of the default folder, the one the
// service scans of itself: the arrivals with the library's v2 layout, else
// the scan root. A root outside the media volume has no volume, and is its
// own path.
func (r *Resolver) defaultFolder(ctx context.Context) (volume *string, path, dir string, err error) {
	dir = r.cfg.NFSRoot
	set, err := library.ReadSettings(ctx, r.store.Pool())
	if err != nil {
		return nil, "", "", err
	}
	if set.V2() {
		dir = library.PathsOf(r.cfg).Arrivals
	}
	dir = filepath.Clean(dir)
	if r.cfg.Share != "" && library.Within(r.cfg.Share, dir) {
		if rel, err := filepath.Rel(r.cfg.Share, dir); err == nil {
			media := store.MediaVolume
			return &media, "/" + filepath.ToSlash(rel), dir, nil
		}
	}
	return nil, dir, dir, nil
}

// place is where the folder lies: its volume and path, and its directory, ""
// for one of a volume that is not mounted.
func (f *libraryFolderResolver) place(ctx context.Context) (volume *string, path, dir string, err error) {
	if f.f.Default {
		return f.l.r.defaultFolder(ctx)
	}
	volume, path = f.f.Volume, strDeref(f.f.Path)
	if volume != nil {
		dir = library.FolderDir(f.l.r.cfg, *volume, path)
	}
	return volume, path, dir, nil
}

// InsideDefault reports whether the folder lies inside the default folder: a
// scan of the first libraries takes its files once it is taken out. The disk
// says it, as a volume may lead there by a path of its own.
func (f *libraryFolderResolver) InsideDefault(ctx context.Context) (bool, error) {
	if f.f.Default {
		return false, nil
	}
	_, _, dir, err := f.place(ctx)
	if err != nil || dir == "" {
		return false, err
	}
	_, _, def, err := f.l.r.defaultFolder(ctx)
	if err != nil {
		return false, err
	}
	return library.TrailOf(dir).In(library.TrailOf(def)) > 0, nil
}

func (f *libraryFolderResolver) ID() graphql.ID   { return gid(f.f.ID) }
func (f *libraryFolderResolver) IsDefault() bool  { return f.f.Default }
func (f *libraryFolderResolver) Reachable() *bool { return f.f.Reachable }

func (f *libraryFolderResolver) UnreachableSince() *graphql.Time { return gtime(f.f.UnreachableSince) }
func (f *libraryFolderResolver) UnreachableReason() *string      { return f.f.UnreachableReason }

// Name is the folder as the catalog writes it: media:/media.
func (f *libraryFolderResolver) Name(ctx context.Context) (string, error) {
	volume, path, _, err := f.place(ctx)
	return folderName(volume, path), err
}

// folderName is a folder as the catalog writes it: media:/media, or its whole
// path when it lies on no volume.
func folderName(volume *string, path string) string {
	if volume == nil {
		return path
	}
	return *volume + ":" + path
}

func (f *libraryFolderResolver) Volume(ctx context.Context) (*string, error) {
	volume, _, _, err := f.place(ctx)
	return volume, err
}

func (f *libraryFolderResolver) Path(ctx context.Context) (string, error) {
	_, path, _, err := f.place(ctx)
	return path, err
}

// Titles counts the library's movies and series that have their file in the
// folder. A file under an added folder is that folder's, not the default
// folder's.
func (f *libraryFolderResolver) Titles(ctx context.Context) (int32, error) {
	_, _, dir, err := f.place(ctx)
	if err != nil || dir == "" {
		return 0, err
	}
	var except []string
	if f.f.Default {
		added, err := library.AddedFolders(ctx, f.l.r.store.Pool(), f.l.r.cfg)
		if err != nil {
			return 0, err
		}
		for _, inner := range library.FolderDirs(added) {
			if library.Within(dir, inner) {
				except = append(except, inner)
			}
		}
	}
	return f.l.r.store.TitlesUnder(ctx, f.l.m.ID, dir, except)
}

// ---- Item.inLibrary ----

type inLibraryResolver struct{ l store.TitleLibrary }

func (l *inLibraryResolver) ID() graphql.ID { return gid(l.l.ID) }
func (l *inLibraryResolver) Name() string   { return l.l.Name }

// InLibrary is the library the title belongs to; null for an item that is no
// movie, series, season or episode. A list's libraries are read at once.
func (r *itemResolver) InLibrary(ctx context.Context) (*inLibraryResolver, error) {
	l, ok, err := r.page().libraryOf(ctx, r.s, r.m.ID)
	if err != nil || !ok {
		return nil, err
	}
	return &inLibraryResolver{l}, nil
}

// ---- queries ----

func (r *Resolver) Libraries(ctx context.Context) ([]*libraryOpResolver, error) {
	if err := r.allow(ctx, "Query.libraries"); err != nil {
		return nil, err
	}
	all, err := r.store.Libraries(ctx, "")
	if err != nil {
		return nil, err
	}
	out, times := make([]*libraryOpResolver, 0, len(all)), &scanTimes{}
	for _, l := range all {
		out = append(out, &libraryOpResolver{m: l, r: r, times: times})
	}
	return out, nil
}

func (r *Resolver) Library(ctx context.Context, args struct{ ID graphql.ID }) (*libraryOpResolver, error) {
	if err := r.allow(ctx, "Query.library"); err != nil {
		return nil, err
	}
	if args.ID == "" {
		return nil, nil
	}
	all, err := r.store.Libraries(ctx, string(args.ID))
	if err != nil || len(all) == 0 {
		return nil, err
	}
	return &libraryOpResolver{m: all[0], r: r, times: &scanTimes{}}, nil
}

// LibraryCount is how many libraries there are.
func (r *Resolver) LibraryCount(ctx context.Context) (int32, error) {
	if err := r.allow(ctx, "Query.libraryCount"); err != nil {
		return 0, err
	}
	all, err := r.store.Libraries(ctx, "")
	return int32(len(all)), err
}

// DefaultFolder is the name of the default folder, also while no library has
// it.
func (r *Resolver) DefaultFolder(ctx context.Context) (string, error) {
	if err := r.allow(ctx, "Query.defaultFolder"); err != nil {
		return "", err
	}
	volume, path, _, err := r.defaultFolder(ctx)
	return folderName(volume, path), err
}

// TitlesFingerprint names in which library each of the titles is.
func (r *Resolver) TitlesFingerprint(ctx context.Context, args struct{ ItemIds []graphql.ID }) (string, error) {
	if err := r.allow(ctx, "Query.titlesFingerprint"); err != nil {
		return "", err
	}
	ids := make([]string, len(args.ItemIds))
	for i, id := range args.ItemIds {
		ids[i] = string(id)
	}
	return r.store.TitlePlaces(ctx, ids)
}

// ---- folderChoices ----

type folderChoicesResolver struct{ m *library.FolderChoices }

func (c *folderChoicesResolver) Folders() []*folderChoiceResolver { return folderChoices(c.m.Folders) }
func (c *folderChoicesResolver) Above() []*folderChoiceResolver   { return folderChoices(c.m.Above) }
func (c *folderChoicesResolver) More() int32                      { return int32(c.m.More) }

func folderChoices(all []library.FolderChoice) []*folderChoiceResolver {
	out := make([]*folderChoiceResolver, 0, len(all))
	for _, f := range all {
		c := &folderChoiceResolver{m: f}
		var no *ExtraRefused
		if errors.As(libraryError(f.Refused), &no) {
			c.code, c.reason = &no.Code, &no.Message
		}
		out = append(out, c)
	}
	return out
}

type folderChoiceResolver struct {
	m            library.FolderChoice
	code, reason *string
}

func (c *folderChoiceResolver) Name() string    { return c.m.Name }
func (c *folderChoiceResolver) Volume() string  { return c.m.Volume }
func (c *folderChoiceResolver) Path() string    { return c.m.Path }
func (c *folderChoiceResolver) CanAdd() bool    { return c.m.Refused == nil }
func (c *folderChoiceResolver) Code() *string   { return c.code }
func (c *folderChoiceResolver) Reason() *string { return c.reason }

// FolderChoices are the volumes, or the folders in one folder of a volume, and
// whether the library forLibrary, or without it a new one, may be given each.
func (r *Resolver) FolderChoices(ctx context.Context, args struct {
	Volume     *string
	Path       *string
	ForLibrary *graphql.ID
}) (*folderChoicesResolver, error) {
	if err := r.allow(ctx, "Query.folderChoices"); err != nil {
		return nil, err
	}
	var l *store.Library
	if args.ForLibrary != nil {
		all, err := r.store.Libraries(ctx, string(*args.ForLibrary))
		if err != nil {
			return nil, err
		}
		if len(all) == 0 || *args.ForLibrary == "" {
			return nil, libraryError(&store.LibraryRefused{Code: store.RefusedNotFound,
				What: "unknown library: " + string(*args.ForLibrary)})
		}
		l = all[0]
	}
	out, err := library.NewFolderRules(r.cfg).Choices(ctx, r.store.Pool(), l, strDeref(args.Volume), strDeref(args.Path))
	if err != nil {
		return nil, libraryError(err)
	}
	return &folderChoicesResolver{out}, nil
}

// ---- mutations ----

// newFolder is the folder at path on the volume, to be added to a library.
func (r *Resolver) newFolder(volume, path string, moveTitles bool) store.NewFolder {
	return store.NewFolder{Place: library.NewFolderRules(r.cfg).Place(volume, path), MoveTitles: moveTitles}
}

// scanLibrary starts a scan of the library l, which a folder was added to. The
// folder is added whether or not it starts: the next scan reads it.
func (r *Resolver) scanLibrary(ctx context.Context, l *store.Library) {
	if r.svc.Scanner == nil {
		return
	}
	if job, err := r.svc.Scanner.TriggerLibrary(ctx, l.ID, model.ScanByFolder); err != nil {
		log.Printf("libraries: %s was given a folder, and no scan of it could be started: %v", l.ID, err)
	} else {
		log.Printf("libraries: %s was given a folder: scan %s of it started", l.ID, job)
	}
}

// AddLibraryFolder adds the folder at path on the volume to the library, and
// starts a scan of it. It changes no title, but with moveTitles.
func (r *Resolver) AddLibraryFolder(ctx context.Context, args struct {
	Library     graphql.ID
	Volume      string
	Path        string
	MoveTitles  *bool
	Fingerprint *string
}) (*libraryOpResolver, error) {
	if err := r.allow(ctx, "Mutation.addLibraryFolder"); err != nil {
		return nil, err
	}
	by := auth.Actor(ctx, "katalog-manager")
	l, moved, err := r.store.AddLibraryFolder(ctx, string(args.Library),
		r.newFolder(args.Volume, args.Path, derefBool(args.MoveTitles)), by, store.Seen{Fingerprint: args.Fingerprint})
	if err != nil {
		return nil, libraryError(err)
	}
	log.Printf("libraries: %s was given the folder %s:%s by %s, %d titles moved with it", l.ID, args.Volume, args.Path, by, moved)
	r.scanLibrary(ctx, l)
	return &libraryOpResolver{m: l, r: r, times: &scanTimes{}}, nil
}

// RemoveLibraryFolder takes the folder out of the library. No title and no
// file changes.
func (r *Resolver) RemoveLibraryFolder(ctx context.Context, args struct {
	Library     graphql.ID
	Folder      graphql.ID
	Fingerprint *string
}) (*libraryOpResolver, error) {
	if err := r.allow(ctx, "Mutation.removeLibraryFolder"); err != nil {
		return nil, err
	}
	by := auth.Actor(ctx, "katalog-manager")
	l, was, err := r.store.RemoveLibraryFolder(ctx, string(args.Library), string(args.Folder), by,
		store.Seen{Fingerprint: args.Fingerprint})
	if err != nil {
		return nil, libraryError(err)
	}
	log.Printf("libraries: the folder %s:%s (%s) was taken out of %s by %s", strDeref(was.Volume), strDeref(was.Path), was.ID, l.ID, by)
	return &libraryOpResolver{m: l, r: r, times: &scanTimes{}}, nil
}

// lower is an enum's value as the database holds it.
func lower(v *string) *string {
	if v == nil {
		return nil
	}
	s := strings.ToLower(*v)
	return &s
}

func (r *Resolver) CreateLibrary(ctx context.Context, args struct {
	Name         string
	Kind         string
	ID           *graphql.ID
	ScanMode     *string
	ScanInterval *int32
	Volume       *string
	Path         *string
}) (*libraryOpResolver, error) {
	if err := r.allow(ctx, "Mutation.createLibrary"); err != nil {
		return nil, err
	}
	by := auth.Actor(ctx, "katalog-manager")
	n := store.NewLibrary{Name: args.Name, Kind: strings.ToLower(args.Kind),
		ID: idStr(args.ID), ScanMode: lower(args.ScanMode), ScanInterval: args.ScanInterval}
	if args.Volume != nil || args.Path != nil {
		f := r.newFolder(strDeref(args.Volume), strDeref(args.Path), false)
		n.Folder = &f
	}
	l, err := r.store.CreateLibrary(ctx, n, by)
	if err != nil {
		return nil, libraryError(err)
	}
	log.Printf("libraries: %s (%s, %s) made by %s", l.ID, l.Name, l.Kind, by)
	if n.Folder != nil {
		r.scanLibrary(ctx, l)
	}
	return &libraryOpResolver{m: l, r: r, times: &scanTimes{}}, nil
}

func (r *Resolver) UpdateLibrary(ctx context.Context, args struct {
	ID           graphql.ID
	Name         *string
	ScanMode     *string
	ScanInterval *int32
	Fingerprint  *string
}) (*libraryOpResolver, error) {
	if err := r.allow(ctx, "Mutation.updateLibrary"); err != nil {
		return nil, err
	}
	by := auth.Actor(ctx, "katalog-manager")
	l, err := r.store.UpdateLibrary(ctx, string(args.ID),
		store.LibraryChange{Name: args.Name, ScanMode: lower(args.ScanMode), ScanInterval: args.ScanInterval}, by,
		store.Seen{Fingerprint: args.Fingerprint})
	if err != nil {
		return nil, libraryError(err)
	}
	log.Printf("libraries: %s (%s) changed by %s", l.ID, l.Name, by)
	return &libraryOpResolver{m: l, r: r, times: &scanTimes{}}, nil
}

func (r *Resolver) DeleteLibrary(ctx context.Context, args struct {
	ID             graphql.ID
	MoveTitlesTo   *graphql.ID
	Fingerprint    *string
	ToFingerprint  *string
	ExpectedTitles *int32
}) (bool, error) {
	if err := r.allow(ctx, "Mutation.deleteLibrary"); err != nil {
		return false, err
	}
	by := auth.Actor(ctx, "katalog-manager")
	moved, err := r.store.DeleteLibrary(ctx, string(args.ID), idStr(args.MoveTitlesTo), by,
		store.Seen{Fingerprint: args.Fingerprint, ToFingerprint: args.ToFingerprint, Titles: args.ExpectedTitles})
	if err != nil {
		return false, libraryError(err)
	}
	if moved > 0 {
		log.Printf("libraries: %s deleted by %s, %d titles moved to %s", args.ID, by, moved, *args.MoveTitlesTo)
	} else {
		log.Printf("libraries: %s deleted by %s", args.ID, by)
	}
	return true, nil
}

func (r *Resolver) MoveTitles(ctx context.Context, args struct {
	ItemIds           []graphql.ID
	Library           graphql.ID
	Fingerprint       *string
	TitlesFingerprint *string
}) (int32, error) {
	if err := r.allow(ctx, "Mutation.moveTitles"); err != nil {
		return 0, err
	}
	if len(args.ItemIds) > store.MaxMovedTitles {
		return 0, Refused(http.StatusBadRequest, "TOO_MANY", "Move %d titles at most at a time.", store.MaxMovedTitles)
	}
	ids := make([]string, len(args.ItemIds))
	for i, id := range args.ItemIds {
		ids[i] = string(id)
	}
	by := auth.Actor(ctx, "katalog-manager")
	moved, err := r.store.MoveTitles(ctx, ids, string(args.Library),
		store.Seen{Fingerprint: args.Fingerprint, Places: args.TitlesFingerprint})
	if err != nil {
		return 0, libraryError(err)
	}
	log.Printf("libraries: %d titles moved to %s by %s: %s", moved, args.Library, by, strings.Join(ids, " "))
	return moved, nil
}
