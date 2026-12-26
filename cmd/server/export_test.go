package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/auth/authtest"
	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/export"
	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// L.C17, a title as one file, through the service as run wires it, with a real
// ffmpeg joining small packages generated here.

// mediaTools needs ffmpeg and ffprobe: skipped without them, but in CI.
func mediaTools(t *testing.T) {
	t.Helper()
	for _, name := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(name); err != nil {
			if os.Getenv("CI") != "" {
				t.Fatalf("no %s on the PATH", name)
			}
			t.Skipf("no %s on the PATH", name)
		}
	}
}

func ffmpeg(t testing.TB, args ...string) {
	t.Helper()
	if out, err := exec.Command("ffmpeg", append([]string{"-v", "error", "-nostdin", "-y"}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg %v: %v\n%s", args, err, out)
	}
}

// rendition writes an HLS rendition of fragmented MP4 as the packager lays one
// out, encoded from the arguments input.
func rendition(t testing.TB, dir string, input ...string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o775); err != nil {
		t.Fatal(err)
	}
	ffmpeg(t, append(input, "-strict", "unofficial", "-f", "hls", "-hls_time", "2", "-hls_playlist_type", "vod",
		"-hls_segment_type", "fmp4", "-hls_fmp4_init_filename", "init.mp4",
		"-hls_segment_filename", filepath.Join(dir, "seg-%05d.m4s"), filepath.Join(dir, "playlist.m3u8"))...)
}

// hdr10 writes the HDR10 static metadata boxes into the init section of a
// picture's rendition, as the packager does: in its sample entry.
func hdr10(t testing.TB, init string) {
	t.Helper()
	b, err := os.ReadFile(init)
	if err != nil {
		t.Fatal(err)
	}
	box := func(kind string, values ...any) []byte {
		var body bytes.Buffer
		for _, v := range values {
			if err := binary.Write(&body, binary.BigEndian, v); err != nil {
				t.Fatal(err)
			}
		}
		out := binary.BigEndian.AppendUint32(nil, uint32(8+body.Len()))
		return append(append(out, kind...), body.Bytes()...)
	}
	extra := box("mdcv", [8]uint16{13250, 34500, 7500, 3000, 34000, 16000, 15635, 16450}, uint32(10000000), uint32(1))
	extra = append(extra, box("clli", uint16(1000), uint16(400))...)
	// every box on the way to the sample entry grows by what is added
	var grow func(from, to int, path []string) bool
	grow = func(from, to int, path []string) bool {
		for at := from; at+8 <= to; {
			size := int(binary.BigEndian.Uint32(b[at:]))
			if string(b[at+4:at+8]) == path[0] {
				switch {
				case len(path) == 1:
					b = slices.Insert(b, at+size, extra...)
				case path[0] == "stsd":
					if !grow(at+16, at+size, path[1:]) {
						return false
					}
				default:
					if !grow(at+8, at+size, path[1:]) {
						return false
					}
				}
				binary.BigEndian.PutUint32(b[at:], uint32(size+len(extra)))
				return true
			}
			at += size
		}
		return false
	}
	if !grow(0, len(b), []string{"moov", "trak", "mdia", "minf", "stbl", "stsd", "hvc1"}) {
		t.Fatal("the init section has no hvc1 sample entry")
	}
	if err := os.WriteFile(init, b, 0o664); err != nil {
		t.Fatal(err)
	}
}

// sup is a PGS subtitle: a white bar shown from 1 s to 3 s.
func sup() []byte {
	var out []byte
	segment := func(at uint32, kind byte, data ...byte) {
		out = append(out, 'P', 'G')
		out = binary.BigEndian.AppendUint32(out, at*90000)
		out = binary.BigEndian.AppendUint32(out, 0)
		out = append(out, kind)
		out = binary.BigEndian.AppendUint16(out, uint16(len(data)))
		out = append(out, data...)
	}
	window := []byte{1, 0, 0, 10, 0, 100, 0, 16, 0, 2} // one window, 16 × 2
	segment(1, 0x16, 0x01, 0x40, 0x00, 0x88, 0x10, 0, 0, 0x80, 0, 0, 1, 0, 0, 0, 0, 0, 10, 0, 100)
	segment(1, 0x17, window...)
	segment(1, 0x14, 0, 0, 1, 235, 128, 128, 255)
	line := append(bytes.Repeat([]byte{1}, 16), 0, 0)
	rle := append(slices.Clone(line), line...)
	object := []byte{0, 0, 0, 0xC0, 0, 0, byte(len(rle) + 4), 0, 16, 0, 2}
	segment(1, 0x15, append(object, rle...)...)
	segment(1, 0x80)
	segment(3, 0x16, 0x01, 0x40, 0x00, 0x88, 0x10, 0, 1, 0x00, 0, 0, 0)
	segment(3, 0x17, window...)
	segment(3, 0x80)
	return out
}

const (
	vtt   = "WEBVTT\n\n00:00:05.000 --> 00:00:06.500\n<i>Hello</i>\n"
	added = "WEBVTT\n\n00:00:02.000 --> 00:00:03.000\nAdded later\n"
	ass   = "[Script Info]\nScriptType: v4.00+\n\n[V4+ Styles]\nFormat: Name, Fontname, Fontsize\n" +
		"Style: Default,Test Sans,20\n\n[Events]\nFormat: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text\n" +
		"Dialogue: 0,0:00:04.00,0:00:05.00,Default,,0,0,0,,{\\b1}Styled{\\b0}\n"
)

type exportBed struct {
	t           *testing.T
	st          *store.Store
	iss         *authtest.Issuer
	url         string
	svc         *service
	server      *http.Server
	dir         string
	admin       string
	entries     chan export.Entry
	packageSeed string // a package generated once, copied for each title
}

