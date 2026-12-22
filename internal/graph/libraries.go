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
	"github.com/zaentrum/katalog-manager/internal/store"
)

// The operations on libraries (change L.C3 of the specification): every one
// an admin's, and none deletes a title or a file.

// libraryRefusals are the sentences of the refusals (the specification's
// section Words), and the status a REST route would answer them with.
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
}

// libraryError is err as the API answers it: a refusal with its code and
// sentence.
func libraryError(err error) error {
	var no *store.LibraryRefused
	switch {
	case errors.As(err, &no) && no.Code == store.RefusedNotFound:
		return Refused(http.StatusNotFound, no.Code, "%s", no.What)
	case errors.As(err, &no):
		r := libraryRefusals[no.Code]
		return Refused(r.status, no.Code, "%s", r.sentence)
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
// for one of a volume the service does not know.
func (f *libraryFolderResolver) place(ctx context.Context) (volume *string, path, dir string, err error) {
	if f.f.Default {
		return f.l.r.defaultFolder(ctx)
	}
	volume, path = f.f.Volume, strDeref(f.f.Path)
	if share := f.l.r.cfg.Share; share != "" && volume != nil && *volume == store.MediaVolume {
		dir = filepath.Join(share, path)
	}
	return volume, path, dir, nil
}

func (f *libraryFolderResolver) ID() graphql.ID   { return gid(f.f.ID) }
func (f *libraryFolderResolver) IsDefault() bool  { return f.f.Default }
func (f *libraryFolderResolver) Reachable() *bool { return f.f.Reachable }

// Name is the folder as the catalog writes it: media:/media.
func (f *libraryFolderResolver) Name(ctx context.Context) (string, error) {
	volume, path, _, err := f.place(ctx)
	if err != nil || volume == nil {
		return path, err
	}
	return *volume + ":" + path, nil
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
		added, err := f.l.r.store.AddedFolders(ctx)
		if err != nil {
			return 0, err
		}
		for _, a := range added {
			if inner := filepath.Join(f.l.r.cfg.Share, a.Path); a.Volume == store.MediaVolume && library.Within(dir, inner) {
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
	out := make([]*libraryOpResolver, 0, len(all))
	for _, l := range all {
		out = append(out, &libraryOpResolver{m: l, r: r})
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
	return &libraryOpResolver{m: all[0], r: r}, nil
}

// ---- mutations ----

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
}) (*libraryOpResolver, error) {
	if err := r.allow(ctx, "Mutation.createLibrary"); err != nil {
		return nil, err
	}
	by := auth.Actor(ctx, "katalog-manager")
	l, err := r.store.CreateLibrary(ctx, store.NewLibrary{Name: args.Name, Kind: strings.ToLower(args.Kind),
		ID: idStr(args.ID), ScanMode: lower(args.ScanMode), ScanInterval: args.ScanInterval}, by)
	if err != nil {
		return nil, libraryError(err)
	}
	log.Printf("libraries: %s (%s, %s) made by %s", l.ID, l.Name, l.Kind, by)
	return &libraryOpResolver{m: l, r: r}, nil
}

func (r *Resolver) UpdateLibrary(ctx context.Context, args struct {
	ID           graphql.ID
	Name         *string
	ScanMode     *string
	ScanInterval *int32
}) (*libraryOpResolver, error) {
	if err := r.allow(ctx, "Mutation.updateLibrary"); err != nil {
		return nil, err
	}
	by := auth.Actor(ctx, "katalog-manager")
	l, err := r.store.UpdateLibrary(ctx, string(args.ID),
		store.LibraryChange{Name: args.Name, ScanMode: lower(args.ScanMode), ScanInterval: args.ScanInterval}, by)
	if err != nil {
		return nil, libraryError(err)
	}
	log.Printf("libraries: %s (%s) changed by %s", l.ID, l.Name, by)
	return &libraryOpResolver{m: l, r: r}, nil
}

func (r *Resolver) DeleteLibrary(ctx context.Context, args struct {
	ID           graphql.ID
	MoveTitlesTo *graphql.ID
}) (bool, error) {
	if err := r.allow(ctx, "Mutation.deleteLibrary"); err != nil {
		return false, err
	}
	by := auth.Actor(ctx, "katalog-manager")
	moved, err := r.store.DeleteLibrary(ctx, string(args.ID), idStr(args.MoveTitlesTo), by)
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
	ItemIds []graphql.ID
	Library graphql.ID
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
	moved, err := r.store.MoveTitles(ctx, ids, string(args.Library))
	if err != nil {
		return 0, libraryError(err)
	}
	log.Printf("libraries: %d titles moved to %s by %s: %s", moved, args.Library, by, strings.Join(ids, " "))
	return moved, nil
}
