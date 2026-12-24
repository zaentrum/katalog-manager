package itemactions

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// With the v2 layout a title is given a file from the arrivals or from
// .work/replace/, from where it is taken into the arrivals first (not over a
// file of its name there). The new file is a source of the title of its own,
// which its asset names; the old original stays one, present. A title whose
// original was retired is given a file anew. A file under the legacy media
// root is refused, and the old original asked to go is superseded by the new
// one, kept where it lies.
func TestReplaceSourceWithTheV2Layout(t *testing.T) {
	st := storetest.Open(t)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('l', 'library.layout', 'v2')`)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{NFSRoot: dir + "/media", PackagesRoot: dir + "/packages", LibraryRoot: dir, WorkRoot: dir + "/.work",
		ArrivalsRoot: dir + "/.work/incoming", ExtrasRoot: dir + "/.work/extras"}
	f := &replacing{st: st, cfg: cfg, dir: dir, re: &fakeReencoder{}}
	svc := New(st, cfg, processing.New(st.Pool()), nil)
	old := f.write(t, ".work/incoming/Bunny (2008).mkv", 100)
	storetest.AddItem(t, st, bunny, "movie", "Big Buck Bunny", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, arrivalpath, sizebytes, qh1, state)
		VALUES ('s-old', $1, 'Bunny (2008).mkv', $2, 100, NULL, 'present')`, bunny, old)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, sizebytes, isprimary, kind, sourceid)
		VALUES ('a-bunny', $1, $2, 100, true, 'primary', 's-old')`, bunny, old)

	handed := f.write(t, ".work/replace/Big Buck Bunny (2008).mov", 5000)
	res, err := svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: handed})
	if err != nil || !res.Replaced {
		t.Fatalf("ReplaceSource from .work/replace: %+v, %v", res, err)
	}
	taken := filepath.Join(cfg.ArrivalsRoot, "Big Buck Bunny (2008).mov")
	if res.Path != taken {
		t.Errorf("the title's file is %s, want %s", res.Path, taken)
	}
	if _, err := os.Stat(taken); err != nil {
		t.Errorf("the file was not taken into the arrivals: %v", err)
	}
	if _, err := os.Stat(handed); !os.IsNotExist(err) {
		t.Errorf("the file handed over is still in .work/replace: %v", err)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_playbackassets p JOIN com_nalet_katalog_itemsources s
		ON s.id = p.sourceid WHERE p.id = 'a-bunny' AND p.path = $1 AND s.arrivalpath = $1 AND s.state = 'present'
		AND s.sizebytes = 5000 AND s.id <> 's-old'`, taken); n != 1 {
		t.Error("the new file is no source of the title its asset names")
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_itemsources WHERE id = 's-old' AND state = 'present'
		AND arrivalpath = $1`, old); n != 1 {
		t.Error("the old original is no source any more")
	}
	// A file of the same name handed over again: the title's file is one of
	// that name; one of another name the arrivals hold a file of is refused,
	// and that file is not written over.
	again := f.write(t, ".work/replace/Big Buck Bunny (2008).mov", 6000)
	if _, err := svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: again}); err == nil ||
		!strings.Contains(err.Error(), "is the title's file already, and the file handed over, "+again+", is another") {
		t.Errorf("the title's file's name: %v", err)
	}
	other := f.write(t, ".work/incoming/Other (2008).mov", 7)
	handedOther := f.write(t, ".work/replace/Other (2008).mov", 6000)
	if _, err := svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: handedOther}); err == nil ||
		!strings.Contains(err.Error(), "is there already") {
		t.Errorf("a name the arrivals hold: %v", err)
	}
	if fi, err := os.Stat(other); err != nil || fi.Size() != 7 {
		t.Errorf("the file the arrivals hold was written over: %v, %v", fi, err)
	}
	media := f.write(t, "media/Big Buck Bunny.mkv", 10)
	if _, err := svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: media}); err == nil ||
		!strings.Contains(err.Error(), "is not under ARRIVALS_ROOT or .work/replace") {
		t.Errorf("a file of the legacy media root: %v", err)
	}

	// Retired: no file, its original deleted. It is given one anew, and the
	// old file of the replace before is deleted when asked.
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_playbackassets WHERE item_id = $1`, bunny)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemsources SET state = 'deleted', arrivalpath = NULL WHERE arrivalpath = $1`, taken)
	better := f.write(t, ".work/incoming/Bunny 4K.mkv", 9000)
	res, err = svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: better, DeleteOldFile: true})
	if err != nil || !res.Replaced || res.OldPath != "" {
		t.Fatalf("a retired title given a file: %+v, %v", res, err)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_playbackassets p JOIN com_nalet_katalog_itemsources s
		ON s.id = p.sourceid WHERE p.item_id = $1 AND p.isprimary AND p.kind = 'primary' AND p.path = $2 AND s.state = 'present'`,
		bunny, better); n != 1 {
		t.Error("the retired title has no file anew")
	}
	if !strings.Contains(res.Message, "its original was retired") {
		t.Errorf("the message: %s", res.Message)
	}

	// The old original asked to go is superseded by the new one: there
	// still, where it lies, and no file of the title's.
	newer := f.write(t, ".work/incoming/Bunny 8K.mkv", 9500)
	if res, err = svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: newer, DeleteOldFile: true}); err != nil ||
		res.OldFileDeleted || !res.OldFileSuperseded {
		t.Fatalf("with the old file asked to go: %+v, %v", res, err)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_itemsources o JOIN com_nalet_katalog_itemsources n
		ON n.id = o.supersededby WHERE o.filename = 'Bunny 4K.mkv' AND o.state = 'superseded' AND o.arrivalpath = $1
		AND o.supersededat IS NOT NULL AND n.arrivalpath = $2 AND n.state = 'present'`, better, newer); n != 1 {
		t.Error("the old original is not superseded by the new one where it lies")
	}
	if _, err := os.Stat(better); err != nil {
		t.Errorf("the superseded original is gone: %v", err)
	}
}

// A title whose version being built is in the library (a run placed it, its
// handover not recorded) is given no other file: the run taken again
// reports that version as it is. Once it is recorded, it may be.
func TestReplaceSourceWaitsForALostHandover(t *testing.T) {
	st := storetest.Open(t)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('l', 'library.layout', 'v2')`)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{NFSRoot: dir + "/media", PackagesRoot: dir + "/packages", LibraryRoot: dir, WorkRoot: dir + "/.work",
		ArrivalsRoot: dir + "/.work/incoming", ExtrasRoot: dir + "/.work/extras"}
	f := &replacing{st: st, cfg: cfg, dir: dir, re: &fakeReencoder{}}
	svc := New(st, cfg, processing.New(st.Pool()), nil)
	const bunnyID = "b0b0b0b0-0000-4000-8000-000000000001"
	old := f.write(t, ".work/incoming/Bunny (2008).mkv", 100)
	storetest.AddItem(t, st, bunnyID, "movie", "Big Buck Bunny", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, arrivalpath, sizebytes, state)
		VALUES ('s-old', $1, 'Bunny (2008).mkv', $2, 100, 'present')`, bunnyID, old)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, sizebytes, isprimary, kind, sourceid)
		VALUES ('a-bunny', $1, $2, 100, true, 'primary', 's-old')`, bunnyID, old)
	const vid = "9b0b0b0b-0000-4000-8000-000000000002"
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemversions (id, item_id, sourceids, state) VALUES ($1, $2, ARRAY['s-old'], 'building')`,
		vid, bunnyID)
	f.write(t, "movies/b0/"+bunnyID+"/versions/"+vid+"/version.json", 10)
	handed := f.write(t, ".work/replace/Bunny 4K.mkv", 5000)
	_, err = svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunnyID, Path: handed})
	if r := sourceRefusal(t, err); r.Code != codeSourceBusy || !strings.Contains(r.Message, "its handover is not recorded yet") {
		t.Fatalf("ReplaceSource while a placed version waits for its handover: %+v", r)
	}
	if _, err := os.Stat(handed); err != nil {
		t.Errorf("the file handed over was taken: %v", err)
	}
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemversions SET state = 'complete' WHERE id = $1`, vid)
	if res, err := svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunnyID, Path: handed}); err != nil || !res.Replaced {
		t.Errorf("ReplaceSource once the version is recorded: %+v, %v", res, err)
	}
}

