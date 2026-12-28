package graph

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	graphql "github.com/graph-gophers/graphql-go"

	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// The scans of the libraries, and the files each lists (change L.C6 of the
// specification).

// scanBy is who asks for a scan: the platform's service account, or an admin,
// by the name their sign-in gives them.
func (r *Resolver) scanBy(ctx context.Context) model.ScanBy {
	p, _ := auth.PrincipalFrom(ctx)
	if r.access.IsService(p) {
		return model.ScanByService
	}
	if p != nil {
		for _, claim := range []string{"name", "preferred_username"} {
			if v, ok := p.Claims[claim].(string); ok && strings.TrimSpace(v) != "" {
				return model.ScanByAdmin(strings.TrimSpace(v))
			}
		}
	}
	return model.ScanByAdmin(auth.Actor(ctx, "katalog-manager"))
}

// ---- ScanJob, of a scan of a library ----

func upper(v *string) *string {
	if v == nil {
		return nil
	}
	s := strings.ToUpper(*v)
	return &s
}

// StartedBy is who or what started the scan. An admin's name is for admins:
// triggerScan answers the platform's service account a scan an admin started.
func (r *scanJobResolver) StartedBy(ctx context.Context) *string {
	if r.m.Trigger != nil && *r.m.Trigger == model.ScanByAdmin("").Trigger {
		if p, _ := auth.PrincipalFrom(ctx); !r.access.IsAdmin(p) {
			return nil
		}
	}
	return r.m.StartedBy
}

func (r *scanJobResolver) Scope() *string     { return upper(r.m.Scope) }
func (r *scanJobResolver) Trigger() *string   { return upper(r.m.Trigger) }
func (r *scanJobResolver) Added() *int32      { return r.m.Added }
func (r *scanJobResolver) Changed() *int32    { return r.m.Changed }
func (r *scanJobResolver) Gone() *int32       { return r.m.Gone }
func (r *scanJobResolver) PassedOver() *int32 { return r.m.PassedOver }
func (r *scanJobResolver) Unlisted() *int32   { return r.m.Unlisted }

// Took is how long the scan ran, as the column took of the scans has it: whole
// seconds, "42 s", and from a minute on whole minutes, "3 min". Nil while it
// runs.
func (r *scanJobResolver) Took() *string {
	if r.m.StartedAt == nil || r.m.FinishedAt == nil {
		return nil
	}
	d := max(r.m.FinishedAt.Sub(*r.m.StartedAt), 0)
	took := strconv.Itoa(int(d/time.Second)) + " s"
	if d >= time.Minute {
		took = strconv.Itoa(int(d/time.Minute)) + " min"
	}
	return &took
}

// Library is the library scanned, by its name also once it is deleted.
func (r *scanJobResolver) Library(ctx context.Context) (*inLibraryResolver, error) {
	if r.m.LibraryID == nil {
		return nil, nil
	}
	name, err := r.s.LibraryName(ctx, *r.m.LibraryID)
	if err != nil {
		return nil, err
	}
	return &inLibraryResolver{store.TitleLibrary{ID: *r.m.LibraryID, Name: name}}, nil
}

func (r *Resolver) scanJob(ctx context.Context, id string) (*scanJobResolver, error) {
	j, err := r.store.GetScanJob(ctx, id)
	if err != nil || j == nil {
		return nil, err
	}
	return &scanJobResolver{m: j, s: r.store, access: r.access, cfg: r.cfg}, nil
}

// ---- Library ----

// Missing is how many of the library's titles have a file that is gone.
func (l *libraryOpResolver) Missing(ctx context.Context) (int32, error) {
	return l.r.store.TitlesMissing(ctx, l.m.ID)
}

func (l *libraryOpResolver) scan(ctx context.Context, running bool) (*scanJobResolver, error) {
	j, err := l.r.store.LastScan(ctx, l.m.ID, running)
	if err != nil || j == nil {
		return nil, err
	}
	return &scanJobResolver{m: j, s: l.r.store, access: l.r.access, cfg: l.r.cfg}, nil
}

func (l *libraryOpResolver) RunningScan(ctx context.Context) (*scanJobResolver, error) {
	return l.scan(ctx, true)
}

func (l *libraryOpResolver) LastScan(ctx context.Context) (*scanJobResolver, error) {
	return l.scan(ctx, false)
}

// scanTimes are the times of every library's scans and the nightly hour, read
// once for the libraries of an answer.
type scanTimes struct {
	once  sync.Once
	night library.Nightly
	of    store.ScanTimes
	err   error
}

