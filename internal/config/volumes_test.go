package config

import (
	"maps"
	"strings"
	"testing"
)

// Change L.C4 of the specification: the further volumes, their names and
// where they are mounted.

func TestLC4LibraryVolumes(t *testing.T) {
	long := "a" + strings.Repeat("b", 29)
	for v, want := range map[string]map[string]string{
		"":  {},
		" ": {},
		"archive=/var/lib/katalog-volumes/archive":    {"archive": "/var/lib/katalog-volumes/archive"},
		" archive=/v/archive/ , films-2=/v/films-2 ,": {"archive": "/v/archive", "films-2": "/v/films-2"},
		long + "=/v/x,b-=/v/b-":                       {long: "/v/x", "b-": "/v/b-"},
	} {
		t.Setenv("LIBRARY_VOLUMES", v)
		if cfg, err := Load(); err != nil || !maps.Equal(cfg.LibraryVolumes, want) {
			t.Errorf("LIBRARY_VOLUMES=%q: %v, %v; want %v", v, cfg.LibraryVolumes, err, want)
		}
	}
	for _, v := range []string{
		"archive", "archive=", "archive=v/archive", "archive=/", "archive=/v/..", "archive=/v/a,archive=/v/b",
		"=/v/x", "media=/v/media", "Archive=/v/x", "2films=/v/x", "-a=/v/x", "a_b=/v/x", "..=/v/x", "a/b=/v/x", "a =/v/x", long + "c=/v/x",
	} {
		t.Setenv("LIBRARY_VOLUMES", v)
		if cfg, err := Load(); err == nil || !strings.HasPrefix(err.Error(), "LIBRARY_VOLUMES: ") {
			t.Errorf("LIBRARY_VOLUMES=%q is taken as %v, %v", v, cfg.LibraryVolumes, err)
		}
	}
}

func TestLC4AFolderLiesInItsVolume(t *testing.T) {
	c := Config{Share: "/share", LibraryVolumes: map[string]string{"archive": "/volumes/archive"}}
	for _, tc := range [][3]string{
		{"media", "/media/films", "/share/media/films"},
		{"archive", "/films", "/volumes/archive/films"},
		{"archive", "films/", "/volumes/archive/films"},
		{"archive", "/", "/volumes/archive"},
		{"archive", "/../../etc", "/volumes/archive/etc"},
		{"archive", "/films/../../archive-2", "/volumes/archive/archive-2"},
		{"other", "/films", ""},
		{"", "/films", ""},
	} {
		if got := c.VolumeFolder(tc[0], tc[1]); got != tc[2] {
			t.Errorf("%s:%s lies at %q, want %q", tc[0], tc[1], got, tc[2])
		}
	}
	if got := (Config{}).VolumeFolder("media", "/films"); got != "" {
		t.Errorf("without a share the media volume lies at %q", got)
	}
}
