package export

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/languages"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/storage"
)

// record is what the join reads of a package's record: package.json in the
// library, manifest.json in the package store, which name these alike.
type record struct {
	DurationMs float64 `json:"durationMs"`
	Renditions struct {
		Video         []videoRendition `json:"video"`
		Audio         []audioRendition `json:"audio"`
		AudioSurround []audioRendition `json:"audioSurround"`
	} `json:"renditions"`
	Subtitles []subtitle `json:"subtitles"`
	Fonts     []struct {
		Path   string `json:"path"`
		Format string `json:"format"`
	} `json:"fonts"`
}

type videoRendition struct {
	Dir          string  `json:"dir"`
	Codec        string  `json:"codec"`
	Width        int     `json:"width"`
	Height       int     `json:"height"`
	DynamicRange string  `json:"dynamicRange"`
	VideoRange   string  `json:"videoRange"`
	StartMs      float64 `json:"startMs"`
}

type audioRendition struct {
	Dir            string  `json:"dir"`
	Language       string  `json:"language"`
	Name           string  `json:"name"`
	Title          string  `json:"title"`
	Default        bool    `json:"default"`
	Purpose        string  `json:"purpose"`
	Commentary     bool    `json:"commentary"`
	VisualImpaired bool    `json:"visualImpaired"`
	Original       bool    `json:"original"`
	StartMs        float64 `json:"startMs"`
}

type subtitle struct {
	Path            string `json:"path"`
	Format          string `json:"format"`
	Language        string `json:"language"`
	Name            string `json:"name"`
	Title           string `json:"title"`
	Forced          bool   `json:"forced"`
	Purpose         string `json:"purpose"`
	HearingImpaired bool   `json:"hearingImpaired"`
	Styled          *struct {
		Path string `json:"path"`
	} `json:"styled"`
}

// Plan is a package to be joined into one file, every file of it that goes in
// found there.
type Plan struct {
	// Picture says the picture as "1920 × 800 HEVC HDR10".
	Picture string
	// AudioTracks, Subtitles and Chapters are how many of each go in, Cover
	// whether a cover does, and Size what the files that go in take.
	AudioTracks, Subtitles, Chapters int
	Cover                            bool
	Size                             int64

	tool, record string
	recorded     os.FileInfo
	heading      string
	seconds      float64
	video        track
	audio        []track
	subs         []subtitleTrack
	fonts        []attachment
	chapters     []chapter
	cover        *cover
}

// track is a rendition: its files in order, init section first.
type track struct {
	parts                []part
	language, name, flag string
}

type part struct {
	path         string
	size         int64 // of the file
	offset, take int64 // the range of it, take 0 for the whole
	init         bool  // the init section, which holds no samples
}

// partMost is the most one part may take, as it is read into memory: a
// segment is seconds of a title, a few hundred MiB at the worst.
const partMost = 256 << 20

type subtitleTrack struct {
	path, demuxer, codec string
	language, name, flag string
}

type attachment struct{ path, name, mimetype string }

type chapter struct {
	start, end int64
	title      string
}

type cover struct {
	name, mimetype string
	bytes          []byte
}

// errNotWhole is why a package's file is not taken.
var errNotWhole = errors.New("not whole")

