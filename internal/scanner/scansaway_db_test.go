package scanner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C6 of the specification: disks that are away inside a library's
// folder, and names and files a disk may hold that are none of a library's.

// emptied puts what left holds in the place of dir, which goes elsewhere; ""
// leaves dir empty, and "-" leaves none.
func emptied(t *testing.T, dir, left string) (back func()) {
	t.Helper()
	away := filepath.Join(t.TempDir(), "away")
	if err := os.Rename(dir, away); err != nil {
		t.Fatal(err)
	}
	if left != "-" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if strings.HasSuffix(left, "/") {
		if err := os.MkdirAll(filepath.Join(dir, left), 0o755); err != nil {
			t.Fatal(err)
		}
	} else if left != "" && left != "-" {
		writeTo(t, dir, left)
	}
	return func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(away, dir); err != nil {
			t.Fatal(err)
		}
	}
}

// reachable is what the catalog says of the library's folder at path.
func reachable(t *testing.T, f *legacy, path string) bool {
	t.Helper()
	return storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_libraryfolders WHERE path = $1 AND reachable`, path) == 1
}

// innerShare is a first library whose default folder holds a folder of its own,
// disk2, with two films.
func innerShare(t *testing.T) (f *legacy, inner string) {
	t.Helper()
	f = newShare(t, storetest.Open(t))
	f.write(t, sintel)
	f.scan(t)
	addFolder(t, f.st, "movies", "movies", "/media/disk2")
	f.write(t, "disk2/"+bunny)
	f.write(t, "disk2/"+steel)
	if job, files := f.scanned(t, "movies"); *job.Added != 2 {
		t.Fatalf("the scan lists\n%s", files)
	}
	return f, filepath.Join(f.root, "disk2")
}

// A first library's own folder inside the default folder is asked as every
// folder is: with its disk away nothing in it is gone, while a film of the default
// folder is. Once it is back a film in it that is gone is told.
func TestLC6NothingIsGoneInAFolderInsideTheDefaultFolderThatIsAway(t *testing.T) {
	for what, left := range map[string]string{"not there": "-", "empty": "", "only a hidden file": ".DS_Store",
		"only empty folders": "lost+found/"} {
		t.Run(what, func(t *testing.T) {
			f, inner := innerShare(t)
			back := emptied(t, inner, left)
			if err := os.RemoveAll(filepath.Join(f.root, "Sintel (2010)")); err != nil {
				t.Fatal(err)
			}
			writeTo(t, f.root, "Spring (2019).mkv")
			_, files := f.scanned(t, "movies")
			if want := "gone gone " + sintel + "\nadded added Spring (2019).mkv\npassed folder-unavailable media:/media/disk2"; files != want ||
				missing(t, f.st, f.root) != sintel {
				t.Errorf("the scan marks %q and lists\n%s\nwant\n%s", missing(t, f.st, f.root), files, want)
			}
			if reachable(t, f, "/media/disk2") {
				t.Error("the folder is passed over, and said to be reachable")
			}
			back()
			if err := os.RemoveAll(filepath.Join(inner, "Tears of Steel (2012)")); err != nil {
				t.Fatal(err)
			}
			if _, files := f.scanned(t, "movies"); files != "gone gone media:/media/disk2/"+steel {
				t.Errorf("once it is back the scan lists\n%s", files)
			}
			if !reachable(t, f, "/media/disk2") {
				t.Error("the folder is back, and said not to be reachable")
			}
		})
	}
}

// Whether a folder can be reached is what the scan found: one that was away for
// a moment of it can't be, and one without a file can while only another
// library's titles are known in it.
func TestLC6AFolderIsReachableAsTheScanFoundIt(t *testing.T) {
	f, inner := innerShare(t)
	if err := os.RemoveAll(filepath.Join(inner, "Tears of Steel (2012)")); err != nil {
		t.Fatal(err)
	}
	look := 0
	var back func()
	f.s.looking = func() {
		if look++; look == 1 {
			back = emptied(t, inner, "")
		} else if look == 2 {
			back()
		}
	}
	job, files := f.scanned(t, "movies")
	if look < 2 {
		t.Fatalf("the disk is not back within the scan: %d looks", look)
	}
	if job.Status != "done" || files != "passed folder-unavailable media:/media/disk2" || reachable(t, f, "/media/disk2") {
		t.Errorf("away during the scan, it is reachable: %v, and the scan lists\n%s", reachable(t, f, "/media/disk2"), files)
	}

	f = newShare(t, storetest.Open(t))
	addFolder(t, f.st, "films", "movies", "/media/films")
	addFolder(t, f.st, "kids", "movies", "/media/films/kids")
	f.write(t, "films/kids/"+bunny)
	f.scanned(t, "kids")
	emptied(t, filepath.Join(f.root, "films/kids"), "")
	if _, files := f.scanned(t, "films"); files != "" || !reachable(t, f, "/media/films") {
		t.Errorf("a folder without a title is reachable: %v, and the scan lists\n%s", reachable(t, f, "/media/films"), files)
	}
}

// Its disk may go away while the scan looks for the files that are gone.
func TestLC6AFolderInsideTheDefaultFolderGoesAwayDuringTheScan(t *testing.T) {
	for at := 1; at <= 2; at++ {
		for _, left := range []string{"-", "", ".DS_Store"} {
			f, inner := innerShare(t)
			if err := os.RemoveAll(filepath.Join(inner, "Tears of Steel (2012)")); err != nil {
				t.Fatal(err)
			}
			look := 0
			f.s.looking = func() {
				if look++; look == at {
					emptied(t, inner, left)
				}
			}
			if _, files := f.scanned(t, "movies"); files != "passed folder-unavailable media:/media/disk2" || missing(t, f.st, f.root) != "" {
				t.Errorf("away at look %d, leaving %q: the scan marks %q and lists\n%s", at, left, missing(t, f.st, f.root), files)
			}
		}
	}
}

// A folder's volume that was mounted inside the default folder, and is mounted
// no more: where it was is not known, and nothing that may be on it is gone. A
// film that can't be is.
func TestLC6NothingIsGoneOnAVolumeInsideTheDefaultFolderThatIsNotMounted(t *testing.T) {
	for _, path := range []string{"/films", "/"} {
		f := newShare(t, storetest.Open(t))
		f.write(t, "Sintel (2010).mkv")
		f.write(t, "Spring (2019).mkv")
		f.scan(t)
		f.s.cfg.LibraryVolumes = map[string]string{"disk2": filepath.Join(f.root, "disk2")}
		addFolderOn(t, f, "f2", "movies", "movies", "disk2", path)
		f.write(t, filepath.Join("disk2", path, bunny))
		if job, files := f.scanned(t, "movies"); *job.Added != 1 {
			t.Fatalf("the scan lists\n%s", files)
		}
		delete(f.s.cfg.LibraryVolumes, "disk2")
		for _, gone := range []string{"disk2", "Sintel (2010).mkv"} {
			if err := os.RemoveAll(filepath.Join(f.root, gone)); err != nil {
				t.Fatal(err)
			}
		}
		_, files := f.scanned(t, "movies")
		if files != "gone gone Sintel (2010).mkv\npassed folder-unavailable disk2:"+path || missing(t, f.st, f.root) != "Sintel (2010).mkv" {
			t.Errorf("%s: the scan marks %q and lists\n%s", path, missing(t, f.st, f.root), files)
		}
	}
}

// A disk mounted below a library's folder that is no library's folder is told by
// the folder it leaves without a file. One that takes its folder with it is told
// from nothing: its films are gone until it is back.
func TestLC6ADiskBelowALibrarysFolder(t *testing.T) {
	for left, want := range map[string]string{"": "", ".DS_Store": "", "lost+found/": "", "-": "disk2/" + bunny} {
		f, dir := films(t, sintel, "disk2/"+bunny)
		f.scanned(t, "films")
		emptied(t, filepath.Join(dir, "disk2"), left)
		files := "passed folder-unavailable media:/films/disk2"
		if want != "" {
			files = "gone gone media:/films/" + want
		}
		if _, got := f.scanned(t, "films"); got != files || missing(t, f.st, dir) != want {
			t.Errorf("leaving %q: the scan marks %q and lists\n%s\nwant\n%s", left, missing(t, f.st, dir), got, files)
		}
	}
}

// A library's folder with a hidden file or an empty folder alone holds no file.
func TestLC6AFolderWithoutAFileIsAway(t *testing.T) {
	for _, left := range []string{".DS_Store", "lost+found/.x"} {
		f, dir := films(t, bunny, sintel)
		f.scanned(t, "films")
		emptied(t, dir, left)
		if _, files := f.scanned(t, "films"); missing(t, f.st, dir) != "" || files != "passed folder-unavailable media:/films" {
			t.Errorf("%s: the scan marks %q and lists\n%s", left, missing(t, f.st, dir), files)
		}
	}
}

// A file the walk does not meet and that is there is not gone: one behind a
// link to a folder, which no walk follows. Nor is it while that link's disk is
// away, or the file's own link leads to one that is.
func TestLC6AFileBehindALinkIsNotGone(t *testing.T) {
	f, dir := films(t, bunny)
	other := t.TempDir()
	writeTo(t, other, "disk/Sintel (2010).mkv")
	writeTo(t, other, "folder/Spring (2019).mkv")
	for from, to := range map[string]string{"Sintel (2010).mkv": "disk/Sintel (2010).mkv", "linked": "folder"} {
		if err := os.Symlink(filepath.Join(other, to), filepath.Join(dir, from)); err != nil {
			t.Fatal(err)
		}
	}
	f.scanned(t, "films")
	storetest.AddItem(t, f.st, "spring", "movie", "Spring", "")
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET library_id = 'films' WHERE id = 'spring'`)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, sizebytes, isprimary)
		VALUES ('sp', 'spring', $1, 5, true)`, filepath.Join(dir, "linked/Spring (2019).mkv"))
	look := func(what string) {
		t.Helper()
		if _, files := f.scanned(t, "films"); missing(t, f.st, dir) != "" || strings.Contains(files, "gone") {
			t.Errorf("%s: the scan marks %q and lists\n%s", what, missing(t, f.st, dir), files)
		}
	}
	look("all there")
	emptied(t, filepath.Join(other, "disk"), "-")
	emptied(t, filepath.Join(other, "folder"), "-")
	look("both disks away")
	if err := os.Mkdir(filepath.Join(other, "folder"), 0o755); err != nil {
		t.Fatal(err)
	}
	look("the linked folder empty")
}

// A title given another file between the look and the mark is not marked.
func TestLC6ATitleGivenAnotherFileDuringTheLook(t *testing.T) {
	f, dir := films(t, bunny, sintel)
	f.scanned(t, "films")
	if err := os.Remove(filepath.Join(dir, sintel)); err != nil {
		t.Fatal(err)
	}
	better := writeTo(t, dir, "Sintel (2010)/better.txt")
	look := 0
	f.s.looking = func() {
		if look++; look == 2 {
			storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_playbackassets SET path = $1 WHERE path = $2`, better, filepath.Join(dir, sintel))
		}
	}
	if _, files := f.scanned(t, "films"); files != "" || missing(t, f.st, dir) != "" {
		t.Errorf("the scan marks %q and lists\n%s", missing(t, f.st, dir), files)
	}
}

