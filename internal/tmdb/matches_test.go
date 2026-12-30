package tmdb

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change K.C48: a row is kept of each match of a movie or a series. It rises by
// one with each new match, whatever way the title got its id, and holds the
// match's own length and year and the name and year the title was searched by.
// The films, the shows and their names here are made up.

const (
	kcFilm   = "c4800000-0000-4000-8000-000000000001"
	kcSeries = "c4800000-0000-4000-8000-000000000002"
)

// matchRow is the title's row: the id it speaks of, the revision, who made the
// match and whether when is known, the match's length and year, the name and
// year searched, whether they are settled and whether the name differs.
func matchRow(t *testing.T, st *store.Store, id string) string {
	t.Helper()
	return column(t, st, `SELECT concat_ws(' ', COALESCE(tmdbid, '-'), revision, COALESCE(matchedby, '-'),
			CASE WHEN matchedat IS NULL THEN 'never' ELSE 'at' END, COALESCE(matchminutes::text, '-'),
			COALESCE(matchyear::text, '-'), COALESCE(searchname, '-') || '/' || COALESCE(searchyear::text, '-'),
			CASE WHEN searched THEN 'settled' ELSE 'open' END, CASE WHEN namediffers THEN 'differs' ELSE 'same' END)
		FROM com_nalet_katalog_matches WHERE item_id = $1`, id)
}

func wantRow(t *testing.T, st *store.Store, id, want string) {
	t.Helper()
	if got := matchRow(t, st, id); got != want {
		t.Errorf("the match of %s: %q, want %q", id, got, want)
	}
}

// matchedAt is when the title's match was made.
func matchedAt(t *testing.T, st *store.Store, id string) string {
	t.Helper()
	return column(t, st, `SELECT matchedat::text FROM com_nalet_katalog_matches WHERE item_id = $1`, id)
}

// films is a reference database that knows A Film (10, of 100 minutes), B Film
// (11, of 110) and A Show (20), and finds them by their names.
func films(t *testing.T) (*store.Store, *fakeTMDB, *Service) {
	t.Helper()
	st := storetest.Open(t)
	f := newFakeTMDB(t)
	f.searches = true
	f.movie(10, "A Film")
	f.details("movie/10", map[string]any{"runtime": 100, "original_title": "Een Film"})
	f.movie(11, "B Film")
	f.details("movie/11", map[string]any{"runtime": 110, "release_date": "2022-05-05"})
	f.tv(20, "A Show")
	return st, f, newTestService(t, st, f, "en")
}