// plan reads the package the title t plays.
func (s *Service) plan(ctx context.Context, t Title) (*Plan, error) {
	var path string
	err := s.store.Pool().QueryRow(ctx, `SELECT path FROM com_nalet_katalog_playbackassets
		WHERE item_id = $1 AND kind = 'packaged' LIMIT 1`, t.ItemID).Scan(&path)
	if errors.Is(err, pgx.ErrNoRows) {
		var making bool
		err := s.store.Pool().QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_itemprocessingsteps
			WHERE item_id = $1 AND step = 'packaging' AND status = 'running')`, t.ItemID).Scan(&making)
		if err != nil {
			return nil, err
		}
		if making {
			return nil, incomplete
		}
		return nil, noPackage
	}
	if err != nil {
		return nil, err
	}
	p := &Plan{record: path, heading: t.Heading}
	root := filepath.Dir(path)
	rec, err := p.read(root)
	if err != nil {
		return nil, incomplete
	}
	if err := p.tracks(root, rec); err != nil {
		return nil, incomplete
	}
	if err := s.attachedSubtitles(ctx, t.ItemID, p); err != nil {
		if errors.Is(err, errNotWhole) {
			return nil, incomplete
		}
		return nil, err
	}
	if err := s.chaptersAndCover(ctx, t.ItemID, p); err != nil {
		return nil, err
	}
	p.AudioTracks, p.Subtitles, p.Chapters, p.Cover = len(p.audio), len(p.subs), len(p.chapters), p.cover != nil
	return p, nil
}

func (p *Plan) read(root string) (*record, error) {
	fi, err := storage.Stat(p.record)
	if err != nil {
		return nil, err
	}
	b, err := storage.ReadFile(p.record)
	if err != nil {
		return nil, err
	}
	p.recorded = fi
	var rec record
	return &rec, json.Unmarshal(b, &rec)
}

// within is the file of the package root that its record names rel: inside it
// by its name, and where its links lead.
func within(root, rel string) (string, error) {
	path := filepath.Join(root, filepath.FromSlash(rel))
	if rel == "" || !library.Within(root, path) || !leadsWithin(root, path) {
		return "", errNotWhole
	}
	return path, nil
}

// leadsWithin reports whether path, its links followed, lies in root; false
// too where nothing is at the end of them.
func leadsWithin(root, path string) bool {
	to, err := storage.EvalSymlinks(path)
	if err != nil {
		return false
	}
	base, err := storage.EvalSymlinks(root)
	return err == nil && (to == base || library.Within(base, to))
}

func fileSize(path string, emptyToo bool) (int64, error) {
	fi, err := storage.Stat(path)
	if err != nil || !fi.Mode().IsRegular() || (!emptyToo && fi.Size() == 0) {
		return 0, errNotWhole
	}
	return fi.Size(), nil
}

// tracks finds the files of the package's picture, audio, subtitles and fonts.
func (p *Plan) tracks(root string, rec *record) error {
	if len(rec.Renditions.Video) == 0 {
		return errNotWhole
	}
	p.seconds = rec.DurationMs / 1000
	add := func(dir string, startMs float64) (track, error) {
		var t track
		parts, seconds, err := p.playlist(root, dir)
		if err != nil {
			return t, err
		}
		p.seconds = max(p.seconds, max(startMs, 0)/1000+seconds)
		t.parts = parts
		return t, nil
	}
	v := rec.Renditions.Video[0]
	video, err := add(v.Dir, v.StartMs)
	if err != nil {
		return err
	}
	p.video, p.Picture = video, picture(v)
	for _, a := range append(append([]audioRendition{}, rec.Renditions.Audio...), rec.Renditions.AudioSurround...) {
		t, err := add(a.Dir, a.StartMs)
		if err != nil {
			return err
		}
		t.language, t.name = languages.ISO6392(a.Language), first(a.Name, a.Title)
		var flags []string
		if a.Default {
			flags = append(flags, "default")
		}
		if a.Commentary || a.Purpose == "commentary" {
			flags = append(flags, "comment")
		}
		if a.VisualImpaired || a.Purpose == "description" {
			flags = append(flags, "visual_impaired")
		}
		if a.Original {
			flags = append(flags, "original")
		}
		t.flag = disposition(flags)
		p.audio = append(p.audio, t)
	}
	for _, s := range rec.Subtitles {
		t := subtitleTrack{language: languages.ISO6392(s.Language), name: first(s.Name, s.Title)}
		var flags []string
		if s.Forced || s.Purpose == "forced" {
			flags = append(flags, "forced")
		}
		if s.HearingImpaired || s.Purpose == "sdh" {
			flags = append(flags, "hearing_impaired")
		}
		t.flag = disposition(flags)
		rel := s.Path
		switch format := strings.ToLower(s.Format); {
		case s.Styled != nil && s.Styled.Path != "": // its script, not its WebVTT copy
			rel, t.demuxer, t.codec = s.Styled.Path, "ass", "copy"
		case format == "pgs":
			t.demuxer, t.codec = "sup", "copy"
		case format == "vobsub":
			t.demuxer, t.codec = "vobsub", "copy"
		case format == "webvtt" || format == "vtt" || format == "":
			t.demuxer, t.codec = "webvtt", "srt"
		default: // a DVB subtitle is not taken
			continue
		}
		var err error
		if t.path, err = within(root, rel); err != nil {
			return err
		}
		size, err := fileSize(t.path, true)
		if err != nil {
			return err
		}
		if size == 0 { // a track without a line extracts to an empty file
			continue
		}
		if t.demuxer == "vobsub" {
			beside := strings.TrimSuffix(t.path, filepath.Ext(t.path)) + ".sub"
			if !leadsWithin(root, beside) {
				return errNotWhole
			}
			bitmaps, err := fileSize(beside, true)
			if err != nil {
				return err
			}
			if bitmaps == 0 {
				continue
			}
			p.Size += bitmaps
		}
		p.Size += size
		p.subs = append(p.subs, t)
	}
	for _, f := range rec.Fonts {
		path, err := within(root, f.Path)
		if err != nil {
			return err
		}
		size, err := fileSize(path, false)
		if err != nil {
			return err
		}
		p.Size += size
		p.fonts = append(p.fonts, attachment{path: path, name: filepath.Base(path), mimetype: fontType(f.Format)})
	}
	return nil
}

// playlist reads the media playlist of the rendition in dir: its init section
// and segments, each found there, and how long they last.
func (p *Plan) playlist(root, dir string) ([]part, float64, error) {
	folder, err := within(root, dir)
	if err != nil {
		return nil, 0, err
	}
	list, err := within(folder, "playlist.m3u8")
	if err != nil {
		return nil, 0, err
	}
	f, err := storage.Open(list)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	var parts []part
	var seconds float64
	var next part    // the byte range of the next segment
	end := int64(-1) // where the last segment's byte range ended, -1 before one
	ended := false
	add := func(uri string, r part) error {
		path := filepath.Join(folder, filepath.FromSlash(uri))
		if uri == "" || !library.Within(folder, path) || !leadsWithin(root, path) {
			return errNotWhole
		}
		size, err := fileSize(path, false)
		if err != nil {
			return err
		}
		r.path, r.size = path, size
		take := size
		if r.take > 0 {
			// byteRange gives no offset below 0, and no take below 1
			if r.take > size || r.offset > size-r.take {
				return errNotWhole
			}
			take = r.take
		}
		if take > partMost {
			return errNotWhole
		}
		p.Size += take
		parts = append(parts, r)
		return nil
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case strings.HasPrefix(line, "#EXT-X-MAP:"):
			uri, r := "", part{init: true}
			for _, attr := range strings.Split(strings.TrimPrefix(line, "#EXT-X-MAP:"), ",") {
				k, v, _ := strings.Cut(attr, "=")
				switch v = strings.Trim(v, `"`); k {
				case "URI":
					uri = v
				case "BYTERANGE":
					var err error
					if r.take, r.offset, err = byteRange(v, 0); err != nil { // without one, from the start
						return nil, 0, err
					}
				}
			}
			if err := add(uri, r); err != nil {
				return nil, 0, err
			}
		case strings.HasPrefix(line, "#EXTINF:"):
			n, _, _ := strings.Cut(strings.TrimPrefix(line, "#EXTINF:"), ",")
			d, err := strconv.ParseFloat(n, 64)
			if err != nil || !(d >= 0 && d <= 86400) {
				return nil, 0, errNotWhole
			}
			seconds += d
		case strings.HasPrefix(line, "#EXT-X-BYTERANGE:"):
			var err error
			if next.take, next.offset, err = byteRange(strings.TrimPrefix(line, "#EXT-X-BYTERANGE:"), end); err != nil {
				return nil, 0, err
			}
			end = next.offset + next.take
		case line == "#EXT-X-ENDLIST":
			ended = true
		case line != "" && !strings.HasPrefix(line, "#"):
			if err := add(line, next); err != nil {
				return nil, 0, err
			}
			next = part{}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, 0, err
	}
	if !ended || len(parts) < 2 {
		return nil, 0, fmt.Errorf("%s: %w", dir, errNotWhole)
	}
	return parts, seconds, nil
}