// busyReencoder is a re-encoder that tells a title busy (why) or idle ("").
type busyReencoder struct {
	fakeReencoder
	why  string
	asks int
}

func (b *busyReencoder) BusyIn(context.Context, pgx.Tx, string) (string, error) {
	b.asks++
	return b.why, nil
}

// Asked only while the title is idle (ifIdle), a replace of a title whose
// encode runs is refused with SOURCE_BUSY before anything changes: the
// title keeps its file, the new one stays in .work/replace. A permanent
// refusal is said first, before the title is asked about; and a service whose
// re-encoder cannot tell whether the title is idle refuses rather than guess.
// Idle, the title is given the file.
func TestReplaceSourceIfIdle(t *testing.T) {
	st := storetest.Open(t)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('l', 'library.layout', 'v2')`)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{NFSRoot: dir + "/media", PackagesRoot: dir + "/packages", LibraryRoot: dir, WorkRoot: dir + "/.work",
		ArrivalsRoot: dir + "/.work/incoming", ExtrasRoot: dir + "/.work/extras"}
	f := &replacing{st: st, cfg: cfg, dir: dir}
	re := &busyReencoder{why: "transcode is running: its worker last reported at 2026-11-04T10:00:00Z"}
	svc := New(st, cfg, processing.New(st.Pool()), nil).WithReencoder(re)
	old := f.write(t, ".work/incoming/Bunny (2008).mkv", 100)
	storetest.AddItem(t, st, bunny, "movie", "Big Buck Bunny", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, arrivalpath, sizebytes, state)
		VALUES ('s-old', $1, 'Bunny (2008).mkv', $2, 100, 'present')`, bunny, old)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, sizebytes, isprimary, kind, sourceid)
		VALUES ('a-bunny', $1, $2, 100, true, 'primary', 's-old')`, bunny, old)
	handed := f.write(t, ".work/replace/acquire/tg_1/Big Buck Bunny (2008).mkv", 5000)
	in := graph.ReplaceSourceRequest{ItemID: bunny, Path: handed, DeleteOldFile: true, Reencode: true, IfIdle: true}
	kept := func(what string) {
		t.Helper()
		if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_playbackassets WHERE id = 'a-bunny' AND path = $1`, old); n != 1 {
			t.Errorf("%s: the title lost its file", what)
		}
		for _, p := range []string{old, handed} {
			if _, err := os.Stat(p); err != nil {
				t.Errorf("%s: %s went: %v", what, p, err)
			}
		}
		if len(re.take()) > 0 {
			t.Errorf("%s: the title was encoded again", what)
		}
	}

	_, err = svc.ReplaceSource(asOperator, in)
	if r := sourceRefusal(t, err); r.Code != codeSourceBusy || !strings.Contains(r.Message, "(ifIdle): transcode is running") {
		t.Errorf("a busy title: %+v", r)
	}
	kept("a busy title")

	// A file the catalog does not take is refused as such, the title not asked.
	re.asks = 0
	notVideo := f.write(t, ".work/replace/acquire/tg_1/Big Buck Bunny (2008).nfo", 10)
	_, err = svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: notVideo, IfIdle: true})
	if r := sourceRefusal(t, err); r.Code != codeSourceRefused || re.asks != 0 {
		t.Errorf("a file that is no title's, busy: %+v, asked %d", r, re.asks)
	}

	plain := New(st, cfg, processing.New(st.Pool()), nil).WithReencoder(&fakeReencoder{})
	_, err = plain.ReplaceSource(asOperator, in)
	if r := sourceRefusal(t, err); r.Code != codeSourceRefused || !strings.Contains(r.Message, "nothing here tells") {
		t.Errorf("a service that cannot tell: %+v", r)
	}
	kept("a service that cannot tell")

	re.why = ""
	res, err := svc.ReplaceSource(asOperator, in)
	if err != nil || !res.Replaced || !res.OldFileSuperseded || res.Path != filepath.Join(cfg.ArrivalsRoot, "Big Buck Bunny (2008).mkv") {
		t.Fatalf("an idle title: %+v %v", res, err)
	}
	if ids := re.take(); len(ids) != 1 || ids[0] != bunny {
		t.Errorf("encoded again: %v", ids)
	}
}

// inVersion is a v2 catalog whose movie's original lies in the folder of its
// complete version (versions/<versionId>/original.mkv), its source present
// there and recorded, its asset naming it, and a file handed over in
// .work/replace/.
type inVersion struct {
	f              *replacing
	svc            *Service
	itemDir, old   string
	handed, arrive string
}

const (
	ivVersion = "9c0b0b0b-0000-4000-8000-00000000000c"
	ivPackage = "4c0b0b0b-0000-4000-8000-00000000000c"
	ivSource  = "5c0b0b0b-0000-4000-8000-00000000000c"
)

