package graph

import (
	"context"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// A film's version as the library lays it out, with made-up ids: its original
// and the record of its package.
const (
	aVersion   = "movies/3f/3f0c2a9e-5b41-4d7a-9c1e-8a2b4c6d0e11/versions/91ab7c34-2d58-4e0f-b6a1-5c3e9f7d2a40"
	anOriginal = aVersion + "/original.mkv"
	aPackage   = aVersion + "/package.json"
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
		f.media+"/"+anOriginal, fast)
}

const shownFiles = `{ item(id: "m1") { assets { kind storage storagePath } } }`

func TestK_C39_AFileOnOneStorage(t *testing.T) {
	f := newStoragesAPI(t, false)
	filesOfAFilm(t, f, f.media+"/"+aPackage)
	f.want(t, shownFiles, `{"item":{"assets":[`+
		`{"kind":null,"storage":"media","storagePath":"`+anOriginal+`"},`+
		`{"kind":"original","storage":null,"storagePath":"/srv/elsewhere/film.mkv"},`+
		`{"kind":"packaged","storage":"media","storagePath":"`+aPackage+`"}]}}`)
	// path is kept as it was
	f.want(t, `{ item(id: "m1") { assets { path } } }`, `{"item":{"assets":[{"path":"`+f.media+
		"/"+anOriginal+`"},{"path":"/srv/elsewhere/film.mkv"},{"path":"`+f.media+"/"+aPackage+`"}]}}`)
}

func TestK_C39_AFileOnASecondStorageNamesItAlsoWhileItIsAway(t *testing.T) {
	f := newStoragesAPI(t, true)
	filesOfAFilm(t, f, f.two.Fast+"/"+aPackage)
	want := `{"item":{"assets":[` +
		`{"kind":null,"storage":"media","storagePath":"` + anOriginal + `"},` +
		`{"kind":"original","storage":null,"storagePath":"/srv/elsewhere/film.mkv"},` +
		`{"kind":"packaged","storage":"fast","storagePath":"` + aPackage + `"}]}}`
	f.want(t, shownFiles, want)
	defer f.two.Stall(f.two.Fast)()
	f.want(t, shownFiles, want)
}

// What failed is told with its file written so: a step, a failed step, the
// activity, the compliance queue, an original, an extra, a scan and a run of
// the deletion of originals.
func TestK_C39_AnErrorThatNamesAFile(t *testing.T) {
	cfg := testConfig
	cfg.Share = "/var/lib/katalog"
	why := "no file at " + cfg.Share + "/" + anOriginal
	said := "no file at media:/" + anOriginal
	source := &librarySourceResolver{cfg: cfg, m: &library.Source{State: library.SourcePresent, Error: &why},
		x: &library.Superseded{Hold: &why}}
	replaced := &librarySourceResolver{cfg: cfg, m: &library.Source{State: library.SourceSuperseded},
		x: &library.Superseded{Hold: &why}}
	step := &processingStepResolver{cfg: cfg, m: &model.ItemProcessingStep{Error: &why, LastError: &why}}
	for name, got := range map[string]*string{
		"step error":          step.Error(),
		"step last error":     step.LastError(),
		"failed step":         (&failedStepResolver{cfg: cfg, m: FailedStep{LastError: &why}}).LastError(),
		"activity":            (&activityEventResolver{cfg: cfg, m: &store.ActivityRow{Error: &why}}).Error(),
		"compliance queue":    (&complianceRowResolver{cfg: cfg, m: ComplianceRow{QueueDetail: &why}}).QueueDetail(),
		"original's error":    source.Error(),
		"original's line":     source.StateLine(),
		"original waiting":    replaced.StateLine(),
		"original held for":   replaced.Hold(),
		"extra":               (&extraResolver{cfg: cfg, m: &model.Extra{Error: &why}}).Error(),
		"scan":                (&scanJobResolver{cfg: cfg, m: &model.ScanJob{ErrorMessage: &why}}).ErrorMessage(),
		"deletion's last run": (&retireRunResolver{cfg: cfg, m: library.ListRun{Error: &why}}).Error(),
	} {
		if got == nil || *got != said {
			t.Errorf("%s: %v, want %q", name, strDeref(got), said)
		}
	}
}

// given is a field's value, which is given without an error.
func given[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// The leftovers, the checks and the removal say their files so too, and a
// sentence writes a path as a library's folder is written.
func TestK_C39_TheOtherAnswersThatNameAFile(t *testing.T) {
	ctx := context.Background() // of who asks for no names
	cfg := testConfig
	cfg.Share = "/var/lib/katalog"
	p := cfg.Share + "/" + aVersion
	why := "package: " + p + " stays"
	page := &leftoverPageResolver{m: LeftoverPage{Rows: []Leftover{{Path: p, Detail: &why}}, Unread: []string{p}}, cfg: cfg}
	row := page.Rows()[0]
	source := p + "/original.mkv"
	check := &validateResultResolver{cfg: cfg, m: ValidateResult{Message: "no file at " + source, SourcePath: &source,
		Findings: []ValidateFinding{{Message: source}}}}
	preview := &removalPreviewResolver{cfg: cfg, m: RemovalPreview{Kept: []string{why}, Refused: &why}}
	deleted := &deleteItemResultResolver{cfg: cfg, m: RemoveResult{Errors: []string{why}}}
	said := "package: media:/" + aVersion + " stays"
	for name, got := range map[string][2]string{
		"leftover storage":  {*row.Storage(), "media"},
		"leftover path":     {given(row.StoragePath(ctx)), aVersion},
		"leftover detail":   {*row.Detail(), said},
		"unread":            {given(page.UnreadFolders(ctx))[0], "media:/" + aVersion},
		"check message":     {check.Message(), "no file at media:/" + anOriginal},
		"check finding":     {check.Findings()[0].Message(), "media:/" + anOriginal},
		"check storage":     {*check.SourceStorage(), "media"},
		"check path":        {*given(check.SourceStoragePath(ctx)), anOriginal},
		"removal kept":      {preview.Kept()[0], said},
		"removal refused":   {*preview.Refused(), said},
		"delete errors":     {deleted.Errors()[0], said},
		"the raw path kept": {*given(check.SourcePath(ctx)), source},
	} {
		if got[0] != got[1] {
			t.Errorf("%s: %q, want %q", name, got[0], got[1])
		}
	}
	if check.PackageStorage() != nil || given(check.PackageStoragePath(ctx)) != nil {
		t.Error("no package path, and yet a storage or a path of one")
	}
}