// newExportBed serves the service as run wires it over a catalog of its own.
func newExportBed(t *testing.T) *exportBed {
	t.Helper()
	b := &exportBed{t: t, st: storetest.Open(t), iss: authtest.NewIssuer(t), dir: t.TempDir(), entries: make(chan export.Entry, 100)}
	for k, v := range map[string]string{
		"OIDC_ISSUER": b.iss.URL, "AUTH_DISABLED": "false", "STREAM_SIGNING_KEY": base64.StdEncoding.EncodeToString(streamKey),
		"SCANNER_NFS_ROOT": b.dir + "/media", "PACKAGES_ROOT": b.dir + "/packages", "LIBRARY_ROOT": b.dir + "/library",
		"EXTRAS_ROOT": b.dir + "/extras", "KAFKA_BROKERS": "", "CATALOG_EVENTS_ENABLED": "false",
	} {
		t.Setenv(k, v)
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	b.svc, err = wire(ctx, cfg, b.st)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.svc.close)
	b.svc.exports.Log = func(e export.Entry) { b.entries <- e }
	srv := httptest.NewUnstartedServer(b.svc.handler)
	srv.Config = newServer("", b.svc.handler)
	srv.Start()
	t.Cleanup(srv.Close)
	b.url, b.server, b.admin = srv.URL, srv.Config, b.iss.Admin(t)
	return b
}

func (b *exportBed) item(id, kind, title, parent string, year, season, episode int) {
	b.t.Helper()
	storetest.AddItem(b.t, b.st, id, kind, title, parent)
	null := func(n int) any {
		if n == 0 {
			return nil
		}
		return n
	}
	storetest.Exec(b.t, b.st, `UPDATE com_nalet_katalog_items SET year = $2, seasonnumber = $3, episodenumber = $4
		WHERE id = $1`, id, null(year), null(season), null(episode))
}

func (b *exportBed) write(path string, content []byte) {
	b.t.Helper()
	librarytest.Write(b.t, path, content)
}

