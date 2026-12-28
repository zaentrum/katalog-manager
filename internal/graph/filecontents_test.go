package graph

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/filecontents"
	"github.com/zaentrum/katalog-manager/internal/storage/storagetest"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// ---- the records of an invented film ----

// record writes doc as the record at path.
func record(t *testing.T, path string, doc any) {
	t.Helper()
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

type j = map[string]any

// The film's folder, its source's and the version before the one that plays, as
// the library lays them out (shown_test.go has the version that plays).
var (
	aFilmFolder  = path.Dir(path.Dir(aVersion))
	aSource      = aFilmFolder + "/sources/77d04a9b-1c8e-4f62-b3a7-2e5d9c14f806"
	aVersionGone = aFilmFolder + "/versions/0c58a1f7-93b2-4e6d-8a10-4f7b2d9c6e35"
)

// The languages of the film's sound tracks in order, English first; its
// subtitles start at the second.
var trackLanguages = []string{"eng", "ger", "fra", "ita", "spa", "por", "nld", "swe", "nor", "dan", "fin"}

func soundLanguage(i int) string    { return trackLanguages[i%len(trackLanguages)] }
func subtitleLanguage(i int) string { return trackLanguages[(i+1)%len(trackLanguages)] }

// packageWith is a package of one HEVC picture, copied, with audio sound tracks
// (and one in 5.1 beside them) and subs subtitles.
func packageWith(audio, subs int) j {
	tracks, subtitles := []any{}, []any{}
	for i := 0; i < audio; i++ {
		tracks = append(tracks, j{"codec": "mp4a.40.2", "language": soundLanguage(i), "channels": 2, "default": i == 0, "purpose": "main"})
	}
	for i := 0; i < subs; i++ {
		subtitles = append(subtitles, j{"language": subtitleLanguage(i), "format": "webvtt", "purpose": "dialogue"})
	}
	return j{"schema": "zaentrum.library.package/2", "essence": j{"videoBitDepth": 10},
		"renditions": j{"video": []any{j{"codec": "hvc1.2.4.L120.90", "width": 1920, "height": 804, "videoRange": "SDR",
			"encoder": "copy", "bitrateBps": 2000000}},
			"audio":         tracks,
			"audioSurround": []any{j{"codec": "ec-3", "language": "eng", "channels": 6, "purpose": "main"}}},
		"subtitles": subtitles}
}

// original is the record of the original a package with audio sound tracks and
// subs subtitles is made of: a picture, a cover, a 7.1 TrueHD track with Atmos
// and a 5.1 track of each further language, a commentary, an English subtitle
// for the hearing impaired in pictures and one in text for each of subs.
func original(audio, subs int) j {
	streams := []any{
		j{"type": "video", "codec": "hevc", "width": 1920, "height": 804, "bitDepth": 10, "bitrate": 2000000,
			"hdr": j{"format": "sdr"}},
		j{"type": "video", "codec": "mjpeg", "dispositions": j{"attachedPic": true}},
		j{"type": "audio", "codec": "truehd", "profile": "Dolby TrueHD + Dolby Atmos", "language": "en",
			"languageRaw": "eng", "channels": 8, "objectAudio": "atmos", "purpose": "main", "dispositions": j{"default": true}},
	}
	for i := 1; i < audio; i++ {
		streams = append(streams, j{"type": "audio", "codec": "ac3", "languageRaw": soundLanguage(i), "channels": 6, "purpose": "main"})
	}
	streams = append(streams,
		j{"type": "audio", "codec": "ac3", "language": nil, "languageRaw": "und", "channels": 2, "purpose": "commentary"},
		j{"type": "subtitle", "codec": "hdmv_pgs_subtitle", "languageRaw": "eng", "purpose": "sdh"})
	for i := 0; i < subs; i++ {
		streams = append(streams, j{"type": "subtitle", "codec": "subrip", "languageRaw": subtitleLanguage(i), "purpose": "dialogue"})
	}
	return j{"schema": "zaentrum.library.source/2", "streams": streams}
}

// filmWith is the film m1 of a catalog: a package with audio tracks and subs
// subtitles, verified in full, and its original, deleted or kept, with a
// subtitle added later. It returns root.
func filmWith(t *testing.T, f *storagesAPI, root string, deleted bool, audio, subs int) string {
	t.Helper()
	storetest.Exec(t, f.st, `CREATE VIEW katalogservice_playbackassets AS SELECT id, item_id, path, codec, resolution,
		bitratekbps, sizebytes, hash, isprimary, kind, audiocodec, audiolanguage, audiochannels, audiobitratekbps,
		audiotrackcount, subtitletrackcount, durationms, NULL::int AS sizemb FROM com_nalet_katalog_playbackassets`)
	storetest.AddItem(t, f.st, "m1", "movie", "Big Buck Bunny", "")
	version, source := root+"/"+aVersion, root+"/"+aSource
	record(t, root+"/"+aPackage, packageWith(audio, subs))
	record(t, source+"/source.json", original(audio, subs))
	kind, state, at, primary := "primary", "present", root+"/"+anOriginal, true
	if deleted {
		kind, state, at, primary = "original", "deleted", source, false
	}
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, sizebytes, state, recorddir)
		VALUES ('s1', 'm1', 'original.mkv', 9, $1, $2)`, state, source)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemversions (id, item_id, state, dir, verifiedat, verifiedlevel)
		VALUES ('v1', 'm1', 'complete', $1, '2026-10-29T11:00:00Z', 'full')`, version)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary, kind, sourceid, versionid)
		VALUES ('a1', 'm1', $1, $2, $3, 's1', NULL), ('a2', 'm1', $4, false, 'packaged', NULL, 'v1')`,
		at, primary, kind, root+"/"+aPackage)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_subtitleassets (id, item_id, path, format, lang, origin, issdh, versionid)
		VALUES ('t1', 'm1', $1, 'webvtt', 'zh-Hans', 'provider', false, 'v1'),
		       ('t2', 'm1', $2, 'webvtt', 'fr', 'provider', false, 'v0')`,
		version+"/subs/attached-1.zh-Hans.vtt", root+"/"+aVersionGone+"/subs/attached-2.fr.vtt")
	return root
}

