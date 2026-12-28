package config

import (
	"errors"
	"maps"
	"os"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/storage"
)

// environment sets what is given and has none of the other settings of places.
func environment(t *testing.T, given map[string]string) {
	t.Helper()
	for _, name := range []string{"MEDIA_VOLUMES", "LIBRARY_VOLUMES", "SCANNER_NFS_ROOT", "PACKAGES_ROOT", "LIBRARY_ROOT", "WORK_ROOT",
		"ARRIVALS_ROOT", "EXTRAS_ROOT"} {
		t.Setenv(name, given[name]) // put back after the test
		if _, ok := given[name]; !ok {
			if err := os.Unsetenv(name); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// The table is MEDIA_VOLUMES, or without it what the settings of before say:
// where the media volume always was, and LIBRARY_VOLUMES.
func TestL_C37_TheTableOfTheVolumes(t *testing.T) {
	for _, c := range []struct {
		name  string
		given map[string]string
		want  map[string]string
		says  string // the error's
	}{
		{"nothing said", nil, map[string]string{"media": "/var/lib/katalog"}, ""},
		{"LIBRARY_VOLUMES alone", map[string]string{"LIBRARY_VOLUMES": "archive=/mnt/archive"},
			map[string]string{"media": "/var/lib/katalog", "archive": "/mnt/archive"}, ""},
		{"MEDIA_VOLUMES", map[string]string{"MEDIA_VOLUMES": "media=/srv/a,fast=/srv/b"},
			map[string]string{"media": "/srv/a", "fast": "/srv/b"}, ""},
		{"both, the same", map[string]string{"MEDIA_VOLUMES": "media=/srv/a,fast=/srv/b", "LIBRARY_VOLUMES": "fast=/srv/b"},
			map[string]string{"media": "/srv/a", "fast": "/srv/b"}, ""},
		{"both, one missing", map[string]string{"MEDIA_VOLUMES": "media=/srv/a", "LIBRARY_VOLUMES": "fast=/srv/b"}, nil,
			"LIBRARY_VOLUMES names the volume fast, MEDIA_VOLUMES does not"},
		{"both, elsewhere", map[string]string{"MEDIA_VOLUMES": "media=/srv/a,fast=/srv/c", "LIBRARY_VOLUMES": "fast=/srv/b"}, nil,
			"the volume fast lies at /srv/b by LIBRARY_VOLUMES and at /srv/c by MEDIA_VOLUMES"},
		{"without media", map[string]string{"MEDIA_VOLUMES": "fast=/srv/b"}, nil, "the volume media is missing"},
		{"set to nothing", map[string]string{"MEDIA_VOLUMES": ""}, nil, "MEDIA_VOLUMES"},
		{"a place in another", map[string]string{"MEDIA_VOLUMES": "media=/srv/a,fast=/srv/a/b"}, nil, "MEDIA_VOLUMES"},
		{"a volume in the media volume", map[string]string{"LIBRARY_VOLUMES": "fast=/var/lib/katalog/fast"}, nil, "LIBRARY_VOLUMES"},
	} {
		t.Run(c.name, func(t *testing.T) {
			environment(t, c.given)
			cfg, err := Load()
			if c.says != "" {
				if err == nil || !strings.Contains(err.Error(), c.says) {
					t.Fatalf("%v, want %q", err, c.says)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			table, err := cfg.FileNames()
			if err != nil || !maps.Equal(table.Places(), c.want) {
				t.Errorf("%v, %v, want %v", table.Places(), err, c.want)
			}
		})
	}
}

// With MEDIA_VOLUMES the roots nobody set lie on the media volume where it is.
func TestL_C37_TheRootsFollowTheMediaVolume(t *testing.T) {
	environment(t, map[string]string{"MEDIA_VOLUMES": "media=/srv/a"})
	cfg, err := Load()
	if err != nil || cfg.Share != "/srv/a" || cfg.NFSRoot != "/srv/a/media" || cfg.PackagesRoot != "/srv/a/packages" {
		t.Errorf("%q %q %q, %v", cfg.Share, cfg.NFSRoot, cfg.PackagesRoot, err)
	}
	environment(t, nil)
	cfg, err = Load()
	if err != nil || cfg.Share != "/var/lib/katalog" || cfg.NFSRoot != "/var/lib/katalog/media" || cfg.PackagesRoot != "/var/lib/katalog/packages" {
		t.Errorf("as before: %q %q %q, %v", cfg.Share, cfg.NFSRoot, cfg.PackagesRoot, err)
	}
}

// A root in no volume's place leaves the files without names, and the reason
// names it.
func TestL_C37_ARootOutsideEveryVolume(t *testing.T) {
	for _, name := range []string{"SCANNER_NFS_ROOT", "PACKAGES_ROOT", "LIBRARY_ROOT", "WORK_ROOT", "ARRIVALS_ROOT", "EXTRAS_ROOT"} {
		environment(t, map[string]string{name: "/mnt/elsewhere"})
		cfg, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cfg.FileNames(); err == nil || !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), "/mnt/elsewhere") {
			t.Errorf("%s: %v", name, err)
		}
		environment(t, map[string]string{name: "/mnt/elsewhere", "MEDIA_VOLUMES": "media=/var/lib/katalog,other=/mnt/elsewhere"})
		if cfg, err = Load(); err != nil {
			t.Fatal(err)
		}
		if _, err := cfg.FileNames(); err != nil {
			t.Errorf("%s with a volume there: %v", name, err)
		}
	}
}

// What a report says of a file is a full path, kept as it is, or a name; what is
// neither, or names a volume that is not here, is refused and never another path.
func TestL_C39_EitherFormIsAFullPathHere(t *testing.T) {
	cfg := Config{Share: "/srv/a", LibraryVolumes: map[string]string{"fast": "/srv/b"}}
	for _, c := range []struct{ value, full, typed, code string }{
		{value: "/srv/a/movies/x.mkv", full: "/srv/a/movies/x.mkv", typed: "/srv/a/movies/x.mkv"},
		{value: "/anywhere/../x.mkv", full: "/anywhere/../x.mkv", typed: "/anywhere/../x.mkv"},
		{value: " /srv/a/x.mkv ", full: " /srv/a/x.mkv ", typed: "/srv/a/x.mkv"},
		{value: "", full: "", typed: ""},
		{value: "  ", full: "  ", typed: ""},
		{value: "media:/movies/x.mkv", full: "/srv/a/movies/x.mkv", typed: "/srv/a/movies/x.mkv"},
		{value: "fast:/movies/x.mkv", full: "/srv/b/movies/x.mkv", typed: "/srv/b/movies/x.mkv"},
		{value: "media:/A Film: it's (2010) ", full: "/srv/a/A Film: it's (2010) ", typed: "/srv/a/A Film: it's (2010) "},
		{value: "slow:/movies/x.mkv", code: storage.RefusedVolumeUnknown},
		{value: "movies/x.mkv", code: storage.RefusedFileName},
		{value: "media:movies/x.mkv", code: storage.RefusedFileName},
		{value: "media:/../b/x.mkv", code: storage.RefusedFileName},
		{value: " media:/x.mkv", code: storage.RefusedFileName},
		{value: "Media:/x.mkv", code: storage.RefusedFileName},
		{value: "media:/a\x00b", code: storage.RefusedFileName},
	} {
		for _, turn := range []struct {
			by   string
			to   func(string) (string, error)
			want string
		}{{"FullPath", cfg.FullPath, c.full}, {"FilePath", cfg.FilePath, c.typed}} {
			got, err := turn.to(c.value)
			var no *storage.Refused
			switch {
			case c.code == "" && (err != nil || got != turn.want):
				t.Errorf("%s(%q): %q, %v, want %q", turn.by, c.value, got, err, turn.want)
			case c.code != "" && (!errors.As(err, &no) || no.Code != c.code || got != ""):
				t.Errorf("%s(%q): %q, %v, want %s", turn.by, c.value, got, err, c.code)
			}
		}
	}
}
