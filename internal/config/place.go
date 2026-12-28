package config

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/zaentrum/katalog-manager/internal/names"
	"github.com/zaentrum/katalog-manager/internal/storage"
)

// A path the catalog keeps is the one inside its own container. Whoever is
// shown a file is told the volume it lies on, by the name its storage and the
// libraries' folders have, and its path within that volume (K.C39).

// mount is a volume and a folder it is mounted at.
type mount struct{ volume, root string }

// mounts are the volumes of the catalog, the longest folder first.
func (c Config) mounts() []mount {
	var out []mount
	add := func(volume, root string) {
		if root != "" {
			out = append(out, mount{volume, filepath.Clean(root)})
		}
	}
	add(mediaVolume, c.Share)
	for volume, root := range c.LibraryVolumes {
		add(volume, root)
	}
	slices.SortFunc(out, func(a, b mount) int { return len(b.root) - len(a.root) })
	return out
}

// OnVolume is the volume the file at path lies on and its path there, without a
// leading slash, "" for the volume's top; ok is false for one on no volume. It
// is read off the path, so a volume that is away keeps its name. Only a path
// that no mount's folder holds as written has the links above those followed, as
// a file found by its real path lies on the volume too.
func (c Config) OnVolume(path string) (volume, within string, ok bool) {
	if !filepath.IsAbs(path) {
		return "", "", false
	}
	path = filepath.Clean(path)
	mounts := c.mounts()
	// the rule files are named by to the other services, whole parts
	under := func(root string) (in bool) {
		within, in = names.Within(root, path)
		return in
	}
	for _, m := range mounts {
		if under(m.root) {
			return m.volume, within, true
		}
	}
	// a further volume that is not mounted: the folder it would lie in
	if rest, found := strings.CutPrefix(path, volumesFolder+"/"); found {
		volume, within, _ = strings.Cut(rest, "/")
		return volume, within, true
	}
	for _, m := range mounts {
		if real, err := storage.EvalSymlinks(m.root); err == nil && under(real) {
			return m.volume, within, true
		}
	}
	return "", "", false
}

// InText is a sentence with each path of a volume in it written by write, from
// the volume's name and the path within it. A mount's folder is one only where
// no path goes on before it or after it: not within a longer path or an address,
// and not where a name only begins like it.
func (c Config) InText(text string, write func(volume, within string) string) string {
	if !strings.Contains(text, "/") {
		return text
	}
	// name reads the volume's name from what follows root, and says how long
	// it is
	replace := func(root string, name func(rest string) (volume string, n int)) {
		var out strings.Builder
		done := 0
		for from := 0; ; {
			i := strings.Index(text[from:], root)
			if i < 0 {
				break
			}
			at := from + i
			from = at + 1
			if before, size := utf8.DecodeLastRuneInString(text[:at]); size > 0 && inAPath(before) {
				continue
			}
			volume, n := name(text[at+len(root):])
			end := at + len(root) + n
			rest := text[end:]
			next, _ := utf8.DecodeRuneInString(rest)
			switch {
			case volume == "":
				continue
			case strings.HasPrefix(rest, "/"):
				end++
			case rest == "" || !inAPath(next):
			case next == '.' && (len(rest) == 1 || unicode.IsSpace(rune(rest[1]))):
				// the full stop of the sentence
			default:
				continue
			}
			out.WriteString(text[done:at])
			out.WriteString(write(volume, ""))
			done, from = end, end
		}
		out.WriteString(text[done:])
		text = out.String()
	}
	for _, m := range c.mounts() {
		replace(m.root, func(string) (string, int) { return m.volume, 0 })
	}
	replace(volumesFolder+"/", func(rest string) (string, int) {
		name := namedFirst.FindString(rest)
		return name, len(name)
	})
	// A folder said by its path and its name is said by the name once.
	return storage.SaidOnce(text)
}

var namedFirst = regexp.MustCompile(`^[a-z][a-z0-9-]*`)

// inAPath is whether a path goes on with r.
func inAPath(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("/.-_+~", r)
}
