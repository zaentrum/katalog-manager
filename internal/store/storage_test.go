package store_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change R.C20 of the specification: what the library takes.

// file gives the item its primary file, as a scan of the legacy layout does.
// A size below 0 is none recorded.
func file(t *testing.T, st *store.Store, item, path string, size int64) {
	t.Helper()
	asset(t, st, "f-"+item, item, path, size, "primary", true)
}

// packaged gives the item a packaged row.
func packaged(t *testing.T, st *store.Store, id, item string, size int64) {
	t.Helper()
	asset(t, st, id, item, "/packages/"+id+"/manifest.json", size, "packaged", false)
}

func asset(t *testing.T, st *store.Store, id, item, path string, size int64, kind string, primary bool) {
	t.Helper()
	var n *int64
	if size >= 0 {
		n = &size
	}
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, sizebytes, kind, isprimary)
		VALUES ($1, $2, $3, $4, $5, $6)`, id, item, path, n, kind, primary)
}

// source is an original of the item, with the library's v2 layout.
func source(t *testing.T, st *store.Store, id, item, path string, size int64, state string) {
	t.Helper()
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, arrivalpath, sizebytes, state)
		VALUES ($1, $2, 'f.mkv', NULLIF($3, ''), $4, $5)`, id, item, path, size, state)
}

// extraOf is an extra as these tests give one: its file (""; none), with its
// size, and its package, packaged when pkg is not 0 (below 0: without a size).
type extraOf struct {
	id, item, path string
	size, pkg      int64
	state          string
}