func newInVersion(t *testing.T) *inVersion {
	t.Helper()
	st := storetest.Open(t)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('l', 'library.layout', 'v2'),
		('r', 'library.replace.clients', 'example-addon')`)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{NFSRoot: dir + "/media", PackagesRoot: dir + "/packages", LibraryRoot: dir, WorkRoot: dir + "/.work",
		ArrivalsRoot: dir + "/.work/incoming", ExtrasRoot: dir + "/.work/extras", AdminRole: "zaentrum-admin", AddonRole: "zaentrum-addon",
		ServiceClients: []string{"zaentrum-manager"}}
	iv := &inVersion{f: &replacing{st: st, cfg: cfg, dir: dir, re: &fakeReencoder{}}}
	iv.svc = New(st, cfg, processing.New(st.Pool()), nil).WithReencoder(&busyReencoder{})
	p := library.PathsOf(cfg)
	iv.itemDir = p.MovieDir(bunny)
	vdir := library.VersionDir(iv.itemDir, ivVersion)
	// its package read the original's fields and found none (which lets
	// nothing go: the original's record states its field order)
	librarytest.WriteVersion(t, vdir, librarytest.Version{VersionID: ivVersion, PackageID: ivPackage, SourceIDs: []string{ivSource},
		CreatedAt: "2026-10-06T10:00:00Z", Package: map[string]any{"scan": map[string]any{"found": "progressive", "done": "progressive",
			"verified": map[string]any{"ok": true, "complete": true, "frames": 14400, "packets": 14400, "leading": 0}}}})
	iv.old = filepath.Join(vdir, "original.mkv")
	librarytest.Write(t, iv.old, make([]byte, 100))
	// probed: a progressive picture and a stereo track, no subtitle
	librarytest.WriteSource(t, library.SourceDir(iv.itemDir, ivSource), librarytest.Recorded(map[string]any{"sourceId": ivSource,
		"file": map[string]any{"name": "original.mkv", "sizeBytes": 100}, "essence": statedEssence(map[string]any{"maxAudioChannels": 2}),
		"container": tenMinutes, "streams": []any{map[string]any{"index": 0, "type": "video", "codec": "h264", "fieldOrder": "progressive"},
			map[string]any{"index": 1, "type": "audio", "channels": 2, "language": "en"}}}), planProbe)
	storetest.AddItem(t, st, bunny, "movie", "Big Buck Bunny", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, arrivalpath, sizebytes, state, recordedat)
		VALUES ($3, $1, 'original.mkv', $2, 100, 'present', now())`, bunny, iv.old, ivSource)
	// its closed captions read by a probe that decoded its frames: none (its
	// report as the analyzer sent it, which the catalog keeps beside)
	windows := `[{"at": 0, "start": 0, "end": 1.88, "frames": 48, "captions": false, "interlacedFrames": 0, "repeatFrames": 0}, {"at": 0.1, "start": 60, "end": 61.88, "frames": 48, "captions": false, "interlacedFrames": 0, "repeatFrames": 0}, {"at": 0.3, "start": 180, "end": 181.88, "frames": 48, "captions": false, "interlacedFrames": 0, "repeatFrames": 0}, {"at": 0.5, "start": 300, "end": 301.88, "frames": 48, "captions": false, "interlacedFrames": 0, "repeatFrames": 0}, {"at": 0.7, "start": 420, "end": 421.88, "frames": 48, "captions": false, "interlacedFrames": 0, "repeatFrames": 0}, {"at": 0.9, "start": 540, "end": 541.88, "frames": 48, "captions": false, "interlacedFrames": 0, "repeatFrames": 0}]`
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_sourcecaptions (source_id, item_id, state, captionwindows, captions, ffprobeversion, framesdecoded, duration, readspanstart, readspanend, sourcesize, sourcerecordedat, readat, readreport)
		VALUES ($1, $2, 'read', $3::jsonb, false, '7.1.1', 288, 600, 0, 600, 100, (SELECT recordedat FROM com_nalet_katalog_itemsources WHERE id = $1::varchar), now(), $4)`,
		ivSource, bunny, windows, `{"captionWindows": `+windows+`, "span": {"start": 0, "end": 600}}`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemversions (id, item_id, sourceids, state, packageid, dir, completedat)
		VALUES ($1, $2, ARRAY[$5::varchar], 'complete', $3, $4, now() - interval '1 day')`, ivVersion, bunny, ivPackage, vdir, ivSource)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, sizebytes, isprimary, kind, sourceid)
		VALUES ('a-bunny', $1, $2, 100, true, 'primary', $3)`, bunny, iv.old, ivSource)
	iv.handed = iv.f.write(t, ".work/replace/acquire/tg_1/Big.Buck.Bunny.2008.2160p.mkv", 5000)
	iv.arrive = filepath.Join(cfg.ArrivalsRoot, "Big.Buck.Bunny.2008.2160p.mkv")
	return iv
}

// whole gives the title the records of a whole title of its original, whose
// sounds are of the languages langs, and the catalog the read of it: nothing of
// its original but what its package doesn't carry keeps it.
func (iv *inVersion) whole(t *testing.T, langs ...string) {
	t.Helper()
	content, err := os.ReadFile(iv.old)
	if err != nil {
		t.Fatal(err)
	}
	w := iv.wholeOf(t, ivSource, iv.old, langs...)
	w.VersionID = ivVersion
	w.Write(t, iv.itemDir, ivPackage, nil)
	librarytest.Write(t, iv.old, content) // it lies in its version's folder
	windows, report := librarytest.JSON(t, w.Read["captionWindows"]), librarytest.JSON(t, w.Read)
	storetest.Exec(t, iv.f.st, `UPDATE com_nalet_katalog_sourcecaptions SET captionwindows = $2::jsonb, duration = 1000, readspanend = 1000,
		readgop = 1, readreport = $3 WHERE source_id = $1`, ivSource, string(windows), string(report))
}

// wholeOf are the records of a whole title of the file at path, whose sounds
// are of the languages langs (eng, ger).
func (iv *inVersion) wholeOf(t *testing.T, source, path string, langs ...string) *librarytest.Whole {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	size, qh1, err := library.QH1(path)
	if err != nil {
		t.Fatal(err)
	}
	w := librarytest.WholeOf(t, source, size, qh1, "sha256:"+library.SHA256(content))
	clone := func(v any, set map[string]any) any {
		out := maps.Clone(v.(map[string]any))
		maps.Copy(out, set)
		return out
	}
	two := map[string]string{"eng": "en", "ger": "de"}
	renditions := w.Package["renditions"].(map[string]any)
	record, probe, audio := w.Source["streams"].([]any), w.Probe["streams"].([]any), renditions["audio"].([]any)
	said := map[string]bool{}
	for i, l := range langs {
		n := i + 2 // after the picture, the first sound and the subtitle
		if i == 0 {
			n = 1
		}
		s := clone(record[1], map[string]any{"index": n, "language": two[l], "languageRaw": l})
		p := clone(probe[1], map[string]any{"index": n, "tags": map[string]any{"language": l}})
		a := clone(audio[0], map[string]any{"id": fmt.Sprintf("a%d", i), "dir": fmt.Sprintf("hls/a%d", i), "language": l,
			"sourceStreamIndex": n})
		if i == 0 {
			record[1], probe[1], audio[0] = s, p, a
		} else {
			record, probe, audio = append(record, s), append(probe, p), append(audio, a)
		}
		said[two[l]] = true
	}
	w.Source["streams"], w.Probe["streams"], renditions["audio"] = record, probe, audio
	w.Probe["format"].(map[string]any)["nb_streams"] = len(probe)
	w.Read["scanOf"].(map[string]any)["streams"] = len(probe)
	if len(said) > 0 {
		names := slices.Sorted(maps.Keys(said))
		w.Source["essence"].(map[string]any)["audioLanguages"] = names
		w.Package["essence"].(map[string]any)["audioLanguages"] = names
	}
	return w
}

// planProbe is the stored probe of a source folder that gives the plan of its
// picture (its start and frame rate), which its read is held to.
var planProbe = map[string]string{library.ProbeFile: `{"format": {"format_name": "matroska,webm"}, "streams": [{"index": 0, "codec_type": "video", ` +
	`"codec_name": "h264", "field_order": "progressive", "start_time": "0.000000", "avg_frame_rate": "24/1"}]}`}

// asAddon is an addon's service account, as acquire's token is.
var asAddon = auth.WithPrincipal(context.Background(), &auth.Principal{Subject: "addon-1", Client: "example-addon",
	Claims: map[string]any{"realm_access": map[string]any{"roles": []any{"zaentrum-addon"}}}})

// A title given another file in place of its original in its version's
// folder, the old file asked to go, keeps the old one where it lies,
// superseded by the new one: no file is deleted or moved but the one handed
// over, no original-deleted event is recorded, and the title's folder
// records a note of what became of the old original, by the addon that
// asked, naming its source, whose record is there. The answer says so.
func TestAnOldOriginalAskedToGoIsSuperseded(t *testing.T) {
	iv := newInVersion(t)
	res, err := iv.svc.ReplaceSource(asAddon, graph.ReplaceSourceRequest{ItemID: bunny, Path: iv.handed, DeleteOldFile: true,
		Reencode: true, IfIdle: true})
	if err != nil || !res.Replaced || res.OldFileDeleted || !res.OldFileSuperseded || res.Path != iv.arrive || res.OldPath != iv.old {
		t.Fatalf("the replace: %+v %v", res, err)
	}
	ctx := context.Background()
	src, err := library.SourceByID(ctx, iv.f.st.Pool(), ivSource)
	if err != nil || src == nil || src.State != library.SourceSuperseded || derefTest(src.ArrivalPath) != iv.old ||
		src.RetireEventID != nil || src.TrashPath != nil || src.DeletedBy != nil {
		t.Fatalf("the old source: %+v %v", src, err)
	}
	if by, err := library.SupersededBy(ctx, iv.f.st.Pool(), ivSource); err != nil || by == "" {
		t.Fatalf("superseded by: %q, %v", by, err)
	} else if n := storetest.Count(t, iv.f.st, `SELECT count(*) FROM com_nalet_katalog_playbackassets WHERE id = 'a-bunny'
		AND sourceid = $1 AND path = $2`, by, iv.arrive); n != 1 {
		t.Errorf("the source that took its place, %s, is not the title's file's", by)
	}
	if _, err := os.Stat(iv.old); err != nil {
		t.Errorf("the old file left its version's folder: %v", err)
	}
	if got := filesUnder(t, filepath.Join(iv.f.cfg.WorkRoot, "trash")); len(got) > 0 {
		t.Errorf("the trash holds %v", got)
	}
	evs, err := library.ReadEvents(iv.itemDir)
	if err != nil || len(evs) != 1 {
		t.Fatalf("the title's events: %v, %v; want its note", evs, err)
	}
	kind, _ := evs[0].Get("kind")
	by, _ := evs[0].Get("by")
	sid, _ := evs[0].Get("sourceId")
	reason, _ := evs[0].Get("reason")
	if kind != library.EventNote || by != "replaceSource, asked by addon-1 (client example-addon, an addon (zaentrum-addon))" ||
		sid != ivSource || !strings.Contains(reason.(string), "its original original.mkv is superseded, kept where it lies") {
		t.Errorf("the note: %v", evs[0])
	}
	if !strings.Contains(res.Message, "the old file stays where it lies, superseded: the retire job moves it into the library's trash "+
		"once a version of the title made of the new file is complete and verified, and only while that version carries "+
		"everything of it the master spec keeps") || !strings.Contains(res.Message, "; the title's folder records it (note ") {
		t.Errorf("the message: %s", res.Message)
	}
}

// analyzerHasRead ends the analysis a replace has waiting: no original is
// retired while a step that reads one waits.
func analyzerHasRead(t *testing.T, st *store.Store) {
	t.Helper()
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemprocessingsteps SET status = 'done', dispatchedat = NULL
		WHERE item_id = $1 AND step = ANY($2)`, bunny, processing.AnalyzerSteps)
}

