package config

import (
	"os"
	"path/filepath"
	"testing"
)

func placed(c Config, path string) string {
	volume, within, ok := c.OnVolume(path)
	if !ok {
		return "none"
	}
	return volume + "|" + within
}

func TestK_C39_APathIsAVolumeAndAPathWithinIt(t *testing.T) {
	one := Config{Share: "/var/lib/katalog"}
	two := Config{Share: "/var/lib/katalog", LibraryVolumes: map[string]string{
		"archive": "/var/lib/katalog-volumes/archive", "inside": "/var/lib/katalog/inside"}}
	for _, c := range []struct {
		cfg        Config
		path, want string
	}{
		{one, "/var/lib/katalog/movies/3f/3f0c2a9e-5b41-4d7a-9c1e-8a2b4c6d0e11/versions/91ab7c34-2d58-4e0f-b6a1-5c3e9f7d2a40/original.mkv",
			"media|movies/3f/3f0c2a9e-5b41-4d7a-9c1e-8a2b4c6d0e11/versions/91ab7c34-2d58-4e0f-b6a1-5c3e9f7d2a40/original.mkv"},
		{one, "/var/lib/katalog", "media|"},
		{one, "/var/lib/katalog/media/../movies/x", "media|movies/x"},
		{two, "/var/lib/katalog-volumes/archive/films/x.mkv", "archive|films/x.mkv"},
		// the longest mount holds it
		{two, "/var/lib/katalog/inside/x.mkv", "inside|x.mkv"},
		// a volume that is not mounted keeps its name
		{one, "/var/lib/katalog-volumes/archive/films/x.mkv", "archive|films/x.mkv"},
		// on none: another folder that begins like the mount, and a relative path
		{one, "/var/lib/katalog-old/x.mkv", "none"},
		{one, "/srv/elsewhere/x.mkv", "none"},
		{one, "movies/x.mkv", "none"},
		{one, "", "none"},
	} {
		if got := placed(c.cfg, c.path); got != c.want {
			t.Errorf("%q: %s, want %s", c.path, got, c.want)
		}
	}
}

// A file recorded by its real path lies on the volume whose mount a link leads
// to.
func TestK_C39_ALinkAboveTheFolder(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir+"/real/movies", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir+"/real", dir+"/media"); err != nil {
		t.Fatal(err)
	}
	c := Config{Share: dir + "/media"}
	for path, want := range map[string]string{
		dir + "/media/movies/x.mkv": "media|movies/x.mkv",
		dir + "/real/movies/x.mkv":  "media|movies/x.mkv",
		dir + "/other/x.mkv":        "none",
	} {
		if got := placed(c, path); got != want {
			t.Errorf("%s: %s, want %s", path, got, want)
		}
	}
}

func TestK_C39_ThePathsInASentence(t *testing.T) {
	c := Config{Share: "/var/lib/katalog", LibraryVolumes: map[string]string{"archive": "/var/lib/katalog-volumes/archive"}}
	write := func(volume, within string) string { return volume + ":/" + within }
	for text, want := range map[string]string{
		"media: /var/lib/katalog/movies/a.mkv stays: permission denied":      "media: media:/movies/a.mkv stays: permission denied",
		"/var/lib/katalog-volumes/archive/x stays, /var/lib/katalog/y too":   "archive:/x stays, media:/y too",
		"no space left on /var/lib/katalog":                                  "no space left on media:/",
		"nothing below /var/lib/katalog.":                                    "nothing below media:/.",
		"open /var/lib/katalog: it is a folder":                              "open media:/: it is a folder",
		"the file of /var/lib/katalog-volumes/gone/films/x.mkv":              "the file of gone:/films/x.mkv",
		"/var/lib/katalog-old/x is another folder, /var/lib/katalog.bak too": "/var/lib/katalog-old/x is another folder, /var/lib/katalog.bak too",
		"3 of 4 titles": "3 of 4 titles",
		// within an address or a longer path it is not the mount
		"https://example.org/var/lib/katalog/x": "https://example.org/var/lib/katalog/x",
		"/mnt/backup/var/lib/katalog/x":         "/mnt/backup/var/lib/katalog/x",
		"/var/lib/katalog+old/x":                "/var/lib/katalog+old/x",
		"at /mnt/var/lib/katalog-volumes/a/x":   "at /mnt/var/lib/katalog-volumes/a/x",
		// after a bracket, a quote or a colon it is
		`("/var/lib/katalog/x"), path:/var/lib/katalog`: `("media:/x"), path:media:/`,
		"/var/lib/katalog /var/lib/katalog":             "media:/ media:/",
	} {
		if got := c.InText(text, write); got != want {
			t.Errorf("%q\n got  %q\n want %q", text, got, want)
		}
	}
}