// A disk that goes away at any moment of the walk hides no title and no extra,
// also when it is back two files later.
func TestLC6ADiskThatGoesAwayDuringTheWalk(t *testing.T) {
	for _, back := range []bool{false, true} {
		for n, more := 1, true; more; n++ {
			f, dir := films(t, sintel, "Sintel (2010)/Sintel (2010)-trailer.mkv", bunny, steel, "Zero (2002).mkv")
			storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('x', 'extras.scan', 'on')`)
			f.scanned(t, "films")
			if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_itemextras WHERE state <> 'missing'`); n != 1 {
				t.Fatalf("%d extras are taken in", n)
			}
			job, _, err := f.st.StartLibraryScan(context.Background(), "films", model.ScanByService, "h/1")
			if err != nil {
				t.Fatal(err)
			}
			at := 0
			var restore func()
			_, err = f.s.walkScan(context.Background(), &scan{library: "films", rec: &recorder{st: f.st, job: job.ID, lost: func() {}},
				beat: func() {
					if at++; at == n {
						restore = emptied(t, dir, "")
					} else if back && at == n+2 {
						restore()
					}
				}})
			if err != nil {
				t.Fatal(err)
			}
			if m := missing(t, f.st, dir); m != "" {
				t.Errorf("away at beat %d (back %v): %q is marked", n, back, m)
			}
			if storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_itemextras WHERE state = 'missing'`) != 0 {
				t.Errorf("away at beat %d (back %v): the extra is hidden", n, back)
			}
			more = at >= n
		}
	}
}

// An extra in a folder of a library that is away stays, whichever library's scan
// walks around it.
func TestLC6AnExtraInAFolderThatIsAwayStays(t *testing.T) {
	f := newShare(t, storetest.Open(t))
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('x', 'extras.scan', 'on')`)
	f.write(t, bunny)
	f.scan(t)
	addFolder(t, f.st, "short", "movies", "/media/short")
	f.write(t, "short/"+sintel)
	f.write(t, "short/Sintel (2010)/Sintel (2010)-trailer.mkv")
	f.scanned(t, "short")
	emptied(t, filepath.Join(f.root, "short"), "-")
	f.scanned(t, "movies")
	f.scanned(t, "short")
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_itemextras WHERE state <> 'missing'`); n != 1 {
		t.Errorf("%d extras are there, want 1", n)
	}
}

// An extra is left as its title is: on a disk below a library's folder that left
// its folder without a file, behind its own link that leads nowhere, and on a
// volume that is not mounted, also when another library's scan looks for it. One
// whose file was deleted is missing.
func TestLC6AnExtraIsAwayAsItsTitleIs(t *testing.T) {
	const trailer = "Sintel (2010)/Sintel (2010)-trailer.mkv"
	on := func(f *legacy) {
		storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('x', 'extras.scan', 'on')`)
	}
	lost := func(what string, f *legacy, want int) {
		t.Helper()
		if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_itemextras`); n != 1 {
			t.Fatalf("%s: %d extras are taken in", what, n)
		}
		if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_itemextras WHERE state = 'missing'`); n != want {
			t.Errorf("%s: %d extras are missing, want %d", what, n, want)
		}
	}
	for _, left := range []string{"", ".DS_Store"} {
		f, dir := films(t, bunny, "disk2/"+sintel, "disk2/"+trailer)
		on(f)
		f.scanned(t, "films")
		back := emptied(t, filepath.Join(dir, "disk2"), left)
		f.scanned(t, "films")
		lost("a disk below, leaving "+left, f, 0)
		back()
		if err := os.Remove(filepath.Join(dir, "disk2", trailer)); err != nil {
			t.Fatal(err)
		}
		f.scanned(t, "films")
		lost("deleted", f, 1)
	}

	f, dir := films(t, sintel)
	on(f)
	other := t.TempDir()
	writeTo(t, other, "disk/One.mkv")
	if err := os.Mkdir(filepath.Join(dir, "Sintel (2010)/trailers"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(other, "disk/One.mkv"), filepath.Join(dir, "Sintel (2010)/trailers/One.mkv")); err != nil {
		t.Fatal(err)
	}
	f.scanned(t, "films")
	emptied(t, filepath.Join(other, "disk"), "-")
	f.scanned(t, "films")
	lost("a link that leads nowhere", f, 0)

	for _, owner := range []string{"movies", "short"} {
		f := newShare(t, storetest.Open(t))
		on(f)
		f.write(t, bunny)
		f.scan(t)
		f.s.cfg.LibraryVolumes = map[string]string{"disk2": filepath.Join(f.root, "disk2")}
		addFolderOn(t, f, "f2", owner, "movies", "disk2", "/films")
		f.write(t, "disk2/films/"+sintel)
		f.write(t, "disk2/films/"+trailer)
		f.scanned(t, owner)
		delete(f.s.cfg.LibraryVolumes, "disk2")
		emptied(t, filepath.Join(f.root, "disk2"), "-")
		f.scanned(t, "movies")
		lost("a volume of "+owner+" not mounted", f, 0)
	}
}