const contents = `{ item(id: "m1") { assets { kind video { codec bitDepth width height range bitrateKbps copied }
	audio { language codec channels default purpose } subtitles { language kind format from } checked } } }`

type answered struct {
	Item struct {
		Assets []struct {
			Kind  *string
			Video *struct {
				Codec, Range                 *string
				BitDepth, Width, BitrateKbps *int
				Copied                       bool
			}
			Audio, Subtitles     []map[string]any
			Checked              *string
			Storage, StoragePath *string
		}
		FileTracks []struct {
			File, Track, Said string
			Language, Note    *string
		}
	}
}

func (f *storagesAPI) answered(t *testing.T, query string) answered {
	t.Helper()
	var out answered
	got := f.as(as(admin), query, nil)
	if err := json.Unmarshal([]byte(got), &out); err != nil {
		t.Fatalf("%s: %s", query, got)
	}
	return out
}

func lines(list []map[string]any, keys ...string) []string {
	out := []string{}
	for _, m := range list {
		said := []string{}
		for _, k := range keys {
			said = append(said, fmt.Sprint(m[k]))
		}
		out = append(out, strings.Join(said, " "))
	}
	return out
}

func TestK_C43_EveryTrackOfAPackageAndItsOriginal(t *testing.T) {
	f := newStoragesAPI(t, false)
	filmWith(t, f, f.media, false, 11, 30)
	got := f.answered(t, contents).Item.Assets
	if len(got) != 2 {
		t.Fatalf("%d files", len(got))
	}
	original, pkg := got[0], got[1]

	// eleven stereo tracks and the 5.1 beside them; thirty subtitles of the
	// file and the one added for this version
	audio := lines(pkg.Audio, "language", "codec", "channels")
	if len(audio) != 12 || audio[0] != "eng AAC 2" || audio[11] != "eng E-AC-3 6" {
		t.Errorf("package audio %d: %v", len(audio), audio)
	}
	subs := lines(pkg.Subtitles, "language", "kind", "format", "from")
	if len(subs) != 31 || subs[0] != "ger dialogue WebVTT file" || subs[30] != "zh-Hans dialogue WebVTT added" {
		t.Errorf("package subtitles %d: %v", len(subs), subs)
	}
	if v := pkg.Video; v == nil || *v.Codec != "HEVC" || *v.BitDepth != 10 || *v.Range != "SDR" || !v.Copied || v.BitrateKbps != nil {
		t.Errorf("package video %+v", v)
	}
	if pkg.Checked == nil || *pkg.Checked != "29 Oct 2026 · every file" {
		t.Errorf("checked %v", pkg.Checked)
	}

	// the original: its own streams, no cover, nothing added, never checked
	own := lines(original.Audio, "language", "codec", "channels", "default", "purpose")
	if len(own) != 12 || own[0] != "eng TrueHD Atmos 8 true main" || own[10] != "fin AC-3 6 false main" ||
		own[11] != "<nil> AC-3 2 false commentary" {
		t.Errorf("original audio %d: %q", len(own), own)
	}
	ownSubs := lines(original.Subtitles, "language", "kind", "format", "from")
	if len(ownSubs) != 31 || ownSubs[0] != "eng sdh PGS file" || ownSubs[1] != "ger dialogue SRT file" {
		t.Errorf("original subtitles %d: %v", len(ownSubs), ownSubs)
	}
	if v := original.Video; v == nil || *v.Codec != "HEVC" || v.Copied || *v.BitrateKbps != 2000 || original.Checked != nil {
		t.Errorf("original video %+v, checked %v", v, original.Checked)
	}
}

