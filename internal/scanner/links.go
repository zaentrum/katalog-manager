package scanner

import (
	"context"
	"fmt"
	"io/fs"
	"log"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/zaentrum/katalog-manager/internal/store"
)

// A file with more than one name (hard links) takes its room once. A scan
// records of each such name which file it is (store.FileLink), so that the
// sum of what the library takes counts it once (migration 064). It reads no
// file and no folder for it beyond what the walk reads anyway.

// linkRecorder records the names a walk meets.
type linkRecorder struct {
	s *Scanner
	// known are the names recorded already, read at the first file; nil with
	// off: the catalog can't keep them.
	known map[string]store.FileLink
	off   bool
}

func (s *Scanner) linkRecorder() *linkRecorder { return &linkRecorder{s: s} }

// see records the video or audio file d at path when it has more than one
// name, or was recorded with one: a name recorded keeps its row, which says
// what the name is now.
func (r *linkRecorder) see(ctx context.Context, path string, d fs.DirEntry) {
	ext := strings.ToLower(filepath.Ext(d.Name()))
	if r.off || strings.HasPrefix(d.Name(), ".") || !d.Type().IsRegular() || !videoExts[ext] && !audioExts[ext] {
		return
	}
	if r.known == nil && !r.read(ctx) {
		return
	}
	info, err := d.Info()
	if err != nil {
		return
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	was, recorded := r.known[abs]
	if st.Nlink < 2 && !recorded {
		return
	}
	now := store.FileLink{Path: abs, File: fmt.Sprintf("%d:%d", st.Dev, st.Ino), SizeBytes: info.Size()}
	if recorded && was == now {
		return
	}
	if err := r.s.st.PutFileLink(ctx, now); err != nil {
		log.Printf("scanner: which file %s is could not be recorded: %v", abs, err)
		return
	}
	r.known[abs] = now
}

// read reads the names recorded, and says whether there is where to record.
func (r *linkRecorder) read(ctx context.Context) bool {
	ready, err := r.s.st.FileLinksReady(ctx)
	if err == nil && ready {
		r.known, err = r.s.st.FileLinks(ctx)
	}
	if err != nil {
		log.Printf("scanner: the names of files with several could not be read, so this scan records none: %v", err)
	}
	r.off = err != nil || !ready
	return !r.off
}