// byteRange reads "n[@o]", an offset left out being after the last range,
// which there has to be: n above 0, o not below it, and their end a number too.
func byteRange(v string, after int64) (take, offset int64, err error) {
	n, o, at := strings.Cut(v, "@")
	offset = after
	take, err = strconv.ParseInt(n, 10, 64)
	if err == nil && at {
		offset, err = strconv.ParseInt(o, 10, 64)
	}
	if err != nil || take <= 0 || offset < 0 || offset > math.MaxInt64-take {
		return 0, 0, fmt.Errorf("byte range %q: %w", v, errNotWhole)
	}
	return take, offset, nil
}

// attachedSubtitles adds the subtitles attached to the version the title plays
// since it was packaged, after the package's.
func (s *Service) attachedSubtitles(ctx context.Context, id string, p *Plan) error {
	rows, err := s.store.Pool().Query(ctx, `SELECT a.path, a.lang, a.label, a.isforced, a.issdh
		FROM com_nalet_katalog_subtitleassets a
		JOIN com_nalet_katalog_itemversions v ON v.id = a.versionid AND v.item_id = a.item_id AND v.state = 'complete'
		WHERE a.item_id = $1 AND a.origin IS NOT NULL ORDER BY a.attachedat, a.id`, id)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var path string
		var lang, label *string
		var forced, sdh bool
		if err := rows.Scan(&path, &lang, &label, &forced, &sdh); err != nil {
			return err
		}
		t := subtitleTrack{path: path, demuxer: "webvtt", codec: "srt", language: languages.Unknown}
		if lang != nil {
			t.language = languages.ISO6392(*lang)
		}
		if label != nil {
			t.name = *label
		}
		var flags []string
		if forced {
			flags = append(flags, "forced")
		}
		if sdh {
			flags = append(flags, "hearing_impaired")
		}
		t.flag = disposition(flags)
		if !leadsWithin(filepath.Dir(path), path) {
			return errNotWhole
		}
		size, err := fileSize(path, false)
		if err != nil {
			return err
		}
		p.Size += size
		p.subs = append(p.subs, t)
	}
	return rows.Err()
}

