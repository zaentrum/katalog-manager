package graph

import (
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// filesOfAFilm gives the catalog a film with a file of each kind, on the media
// volume but for the one on the second storage's folder, and one on none.
func filesOfAFilm(t *testing.T, f *storagesAPI, fast string) {
	t.Helper()
	storetest.Exec(t, f.st, `CREATE VIEW katalogservice_playbackassets AS SELECT id, item_id, path, codec, resolution,
		bitratekbps, sizebytes, hash, isprimary, kind, audiocodec, audiolanguage, audiochannels, audiobitratekbps,
		audiotrackcount, subtitletrackcount, durationms, NULL::int AS sizemb FROM com_nalet_katalog_playbackassets`)
	storetest.AddItem(t, f.st, "m1", "movie", "Big Buck Bunny", "")
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary, kind) VALUES
		('a1', 'm1', $1, true, NULL), ('a2', 'm1', $2, false, 'packaged'), ('a3', 'm1', '/srv/elsewhere/film.mkv', false, 'original')`,
		f.media+"/movies/a3/film/original.mkv", fast)
}

const shownFiles = `{ item(id: "m1") { assets { kind storage storagePath } } }`

func TestK_C39_AFileOnOneStorage(t *testing.T) {
	f := newStoragesAPI(t, false)
	filesOfAFilm(t, f, f.media+"/movies/a3/film/manifest.json")
	f.want(t, shownFiles, `{"item":{"assets":[`+
		`{"kind":null,"storage":"media","storagePath":"movies/a3/film/original.mkv"},`+
		`{"kind":"original","storage":null,"storagePath":"/srv/elsewhere/film.mkv"},`+
		`{"kind":"packaged","storage":"media","storagePath":"movies/a3/film/manifest.json"}]}}`)
	// path is kept as it was
	f.want(t, `{ item(id: "m1") { assets { path } } }`, `{"item":{"assets":[{"path":"`+f.media+
		`/movies/a3/film/original.mkv"},{"path":"/srv/elsewhere/film.mkv"},{"path":"`+f.media+`/movies/a3/film/manifest.json"}]}}`)
}

func TestK_C39_AFileOnASecondStorageNamesItAlsoWhileItIsAway(t *testing.T) {
	f := newStoragesAPI(t, true)
	filesOfAFilm(t, f, f.two.Fast+"/movies/a3/film/manifest.json")
	want := `{"item":{"assets":[` +
		`{"kind":null,"storage":"media","storagePath":"movies/a3/film/original.mkv"},` +
		`{"kind":"original","storage":null,"storagePath":"/srv/elsewhere/film.mkv"},` +
		`{"kind":"packaged","storage":"fast","storagePath":"movies/a3/film/manifest.json"}]}}`
	f.want(t, shownFiles, want)
	defer f.two.Stall(f.two.Fast)()
	f.want(t, shownFiles, want)
}

// The leftovers, the checks and the removal say their files so too, and a
// sentence writes a path as a library's folder is written.
func TestK_C39_TheOtherAnswersThatNameAFile(t *testing.T) {
	cfg := testConfig
	cfg.Share = "/var/lib/katalog"
	p := cfg.Share + "/movies/a3/film"
	why := "package: " + p + " stays"
	page := &leftoverPageResolver{m: LeftoverPage{Rows: []Leftover{{Path: p, Detail: &why}}, Unread: []string{p}}, cfg: cfg}
	row := page.Rows()[0]
	source := p + "/original.mkv"
	check := &validateResultResolver{cfg: cfg, m: ValidateResult{Message: "no file at " + source, SourcePath: &source,
		Findings: []ValidateFinding{{Message: source}}}}
	preview := &removalPreviewResolver{cfg: cfg, m: RemovalPreview{Kept: []string{why}, Refused: &why}}
	deleted := &deleteItemResultResolver{cfg: cfg, m: RemoveResult{Errors: []string{why}}}
	said := "package: media:/movies/a3/film stays"
	for name, got := range map[string][2]string{
		"leftover storage":  {*row.Storage(), "media"},
		"leftover path":     {row.StoragePath(), "movies/a3/film"},
		"leftover detail":   {*row.Detail(), said},
		"unread":            {page.UnreadFolders()[0], "media:/movies/a3/film"},
		"check message":     {check.Message(), "no file at media:/movies/a3/film/original.mkv"},
		"check finding":     {check.Findings()[0].Message(), "media:/movies/a3/film/original.mkv"},
		"check storage":     {*check.SourceStorage(), "media"},
		"check path":        {*check.SourceStoragePath(), "movies/a3/film/original.mkv"},
		"removal kept":      {preview.Kept()[0], said},
		"removal refused":   {*preview.Refused(), said},
		"delete errors":     {deleted.Errors()[0], said},
		"the raw path kept": {*check.SourcePath(), source},
	} {
		if got[0] != got[1] {
			t.Errorf("%s: %q, want %q", name, got[0], got[1])
		}
	}
	if check.PackageStorage() != nil || check.PackageStoragePath() != nil {
		t.Error("no package path, and yet a storage or a path of one")
	}
}
