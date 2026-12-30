package graph

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/text/language"
	"golang.org/x/text/language/display"

	"github.com/zaentrum/katalog-manager/internal/codecs"
	"github.com/zaentrum/katalog-manager/internal/filecontents"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// What a title's files hold (K.C43). It is read from the records the library
// keeps when one title is asked for by its id, never for a list: a file's
// record is read once, and only where a field of it is asked.

// sourceFile is the record of an original in its source's folder.
const sourceFile = "source.json"

// titleFiles is what one title's files hold, read as it is asked.
type titleFiles struct {
	s  *store.Store
	id string

	once      sync.Once
	assets    []*model.PlaybackAsset
	records   store.FileRecords
	added     []store.AddedSubtitle
	languages map[filecontents.Track]string // of records.Corrected()'s tracks
	err       error

	readOnce sync.Once
	got      map[string]*filecontents.Contents // by the asset's id
}

// load reads what the catalog knows of the title's files.
func (t *titleFiles) load(ctx context.Context) error {
	t.once.Do(func() {
		if t.assets, t.err = t.s.AssetsByItem(ctx, t.id); t.err != nil {
			return
		}
		if t.records, t.err = t.s.FileRecordsOf(ctx, t.id); t.err != nil {
			return
		}
		if t.added, t.err = t.s.AddedSubtitles(ctx, t.id); t.err != nil {
			return
		}
		t.languages = map[filecontents.Track]string{}
		source := t.records.Corrected()
		if source == "" {
			return
		}
		var set library.Corrections
		if set, t.err = library.CorrectionsOf(ctx, t.s.Pool(), t.id, source); t.err != nil {
			return
		}
		for kind, byOrdinal := range set {
			for ordinal, c := range byOrdinal {
				t.languages[filecontents.Track{Kind: kind, Ordinal: ordinal}] = c.Language
			}
		}
	})
	return t.err
}

// kindOf is the kind of a title's file, "primary" for one that names none.
func kindOf(a *model.PlaybackAsset) string {
	if a.Kind == nil || *a.Kind == "" {
		return "primary"
	}
	return *a.Kind
}

// takesAdded is the file the title's added subtitles are said with: its
// package, and without one the original it has.
func (t *titleFiles) takesAdded() string {
	for _, kind := range []string{"packaged", "primary"} {
		for _, a := range t.assets {
			if kindOf(a) == kind {
				return a.ID
			}
		}
	}
	return ""
}

// of is what the file a holds, nil where no record says it: a file without
// one, a record that can't be read, or a storage that is away.
func (t *titleFiles) of(ctx context.Context, a *model.PlaybackAsset) (*filecontents.Contents, error) {
	if err := t.load(ctx); err != nil {
		return nil, err
	}
	t.readOnce.Do(func() { t.readAll(ctx) })
	return t.got[a.ID], nil
}

// readAll reads the records of the title's files at the same time. The title
// waits for all of them together no longer than one record may take, and one
// that came in time is kept though another did not.
func (t *titleFiles) readAll(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, filecontents.Limit)
	defer cancel()
	got := make([]*filecontents.Contents, len(t.assets))
	var wg sync.WaitGroup
	for i, a := range t.assets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got[i] = t.contents(ctx, a)
		}()
	}
	wg.Wait()
	t.got = make(map[string]*filecontents.Contents, len(got))
	for i, a := range t.assets {
		t.got[a.ID] = got[i]
	}
}

func (t *titleFiles) contents(ctx context.Context, a *model.PlaybackAsset) *filecontents.Contents {
	var path string
	parse := filecontents.FromPackage
	switch kindOf(a) {
	case "packaged":
		if filepath.Base(a.Path) != library.PackageFile {
			return nil
		}
		path = a.Path
	case "primary", "original":
		dir := t.records.RecordDir[t.records.Source[a.ID]]
		// a deleted original's path is its record's folder
		if dir == "" && kindOf(a) == "original" {
			dir = a.Path
		}
		if dir == "" {
			return nil
		}
		path = filepath.Join(dir, sourceFile)
		// an admin's language of a track is of one original: any other says
		// what its record says
		var languages map[filecontents.Track]string
		if source := t.records.Source[a.ID]; source != "" && source == t.records.Corrected() {
			languages = t.languages
		}
		parse = func(data []byte) (*filecontents.Contents, error) { return filecontents.FromSource(data, languages) }
	default:
		return nil
	}
	data, err := filecontents.Read(ctx, path)
	if err == nil {
		var c *filecontents.Contents
		if c, err = parse(data); err == nil {
			if a.ID == t.takesAdded() {
				t.add(c)
			}
			return c
		}
	}
	if library.StorageAway(err) == nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("graph: the record of a file of title %s can't be read: %v", t.id, err)
	}
	return nil
}