func extra(t *testing.T, st *store.Store, x extraOf) {
	t.Helper()
	if x.state == "" {
		x.state = "pending"
		if x.pkg != 0 {
			x.state = "ready"
		}
	}
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemextras
		(id, item_id, kind, title, registeredby, state, sourcepath, sourcesize, packagepath, packagedat, packagesizebytes)
		VALUES ($1::varchar, $2, 'trailer', 'Trailer', 'api', $3, NULLIF($4, ''), $5,
			CASE WHEN $6::bigint <> 0 THEN '/packages/extras/' || $1::varchar END,
			CASE WHEN $6::bigint <> 0 THEN now() END, CASE WHEN $6::bigint > 0 THEN $6::bigint END)`,
		x.id, x.item, x.state, x.path, x.size, x.pkg)
}

// link records path as one of several names of the file, as a scan does.
func link(t *testing.T, st *store.Store, path, f string, size int64) {
	t.Helper()
	if err := st.PutFileLink(context.Background(), store.FileLink{Path: path, File: f, SizeBytes: size}); err != nil {
		t.Fatal(err)
	}
}

// theLibrary is a catalog of every case the sums have to get right. The
// sizes are told apart, so that a sum that takes one it should not, or leaves
// one out, says which.
func theLibrary(t *testing.T, st *store.Store) {
	t.Helper()
	movie := func(id string) { storetest.AddItem(t, st, id, "movie", "Movie "+id, "") }

	// m1: a file and a package, and extras: one packaged whose file is kept,
	// one removed, and one that waits and whose file is the movie's own.
	movie("m1")
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET year = 1999 WHERE id = 'm1'`)
	file(t, st, "m1", "/media/a.mkv", 1000)
	packaged(t, st, "p-m1", "m1", 300)
	extra(t, st, extraOf{id: "x1", item: "m1", path: "/media/a-trailer.mkv", size: 40, pkg: 30})
	extra(t, st, extraOf{id: "x2", item: "m1", path: "/media/a-old.mkv", size: 90001, pkg: 90000})
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemextras SET removedat = now() WHERE id = 'x2'`)
	extra(t, st, extraOf{id: "x3", item: "m1", path: "/media/a.mkv", size: 1000})

	// m2: several versions of its original: two there, one deleted and one on
	// its way to the trash; two packaged rows, the first the package; and an
	// extra whose file the scan found gone.
	movie("m2")
	source(t, st, "src-a", "m2", "/arr/b1.mkv", 400, "present")
	source(t, st, "src-b", "m2", "/arr/b-old.mkv", 500, "superseded")
	source(t, st, "src-c", "m2", "", 90002, "deleted")
	source(t, st, "src-d", "m2", "/arr/b-going.mkv", 90003, "retiring")
	file(t, st, "m2", "/arr/b1.mkv", 400)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_playbackassets SET sourceid = 'src-a' WHERE id = 'f-m2'`)
	// A title with sources takes theirs, not a row of no source besides them.
	asset(t, st, "f2-m2", "m2", "/arr/b-stray.mkv", 90010, "primary", true)
	packaged(t, st, "p-m2-1", "m2", 100)
	packaged(t, st, "p-m2-2", "m2", 90004)
	extra(t, st, extraOf{id: "x4", item: "m2", path: "/arr/b-extra.mkv", size: 90005, pkg: 7, state: "missing"})

	// m3: its original retired after packaging, and its extra's too.
	movie("m3")
	asset(t, st, "f-m3", "m3", "/library/c/original.mkv", 90006, "original", false)
	packaged(t, st, "p-m3", "m3", 50)
	extra(t, st, extraOf{id: "x5", item: "m3", path: "/library/c/extras/a.mov", size: 90007, pkg: 3})
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemextras SET sourcedeletedat = now() WHERE id = 'x5'`)

	// m4 and m5 share one file.
	movie("m5")
	movie("m4")
	file(t, st, "m5", "/media/shared.mkv", 200)
	file(t, st, "m4", "/media/shared.mkv", 200)

	// m6 and m7: two names of one file. m8: a name recorded as that file when
	// it was of another size, and since given another.
	movie("m7")
	movie("m6")
	movie("m8")
	file(t, st, "m6", "/media/h1.mkv", 600)
	file(t, st, "m7", "/media/h2.mkv", 600)
	file(t, st, "m8", "/media/h3.mkv", 250)
	link(t, st, "/media/h1.mkv", "1:99", 600)
	link(t, st, "/media/h2.mkv", "1:99", 600)
	link(t, st, "/media/h3.mkv", "1:99", 600)

	// m9: nothing of it has a size recorded.
	movie("m9")
	file(t, st, "m9", "/media/n.mkv", -1)
	packaged(t, st, "p-m9", "m9", -1)
	extra(t, st, extraOf{id: "x6", item: "m9", path: "/media/n-extra.mkv", size: 0, pkg: -1})

	// m10 has an extra and no file.
	movie("m10")
	extra(t, st, extraOf{id: "x7", item: "m10", path: "/media/only-extra.mkv", size: 5})

	// m11 is in a library that was marked deleted with the title still in it.
	movie("m11")
	file(t, st, "m11", "/media/gone-library.mkv", 17)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_libraries (id, name, kind) VALUES ('old', 'Old', 'movies')`)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET library_id = 'old' WHERE id = 'm11'`)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_libraries SET deletedat = now() WHERE id = 'old'`)

	// s1: a show: an episode under a season whose file covers a second one, an
	// episode directly under the series, and an extra that waits.
	storetest.AddItem(t, st, "s1", "series", "Show one", "")
	storetest.AddItem(t, st, "se1", "season", "Season 1", "s1")
	storetest.AddItem(t, st, "e1", "episode", "One", "se1")
	storetest.AddItem(t, st, "e2", "episode", "Two", "se1")
	storetest.AddItem(t, st, "e3", "episode", "Three", "s1")
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET coveredby = 'e1' WHERE id = 'e2'`)
	file(t, st, "e1", "/media/series/one/s01e01e02.mkv", 700)
	packaged(t, st, "p-e1", "e1", 70)
	file(t, st, "e3", "/media/series/one/s01e03.mkv", 80)
	packaged(t, st, "p-e3", "e3", 20)
	extra(t, st, extraOf{id: "x8", item: "s1", path: "/media/series/one/extras/a.mkv", size: 6})

	// A show without a file, a series and an album with rows of their own, an
	// episode with no show above it, and a track.
	storetest.AddItem(t, st, "s2", "series", "Show two", "")
	storetest.AddItem(t, st, "e4", "episode", "Unfiled", "s2")
	storetest.AddItem(t, st, "s3", "series", "Show three", "")
	file(t, st, "s3", "/media/series/three", 90008)
	storetest.AddItem(t, st, "al", "album", "An album", "")
	packaged(t, st, "p-al", "al", 90009)
	storetest.AddItem(t, st, "eo", "episode", "Orphan", "")
	file(t, st, "eo", "/media/orphan.mkv", 11)
	storetest.AddItem(t, st, "tr", "track", "A song", "al")
	file(t, st, "tr", "/media/song.mp3", 13)
}

func rows(titles []store.StorageTitle) string {
	var out []string
	for _, x := range titles {
		year := "-"
		if x.Year != nil {
			year = fmt.Sprint(*x.Year)
		}
		out = append(out, fmt.Sprintf("%s %s %s %d+%d u%d", x.ID, x.Type, year, x.PackageBytes, x.OriginalBytes, x.Unsized))
	}
	return strings.Join(out, "\n")
}

func TestRC20TheSumsOfTheLibrary(t *testing.T) {
	st := storetest.Open(t)
	theLibrary(t, st)
	ctx := context.Background()

	got, err := st.LibraryStorage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := store.LibraryStorage{
		// m1, m2, m3, e1, e3
		PackagesBytes: 300 + 100 + 50 + 70 + 20,
		// m1 and x1's file, m2's two, m4 and m5 once, m6 and m7 once, m8,
		// m11, e1, e3, the orphan, the track
		OriginalsBytes: 1000 + 40 + 400 + 500 + 200 + 600 + 250 + 17 + 700 + 80 + 11 + 13,
		// x1, x4 and x5 packaged; x7 and x8 waiting
		ExtrasBytes: 30 + 7 + 3 + 5 + 6,
		Titles:      12,
		// m9's file and package, x6's file and package
		Unsized: 4,
	}
	if got != want {
		t.Errorf("the library takes\n %+v, want\n %+v", got, want)
	}

	titles, err := st.LargestTitles(ctx, 200, 0)
	if err != nil {
		t.Fatal(err)
	}
	wantRows := strings.Join([]string{
		"m1 movie 1999 330+1040 u0",
		"m2 movie - 107+900 u0",
		"s1 series - 90+786 u0",
		"m6 movie - 0+600 u0",
		"m7 movie - 0+600 u0",
		"m8 movie - 0+250 u0",
		"m4 movie - 0+200 u0",
		"m5 movie - 0+200 u0",
		"m3 movie - 53+0 u0",
		"m11 movie - 0+17 u0",
		"m10 movie - 0+5 u0",
		"m9 movie - 0+0 u4",
	}, "\n")
	if got := rows(titles); got != wantRows {
		t.Errorf("the titles:\n%s\nwant:\n%s", got, wantRows)
	}
	if len(titles) > 0 && titles[0].Title != "Movie m1" {
		t.Errorf("the first title is named %q", titles[0].Title)
	}

	// A title without extras and without a file it shares takes what the
	// catalog's list says of it (Item.originalBytes, packageBytes).
	sizes, err := st.SizesOf(ctx, []string{"m6", "m8", "m11"})
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range titles {
		z, ok := sizes[x.ID]
		if !ok {
			continue
		}
		var o, p int64
		if z.OriginalBytes != nil {
			o = *z.OriginalBytes
		}
		if z.PackageBytes != nil {
			p = *z.PackageBytes
		}
		if o != x.OriginalBytes || p != x.PackageBytes {
			t.Errorf("%s: the list says %d+%d, the sums %d+%d", x.ID, p, o, x.PackageBytes, x.OriginalBytes)
		}
	}

	// Pages are of one order, each title once.
	var paged []string
	for offset := int32(0); offset < 15; offset += 5 {
		page, err := st.LargestTitles(ctx, 5, offset)
		if err != nil {
			t.Fatal(err)
		}
		paged = append(paged, rows(page))
	}
	if got := strings.Join(paged, "\n"); got != wantRows {
		t.Errorf("the pages of 5:\n%s\nwant:\n%s", got, wantRows)
	}
}

// limit is 1 to 200, else 50; an offset below 0 is 0.
func TestRC20ThePagesOfTheLargestTitles(t *testing.T) {
	st := storetest.Open(t)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_items (id, type, title)
		SELECT 'm' || lpad(n::text, 3, '0'), 'movie', 'Movie ' || n FROM generate_series(1, 210) n`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, sizebytes, isprimary)
		SELECT 'f' || n, 'm' || lpad(n::text, 3, '0'), '/media/' || n || '.mkv', n, true FROM generate_series(1, 210) n`)
	for _, c := range []struct {
		limit, offset int32
		n             int
		first         string
	}{
		{0, 0, 50, "m210"}, {-1, 0, 50, "m210"}, {201, 0, 50, "m210"}, {1, 0, 1, "m210"}, {200, 0, 200, "m210"},
		{3, -7, 3, "m210"}, {3, 2, 3, "m208"}, {200, 200, 10, "m010"}, {50, 210, 0, ""},
	} {
		page, err := st.LargestTitles(context.Background(), c.limit, c.offset)
		if err != nil {
			t.Fatal(err)
		}
		first := ""
		if len(page) > 0 {
			first = page[0].ID
		}
		if len(page) != c.n || first != c.first {
			t.Errorf("limit %d offset %d: %d titles from %q, want %d from %q", c.limit, c.offset, len(page), first, c.n, c.first)
		}
	}
}

// A catalog without the migrations that add sources, extras and the names of
// files adds up what it has.
func TestRC20ACatalogWithoutSourcesAndExtras(t *testing.T) {
	st := storetest.OpenBase(t)
	ctx := context.Background()
	got, err := st.LibraryStorage(ctx)
	if err != nil || got != (store.LibraryStorage{}) {
		t.Fatalf("an empty catalog takes %+v %v", got, err)
	}
	if titles, err := st.LargestTitles(ctx, 0, 0); err != nil || len(titles) != 0 {
		t.Fatalf("an empty catalog's titles: %v %v", titles, err)
	}
	storetest.AddItem(t, st, "m1", "movie", "A film", "")
	file(t, st, "m1", "/media/a.mkv", 1000)
	packaged(t, st, "p-m1", "m1", 300)
	got, err = st.LibraryStorage(ctx)
	if want := (store.LibraryStorage{PackagesBytes: 300, OriginalsBytes: 1000, Titles: 1}); err != nil || got != want {
		t.Errorf("it takes %+v %v, want %+v", got, err, want)
	}
	titles, err := st.LargestTitles(ctx, 0, 0)
	if got, want := rows(titles), "m1 movie - 300+1000 u0"; err != nil || got != want {
		t.Errorf("its titles: %q %v, want %q", got, err, want)
	}
}