// The lifecycle of a replaced title's old original: superseded by the
// replace, kept in its version's folder while the title's master is the old
// version — a retire pass leaves it —, and once the version made of the new
// file is complete and verified, moved into the library's trash by the
// retire job, its original-deleted event naming the old version, its source
// deleted; the old version, superseded, goes after its grace.
func TestAReplacedTitlesOldOriginalIsRetiredOnceItsNewVersionIsVerified(t *testing.T) {
	iv := newInVersion(t)
	ctx := context.Background()
	st := iv.f.st
	iv.whole(t)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('g', 'library.superseded.grace', '0'),
		('d', 'library.superseded.delay', '1h')`)
	res, err := iv.svc.ReplaceSource(asAddon, graph.ReplaceSourceRequest{ItemID: bunny, Path: iv.handed, DeleteOldFile: true})
	if err != nil || !res.OldFileSuperseded {
		t.Fatalf("the replace: %+v %v", res, err)
	}
	retirer := library.NewRetirer(st.Pool(), iv.f.cfg, processing.New(st.Pool()))
	if rep, err := retirer.Pass(ctx); err != nil || rep.Superseded != 0 {
		t.Fatalf("a pass while the old version is the master: %+v %v", rep, err)
	}
	if _, err := os.Stat(iv.old); err != nil {
		t.Fatalf("the old original left before the new version: %v", err)
	}
	newSource, err := library.SupersededBy(ctx, st.Pool(), ivSource)
	if err != nil || newSource == "" {
		t.Fatalf("superseded by: %q %v", newSource, err)
	}
	analyzerHasRead(t, st)
	const newVersion = "9d0b0b0b-0000-4000-8000-00000000000d"
	vdir := library.VersionDir(iv.itemDir, newVersion)
	w := iv.wholeOf(t, newSource, iv.arrive)
	w.VersionID = newVersion
	w.Write(t, iv.itemDir, "4d0b0b0b-0000-4000-8000-00000000000d", nil)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemversions SET state = 'superseded', supersededby = $2, supersededat = now()
		WHERE id = $1`, ivVersion, newVersion)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemversions (id, item_id, sourceids, state, packageid, dir, completedat)
		VALUES ($1, $2, ARRAY[$3::varchar], 'complete', '4d0b0b0b-0000-4000-8000-00000000000d', $4, now() - interval '61 minutes')`,
		newVersion, bunny, newSource, vdir)
	rep, err := retirer.Pass(ctx)
	if err != nil || rep.Superseded != 1 || rep.Versions != 1 {
		t.Fatalf("the pass once the new version is complete: %+v %+v %v", rep, rep.Kept, err)
	}
	src, err := library.SourceByID(ctx, st.Pool(), ivSource)
	if err != nil || src == nil || src.State != library.SourceDeleted || src.RetireEventAt == nil {
		t.Fatalf("the old source: %+v %v", src, err)
	}
	trash := filepath.Join(library.PathsOf(iv.f.cfg).TrashDir(*src.RetireEventAt, ivSource), "moving-*", "original.mkv")
	if in, err := filepath.Glob(trash); err != nil || len(in) != 1 {
		t.Errorf("the old original is not in the trash: %v, %v", in, err)
	}
	if dir, _ := library.FindEvent(iv.itemDir, derefTest(src.RetireEventID), library.EventOriginalDeleted); dir == "" {
		t.Error("no original-deleted event recorded")
	}
	if _, err := os.Stat(library.VersionDir(iv.itemDir, ivVersion)); !os.IsNotExist(err) {
		t.Errorf("the old version's folder is there: %v", err)
	}
	if _, err := os.Stat(iv.arrive); err != nil {
		t.Errorf("the new file is gone: %v", err)
	}
}

// A replace that asks for the old file to go is told it is kept, and why:
// its answer says the old file stays until a version made of the new file
// carries everything of it the master spec keeps, and once the new file's
// version is complete and carries one German track of the old file's two,
// the retire job keeps the old file, its report naming it, and the replace
// asked about by its key (replaceSourceDone) says what keeps it: the
// language, and how many tracks of it each file has.
func TestAReplaceIsToldWhyItsOldFileIsKept(t *testing.T) {
	iv := newInVersion(t)
	ctx := context.Background()
	st := iv.f.st
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('g', 'library.superseded.grace', '0'),
		('d', 'library.superseded.delay', '1h')`)
	// the old file: two German tracks and an English one
	iv.whole(t, "ger", "ger", "eng")
	res, err := iv.svc.ReplaceSource(asAddon, graph.ReplaceSourceRequest{ItemID: bunny, Path: iv.handed, DeleteOldFile: true,
		Key: "handed-1"})
	if err != nil || res.OldFileDeleted || !res.OldFileSuperseded ||
		!strings.Contains(res.Message, "until it does, the old file is kept, and what keeps it is said") {
		t.Fatalf("the replace: %+v %v", res, err)
	}
	newSource, err := library.SupersededBy(ctx, st.Pool(), ivSource)
	if err != nil || newSource == "" {
		t.Fatalf("superseded by: %q %v", newSource, err)
	}
	analyzerHasRead(t, st)
	// the new file's version: one German track and the English one
	const newVersion = "9d0b0b0b-0000-4000-8000-00000000000d"
	vdir := library.VersionDir(iv.itemDir, newVersion)
	w := iv.wholeOf(t, newSource, iv.arrive, "ger", "eng")
	w.VersionID = newVersion
	w.Write(t, iv.itemDir, "4d0b0b0b-0000-4000-8000-00000000000d", nil)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemversions SET state = 'superseded', supersededby = $2, supersededat = now()
		WHERE id = $1`, ivVersion, newVersion)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemversions (id, item_id, sourceids, state, packageid, dir, completedat)
		VALUES ($1, $2, ARRAY[$3::varchar], 'complete', '4d0b0b0b-0000-4000-8000-00000000000d', $4, now() - interval '61 minutes')`,
		newVersion, bunny, newSource, vdir)
	const why = "audio track de (its original has 2 audio tracks in de, and its package 1)"
	rep, err := library.NewRetirer(st.Pool(), iv.f.cfg, processing.New(st.Pool())).Pass(ctx)
	if err != nil || rep.Superseded != 0 || len(rep.Kept) != 1 || rep.Kept[0].SourceID != ivSource ||
		rep.Kept[0].For != library.KeptSuperseded || !strings.Contains(rep.Kept[0].Why, why) {
		t.Fatalf("the pass once the new version is complete: %+v %+v %v", rep, rep.Kept, err)
	}
	if _, err := os.Stat(iv.old); err != nil {
		t.Fatalf("the old original is gone: %v", err)
	}
	done, err := iv.svc.ReplaceSourceDone(asAddon, bunny, "handed-1")
	if err != nil || done == nil || done.OldFileDeleted || !strings.Contains(done.Message, "; the old file is kept: ") ||
		!strings.Contains(done.Message, why) {
		t.Fatalf("the replace asked about again: %+v %v", done, err)
	}
}