// add puts the subtitles added to the title behind the file's own: those for
// the version that plays, and those that name none.
func (t *titleFiles) add(c *filecontents.Contents) {
	for _, x := range t.added {
		if x.VersionID != nil && t.records.Current != "" && *x.VersionID != t.records.Current {
			continue
		}
		s := filecontents.Subtitle{Kind: "dialogue", Added: true}
		if x.Lang != nil {
			s.Language = filecontents.Known(*x.Lang)
		}
		if x.Format != nil {
			s.Format = codecs.Subtitle(*x.Format)
		}
		switch {
		case x.SDH:
			s.Kind = "sdh"
		case x.Forced:
			s.Kind = "forced"
		}
		c.Subtitles = append(c.Subtitles, s)
	}
}

// ---- PlaybackAsset ----

// contents is what the file holds: nil in a list, and where no record says it.
func (r *playbackAssetResolver) contents(ctx context.Context) (*filecontents.Contents, error) {
	if r.files == nil {
		return nil, nil
	}
	return r.files.of(ctx, r.m)
}

func (r *playbackAssetResolver) Video(ctx context.Context) (*fileVideoResolver, error) {
	c, err := r.contents(ctx)
	if c == nil || c.Video == nil {
		return nil, err
	}
	return &fileVideoResolver{m: *c.Video}, nil
}

func (r *playbackAssetResolver) Audio(ctx context.Context) (*[]*fileAudioResolver, error) {
	c, err := r.contents(ctx)
	if c == nil {
		return nil, err
	}
	out := make([]*fileAudioResolver, 0, len(c.Audio))
	for _, a := range c.Audio {
		out = append(out, &fileAudioResolver{m: a})
	}
	return &out, nil
}

func (r *playbackAssetResolver) Subtitles(ctx context.Context) (*[]*fileSubtitleResolver, error) {
	c, err := r.contents(ctx)
	if c == nil {
		return nil, err
	}
	out := make([]*fileSubtitleResolver, 0, len(c.Subtitles))
	for _, s := range c.Subtitles {
		out = append(out, &fileSubtitleResolver{m: s})
	}
	return &out, nil
}

// Checked is how a package was verified last, in the words the tab files says
// a complete version's state with (libraryshown.go): the line under it, "12 Nov
// 2026 · every file", and without one the state, "not verified yet". Null for
// any other file, for a package the catalog has no version of, and in a list.
func (r *playbackAssetResolver) Checked(ctx context.Context) (*string, error) {
	if r.files == nil || kindOf(r.m) != "packaged" {
		return nil, nil
	}
	if err := r.files.load(ctx); err != nil {
		return nil, err
	}
	records := r.files.records
	version := records.Version[r.m.ID]
	// a package that names no version is the current one's where it lies in
	// that version's folder
	if version == "" && records.Current != "" && filepath.Clean(records.Dir[records.Current]) == filepath.Dir(r.m.Path) {
		version = records.Current
	}
	c, ok := records.Checked[version]
	if !ok {
		return nil, nil
	}
	said, line := (&libraryVersionResolver{m: &library.Version{State: library.VersionComplete,
		VerifiedAt: c.At, VerifiedLevel: c.Level, FailedAt: c.FailedAt, Failure: c.Failure,
		FailedFile: c.FailedFile, FailedHow: c.FailedHow}}).shown()
	if line != "" {
		said = line
	}
	return sentenceOf(r.cfg, &said), nil
}

// ---- FileVideo, FileAudio, FileSubtitle ----