func aFilm(t *testing.T, st *store.Store, title string, year int) {
	t.Helper()
	aScanned(t, st, kcFilm, "movie", title, "")
	if year != 0 {
		storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET year = $2 WHERE id = $1`, kcFilm, year)
	}
}

func enrichOne(t *testing.T, s *Service, ctx context.Context, id string) {
	t.Helper()
	if status, msg, err := s.EnrichOne(ctx, id); err != nil || status != statusDone {
		t.Fatalf("the enrichment ends %s %s %v", status, msg, err)
	}
}

func kcIdentify(t *testing.T, s *Service, ctx context.Context, words string, tmdbID int64) string {
	t.Helper()
	var pinned *int64
	if tmdbID != 0 {
		pinned = &tmdbID
	}
	status, msg, err := s.IdentifyOne(ctx, kcFilm, words, pinned)
	if err != nil {
		t.Fatalf("identify: %v %s", err, msg)
	}
	return status
}

func anAutomation() context.Context {
	return auth.WithPrincipal(context.Background(), &auth.Principal{Subject: "a1", Automation: &auth.Automation{}})
}

// K.C48: the first id a search by the title's name finds.
func TestKC48AMatchByTheNameIsKeptWhole(t *testing.T) {
	st, _, s := films(t)
	aFilm(t, st, "A Film", 2019)
	enrichOne(t, s, context.Background(), kcFilm)
	wantRow(t, st, kcFilm, "10 1 ENRICHMENT at 100 2020 A Film/2019 settled same")

	aScanned(t, st, kcSeries, "series", "A Show", "")
	enrichOne(t, s, context.Background(), kcSeries)
	wantRow(t, st, kcSeries, "20 1 ENRICHMENT at - 2021 A Show/- settled same")
}

// K.C48: a series named by its original title is named as its match is.
func TestKC48ASeriesOriginalTitleIsItsNameToo(t *testing.T) {
	st, f, s := films(t)
	f.details("tv/20", map[string]any{"original_name": "Een Show"})
	aScanned(t, st, kcSeries, "series", "Een Show", "")
	id := int64(20)
	if status, msg, err := s.IdentifyOne(anAutomation(), kcSeries, "", &id); err != nil || status != statusDone {
		t.Fatalf("the identify ends %s %s %v", status, msg, err)
	}
	wantRow(t, st, kcSeries, "20 1 AUTOMATION at - 2021 Een Show/- settled same")
}

// K.C48: an admin's words find the match; the name searched stays the file's,
// and every identify that lands counts, on the title's own match too.
func TestKC48AnAdminsWordsMatchATitle(t *testing.T) {
	st, _, s := films(t)
	aFilm(t, st, "Quorvex", 0)
	kcIdentify(t, s, context.Background(), "A Film", 0)
	wantRow(t, st, kcFilm, "10 1 ADMIN at 100 2020 Quorvex/- settled differs")
	at := matchedAt(t, st, kcFilm)

	kcIdentify(t, s, context.Background(), "A Film", 0)
	wantRow(t, st, kcFilm, "10 2 ADMIN at 100 2020 Quorvex/- settled differs")
	if matchedAt(t, st, kcFilm) == at {
		t.Error("an identify on the match the title had did not say when it was made")
	}
	kcIdentify(t, s, context.Background(), "B Film", 0)
	wantRow(t, st, kcFilm, "11 3 ADMIN at 110 2022 Quorvex/- settled differs")
}

// K.C48: an admin's id.
func TestKC48AnAdminsIDMatchesATitle(t *testing.T) {
	st, _, s := films(t)
	aFilm(t, st, "A Film", 0)
	kcIdentify(t, s, context.Background(), "", 10)
	wantRow(t, st, kcFilm, "10 1 ADMIN at 100 2020 A Film/- settled same")
	kcIdentify(t, s, context.Background(), "", 10)
	wantRow(t, st, kcFilm, "10 2 ADMIN at 100 2020 A Film/- settled same")
	kcIdentify(t, s, context.Background(), "", 11)
	wantRow(t, st, kcFilm, "11 3 ADMIN at 110 2022 A Film/- settled differs")
}

// K.C48: an automation's identify makes a match of another id, and none of the
// id the title has.
func TestKC48AnAutomationsIdentify(t *testing.T) {
	st, _, s := films(t)
	aFilm(t, st, "A Film", 0)
	enrichOne(t, s, context.Background(), kcFilm)
	at := matchedAt(t, st, kcFilm)
	kcIdentify(t, s, anAutomation(), "", 10)
	wantRow(t, st, kcFilm, "10 1 ENRICHMENT at 100 2020 A Film/- settled same")
	kcIdentify(t, s, anAutomation(), "A Film", 0)
	wantRow(t, st, kcFilm, "10 1 ENRICHMENT at 100 2020 A Film/- settled same")
	if got := matchedAt(t, st, kcFilm); got != at {
		t.Errorf("an automation's identify on the title's id moved when the match was made: %s, was %s", got, at)
	}
	kcIdentify(t, s, anAutomation(), "B Film", 0)
	wantRow(t, st, kcFilm, "11 2 AUTOMATION at 110 2022 A Film/- settled differs")
}

// K.C48: an id a file was handed over with.
func TestKC48AHandedOverIDMatchesATitle(t *testing.T) {
	st, _, s := films(t)
	aFilm(t, st, "Quorvex", 0)
	handOver(t, st, kcFilm, "tmdb", "10")
	wantRow(t, st, kcFilm, "10 1 ENRICHMENT at - - -/- open same")
	enrichOne(t, s, context.Background(), kcFilm)
	wantRow(t, st, kcFilm, "10 1 ENRICHMENT at 100 2020 Handed Over/- settled differs")
}

// K.C48: an admin's identify is an ADMIN's match also where the id it lands on
// was handed over a moment before, while the words were searched. An
// automation's is none, and words that find nothing leave the hand-over's.
func TestKC48AnIdentifyOnAnIDJustHandedOverIsAnAdminsMatch(t *testing.T) {
	for _, c := range []struct {
		name   string
		ctx    context.Context
		before bool // the title was matched to 10 already
		words  string
		handed string
		want   string
	}{
		{"on the title's own match", context.Background(), true, "A Film", "10", "10 2 ADMIN"},
		{"on a first match", context.Background(), false, "A Film", "10", "10 2 ADMIN"},
		{"words that find nothing", context.Background(), false, "No Such Film", "11", "11 1 ENRICHMENT"},
		{"an automation's", anAutomation(), true, "A Film", "10", "10 1 ENRICHMENT"},
	} {
		t.Run(c.name, func(t *testing.T) {
			st, f, s := films(t)
			aFilm(t, st, "A Film", 0)
			if c.before {
				enrichOne(t, s, context.Background(), kcFilm)
			}
			arrived, release := f.hold("/3/search/movie")
			defer release()
			done := make(chan error, 1)
			go func() {
				status, msg, err := s.IdentifyOne(c.ctx, kcFilm, c.words, nil)
				if err == nil && status != statusDone && c.words != "No Such Film" {
					err = fmt.Errorf("the identify ends %s %s", status, msg)
				}
				done <- err
			}()
			<-arrived
			handOver(t, st, kcFilm, "tmdb", c.handed)
			// The hand-over's own match is the enrichment's.
			release()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			got := column(t, st, `SELECT concat_ws(' ', tmdbid, revision, matchedby) FROM com_nalet_katalog_matches
				WHERE item_id = $1`, kcFilm)
			if got != c.want {
				t.Errorf("%q, want %q", got, c.want)
			}
		})
	}
}

// K.C48: an id a details file gives.
func TestKC48ADetailsFilesIDMatchesATitle(t *testing.T) {
	h := newHousehold(t, config.Config{})
	h.put(t, cellarMKV, "video")
	h.put(t, cellarNFO, movieFile("Dark Cellar", `<uniqueid type="tmdb">11</uniqueid>`))
	h.scanAll(t)
	id := h.item(t, cellarMKV)
	h.enrich(t, id)
	if got := column(t, h.st, `SELECT externalid FROM com_nalet_katalog_itemexternalids WHERE item_id = $1 AND source = 'tmdb'`, id); got != "11" {
		t.Fatalf("the details file's id is not the title's: %q", got)
	}
	if got := matchRow(t, h.st, id); !strings.HasPrefix(got, "11 1 ENRICHMENT at - 2020 ") || !strings.HasSuffix(got, " settled differs") &&
		!strings.HasSuffix(got, " settled same") {
		t.Errorf("the match of a details file's id: %q", got)
	}
}

// K.C48: an id written without the service saying who calls, as a restore does,
// and a server of an older release on this database.
func TestKC48AnIDWrittenBesideTheServiceMatchesATitle(t *testing.T) {
	st, _, s := films(t)
	aFilm(t, st, "A Film", 0)
	if err := store.AddExternalIDs(context.Background(), st.Pool(), kcFilm, map[string]string{"tmdb": "10"}); err != nil {
		t.Fatal(err)
	}
	wantRow(t, st, kcFilm, "10 1 ENRICHMENT at - - -/- open same")
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemexternalids SET externalid = '11' WHERE item_id = $1 AND source = 'tmdb'`, kcFilm)
	wantRow(t, st, kcFilm, "11 2 ENRICHMENT at - - -/- open same")
	// The same id written again is no new match.
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemexternalids SET externalid = '11' WHERE item_id = $1 AND source = 'tmdb'`, kcFilm)
	wantRow(t, st, kcFilm, "11 2 ENRICHMENT at - - -/- open same")
	enrichOne(t, s, context.Background(), kcFilm)
	// A title with an id of nobody's hand-over counts as matched (076's rule), so
	// its name is not taken for the file's.
	wantRow(t, st, kcFilm, "11 2 ENRICHMENT at 110 2022 -/- settled same")
}

// K.C48: a refresh, the sweep and the change lists find the match the title has:
// they renew what is known of it, and leave revision, who and when.
func TestKC48ARefreshRenewsAMatchAndMakesNone(t *testing.T) {
	st, f, s := films(t)
	aFilm(t, st, "A Film", 2019)
	kcIdentify(t, s, context.Background(), "", 10)
	wantRow(t, st, kcFilm, "10 1 ADMIN at 100 2020 A Film/2019 settled same")
	at := matchedAt(t, st, kcFilm)

	ways := map[string]func(){
		"a refresh": func() { enrichOne(t, s, context.Background(), kcFilm) },
		"the sweep": func() {
			storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemprocessingsteps SET status = 'pending'
				WHERE item_id = $1 AND step = 'tmdb'`, kcFilm)
			s.sweepPending(10, "movie")
		},
		"a change list": func() {
			if ok, err := s.refreshChanged(context.Background(), "movie", changeHit{entityID: kcFilm, tmdbID: 10}); !ok || err != nil {
				t.Fatalf("the change was not refreshed: %v %v", ok, err)
			}
		},
	}
	minutes := 120
	for _, name := range []string{"a refresh", "the sweep", "a change list"} {
		minutes++
		f.details("movie/10", map[string]any{"runtime": minutes, "release_date": "2030-01-01", "title": "Another Film",
			"original_title": "Another Film"})
		ways[name]()
		wantRow(t, st, kcFilm, "10 1 ADMIN at "+itoa(int64(minutes))+" 2030 A Film/2019 settled differs")
		if got := matchedAt(t, st, kcFilm); got != at {
			t.Errorf("%s moved when the match was made: %s, was %s", name, got, at)
		}
	}
	// A match that names no length has none.
	f.details("movie/10", map[string]any{"runtime": 0, "release_date": ""})
	enrichOne(t, s, context.Background(), kcFilm)
	wantRow(t, st, kcFilm, "10 1 ADMIN at - - A Film/2019 settled differs")
}