// packaged gives the item id a package in the package store: a picture of 10 s
// in HEVC with HDR10, two stereo tracks and a 5.1 companion, a subtitle of
// every kind, and a font; extra is the size of a second font, to make the file
// large. It answers its folder.
func (b *exportBed) packaged(id string, extra int) string {
	t := b.t
	t.Helper()
	root := filepath.Join(b.dir, "packages", "movies", id[:2], id)
	if b.packageSeed == "" {
		seed := filepath.Join(b.dir, "seed")
		rendition(t, filepath.Join(seed, "hls", "v0"), "-f", "lavfi", "-i", "testsrc2=size=320x136:rate=24:duration=10",
			"-c:v", "libx265", "-x265-params", "keyint=48:min-keyint=48:log-level=error:colorprim=bt2020:transfer=smpte2084:colormatrix=bt2020nc",
			"-pix_fmt", "yuv420p10le", "-tag:v", "hvc1")
		hdr10(t, filepath.Join(seed, "hls", "v0", "init.mp4"))
		for dir, a := range map[string][]string{
			"a0": {"sine=frequency=440:duration=10", "aac", "2"},
			"a1": {"sine=frequency=660:duration=10", "aac", "2"},
			"a2": {"sine=frequency=330:duration=10", "eac3", "6"},
		} {
			rendition(t, filepath.Join(seed, "hls", dir), "-f", "lavfi", "-i", a[0], "-c:a", a[1], "-ac", a[2])
		}
		subs := filepath.Join(seed, "subs")
		for name, content := range map[string]string{"0.vtt": vtt, "1.vtt": "WEBVTT\n\n00:00:04.000 --> 00:00:05.000\nStyled\n",
			"1.ass": ass, "4.vtt": "", "5.dvb": "a DVB subtitle"} {
			b.write(filepath.Join(subs, name), []byte(content))
		}
		b.write(filepath.Join(subs, "2.sup"), sup())
		ffmpeg(t, "-f", "sup", "-i", filepath.Join(subs, "2.sup"), "-c:s", "dvdsub", "-f", "vob", filepath.Join(subs, "3.sub"))
		b.write(filepath.Join(subs, "3.idx"), []byte("# VobSub index file, v7 (do not modify this line!)\nsize: 320x136\n"+
			"palette: "+strings.Repeat("000000, ffffff, ", 7)+"000000, ffffff\nid: fr, index: 0\ntimestamp: 00:00:01:000, filepos: 000000000\n"))
		b.write(filepath.Join(subs, "fonts", "0.ttf"), []byte("\x00\x01\x00\x00 a font"))
		b.packageSeed = seed
	}
	if err := os.CopyFS(root, os.DirFS(b.packageSeed)); err != nil {
		t.Fatal(err)
	}
	record := map[string]any{
		"durationMs": 10000,
		"renditions": map[string]any{
			"video": []any{map[string]any{"id": "v0", "dir": "hls/v0", "codec": "hvc1.2.4.L60.90", "width": 320, "height": 136,
				"videoRange": "PQ"}},
			"audio": []any{
				map[string]any{"id": "a0", "dir": "hls/a0", "language": "eng", "name": "English", "default": true, "visible": true},
				map[string]any{"id": "a1", "dir": "hls/a1", "language": "de", "name": "German · Commentary", "commentary": true,
					"visible": false},
			},
			"audioSurround": []any{map[string]any{"id": "a2", "dir": "hls/a2", "language": "eng", "name": "English 5.1"}},
		},
		"subtitles": []any{
			map[string]any{"id": "sub0", "path": "subs/0.vtt", "format": "webvtt", "language": "eng", "name": "English (forced)", "forced": true},
			map[string]any{"id": "sub1", "path": "subs/1.vtt", "format": "webvtt", "language": "eng", "name": "English · SDH",
				"hearingImpaired": true, "styled": map[string]any{"path": "subs/1.ass", "format": "ass"}},
			map[string]any{"id": "sub2", "path": "subs/2.sup", "format": "pgs", "language": "ger", "name": "German"},
			map[string]any{"id": "sub3", "path": "subs/3.idx", "format": "vobsub", "language": "fre", "name": "French"},
			map[string]any{"id": "sub4", "path": "subs/4.vtt", "format": "webvtt", "language": "ita", "name": "Italian"},
			map[string]any{"id": "sub5", "path": "subs/5.dvb", "format": "dvb", "language": "spa", "name": "Spanish"},
		},
		"fonts": []any{map[string]any{"path": "subs/fonts/0.ttf", "format": "ttf"}},
	}
	if extra > 0 {
		b.write(filepath.Join(root, "subs", "fonts", "1.otf"), bytes.Repeat([]byte("font"), extra/4))
		record["fonts"] = append(record["fonts"].([]any), map[string]any{"path": "subs/fonts/1.otf", "format": "otf"})
	}
	manifest, _ := json.Marshal(record)
	b.write(filepath.Join(root, "manifest.json"), manifest)
	storetest.Exec(t, b.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, kind, isprimary)
		VALUES (gen_random_uuid()::varchar, $1, $2, 'packaged', false)`, id, filepath.Join(root, "manifest.json"))
	return root
}

func (b *exportBed) call(method, path, token, body string, header ...string) *http.Response {
	b.t.Helper()
	req, err := http.NewRequest(method, b.url+path, strings.NewReader(body))
	if err != nil {
		b.t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	b.t.Cleanup(func() { resp.Body.Close() })
	return resp
}

// get downloads path and answers the response and its whole body.
func (b *exportBed) get(path, token string, header ...string) (*http.Response, []byte) {
	b.t.Helper()
	resp := b.call(http.MethodGet, path, token, "", header...)
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		b.t.Fatalf("%s: the answer broke off after %d bytes: %v", path, len(body), err)
	}
	return resp, body
}

// refused wants path refused with status and code.
func (b *exportBed) refused(path, token string, status int, code string) string {
	b.t.Helper()
	resp, body := b.get(path, token)
	var said struct{ Error, Code string }
	_ = json.Unmarshal(body, &said)
	if resp.StatusCode != status || said.Code != code {
		b.t.Errorf("%s: %d %s, want %d %s", path, resp.StatusCode, body, status, code)
	}
	return said.Error
}

func (b *exportBed) graphql(query string) (data map[string]any, code string) {
	b.t.Helper()
	q, _ := json.Marshal(map[string]string{"query": query})
	resp := b.call(http.MethodPost, "/api/manage/query", b.admin, string(q))
	var out struct {
		Data   map[string]any
		Errors []struct {
			Message    string
			Extensions struct{ Code string }
		}
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		b.t.Fatal(err)
	}
	if len(out.Errors) > 0 {
		if out.Errors[0].Extensions.Code == "" {
			b.t.Fatalf("%s: %s", query, out.Errors[0].Message)
		}
		return out.Data, out.Errors[0].Extensions.Code
	}
	return out.Data, ""
}

func (b *exportBed) entry() export.Entry {
	b.t.Helper()
	select {
	case e := <-b.entries:
		return e
	case <-time.After(30 * time.Second):
		b.t.Fatal("no export was logged")
		return export.Entry{}
	}
}

type probed struct {
	Streams []struct {
		CodecName   string `json:"codec_name"`
		Channels    int
		Tags        map[string]string
		Disposition map[string]int
		SideData    []map[string]any `json:"side_data_list"`
	}
	Chapters []struct {
		Start string `json:"start_time"`
		Tags  map[string]string
	}
	Format struct {
		Duration string
		Tags     map[string]string
	}
}

func probe(t *testing.T, path string) probed {
	t.Helper()
	out, err := exec.Command("ffprobe", "-v", "error", "-show_streams", "-show_chapters", "-show_format", "-of", "json", path).Output()
	if err != nil {
		t.Fatalf("ffprobe: %v", err)
	}
	var p probed
	if err := json.Unmarshal(out, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

// packets are the hashes and times of the packets of the stream of path.
func packets(t *testing.T, path, stream string) (hashes []string, times []float64) {
	t.Helper()
	out, err := exec.Command("ffprobe", "-v", "error", "-select_streams", stream, "-show_packets", "-show_data_hash", "md5",
		"-show_entries", "packet=pts_time,data_hash", "-of", "json", path).Output()
	if err != nil {
		t.Fatalf("ffprobe: %v", err)
	}
	var p struct {
		Packets []struct {
			Pts  string `json:"pts_time"`
			Hash string `json:"data_hash"`
		}
	}
	if err := json.Unmarshal(out, &p); err != nil {
		t.Fatal(err)
	}
	for _, x := range p.Packets {
		var at float64
		fmt.Sscan(x.Pts, &at)
		hashes, times = append(hashes, x.Hash), append(times, at)
	}
	return hashes, times
}

// whole is the rendition in dir as one file: its init section and segments.
func whole(t *testing.T, dir string) string {
	t.Helper()
	segments, _ := filepath.Glob(filepath.Join(dir, "seg-*.m4s"))
	slices.Sort(segments)
	var out []byte
	for _, f := range append([]string{filepath.Join(dir, "init.mp4")}, segments...) {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, b...)
	}
	path := filepath.Join(t.TempDir(), "rendition.mp4")
	if err := os.WriteFile(path, out, 0o664); err != nil {
		t.Fatal(err)
	}
	return path
}

const (
	bunny   = "17000000-0000-4000-8000-000000000001"
	show    = "17000000-0000-4000-8000-000000000002"
	first17 = "17000000-0000-4000-8000-000000000003"
	second  = "17000000-0000-4000-8000-000000000004"
	other   = "17000000-0000-4000-8000-000000000005"
	bare    = "17000000-0000-4000-8000-000000000006"
)

// L.C17: a movie is joined from its package into a Matroska file as it is
// sent, nothing encoded again, holding its picture with the HDR10 metadata,
// every audio track, every subtitle and those attached since, its chapters,
// its cover, fonts and title.
func TestL_C17_AMovieIsJoinedFromItsPackage(t *testing.T) {
	mediaTools(t)
	b := newExportBed(t)
	b.item(bunny, "movie", "Big Buck Bunny", "", 2008, 0, 0)
	root := b.packaged(bunny, 0)

	// attached since the package was made, to the version that plays
	version := "17000000-0000-4000-8000-0000000000aa"
	path := filepath.Join(b.dir, "attached.vtt")
	b.write(path, []byte(added))
	storetest.Exec(t, b.st, `INSERT INTO com_nalet_katalog_itemversions (id, item_id, state) VALUES ($1, $2, 'complete')`, version, bunny)
	storetest.Exec(t, b.st, `INSERT INTO com_nalet_katalog_subtitleassets (id, item_id, path, format, lang, label, isdefault, origin, issdh, versionid, attachedat)
		VALUES (gen_random_uuid()::varchar, $1, $2, 'webvtt', 'de-CH', 'German (transcribed)', false, 'transcribed', false, $3, now())`,
		bunny, path, version)
	for i, title := range []string{"Opening; #1", "The end"} {
		storetest.Exec(t, b.st, `INSERT INTO com_nalet_katalog_itemchapters (id, item_id, startms, endms, title, ordinal)
			VALUES (gen_random_uuid()::varchar, $1, $2, $3, $4, $5)`, bunny, i*5000, i*5000+5000, title, i)
	}
	var poster bytes.Buffer
	if err := png.Encode(&poster, image.NewRGBA(image.Rect(0, 0, 4, 6))); err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, b.st, `INSERT INTO com_nalet_katalog_itemartworkdata (id, item_id, kind, contenttype, bytes)
		VALUES (gen_random_uuid()::varchar, $1, 'poster', 'image/png', $2)`, bunny, poster.Bytes())

	data, code := b.graphql(`{ exportOptions(itemId: "` + bunny + `") { itemId name lacks
		package { available code sizeBytes picture audioTracks subtitles chapters cover }
		original { available code reason } } }`)
	got, _ := json.Marshal(data)
	for _, want := range []string{`"itemId":"` + bunny + `"`, `"name":"Big Buck Bunny (2008)"`, `"lacks":null`,
		`"picture":"320 × 136 HEVC HDR10"`, `"audioTracks":3`, `"subtitles":5`, `"chapters":2`, `"cover":true`,
		`"code":"EXPORT_NO_ORIGINAL"`, `"reason":"This title's original is no longer kept. Take the file made from its package."`} {
		if code != "" || !strings.Contains(string(got), want) {
			t.Errorf("exportOptions lacks %s: %s %s", want, code, got)
		}
	}

	resp, body := b.get("/api/manage/export/"+bunny, b.admin)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	for header, want := range map[string]string{"Content-Type": "video/x-matroska", "Cache-Control": "no-store",
		"Content-Disposition": `attachment; filename="Big Buck Bunny (2008).mkv"`, "Content-Length": "", "Accept-Ranges": ""} {
		if got := resp.Header.Get(header); got != want {
			t.Errorf("%s: %q, want %q", header, got, want)
		}
	}
	if e := b.entry(); e.Actor == "" || e.ItemID != bunny || e.Source != export.FromPackage || e.Bytes != int64(len(body)) ||
		e.End != "ended whole" {
		t.Errorf("logged %+v of %d bytes", e, len(body))
	}
	file := filepath.Join(b.dir, "out.mkv")
	b.write(file, body)
	p := probe(t, file)

	var streams []string
	for _, s := range p.Streams {
		var flags []string
		for _, f := range []string{"default", "forced", "hearing_impaired", "comment"} {
			if s.Disposition[f] == 1 {
				flags = append(flags, f)
			}
		}
		name := s.Tags["title"]
		if name == "" {
			name = s.Tags["filename"]
		}
		streams = append(streams, strings.TrimSpace(strings.Join([]string{s.CodecName, s.Tags["language"], name, strings.Join(flags, "+")}, "|")))
	}
	want := []string{
		"hevc|||default", "aac|eng|English|default", "aac|deu|German · Commentary|comment", "eac3|eng|English 5.1|",
		"subrip|eng|English (forced)|forced", "ass|eng|English · SDH|hearing_impaired", "hdmv_pgs_subtitle|ger|German|",
		"dvd_subtitle|fre|French|", "subrip|deu|German (transcribed)|",
		"ttf||0.ttf|", "png||cover.png|",
	}
	if !slices.Equal(streams, want) {
		t.Errorf("the streams:\n%q\nwant\n%q", streams, want)
	}
	if len(p.Streams) > 3 && p.Streams[3].Channels != 6 {
		t.Errorf("the companion has %d channels", p.Streams[3].Channels)
	}
	side, _ := json.Marshal(p.Streams[0].SideData)
	for _, want := range []string{"Mastering display metadata", "Content light level metadata", `"max_content":1000`} {
		if !strings.Contains(string(side), want) {
			t.Errorf("the picture's metadata lacks %s: %s", want, side)
		}
	}
	if p.Format.Tags["title"] != "Big Buck Bunny (2008)" {
		t.Errorf("the file's title: %q", p.Format.Tags["title"])
	}
	var seconds float64
	fmt.Sscan(p.Format.Duration, &seconds)
	if seconds < 10 || seconds > 10.6 {
		t.Errorf("the header says the file runs %q", p.Format.Duration)
	}
	var chapters []string
	for _, c := range p.Chapters {
		chapters = append(chapters, c.Start+" "+c.Tags["title"])
	}
	if !slices.Equal(chapters, []string{"0.000000 Opening; #1", "5.000000 The end"}) {
		t.Errorf("chapters: %q", chapters)
	}

	// copied: the same packets, at the same times to one another
	_, videoAt := packets(t, file, "v:0")
	for stream, dir := range map[string]string{"v:0": "v0", "a:0": "a0", "a:1": "a1", "a:2": "a2"} {
		source := whole(t, filepath.Join(root, "hls", dir))
		wantHashes, wantTimes := packets(t, source, stream[:1]+":0")
		hashes, times := packets(t, file, stream)
		if !slices.Equal(hashes, wantHashes) {
			t.Errorf("%s: %d packets, not the %d of %s as they are", stream, len(hashes), len(wantHashes), dir)
			continue
		}
		_, sourceVideo := packets(t, whole(t, filepath.Join(root, "hls", "v0")), "v:0")
		if apart := (times[0] - videoAt[0]) - (wantTimes[0] - sourceVideo[0]); math.Abs(apart) > 0.002 {
			t.Errorf("%s is %f s out of step with the picture", stream, apart)
		}
	}
	if _, at := packets(t, file, "s:0"); len(at) != 1 || math.Abs(at[0]-videoAt[0]-5+0.083) > 0.1 {
		t.Errorf("the forced subtitle's line is at %v, the picture from %v", at, videoAt[0])
	}
	// every other subtitle keeps its own times: the styled script, the two
	// picture subtitles and the one attached since
	_, lines := packets(t, file, "s:0")
	for stream, at := range map[string]float64{"s:1": 4, "s:2": 1, "s:3": 1, "s:4": 2} {
		if _, got := packets(t, file, stream); len(got) == 0 || math.Abs((got[0]-lines[0])-(at-5)) > 0.1 {
			t.Errorf("%s: its first line is at %v, want %v s before the forced one's %v", stream, got, 5-at, lines)
		}
	}
}

// L.C17: an episode is named by its show, its number and its title; a file of
// several episodes by their numbers, whichever is asked for; a name is one a
// file may have; a show is no one file.
func TestL_C17_WhatTheFileIsNamed(t *testing.T) {
	mediaTools(t)
	b := newExportBed(t)
	season := "17000000-0000-4000-8000-000000000010"
	b.item(show, "series", "Pioneer One", "", 0, 0, 0)
	b.item(season, "season", "Season 1", show, 0, 1, 0)
	b.item(first17, "episode", "Earthfall", season, 0, 1, 1)
	b.item(second, "episode", "The Man from Mars", season, 0, 1, 2)
	b.item(other, "episode", `Alone: in "the" Night?`+"\t/ 3", season, 0, 1, 3)
	b.item(bunny, "movie", "Big Buck Bunny", "", 0, 0, 0)

	name := func(id string) string {
		data, code := b.graphql(`{ exportOptions(itemId: "` + id + `") { itemId name } }`)
		if code != "" {
			return code
		}
		o := data["exportOptions"].(map[string]any)
		return o["itemId"].(string)[35:] + " " + o["name"].(string)
	}
	for id, want := range map[string]string{
		first17: "3 Pioneer One - S01E01 - Earthfall", other: "5 Pioneer One - S01E03 - Alone in the Night 3",
		bunny: "1 Big Buck Bunny", show: "EXPORT_NOT_ONE_FILE", season: "EXPORT_NOT_ONE_FILE",
		bare: "NOT_FOUND",
	} {
		if got := name(id); got != want {
			t.Errorf("%s: %q, want %q", id[35:], got, want)
		}
	}
	// the second episode is in the first one's file
	storetest.Exec(t, b.st, `UPDATE com_nalet_katalog_items SET coveredby = $1 WHERE id = $2`, first17, second)
	for _, id := range []string{first17, second} {
		if got, want := name(id), "3 Pioneer One - S01E01-E02"; got != want {
			t.Errorf("a file of two episodes: %q, want %q", got, want)
		}
	}
	b.packaged(first17, 0)
	resp, body := b.get("/api/manage/export/"+second, b.admin)
	if got := resp.Header.Get("Content-Disposition"); got != `attachment; filename="Pioneer One - S01E01-E02.mkv"` {
		t.Errorf("Content-Disposition: %q", got)
	}
	file := filepath.Join(b.dir, "episode.mkv")
	b.write(file, body)
	if got := probe(t, file).Format.Tags["title"]; got != "Pioneer One S01E01-E02" {
		t.Errorf("the file's title: %q", got)
	}
	if e := b.entry(); e.ItemID != first17 {
		t.Errorf("logged %+v", e)
	}
	for _, path := range []string{show, season} {
		if said := b.refused("/api/manage/export/"+path, b.admin, 400, "EXPORT_NOT_ONE_FILE"); said != "A show is not one file. Export its episodes one by one." {
			t.Errorf("said %q", said)
		}
	}
	b.refused("/api/manage/export/"+bare, b.admin, 404, "NOT_FOUND")
}

// L.C17: a link of requestExport starts one download, within 60 seconds, of its
// title and source alone, without a bearer; the route is admins'.
func TestL_C17_AnExportIsHadByATicket(t *testing.T) {
	mediaTools(t)
	b := newExportBed(t)
	b.item(bunny, "movie", "Big Buck Bunny", "", 2008, 0, 0)
	b.item(other, "movie", "Sintel", "", 2010, 0, 0)
	b.packaged(bunny, 0)
	b.packaged(other, 0)
	link := func() (string, time.Time) {
		data, code := b.graphql(`mutation { requestExport(itemId: "` + bunny + `") { url expiresAt } }`)
		if code != "" {
			t.Fatalf("requestExport: %s", code)
		}
		l := data["requestExport"].(map[string]any)
		ends, err := time.Parse(time.RFC3339, l["expiresAt"].(string))
		if err != nil {
			t.Fatal(err)
		}
		return l["url"].(string), ends
	}
	before := time.Now()
	url1, ends := link()
	if !strings.HasPrefix(url1, "/api/manage/export/"+bunny+"?") || ends.Before(before.Add(55*time.Second)) ||
		ends.After(time.Now().Add(61*time.Second)) {
		t.Errorf("the link %s ends %s", url1, ends)
	}
	resp, body := b.get(url1, "")
	if resp.StatusCode != http.StatusOK || len(body) == 0 {
		t.Fatalf("by the ticket: %d %s", resp.StatusCode, body)
	}
	if e := b.entry(); e.Actor == "" || e.Actor == "unknown" {
		t.Errorf("the log does not say who: %+v", e)
	}
	b.refused(url1, "", 401, "")

	url2, _ := link()
	b.refused(strings.Replace(url2, bunny, other, 1), "", 401, "")
	url3, _ := link()
	u, _ := url.Parse(url3)
	q := u.Query()
	q.Set("source", "original")
	b.refused(u.Path+"?"+q.Encode(), "", 401, "")

	url4, _ := link()
	b.svc.exports.Now = func() time.Time { return time.Now().Add(61 * time.Second) }
	b.refused(url4, "", 401, "")
	b.svc.exports.Now = time.Now

	for token, status := range map[string]int{"": 401, b.iss.Viewer(t): 403, b.iss.Addon(t): 403,
		b.iss.Service(t, "zaentrum-manager"): 403} {
		if resp, body := b.get("/api/manage/export/"+bunny, token); resp.StatusCode != status {
			t.Errorf("%d %s, want %d", resp.StatusCode, body, status)
		}
	}
}

// L.C17: the original is sent as it is, with byte ranges, under the export's
// name and its own extension, while it is kept.
func TestL_C17_TheOriginalIsSentWithByteRanges(t *testing.T) {
	b := newExportBed(t)
	b.item(bunny, "movie", "Big Buck Bunny", "", 2008, 0, 0)
	original := filepath.Join(b.dir, "media", "bbb.mp4")
	b.write(original, []byte("0123456789"))
	storetest.Exec(t, b.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, kind, isprimary)
		VALUES (gen_random_uuid()::varchar, $1, $2, 'primary', true)`, bunny, original)
	path := "/api/manage/export/" + bunny + "?source=original"

	resp, body := b.get(path, b.admin)
	if resp.StatusCode != 200 || string(body) != "0123456789" || resp.ContentLength != 10 ||
		resp.Header.Get("Content-Disposition") != `attachment; filename="Big Buck Bunny (2008).mp4"` {
		t.Errorf("%d %q %v", resp.StatusCode, body, resp.Header)
	}
	if e := b.entry(); e.Source != export.FromOriginal || e.Bytes != 10 || e.End != "ended whole" {
		t.Errorf("logged %+v", e)
	}
	resp, body = b.get(path, b.admin, "Range", "bytes=2-4")
	if resp.StatusCode != 206 || string(body) != "234" || resp.Header.Get("Content-Range") != "bytes 2-4/10" {
		t.Errorf("a range: %d %q %v", resp.StatusCode, body, resp.Header)
	}
	data, code := b.graphql(`mutation { requestExport(itemId: "` + bunny + `", source: ORIGINAL) { url } }`)
	if code != "" {
		t.Fatal(code)
	}
	if resp, body := b.get(data["requestExport"].(map[string]any)["url"].(string), ""); resp.StatusCode != 200 || string(body) != "0123456789" {
		t.Errorf("by a ticket: %d %q", resp.StatusCode, body)
	}

	if err := os.Remove(original); err != nil {
		t.Fatal(err)
	}
	if said := b.refused(path, b.admin, 409, "EXPORT_NO_ORIGINAL"); said != "This title's original is no longer kept. Take the file made from its package." {
		t.Errorf("said %q", said)
	}
	if _, code := b.graphql(`mutation { requestExport(itemId: "` + bunny + `", source: ORIGINAL) { url } }`); code != "EXPORT_NO_ORIGINAL" {
		t.Errorf("a link to an original that is gone: %s", code)
	}
}

