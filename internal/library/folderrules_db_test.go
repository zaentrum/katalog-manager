package library

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C5 of the specification: which folder a library may be given.

// rulesFixture is a media volume with the default folder media on it, a
// further volume archive, and the first library of movies, Movies.
type rulesFixture struct {
	st             *store.Store
	cfg            config.Config
	share, archive string
}

func newRules(t *testing.T, layout string, dirs ...string) *rulesFixture {
	t.Helper()
	top, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &rulesFixture{st: storetest.Open(t), share: filepath.Join(top, "share"), archive: filepath.Join(top, "archive")}
	f.cfg = config.Config{Share: f.share, NFSRoot: f.share + "/media", PackagesRoot: f.share + "/packages",
		LibraryVolumes: map[string]string{"archive": f.archive, "gone": top + "/gone"}}
	for _, d := range append([]string{"share/media", "share/packages/movies", "share/library/movies", "share/extras",
		"share/.work/incoming", "archive", "elsewhere/films"}, dirs...) {
		if err := os.MkdirAll(filepath.Join(top, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('layout', 'library.layout', $1)`, layout)
	if _, err := f.st.FirstLibrary(context.Background(), "movies"); err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_libraries (id, name, kind) VALUES ('kids', 'Kids', 'movies'), ('series', 'Series', 'shows')`)
	return f
}

func (f *rulesFixture) add(t *testing.T, library, volume, path string) {
	t.Helper()
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_libraryfolders (id, library_id, volume, path)
		VALUES (gen_random_uuid()::varchar, $1, $2, $3)`, library, volume, path)
}

// placed is where the rules put the folder in the library, "volume:path",
// "default", or the code it is refused with and what that names.
func (f *rulesFixture) placed(t *testing.T, library, volume, path string) string {
	t.Helper()
	all, err := f.st.Libraries(context.Background(), library)
	if err != nil || len(all) != 1 {
		t.Fatalf("the library %s: %d, %v", library, len(all), err)
	}
	p, err := NewFolderRules(f.cfg).Place(volume, path)(context.Background(), f.st.Pool(), all[0])
	var no *store.LibraryRefused
	switch {
	case errors.As(err, &no):
		if no.Unread {
			return no.Code + " " + no.What + " can't be read"
		}
		if no.Code == store.RefusedFolderNested {
			return no.Code + " " + no.What
		}
		return no.Code
	case err != nil:
		t.Fatal(err)
	case p.Default:
		return "default"
	}
	return p.Volume + ":" + p.Path
}

func link2(t *testing.T, to, at string) {
	t.Helper()
	if err := os.Symlink(to, at); err != nil {
		t.Fatal(err)
	}
}

func TestLC5TheRulesOfAFolder(t *testing.T) {
	f := newRules(t, "legacy", "share/kids/deep", "share/family/a/b", "share/family/z", "share/free", "share/.hidden/x",
		"share/media/good", "share/media/.tmp", "share/spaced ", "archive/films/new", "archive/kids", "share/.work/other")
	f.add(t, "kids", "media", "/kids")
	f.add(t, "kids", "media", "/family/a")
	f.add(t, "kids", "gone", "/films")
	link2(t, filepath.Join(f.share, "..", "elsewhere"), f.share+"/out")
	link2(t, "/nowhere/at/all", f.share+"/dangling")
	link2(t, f.share+"/media/good", f.share+"/shortcut")
	link2(t, f.share+"/packages", f.share+"/free/back")
	if err := os.WriteFile(f.share+"/file.mkv", []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ library, volume, path, want string }{
		{"kids", "media", "/free", "media:/free"},
		{"kids", "media", "free/", "media:/free"},
		{"kids", "media", "/media/good", "media:/media/good"},
		{"kids", "archive", "/films", "archive:/films"},
		{"kids", "archive", "/", "archive:/"},
		{"kids", "archive", "/kids", "archive:/kids"}, // the path of another volume's folder
		// A link inside the volume: the folder it leads to is the one kept.
		{"kids", "media", "/shortcut", "media:/media/good"},

		{"kids", "tapes", "/films", "VOLUME_UNKNOWN"},
		{"kids", "", "/films", "VOLUME_UNKNOWN"},
		{"kids", "gone", "/films", "FOLDER_NOT_FOUND"},
		{"kids", "media", "/none", "FOLDER_NOT_FOUND"},
		{"kids", "media", "/file.mkv", "FOLDER_NOT_FOUND"},
		{"kids", "media", "/dangling", "FOLDER_NOT_FOUND"},
		{"kids", "media", "/.hidden/x", "FOLDER_NOT_FOUND"},
		{"kids", "media", "/media/.tmp", "FOLDER_NOT_FOUND"},
		{"kids", "media", "/spaced ", "FOLDER_NOT_FOUND"},
		{"kids", "media", "/a\x00b", "FOLDER_NOT_FOUND"},
		{"kids", "media", "/out", "FOLDER_OUTSIDE"},
		{"kids", "media", "/out/films", "FOLDER_OUTSIDE"},
		{"kids", "media", "/../archive/films", "FOLDER_OUTSIDE"},
		{"kids", "media", "/media/../free", "FOLDER_OUTSIDE"},

		{"kids", "media", "/", "FOLDER_RESERVED"},
		{"kids", "media", "/packages", "FOLDER_RESERVED"},
		{"kids", "media", "/packages/movies", "FOLDER_RESERVED"},
		{"kids", "media", "/free/back", "FOLDER_RESERVED"},
		{"kids", "media", "/library", "FOLDER_RESERVED"},
		{"kids", "media", "/library/movies", "FOLDER_RESERVED"},
		{"kids", "media", "/extras", "FOLDER_RESERVED"},
		{"kids", "media", "/.work/other", "FOLDER_RESERVED"},
		{"kids", "media", "/.work/incoming", "FOLDER_RESERVED"},

		{"kids", "media", "/kids", "FOLDER_TAKEN"},
		{"series", "media", "/kids", "FOLDER_TAKEN"},
		{"series", "media", "/kids/deep", "FOLDER_NESTED Kids"},
		{"series", "media", "/family", "FOLDER_NESTED Kids"},
		{"series", "media", "/family/a/b", "FOLDER_NESTED Kids"},
		{"series", "media", "/family/z", "media:/family/z"},

		// The default folder may be given to a kind that has no first library.
		{"kids", "media", "/media", "FOLDER_TAKEN"},
		{"movies", "media", "/media", "FOLDER_TAKEN"},
		{"series", "media", "/media", "default"},
	} {
		if got := f.placed(t, c.library, c.volume, c.path); got != c.want {
			t.Errorf("%s:%q for %s: %s, want %s", c.volume, c.path, c.library, got, c.want)
		}
	}
	for i := range store.MaxLibraryFolders - 1 {
		f.add(t, "movies", "gone", fmt.Sprintf("/f%d", i))
	}
	if got := f.placed(t, "movies", "media", "/free"); got != "FOLDER_LIMIT" {
		t.Errorf("a 21st folder: %s", got)
	}
}

// One folder is one, whatever path leads to it: the same disk mounted as two
// volumes, a default folder and places of the platform's own reached by links,
// and another library's folder a link was put in the way of. Inside the default
// folder it is kept by the volume and the path a walk of that meets it at, also
// when it was given by the other volume.
func TestLC5AFolderIsTheOneOnTheDisk(t *testing.T) {
	f := newRules(t, "legacy", "share/disk1/media/kids", "share/disk1/media/.tmp", "share/disk1/packed", "share/disk1/shows/new", "share/free")
	link2(t, f.share+"/disk1", f.share+"/data")
	link2(t, f.share, filepath.Join(f.share, "..", "again"))
	f.cfg.NFSRoot, f.cfg.PackagesRoot = f.share+"/data/media", f.share+"/data/packed"
	f.cfg.LibraryVolumes["again"] = filepath.Join(f.share, "..", "again")
	f.add(t, "kids", "media", "/data/shows")
	for _, c := range []struct{ volume, path, want string }{
		{"media", "/disk1/media", "FOLDER_TAKEN"},
		{"media", "/disk1/media/kids", "media:/data/media/kids"},
		{"media", "/data/media/kids", "media:/data/media/kids"},
		{"again", "/disk1/media/kids", "media:/data/media/kids"},
		{"media", "/disk1/media/.tmp", "FOLDER_NOT_FOUND"},
		{"media", "/disk1", "FOLDER_RESERVED"},
		{"media", "/disk1/packed", "FOLDER_RESERVED"},
		{"again", "/disk1/packed", "FOLDER_RESERVED"},
		{"again", "/library", "FOLDER_RESERVED"},
		{"media", "/disk1/shows", "FOLDER_TAKEN"},
		{"again", "/disk1/shows", "FOLDER_TAKEN"},
		{"again", "/disk1/shows/new", "FOLDER_NESTED Kids"},
		{"again", "/free", "again:/free"},
	} {
		if got := f.placed(t, "kids", c.volume, c.path); got != c.want {
			t.Errorf("%s:%s: %s, want %s", c.volume, c.path, got, c.want)
		}
	}
	f.cfg.PackagesRoot = f.share + "/packages"
	if got := f.placed(t, "kids", "media", "/disk1"); got != "FOLDER_NESTED Movies" {
		t.Errorf("around the default folder: %s", got)
	}
	f.cfg.NFSRoot = f.share + "/media"
	if got := f.placed(t, "movies", "again", "/disk1"); got != "FOLDER_NESTED Kids" {
		t.Errorf("around another library's folder: %s", got)
	}
}

// On a volume that takes A and a, or two spellings of é, for one name a folder
// is one however it is written, and is kept as the folder above it names it.
func TestLC5AFolderWrittenInAnotherCase(t *testing.T) {
	f := newRules(t, "legacy", "share/films", "share/caf\u00e9", "share/Some/Where")
	if a, err := os.Stat(f.share + "/films"); err == nil {
		if b, err := os.Stat(f.share + "/FILMS"); err != nil || !os.SameFile(a, b) {
			t.Skip("the volume tells the case of letters")
		}
	}
	f.add(t, "kids", "media", "/films")
	f.add(t, "kids", "media", "/caf\u00e9")
	for path, want := range map[string]string{"/FILMS": "FOLDER_TAKEN", "/cafe\u0301": "FOLDER_TAKEN", "/MEDIA": "FOLDER_TAKEN",
		"/Packages": "FOLDER_RESERVED", "/Library": "FOLDER_RESERVED", "/Extras": "FOLDER_RESERVED", "/some/WHERE": "media:/Some/Where"} {
		if got := f.placed(t, "kids", "media", path); got != want {
			t.Errorf("%s: %s, want %s", path, got, want)
		}
	}
	// The other places written otherwise: by the configuration, and by a row.
	f.cfg.NFSRoot, f.cfg.PackagesRoot = f.share+"/MEDIA", f.share+"/PACKAGES"
	f.add(t, "kids", "media", "/SOME")
	for path, want := range map[string]string{"/media": "FOLDER_TAKEN", "/packages/movies": "FOLDER_RESERVED", "/Some/Where": "FOLDER_NESTED Kids"} {
		if got := f.placed(t, "kids", "media", path); got != want {
			t.Errorf("%s: %s, want %s", path, got, want)
		}
	}
}

// A volume mounted at two places has one folder under two paths that no link
// joins: the disk says it.
func TestLC5ATrailIsToldByTheDisk(t *testing.T) {
	top := t.TempDir()
	if err := os.MkdirAll(top+"/a/b/c", 0o755); err != nil {
		t.Fatal(err)
	}
	at := func(path string) Trail {
		trail := TrailOf(top + path)
		trail.Path = "/mounted/again" + path
		return trail
	}
	for _, c := range []struct {
		path, of string
		want     int
	}{{"/a/b", "/a/b", 0}, {"/a/b/c", "/a", 2}, {"/a", "/a/b", -1}, {"/a/b/none", "/a/b", 1}, {"/a/b", "/a/none", -1}} {
		if got := at(c.path).In(TrailOf(top + c.of)); got != c.want {
			t.Errorf("%s in %s: %d, want %d", c.path, c.of, got, c.want)
		}
	}
}

// What can't be read can't be told from the folder: that is refused, as if it
// were in the way.
func TestLC5AFolderIsRefusedWhileAnotherCantBeRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every folder")
	}
	f := newRules(t, "legacy", "share/free", "share/shut/films")
	shut := f.share + "/shut"
	t.Cleanup(func() { _ = os.Chmod(shut, 0o755) })
	if err := os.Chmod(shut, 0); err != nil {
		t.Fatal(err)
	}
	place := func(want string) {
		t.Helper()
		if got := f.placed(t, "kids", "media", "/free"); got != want {
			t.Errorf("%s, want %s", got, want)
		}
	}
	place("media:/free")
	f.add(t, "series", "media", "/shut/films")
	place("FOLDER_NESTED Series can't be read")
	// What is known is said first, whichever folder is read first.
	f.add(t, "movies", "media", "/free")
	place("FOLDER_TAKEN")
	storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_libraryfolders WHERE NOT isdefault`)
	was := f.cfg
	f.cfg.PackagesRoot = shut + "/packages"
	place("FOLDER_RESERVED")
	f.cfg = was
	f.cfg.NFSRoot = shut + "/films"
	place("FOLDER_RESERVED")
}

func TestLC5WithTheV2LayoutAFolderLiesInsideTheArrivals(t *testing.T) {
	f := newRules(t, "v2", "share/.work/incoming/kids/deep", "share/.work/incoming/.part", "share/free", "archive/films",
		"share/movies", "share/.work/inbox")
	for path, want := range map[string]string{
		"/.work/incoming/kids": "media:/.work/incoming/kids", "/.work/incoming": "FOLDER_TAKEN",
		"/.work/incoming/.part": "FOLDER_NOT_FOUND", "/free": "FOLDER_ARRIVALS", "/media": "FOLDER_ARRIVALS",
		"/.work": "FOLDER_ARRIVALS", "/": "FOLDER_ARRIVALS", "/movies": "FOLDER_ARRIVALS", "/.work/inbox": "FOLDER_ARRIVALS",
	} {
		if got := f.placed(t, "kids", "media", path); got != want {
			t.Errorf("%s: %s, want %s", path, got, want)
		}
	}
	if got := f.placed(t, "kids", "archive", "/films"); got != "FOLDER_ARRIVALS" {
		t.Errorf("a further volume: %s", got)
	}
}

// A folder that holds the default folder lies around the first libraries'.
func TestLC5AFolderAroundTheDefaultFolder(t *testing.T) {
	f := newRules(t, "legacy", "share/data/media")
	f.cfg.NFSRoot = f.share + "/data/media"
	if got := f.placed(t, "kids", "media", "/data"); got != "FOLDER_NESTED Movies" {
		t.Errorf("around the first library's: %s", got)
	}
	// Where the library's root is the volume already, its record is reserved.
	f.cfg.LibraryRoot = f.share
	for path, want := range map[string]string{"/library": "media:/library", "/series": "FOLDER_NOT_FOUND"} {
		if got := f.placed(t, "kids", "media", path); got != want {
			t.Errorf("%s: %s, want %s", path, got, want)
		}
	}
	if err := os.Mkdir(f.share+"/series", 0o755); err != nil {
		t.Fatal(err)
	}
	if got := f.placed(t, "kids", "media", "/series"); got != "FOLDER_RESERVED" {
		t.Errorf("the record of the series: %s", got)
	}
}

// choices are the folders to choose from, a word each, "name" or "name!CODE",
// then how many more there are and the folders above.
func (f *rulesFixture) choices(t *testing.T, volume, path string) string {
	t.Helper()
	all, err := f.st.Libraries(context.Background(), "kids")
	if err != nil {
		t.Fatal(err)
	}
	c, err := NewFolderRules(f.cfg).Choices(context.Background(), f.st.Pool(), all[0], volume, path)
	var no *store.LibraryRefused
	if errors.As(err, &no) {
		return no.Code
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, x := range c.Folders {
		w := x.Name
		if errors.As(x.Refused, &no) {
			w += "!" + no.Code
		}
		out = append(out, w)
	}
	out = append(out, fmt.Sprint(c.More))
	for _, x := range c.Above {
		out = append(out, x.Name+"="+x.Volume+":"+x.Path)
	}
	return strings.Join(out, " ")
}

func TestLC5TheFoldersToChooseFrom(t *testing.T) {
	f := newRules(t, "legacy", "share/kids/deep/er", "share/Beta", "share/alpha", "share/.hidden")
	f.add(t, "kids", "media", "/kids")
	link2(t, filepath.Join(f.share, "..", "elsewhere"), f.share+"/out")
	link2(t, f.share+"/.hidden", f.share+"/secret")
	link2(t, f.share+"/alpha", f.share+"/zeta")
	if err := os.WriteFile(f.share+"/file.mkv", []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ volume, path, want string }{
		{"", "", "archive gone!FOLDER_NOT_FOUND media!FOLDER_RESERVED 0"},
		{"media", "", "alpha Beta extras!FOLDER_RESERVED kids!FOLDER_TAKEN library!FOLDER_RESERVED media!FOLDER_TAKEN " +
			"packages!FOLDER_RESERVED zeta 0"},
		{"media", "/kids/deep", "er!FOLDER_NESTED 0 media=media:/ kids=media:/kids"},
		{"media", "/alpha", "0 media=media:/"},
		{"tapes", "", "VOLUME_UNKNOWN"},
		{"", "/alpha", "VOLUME_UNKNOWN"},
		{"media", "/none", "FOLDER_NOT_FOUND"},
		{"media", "/out", "FOLDER_NOT_FOUND"},
		{"media", "/../archive", "FOLDER_NOT_FOUND"},
		{"media", "/.hidden", "FOLDER_NOT_FOUND"},
		{"media", "/.work/incoming", "FOLDER_NOT_FOUND"},
	} {
		if got := f.choices(t, c.volume, c.path); got != c.want {
			t.Errorf("%s:%s\n got  %s\n want %s", c.volume, c.path, got, c.want)
		}
	}
	for i := range MaxFolderChoices + 3 {
		if err := os.Mkdir(fmt.Sprintf("%s/n%04d", f.archive, i), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if got := strings.Fields(f.choices(t, "archive", "/")); len(got) != MaxFolderChoices+1 || got[0] != "n0000" || got[MaxFolderChoices] != "3" {
		t.Errorf("of 503 folders: %d words, the last %s", len(got), got[len(got)-1])
	}
}

// The arrivals of the v2 layout lie in a hidden folder: the way there is shown,
// and nothing else that is hidden.
func TestLC5TheArrivalsCanBeChosenFrom(t *testing.T) {
	f := newRules(t, "v2", "share/.work/incoming/kids", "share/.work/incoming/.part", "share/.work/.x", "share/.hidden")
	for path, want := range map[string]string{
		"/":               ".work!FOLDER_ARRIVALS extras!FOLDER_ARRIVALS library!FOLDER_ARRIVALS media!FOLDER_ARRIVALS packages!FOLDER_ARRIVALS 0",
		"/.work":          "incoming!FOLDER_TAKEN 0 media=media:/",
		"/.work/incoming": "kids 0 media=media:/ .work=media:/.work",
	} {
		if got := f.choices(t, "media", path); got != want {
			t.Errorf("%s\n got  %s\n want %s", path, got, want)
		}
	}
}
