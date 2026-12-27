package storageops

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/storage/storagetest"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

const (
	gb = int64(1) << 30
	m1 = "11111111-1111-4111-8111-111111111111"
	m2 = "22222222-2222-4222-8222-222222222222"
	x1 = "33333333-3333-4333-8333-333333333333"
)

// rig is a catalog of the layout v2 with a media volume and two further ones.
type rig struct {
	*Service
	t                    *testing.T
	media, fast, archive string
	// room is the size and the free space of each, by its top.
	room map[string][2]int64
	storagetest.Stalls
}

func newRig(t *testing.T) *rig {
	t.Helper()
	dir := t.TempDir()
	r := &rig{t: t, media: dir + "/media", fast: dir + "/fast", archive: dir + "/archive", room: map[string][2]int64{}}
	for _, at := range []string{r.media, r.fast, r.archive} {
		if err := os.Mkdir(at, 0o755); err != nil {
			t.Fatal(err)
		}
		r.room[at] = [2]int64{1000 * gb, 500 * gb}
	}
	for _, at := range []string{"/movies", "/series", "/.work/incoming"} {
		if err := os.MkdirAll(r.media+at, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(r.End)
	storage.Hook(t, storage.Hooks{Limit: 300 * time.Millisecond, OneCase: true, Before: r.Before,
		Room: func(root string) (int64, int64, error) { return r.room[root][0], r.room[root][1], nil }})
	st := storetest.Open(t)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('l', 'library.layout', 'v2')`)
	r.Service = New(st, config.Config{Share: r.media, LibraryVolumes: map[string]string{"fast": r.fast, "archive": r.archive},
		Storages: &storage.Set{}})
	r.further, r.limit = true, 300*time.Millisecond
	return r
}

func (r *rig) add(volume string) *Shown {
	r.t.Helper()
	s, err := r.Add(context.Background(), volume, nil, "admin")
	if err != nil {
		r.t.Fatalf("add %s: %v", volume, err)
	}
	return s
}

// refused wants err to be the refusal of the code.
func refused(t *testing.T, what string, err error, code string) *storage.Refused {
	t.Helper()
	var no *storage.Refused
	if !errors.As(err, &no) || no.Code != code {
		t.Errorf("%s: %v, want %s", what, err, code)
		return &storage.Refused{}
	}
	return no
}

// files are the files and folders in dir, but for what the media rig made.
func files(t *testing.T, dir string) string {
	t.Helper()
	var all []string
	if err := filepath.WalkDir(dir, func(path string, _ fs.DirEntry, err error) error {
		if rel, _ := filepath.Rel(dir, path); rel != "." {
			all = append(all, rel)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return strings.Join(all, " ")
}

func mark(t *testing.T, root string) storage.Mark {
	t.Helper()
	m, err := storage.ReadMark(root)
	if err != nil {
		t.Fatalf("the mark of %s: %v", root, err)
	}
	return m
}

func TestL_C20_AVolumeIsMadeAStorage(t *testing.T) {
	r := newRig(t)
	s := r.add("fast")
	if s.Name != "fast" || s.NewTitles || s.LeaveFree != 5 || s.WhenFull != "wait" || s.State.Word != storage.Connected ||
		s.State.Size != 1000*gb {
		t.Errorf("the storage is %+v", s)
	}
	media, fast := mark(t, r.media), mark(t, r.fast)
	if media.Name != "media" || fast.Name != "fast" || media.Platform != fast.Platform || media.Platform == "" ||
		media.Storage == fast.Storage || fast.Storage != s.ID {
		t.Errorf("the marks are %+v and %+v", media, fast)
	}
	for _, dir := range []string{"movies", "series", ".work/incoming", ".work/extras", ".work/replace"} {
		if is, err := library.IsFolder(filepath.Join(r.fast, dir)); !is || err != nil {
			t.Errorf("the storage has no folder %s: %v", dir, err)
		}
	}
	all, err := r.List(context.Background())
	if err != nil || len(all) != 2 || all[0].Name != "media" || !all[0].NewTitles || all[0].LeaveFree != 1 || all[1].Name != "fast" {
		t.Errorf("the storages are %+v, %v", all, err)
	}
	if got := storetest.Count(t, r.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE storage_id IS NOT NULL`); got != 0 {
		t.Errorf("%d titles were given a storage", got)
	}
}

func TestL_C20_AVolumeThatCantBeAStorageIsRefused(t *testing.T) {
	for _, c := range []struct {
		name, volume, code string
		given              func(r *rig)
	}{
		{"it is not declared", "other", storage.RefusedVolumeUnknown, nil},
		{"it is not mounted", "fast", storage.RefusedVolumeUnknown, func(r *rig) { _ = os.Remove(r.fast) }},
		{"it is the media volume", "media", storage.RefusedInUse, nil},
		{"a library has a folder on it", "fast", storage.RefusedInUse, func(r *rig) {
			if _, err := r.st.FirstLibrary(context.Background(), "movies"); err != nil {
				r.t.Fatal(err)
			}
			storetest.Exec(r.t, r.st, `INSERT INTO com_nalet_katalog_libraryfolders (id, library_id, volume, path)
				SELECT 'f', id, 'fast', '/films' FROM com_nalet_katalog_libraries LIMIT 1`)
		}},
		{"the catalog knows a file on it", "fast", storage.RefusedInUse, func(r *rig) {
			storetest.AddItem(r.t, r.st, m1, "movie", "Big Buck Bunny", "")
			storetest.Exec(r.t, r.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path) VALUES ('a', $1, $2)`,
				m1, r.fast+"/films/bunny.mkv")
		}},
		{"another platform's mark is on it", "fast", storage.RefusedMarked, func(r *rig) {
			if _, err := storage.WriteMark(r.fast, storage.Mark{Platform: "another", Storage: "s", Name: "fast"}); err != nil {
				r.t.Fatal(err)
			}
		}},
		{"the mark can't be read", "fast", storage.RefusedUnfit, func(r *rig) {
			if err := os.WriteFile(filepath.Join(r.fast, storage.MarkFile), []byte("no mark"), 0o644); err != nil {
				r.t.Fatal(err)
			}
		}},
		{"it can't be written to", "fast", storage.RefusedUnfit, func(r *rig) {
			if err := os.WriteFile(filepath.Join(r.fast, "movies"), nil, 0o644); err != nil {
				r.t.Fatal(err)
			}
		}},
		{"it does not answer", "fast", storage.RefusedUnfit, func(r *rig) { r.Stall(r.fast) }},
		{"the first storage does not answer", "fast", storage.RefusedAway, func(r *rig) {
			storetest.AddItem(r.t, r.st, m1, "movie", "Big Buck Bunny", "")
			storetest.Exec(r.t, r.st, `INSERT INTO com_nalet_katalog_itemversions (id, item_id, state, dir) VALUES ('v', $1, 'complete', $2)`,
				m1, r.media+"/movies/11/"+m1+"/versions/v")
			r.Stall(r.media)
		}},
		{"no title's folder is on the first storage", "fast", storage.RefusedAway, func(r *rig) {
			storetest.AddItem(r.t, r.st, m1, "movie", "Big Buck Bunny", "")
			storetest.Exec(r.t, r.st, `INSERT INTO com_nalet_katalog_itemversions (id, item_id, state, dir) VALUES ('v', $1, 'complete', $2)`,
				m1, r.media+"/movies/11/"+m1+"/versions/v")
		}},
		{"the layout is the legacy one", "fast", storage.RefusedLayoutLegacy, func(r *rig) {
			storetest.Exec(r.t, r.st, `UPDATE com_nalet_katalog_settings SET valuetext = 'legacy' WHERE id = 'l'`)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			if c.given != nil {
				c.given(r)
			}
			was := files(t, r.media)
			_, err := r.Add(context.Background(), c.volume, nil, "admin")
			refused(t, c.name, err, c.code)
			if n := storetest.Count(t, r.st, `SELECT count(*) FROM com_nalet_katalog_storages`); n != 0 {
				t.Errorf("%d storages were kept", n)
			}
			if r.set.Several() {
				t.Error("the service has several storages")
			}
			if now := files(t, r.media); now != was {
				t.Errorf("the first storage holds %s, and held %s", now, was)
			}
		})
	}
}

// The same disk under a second name would be two storages in one.
func TestL_C20_OneDiskIsOneStorage(t *testing.T) {
	r := newRig(t)
	if err := os.Remove(r.fast); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(r.media, r.fast); err != nil {
		t.Fatal(err)
	}
	_, err := r.Add(context.Background(), "fast", nil, "admin")
	refused(t, "the media volume again", err, storage.RefusedInUse)
}

// A volume that bears this platform's mark is the storage it was: its titles
// find it again.
func TestL_C20_AMarkedVolumeIsTakenUpAsTheStorageItWas(t *testing.T) {
	r := newRig(t)
	was := r.add("fast")
	storetest.Exec(t, r.st, `DELETE FROM com_nalet_katalog_storages`)
	if err := r.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	if now := r.add("fast"); now.ID != was.ID {
		t.Errorf("the volume is the storage %s, and was %s", now.ID, was.ID)
	}
	// The mark of one volume says nothing of another.
	if err := os.WriteFile(filepath.Join(r.archive, storage.MarkFile), []byte(`{"platform":"`+mark(t, r.fast).Platform+
		`","storage":"`+was.ID+`","name":"fast"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := r.Add(context.Background(), "archive", nil, "admin")
	refused(t, "a volume with another's mark", err, storage.RefusedMarked)
}

func TestL_C20_AStorageIsChanged(t *testing.T) {
	r := newRig(t)
	r.add("fast")
	r.add("archive")
	ctx, ten, zero := context.Background(), 10, 0
	other, wait, none := "archive", "wait", "none"
	s, err := r.Update(ctx, "fast", store.StorageChange{NewTitles: true, LeaveFree: &ten, WhenFull: &other}, "admin")
	if err != nil || !s.NewTitles || s.LeaveFree != 10 || s.WhenFull != "archive" {
		t.Errorf("the storage is %+v, %v", s, err)
	}
	if n := storetest.Count(t, r.st, `SELECT count(*) FROM com_nalet_katalog_storages WHERE newtitles`); n != 1 {
		t.Errorf("%d storages have the new titles", n)
	}
	if s, err = r.Update(ctx, "fast", store.StorageChange{WhenFull: &wait}, "admin"); err != nil || !s.NewTitles || s.LeaveFree != 10 ||
		s.WhenFull != "wait" {
		t.Errorf("the storage is %+v, %v", s, err)
	}
	_, err = r.Update(ctx, "fast", store.StorageChange{LeaveFree: &zero}, "admin")
	refused(t, "nothing left free", err, storage.RefusedBadInput)
	_, err = r.Update(ctx, "fast", store.StorageChange{WhenFull: &none}, "admin")
	refused(t, "to a storage there is not", err, storage.RefusedNotFound)
	_, err = r.Update(ctx, "none", store.StorageChange{LeaveFree: &ten}, "admin")
	refused(t, "a storage there is not", err, storage.RefusedNotFound)
	r.Stall(r.archive)
	_, err = r.Update(ctx, "archive", store.StorageChange{NewTitles: true}, "admin")
	if no := refused(t, "new titles to one that does not answer", err, storage.RefusedAway); no.Message !=
		"The storage “archive” is away. Nothing was changed." {
		t.Errorf("it says %q", no.Message)
	}
}

func TestL_C20_AStorageIsTakenOut(t *testing.T) {
	r := newRig(t)
	id := r.add("fast").ID
	ctx := context.Background()
	storetest.AddItem(t, r.st, m1, "movie", "Big Buck Bunny", "")
	storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_items SET storage_id = $1`, id)
	if no := refused(t, "a storage with a title", r.Remove(ctx, "fast", "admin"), storage.RefusedHoldsTitles); no.Message !=
		"1 title lies on this storage." {
		t.Errorf("it says %q", no.Message)
	}
	storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_items SET storage_id = NULL`)
	refused(t, "the first storage", r.Remove(ctx, "media", "admin"), storage.RefusedInUse)
	back := r.Stall(r.fast)
	refused(t, "a storage that does not answer", r.Remove(ctx, "fast", "admin"), storage.RefusedAway)
	back()
	if err := os.WriteFile(r.fast+"/movies/kept.txt", nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := r.Remove(ctx, "fast", "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := storage.ReadMark(r.fast); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the mark stays: %v", err)
	}
	if _, err := os.Stat(r.fast + "/movies/kept.txt"); err != nil {
		t.Error("another file of the volume went: ", err)
	}
	if n := storetest.Count(t, r.st, `SELECT count(*) FROM com_nalet_katalog_storages`); n != 0 || r.set.Several() {
		t.Errorf("%d storages are left, several %v: the catalog has one again", n, r.set.Several())
	}
}

// Until no job takes a storage that is away for one whose files are gone, no
// second storage is made.
func TestL_C23_NoSecondStorageBeforeTheRulesOfOneAway(t *testing.T) {
	r := newRig(t)
	r.further = further
	if further {
		t.Skip("the rules are in this build")
	}
	was := files(t, r.fast)
	_, err := r.Add(context.Background(), "fast", nil, "admin")
	refused(t, "a second storage", err, storage.RefusedUnavailable)
	if now := files(t, r.fast); now != was {
		t.Errorf("the volume holds %s", now)
	}
}

func (r *rig) place(w Wanted) *Place {
	r.t.Helper()
	p, err := r.TakePlace(context.Background(), w)
	if err != nil {
		r.t.Fatal(err)
	}
	return p
}

// With one storage nothing is promised, written or asked for, and a file goes
// where it went before there were any.
func TestL_C20_WithOneStorageNothingChanges(t *testing.T) {
	r := newRig(t)
	was := files(t, r.media)
	rows := `SELECT (SELECT count(*) FROM com_nalet_katalog_settings) + (SELECT count(*) FROM com_nalet_katalog_storages)
		+ (SELECT count(*) FROM com_nalet_katalog_storageplaces)`
	before := storetest.Count(t, r.st, rows)
	storetest.AddItem(t, r.st, m1, "movie", "Big Buck Bunny", "")
	back := r.Stall(r.media) // no access of a storage is made: it would not come back
	if err := r.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		use, folder string
	}{{UseNew, "/.work/incoming"}, {UseReplace, "/.work/replace"}, {UseExtra, "/.work/extras"}} {
		if p := r.place(Wanted{ItemID: m1, Use: c.use, Bytes: 5000 * gb, Promise: true}); *p != (Place{Folder: r.media + c.folder}) {
			t.Errorf("a file for %s goes to %+v", c.use, p)
		}
	}
	if step, waits, err := r.StepRoom(context.Background(), m1); step != "" || waits != "" || err != nil {
		t.Errorf("a step waits: %q %q %v", step, waits, err)
	}
	if now := files(t, r.media); now != was {
		t.Errorf("the library holds %s, and held %s", now, was)
	}
	if now := storetest.Count(t, r.st, rows); now != before {
		t.Errorf("the catalog has %d rows more", now-before)
	}
	back()
	all, err := r.List(context.Background())
	if err != nil || len(all) != 1 || all[0].Name != "media" || all[0].Fields || all[0].Use.Movies != 1 || all[0].State.Size == 0 {
		t.Errorf("the storages are %+v, %v", all, err)
	}
}

func TestL_C21_AFileGoesToItsTitlesStorage(t *testing.T) {
	r := newRig(t)
	fast := r.add("fast")
	if _, err := r.Update(context.Background(), "fast", store.StorageChange{NewTitles: true}, "admin"); err != nil {
		t.Fatal(err)
	}
	storetest.AddItem(t, r.st, m1, "series", "Pioneer One", "")
	storetest.AddItem(t, r.st, m2, "movie", "Big Buck Bunny", "")
	storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_items SET storage_id = $1 WHERE id = $2`, fast.ID, m2)
	for _, c := range []struct {
		what string
		w    Wanted
		want Place
	}{
		{"a new film", Wanted{Kind: "movie", Use: UseNew}, Place{Storage: "fast", Folder: r.fast + "/.work/incoming"}},
		// Also of a series the first storage keeps.
		{"a new episode", Wanted{Kind: "episode", Use: UseNew}, Place{Storage: "fast", Folder: r.fast + "/.work/incoming"}},
		{"a file for a title of the first", Wanted{ItemID: m1, Use: UseNew}, Place{Storage: "media", Folder: r.media + "/.work/incoming"}},
		{"an extra of a title of the first", Wanted{ItemID: m1, Use: UseExtra}, Place{Storage: "media", Folder: r.media + "/.work/extras"}},
		{"a file for a title of the second", Wanted{ItemID: m2, Use: UseReplace}, Place{Storage: "fast", Folder: r.fast + "/.work/replace"}},
	} {
		if p := r.place(c.w); *p != c.want {
			t.Errorf("%s goes to %+v, want %+v", c.what, *p, c.want)
		}
	}
	_, err := r.TakePlace(context.Background(), Wanted{ItemID: x1, Use: UseNew})
	refused(t, "a title there is not", err, storage.RefusedNotFound)
	_, err = r.TakePlace(context.Background(), Wanted{Use: UseNew})
	refused(t, "no kind and no title", err, storage.RefusedBadInput)
	_, err = r.TakePlace(context.Background(), Wanted{Kind: "movie", Use: UseExtra})
	refused(t, "an extra of no title", err, storage.RefusedBadInput)
}

// The room of what is under way is promised: free, less what is promised, less
// what this needs, is not less than what the storage leaves free.
func TestL_C22_TheRoomIsPromised(t *testing.T) {
	r := newRig(t)
	r.add("fast")
	ctx, wait, media := context.Background(), "wait", "media"
	if _, err := r.Update(ctx, "fast", store.StorageChange{NewTitles: true}, "admin"); err != nil {
		t.Fatal(err)
	}
	// 5 % of 1000 GB stay free: 60 GB are left to give, a file's 3 times its size.
	r.room[r.fast] = [2]int64{1000 * gb, 110 * gb}
	film := func(n int64) Wanted {
		return Wanted{Kind: "movie", Use: UseNew, Bytes: n, Promise: true, By: "acquire"}
	}
	asked := film(20 * gb)
	asked.Promise = false
	if p := r.place(asked); p.Waits != "" || p.ID != "" {
		t.Errorf("asked alone it is %+v", p)
	}
	first := r.place(film(10 * gb))
	if first.Waits != "" || first.ID == "" || first.Folder == "" {
		t.Fatalf("the first is %+v", first)
	}
	if p := r.place(film(10*gb + 100*1024*1024)); p.Waits != storage.WaitsNoRoom || p.Folder != "" || p.ID != "" {
		t.Errorf("one more than there is room for is %+v", p)
	}
	second := r.place(film(10*gb - 1))
	if second.Waits != "" || second.ID == first.ID {
		t.Fatalf("the second is %+v", second)
	}
	places := func(want int) {
		t.Helper()
		if n := storetest.Count(t, r.st, `SELECT count(*) FROM com_nalet_katalog_storageplaces`); n != want {
			t.Errorf("%d places are promised, want %d", n, want)
		}
	}
	// Asked for again it is the same place, by its id or by who asks for a file
	// of that size: its own promise is not in its way, and none is added.
	again := film(10*gb - 1)
	if p := r.place(again); p.Waits != "" || p.ID != second.ID {
		t.Errorf("the second asked for again without its id is %+v", p)
	}
	again.Renew = second.ID
	if p := r.place(again); p.Waits != "" || p.ID != second.ID {
		t.Errorf("the second renewed is %+v", p)
	}
	places(2)
	// Another's of that size is another's, and names no place of this one's.
	other := again
	other.By, other.Bytes = "another", gb
	if p := r.place(other); p.Waits != storage.WaitsNoRoom {
		t.Errorf("another's is %+v", p)
	}
	places(2)
	// The storage ran full since: the place is renewed no more, and what it held
	// is let go, so that who asked waits as everyone does.
	r.room[r.fast] = [2]int64{1000 * gb, 90 * gb}
	alone := again
	alone.Promise = false
	if p := r.place(alone); p.Waits != storage.WaitsNoRoom {
		t.Errorf("the second, asked alone, is %+v", p)
	}
	places(2)
	if p := r.place(again); p.Waits != storage.WaitsNoRoom || p.ID != "" || p.Folder != "" {
		t.Errorf("the second renewed on a full storage is %+v", p)
	}
	places(1)
	r.room[r.fast] = [2]int64{1000 * gb, 110 * gb}
	if p := r.place(again); p.Waits != "" || p.ID == "" {
		t.Errorf("the second once there is room again is %+v", p)
	}
	places(2)
	// A place nobody hands a file over to ends 6 hours after it was asked for.
	r.room[r.fast] = [2]int64{1000 * gb, 110 * gb}
	storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_storageplaces SET renewedat = now() - interval '5 hours 59 minutes'`)
	if p := r.place(film(gb)); p.Waits != storage.WaitsNoRoom {
		t.Errorf("before the 6 hours it is %+v", p)
	}
	storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_storageplaces SET renewedat = now() - interval '6 hours 1 minute'`)
	if p := r.place(film(20 * gb)); p.Waits != "" {
		t.Errorf("after the 6 hours it is %+v", p)
	}
	// Full, its new titles go where whenFull says, one step far, and a file for
	// its own title waits all the same.
	if _, err := r.Update(ctx, "fast", store.StorageChange{WhenFull: &media}, "admin"); err != nil {
		t.Fatal(err)
	}
	there := r.place(film(10 * gb))
	if there.Waits != "" || there.Storage != "media" {
		t.Errorf("a new title of a full storage goes to %+v", there)
	}
	// With room on the first choice again it stays where a part of it may lie.
	was := r.room[r.fast]
	r.room[r.fast] = [2]int64{1000 * gb, 900 * gb}
	if p := r.place(film(10 * gb)); p.ID != there.ID || p.Storage != "media" {
		t.Errorf("asked for again it goes to %+v", p)
	}
	r.room[r.fast] = was
	storetest.AddItem(t, r.st, m1, "movie", "Big Buck Bunny", "")
	storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_items SET storage_id = $1`, r.set.Named("fast").ID)
	own := film(10 * gb)
	own.ItemID, own.Use = m1, UseReplace
	if p := r.place(own); p.Waits != storage.WaitsNoRoom || p.Storage != "fast" {
		t.Errorf("a file for a title of a full storage goes to %+v", p)
	}
	if _, err := r.Update(ctx, "fast", store.StorageChange{WhenFull: &wait}, "admin"); err != nil {
		t.Fatal(err)
	}
	// Away is another reason, and leads nowhere else.
	r.Stall(r.fast)
	if p := r.place(film(gb)); p.Waits != storage.WaitsAway || p.Folder != "" {
		t.Errorf("while the storage does not answer it is %+v", p)
	}
}

func (r *rig) step(item, step, status string) {
	r.t.Helper()
	storetest.Exec(r.t, r.st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, createdat, modifiedat, item_id, step, status, attempts)
		VALUES (gen_random_uuid()::varchar, now(), now(), $1, $2, $3, 0)
		ON CONFLICT (item_id, step) DO UPDATE SET status = excluded.status`, item, step, status)
}

// A file handed over holds the place that was asked for it, until its title's
// package is whole; each step asks for its room before its worker gets its
// folders.
func TestL_C22_AStepAsksForItsRoom(t *testing.T) {
	r := newRig(t)
	fast := r.add("fast")
	ctx := context.Background()
	if _, err := r.Update(ctx, "fast", store.StorageChange{NewTitles: true}, "admin"); err != nil {
		t.Fatal(err)
	}
	promised := func() int64 {
		t.Helper()
		uses, err := r.st.StorageUses(ctx, "first")
		if err != nil {
			t.Fatal(err)
		}
		return uses[fast.ID].Promised / gb
	}
	wants := func(what, step, waits string, holds int64) {
		t.Helper()
		s, w, err := r.StepRoom(ctx, m1)
		if s != step || w != waits || err != nil {
			t.Errorf("%s: %q waits for %q, %v; want %q, %q", what, s, w, err, step, waits)
		}
		if got := promised(); got != holds {
			t.Errorf("%s: %d GB are promised, want %d", what, got, holds)
		}
	}
	r.place(Wanted{Kind: "movie", Use: UseNew, Bytes: 10 * gb, Promise: true, By: "acquire"})
	if got := promised(); got != 30 {
		t.Errorf("%d GB are promised to the file", got)
	}
	storetest.AddItem(t, r.st, m1, "movie", "Big Buck Bunny", "")
	path := r.fast + "/.work/incoming/bunny.mkv"
	storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_items SET storage_id = $1`, fast.ID)
	storetest.Exec(t, r.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, sizebytes, isprimary, kind)
		VALUES ('a', $1, $2, $3, true, 'primary')`, m1, path, 10*gb)
	taken := func(by string) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, r.st.Pool(), func(tx pgx.Tx) error {
			return r.Taken(ctx, tx, UseNew, m1, "", path, by, 10*gb)
		}); err != nil {
			t.Fatal(err)
		}
	}
	taken("another")
	if got := promised(); got != 30 {
		t.Errorf("%d GB are promised after another's file", got)
	}
	taken("acquire")
	if got := promised(); got != 20 {
		t.Errorf("%d GB are promised to the title", got)
	}
	r.step(m1, "scan", "done")
	r.room[r.fast] = [2]int64{1000 * gb, 0}
	wants("a title nobody analysed", "", "", 20)
	r.step(m1, "chapter", "in_progress")
	wants("the analysis", "", "", 20)
	r.step(m1, "chapter", "done")
	wants("the transcode without room", "transcode", storage.WaitsNoRoom, 20)
	r.room[r.fast] = [2]int64{1000 * gb, 70 * gb}
	wants("the transcode with its room", "transcode", "", 20)
	// It stays promised for as long as the title is under way.
	r.step(m1, "transcode", "in_progress")
	storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_storageplaces SET renewedat = now() - interval '3 days'`)
	if got := promised(); got != 20 {
		t.Errorf("%d GB are promised to a title encoded for days", got)
	}
	r.step(m1, "transcode", "done")
	wants("the package", "package", "", 10)
	back := r.Stall(r.fast)
	wants("the package while the storage does not answer", "package", storage.WaitsAway, 10)
	back()
	r.step(m1, "package", "done")
	wants("a packaged title", "", "", 0+10)
	if err := store.PlaceOver(ctx, r.st.Pool(), m1, ""); err != nil {
		t.Fatal(err)
	}
	if got := promised(); got != 0 {
		t.Errorf("%d GB are promised to a packaged title", got)
	}
}

func TestL_C22_AnExtraAsksForItsRoom(t *testing.T) {
	r := newRig(t)
	r.add("fast")
	ctx := context.Background()
	storetest.AddItem(t, r.st, m1, "movie", "Big Buck Bunny", "")
	storetest.Exec(t, r.st, `INSERT INTO com_nalet_katalog_itemextras (id, item_id, kind, title, registeredby, state)
		VALUES ($1, $2, 'trailer', 'Trailer', 'api', 'transcoding')`, x1, m1)
	r.room[r.media] = [2]int64{1000 * gb, 30 * gb} // 1 % stays free
	if w, err := r.ExtraRoom(ctx, m1, x1, 11*gb, false); w != storage.WaitsNoRoom || err != nil {
		t.Errorf("22 GB in 20 wait for %q, %v", w, err)
	}
	for range 2 {
		if w, err := r.ExtraRoom(ctx, m1, x1, 9*gb, false); w != "" || err != nil {
			t.Errorf("18 GB in 20 wait for %q, %v", w, err)
		}
	}
	storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_storageplaces SET renewedat = now() - interval '3 days'`)
	if w, err := r.ExtraRoom(ctx, m1, "another", 9*gb, true); w != storage.WaitsNoRoom || err != nil {
		t.Errorf("beside an extra under way 9 GB wait for %q, %v", w, err)
	}
	storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_itemextras SET state = 'ready'`)
	if w, err := r.ExtraRoom(ctx, m1, "another", 9*gb, true); w != "" || err != nil {
		t.Errorf("once it is ready 9 GB wait for %q, %v", w, err)
	}
}