// K.C48: a title that loses its id keeps its row, with none, and the next match
// counts on.
func TestKC48AMatchLostAndFoundAgain(t *testing.T) {
	st, _, s := films(t)
	aFilm(t, st, "A Film", 0)
	enrichOne(t, s, context.Background(), kcFilm)

	// Words that find nothing take no match away (K.C49).
	if status := kcIdentify(t, s, context.Background(), "No Such Film", 0); status != statusNotFound {
		t.Fatalf("the identify ends %s", status)
	}
	wantRow(t, st, kcFilm, "10 1 ENRICHMENT at 100 2020 A Film/- settled same")

	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_itemexternalids WHERE item_id = $1`, kcFilm)
	wantRow(t, st, kcFilm, "- 1 ENRICHMENT at - - A Film/- settled same")
	if c, err := st.MatchChecksOf(context.Background(), []string{kcFilm}); err != nil || c[kcFilm] != nil {
		t.Errorf("a title without a match has a check: %v %v", c[kcFilm], err)
	}
	kcIdentify(t, s, context.Background(), "A Film", 0)
	wantRow(t, st, kcFilm, "10 2 ADMIN at 100 2020 A Film/- settled same")

	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_itemexternalids WHERE item_id = $1 AND source = 'tmdb'`, kcFilm)
	wantRow(t, st, kcFilm, "- 2 ADMIN at - - A Film/- settled same")
	kcIdentify(t, s, context.Background(), "", 10)
	wantRow(t, st, kcFilm, "10 3 ADMIN at 100 2020 A Film/- settled same")
}

