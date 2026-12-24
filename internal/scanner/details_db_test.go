package scanner

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/zaentrum/katalog-manager/db/migrations"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C9 of the specification: details read from the files beside a
// title. Every title here is made up.

// enrichmentAsked is enrichment as a test sees it asked again: "id" a time,
// "id genres" where the catalog notes the title's genres as a file's that is
// gone.
type enrichmentAsked struct {
	st  *store.Store
	mu  sync.Mutex
	got []string
}

func (a *enrichmentAsked) EnrichAfterFile(ctx context.Context, id string) {
	gone, err := a.st.GenresGone(ctx, a.st.Pool(), id)
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case err != nil:
		id += " " + err.Error()
	case gone:
		id += " genres"
	}
	a.got = append(a.got, id)
}

// sidecarShare is a catalog with a default folder whose enrichment is asked.
func sidecarShare(t *testing.T) (*legacy, *enrichmentAsked) {
	t.Helper()
	f := newLegacy(t, storetest.Open(t))
	asked := &enrichmentAsked{st: f.st}
	f.s.WithEnrichment(asked)
	return f, asked
}

// asked are the askings since the last call, once the scan's are through.
func (f *legacy) asked(a *enrichmentAsked) string {
	f.s.running.Wait()
	a.mu.Lock()
	defer a.mu.Unlock()
	sort.Strings(a.got)
	out := strings.Join(a.got, ",")
	a.got = nil
	return out
}

