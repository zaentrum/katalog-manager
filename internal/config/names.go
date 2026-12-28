package config

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/zaentrum/katalog-manager/internal/names"
	"github.com/zaentrum/katalog-manager/internal/storage"
)

// How a file is named to the other services (L.C37, L.C38): by its volume and
// the path on it, media:/movies/…, as every service mounts the volumes where it
// likes. The records keep full paths; a name is written where an answer leaves
// for who asks for names, and read where a report comes in.

// defaultShare is where the media volume lies when the environment says nothing.
const defaultShare = "/var/lib/katalog"

// mountTable reads where the volumes are mounted: MEDIA_VOLUMES
// ("media=/var/lib/katalog,fast=/var/lib/katalog-volumes/fast"), or without it
// the media volume at its default place and what LIBRARY_VOLUMES names. Where
// both are set, no volume of LIBRARY_VOLUMES may be missing in MEDIA_VOLUMES or
// lie elsewhere there. It answers the media volume's place and the further
// volumes, of a table the rule takes: no place inside another.
func mountTable() (share string, further map[string]string, err error) {
	further, err = libraryVolumes(env("LIBRARY_VOLUMES"))
	if err != nil {
		return "", nil, err
	}
	value, set := os.LookupEnv("MEDIA_VOLUMES")
	if !set {
		if _, err := tableOf(defaultShare, further); err != nil {
			return "", nil, fmt.Errorf("LIBRARY_VOLUMES: %w", err)
		}
		return defaultShare, further, nil
	}
	table, err := names.ParseTable(value)
	if err != nil {
		return "", nil, fmt.Errorf("MEDIA_VOLUMES: %s", strings.TrimPrefix(err.Error(), "MEDIA_VOLUMES: "))
	}
	places := table.Places()
	share, ok := places[mediaVolume]
	if !ok {
		return "", nil, fmt.Errorf("MEDIA_VOLUMES: the volume %s is missing", mediaVolume)
	}
	delete(places, mediaVolume)
	for _, volume := range slices.Sorted(maps.Keys(further)) {
		switch at, ok := places[volume]; {
		case !ok:
			return "", nil, fmt.Errorf("LIBRARY_VOLUMES names the volume %s, MEDIA_VOLUMES does not", volume)
		case at != further[volume]:
			return "", nil, fmt.Errorf("the volume %s lies at %s by LIBRARY_VOLUMES and at %s by MEDIA_VOLUMES", volume, further[volume], at)
		}
	}
	return share, places, nil
}

func tableOf(share string, further map[string]string) (names.Table, error) {
	places := maps.Clone(further)
	if places == nil {
		places = map[string]string{}
	}
	places[mediaVolume] = share
	return names.NewTable(places)
}

// Table is where each volume is mounted in this container.
func (c Config) Table() (names.Table, error) {
	return tableOf(filepath.Clean(c.Share), c.LibraryVolumes)
}

// FileNames is the table the files are named by. Its error says why they have no
// names: a root the environment sets lies outside every volume, so what lies in
// it could not be named. The service keeps to full paths with everybody then.
func (c Config) FileNames() (names.Table, error) {
	table, err := c.Table()
	if err != nil {
		return names.Table{}, err
	}
	for _, root := range []struct{ setting, path string }{
		{"SCANNER_NFS_ROOT", c.NFSRoot}, {"PACKAGES_ROOT", c.PackagesRoot}, {"LIBRARY_ROOT", c.LibraryRoot},
		{"WORK_ROOT", c.WorkRoot}, {"ARRIVALS_ROOT", c.ArrivalsRoot}, {"EXTRAS_ROOT", c.ExtrasRoot},
	} {
		if root.path == "" {
			continue
		}
		if _, err := table.Name(filepath.Clean(root.path)); err != nil {
			return names.Table{}, fmt.Errorf("%s is %s, which lies in the place of no volume", root.setting, root.path)
		}
	}
	return table, nil
}

// NameOf is the name of what lies at the full path, volume:/path, whoever asks:
// "" for what lies on no volume, and while the volumes give the files no names
// (FileNames).
func (c Config) NameOf(path string) string {
	table, err := c.FileNames()
	if err != nil {
		return ""
	}
	name, err := table.Name(filepath.Clean(path))
	if err != nil {
		return ""
	}
	return name
}

// FilePath is FullPath of a value somebody typed: the blanks around a full path
// are not of it. Those around a name are, as in a file's own.
func (c Config) FilePath(value string) (string, error) {
	if isPath(value) {
		return strings.TrimSpace(value), nil
	}
	return c.FullPath(value)
}

// isPath is whether value is a full path, or nothing.
func isPath(value string) bool {
	text := strings.TrimSpace(value)
	return text == "" || strings.HasPrefix(text, "/")
}

// FullPath is the path in this container of the file value names, in either
// form: a full path is answered as it is, blanks around it and all, and so is a
// value with nothing in it; anything else has to be a name, exact to the byte. A
// name that says no path is refused (*storage.Refused: FILE_NAME, or
// VOLUME_UNKNOWN), and never answered as a file that is not there.
func (c Config) FullPath(value string) (string, error) {
	if isPath(value) {
		return value, nil
	}
	if _, err := names.IsName(value); err != nil {
		return "", storage.Refuse(storage.RefusedFileName)
	}
	table, err := c.Table()
	if err != nil {
		return "", storage.Refuse(storage.RefusedVolumeUnknown)
	}
	path, err := table.Path(value)
	var no *names.Error
	switch {
	case err == nil:
		return path, nil
	case errors.As(err, &no) && no.Answer == names.NotMounted:
		return "", storage.Refuse(storage.RefusedVolumeUnknown)
	}
	return "", storage.Refuse(storage.RefusedFileName)
}