func text(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func number(n int) *int32 {
	if n <= 0 {
		return nil
	}
	v := int32(n)
	return &v
}

type fileVideoResolver struct{ m filecontents.Video }

func (r *fileVideoResolver) Codec() *string      { return text(r.m.Codec) }
func (r *fileVideoResolver) BitDepth() *int32    { return number(r.m.BitDepth) }
func (r *fileVideoResolver) Width() *int32       { return number(r.m.Width) }
func (r *fileVideoResolver) Height() *int32      { return number(r.m.Height) }
func (r *fileVideoResolver) Range() *string      { return text(r.m.Range) }
func (r *fileVideoResolver) BitrateKbps() *int32 { return number(r.m.BitrateKbps) }
func (r *fileVideoResolver) Copied() bool        { return r.m.Copied }

type fileAudioResolver struct{ m filecontents.Audio }

func (r *fileAudioResolver) Language() *string { return text(r.m.Language) }
func (r *fileAudioResolver) Variant() *string  { return text(r.m.Variant) }
func (r *fileAudioResolver) Codec() *string    { return text(r.m.Codec) }
func (r *fileAudioResolver) Channels() *int32  { return number(r.m.Channels) }
func (r *fileAudioResolver) Default() bool     { return r.m.Default }
func (r *fileAudioResolver) Purpose() *string  { return text(r.m.Purpose) }

type fileSubtitleResolver struct{ m filecontents.Subtitle }

func (r *fileSubtitleResolver) Language() *string { return text(r.m.Language) }
func (r *fileSubtitleResolver) Variant() *string  { return text(r.m.Variant) }
func (r *fileSubtitleResolver) Kind() string      { return r.m.Kind }
func (r *fileSubtitleResolver) Format() *string   { return text(r.m.Format) }
func (r *fileSubtitleResolver) From() string {
	if r.m.Added {
		return "added"
	}
	return "file"
}

// ---- Item.fileTracks ----

// fileTrackResolver is one track of one file in words, as a table of a
// terminal shows it.
type fileTrackResolver struct {
	file, track          string
	language, said, note string
}

func (r *fileTrackResolver) File() string      { return r.file }
func (r *fileTrackResolver) Track() string     { return r.track }
func (r *fileTrackResolver) Language() *string { return text(r.language) }
func (r *fileTrackResolver) Said() string      { return r.said }
func (r *fileTrackResolver) Note() *string     { return text(r.note) }

// FileTracks are the tracks of the title's files, one a line, the files in
// their order; null in a list. A file no record says anything of has none.
func (r *itemResolver) FileTracks(ctx context.Context) (*[]*fileTrackResolver, error) {
	t := r.titleFiles()
	if t == nil {
		return nil, nil
	}
	if err := t.load(ctx); err != nil {
		return nil, err
	}
	out := []*fileTrackResolver{}
	for _, a := range t.assets {
		c, err := t.of(ctx, a)
		if err != nil {
			return nil, err
		}
		if c != nil {
			out = append(out, tracksInWords(kindOf(a), c)...)
		}
	}
	return &out, nil
}

// titleFiles is what the title's files hold, shared by every field that asks;
// nil for a title of a list.
func (r *itemResolver) titleFiles() *titleFiles {
	if !r.alone {
		return nil
	}
	r.filesOnce.Do(func() { r.files = &titleFiles{s: r.s, id: r.m.ID} })
	return r.files
}

// The words of a track's purpose and of a subtitle's kind; the plain ones say
// nothing.
var trackWords = map[string]string{"commentary": "commentary", "description": "audio description", "sdh": "CC",
	"forced": "foreign-language parts", "signs-songs": "signs and songs", "lyrics": "lyrics"}

func tracksInWords(file string, c *filecontents.Contents) []*fileTrackResolver {
	var out []*fileTrackResolver
	if v := c.Video; v != nil {
		out = append(out, &fileTrackResolver{file: file, track: "video", said: videoInWords(*v)})
	}
	for _, a := range c.Audio {
		out = append(out, &fileTrackResolver{file: file, track: "audio", language: languageName(a.Language, a.Variant),
			said: strings.TrimSpace(a.Codec + " " + codecs.Layout(a.Channels)), note: trackWords[a.Purpose]})
	}
	for _, s := range c.Subtitles {
		notes := []string{}
		if w := trackWords[s.Kind]; w != "" {
			notes = append(notes, w)
		}
		if s.Added {
			notes = append(notes, "added")
		}
		out = append(out, &fileTrackResolver{file: file, track: "subtitle", language: languageName(s.Language, s.Variant),
			said: s.Format, note: strings.Join(notes, ", ")})
	}
	return out
}

// videoInWords is a picture in one text: "HEVC 10 bit · 1920 × 804 · SDR ·
// 2.0 Mbit/s", "copied" for a package's copy.
func videoInWords(v filecontents.Video) string {
	codec := v.Codec
	if v.BitDepth > 0 {
		codec = strings.TrimSpace(fmt.Sprintf("%s %d bit", codec, v.BitDepth))
	}
	parts := []string{codec}
	if v.Width > 0 && v.Height > 0 {
		parts = append(parts, fmt.Sprintf("%d × %d", v.Width, v.Height))
	}
	parts = append(parts, v.Range)
	switch {
	case v.Copied:
		parts = append(parts, "copied")
	case v.BitrateKbps > 0:
		parts = append(parts, fmt.Sprintf("%.1f Mbit/s", float64(v.BitrateKbps)/1000))
	}
	said := []string{}
	for _, p := range parts {
		if p != "" {
			said = append(said, p)
		}
	}
	return strings.Join(said, " · ")
}

// languageName is a language's English name, with the script or the region its
// code names and the variant its record names, "Chinese (Simplified)"; the
// code where it names none known, "Unknown" for none, as the console writes it.
func languageName(code, variant string) string {
	switch strings.ToLower(code) {
	case "":
		return "Unknown"
	case "zxx":
		return "No dialogue"
	}
	name, qualifier := code, variant
	if tag, err := language.Parse(code); err == nil {
		base, _ := tag.Base()
		if n := display.English.Languages().Name(base); n != "" {
			name = n
		}
		if script, confidence := tag.Script(); confidence == language.Exact && qualifier == "" {
			qualifier = map[string]string{"Hans": "Simplified", "Hant": "Traditional"}[script.String()]
		}
		if region, confidence := tag.Region(); confidence == language.Exact && qualifier == "" {
			qualifier = display.English.Regions().Name(region)
		}
	}
	if qualifier != "" {
		name += " (" + qualifier + ")"
	}
	return name
}