// L.C17: a title without a package, or with one that is being made or is not
// whole, is refused before the first byte; L.C16: without the media tool an
// export from a package is refused, and an original is still had.
func TestL_C17_L_C16_WhatIsRefused(t *testing.T) {
	mediaTools(t)
	b := newExportBed(t)
	b.item(bunny, "movie", "Big Buck Bunny", "", 2008, 0, 0)
	b.item(bare, "movie", "Sintel", "", 2010, 0, 0)
	path := "/api/manage/export/"
	said := func(id string, status int, code, sentence string) {
		t.Helper()
		if got := b.refused(path+id, b.admin, status, code); got != sentence {
			t.Errorf("%s says %q", code, got)
		}
		if _, got := b.graphql(`mutation { requestExport(itemId: "` + id + `") { url } }`); got != code {
			t.Errorf("requestExport: %s, want %s", got, code)
		}
	}
	const incomplete = "This title's package is being made or is not whole. Try again once it is ready."
	said(bare, 409, "EXPORT_NO_PACKAGE", "This title has no package yet. Take its original instead.")
	storetest.Exec(t, b.st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status)
		VALUES (gen_random_uuid()::varchar, $1, 'packaging', 'running')`, bare)
	said(bare, 409, "EXPORT_PACKAGE_INCOMPLETE", incomplete)

	root := b.packaged(bunny, 0)
	t.Run("without the media tool", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		b.t = t
		said(bunny, 503, "EXPORT_UNAVAILABLE", "This installation's catalog can't join a package into a file.")
		data, _ := b.graphql(`{ exportOptions(itemId: "` + bunny + `") { package { available code } } }`)
		if got, _ := json.Marshal(data); !strings.Contains(string(got), `"code":"EXPORT_UNAVAILABLE"`) {
			t.Errorf("exportOptions: %s", got)
		}
	})
	b.t = t
	for _, missing := range []string{"hls/a1/seg-00002.m4s", "hls/v0/init.mp4", "subs/1.ass", "subs/3.sub", "subs/fonts/0.ttf"} {
		file := filepath.Join(root, filepath.FromSlash(missing))
		if err := os.Rename(file, file+".away"); err != nil {
			t.Fatal(err)
		}
		said(bunny, 409, "EXPORT_PACKAGE_INCOMPLETE", incomplete)
		if err := os.Rename(file+".away", file); err != nil {
			t.Fatal(err)
		}
	}
}

// L.C17: a join that fails after its first byte breaks the connection, so that
// no part is taken for the file.
func TestL_C17_AFailedJoinBreaksTheConnection(t *testing.T) {
	mediaTools(t)
	b := newExportBed(t)
	b.item(bunny, "movie", "Big Buck Bunny", "", 2008, 0, 0)
	root := b.packaged(bunny, 1<<20)
	// the last segment of a track is cut short, which shows once it is read
	cut := filepath.Join(root, "hls", "a1", "seg-00004.m4s")
	fi, err := os.Stat(cut)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(cut, fi.Size()/2); err != nil {
		t.Fatal(err)
	}
	for _, proto := range []string{"HTTP/1.1", "HTTP/1.0"} {
		conn, err := net.Dial("tcp", strings.TrimPrefix(b.url, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		fmt.Fprintf(conn, "GET /api/manage/export/%s %s\r\nHost: x\r\nAuthorization: Bearer %s\r\nConnection: close\r\n\r\n", bunny, proto, b.admin)
		raw, err := io.ReadAll(conn)
		if !bytes.HasPrefix(raw, []byte(proto+" 200")) {
			// HTTP/1.0 is reset, which may take what was sent with it
			if proto == "HTTP/1.1" || err == nil {
				t.Fatalf("%s: %.80q %v", proto, raw, err)
			}
		}
		switch proto {
		case "HTTP/1.1":
			if bytes.HasSuffix(raw, []byte("\r\n0\r\n\r\n")) {
				t.Errorf("the answer of %d bytes ended as if it were whole", len(raw))
			}
		default:
			if err == nil {
				t.Errorf("%s: the connection closed as a whole answer's does, after %d bytes", proto, len(raw))
			}
		}
		if e := b.entry(); !strings.HasPrefix(e.End, "failed: ") || e.Bytes == 0 {
			t.Errorf("%s: logged %+v", proto, e)
		}
	}
	if n := b.svc.exports.Running(); n != 0 {
		t.Errorf("%d joins still run", n)
	}
}

// L.C17: two joins run at a time, and a third is refused; one whose reader
// takes nothing is ended, and one whose caller goes away too.
func TestL_C17_TwoJoinsRunAtATime(t *testing.T) {
	mediaTools(t)
	b := newExportBed(t)
	b.item(bunny, "movie", "Big Buck Bunny", "", 2008, 0, 0)
	b.packaged(bunny, 32<<20) // more than the connection's buffers hold
	// a reader that takes the head and nothing more
	stall := func() net.Conn {
		conn, err := net.Dial("tcp", strings.TrimPrefix(b.url, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		_ = conn.(*net.TCPConn).SetReadBuffer(1 << 14)
		fmt.Fprintf(conn, "GET /api/manage/export/%s HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\n\r\n", bunny, b.admin)
		head := make([]byte, 15)
		if _, err := io.ReadFull(conn, head); err != nil || string(head) != "HTTP/1.1 200 OK" {
			t.Fatalf("%q %v", head, err)
		}
		return conn
	}
	b.svc.exports.Idle = time.Hour
	gone := stall()
	b.svc.exports.Idle = 2 * time.Second
	stall()
	resp, body := b.get("/api/manage/export/"+bunny, b.admin)
	if resp.StatusCode != 429 || resp.Header.Get("Retry-After") != "60" || !strings.Contains(string(body), `"code":"EXPORT_BUSY"`) ||
		!strings.Contains(string(body), "Two exports are running. Try again in a minute.") {
		t.Errorf("a third join: %d %q %s", resp.StatusCode, resp.Header.Get("Retry-After"), body)
	}
	if _, code := b.graphql(`mutation { requestExport(itemId: "` + bunny + `") { url } }`); code != "EXPORT_BUSY" {
		t.Errorf("a link while two run: %s", code)
	}
	if e := b.entry(); !strings.Contains(e.End, "the reader took nothing") {
		t.Errorf("the stalled join: %+v", e)
	}
	gone.Close()
	if e := b.entry(); !strings.HasPrefix(e.End, "given up by the caller") {
		t.Errorf("the join whose caller went away: %+v", e)
	}
	// both gave their turn back, before the log said how they ended
	for range export.Joins {
		release, err := b.svc.exports.Take()
		if err != nil {
			t.Fatal(err)
		}
		defer release()
	}
}

// L.C17: a service that stops breaks its joins off, one whose reader takes
// nothing too, so that no client, of HTTP/1.0 either, keeps a part as the file.
func TestL_C17_AStoppingServiceBreaksItsJoinsOff(t *testing.T) {
	mediaTools(t)
	for _, proto := range []string{"HTTP/1.1", "HTTP/1.0"} {
		t.Run(proto, func(t *testing.T) {
			b := newExportBed(t)
			b.item(bunny, "movie", "Big Buck Bunny", "", 2008, 0, 0)
			b.packaged(bunny, 32<<20)
			conn, err := net.Dial("tcp", strings.TrimPrefix(b.url, "http://"))
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			_ = conn.(*net.TCPConn).SetReadBuffer(1 << 14)
			fmt.Fprintf(conn, "GET /api/manage/export/%s %s\r\nHost: x\r\nAuthorization: Bearer %s\r\n\r\n", bunny, proto, b.admin)
			head := make([]byte, 15)
			if _, err := io.ReadFull(conn, head); err != nil || string(head) != proto+" 200 OK" {
				t.Fatalf("%q %v", head, err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			_ = shutdown(ctx, b.server, b.svc)
			if ctx.Err() != nil {
				t.Fatal("the service did not stop: the join still runs")
			}
			if e := b.entry(); e.End != "broken off: the service stopped" {
				t.Errorf("logged %+v", e)
			}
			_ = conn.SetReadDeadline(time.Now().Add(20 * time.Second))
			rest, err := io.ReadAll(conn)
			switch proto {
			case "HTTP/1.0":
				if err == nil {
					t.Errorf("the connection closed as a whole answer's does, after %d bytes", len(rest))
				}
			default:
				if bytes.HasSuffix(rest, []byte("\r\n0\r\n\r\n")) {
					t.Errorf("the answer of %d bytes ended as if it were whole", len(rest))
				}
			}
			if _, err := b.svc.exports.Take(); err == nil {
				t.Error("a join starts in a service that stopped")
			}
		})
	}
}

// L.C17: a segment cut where one of its boxes ends is not taken for whole, and
// a link out of the package is not followed.
func TestL_C17_WhatOfAPackageIsNotTaken(t *testing.T) {
	mediaTools(t)
	b := newExportBed(t)
	b.item(bunny, "movie", "Big Buck Bunny", "", 2008, 0, 0)
	root := b.packaged(bunny, 0)
	outside := t.TempDir()
	for _, name := range []string{"hls/a0/seg-00001.m4s", "hls/v0/playlist.m3u8", "subs/0.vtt", "subs/3.sub", "subs/fonts/0.ttf", "hls/a1"} {
		file := filepath.Join(root, filepath.FromSlash(name))
		away := filepath.Join(outside, "away")
		if err := os.Rename(file, away); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(away, file); err != nil {
			t.Fatal(err)
		}
		b.refused("/api/manage/export/"+bunny, b.admin, 409, "EXPORT_PACKAGE_INCOMPLETE")
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(away, file); err != nil {
			t.Fatal(err)
		}
	}
	// a link that stays in the package is followed
	font := filepath.Join(root, "subs", "fonts", "0.ttf")
	if err := os.Rename(font, font+".kept"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("0.ttf.kept", font); err != nil {
		t.Fatal(err)
	}
	if resp, body := b.get("/api/manage/export/"+bunny, b.admin); resp.StatusCode != 200 {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	b.entry()

	// cut after its moof: every box left is whole, the samples are gone
	segment := filepath.Join(root, "hls", "a1", "seg-00004.m4s")
	all, err := os.ReadFile(segment)
	if err != nil {
		t.Fatal(err)
	}
	mdat := bytes.LastIndex(all, []byte("mdat")) - 4
	b.write(segment, all[:mdat])
	resp := b.call(http.MethodGet, "/api/manage/export/"+bunny, b.admin, "")
	if _, err := io.ReadAll(resp.Body); err == nil && resp.StatusCode == 200 {
		t.Error("a file without the last samples was sent as whole")
	}
	if e := b.entry(); !strings.HasPrefix(e.End, "failed: ") {
		t.Errorf("logged %+v", e)
	}
}

// L.C17: a join ended for its reader taking nothing is no whole file to a
// client of HTTP/1.0 either, whose connection the server itself closes after a
// write that failed; and where a connection can't be reset, HTTP/1.0 gets none.
func TestL_C17_AnExportToHTTP10(t *testing.T) {
	mediaTools(t)
	b := newExportBed(t)
	b.item(bunny, "movie", "Big Buck Bunny", "", 2008, 0, 0)
	b.packaged(bunny, 32<<20)
	// stalls: a reader with a small buffer, which nothing is read from
	ask := func(url string, stalls bool) net.Conn {
		conn, err := net.Dial("tcp", strings.TrimPrefix(url, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		if stalls {
			_ = conn.(*net.TCPConn).SetReadBuffer(1 << 14)
		}
		fmt.Fprintf(conn, "GET /api/manage/export/%s HTTP/1.0\r\nHost: x\r\nAuthorization: Bearer %s\r\n\r\n", bunny, b.admin)
		_ = conn.SetReadDeadline(time.Now().Add(60 * time.Second))
		return conn
	}
	b.svc.exports.Idle = time.Second
	stalled := ask(b.url, true)
	if e := b.entry(); !strings.Contains(e.End, "the reader took nothing") {
		t.Errorf("logged %+v", e)
	}
	if got, err := io.ReadAll(stalled); err == nil {
		t.Errorf("the connection closed as a whole answer's does, after %d bytes", len(got))
	}
	// a whole file ends as one: the connection is closed, not reset
	b.svc.exports.Idle = export.Idle
	whole, err := io.ReadAll(ask(b.url, false))
	if err != nil || !bytes.HasPrefix(whole, []byte("HTTP/1.0 200")) || len(whole) < 32<<20 {
		t.Errorf("a whole file: %d bytes, %v", len(whole), err)
	}
	b.entry()
	plain := httptest.NewServer(b.svc.handler) // keeps no request's connection
	defer plain.Close()
	got, _ := io.ReadAll(ask(plain.URL, false))
	if !bytes.HasPrefix(got, []byte("HTTP/1.0 505")) {
		t.Errorf("%.100q", got)
	}
}

// L.C17: where the library keeps a record of the title, exportOptions names
// what the package lacks against the original, in the deletion gate's names.
func TestL_C17_WhatThePackageLacks(t *testing.T) {
	b := newExportBed(t)
	b.item(bunny, "movie", "Big Buck Bunny", "", 2008, 0, 0)
	lacks := func() string {
		data, code := b.graphql(`{ exportOptions(itemId: "` + bunny + `") { lacks } }`)
		got, _ := json.Marshal(data["exportOptions"].(map[string]any)["lacks"])
		return code + string(got)
	}
	if got := lacks(); got != "null" {
		t.Errorf("without a record: %s", got)
	}
	t.Chdir(filepath.Join("..", "..", "internal", "library")) // where the fixture of a whole title lies
	w := librarytest.WholeOf(t, librarytest.WholeSource, 0, "", "")
	essence := w.Source["essence"].(map[string]any)
	essence["surround"], essence["losslessAudio"] = true, true
	dir := filepath.Join(b.dir, "library", "movies", bunny[:2], bunny)
	w.Write(t, dir, librarytest.WholePackage, nil)
	storetest.Exec(t, b.st, `INSERT INTO com_nalet_katalog_itemversions (id, item_id, state, sourceids)
		VALUES ($1, $2, 'complete', ARRAY[$3]::varchar[])`, w.VersionID, bunny, w.SourceID)
	got := lacks()
	for _, want := range []string{`"surround"`, `"losslessAudio"`} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %s, want %s among them", got, want)
		}
	}
}