// K.C48: two matches of one title at once are two matches, and the row is of the
// one that stands, the last to be put in place (K.C49).
func TestKC48TwoMatchesOfATitleAtOnce(t *testing.T) {
	st, f, s := films(t)
	aFilm(t, st, "Quorvex", 0)
	arrived, release := f.hold("/3/movie/10")
	defer release()
	done := make(chan struct{})
	go func() {
		defer close(done)
		id := int64(10)
		_, _, _ = s.IdentifyOne(context.Background(), kcFilm, "", &id)
	}()
	<-arrived
	kcIdentify(t, s, context.Background(), "", 11)
	release()
	<-done
	wantRow(t, st, kcFilm, "10 2 ADMIN at 100 2020 Quorvex/- settled differs")
}

// K.C48: the name and year each for themselves; one an admin wrote is not the
// file's.
func TestKC48ANameOrAYearByHandIsNotTheFiles(t *testing.T) {
	for name, c := range map[string]struct {
		write store.ItemWrite
		want  string
	}{
		"a name by hand": {store.ItemWrite{Title: ptr("My Own Name")}, "-/2019 settled same"},
		"a year by hand": {store.ItemWrite{Year: ptr(int32(2001))}, "A Film/- settled same"},
	} {
		t.Run(name, func(t *testing.T) {
			st, _, s := films(t)
			aFilm(t, st, "A Film", 2019)
			if _, err := st.UpdateItem(context.Background(), kcFilm, c.write); err != nil {
				t.Fatal(err)
			}
			kcIdentify(t, s, context.Background(), "", 10)
			if got := matchRow(t, st, kcFilm); !strings.HasSuffix(got, " "+c.want) {
				t.Errorf("%q, want it to end %q", got, c.want)
			}
		})
	}
}

