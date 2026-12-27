package config

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
)

// mediaVolume is the name of the first volume, the media claim, which lies at
// Share; no further volume has it.
const mediaVolume = "media"

// volumeName is the rule of a further volume's name: 1 to 30 lowercase
// letters, digits and hyphens, the first a letter.
var volumeName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,29}$`)

// libraryVolumes reads LIBRARY_VOLUMES, the further volumes the libraries'
// folders may lie on, each its name and where it is mounted:
// "archive=/var/lib/katalog-volumes/archive,films=/var/lib/katalog-volumes/films".
// None when unset.
func libraryVolumes(v string) (map[string]string, error) {
	out := map[string]string{}
	for _, tok := range strings.Split(v, ",") {
		if tok = strings.TrimSpace(tok); tok == "" {
			continue
		}
		name, path, _ := strings.Cut(tok, "=")
		switch {
		case !volumeName.MatchString(name) || name == mediaVolume:
			return nil, fmt.Errorf("LIBRARY_VOLUMES: %q names no volume: a name is 1 to 30 lowercase letters, digits and hyphens, "+
				"starts with a letter and is not %s, as archive=/var/lib/katalog-volumes/archive", tok, mediaVolume)
		case !filepath.IsAbs(path) || filepath.Clean(path) == "/":
			return nil, fmt.Errorf("LIBRARY_VOLUMES: %q: the volume %s has no folder it is mounted at, "+
				"as archive=/var/lib/katalog-volumes/archive", tok, name)
		case out[name] != "":
			return nil, fmt.Errorf("LIBRARY_VOLUMES: the volume %s is named twice", name)
		}
		out[name] = filepath.Clean(path)
	}
	return out, nil
}

// volumesFolder is where the platform mounts the further volumes, each at its
// name.
const volumesFolder = "/var/lib/katalog-volumes"

// VolumeRoot is the folder the further volume of the name is mounted at, or
// would be if it were: it never names a folder of another volume.
func (c Config) VolumeRoot(volume string) string {
	if root := c.LibraryVolumes[volume]; root != "" {
		return root
	}
	return filepath.Join(volumesFolder, filepath.Join("/", volume))
}

// VolumeFolder is the directory of the folder path of the volume, by its name:
// the media volume at Share, a further one where LIBRARY_VOLUMES says it is
// mounted. It is the volume's own folder or inside it, whatever the path says;
// "" for a volume that is not mounted.
func (c Config) VolumeFolder(volume, path string) string {
	root := c.LibraryVolumes[volume]
	if volume == mediaVolume {
		root = c.Share
	}
	if root == "" {
		return ""
	}
	return filepath.Join(root, filepath.Join("/", path))
}