// chaptersAndCover reads the catalog's chapters of the title and its poster.
func (s *Service) chaptersAndCover(ctx context.Context, id string, p *Plan) error {
	rows, err := s.store.Pool().Query(ctx, `SELECT startms, endms, COALESCE(title, '') FROM com_nalet_katalog_itemchapters
		WHERE item_id = $1 ORDER BY startms, ordinal`, id)
	if err != nil {
		return err
	}
	p.chapters, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (chapter, error) {
		var c chapter
		return c, row.Scan(&c.start, &c.end, &c.title)
	})
	if err != nil {
		return err
	}
	var contentType string
	var b []byte
	err = s.store.Pool().QueryRow(ctx, `SELECT contenttype, bytes FROM com_nalet_katalog_itemartworkdata
		WHERE item_id = $1 AND kind = 'poster' AND bytes IS NOT NULL LIMIT 1`, id).Scan(&contentType, &b)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	switch mime, _, _ := strings.Cut(strings.ToLower(contentType), ";"); strings.TrimSpace(mime) {
	case "image/jpeg", "image/jpg":
		p.cover = &cover{"cover.jpg", "image/jpeg", b}
	case "image/png":
		p.cover = &cover{"cover.png", "image/png", b}
	default:
		return nil
	}
	p.Size += int64(len(b))
	return nil
}

func first(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func disposition(flags []string) string {
	if len(flags) == 0 {
		return "0"
	}
	return strings.Join(flags, "+")
}

func fontType(format string) string {
	switch format {
	case "ttf", "ttc":
		return "application/x-truetype-font"
	case "otf":
		return "application/vnd.ms-opentype"
	case "woff":
		return "font/woff"
	case "woff2":
		return "font/woff2"
	}
	return "application/octet-stream"
}

// picture says the picture of the rendition v.
func picture(v videoRendition) string {
	codec := strings.ToLower(v.Codec)
	switch {
	case strings.HasPrefix(codec, "hevc"), strings.HasPrefix(codec, "hvc1"), strings.HasPrefix(codec, "hev1"), codec == "h265":
		codec = "HEVC"
	case strings.HasPrefix(codec, "avc"), codec == "h264":
		codec = "H.264"
	case strings.HasPrefix(codec, "av01"), codec == "av1":
		codec = "AV1"
	default:
		codec = strings.ToUpper(codec)
	}
	said := join(" ", map[string]string{"hdr10": "HDR10", "hdr10plus": "HDR10+", "hlg": "HLG",
		"dolby-vision": "Dolby Vision"}[v.DynamicRange])
	if v.DynamicRange == "" {
		said = map[string]string{"PQ": "HDR10", "HLG": "HLG"}[v.VideoRange]
	}
	return join(" ", fmt.Sprintf("%d × %d", v.Width, v.Height), codec, said)
}