func TestK_C43_ADeletedOriginalStillSaysWhatItHad(t *testing.T) {
	f := newStoragesAPI(t, false)
	filmWith(t, f, f.media, true, 1, 0)
	got := f.answered(t, contents).Item.Assets
	for _, a := range got {
		if a.Kind != nil && *a.Kind == "original" {
			if len(a.Audio) != 2 || len(a.Subtitles) != 1 || a.Video == nil {
				t.Errorf("deleted original: %d audio, %d subtitles, video %v", len(a.Audio), len(a.Subtitles), a.Video)
			}
			return
		}
	}
	t.Errorf("no deleted original in %+v", got)
}

func TestK_C43_AFileWithoutARecordSaysNothingOfIt(t *testing.T) {
	f := newStoragesAPI(t, false)
	root := filmWith(t, f, f.media, false, 1, 1)
	// the original's record is gone, the package's is no record
	if err := os.Remove(root + "/" + aSource + "/source.json"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(root+"/"+aPackage, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.want(t, `{ item(id: "m1") { assets { video { codec } audio { codec } subtitles { kind } } fileTracks { said } } }`,
		`{"item":{"assets":[{"video":null,"audio":null,"subtitles":null},{"video":null,"audio":null,"subtitles":null}],`+
			`"fileTracks":[]}}`)
	// what the catalog keeps is still said
	if got := f.answered(t, contents).Item.Assets[1].Checked; got == nil || *got != "29 Oct 2026 · every file" {
		t.Errorf("checked %v", got)
	}
}

func TestK_C43_ARecordThatIsTooLargeIsNotRead(t *testing.T) {
	f := newStoragesAPI(t, false)
	root := filmWith(t, f, f.media, false, 1, 1)
	doc := original(1, 1)
	doc["padding"] = strings.Repeat("x", 1<<20)
	record(t, root+"/"+aSource+"/source.json", doc)
	if a := f.answered(t, contents).Item.Assets[0]; a.Audio != nil || a.Video != nil {
		t.Errorf("%+v", a)
	}
}

func TestK_C43_NothingIsAskedOfAStorageThatIsAway(t *testing.T) {
	for _, way := range storagetest.Ways {
		t.Run(way.Name, func(t *testing.T) {
			f := newStoragesAPI(t, true)
			filmWith(t, f, f.two.Fast, false, 1, 1)
			if a := f.answered(t, contents).Item.Assets[0]; len(a.Audio) != 2 {
				t.Fatalf("with the storage there: %+v", a)
			}
			defer way.Take(t, f.two, f.two.Fast)()
			f.two.Ask(t)
			var mu sync.Mutex
			asked := []string{}
			defer f.two.Hold(func(op, path string) bool {
				if strings.HasSuffix(path, ".json") && strings.Contains(path, "/"+aFilmFolder+"/") {
					mu.Lock()
					asked = append(asked, op+" "+path)
					mu.Unlock()
				}
				return false
			})()
			var got answered
			said := loggedWhile(func() {
				got = f.answered(t, `{ item(id: "m1") { assets { storage storagePath video { codec } audio { codec } checked } } }`)
			})
			// a storage that is away is no record that can't be read
			if strings.Contains(said, "can't be read") {
				t.Errorf("logged: %s", said)
			}
			for _, a := range got.Item.Assets {
				if a.Video != nil || a.Audio != nil {
					t.Errorf("%+v", a)
				}
			}
			// the package is named by its folder, and checked as the catalog has it
			pkg := got.Item.Assets[1]
			if *pkg.Storage != "fast" || *pkg.StoragePath != aVersion || pkg.Checked == nil || *pkg.Checked != "29 Oct 2026 · every file" {
				t.Errorf("%s %s %v", *pkg.Storage, *pkg.StoragePath, pkg.Checked)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(asked) > 0 {
				t.Errorf("the storage was asked: %v", asked)
			}
		})
	}
}

func TestK_C43_AListReadsNoRecord(t *testing.T) {
	f := newStoragesAPI(t, false)
	filmWith(t, f, f.media, false, 1, 1)
	f.want(t, `{ items(ids: ["m1"]) { assets { video { codec } audio { codec } checked } fileTracks { said } } }`,
		`{"items":[{"assets":[{"video":null,"audio":null,"checked":null},{"video":null,"audio":null,"checked":null}],`+
			`"fileTracks":null}]}`)
}

func TestK_C43_TheTracksInWords(t *testing.T) {
	f := newStoragesAPI(t, false)
	filmWith(t, f, f.media, false, 1, 1)
	got := f.answered(t, `{ item(id: "m1") { fileTracks { file track language said note } } }`).Item.FileTracks
	said := []string{}
	deref := func(p *string) string {
		if p == nil {
			return "-"
		}
		return *p
	}
	for _, x := range got {
		said = append(said, strings.Join([]string{x.File, x.Track, deref(x.Language), x.Said, deref(x.Note)}, "|"))
	}
	want := []string{
		"primary|video|-|HEVC 10 bit · 1920 × 804 · SDR · 2.0 Mbit/s|-",
		"primary|audio|English|TrueHD Atmos 7.1|-",
		"primary|audio|Unknown|AC-3 2.0|commentary",
		"primary|subtitle|English|PGS|CC",
		"primary|subtitle|German|SRT|-",
		"packaged|video|-|HEVC 10 bit · 1920 × 804 · SDR · copied|-",
		"packaged|audio|English|AAC 2.0|-",
		"packaged|audio|English|E-AC-3 5.1|-",
		"packaged|subtitle|German|WebVTT|-",
		"packaged|subtitle|Chinese (Simplified)|WebVTT|added",
	}
	if strings.Join(said, "\n") != strings.Join(want, "\n") {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(said, "\n"), strings.Join(want, "\n"))
	}
}

const contentsOfKinds = `{ item(id: "m1") { assets { kind audio { language } subtitles { language kind format from } } } }`

// saidOfOriginals are the originals' first sound track and their subtitles.
func (f *storagesAPI) saidOfOriginals(t *testing.T) []string {
	t.Helper()
	out := []string{}
	for _, a := range f.answered(t, contentsOfKinds).Item.Assets {
		kind := "primary"
		if a.Kind != nil {
			kind = *a.Kind
		}
		if kind != "packaged" && len(a.Audio) > 0 {
			out = append(out, fmt.Sprintf("%s %v %v", kind, a.Audio[0]["language"],
				lines(a.Subtitles, "language", "kind", "format", "from")))
		}
	}
	return out
}

// A subtitle file that came with an original is one of its own, and an admin's
// language of a track does not count it.
func TestK_C43_ASubtitleFileThatCameWithTheOriginal(t *testing.T) {
	f := newStoragesAPI(t, false)
	root := filmWith(t, f, f.media, false, 1, 0)
	doc := original(1, 0)
	doc["sidecars"] = []any{j{"file": "subtitle-1.de.srt", "kind": "subtitle", "format": "srt", "language": "de",
		"hearingImpaired": true}}
	record(t, root+"/"+aSource+"/source.json", doc)
	storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_playbackassets WHERE id = 'a2'`)
	storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_subtitleassets`)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemtracklanguages (item_id, kind, ordinal, language, modifiedby)
		VALUES ('m1', 'subtitle', 0, 'fra', 'admin'), ('m1', 'subtitle', 1, 'ita', 'admin')`)
	want := "[primary eng [fra sdh PGS file de sdh SRT file]]"
	if got := fmt.Sprint(f.saidOfOriginals(t)); got != want {
		t.Errorf("got %s\nwant %s", got, want)
	}
}

// An admin's language of a track is of one original, the one the title has, and
// only one that says who set it, set since that original was recorded.
func TestK_C43_AnAdminsLanguageIsOfTheTitlesOriginalAlone(t *testing.T) {
	f := newStoragesAPI(t, false)
	// a deleted original, and the present one the title plays
	root := filmWith(t, f, f.media, true, 1, 0)
	newer := aFilmFolder + "/sources/b2f61c80-4a17-4d93-9e0b-6c1a7f35d8e2"
	record(t, root+"/"+newer+"/source.json", original(1, 0))
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, sizebytes, state, recorddir)
		VALUES ('s2', 'm1', 'original.mkv', 9, 'present', $1)`, root+"/"+newer)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary, kind, sourceid)
		VALUES ('a3', 'm1', $1, true, 'primary', 's2')`, root+"/"+anOriginal)
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemversions SET sourceids = '{s1}'`)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemtracklanguages (item_id, kind, ordinal, language, modifiedby)
		VALUES ('m1', 'audio', 0, 'jpn', 'admin')`)
	said := func(what string, want ...string) {
		t.Helper()
		got := f.saidOfOriginals(t)
		slices.Sort(got)
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%s: got %q\nwant %q", what, got, want)
		}
	}
	deleted, played := "original eng [eng sdh PGS file]", "primary jpn [eng sdh PGS file]"
	said("set for the original the title has", deleted, played)
	plain := "primary eng [eng sdh PGS file]"
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemtracklanguages SET modifiedby = ' '`)
	said("set by nobody", deleted, plain)
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemtracklanguages
		SET modifiedby = 'admin', modifiedat = now() - interval '30 days'`)
	said("set before the original was recorded", deleted, plain)
}

// Where the title has no original any more, an admin's language is of the
// deleted one its playing package was made from.
func TestK_C43_AnAdminsLanguageOfADeletedOriginal(t *testing.T) {
	f := newStoragesAPI(t, false)
	root := filmWith(t, f, f.media, true, 1, 0)
	older := aFilmFolder + "/sources/b2f61c80-4a17-4d93-9e0b-6c1a7f35d8e2"
	record(t, root+"/"+older+"/source.json", original(1, 0))
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, sizebytes, state, recorddir)
		VALUES ('s0', 'm1', 'original.mkv', 9, 'deleted', $1)`, root+"/"+older)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary, kind, sourceid)
		VALUES ('a0', 'm1', $1, false, 'original', 's0')`, root+"/"+older)
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemversions SET sourceids = '{s1}'`)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemtracklanguages (item_id, kind, ordinal, language, modifiedby)
		VALUES ('m1', 'audio', 0, 'jpn', 'admin')`)
	got := f.saidOfOriginals(t)
	slices.Sort(got)
	want := []string{"original eng [eng sdh PGS file]", "original jpn [eng sdh PGS file]"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("got %q\nwant %q", got, want)
	}
}

// Subtitles added for the hard of hearing and forced ones are said so, and one
// of an unknown language is Unknown.
func TestK_C43_TheKindsAndLanguageOfAddedSubtitles(t *testing.T) {
	f := newStoragesAPI(t, false)
	root := filmWith(t, f, f.media, false, 1, 0)
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_subtitleassets SET lang = 'und' WHERE id = 't1'`)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_subtitleassets (id, item_id, path, format, lang, origin, issdh,
			isforced, versionid)
		VALUES ('t3', 'm1', $1, 'webvtt', 'de', 'provider', true, false, 'v1'),
		       ('t4', 'm1', $2, 'webvtt', 'es', 'provider', false, true, 'v1')`,
		root+"/"+aVersion+"/subs/attached-3.de.sdh.vtt", root+"/"+aVersion+"/subs/attached-4.es.forced.vtt")
	got := []string{}
	for _, x := range f.answered(t, `{ item(id: "m1") { fileTracks { file track language said note } } }`).Item.FileTracks {
		if x.File == "packaged" && x.Track == "subtitle" {
			language := "-"
			if x.Language != nil {
				language = *x.Language
			}
			note := "-"
			if x.Note != nil {
				note = *x.Note
			}
			got = append(got, language+" | "+note)
		}
	}
	slices.Sort(got)
	want := []string{"German | CC, added", "Spanish | foreign-language parts, added", "Unknown | added"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("got %q\nwant %q", got, want)
	}
}

// A package the catalog has no version of says nothing of a check.
func TestK_C43_CheckedOfAPackageWithoutAVersion(t *testing.T) {
	f := newStoragesAPI(t, false)
	root := filmWith(t, f, f.media, false, 1, 0)
	checked := func() string {
		if got := f.answered(t, contents).Item.Assets[1].Checked; got != nil {
			return *got
		}
		return "null"
	}
	// it names no version, and lies in the current one's folder
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_playbackassets SET versionid = NULL`)
	if got := checked(); got != "29 Oct 2026 · every file" {
		t.Errorf("in the current version's folder: %s", got)
	}
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_playbackassets SET path = $1 WHERE id = 'a2'`,
		root+"/legacy/package.json")
	if got := checked(); got != "null" {
		t.Errorf("beside the current version: %s", got)
	}
	storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_itemversions`)
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_playbackassets SET path = $1 WHERE id = 'a2'`, root+"/"+aPackage)
	if got := checked(); got != "null" {
		t.Errorf("without a version: %s", got)
	}
}

// A catalog without the library's tables knows no record of an original and no
// check, and still says what a package holds.
func TestK_C43_ACatalogWithoutTheLibrarysTables(t *testing.T) {
	f := newStoragesAPI(t, false)
	filmWith(t, f, f.media, false, 1, 0)
	storetest.Exec(t, f.st, `DROP TABLE com_nalet_katalog_itemsources CASCADE`)
	storetest.Exec(t, f.st, `DROP TABLE com_nalet_katalog_itemversions CASCADE`)
	got := f.answered(t, contents).Item.Assets
	if len(got) != 2 || got[0].Audio != nil || len(got[1].Audio) != 2 || got[1].Checked != nil {
		t.Errorf("%+v", got)
	}
}

// loggedWhile is what is logged while does runs.
func loggedWhile(does func()) string {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	does()
	return logged.String()
}

func TestK_C43_ARecordThatCantBeReadIsLogged(t *testing.T) {
	f := newStoragesAPI(t, false)
	root := filmWith(t, f, f.media, false, 1, 0)
	const said = "the record of a file of title m1 can't be read"
	if err := os.Remove(root + "/" + aSource + "/source.json"); err != nil {
		t.Fatal(err)
	}
	// one that is not there is no news
	if got := loggedWhile(func() { f.answered(t, contents) }); strings.Contains(got, said) {
		t.Errorf("of a record that is not there: %s", got)
	}
	if err := os.WriteFile(root+"/"+aPackage, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := loggedWhile(func() { f.answered(t, contents) }); !strings.Contains(got, said) {
		t.Errorf("of a record that is no record: %q", got)
	}
}

// A title waits for its records together, and shows the one that came.
func TestK_C43_ATitleWaitsOnceForItsRecords(t *testing.T) {
	was := filecontents.Limit
	filecontents.Limit = time.Second
	defer func() { filecontents.Limit = was }()
	f := newStoragesAPI(t, false)
	filmWith(t, f, f.media, false, 1, 0)
	// three originals whose records hang, on no storage of the catalog's
	var pipes []string
	for i := range 3 {
		dir := t.TempDir()
		pipes = append(pipes, dir+"/source.json")
		if err := syscall.Mkfifo(pipes[i], 0o644); err != nil {
			t.Fatal(err)
		}
		id := fmt.Sprintf("h%d", i)
		storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, sizebytes, state, recorddir)
			VALUES ($1, 'm1', 'original.mkv', 9, 'deleted', $2)`, id, dir)
		storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary, kind, sourceid)
			VALUES ($1, 'm1', $2, false, 'original', $1)`, id, dir)
	}
	// the hanging ones are listed before the others: reading one after another
	// would wait for them first
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_playbackassets SET isprimary = id LIKE 'h%' WHERE item_id = 'm1'`)
	defer func() {
		for _, p := range pipes {
			if w, err := os.OpenFile(p, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
				_ = w.Close()
			}
		}
	}()
	for _, query := range []string{`{ item(id: "m1") { fileTracks { file track said } } }`,
		`{ item(id: "m1") { assets { kind audio { codec } } } }`} {
		start := time.Now()
		got := f.as(as(admin), query, nil)
		if took := time.Since(start); took > 2*filecontents.Limit {
			t.Errorf("%s took %v", query, took)
		}
		if !strings.Contains(got, "AAC") {
			t.Errorf("%s: the record that came is not shown: %s", query, got)
		}
	}
}

func TestK_C43_CheckedInTheWordsOfTheTabFiles(t *testing.T) {
	f := newStoragesAPI(t, false)
	filmWith(t, f, f.media, false, 1, 0)
	for _, tc := range []struct{ set, want string }{
		{`verifiedat = NULL, verifiedlevel = NULL`, "not verified yet"},
		{`verifiedat = '2026-11-12T23:30:00Z', verifiedlevel = 'chain'`, "12 Nov 2026 · the records only"},
		{`verifiedlevel = NULL`, "12 Nov 2026"},
	} {
		storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemversions SET `+tc.set+` WHERE id = 'v1'`)
		if got := f.answered(t, contents).Item.Assets[1].Checked; got == nil || *got != tc.want {
			t.Errorf("%s: checked %v, want %q", tc.set, got, tc.want)
		}
	}
}
