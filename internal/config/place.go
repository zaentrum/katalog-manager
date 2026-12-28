package config

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"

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
	under := func(root string) bool {
		rest, found := strings.CutPrefix(path, strings.TrimSuffix(root, "/"))
		if !found || rest != "" && rest[0] != '/' {
			return false
		}
		within = strings.TrimPrefix(rest, "/")
		return true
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
// the volume's name and the path within it.
func (c Config) InText(text string, write func(volume, within string) string) string {
	if !strings.Contains(text, "/") {
		return text
	}
	// the folder of a mount, alone or with what follows it: a name that only
	// begins like it is another folder
	replace := func(root string, volume func(found []string) string) {
		re := regexp.MustCompile(root + `(/|[^A-Za-z0-9_./-]|\.(?:\s|$)|$)`)
		text = re.ReplaceAllStringFunc(text, func(found string) string {
			parts := re.FindStringSubmatch(found)
			after := parts[len(parts)-1]
			if after == "/" {
				after = ""
			}
			return write(volume(parts), "") + after
		})
	}
	for _, m := range c.mounts() {
		replace(regexp.QuoteMeta(m.root), func([]string) string { return m.volume })
	}
	replace(regexp.QuoteMeta(volumesFolder+"/")+`([a-z][a-z0-9-]*)`, func(found []string) string { return found[1] })
	return text
}
