package export

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/zaentrum/katalog-manager/internal/storage"
)

// WriteError is a join that ended because what was joined could not be
// written: the reader went away, or took nothing for too long.
type WriteError struct{ Err error }

func (e *WriteError) Error() string { return e.Err.Error() }
func (e *WriteError) Unwrap() error { return e.Err }

// slack is added to the length the file's header says: the output is cut there,
// and a picture's first frame may be shown a few frames after 0.
const slack = 0.25

// Join joins the package into a Matroska file as it writes it to out, nothing
// encoded again. It answers nil only when the whole title went in: a file of
// the package that is missing or cut short, or a package replaced meanwhile, is
// an error, whatever was written by then.
//
// Each rendition is fed to ffmpeg through a pipe of its own, its init section
// and segments in order, so that a segment that can't be read or is not whole
// ends the join: ffmpeg's playlist reader passes over one and succeeds.
func (p *Plan) Join(ctx context.Context, out io.Writer) error {
	// A panic on the way is a join that failed, never the service's end.
	return guarded(func() error { return p.join(ctx, out) })
}

// guarded runs do, and answers a panic of it as its error.
func guarded(do func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("the join panicked: %v", r)
		}
	}()
	return do()
}

func (p *Plan) join(ctx context.Context, out io.Writer) error {
	dir, err := os.MkdirTemp("", "export-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		args    = []string{"-nostdin", "-hide_banner", "-loglevel", "error", "-xerror", "-copyts"}
		maps    []string
		of      []string // the options of the output's streams
		inputs  int
		pipes   []*os.File // ffmpeg's ends
		writers []*os.File // ours
		feeds   []track
	)
	defer func() {
		for _, f := range append(pipes, writers...) {
			f.Close()
		}
	}()
	input := func(demuxer, path string) int {
		args = append(args, "-f", demuxer, "-i", path)
		inputs++
		return inputs - 1
	}
	piped := func(t track) (int, error) {
		r, w, err := os.Pipe()
		if err != nil {
			return 0, err
		}
		pipes, writers, feeds = append(pipes, r), append(writers, w), append(feeds, t)
		return input("mov", "pipe:"+strconv.Itoa(2+len(pipes))), nil
	}
	described := func(stream, language, name, flag string) {
		of = append(of, "-metadata:s:"+stream, "language="+language, "-metadata:s:"+stream, "title="+name,
			"-disposition:"+stream, flag)
	}

	n, err := piped(p.video)
	if err != nil {
		return err
	}
	maps = append(maps, "-map", fmt.Sprintf("%d:v:0", n))
	for i, a := range p.audio {
		n, err := piped(a)
		if err != nil {
			return err
		}
		maps = append(maps, "-map", fmt.Sprintf("%d:a:0", n))
		described(fmt.Sprintf("a:%d", i), a.language, a.name, a.flag)
	}
	for i, s := range p.subs {
		n := input(s.demuxer, s.path)
		maps = append(maps, "-map", fmt.Sprintf("%d:s:0", n))
		of = append(of, fmt.Sprintf("-c:s:%d", i), s.codec)
		described(fmt.Sprintf("s:%d", i), s.language, s.name, s.flag)
	}
	chapters := -1
	if len(p.chapters) > 0 {
		path := filepath.Join(dir, "chapters")
		if err := os.WriteFile(path, chapterFile(p.chapters), 0o600); err != nil {
			return err
		}
		chapters = input("ffmetadata", path)
	}
	attached := 0
	attach := func(path, name, mimetype string) {
		of = append(of, "-attach", path, fmt.Sprintf("-metadata:s:t:%d", attached), "filename="+name,
			fmt.Sprintf("-metadata:s:t:%d", attached), "mimetype="+mimetype)
		attached++
	}
	for _, f := range p.fonts {
		attach(f.path, f.name, f.mimetype)
	}
	if p.cover != nil {
		path := filepath.Join(dir, p.cover.name)
		if err := os.WriteFile(path, p.cover.bytes, 0o600); err != nil {
			return err
		}
		attach(path, p.cover.name, p.cover.mimetype)
	}

	args = append(args, maps...)
	args = append(args, // nothing a file or a stream says of itself, but the chapters' titles
		"-map_metadata:g", "-1", "-map_metadata:s", "-1", "-map_chapters", strconv.Itoa(chapters), "-c:v", "copy", "-c:a", "copy")
	args = append(args, of...)
	args = append(args, "-metadata", "title="+p.heading, "-default_mode", "passthrough",
		// The header says how long the file runs: a stream can't be told it
		// afterwards.
		"-t", strconv.FormatFloat(p.seconds+slack, 'f', 3, 64), "-f", "matroska", "pipe:1")

	cmd := exec.CommandContext(ctx, p.tool, args...)
	cmd.ExtraFiles = pipes
	said := &tail{}
	cmd.Stderr = said
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	defer func() {
		if cmd.ProcessState == nil { // a panic on the way: the process is not left
			cancel()
			_ = cmd.Wait()
		}
	}()
	for _, f := range pipes {
		f.Close() // the process has its own
	}
	var (
		feeding sync.WaitGroup
		mu      sync.Mutex
		broken  error
	)
	for i, t := range feeds {
		startFeed(&feeding, writers[i], t, func(err error) {
			mu.Lock()
			if broken == nil {
				broken = err
			}
			mu.Unlock()
			cancel() // before the pipe closes: a cut input is no whole one
		})
	}
	_, copied := io.Copy(&writeErrors{out}, stdout)
	if copied != nil {
		cancel()
	}
	waited := cmd.Wait()
	feeding.Wait()
	var write *WriteError
	switch {
	case errors.As(copied, &write):
		return write
	case broken != nil:
		return broken
	case waited != nil:
		return fmt.Errorf("%w: %s", waited, said)
	case copied != nil:
		return copied
	}
	if now, err := storage.Stat(p.record); err != nil || !os.SameFile(p.recorded, now) || !now.ModTime().Equal(p.recorded.ModTime()) {
		return errors.New("the package was replaced while it was joined")
	}
	return nil
}

