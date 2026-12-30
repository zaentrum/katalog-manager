package graph

import (
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// A kept original whose check failed keeps its state, and the line under it says
// what did not hold, and when it is read again while something reads it again.
// The titles list finds the titles whose files failed their check.
func TestL_C33_AnOriginalShowsItsFailedCheckAndTheListFindsIt(t *testing.T) {
	st := storetest.Open(t)
	withItemView(t, st)
	const film, other, third = "a1a1a1a1-0000-4000-8000-000000000001", "a1a1a1a1-0000-4000-8000-000000000002",
		"a1a1a1a1-0000-4000-8000-000000000003"
	storetest.AddItem(t, st, film, "movie", "Example Film", "")
	storetest.AddItem(t, st, other, "movie", "Second Film", "")
	storetest.AddItem(t, st, third, "movie", "Third Film", "")
	cfg := testConfig
	cfg.LibraryRoot = t.TempDir()
	path := cfg.LibraryRoot + "/arrivals/Example Film.mkv"
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('s1', 'library.layout', 'v2'),
		('s2', 'library.verify.again', '30')`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, arrivalpath, sizebytes, state, wholeat)
		VALUES ('o1', $1, 'Example Film.mkv', $2, 1, 'present', '2026-10-01 10:00:00+00')`, film, path)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemversions (id, item_id, sourceids, state, packageid, dir, completedat,
		failedat, failure, retryat) VALUES ('v2', $1, '{}', 'complete', 'p2', '/x', now(), now(), 'x', now())`, other)
	schema := MustSchema(NewResolver(st, cfg, Services{}))
	q := `{ item(id: "` + film + `") { library { sources { stateName stateLine failedAt failure retryAt lastWholeAt } } } }`
	read := func(query string) string {
		t.Helper()
		resp := schema.Exec(as(admin), query, "", nil)
		if len(resp.Errors) > 0 {
			t.Fatal(resp.Errors)
		}
		return string(resp.Data)
	}
	sources := func(fields string) string { return `{"item":{"library":{"sources":[{` + fields + `}]}}}` }
	whole := `"lastWholeAt":"2026-10-01T10:00:00Z"`
	if got, want := read(q), sources(`"stateName":"kept","stateLine":null,"failedAt":null,"failure":null,"retryAt":null,`+whole); got != want {
		t.Errorf("whole:\n got  %s\n want %s", got, want)
	}

	failed := time.Now().UTC().Truncate(time.Second)
	sentence := "the original " + path + " has the hash aa, and its record says bb"
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemsources SET failedat = $1, failure = $2, failedhow = $3, retryat = $4`,
		failed, sentence, library.HowHash, failed.Add(6*time.Hour))
	said := *sentenceOf(cfg, &sentence)
	at := `"failedAt":"` + failed.Format(time.RFC3339) + `","failure":"` + said + `",`
	want := sources(`"stateName":"kept","stateLine":"Example Film.mkv doesn't match its hash · again in 6 h",` + at +
		`"retryAt":"` + failed.Add(6*time.Hour).Format(time.RFC3339) + `",` + whole)
	if got := read(q); got != want {
		t.Errorf("failed:\n got  %s\n want %s", got, want)
	}

	// the reading does not read one being deleted, so no time is named for it
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemsources SET state = 'retiring'`)
	if got, want := read(`{ item(id: "`+film+`") { library { sources { stateName stateLine retryAt } } } }`),
		sources(`"stateName":"being deleted","stateLine":"Example Film.mkv doesn't match its hash","retryAt":null`); got != want {
		t.Errorf("being deleted:\n got  %s\n want %s", got, want)
	}
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemsources SET state = 'present'`)

	list := func(filter string) string {
		return read(`{ titles(` + filter + `sort: TITLE) { rows { id } } }`)
	}
	two := `{"titles":{"rows":[{"id":"` + film + `"},{"id":"` + other + `"}]}}`
	if got := list(`check: FAILED, `); got != two {
		t.Errorf("check: FAILED lists %s, want %s", got, two)
	}
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemsources SET failedat = NULL, failure = NULL, retryat = NULL`)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemversions SET state = 'superseded'`)
	if got := list(`check: FAILED, `); got != `{"titles":{"rows":[]}}` {
		t.Errorf("once whole and replaced it lists %s", got)
	}

	// an episode counts for itself, its series and season not for it
	const series, season, episode = "a1a1a1a1-0000-4000-8000-000000000004", "a1a1a1a1-0000-4000-8000-000000000005",
		"a1a1a1a1-0000-4000-8000-000000000006"
	storetest.AddItem(t, st, series, "series", "Example Series", "")
	storetest.AddItem(t, st, season, "season", "Season 1", series)
	storetest.AddItem(t, st, episode, "episode", "First Part", season)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemversions (id, item_id, sourceids, state, packageid, dir, completedat,
		failedat, failure, retryat) VALUES ('v6', $1, '{}', 'complete', 'p6', '/y', now(), now(), 'x', now())`, episode)
	if got, want := list(`check: FAILED, `), `{"titles":{"rows":[{"id":"`+episode+`"}]}}`; got != want {
		t.Errorf("with a failed episode it lists %s, want %s", got, want)
	}

	// with 0 nothing reads an original again
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemsources SET failedat = $1, failure = 'x', failedhow = $2, retryat = $1`,
		failed, library.HowMissing)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_settings SET valuetext = '0' WHERE key = 'library.verify.again'`)
	if got, want := read(`{ item(id: "`+film+`") { library { sources { stateLine retryAt } } } }`),
		sources(`"stateLine":"Example Film.mkv is missing","retryAt":null`); got != want {
		t.Errorf("with 0:\n got  %s\n want %s", got, want)
	}
}