// A scan that fails before it has read the folders starts no other; a folder
// that came would be asked for without end.
func TestLC6AScanThatFailsStartsNoOther(t *testing.T) {
	f, _ := films(t, sintel)
	storetest.Exec(t, f.st, `ALTER TABLE com_nalet_katalog_settings RENAME TO settings_away`)
	id, err := f.s.TriggerLibrary(context.Background(), "films", model.ScanByService)
	if err != nil {
		t.Fatal(err)
	}
	if job := ended(t, f.st, id); job.Status != "failed" || job.ErrorMessage == nil {
		t.Errorf("the scan ended %+v", job)
	}
	time.Sleep(200 * time.Millisecond)
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_scanjobs`); n != 1 {
		t.Errorf("%d scans, want 1", n)
	}
	f.s.Stop(5 * time.Second)
}

// A name that is no UTF-8 is listed with what can be read of it, and keeps no
// other file from the list.
func TestLC6ANameThatIsNoUTF8(t *testing.T) {
	ctx := context.Background()
	st := storetest.Open(t)
	job, _, err := st.StartLibraryScan(ctx, "films", model.ScanByService, "h/1")
	if err != nil {
		t.Fatal(err)
	}
	xs := newWalkState(false)
	xs.root = "/media"
	res := &scanResult{xs: xs, rec: &recorder{st: st, job: job.ID, lost: func() {}}}
	why := "The file moved here from “/media/Caf\xe9s.mkv”."
	res.lists(ctx, "/media/Caf\xe9s.iso", model.ScanChanged, model.ScanMoved, nil, &why)
	res.passesFolder(ctx, "media:/fran\xe7ais")
	for i := range 20 {
		res.passes(ctx, fmt.Sprintf("/media/later%02d.mkv", i), model.ScanUnreadable, nil)
	}
	res.rec.flush(ctx)
	files, _, err := st.ScanFiles(ctx, store.ScanFileFilter{Scan: job.ID, AtOnce: 100})
	if err != nil || len(files) != 22 || files[0].Path != "Caf\uFFFDs.iso" || *files[0].Reason != "The file moved here from “/media/Caf\uFFFDs.mkv”." {
		t.Errorf("%d files are listed, the first %+v, %v", len(files), files, err)
	}
}

// What a scan could not write into its list by its end is counted as not listed.
func TestLC6WhatCouldNotBeListedIsCounted(t *testing.T) {
	f, _ := films(t, bunny, sintel)
	storetest.Exec(t, f.st, `ALTER TABLE com_nalet_katalog_scanfiles ADD CONSTRAINT none CHECK (outcome = '')`)
	if job, files := f.scanned(t, "films"); job.Status != "done" || *job.Added != 2 || *job.Unlisted != 2 || files != "" {
		t.Errorf("the scan ended %s, added %d, did not list %d, and lists\n%s", job.Status, *job.Added, *job.Unlisted, files)
	}
}

// A named pipe is no file, and nobody waits for who writes to it: a new one,
// and one in the place of a title's file.
func TestLC6ANamedPipeHoldsNoScan(t *testing.T) {
	f, dir := films(t, sintel)
	f.scanned(t, "films")
	for _, name := range []string{"pipe (2010).mkv", sintel} {
		p := filepath.Join(dir, name)
		_ = os.Remove(p)
		if err := syscall.Mkfifo(p, 0o644); err != nil {
			t.Skip(err)
		}
		// Were it opened, the scan would go on once this opens it too.
		time.AfterFunc(5*time.Second, func() {
			if w, err := os.OpenFile(p, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
				w.Close()
			}
		})
	}
	start := time.Now()
	if job, files := f.scanned(t, "films"); job.Status != "done" || files != "" || time.Since(start) > 4*time.Second {
		t.Errorf("the scan took %s, ended %s and lists\n%s", time.Since(start), job.Status, files)
	}
}

// A line break in a file's name begins no line of the log.
func TestLC6ANameWritesNoLogLine(t *testing.T) {
	f, dir := films(t, bunny)
	bad := writeTo(t, dir, "x\nforged: signed in (2010).mkv")
	said := logged(t)
	f.scanned(t, "films")
	if err := os.Remove(bad); err != nil {
		t.Fatal(err)
	}
	f.scanned(t, "films")
	f.s.running.Wait()
	if len(linesOf(said, `x\nforged: signed in (2010).mkv`, "is gone")) != 1 {
		t.Errorf("the log says\n%s", said)
	}
	for _, l := range strings.Split(said.String(), "\n") {
		if strings.HasPrefix(l, "forged") {
			t.Errorf("a file's name wrote the line %q", l)
		}
	}
}