func (t *scanTimes) read(ctx context.Context, st *store.Store) error {
	t.once.Do(func() {
		var ready bool
		if ready, t.err = st.LibraryScansReady(ctx); t.err != nil || !ready {
			return
		}
		if t.night, _, t.err = library.ReadNightly(ctx, st.Pool()); t.err == nil {
			t.of, t.err = st.ScanTimes(ctx, nil)
		}
	})
	return t.err
}

// scanTime is what is known of the library's scans, nil on a catalog without
// migration 066, with the times it is of.
func (l *libraryOpResolver) scanTime(ctx context.Context) (*store.ScanTime, *scanTimes, error) {
	if err := l.times.read(ctx, l.r.store); err != nil {
		return nil, nil, err
	}
	for i, x := range l.times.of.Of {
		if x.Library == l.m.ID {
			return &l.times.of.Of[i], l.times, nil
		}
	}
	return nil, l.times, nil
}

// NextScan is when the catalog scans the library next in full by itself; null
// when it does not.
func (l *libraryOpResolver) NextScan(ctx context.Context) (*graphql.Time, error) {
	x, t, err := l.scanTime(ctx)
	if err != nil || x == nil {
		return nil, err
	}
	now := t.of.Now.In(time.Local)
	at, _, ok := library.NextScan(*x, now, t.night)
	if !ok {
		return nil, nil
	}
	if at.Before(now) {
		at = now
	}
	return gtimeUTC(&at), nil
}

// Watching is whether every change in the library's folders is reported; null
// while a library that is to be watched is not known to be, or not to be.
func (l *libraryOpResolver) Watching(ctx context.Context) (*string, error) {
	if l.m.ScanMode != store.ScanModeWatch {
		off := "OFF"
		return &off, nil
	}
	x, _, err := l.scanTime(ctx)
	if err != nil || x == nil || x.Watch == nil {
		return nil, err
	}
	state := strings.ToUpper(x.Watch.State)
	return &state, nil
}

// WatchingNote is why the library can't be watched; null while it is, or need
// not be.
func (l *libraryOpResolver) WatchingNote(ctx context.Context) (*string, error) {
	x, _, err := l.scanTime(ctx)
	if err != nil || x == nil || x.Watch == nil || x.Watch.Note == "" {
		return nil, err
	}
	return &x.Watch.Note, nil
}

// MissingSince is since when the file is gone.
func (r *playbackAssetResolver) MissingSince(ctx context.Context) (*graphql.Time, error) {
	at, err := r.s.MissingSince(ctx, []string{r.m.ID})
	t, ok := at[r.m.ID]
	if err != nil || !ok {
		return nil, err
	}
	return gtimeUTC(&t), nil
}

// ---- mutations ----

// ScanLibrary starts a scan of the library, or answers the one that runs.
func (r *Resolver) ScanLibrary(ctx context.Context, args struct{ ID graphql.ID }) (*scanJobResolver, error) {
	if err := r.allow(ctx, "Mutation.scanLibrary"); err != nil {
		return nil, err
	}
	return r.scanOne(ctx, string(args.ID))
}

func (r *Resolver) scanOne(ctx context.Context, id string) (*scanJobResolver, error) {
	if r.svc.Scanner == nil {
		return nil, errNotConfigured
	}
	job, err := r.svc.Scanner.TriggerLibrary(ctx, id, r.scanBy(ctx))
	if err != nil {
		return nil, libraryError(err)
	}
	j, err := r.scanJob(ctx, job)
	if err == nil && j == nil {
		err = errors.New("the scan's job is not there")
	}
	return j, err
}