type writeErrors struct{ w io.Writer }

func (w *writeErrors) Write(b []byte) (int, error) {
	n, err := w.w.Write(b)
	if err != nil {
		err = &WriteError{err}
	}
	return n, err
}

// startFeed feeds the rendition t to w and closes it, on a goroutine of its own;
// fail takes why it could not, a panic among the reasons.
func startFeed(feeding *sync.WaitGroup, w io.WriteCloser, t track, fail func(error)) {
	feeding.Add(1)
	go func() {
		defer feeding.Done()
		defer w.Close()
		if err := guarded(func() error { return feed(w, t) }); err != nil {
			fail(err)
		}
	}()
}

// feed writes the files of the rendition t to w, each checked to be what it was
// when the join began and to hold whole boxes of an MP4, a segment its samples
// too. A reader that stops reading is no error of the package's.
func feed(w io.Writer, t track) error {
	for _, part := range t.parts {
		b, err := part.read()
		if err != nil {
			return err
		}
		if !whole(b, !part.init) {
			return fmt.Errorf("%s is not whole", part.path)
		}
		if _, err := w.Write(b); err != nil {
			if errors.Is(err, syscall.EPIPE) {
				return nil
			}
			return err
		}
	}
	return nil
}

// read reads what goes in of the part's file, its range alone where it has one.
func (p part) read() ([]byte, error) {
	f, err := storage.Open(p.path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if fi.Size() != p.size {
		return nil, fmt.Errorf("%s changed while the file was joined", p.path)
	}
	offset, n := int64(0), p.size
	if p.take > 0 {
		offset, n = p.offset, p.take
	}
	b := make([]byte, n)
	if _, err := f.ReadAt(b, offset); err != nil {
		return nil, err
	}
	return b, nil
}

// whole reports whether b is a row of whole boxes of an MP4 and, for a media
// segment, holds samples: an mdat, and one after its last moof, so that a
// segment cut where a box ends is not taken for whole.
func whole(b []byte, segment bool) bool {
	var samples, waiting bool
	for len(b) > 0 {
		if len(b) < 8 {
			return false
		}
		size := uint64(binary.BigEndian.Uint32(b))
		switch size {
		case 0:
			size = uint64(len(b)) // to the end
		case 1:
			if len(b) < 16 {
				return false
			}
			size = binary.BigEndian.Uint64(b[8:])
		}
		if size < 8 || size > uint64(len(b)) {
			return false
		}
		switch string(b[4:8]) {
		case "moof":
			waiting = true
		case "mdat":
			samples, waiting = true, false
		}
		b = b[size:]
	}
	return !segment || samples && !waiting
}

// chapterFile is the chapters as ffmpeg's metadata format writes them.
func chapterFile(chapters []chapter) []byte {
	escape := strings.NewReplacer(`\`, `\\`, "=", `\=`, ";", `\;`, "#", `\#`, "\n", "\\\n", "\r", " ")
	var b strings.Builder
	b.WriteString(";FFMETADATA1\n")
	for _, c := range chapters {
		fmt.Fprintf(&b, "[CHAPTER]\nTIMEBASE=1/1000\nSTART=%d\nEND=%d\ntitle=%s\n", c.start, c.end, escape.Replace(c.title))
	}
	return []byte(b.String())
}

// tail keeps the end of what ffmpeg said.
type tail struct{ b []byte }

func (t *tail) Write(b []byte) (int, error) {
	t.b = append(t.b, b...)
	if len(t.b) > 2000 {
		t.b = t.b[len(t.b)-2000:]
	}
	return len(b), nil
}

func (t *tail) String() string { return strings.TrimSpace(string(t.b)) }
