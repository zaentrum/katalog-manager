package graph

import (
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// A version whose last check failed is shown as failed, with what did not hold
// and when it is read again, and as not verified. Where nothing reads it again
// no time is shown.
func TestK_C12_AVersionShowsItsFailedCheck(t *testing.T) {
	st := storetest.Open(t)
	withItemView(t, st)
	const film = "a1a1a1a1-0000-4000-8000-000000000001"
	storetest.AddItem(t, st, film, "movie", "Example Film", "")
	cfg := testConfig
	cfg.LibraryRoot = t.TempDir()
	dir := library.PathsOf(cfg).MovieDir(film) + "/versions/v1"
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('s1', 'library.layout', 'v2')`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemversions (id, item_id, sourceids, state, packageid, dir, completedat)
		VALUES ('v1', $1, '{}', 'complete', 'p1', $2, now() - interval '2 days')`, film, dir)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemversions SET verifiedat = '2026-10-01 10:00:00+00', verifiedlevel = 'full'`)
	schema := MustSchema(NewResolver(st, cfg, Services{}))
	q := `{ item(id: "` + film + `") { library { versions { stateName stateLine verifiedAt failedAt failure retryAt lastWholeAt } } } }`
	read := func() string {
		t.Helper()
		resp := schema.Exec(as(admin), q, "", nil)
		if len(resp.Errors) > 0 {
			t.Fatal(resp.Errors)
		}
		return string(resp.Data)
	}
	versions := func(fields string) string { return `{"item":{"library":{"versions":[{` + fields + `}]}}}` }

	failed := time.Now().UTC().Truncate(time.Second)
	sentence := "its chain does not hold: " + dir + "/hls/v0/seg0.m4s: its hash is another"
	said := sentenceOf(cfg, &sentence)
	set := func(file, how any) {
		storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemversions SET failedat = $1, failure = $2, failedfile = $3, failedhow = $4,
			retryat = $5, verifiedat = NULL, verifiedlevel = NULL`, failed, sentence, file, how, failed.Add(6*time.Hour))
	}
	set("hls/v0/seg0.m4s", library.HowHash)
	at := `"verifiedAt":null,"failedAt":"` + failed.Format(time.RFC3339) + `","failure":"` + *said + `",`
	whole := `"lastWholeAt":"2026-10-01T10:00:00Z"`
	want := versions(`"stateName":"verification failed","stateLine":"seg0.m4s doesn't match its hash · again in 6 h",` + at +
		`"retryAt":"` + failed.Add(6*time.Hour).Format(time.RFC3339) + `",` + whole)
	if got := read(); got != want {
		t.Errorf("failed:\n got  %s\n want %s", got, want)
	}

	// nothing reads it again by itself
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('s2', 'library.verify.new', 'false')`)
	for _, c := range []struct {
		file, how any
		line      string
	}{
		{"hls/v0/seg0.m4s", library.HowMissing, "seg0.m4s is missing"},
		{"hls/v0/seg9.m4s", library.HowUnlisted, "seg9.m4s isn't in its list"},
		{"hls/v0/seg0.m4s", library.HowUnread, "seg0.m4s can't be read"},
		{nil, "", *said},
	} {
		set(c.file, c.how)
		want := versions(`"stateName":"verification failed","stateLine":"` + c.line + `",` + at + `"retryAt":null,` + whole)
		if got := read(); got != want {
			t.Errorf("%v:\n got  %s\n want %s", c.how, got, want)
		}
	}
}

func TestK_C12_WhenAFailedCheckIsTriedAgain(t *testing.T) {
	now := time.Date(2026, 10, 27, 10, 0, 0, 0, time.UTC)
	file, how := "a/b.m4s", library.HowMissing
	for _, c := range []struct {
		left time.Duration
		want string
	}{
		{-time.Hour, "1 min"}, {30 * time.Second, "1 min"}, {59 * time.Minute, "59 min"}, {time.Hour, "1 h"},
		{6*time.Hour - time.Second, "6 h"}, {6 * time.Hour, "6 h"}, {48 * time.Hour, "48 h"}, {7 * 24 * time.Hour, "7 d"},
	} {
		at := now.Add(c.left)
		if got := failureLine(&file, &how, nil, &at, now); got != "b.m4s is missing · again in "+c.want {
			t.Errorf("%s: %q", c.left, got)
		}
	}
}