// ScanLibraries starts a scan of each library of ids, or of every one: all of
// them are looked up before the first starts.
func (r *Resolver) ScanLibraries(ctx context.Context, args struct{ Ids *[]graphql.ID }) ([]*scanJobResolver, error) {
	if err := r.allow(ctx, "Mutation.scanLibraries"); err != nil {
		return nil, err
	}
	all, err := r.store.Libraries(ctx, "")
	if err != nil {
		return nil, err
	}
	var ids []string
	if args.Ids == nil {
		for _, l := range all {
			ids = append(ids, l.ID)
		}
	} else {
		there, asked := map[string]bool{}, map[string]bool{}
		for _, l := range all {
			there[l.ID] = true
		}
		for _, id := range *args.Ids {
			if !there[string(id)] {
				return nil, libraryError(&store.LibraryRefused{Code: store.RefusedNotFound, What: "unknown library: " + string(id)})
			}
			if !asked[string(id)] {
				asked[string(id)] = true
				ids = append(ids, string(id))
			}
		}
	}
	out := make([]*scanJobResolver, 0, len(ids))
	for _, id := range ids {
		j, err := r.scanOne(ctx, id)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, nil
}

// ---- queries ----

type scanPageResolver struct {
	rows  []*scanJobResolver
	total int32
	next  *string
}

func (p *scanPageResolver) Rows() []*scanJobResolver { return p.rows }
func (p *scanPageResolver) Total() int32             { return p.total }
func (p *scanPageResolver) NextCursor() *string      { return p.next }

// pageError is err of a page of a list: a cursor of another list or order is
// refused.
func pageError(err error) error {
	switch {
	case errors.Is(err, store.ErrBadCursor):
		return Refused(http.StatusBadRequest, "BAD_CURSOR", "%s", err.Error())
	case errors.Is(err, store.ErrNoScans):
		return Refused(http.StatusServiceUnavailable, "UNAVAILABLE", "The catalog keeps no list of scans until its database is updated.")
	}
	return err
}

func (r *Resolver) Scans(ctx context.Context, args struct {
	Library    *graphql.ID
	By         *string
	State      *string
	Changes    *bool
	Sort       *string
	Descending *bool
	First      *int32
	After      *string
}) (*scanPageResolver, error) {
	if err := r.allow(ctx, "Query.scans"); err != nil {
		return nil, err
	}
	f := store.ScanFilter{Library: strDeref(idStr(args.Library)), By: strDeref(lower(args.By)), State: strDeref(lower(args.State)),
		Changes: derefBool(args.Changes), Sort: strDeref(lower(args.Sort)), Descending: derefBool(args.Descending),
		First: deref32(args.First), After: strDeref(args.After)}
	jobs, total, next, err := r.store.Scans(ctx, f)
	if err != nil {
		return nil, pageError(err)
	}
	p := &scanPageResolver{rows: make([]*scanJobResolver, 0, len(jobs)), total: total, next: next}
	for _, j := range jobs {
		p.rows = append(p.rows, &scanJobResolver{m: j, s: r.store, access: r.access, cfg: r.cfg})
	}
	return p, nil
}

type scanFileResolver struct{ m store.ScanFile }

func (f *scanFileResolver) Folder() *string {
	if f.m.Folder == "" {
		return nil
	}
	return &f.m.Folder
}
func (f *scanFileResolver) Path() string        { return f.m.Path }
func (f *scanFileResolver) File() string        { return f.m.File() }
func (f *scanFileResolver) What() string        { return strings.ToUpper(f.m.Outcome) }
func (f *scanFileResolver) Kind() string        { return f.m.Kind }
func (f *scanFileResolver) Reason() *string     { return f.m.Reason }
func (f *scanFileResolver) ItemID() *graphql.ID { return gidptr(f.m.ItemID) }
func (f *scanFileResolver) Title() *string      { return f.m.Title }

type scanFilePageResolver struct {
	rows  []*scanFileResolver
	total int32
	next  *string
}

func (p *scanFilePageResolver) Rows() []*scanFileResolver { return p.rows }
func (p *scanFilePageResolver) Total() int32              { return p.total }
func (p *scanFilePageResolver) NextCursor() *string       { return p.next }

// ScanFiles is a page of the files a scan lists, by path.
func (r *Resolver) ScanFiles(ctx context.Context, args struct {
	Scan   graphql.ID
	Show   *string
	Search *string
	First  *int32
	After  *string
}) (*scanFilePageResolver, error) {
	if err := r.allow(ctx, "Query.scanFiles"); err != nil {
		return nil, err
	}
	j, err := r.store.GetScanJob(ctx, string(args.Scan))
	if err != nil {
		return nil, err
	}
	if j == nil {
		return nil, Refused(http.StatusNotFound, store.RefusedNotFound, "unknown scan: %s", args.Scan)
	}
	if ok, err := r.store.LibraryScansReady(ctx); err != nil {
		return nil, err
	} else if !ok {
		return &scanFilePageResolver{rows: []*scanFileResolver{}}, nil
	}
	f := store.ScanFileFilter{Scan: j.ID, Show: strDeref(lower(args.Show)), Search: strDeref(args.Search),
		First: deref32(args.First), After: strDeref(args.After)}
	files, next, err := r.store.ScanFiles(ctx, f)
	if err != nil {
		return nil, pageError(err)
	}
	total, err := r.store.CountScanFiles(ctx, f)
	if err != nil {
		return nil, err
	}
	p := &scanFilePageResolver{rows: make([]*scanFileResolver, 0, len(files)), total: total, next: next}
	for _, x := range files {
		p.rows = append(p.rows, &scanFileResolver{x})
	}
	return p, nil
}
