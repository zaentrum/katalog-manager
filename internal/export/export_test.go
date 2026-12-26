package export

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
)

// L.C17: the characters a file's name may not hold and control characters
// become a space, runs of spaces one, and the name is cut to 200 bytes, no
// character in half.
func TestL_C17_AFileName(t *testing.T) {
	for in, want := range map[string]string{
		`A/B\C:D*E?F"G<H>I|J`:          "A B C D E F G H I J",
		" one\x00\ttwo\n\n  three ":    "one two three",
		strings.Repeat("a", 250):       strings.Repeat("a", 200),
		strings.Repeat("é", 150):       strings.Repeat("é", 100),
		"a" + strings.Repeat("é", 150): "a" + strings.Repeat("é", 99),
	} {
		if got := FileName(in); got != want || !utf8.ValidString(got) || len(got) > 200 {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// box is a box of an MP4.
func box(kind, body string) string {
	b := binary.BigEndian.AppendUint32(nil, uint32(8+len(body)))
	return string(b) + kind + body
}

func rendition(t *testing.T, playlist string, files map[string]string) (string, []part, error) {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "v0"), 0o755); err != nil {
		t.Fatal(err)
	}
	files["playlist.m3u8"] = playlist
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(root, "v0", name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	parts, _, err := (&Plan{}).playlist(root, "v0")
	return root, parts, err
}

// L.C17: a byte range that is none of the file's is refused before the join,
// whatever its numbers are: it must never panic a goroutine of the service.
func TestL_C17_AByteRangeThatIsNone(t *testing.T) {
	one := box("moov", "init") + box("moof", "a") + box("mdat", "samples")
	for _, bad := range []string{"10@-5", "-1@0", "0@0", "x@0", "10@x", "10@", "", "10@9223372036854775807",
		"9223372036854775807@10", "99999999999999999999@0", "1000@0", "10@1000"} {
		if _, _, err := byteRange(bad, 0); err == nil && bad != "1000@0" && bad != "10@1000" {
			t.Errorf("%q is read as a byte range", bad)
		}
		for _, playlist := range []string{
			"#EXT-X-MAP:URI=\"one\"\n#EXTINF:1,\n#EXT-X-BYTERANGE:" + bad + "\none\n#EXT-X-ENDLIST\n",
			"#EXT-X-MAP:URI=\"one\",BYTERANGE=\"" + bad + "\"\n#EXTINF:1,\none\n#EXT-X-ENDLIST\n",
		} {
			if _, parts, err := rendition(t, playlist, map[string]string{"one": one}); err == nil {
				t.Errorf("%q: taken as %+v", bad, parts)
			}
		}
	}
}

// L.C17: a range without an offset follows the last one, which there has to be.
func TestL_C17_AByteRangeWithoutAnOffsetNeedsOneBefore(t *testing.T) {
	if _, _, err := rendition(t, "#EXT-X-MAP:URI=\"one\"\n#EXTINF:1,\n#EXT-X-BYTERANGE:8\none\n#EXT-X-ENDLIST\n",
		map[string]string{"one": box("moov", "init")}); err == nil {
		t.Error("taken")
	}
}

// L.C17: of a rendition in byte ranges of one file, each range is read, not the
// whole file for each.
func TestL_C17_ByteRangesAreReadAlone(t *testing.T) {
	init, segment := box("moov", "init"), box("moof", "a")+box("mdat", "samples")
	playlist := "#EXT-X-MAP:URI=\"one\",BYTERANGE=\"" + itoa(len(init)) + "@0\"\n" +
		"#EXTINF:1,\n#EXT-X-BYTERANGE:" + itoa(len(segment)) + "@" + itoa(len(init)) + "\none\n" +
		strings.Repeat("#EXTINF:1,\n#EXT-X-BYTERANGE:"+itoa(len(segment))+"\none\n", 7) + "#EXT-X-ENDLIST\n"
	root, _, err := rendition(t, playlist, map[string]string{"one": init + strings.Repeat(segment, 8)})
	if err != nil {
		t.Fatal(err)
	}
	// the file holds much more behind the ranges
	if err := os.Truncate(filepath.Join(root, "v0", "one"), 64<<20); err != nil {
		t.Fatal(err)
	}
	parts, _, err := (&Plan{}).playlist(root, "v0")
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	if err := feed(&out, track{parts: parts}); err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&after)
	if out.String() != init+strings.Repeat(segment, 8) {
		t.Errorf("fed %q", out.String())
	}
	if n := after.TotalAlloc - before.TotalAlloc; n > 8<<20 {
		t.Errorf("%d bytes were allocated to feed %d", n, out.Len())
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

// L.C17: a segment without its samples is not whole, though every box of it is.
func TestL_C17_ASegmentHoldsItsSamples(t *testing.T) {
	moof, mdat := box("moof", "a"), box("mdat", "samples")
	for b, want := range map[string]bool{
		box("styp", "x") + moof + mdat: true, moof + mdat + moof + mdat: true,
		moof: false, box("styp", "x"): false, moof + mdat + moof: false, moof + mdat[:len(mdat)-1]: false, "": false,
	} {
		if got := whole([]byte(b), true); got != want {
			t.Errorf("%q: whole %v", b, got)
		}
	}
}

type panics struct{}

func (panics) Write([]byte) (int, error) { panic("a writer that panics") }
func (panics) Close() error              { return nil }

// L.C17: a panic while a rendition is fed, or anywhere in a join, is an error
// of that join: it does not take the service down.
func TestL_C17_APanicEndsTheJoinAlone(t *testing.T) {
	file := filepath.Join(t.TempDir(), "init.mp4")
	if err := os.WriteFile(file, []byte(box("moov", "init")), 0o644); err != nil {
		t.Fatal(err)
	}
	var feeding sync.WaitGroup
	failed := make(chan error, 1)
	startFeed(&feeding, panics{}, track{parts: []part{{path: file, size: 12, init: true}}}, func(err error) { failed <- err })
	feeding.Wait()
	select {
	case err := <-failed:
		if !strings.Contains(err.Error(), "panicked") {
			t.Error(err)
		}
	default:
		t.Error("the panic was not told")
	}
	var none *Plan
	if err := none.Join(context.Background(), io.Discard); err == nil || !strings.Contains(err.Error(), "panicked") {
		t.Errorf("a join that panics: %v", err)
	}
}