func ptr[T any](v T) *T { return &v }

// K.C48: what of the file's name is kept.
func TestKC48TheNameThatIsKept(t *testing.T) {
	year := func(y *int32) string {
		if y == nil {
			return "-"
		}
		return itoa(int64(*y))
	}
	for raw, want := range map[string]string{
		"Quorvex":                    "Quorvex/-",
		"Quorvex 1080p BluRay x264":  "Quorvex/-",
		"Quorvex (2010)":             "Quorvex/2010",
		"Quorvex (2010) 720p":        "Quorvex/2010",
		"Spider-Vex Returns":         "Spider-Vex Returns/-",
		"Quorvex - The Return":       "Quorvex - The Return/-",
		"Quorvex 2049":               "Quorvex 2049/-",
		"Quorvex-GRP":                "Quorvex-GRP/-",
		"Quorvex x264-GRP":           "-/-",
		"Quorvex 1080p -GRP":         "-/-",
		"Quorvex [GRP]":              "-/-",
		"Quorvex {edition}":          "-/-",
		"Quorvex German DL":          "-/-",
		"Quorvex.German":             "-/-",
		"Quorvex 5 1":                "-/-",
		"Quorvex AC3":                "-/-",
		"Quorvex WEBRip":             "-/-",
		"Quorvex BD-Rip":             "-/-",
		"Quorvex H 264":              "-/-",
		"Quorvex 10bit":              "-/-",
		"Quorvex YIFY":               "-/-",
		"Quorvex S01E02":             "-/-",
		"Quorvex.mkv":                "-/-",
		"Quorvex (2010) Remux":       "-/2010",
		"Quorvex (2010) German x265": "-/2010",
	} {
		got := keptSearch(store.SearchedName{Name: &raw})
		name := "-"
		if got.Name != nil {
			name = *got.Name
		}
		if have := name + "/" + year(got.Year); have != want {
			t.Errorf("%q is kept as %q, want %q", raw, have, want)
		}
	}
	own, raw := int32(1999), "Quorvex (2010)"
	if got := keptSearch(store.SearchedName{Name: &raw, Year: &own}); year(got.Year) != "1999" {
		t.Errorf("the title's own year gives way to its name's: %s", year(got.Year))
	}
	if got := keptSearch(store.SearchedName{Name: &raw, YearByHand: true}); got.Year != nil {
		t.Errorf("a year an admin emptied is taken from the name: %s", year(got.Year))
	}
}

// K.C48: names are compared without case, accents, punctuation, spaces and a
// leading article, with the match's title and its original title.
func TestKC48ANameDiffers(t *testing.T) {
	for _, c := range []struct {
		name, title, original string
		differs               bool
	}{
		{"Quorvex", "Quorvex", "", false},
		{"quorvex", "QUORVEX", "", false},
		{"Quorvéx", "Quorvex", "", false},
		{"Quorvex", "Quörvex", "", false},
		{"Quorvex, the: Return!", "Quorvex The Return", "", false},
		{"Quor vex", "Quorvex", "", false},
		{"The Quorvex", "Quorvex", "", false},
		{"Quorvex", "A Quorvex", "", false},
		{"An Quorvex", "Quorvex", "", false},
		{"Der Quorvex", "Quorvex", "", false},
		{"Die Quorvex", "Quorvex", "", false},
		{"Eine Quorvex", "Quorvex", "", false},
		{"Quorvex", "Another", "", true},
		{"Quorvex", "Another", "Quorvex", false},
		{"Quorvex", "Quorvex 2", "Quorvex II", true},
		{"The", "Quorvex", "", true},
		{"The", "The", "", false},
		{"Straße", "STRASSE", "", false},
		{"Война и мир", "ВОЙНА И МИР", "", false},
		{"Война", "Мир", "", true},
		{"ぜろ", "ぜろ", "", false},
		{"せろ", "ぜろ", "", true},
		{"हिन्दी", "हिन्दी", "", false},
		{"किताब", "कताब", "", true},
		{"!!!", "Quorvex", "", false},
		{"Quorvex", "", "", false},
		{"Quorvex", "???", "", false},
	} {
		if got := nameDiffers(c.name, nil, c.title, c.original); got != c.differs {
			t.Errorf("%q against %q and %q differs: %v, want %v", c.name, c.title, c.original, got, c.differs)
		}
	}
}