func nfo(root, body string) string {
	return `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n<" + root + ">" + body + "</" + root + ">\n"
}

// put writes the file rel under the root, its time set apart from the one
// before, so that a rewrite is a change.
func (f *legacy) put(t *testing.T, rel, content string) string {
	t.Helper()
	p := filepath.Join(f.root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func (f *legacy) remove(t *testing.T, rel string) {
	t.Helper()
	if err := os.Remove(filepath.Join(f.root, rel)); err != nil {
		t.Fatal(err)
	}
}

// itemOf is the item of the file rel, "" for none.
func (f *legacy) itemOf(t *testing.T, rel string) string {
	t.Helper()
	var id string
	if err := f.st.Pool().QueryRow(context.Background(), `SELECT COALESCE((SELECT item_id FROM com_nalet_katalog_playbackassets
		WHERE path = $1), '')`, filepath.Join(f.root, rel)).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// says is what the item holds: "title|sort title|year|description|rating|genres".
func says(t *testing.T, st *store.Store, id string) string {
	t.Helper()
	var s string
	if err := st.Pool().QueryRow(context.Background(), `SELECT concat_ws('|', title, sorttitle, COALESCE(year::text, '-'),
			COALESCE(description, '-'), COALESCE(rating::text, '-'),
			COALESCE((SELECT string_agg(g.name, ',' ORDER BY g.name) FROM com_nalet_katalog_itemgenres x
				JOIN com_nalet_katalog_genres g ON g.id = x.genre_id WHERE x.item_id = i.id), '-'))
		FROM com_nalet_katalog_items i WHERE id = $1`, id).Scan(&s); err != nil {
		t.Fatalf("item %q: %v", id, err)
	}
	return s
}

func (f *legacy) says(t *testing.T, rel string) string {
	t.Helper()
	return says(t, f.st, f.itemOf(t, rel))
}

// records are the catalog's records of files beside titles, "role path
// readable|unreadable" a line, by path.
func (f *legacy) records(t *testing.T) string {
	t.Helper()
	var s string
	if err := f.st.Pool().QueryRow(context.Background(), `SELECT COALESCE(string_agg(concat_ws(' ', role,
			replace(path, $1, ''), CASE WHEN readable THEN 'readable' ELSE 'unreadable' END), E'\n' ORDER BY path COLLATE "C"), '')
		FROM com_nalet_katalog_sidecarfiles`, f.root+"/").Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

// written says which rows were written last by which transaction: the same
// before and after means nothing was written.
func (f *legacy) written(t *testing.T) string {
	t.Helper()
	var s string
	if err := f.st.Pool().QueryRow(context.Background(), `SELECT concat_ws(' / ',
		(SELECT string_agg(xmin::text || ':' || id, ' ' ORDER BY id) FROM com_nalet_katalog_items),
		(SELECT string_agg(xmin::text || ':' || path, ' ' ORDER BY path) FROM com_nalet_katalog_sidecarfiles),
		(SELECT string_agg(xmin::text || ':' || id, ' ' ORDER BY id) FROM com_nalet_katalog_itemgenres),
		(SELECT string_agg(xmin::text || ':' || id, ' ' ORDER BY id) FROM com_nalet_katalog_genres))`).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

// reported scans the paths under the root as a watched folder's scan does.
func (f *legacy) reported(t *testing.T, rels ...string) scanResult {
	t.Helper()
	var paths []string
	for _, rel := range rels {
		paths = append(paths, filepath.Join(f.root, rel))
	}
	res, err := f.s.walkScan(context.Background(), &scan{beat: func() {}, paths: paths})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

const (
	harbor    = "Invented Harbor (2001)/Invented Harbor (2001)"
	harborMKV = harbor + ".mkv"
	harborNFO = harbor + ".nfo"
	movieBody = `<title>The  Harbour of Glass</title><originaltitle>Le Port de Verre</originaltitle><year>1999</year>
		<plot>A made-up keeper counts ships.</plot><genre>Drama</genre><genre>Mystery</genre><rating>7.44</rating>
		<mpaa>R</mpaa><actor><name>Nobody Real</name></actor><thumb>http://example.invalid/poster.jpg</thumb>
		<uniqueid type="tmdb">42</uniqueid><uniqueid type="imdb">tt0000042</uniqueid>`
	movieSays = "The Harbour of Glass|the harbour of glass|1999|A made-up keeper counts ships.|7.4|Drama,Mystery"
	scanSays  = "Invented Harbor|invented harbor|2001|-|-|-"
)

// A movie takes what the file named as its video says; nothing but the fields
// the specification names; a second scan reads and writes nothing.
func TestLC9AMovieTakesItsDetailsFile(t *testing.T) {
	f, asked := sidecarShare(t)
	f.put(t, harborMKV, "video")
	f.put(t, harborNFO, nfo("movie", movieBody))
	f.scan(t)
	if got := f.says(t, harborMKV); got != movieSays {
		t.Fatalf("says %q, want %q", got, movieSays)
	}
	if got, want := f.records(t), "details "+harborNFO+" readable"; got != want {
		t.Errorf("records %q, want %q", got, want)
	}
	id := f.itemOf(t, harborMKV)
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_itemexternalids WHERE item_id = $1
		AND setby = 'details' AND (source = 'tmdb' AND externalid = '42' OR source = 'imdb' AND externalid = 'tt0000042')`, id); n != 2 {
		t.Errorf("%d of the file's ids are the title's, want 2 (L.C11)", n)
	}
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_sidecarfiles WHERE item_id = $1
		AND gave->>'originalTitle' = 'Le Port de Verre' AND gave->'ids'->>'tmdb' = '42' AND gave->'ids'->>'imdb' = 'tt0000042'`, id); n != 1 {
		t.Error("what the file gave is not kept with its record")
	}
	before := f.written(t)
	f.scan(t)
	f.reported(t, harborNFO)
	f.reported(t, harborMKV)
	if after := f.written(t); after != before {
		t.Errorf("a second scan wrote:\n%s\nbefore:\n%s", after, before)
	}
	if got := f.asked(asked); got != "" {
		t.Errorf("enrichment was asked again: %q", got)
	}
}

// An unchanged file is not read again: its content may change without a scan
// seeing it only when neither size nor time did.
func TestLC9AnUnchangedFileIsNotReadAgain(t *testing.T) {
	f, _ := sidecarShare(t)
	f.put(t, harborMKV, "video")
	p := f.put(t, harborNFO, nfo("movie", `<title>First Words</title>`))
	f.scan(t)
	info, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	f.put(t, harborNFO, nfo("movie", `<title>Other Words</title>`))
	if err := os.Chtimes(p, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	f.scan(t)
	if got := f.says(t, harborMKV); !strings.HasPrefix(got, "First Words|") {
		t.Errorf("a file of the same size and time was read again: %q", got)
	}
	later := info.ModTime().Add(time.Second)
	if err := os.Chtimes(p, later, later); err != nil {
		t.Fatal(err)
	}
	f.scan(t)
	if got := f.says(t, harborMKV); !strings.HasPrefix(got, "Other Words|") {
		t.Errorf("a file of another time was not read: %q", got)
	}
	// Another size alone is another file too, as a copy that keeps times makes.
	f.put(t, harborNFO, nfo("movie", `<title>Words Of A Longer Kind</title>`))
	if err := os.Chtimes(p, later, later); err != nil {
		t.Fatal(err)
	}
	f.scan(t)
	if got := f.says(t, harborMKV); !strings.HasPrefix(got, "Words Of A Longer Kind|") {
		t.Errorf("a file of another size was not read: %q", got)
	}
}

// movie.nfo is the movie's where the folder holds no other title's video; an
// extra is no title's; a file named as the video goes before it. Names are
// matched whatever their letters' case.
func TestLC9MovieNfoWhereTheFolderHoldsNoOtherTitle(t *testing.T) {
	f, asked := sidecarShare(t)
	f.put(t, "Alone/Quiet Reel.mkv", "1")
	f.put(t, "Alone/Quiet Reel-trailer.mkv", "t")
	f.put(t, "Alone/MOVIE.NFO", nfo("movie", `<title>Alone With Its File</title>`))
	f.put(t, "Both/Paper Kite.mkv", "2")
	f.put(t, "Both/movie.nfo", nfo("movie", `<title>From movie.nfo</title>`))
	f.put(t, "Both/paper KITE.Nfo", nfo("movie", `<title>Named As Its Video</title>`))
	f.put(t, "Flat/Tin Lantern.mkv", "3")
	f.put(t, "Flat/Copper Lantern.mkv", "4")
	f.put(t, "Flat/movie.nfo", nfo("movie", `<title>Whose Is This</title>`))
	f.scan(t)
	for rel, want := range map[string]string{
		"Alone/Quiet Reel.mkv":    "Alone With Its File",
		"Both/Paper Kite.mkv":     "Named As Its Video",
		"Flat/Tin Lantern.mkv":    "Tin Lantern",
		"Flat/Copper Lantern.mkv": "Copper Lantern",
	} {
		if got, _, _ := strings.Cut(f.says(t, rel), "|"); got != want {
			t.Errorf("%s: title %q, want %q", rel, got, want)
		}
	}
	// Another title's video arrives: movie.nfo is no longer the first one's.
	id := f.itemOf(t, "Alone/Quiet Reel.mkv")
	f.put(t, "Alone/Second Reel.mkv", "5")
	f.scan(t)
	if got, want := f.records(t), "details Both/paper KITE.Nfo readable"; got != want {
		t.Errorf("records %q, want %q", got, want)
	}
	if got := f.asked(asked); got != id {
		t.Errorf("enrichment asked %q, want %q", got, id)
	}
}

// A show takes tvshow.nfo of the folder that names it, an episode the file
// named as its video; a file that starts with another element than its title's
// type gives nothing.
func TestLC9ShowsAndEpisodes(t *testing.T) {
	f, _ := sidecarShare(t)
	const dir = "series/Lamp Street (2015)"
	const one, two = dir + "/Season 1/Lamp Street S01E01", dir + "/Season 1/Lamp Street S01E02"
	f.put(t, one+".mkv", "1")
	f.put(t, two+".mkv", "2")
	f.put(t, dir+"/tvshow.nfo", nfo("tvshow", `<title>Lamp Street Stories</title><plot>About a street.</plot>
		<premiered>2014-03-01</premiered><genre>Comedy</genre>`))
	f.put(t, one+".nfo", nfo("episodedetails", `<title>The First Lamp</title><aired>2014-03-01</aired><plot>It is lit.</plot>`)+
		nfo("episodedetails", `<title>A Second Root</title>`))
	f.put(t, two+".nfo", nfo("movie", `<title>Not An Episode</title>`))
	// No folder names the show: no tvshow.nfo is read, not the root's either.
	f.put(t, "Night Train S01E01.mkv", "3")
	f.put(t, "tvshow.nfo", nfo("tvshow", `<title>Nobody's Show</title>`))
	f.put(t, "series/tvshow.nfo", nfo("tvshow", `<title>Nobody's Show Either</title>`))
	f.scan(t)

	ids := map[string]string{}
	for _, rel := range []string{one, two} {
		ids[rel] = f.itemOf(t, rel+".mkv")
	}
	var series string
	if err := f.st.Pool().QueryRow(context.Background(), `SELECT parent_id FROM com_nalet_katalog_items WHERE id = $1`,
		ids[one]).Scan(&series); err != nil {
		t.Fatal(err)
	}
	if got, want := says(t, f.st, series), "Lamp Street Stories|lamp street stories|2014|About a street.|-|Comedy"; got != want {
		t.Errorf("the series says %q, want %q", got, want)
	}
	if got, want := says(t, f.st, ids[one]), "The First Lamp|the first lamp|2014|It is lit.|-|-"; got != want {
		t.Errorf("the first episode says %q, want %q", got, want)
	}
	if got := says(t, f.st, ids[two]); strings.Contains(got, "Not An Episode") {
		t.Errorf("a movie's file was given to an episode: %q", got)
	}
	want := "details " + one + ".nfo readable\ndetails " + two + ".nfo unreadable\ndetails " + dir + "/tvshow.nfo readable"
	got := strings.Split(f.records(t), "\n")
	sort.Strings(got)
	wanted := strings.Split(want, "\n")
	sort.Strings(wanted)
	if strings.Join(got, "\n") != strings.Join(wanted, "\n") {
		t.Errorf("records:\n%s\nwant:\n%s", strings.Join(got, "\n"), want)
	}
	// The series is found by the name the scanner made it under, whatever the
	// file calls it.
	f.put(t, dir+"/Season 1/Lamp Street S01E03.mkv", "4")
	f.scan(t)
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE type = 'series'
		AND scantitle LIKE 'lamp%'`); n != 1 {
		t.Errorf("%d series of the show", n)
	}
}

// In an added folder of a shows library the folder of the show is the first
// under it; the library's own folder names none.
func TestLC9ShowsInAnAddedFolder(t *testing.T) {
	f := newShare(t, storetest.Open(t))
	addFolder(t, f.st, "cartoons", "shows", "/media/cartoons")
	f.put(t, "cartoons/Blue Boat/Blue Boat S01E01.mkv", "1")
	f.put(t, "cartoons/Blue Boat/tvshow.nfo", nfo("tvshow", `<title>The Blue Boat</title>`))
	f.put(t, "cartoons/tvshow.nfo", nfo("tvshow", `<title>Every Show At Once</title>`))
	f.put(t, "cartoons/Red Cart S01E01.mkv", "2")
	f.scan(t)
	if got, want := f.records(t), "details cartoons/Blue Boat/tvshow.nfo readable"; got != want {
		t.Errorf("records %q, want %q", got, want)
	}
}

// In a library's own folder too, a tvshow.nfo that names another show does not
// make the two one.
func TestLC9ATvshowFileMergesNoShowsInAnAddedFolder(t *testing.T) {
	f := newShare(t, storetest.Open(t))
	addFolder(t, f.st, "cartoons", "shows", "/media/cartoons")
	f.put(t, "cartoons/Blue Boat/Blue Boat S01E01.mkv", "1")
	f.scan(t)
	f.put(t, "cartoons/Blue Boat/tvshow.nfo", nfo("tvshow", `<title>Red Cart</title>`))
	f.scan(t)
	f.put(t, "cartoons/Red Cart/Red Cart S01E01.mkv", "2")
	f.scan(t)
	f.put(t, "cartoons/Red Cart/Red Cart S01E02.mkv", "3")
	f.put(t, "cartoons/Blue Boat/Blue Boat S01E02.mkv", "4")
	f.scan(t)
	var got string
	if err := f.st.Pool().QueryRow(context.Background(), `SELECT string_agg(concat_ws('|', s.scantitle,
			(SELECT count(*) FROM com_nalet_katalog_items e WHERE e.parent_id = s.id)::text), ', ' ORDER BY s.scantitle)
		FROM com_nalet_katalog_items s WHERE s.type = 'series'`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if want := "blue boat|2, red cart|2"; got != want {
		t.Errorf("shows %q, want %q", got, want)
	}
}

// A show in two folders takes both files, the first by path winning a field.
func TestLC9AShowInTwoFolders(t *testing.T) {
	f, asked := sidecarShare(t)
	f.put(t, "series/Salt Road/Salt Road S01E01.mkv", "1")
	f.put(t, "tv/Salt Road/Salt Road S02E01.mkv", "2")
	f.put(t, "series/Salt Road/tvshow.nfo", nfo("tvshow", `<title>Salt Road, The First</title>`))
	f.put(t, "tv/Salt Road/tvshow.nfo", nfo("tvshow", `<title>Salt Road, The Second</title><plot>Only here.</plot>`))
	f.scan(t)
	var series string
	if err := f.st.Pool().QueryRow(context.Background(), `SELECT id FROM com_nalet_katalog_items WHERE type = 'series'`).Scan(&series); err != nil {
		t.Fatal(err)
	}
	const both = "Salt Road, The First|salt road, the first|-|Only here.|-|-"
	if got := says(t, f.st, series); got != both {
		t.Errorf("says %q, want %q", got, both)
	}
	before := f.written(t)
	f.scan(t)
	if f.written(t) != before {
		t.Error("a second scan wrote")
	}
	// The second folder's file goes: what it alone gave is enrichment's.
	f.remove(t, "tv/Salt Road/tvshow.nfo")
	f.scan(t)
	if got, want := f.records(t), "details series/Salt Road/tvshow.nfo readable"; got != want {
		t.Errorf("records %q, want %q", got, want)
	}
	if got := f.asked(asked); got != series {
		t.Errorf("enrichment asked %q, want %q", got, series)
	}
}

// What a person typed or locked goes before the file, and the file before
// what was there; a title given back takes the file's values again.
func TestLC9WhoWins(t *testing.T) {
	ctx := context.Background()
	f, asked := sidecarShare(t)
	f.put(t, "Locked/Stone Well.mkv", "1")
	f.put(t, "Typed/Iron Gate.mkv", "2")
	f.scan(t)
	locked, typed := f.itemOf(t, "Locked/Stone Well.mkv"), f.itemOf(t, "Typed/Iron Gate.mkv")
	yes, no := true, false
	if _, err := f.st.UpdateItem(ctx, locked, store.ItemWrite{MetadataLocked: &yes}); err != nil {
		t.Fatal(err)
	}
	title, year, rating := "What A Person Typed", int32(1950), 3.0
	// A form sends back the description unchanged: that sets nothing.
	empty := ""
	if _, err := f.st.UpdateItem(ctx, typed, store.ItemWrite{Title: &title, SortTitle: &title, Year: &year,
		Rating: &rating, Description: &empty, MetadataLocked: &no}); err != nil {
		t.Fatal(err)
	}
	if err := f.st.SetItemGenres(ctx, typed, []string{"Typed Genre"}); err != nil {
		t.Fatal(err)
	}
	f.put(t, "Locked/Stone Well.nfo", nfo("movie", movieBody))
	f.put(t, "Typed/Iron Gate.nfo", nfo("movie", movieBody))
	f.scan(t)
	if got, want := says(t, f.st, locked), "Stone Well|stone well|-|-|-|-"; got != want {
		t.Errorf("the locked title says %q, want %q", got, want)
	}
	const mine = "What A Person Typed|What A Person Typed|1950|A made-up keeper counts ships.|3.0|Typed Genre"
	if got := says(t, f.st, typed); got != mine {
		t.Errorf("the typed title says %q, want %q", got, mine)
	}
	// The file goes: nothing of what a person typed is enrichment's by that.
	f.remove(t, "Typed/Iron Gate.nfo")
	f.remove(t, "Locked/Stone Well.nfo")
	f.scan(t)
	if got := f.asked(asked); got != typed {
		t.Errorf("enrichment asked %q, want %q (its description alone)", got, typed)
	}
	f.put(t, "Locked/Stone Well.nfo", nfo("movie", movieBody))
	f.put(t, "Typed/Iron Gate.nfo", nfo("movie", movieBody))
	f.scan(t)
	// Given back: locked and unlocked again, the files' values return.
	for _, id := range []string{locked, typed} {
		if _, err := f.st.UpdateItem(ctx, id, store.ItemWrite{MetadataLocked: &yes}); err != nil {
			t.Fatal(err)
		}
		if _, err := f.st.UpdateItem(ctx, id, store.ItemWrite{MetadataLocked: &no}); err != nil {
			t.Fatal(err)
		}
	}
	f.scan(t)
	for _, id := range []string{locked, typed} {
		if got := says(t, f.st, id); got != movieSays {
			t.Errorf("given back, the title says %q, want %q", got, movieSays)
		}
	}
}

// A file that comes later is read; one that changes is read again; one that
// goes is enrichment's again; one that breaks keeps what it gave.
func TestLC9AFileThatComesChangesAndGoes(t *testing.T) {
	f, asked := sidecarShare(t)
	f.put(t, harborMKV, "video")
	f.scan(t)
	id := f.itemOf(t, harborMKV)
	if got := says(t, f.st, id); got != scanSays {
		t.Fatalf("says %q, want %q", got, scanSays)
	}
	f.put(t, harborNFO, nfo("movie", movieBody))
	f.scan(t)
	if got := says(t, f.st, id); got != movieSays {
		t.Fatalf("says %q, want %q", got, movieSays)
	}
	f.put(t, harborNFO, nfo("movie", `<title>Changed Title</title><originaltitle>Un Autre</originaltitle><genre>Western</genre><year>2005</year>
		<plot>A made-up keeper counts ships.</plot><rating>7.4</rating>`))
	f.scan(t)
	const changed = "Changed Title|changed title|2005|A made-up keeper counts ships.|7.4|Western"
	if got := says(t, f.st, id); got != changed {
		t.Fatalf("says %q, want %q", got, changed)
	}
	if got := f.asked(asked); got != "" {
		t.Errorf("a changed file asked enrichment: %q", got)
	}

	f.put(t, harborNFO, "<movie><title>Broken")
	f.scan(t)
	if got := says(t, f.st, id); got != changed {
		t.Errorf("a broken file changed the title: %q", got)
	}
	if got, want := f.records(t), "details "+harborNFO+" unreadable"; got != want {
		t.Errorf("records %q, want %q", got, want)
	}
	if got := f.asked(asked); got != "" {
		t.Errorf("a broken file asked enrichment: %q", got)
	}

	// A field the file gives no more is enrichment's again.
	f.put(t, harborNFO, nfo("movie", `<title>Only A Title Now</title>`))
	f.scan(t)
	if got := f.asked(asked); got != id+" genres" {
		t.Errorf("enrichment asked %q, want %q", got, id+" genres")
	}
	if got, err := f.st.OriginalTitleOf(context.Background(), id); err != nil || got != "" {
		t.Errorf("K.C6: an original title the file gives no more stays: %q, %v", got, err)
	}

	f.remove(t, harborNFO)
	f.scan(t)
	if got := f.records(t); got != "" {
		t.Errorf("a file that went is still recorded: %q", got)
	}
	// The genre stays noted as a file's until enrichment takes it back.
	if got := f.asked(asked); got != id+" genres" {
		t.Errorf("enrichment asked %q, want %q", got, id+" genres")
	}
	// Title and year are the scanner's again at once; what else the file gave
	// stays until enrichment gives others.
	if got, want := says(t, f.st, id), "Invented Harbor|invented harbor|2001|A made-up keeper counts ships.|7.4|Western"; got != want {
		t.Errorf("says %q, want %q", got, want)
	}
}

// A show's folder that went takes its file with it: what it alone gave is
// enrichment's again.
func TestLC9AShowsSecondFolderThatWent(t *testing.T) {
	f, asked := sidecarShare(t)
	f.put(t, "series/Salt Road/Salt Road S01E01.mkv", "1")
	f.put(t, "tv/Salt Road/Salt Road S02E01.mkv", "2")
	f.put(t, "series/Salt Road/tvshow.nfo", nfo("tvshow", `<title>Salt Road, The First</title>`))
	f.put(t, "tv/Salt Road/tvshow.nfo", nfo("tvshow", `<plot>Only here.</plot>`))
	f.scan(t)
	if got := f.asked(asked); got != "" {
		t.Fatalf("enrichment asked %q", got)
	}
	var series string
	if err := f.st.Pool().QueryRow(context.Background(), `SELECT id FROM com_nalet_katalog_items WHERE type = 'series'`).Scan(&series); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(f.root, "tv", "Salt Road")); err != nil {
		t.Fatal(err)
	}
	f.scan(t)
	if got, want := f.records(t), "details series/Salt Road/tvshow.nfo readable"; got != want {
		t.Errorf("records %q, want %q", got, want)
	}
	if got := f.asked(asked); got != series {
		t.Errorf("enrichment asked %q, want %q", got, series)
	}
}

// A details file that comes while a scan runs, its video still being written,
// is read at the scan's second look: the folder is listed again for it.
func TestLC9AFileThatComesDuringAScan(t *testing.T) {
	f, _ := sidecarShare(t)
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_settings SET valuetext = '2s' WHERE key = 'scan.settle'`)
	old := filepath.Join(f.root, "Reels/Amber Reel.mkv")
	f.put(t, "Reels/Amber Reel.mkv", "1")
	past := time.Now().Add(-time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	f.put(t, "Reels/Birch Reel.mkv", "2")
	came := false
	if _, err := f.s.walk(context.Background(), func() {
		if !came && storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_items`) == 1 {
			came = true
			f.put(t, "Reels/Birch Reel.nfo", nfo("movie", `<title>Came Meanwhile</title>`))
		}
	}); err != nil {
		t.Fatal(err)
	}
	if !came {
		t.Fatal("the file did not come during the scan")
	}
	if got, _, _ := strings.Cut(f.says(t, "Reels/Birch Reel.mkv"), "|"); got != "Came Meanwhile" {
		t.Errorf("title %q", got)
	}
}

// Files that cannot be read are named among the scan's files, stop nothing,
// and are not written again by the next scan. Plain text under a details
// file's name, or nothing at all, is named once for each change of it.
func TestLC9FilesThatCannotBeRead(t *testing.T) {
	f := newShare(t, storetest.Open(t))
	addFolder(t, f.st, "films", "movies", "/media/films")
	bad := map[string]string{
		"broken":   "<movie><title>Half",
		"other":    nfo("html", `<title>A Page</title>`),
		"plain":    "https://example.invalid/title/42",
		"empty":    "",
		"oversize": nfo("movie", "<title>Too Big</title><plot>"+strings.Repeat("x", 1<<20)+"</plot>"),
		"bomb": `<?xml version="1.0"?><!DOCTYPE movie [<!ENTITY a "aaaaaaaaaa"><!ENTITY b "&a;&a;&a;&a;&a;&a;&a;&a;">]>` +
			`<movie><title>&b;</title></movie>`,
		"external": `<?xml version="1.0"?><!DOCTYPE movie [<!ENTITY x SYSTEM "file:///etc/hosts">]><movie><title>&x;</title></movie>`,
		"deep":     "<movie>" + strings.Repeat("<a>", 5000) + strings.Repeat("</a>", 5000) + "</movie>",
		"unknown":  `<?xml version="1.0" encoding="made-up-1"?><movie><title>T</title></movie>`,
	}
	for name, content := range bad {
		f.put(t, "films/"+name+".mkv", name)
		f.put(t, "films/"+name+".nfo", content)
	}
	for _, name := range []string{"dangling", "pipe", "folder", "closed", "fine"} {
		f.put(t, "films/"+name+".mkv", name)
	}
	films := filepath.Join(f.root, "films")
	if err := os.Symlink(filepath.Join(films, "nowhere"), filepath.Join(films, "dangling.nfo")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(films, "pipe.nfo"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(films, "folder.nfo"), 0o755); err != nil {
		t.Fatal(err)
	}
	closed := f.put(t, "films/closed.nfo", nfo("movie", `<title>Closed</title>`))
	if err := os.Chmod(closed, 0); err != nil {
		t.Fatal(err)
	}
	utf := utf16.Encode([]rune(`<?xml version="1.0" encoding="UTF-16"?><movie><title>Sixteen Bits</title></movie>`))
	raw := []byte{0xFF, 0xFE}
	for _, u := range utf {
		raw = append(raw, byte(u), byte(u>>8))
	}
	f.put(t, "films/fine.nfo", string(raw))

	_, listed := f.scanned(t, "films")
	want := []string{"bomb", "broken", "dangling", "deep", "empty", "external", "other", "oversize", "pipe", "plain", "unknown"}
	if os.Getuid() != 0 {
		want = append(want, "closed")
		sort.Strings(want)
	}
	var got []string
	for _, line := range strings.Split(listed, "\n") {
		if name, ok := strings.CutPrefix(line, "passed details-unreadable media:/media/films/"); ok {
			got = append(got, strings.TrimSuffix(name, ".nfo"))
		}
	}
	sort.Strings(got)
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("listed unreadable:\n%v\nwant:\n%v\nall:\n%s", got, want, listed)
	}
	if title, _, _ := strings.Cut(f.says(t, "films/fine.mkv"), "|"); title != "Sixteen Bits" {
		t.Errorf("the UTF-16 file gave %q", title)
	}
	for _, name := range want {
		if title, _, _ := strings.Cut(f.says(t, "films/"+name+".mkv"), "|"); !strings.EqualFold(title, name) {
			t.Errorf("%s: an unreadable file gave the title %q", name, title)
		}
	}
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_sidecarfiles WHERE NOT readable`); n != len(want) {
		t.Errorf("%d records unreadable, want %d", n, len(want))
	}
	// The scan's list names each with its reason, and again at the next scan,
	// which writes nothing of them: all but the empty one and the plain text,
	// which the scan that read them named.
	before := f.written(t)
	_, again := f.scanned(t, "films")
	if n := strings.Count(again, model.ScanDetailsUnreadable); n != len(want)-2 {
		t.Errorf("the second scan lists %d, want %d:\n%s", n, len(want)-2, again)
	}
	if strings.Contains(again, "plain.nfo") || strings.Contains(again, "empty.nfo") {
		t.Errorf("plain text named again:\n%s", again)
	}
	if after := f.written(t); after != before {
		t.Errorf("a second scan wrote:\n%s\nbefore:\n%s", after, before)
	}
	// Changed, the note is named once more.
	f.put(t, "films/plain.nfo", "another note, and a longer one than before")
	_, changed := f.scanned(t, "films")
	_, after := f.scanned(t, "films")
	if !strings.Contains(changed, "plain.nfo") || strings.Contains(after, "plain.nfo") {
		t.Errorf("a changed note:\n%s\nthen:\n%s", changed, after)
	}
}

// A file that cannot be read and changed less than scan.settle ago may still
// be being written: nothing is said of it, and a scan of reported paths tries
// it again. A whole one is read at once.
func TestLC9AFileStillBeingWritten(t *testing.T) {
	f, _ := sidecarShare(t)
	f.put(t, harborMKV, "video")
	f.put(t, "Whole/Glass Moth.mkv", "2")
	f.scan(t)
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_settings SET valuetext = '1h' WHERE key = 'scan.settle'`)
	half := f.put(t, harborNFO, "<movie><title>Half Wri")
	f.put(t, "Whole/Glass Moth.nfo", nfo("movie", `<title>The Glass Moth</title>`))
	res := f.reported(t, harborNFO, "Whole/Glass Moth.nfo")
	if got := f.records(t); got != "details Whole/Glass Moth.nfo readable" {
		t.Errorf("records %q", got)
	}
	if len(res.again) != 1 || res.again[0] != half {
		t.Errorf("tried again %q, want %q", res.again, half)
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(half, old, old); err != nil {
		t.Fatal(err)
	}
	f.scan(t)
	if got := f.records(t); got != "details "+harborNFO+" unreadable\ndetails Whole/Glass Moth.nfo readable" {
		t.Errorf("settled and broken: records %q", got)
	}
}

// A link is followed, as a video's is, also out of the library's folder.
func TestLC9ALinkedFileIsReadAsALinkedVideoIs(t *testing.T) {
	f, _ := sidecarShare(t)
	f.put(t, harborMKV, "video")
	outside := filepath.Join(t.TempDir(), "elsewhere.nfo")
	if err := os.WriteFile(outside, []byte(nfo("movie", `<title>Linked Words</title>`)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(f.root, harborNFO)); err != nil {
		t.Fatal(err)
	}
	f.scan(t)
	if got, _, _ := strings.Cut(f.says(t, harborMKV), "|"); got != "Linked Words" {
		t.Errorf("title %q", got)
	}
}

// A scan of the paths reported reads a details file that came, changed or
// went when it is all that was reported.
func TestLC9AScanOfTheDetailsFileAlone(t *testing.T) {
	f, asked := sidecarShare(t)
	const dir = "series/Lamp Street"
	f.put(t, harborMKV, "video")
	f.put(t, "Flat/Tin Lantern.mkv", "2")
	f.put(t, dir+"/Season 1/Lamp Street S01E01.mkv", "3")
	f.scan(t)
	movie, lantern := f.itemOf(t, harborMKV), f.itemOf(t, "Flat/Tin Lantern.mkv")
	f.put(t, harborNFO, nfo("movie", movieBody))
	f.put(t, "Flat/movie.nfo", nfo("movie", `<title>Lantern's Own</title>`))
	f.put(t, dir+"/tvshow.nfo", nfo("tvshow", `<title>Lamp Street Stories</title>`))
	res := f.reported(t, harborNFO, "Flat/movie.nfo", dir+"/tvshow.nfo")
	if res.itemsInserted != 0 {
		t.Errorf("%d titles made", res.itemsInserted)
	}
	if got := says(t, f.st, movie); got != movieSays {
		t.Errorf("says %q, want %q", got, movieSays)
	}
	if got, _, _ := strings.Cut(says(t, f.st, lantern), "|"); got != "Lantern's Own" {
		t.Errorf("movie.nfo alone reported: title %q", got)
	}
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE type = 'series'
		AND title = 'Lamp Street Stories'`); n != 1 {
		t.Error("tvshow.nfo alone reported: the series is not renamed")
	}
	if got := missing(t, f.st, f.root); got != "" {
		t.Errorf("marked gone: %q", got)
	}
	f.remove(t, harborNFO)
	res = f.reported(t, harborNFO)
	if got := f.records(t); got != "details Flat/movie.nfo readable\ndetails "+dir+"/tvshow.nfo readable" {
		t.Errorf("records after the file went:\n%s", got)
	}
	if got := f.asked(asked); got != movie+" genres" {
		t.Errorf("enrichment asked %q, want %q", got, movie+" genres")
	}
	if got := missing(t, f.st, f.root); got != "" {
		t.Errorf("marked gone: %q", got)
	}
}

// A watched folder reports a details file as it reports a video.
func TestLC9AWatchTakesDetailsFiles(t *testing.T) {
	for name, want := range map[string]bool{"a.nfo": true, "A.NFO": true, "movie.nfo": true, "a.nfo.part": false, "a.txt": false} {
		if watched(name) != want {
			t.Errorf("watched(%q) = %v, want %v", name, !want, want)
		}
	}
}

// With scan.sidecars off no file is read and nothing changes; on again, it is.
func TestLC9TheSettingTurnsItOff(t *testing.T) {
	ctx := context.Background()
	f, asked := sidecarShare(t)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('s9', $1, 'off')`,
		library.SettingScanSidecars)
	f.put(t, harborMKV, "video")
	f.put(t, harborNFO, nfo("movie", movieBody))
	f.scan(t)
	if got := f.records(t); got != "" {
		t.Errorf("off, and recorded %q", got)
	}
	if got := f.says(t, harborMKV); got != scanSays {
		t.Errorf("off, and says %q", got)
	}
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_settings SET valuetext = 'on' WHERE id = 's9'`)
	f.scan(t)
	if got := f.says(t, harborMKV); got != movieSays {
		t.Errorf("on, and says %q", got)
	}
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_settings SET valuetext = 'off' WHERE id = 's9'`)
	f.remove(t, harborNFO)
	f.scan(t)
	if got := f.records(t); got == "" {
		t.Error("off, and the record went")
	}
	if got := f.asked(asked); got != "" {
		t.Errorf("off, and enrichment asked %q", got)
	}
	if err := library.CheckSetting(library.SettingScanSidecars, "maybe"); err == nil {
		t.Error("a value the setting does not take was accepted")
	}
	for _, v := range []string{"", "on", "off", "OFF", "true", "false"} {
		if err := library.CheckSetting(library.SettingScanSidecars, v); err != nil {
			t.Errorf("%q refused: %v", v, err)
		}
	}
	if on, err := library.ScanSidecars(ctx, f.st.Pool()); err != nil || on {
		t.Errorf("off is read as %v %v", on, err)
	}
}