// A file handed over is taken under the lock a scan and an ingest take on
// its name in the arrivals: while another holds it — a scan that records a
// title of a file of that name —, the replace waits, the title keeping its
// file and the file staying in .work/replace; once it is let go, the title is
// given the file.
func TestAReplaceWaitsForTheLockOnItsFilesPath(t *testing.T) {
	iv := newInVersion(t)
	ctx := context.Background()
	tx, err := iv.f.st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('com_nalet_katalog_playbackassets:' || $1))`, iv.arrive); err != nil {
		t.Fatal(err)
	}
	type answer struct {
		res graph.ReplaceSourceResult
		err error
	}
	done := make(chan answer, 1)
	go func() {
		res, err := iv.svc.ReplaceSource(asAddon, graph.ReplaceSourceRequest{ItemID: bunny, Path: iv.handed, DeleteOldFile: true})
		done <- answer{res, err}
	}()
	select {
	case a := <-done:
		t.Fatalf("the replace did not wait for the lock: %+v, %v", a.res, a.err)
	case <-time.After(400 * time.Millisecond):
	}
	if n := storetest.Count(t, iv.f.st, `SELECT count(*) FROM com_nalet_katalog_playbackassets WHERE id = 'a-bunny' AND path = $1`,
		iv.old); n != 1 {
		t.Error("the title lost its file while the replace waited")
	}
	if _, err := os.Stat(iv.arrive); !os.IsNotExist(err) {
		t.Errorf("the file is in the arrivals while the replace waits: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case a := <-done:
		if a.err != nil || !a.res.Replaced {
			t.Fatalf("the replace once the lock is let go: %+v, %v", a.res, a.err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the replace did not go on once the lock was let go")
	}
}

// A replace asked with a key is done once: asked again with that key — its
// first answer lost, the file handed over gone into the arrivals —, it
// changes nothing and answers what it did (repeated: the title's file, the
// old original it superseded). Another key is another replace; the legacy
// layout keeps no key.
func TestAReplaceAskedAgainWithItsKeyIsNotDoneTwice(t *testing.T) {
	iv := newInVersion(t)
	in := graph.ReplaceSourceRequest{ItemID: bunny, Path: iv.handed, DeleteOldFile: true, Key: "tg_1"}
	first, err := iv.svc.ReplaceSource(asAddon, in)
	if err != nil || !first.Replaced || first.Repeated {
		t.Fatalf("the replace: %+v %v", first, err)
	}
	again, err := iv.svc.ReplaceSource(asAddon, in)
	if err != nil || !again.Replaced || !again.Repeated || again.Path != iv.arrive || again.OldPath != iv.old ||
		!again.OldFileSuperseded || again.Reencode != nil || !strings.Contains(again.Message, `a replace asked with the key "tg_1"`) {
		t.Fatalf("asked again with its key: %+v %v", again, err)
	}
	if n := storetest.Count(t, iv.f.st, `SELECT count(*) FROM com_nalet_katalog_itemsources WHERE item_id = $1`, bunny); n != 2 {
		t.Errorf("%d sources, want the old and the new one", n)
	}
	// another key, another file
	other := iv.f.write(t, ".work/replace/acquire/tg_2/Big.Buck.Bunny.2008.REMUX.mkv", 6000)
	res, err := iv.svc.ReplaceSource(asAddon, graph.ReplaceSourceRequest{ItemID: bunny, Path: other, DeleteOldFile: true, Key: "tg_2"})
	if err != nil || !res.Replaced || res.Repeated {
		t.Fatalf("another key: %+v %v", res, err)
	}
	legacy := newReplacing(t)
	_, err = legacy.svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: legacy.cur, Key: "tg_3"})
	if r := sourceRefusal(t, err); r.Code != codeSourceRefused || !strings.Contains(r.Message, "v2 layout alone") {
		t.Errorf("a key with the legacy layout: %+v", r)
	}
}

// A replace's key is its title's alone: another title asked with the same
// key is given its file, as one never asked with it is, and the first title's
// replace is not answered for it.
func TestAReplacesKeyIsItsTitlesAlone(t *testing.T) {
	iv := newInVersion(t)
	const other = "c0c0c0c0-0000-4000-8000-00000000000c"
	if res, err := iv.svc.ReplaceSource(asAddon, graph.ReplaceSourceRequest{ItemID: bunny, Path: iv.handed, DeleteOldFile: true,
		Key: "tg_1"}); err != nil || !res.Replaced || res.Repeated {
		t.Fatalf("the first title's replace: %+v %v", res, err)
	}
	old := iv.f.write(t, ".work/incoming/Elephants Dream (2006).mkv", 100)
	storetest.AddItem(t, iv.f.st, other, "movie", "Elephants Dream", "")
	storetest.Exec(t, iv.f.st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, arrivalpath, sizebytes, state)
		VALUES ('s-other', $1, 'Elephants Dream (2006).mkv', $2, 100, 'present')`, other, old)
	storetest.Exec(t, iv.f.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, sizebytes, isprimary, kind, sourceid)
		VALUES ('a-other', $1, $2, 100, true, 'primary', 's-other')`, other, old)
	handed := iv.f.write(t, ".work/replace/acquire/tg_1/Elephants.Dream.2006.2160p.mkv", 7000)
	res, err := iv.svc.ReplaceSource(asAddon, graph.ReplaceSourceRequest{ItemID: other, Path: handed, DeleteOldFile: true, Key: "tg_1"})
	arrive := filepath.Join(iv.f.cfg.ArrivalsRoot, "Elephants.Dream.2006.2160p.mkv")
	if err != nil || !res.Replaced || res.Repeated || res.ItemID != other || res.Path != arrive {
		t.Fatalf("another title asked with the same key: %+v %v", res, err)
	}
	if n := storetest.Count(t, iv.f.st, `SELECT count(*) FROM com_nalet_katalog_playbackassets WHERE id = 'a-other' AND path = $1`,
		arrive); n != 1 {
		t.Error("the other title was not given its file")
	}
	if n := storetest.Count(t, iv.f.st, `SELECT count(*) FROM com_nalet_katalog_itemsources WHERE replacekey = 'tg_1'`); n != 2 {
		t.Errorf("%d sources keep the key, want one of each title", n)
	}
}

// A replace waits for the lock on its file's name for a while, then is
// refused as busy (SOURCE_BUSY), nothing changed; a caller that stops waiting
// ends the wait, nothing changed; and the lock is let go before the title is
// encoded again, which a scan or an ingest of the name does not wait for.
func TestAReplacesWaitForTheNameIsBoundedAndEndsBeforeTheReencode(t *testing.T) {
	iv := newInVersion(t)
	ctx := context.Background()
	key := `hashtext('com_nalet_katalog_playbackassets:' || $1)`
	holder, err := iv.f.st.Pool().Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Release()
	if _, err := holder.Exec(ctx, `SELECT pg_advisory_lock(`+key+`)`, iv.arrive); err != nil {
		t.Fatal(err)
	}
	iv.svc.pathLockWait = 300 * time.Millisecond
	in := graph.ReplaceSourceRequest{ItemID: bunny, Path: iv.handed, DeleteOldFile: true, Reencode: true}
	began := time.Now()
	_, err = iv.svc.ReplaceSource(asAddon, in)
	if r := sourceRefusal(t, err); r.Code != codeSourceBusy || !strings.Contains(r.Message, "is held longer than 300ms") ||
		time.Since(began) > 10*time.Second {
		t.Errorf("a name held: %+v after %s", r, time.Since(began))
	}
	stopped, cancel := context.WithTimeout(asAddon, 200*time.Millisecond)
	defer cancel()
	iv.svc.pathLockWait = time.Hour
	began = time.Now()
	if _, err := iv.svc.ReplaceSource(stopped, in); !errors.Is(err, context.DeadlineExceeded) || time.Since(began) > 10*time.Second {
		t.Errorf("a caller that stops waiting: %v after %s", err, time.Since(began))
	}
	if n := storetest.Count(t, iv.f.st, `SELECT count(*) FROM com_nalet_katalog_playbackassets WHERE id = 'a-bunny' AND path = $1`,
		iv.old); n != 1 {
		t.Error("a replace that did not get the name changed the title's file")
	}
	if _, err := os.Stat(iv.handed); err != nil {
		t.Errorf("the file handed over left .work/replace: %v", err)
	}
	if _, err := holder.Exec(ctx, `SELECT pg_advisory_unlock(`+key+`)`, iv.arrive); err != nil {
		t.Fatal(err)
	}
	// the name is free again: no connection of the refused replaces holds it
	var free bool
	if err := holder.QueryRow(ctx, `SELECT pg_try_advisory_lock(`+key+`)`, iv.arrive).Scan(&free); err != nil || !free {
		t.Fatalf("the name after the refused replaces: free %v, %v", free, err)
	}
	if _, err := holder.Exec(ctx, `SELECT pg_advisory_unlock(`+key+`)`, iv.arrive); err != nil {
		t.Fatal(err)
	}

	probe := &lockProbe{pool: iv.f.st, path: iv.arrive}
	iv.svc.reencoder = probe
	res, err := iv.svc.ReplaceSource(asAddon, in)
	if err != nil || !res.Replaced || res.Reencode == nil {
		t.Fatalf("the replace once the name is free: %+v, %v", res, err)
	}
	if probe.asked != 1 || !probe.free {
		t.Errorf("the re-encode: asked %d times, the name free then %v; want it let go before", probe.asked, probe.free)
	}
}

// lockProbe is a re-encoder that reads, when it is asked, whether the lock on
// the name path is free.
type lockProbe struct {
	pool  *store.Store
	path  string
	asked int
	free  bool
}

func (p *lockProbe) AnalyzeReplaced(ctx context.Context, id string, _ bool) (graph.ReencodeResult, string, error) {
	r, err := p.ReencodeItem(ctx, id)
	return r, "the analyzer is told", err
}

func (p *lockProbe) ReencodeItem(ctx context.Context, id string) (graph.ReencodeResult, error) {
	p.asked++
	conn, err := p.pool.Pool().Acquire(ctx)
	if err != nil {
		return graph.ReencodeResult{}, err
	}
	defer conn.Release()
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtext('com_nalet_katalog_playbackassets:' || $1))`, p.path).
		Scan(&p.free); err != nil {
		return graph.ReencodeResult{}, err
	}
	if p.free {
		_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(hashtext('com_nalet_katalog_playbackassets:' || $1))`, p.path)
	}
	return graph.ReencodeResult{ItemID: id, Titles: 1, Reencoded: 1, Message: "encoding it again"}, nil
}

// A replace asked again with its key once the file it gave the title went on
// - superseded by another, then retired - answers what it did and what became
// of the file since: where it is while it is there, no path once it is not;
// replaceSourceDone answers the same, changing nothing, and nil for a key no
// replace of the title was asked with. It is refused as replaceSource refuses
// a key: a title there is not, the legacy layout, an addon not named.
func TestARepeatedAnswerSaysWhatBecameOfTheFile(t *testing.T) {
	iv := newInVersion(t)
	in := graph.ReplaceSourceRequest{ItemID: bunny, Path: iv.handed, DeleteOldFile: true, Key: "tg_1"}
	if done, err := iv.svc.ReplaceSourceDone(asAddon, bunny, "tg_1"); err != nil || done != nil {
		t.Fatalf("before any replace: %+v, %v", done, err)
	}
	if res, err := iv.svc.ReplaceSource(asAddon, in); err != nil || !res.Replaced || res.Repeated || res.FileState != "" {
		t.Fatalf("the replace: %+v %v", res, err)
	}
	done, err := iv.svc.ReplaceSourceDone(asAddon, bunny, "tg_1")
	if err != nil || done == nil || !done.Repeated || !done.Replaced || done.FileState != library.SourcePresent ||
		done.Path != iv.arrive || done.OldPath != iv.old || !done.OldFileSuperseded {
		t.Fatalf("what it did: %+v, %v", done, err)
	}
	if done, err := iv.svc.ReplaceSourceDone(asAddon, bunny, "tg_9"); err != nil || done != nil {
		t.Errorf("another key: %+v, %v", done, err)
	}
	// another file took its place
	other := iv.f.write(t, ".work/replace/acquire/tg_2/Big.Buck.Bunny.2008.REMUX.mkv", 6000)
	if res, err := iv.svc.ReplaceSource(asAddon, graph.ReplaceSourceRequest{ItemID: bunny, Path: other, DeleteOldFile: true,
		Key: "tg_2"}); err != nil || !res.Replaced {
		t.Fatalf("the replace after it: %+v %v", res, err)
	}
	again, err := iv.svc.ReplaceSource(asAddon, in)
	if err != nil || !again.Repeated || again.FileState != library.SourceSuperseded || again.Path != iv.arrive ||
		!strings.Contains(again.Message, "at "+iv.arrive+", superseded since") {
		t.Errorf("superseded since: %+v %v", again, err)
	}
	// retired
	storetest.Exec(t, iv.f.st, `UPDATE com_nalet_katalog_itemsources SET state = 'deleted', arrivalpath = NULL, deletedat = now()
		WHERE replacekey = 'tg_1'`)
	again, err = iv.svc.ReplaceSource(asAddon, in)
	if err != nil || !again.Repeated || !again.Replaced || again.FileState != library.SourceDeleted || again.Path != "" ||
		!strings.Contains(again.Message, "no longer on disk, deleted since") {
		t.Errorf("retired since: %+v %v", again, err)
	}
	if done, err := iv.svc.ReplaceSourceDone(asAddon, bunny, "tg_1"); err != nil || done == nil || done.FileState != library.SourceDeleted ||
		done.Path != "" {
		t.Errorf("what it did, retired since: %+v, %v", done, err)
	}

	_, err = iv.svc.ReplaceSourceDone(asAddon, "c1c1c1c1-0000-4000-8000-00000000000c", "tg_1")
	if r := sourceRefusal(t, err); r.Code != codeNotFound {
		t.Errorf("a title there is not: %+v", r)
	}
	other2 := auth.WithPrincipal(context.Background(), &auth.Principal{Subject: "addon-2", Client: "another-addon",
		Claims: map[string]any{"realm_access": map[string]any{"roles": []any{"zaentrum-addon"}}}})
	if _, err := iv.svc.ReplaceSourceDone(other2, bunny, "tg_1"); err == nil || !strings.Contains(err.Error(), "library.replace.clients") {
		t.Errorf("an addon the catalog does not name: %v", err)
	}
	storetest.Exec(t, iv.f.st, `UPDATE com_nalet_katalog_settings SET valuetext = 'legacy' WHERE key = 'library.layout'`)
	_, err = iv.svc.ReplaceSourceDone(asAddon, bunny, "tg_1")
	if r := sourceRefusal(t, err); r.Code != codeSourceRefused || !strings.Contains(r.Message, "v2 layout alone") {
		t.Errorf("the legacy layout: %+v", r)
	}
}

// A replace stopped halfway is finished by the next ask: a link of the file
// handed over that it left in the arrivals, uncommitted, is taken as it is;
// one committed whose name in .work/replace was not removed is the title's
// file already, and that name goes.
func TestAReplaceStoppedHalfwayIsFinishedByTheNextAsk(t *testing.T) {
	iv := newInVersion(t)
	if err := os.MkdirAll(filepath.Dir(iv.arrive), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(iv.handed, iv.arrive); err != nil { // a link an ask stopped before left
		t.Fatal(err)
	}
	res, err := iv.svc.ReplaceSource(asAddon, graph.ReplaceSourceRequest{ItemID: bunny, Path: iv.handed, DeleteOldFile: true})
	if err != nil || !res.Replaced || res.Path != iv.arrive {
		t.Fatalf("the replace over its own link: %+v %v", res, err)
	}
	if _, err := os.Stat(iv.handed); !os.IsNotExist(err) {
		t.Errorf("the name in .work/replace is there: %v", err)
	}
	// committed, its name in .work/replace left
	if err := os.Link(iv.arrive, iv.handed); err != nil {
		t.Fatal(err)
	}
	res, err = iv.svc.ReplaceSource(asAddon, graph.ReplaceSourceRequest{ItemID: bunny, Path: iv.handed, DeleteOldFile: true})
	if err != nil || res.Replaced || !strings.Contains(res.Message, "is the title's file already: nothing changed") {
		t.Fatalf("asked again once committed: %+v %v", res, err)
	}
	if _, err := os.Stat(iv.handed); !os.IsNotExist(err) {
		t.Errorf("the name left in .work/replace is there still: %v", err)
	}
	if _, err := os.Stat(iv.arrive); err != nil {
		t.Errorf("the title's file is gone: %v", err)
	}
}

// A replace whose commit fails leaves the files as they were: its link in
// the arrivals goes, the file handed over stays in .work/replace, the title
// keeps its file.
func TestAReplaceWhoseCommitFailsLeavesTheFiles(t *testing.T) {
	iv := newInVersion(t)
	storetest.Exec(t, iv.f.st, `CREATE FUNCTION refuse_commit() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'the commit is refused'; END $$`)
	storetest.Exec(t, iv.f.st, `CREATE CONSTRAINT TRIGGER refuse_commit AFTER UPDATE ON com_nalet_katalog_items
		DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION refuse_commit()`)
	_, err := iv.svc.ReplaceSource(asAddon, graph.ReplaceSourceRequest{ItemID: bunny, Path: iv.handed, DeleteOldFile: true})
	if err == nil || !strings.Contains(err.Error(), "the commit is refused") {
		t.Fatalf("a replace whose commit fails: %v", err)
	}
	if _, err := os.Stat(iv.handed); err != nil {
		t.Errorf("the file handed over left .work/replace: %v", err)
	}
	if _, err := os.Stat(iv.arrive); !os.IsNotExist(err) {
		t.Errorf("the arrivals keep the link: %v", err)
	}
	if n := storetest.Count(t, iv.f.st, `SELECT count(*) FROM com_nalet_katalog_playbackassets WHERE id = 'a-bunny' AND path = $1`,
		iv.old); n != 1 {
		t.Error("the title lost its file")
	}
}

// A file handed over in a folder that leads, by a link, to a title's file is
// that file: refused as taken (SOURCE_CONFLICT), not given to another title,
// and so is an original the library keeps at the path. A file that cannot be
// read, or lies in a folder that cannot, is refused as busy, for a later ask.
func TestWhatAFileHandedOverMayNotBe(t *testing.T) {
	iv := newInVersion(t)
	other := iv.f.write(t, ".work/incoming/Another Film (1999)/Another Film (1999).mkv", 300)
	storetest.AddItem(t, iv.f.st, "a0a0a0a0-0000-4000-8000-0000000000a0", "movie", "Another Film", "")
	storetest.Exec(t, iv.f.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, sizebytes, isprimary, kind)
		VALUES ('a-other', 'a0a0a0a0-0000-4000-8000-0000000000a0', $1, 300, true, 'primary')`, other)
	linked := filepath.Join(iv.f.cfg.WorkRoot, "replace", "acquire", "tg_9")
	if err := os.Symlink(filepath.Dir(other), linked); err != nil {
		t.Fatal(err)
	}
	_, err := iv.svc.ReplaceSource(asAddon, graph.ReplaceSourceRequest{ItemID: bunny, Path: filepath.Join(linked, filepath.Base(other)),
		DeleteOldFile: true})
	if r := sourceRefusal(t, err); r.Code != codeSourceConflict || r.ItemID != "a0a0a0a0-0000-4000-8000-0000000000a0" {
		t.Errorf("a file another title's by a folder's link: %+v", r)
	}
	if n := storetest.Count(t, iv.f.st, `SELECT count(*) FROM com_nalet_katalog_playbackassets WHERE id = 'a-bunny' AND path = $1`,
		iv.old); n != 1 {
		t.Error("the title lost its file")
	}
	if err := os.Chmod(iv.handed, 0); err != nil {
		t.Fatal(err)
	}
	_, err = iv.svc.ReplaceSource(asAddon, graph.ReplaceSourceRequest{ItemID: bunny, Path: iv.handed, DeleteOldFile: true})
	if r := sourceRefusal(t, err); r.Code != codeSourceBusy || !strings.Contains(r.Message, "cannot be read") {
		t.Errorf("a file that cannot be read: %+v", r)
	}
	if err := os.Chmod(iv.handed, 0o644); err != nil {
		t.Fatal(err)
	}
	// nor one in a folder that cannot be read
	folder := filepath.Dir(iv.handed)
	if err := os.Chmod(folder, 0); err != nil {
		t.Fatal(err)
	}
	_, err = iv.svc.ReplaceSource(asAddon, graph.ReplaceSourceRequest{ItemID: bunny, Path: iv.handed, DeleteOldFile: true})
	_ = os.Chmod(folder, 0o755)
	if r := sourceRefusal(t, err); r.Code != codeSourceBusy || !strings.Contains(r.Message, "cannot be read") {
		t.Errorf("a file in a folder that cannot be read: %+v", r)
	}
	// An original the library keeps at the path — another title's,
	// superseded, which no asset names now — is no file to give a title.
	kept := iv.f.write(t, ".work/incoming/Kept Film (1999).mkv", 400)
	storetest.AddItem(t, iv.f.st, "a1a1a1a1-0000-4000-8000-0000000000a1", "movie", "Kept Film", "")
	storetest.Exec(t, iv.f.st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, arrivalpath, sizebytes, state,
		supersededby, supersededat) VALUES ('s-kept', 'a1a1a1a1-0000-4000-8000-0000000000a1', 'Kept Film (1999).mkv', $1, 400,
		'superseded', 's-other', now())`, kept)
	_, err = iv.svc.ReplaceSource(asAddon, graph.ReplaceSourceRequest{ItemID: bunny, Path: kept, DeleteOldFile: true})
	if r := sourceRefusal(t, err); r.Code != codeSourceConflict || r.ItemID != "a1a1a1a1-0000-4000-8000-0000000000a1" ||
		!strings.Contains(r.Message, "is an original of item a1a1a1a1-0000-4000-8000-0000000000a1 already (superseded)") {
		t.Errorf("another title's superseded original: %+v", r)
	}
}

// An addon replaces a title's file only once the catalog names its client
// (library.replace.clients, among others, by commas or spaces): one it does
// not name is refused (FORBIDDEN) whatever its role, nothing changed, the
// setting saying whom it names. An admin, and the platform's service
// account, are no addon.
func TestOnlyTheAddonsTheCatalogNamesReplaceATitlesFile(t *testing.T) {
	iv := newInVersion(t)
	other := auth.WithPrincipal(context.Background(), &auth.Principal{Subject: "addon-2", Client: "another-addon",
		Claims: map[string]any{"realm_access": map[string]any{"roles": []any{"zaentrum-addon"}}}})
	in := graph.ReplaceSourceRequest{ItemID: bunny, Path: iv.handed, DeleteOldFile: true}
	_, err := iv.svc.ReplaceSource(other, in)
	var forbidden *auth.Forbidden
	if !errors.As(err, &forbidden) || forbidden.Extensions()["code"] != "FORBIDDEN" ||
		!strings.Contains(err.Error(), "library.replace.clients names (it names example-addon, and not another-addon)") {
		t.Fatalf("an addon the catalog does not name: %v", err)
	}
	if n := storetest.Count(t, iv.f.st, `SELECT count(*) FROM com_nalet_katalog_playbackassets WHERE id = 'a-bunny' AND path = $1`,
		iv.old); n != 1 {
		t.Error("a forbidden replace changed the title")
	}
	if _, err := os.Stat(iv.handed); err != nil {
		t.Errorf("a forbidden replace took the file: %v", err)
	}
	storetest.Exec(t, iv.f.st, `UPDATE com_nalet_katalog_settings SET valuetext = ' example-addon,another-addon ' WHERE key = 'library.replace.clients'`)
	if res, err := iv.svc.ReplaceSource(other, in); err != nil || !res.Replaced {
		t.Fatalf("an addon the catalog names among others: %+v %v", res, err)
	}
	storetest.Exec(t, iv.f.st, `DELETE FROM com_nalet_katalog_settings WHERE key = 'library.replace.clients'`)
	for name, ctx := range map[string]context.Context{
		"an addon":      asAddon,
		"another addon": other,
	} {
		if _, err := iv.svc.ReplaceSource(ctx, graph.ReplaceSourceRequest{ItemID: bunny, Path: iv.arrive}); !errors.As(err, &forbidden) ||
			!strings.Contains(err.Error(), "(it names none, and not ") {
			t.Errorf("%s with none named: %v", name, err)
		}
	}
	admin := auth.WithPrincipal(context.Background(), &auth.Principal{Subject: "admin-1", Client: "zaentrum-portal",
		Claims: map[string]any{"realm_access": map[string]any{"roles": []any{"zaentrum-admin", "zaentrum-addon"}}}})
	service := auth.WithPrincipal(context.Background(), &auth.Principal{Subject: "service-1", Client: "zaentrum-manager",
		Claims: map[string]any{"realm_access": map[string]any{"roles": []any{"zaentrum-addon"}}}})
	for name, ctx := range map[string]context.Context{"an admin": admin, "the service account": service} {
		if res, err := iv.svc.ReplaceSource(ctx, graph.ReplaceSourceRequest{ItemID: bunny, Path: iv.arrive}); err != nil ||
			res.Replaced {
			t.Errorf("%s with no addon named: %+v %v; want it asked, nothing to change", name, res, err)
		}
	}
}

// A title that holds its originals (holdOriginal) is given its new file all
// the same, its old original superseded, and kept so: the answer says it
// stays while the title holds them.
func TestAHeldTitlesOldOriginalStaysSuperseded(t *testing.T) {
	iv := newInVersion(t)
	storetest.Exec(t, iv.f.st, `UPDATE com_nalet_katalog_items SET retirehold = true WHERE id = $1`, bunny)
	res, err := iv.svc.ReplaceSource(asAddon, graph.ReplaceSourceRequest{ItemID: bunny, Path: iv.handed, DeleteOldFile: true})
	if err != nil || !res.OldFileSuperseded || !strings.Contains(res.Message, "and not while the title holds its originals (holdOriginal)") {
		t.Fatalf("the replace of a held title: %+v %v", res, err)
	}
	if src, _ := library.SourceByID(context.Background(), iv.f.st.Pool(), ivSource); src == nil || src.State != library.SourceSuperseded {
		t.Errorf("the old source: %+v", src)
	}
}

// A title whose original is being retired is given no other file, asked to
// keep the old one or not: refused as busy, nothing changed — the title
// keeps its file, the old one stays in its version's folder, retiring, and
// the file handed over in .work/replace.
func TestAReplaceOfAnOriginalBeingRetiredIsBusy(t *testing.T) {
	for _, drop := range []bool{true, false} {
		iv := newInVersion(t)
		storetest.Exec(t, iv.f.st, `UPDATE com_nalet_katalog_itemsources SET state = 'retiring' WHERE id = $1`, ivSource)
		_, err := iv.svc.ReplaceSource(asAddon, graph.ReplaceSourceRequest{ItemID: bunny, Path: iv.handed, DeleteOldFile: drop, Reencode: true})
		if r := sourceRefusal(t, err); r.Code != codeSourceBusy || !strings.Contains(r.Message, "is being retired") {
			t.Errorf("deleteOldFile %v, while the original is retired: %+v", drop, r)
		}
		if n := storetest.Count(t, iv.f.st, `SELECT count(*) FROM com_nalet_katalog_playbackassets WHERE id = 'a-bunny' AND path = $1
			AND sourceid = $2`, iv.old, ivSource); n != 1 {
			t.Error("the title lost its file")
		}
		for _, p := range []string{iv.old, iv.handed} {
			if _, err := os.Stat(p); err != nil {
				t.Errorf("%s went: %v", p, err)
			}
		}
		if n := storetest.Count(t, iv.f.st, `SELECT count(*) FROM com_nalet_katalog_itemsources WHERE item_id = $1`, bunny); n != 1 {
			t.Errorf("%d sources, want the old one alone", n)
		}
		if src, _ := library.SourceByID(context.Background(), iv.f.st.Pool(), ivSource); src == nil || src.State != library.SourceRetiring {
			t.Errorf("the old source: %+v", src)
		}
	}
}

// filesUnder lists the files under dir.
func filesUnder(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	_ = filepath.WalkDir(dir, func(path string, e os.DirEntry, err error) error {
		if err == nil && !e.IsDir() {
			out = append(out, path)
		}
		return nil
	})
	return out
}

func derefTest(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// tenMinutes is a source record's container of a ten-minute film, the
// length its read's windows are placed by.
var tenMinutes = map[string]any{"format": "matroska,webm", "durationMs": 600000}

// statedEssence is the essence e with each fact the deletion gate compares
// that e doesn't state stated as the record logic writes it of a file with
// nothing of it (false, 0, none), and of a picture of 1080 lines of 8 bits.
func statedEssence(e map[string]any) map[string]any {
	out := map[string]any{}
	for _, k := range []string{"surround", "losslessAudio", "objectAudio", "hdr10Metadata", "dolbyVision", "stereo3d",
		"imageSubtitles", "styledSubtitles", "fonts", "closedCaptions"} {
		out[k] = false
	}
	for _, k := range []string{"maxAudioChannels", "subtitleTracks", "commentaryTracks", "commentarySubtitles",
		"audioDescriptionTracks"} {
		out[k] = 0
	}
	out["maxVideoHeight"], out["videoBitDepth"] = 1080, 8
	// and its field order, as the record logic writes it of a progressive
	// picture: no fields
	out["interlaced"] = false
	for _, k := range []string{"audioLanguages", "subtitleLanguages", "sdhSubtitleLanguages", "forcedSubtitleLanguages"} {
		out[k] = []string{}
	}
	for k, v := range e {
		out[k] = v
	}
	return out
}
