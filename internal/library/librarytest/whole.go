package librarytest

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Whole is a title whose original the contract's deletion check lets go, as
// the record logic writes its records (testdata/contract/whole-title.json):
// 1000 s of H.264, a stereo sound and a subtitle; the package that carries
// them; and the read of the original, its scan of every packet in it. A test
// changes a value, and says what is kept for it.
type Whole struct {
	Source, Probe, Package, Version, Read map[string]any
	SourceID, VersionID, ItemDir          string `json:"-"`
}

// WholeSource, WholeVersion and WholePackage are the ids of a whole title
// that is given none.
const (
	WholeSource  = "5b0e4f0e-8d0b-5a53-9a4e-7f3f0d3a1c11"
	WholeVersion = "9a2e3f4a-5b6c-4d7e-8f9a-0b1c2d3e4f5a"
	WholePackage = "0b5a4a55-0a8e-5c55-8f0e-3f6f2f1f7a11"
)

// WholeOf are the records of the whole title of the file of size, qh1 and
// sha256 (0 and "": those the contract's tests name), under the id sourceID.
func WholeOf(t testing.TB, sourceID string, size int64, qh1, sha256 string) *Whole {
	t.Helper()
	const records = "testdata/contract/whole-title.json"
	b, err := os.ReadFile(records)
	if err != nil { // a test of another package beside the library's
		b, err = os.ReadFile("../library/" + records)
	}
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	if size > 0 {
		text = strings.NewReplacer("4294967296", fmt.Sprint(size), "sha256:"+strings.Repeat("5a", 32), qh1,
			"sha256:"+strings.Repeat("5c", 32), sha256).Replace(text)
	}
	text = strings.ReplaceAll(text, WholeSource, sourceID)
	w := &Whole{SourceID: sourceID, VersionID: WholeVersion}
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	if err := dec.Decode(w); err != nil {
		t.Fatal(err)
	}
	// each window counts the frames that repeat a field too, as every read the
	// catalog takes does: the contract asks only for the interlaced ones
	film, _ := w.Source["streams"].([]any)[0].(map[string]any)
	for _, windows := range []any{film["captionWindows"], w.Read["captionWindows"]} {
		for _, x := range windows.([]any) {
			x.(map[string]any)["repeatFrames"] = json.Number("0")
		}
	}
	return w
}

// box is a box of an MP4.
func box(kind, body string) string {
	b := binary.BigEndian.AppendUint32(nil, uint32(8+len(body)))
	return string(b) + kind + body
}

// files are the files of the package pkg of a whole title, its renditions'
// folders of as many segments as they say.
func (w *Whole) files(pkg map[string]any) map[string]string {
	files := map[string]string{"subs/0.vtt": "WEBVTT\n"}
	renditions, _ := pkg["renditions"].(map[string]any)
	for _, kind := range []string{"video", "audio", "audioSurround"} {
		list, _ := renditions[kind].([]any)
		for _, x := range list {
			r, _ := x.(map[string]any)
			dir, _ := r["dir"].(string)
			if dir == "" {
				continue
			}
			var many int
			_, _ = fmt.Sscan(fmt.Sprint(r["segments"]), &many)
			var play strings.Builder
			play.WriteString("#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-TARGETDURATION:6\n#EXT-X-PLAYLIST-TYPE:VOD\n#EXT-X-MAP:URI=\"init.mp4\"\n")
			files[dir+"/init.mp4"] = box("ftyp", "isom") + box("moov", dir)
			for i := 1; i <= many; i++ {
				name := fmt.Sprintf("seg-%05d.m4s", i)
				play.WriteString("#EXTINF:6.000,\n" + name + "\n")
				files[dir+"/"+name] = box("moof", "m") + box("mdat", fmt.Sprintf("%s %d", dir, i))
			}
			play.WriteString("#EXT-X-ENDLIST\n")
			files[dir+"/playlist.m3u8"] = play.String()
		}
	}
	return files
}

// Write writes the title into the item folder itemDir, its package's id
// packageID, copies the sidecars the source's folder keeps; its probe's
// sha256 as the record names it, but where a test gave another
// ("sha256:other…"). What its two folders held goes.
func (w *Whole) Write(t testing.TB, itemDir, packageID string, copies map[string]string) {
	t.Helper()
	w.ItemDir = itemDir
	probe := string(JSON(t, w.Probe))
	if p, ok := w.Source["probe"].(map[string]any); ok && !strings.HasPrefix(fmt.Sprint(p["sha256"]), "sha256:other") {
		p["sha256"] = "sha256:" + sum([]byte(probe))
	}
	files := map[string]string{"ffprobe.json": probe}
	for name, content := range copies {
		files[name] = content
	}
	dir := filepath.Join(itemDir, "sources", w.SourceID)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	WriteSource(t, dir, w.Source, files)
	p := map[string]any{}
	for k, v := range w.Package {
		p[k] = v
	}
	for _, k := range []string{"sizeBytes", "checksums", "packageId"} {
		delete(p, k)
	}
	dir = filepath.Join(itemDir, "versions", w.VersionID)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	WriteVersion(t, dir, Version{VersionID: w.VersionID, PackageID: packageID, CreatedAt: "2026-10-06T10:00:00Z",
		Files: w.files(p), Package: p, Version: w.Version})
}