// A title deleted keeps nothing of its files; the files stay where they are.
func TestLC9ADeletedTitleForgetsItsFiles(t *testing.T) {
	ctx := context.Background()
	f, _ := sidecarShare(t)
	f.put(t, harborMKV, "video")
	p := f.put(t, harborNFO, nfo("movie", movieBody))
	f.scan(t)
	id := f.itemOf(t, harborMKV)
	if err := f.st.SetItemGenres(ctx, id, []string{"Mine"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.DeleteItem(ctx, id, store.Deletion{By: "anna", Reason: "a test"}); err != nil {
		t.Fatal(err)
	}
	if n := storetest.Count(t, f.st, `SELECT (SELECT count(*) FROM com_nalet_katalog_sidecarfiles)
		+ (SELECT count(*) FROM com_nalet_katalog_handfields)`); n != 0 {
		t.Errorf("%d rows left of the deleted title", n)
	}
	if _, err := os.Stat(p); err != nil {
		t.Errorf("the file: %v", err)
	}
}

// sidecarSetting is the catalog's rows of scan.sidecars, their values.
func sidecarSetting(t *testing.T, st *store.Store) string {
	t.Helper()
	var s string
	if err := st.Pool().QueryRow(context.Background(), `SELECT COALESCE(string_agg(COALESCE(valuetext, '-'), ','), '')
		FROM com_nalet_katalog_settings WHERE key = $1`, library.SettingScanSidecars).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

const dropSidecarTables = `DROP TABLE com_nalet_katalog_sidecarfiles, com_nalet_katalog_handfields, com_nalet_katalog_beforefiles`

// A new installation reads the files beside titles; one that holds titles
// when it gets the change does not until an admin says so.
func TestLC9TheSettingWhereTitlesExist(t *testing.T) {
	ctx := context.Background()
	t.Run("an empty catalog", func(t *testing.T) {
		st := storetest.Open(t)
		if got := sidecarSetting(t, st); got != "" {
			t.Errorf("the setting is %q, want none", got)
		}
		if on, err := library.ScanSidecars(ctx, st.Pool()); err != nil || !on {
			t.Errorf("read as %v %v, want on", on, err)
		}
	})
	t.Run("a value set before", func(t *testing.T) {
		st := storetest.Open(t)
		storetest.Exec(t, st, dropSidecarTables)
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_items (id, type, title) VALUES ('t1', 'movie', 'A Title')`)
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('s9', $1, 'on')`,
			library.SettingScanSidecars)
		if err := st.EnsureSidecarFiles(ctx); err != nil {
			t.Fatal(err)
		}
		if got := sidecarSetting(t, st); got != "on" {
			t.Errorf("the setting is %q, want the admin's on", got)
		}
	})
	t.Run("switched on by an admin, then started again", func(t *testing.T) {
		st := storetest.Open(t)
		storetest.Exec(t, st, dropSidecarTables)
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_items (id, type, title) VALUES ('t1', 'movie', 'A Title')`)
		if err := st.EnsureSidecarFiles(ctx); err != nil {
			t.Fatal(err)
		}
		if got := sidecarSetting(t, st); got != "off" {
			t.Fatalf("the setting is %q, want off", got)
		}
		if _, err := st.SetSettingByKey(ctx, library.SettingScanSidecars, "on"); err != nil {
			t.Fatal(err)
		}
		if err := st.EnsureSidecarFiles(ctx); err != nil {
			t.Fatal(err)
		}
		storetest.Exec(t, st, migrations.SidecarFiles)
		if got := sidecarSetting(t, st); got != "on" {
			t.Errorf("the setting is %q, want on", got)
		}
		// Removed altogether, the migration run again does not bring it back.
		storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_settings WHERE key = $1`, library.SettingScanSidecars)
		storetest.Exec(t, st, migrations.SidecarFiles)
		if got := sidecarSetting(t, st); got != "" {
			t.Errorf("the setting is %q, want none", got)
		}
	})
}

// The migration runs on a catalog that holds titles, changes none of them, and
// runs again; without it a scan reads no file and fails at nothing.
func TestLC9TheMigrationRunsOnACatalogWithTitles(t *testing.T) {
	ctx := context.Background()
	f, _ := sidecarShare(t)
	storetest.Exec(t, f.st, dropSidecarTables)
	storetest.Exec(t, f.st, `DROP INDEX idx_itemgenres_item`)
	f.put(t, harborMKV, "video")
	f.put(t, harborNFO, nfo("movie", movieBody))
	f.scan(t)
	id := f.itemOf(t, harborMKV)
	if got := says(t, f.st, id); got != scanSays {
		t.Fatalf("without the migration: %q", got)
	}
	title := "Typed Without It"
	if _, err := f.st.UpdateItem(ctx, id, store.ItemWrite{Title: &title}); err != nil {
		t.Fatal(err)
	}
	if err := f.st.SetItemGenres(ctx, id, []string{"Typed"}); err != nil {
		t.Fatal(err)
	}
	before := says(t, f.st, id)
	for range 2 {
		if err := f.st.EnsureSidecarFiles(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got := says(t, f.st, id); got != before {
		t.Errorf("the migration changed the title: %q, was %q", got, before)
	}
	// A title's genres are found by an index, not by reading every title's.
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM pg_indexes
		WHERE schemaname = current_schema() AND indexname = 'idx_itemgenres_item'`); n != 1 {
		t.Errorf("%d indexes of the genres by title", n)
	}
	// It held a title: nothing is read until the setting is switched on.
	f.scan(t)
	if got := f.records(t); got != "" {
		t.Errorf("off, and recorded %q", got)
	}
	if got := says(t, f.st, id); got != before {
		t.Errorf("off, and says %q, was %q", got, before)
	}
	if _, err := f.st.SetSettingByKey(ctx, library.SettingScanSidecars, "on"); err != nil {
		t.Fatal(err)
	}
	f.scan(t)
	if got := f.records(t); got != "details "+harborNFO+" readable" {
		t.Errorf("records %q", got)
	}
}
