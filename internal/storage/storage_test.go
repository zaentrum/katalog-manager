package storage

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// two is a set of the storage media and the storage fast, both with their
// marks, that answer within a short time or not at all.
func two(t *testing.T) (s *Set, media, fast *Disk) {
	t.Helper()
	Hook(t, Hooks{Limit: 200 * time.Millisecond})
	dir := t.TempDir()
	s = &Set{}
	t.Cleanup(func() { s.Put("", nil) })
	s.Put("platform", []Storage{{ID: "m", Name: First, Root: dir + "/media", NewTitles: true, LeaveFree: 1, WhenFull: Wait},
		{ID: "f", Name: "fast", Root: dir + "/fast", LeaveFree: 5, WhenFull: Wait}}, dir+"/share")
	for _, d := range s.All() {
		if err := os.Mkdir(d.Root, 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := WriteMark(d.Root, d.Mark()); err != nil {
			t.Fatal(err)
		}
		if err := d.Ask(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	return s, s.Named(First), s.Named("fast")
}

func away(t *testing.T, what string, err error) {
	t.Helper()
	var is *Away
	if !errors.As(err, &is) || is.Storage == "" {
		t.Errorf("%s: %v, want a storage that is away", what, err)
	}
}

// fifo puts a named pipe at path: whoever opens it waits for ever, as an access
// to a share whose server is off does.
func fifo(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { // lets the ones that wait go
		if f, err := os.OpenFile(path, os.O_RDWR, 0); err == nil {
			_ = f.Close()
		}
	})
}

// Only its own mark says that a storage is there.
func TestL_C23_OnlyItsMarkSaysThatAStorageIsThere(t *testing.T) {
	_, _, fast := two(t)
	mark := filepath.Join(fast.Root, MarkFile)
	own, err := os.ReadFile(mark)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		put  func()
	}{
		{"missing", func() { _ = os.Rename(fast.Root, fast.Root+"-gone") }},
		{"empty", func() { _ = os.Mkdir(fast.Root, 0o755) }},
		{"another's", func() {
			b, _ := json.Marshal(Mark{Platform: "another", Storage: "f", Name: "fast"})
			_ = os.WriteFile(mark, b, 0o644)
		}},
		{"another storage's", func() {
			b, _ := json.Marshal(Mark{Platform: "platform", Storage: "g", Name: "fast"})
			_ = os.WriteFile(mark, b, 0o644)
		}},
		{"no mark", func() { _ = os.WriteFile(mark, []byte("{"), 0o644) }},
		{"not answering", func() { fifo(t, mark) }},
	} {
		c.put()
		began := time.Now()
		away(t, c.name, fast.Ask(context.Background()))
		if took := time.Since(began); took > time.Second {
			t.Errorf("%s: it took %s to say so", c.name, took)
		}
		away(t, c.name+", as it was asked last", fast.Connected())
		if s := fast.State(); s.Word != IsAway || s.Size == 0 {
			t.Errorf("%s: its state is %+v, and what it said last is kept", c.name, s)
		}
	}
	if f, err := os.OpenFile(mark, os.O_RDWR, 0); err == nil { // the one that waits goes
		_ = f.Close()
	}
	if err := os.Remove(mark); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mark, own, 0o644); err != nil {
		t.Fatal(err)
	}
	for range 50 { // the question before is out for a moment more
		if err = fast.Ask(context.Background()); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil || fast.State().Word == IsAway {
		t.Errorf("with its mark again it is %v, %+v", err, fast.State())
	}
}

// One question is open at a time, however many ask: a share that does not
// answer takes one thread, and who asks after its time is told at once.
func TestL_C23_OneQuestionIsOpenAtATime(t *testing.T) {
	_, media, fast := two(t)
	var asked atomic.Int32
	over := make(chan struct{})
	fast.mu.Lock()
	fast.before = func(op, _ string) {
		if op == "mark" {
			asked.Add(1)
			<-over
		}
	}
	fast.mu.Unlock()
	told := make(chan error, 30)
	for range 30 {
		go func() { told <- fast.Ask(context.Background()) }()
	}
	for range 30 {
		away(t, "asked by many", <-told)
	}
	began := time.Now()
	away(t, "asked after its time", fast.Ask(context.Background()))
	if took := time.Since(began); took > 100*time.Millisecond {
		t.Errorf("it took %s to say what is known", took)
	}
	if n := asked.Load(); n != 1 {
		t.Errorf("%d questions are open", n)
	}
	if err := media.Ask(context.Background()); err != nil {
		t.Errorf("the other storage: %v", err)
	}
	close(over)
}

func TestL_C22_HowFullAStorageIs(t *testing.T) {
	for _, c := range []struct {
		leave      int
		size, free int64
		want       string
	}{
		{5, 1000, 100, Connected}, {5, 1000, 99, NearlyFull}, {5, 1000, 51, NearlyFull}, {5, 1000, 50, Full}, {5, 1000, 0, Full},
		{1, 1000, 20, Connected}, {50, 1000, 999, NearlyFull},
	} {
		if got := stateOf(c.leave, c.size, c.free); got != c.want {
			t.Errorf("%d of %d free, %d %% left free: %s, want %s", c.free, c.size, c.leave, got, c.want)
		}
	}
}

// With one storage a set has none, and nothing is asked.
func TestL_C20_OneStorageIsNoSet(t *testing.T) {
	s := &Set{}
	s.Put("platform", []Storage{{ID: "m", Name: First, Root: t.TempDir()}})
	if s.Several() || s.Holding("/anything") != nil || index.all.Load() != nil || diskOf("/anything") != nil {
		t.Error("one storage counts as several")
	}
	var none *Set
	if none.Several() || none.ByID("m") != nil {
		t.Error("no set has storages")
	}
}

func TestL_C20_AFileLiesOnTheStorageItsNameSays(t *testing.T) {
	s, media, fast := two(t)
	for path, want := range map[string]*Disk{media.Root + "/movies/x": media, fast.Root: fast, fast.Root + "/a": fast,
		fast.Root + "er/a": nil, "/elsewhere": nil, filepath.Dir(media.Root) + "/share/x": media} {
		if got := s.Holding(path); got != want {
			t.Errorf("%s lies on %v, want %v", path, got, want)
		}
	}
	if d := diskOf(UnknownRoot("x") + "/movies"); d == nil || d.Connected() == nil {
		t.Error("a storage this process does not know is there")
	}
	// It stays the one it was when its fields change, with what is known of it.
	s.Put("platform", []Storage{{ID: "m", Name: First, Root: media.Root}, {ID: "f", Name: "fast", Root: fast.Root, LeaveFree: 9}})
	if d := s.Named("fast"); d.LeaveFree != 9 || d.State().Size == 0 || d.Connected() != nil {
		t.Errorf("it is %+v", d.State())
	}
}

func TestL_C20_AVolumeIsTried(t *testing.T) {
	Hook(t, Hooks{OneCase: true})
	unfit := func(what, root, why string, others ...string) {
		t.Helper()
		var is *Unfit
		if err := Try(root, others...); !errors.As(err, &is) || is.Why != why {
			t.Errorf("%s: %v, want %s", what, err, why)
		}
	}
	root := t.TempDir()
	if err := Try(root); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{root + "/movies", root + "/.work"} {
		all, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range all {
			if strings.HasPrefix(e.Name(), ".storage") {
				t.Errorf("%s was left in %s", e.Name(), dir)
			}
		}
	}
	if err := Try(filepath.Join(root, "none")); !errors.Is(err, ErrNotMounted) {
		t.Errorf("a volume that is not mounted: %v", err)
	}
	same := filepath.Join(t.TempDir(), "same")
	if err := os.Symlink(root, same); err != nil {
		t.Fatal(err)
	}
	if err := Try(same, root); !errors.Is(err, ErrSameVolume) {
		t.Errorf("a volume that is another storage: %v", err)
	}
	if os.Getuid() != 0 {
		shut := t.TempDir()
		if err := os.Chmod(shut, 0o555); err != nil {
			t.Fatal(err)
		}
		unfit("a volume that can't be written to", shut, CantWrite)
	}
	// Whether the disk of this machine tells A from a decides what it says.
	Hook(t, Hooks{})
	if _, err := os.Stat(strings.ToUpper(root)); err == nil {
		unfit("a disk without capitals", root, NoCapitals)
	} else if err := Try(root); err != nil {
		t.Errorf("a disk with capitals: %v", err)
	}
}

// A mark is written once: whoever comes later finds it.
func TestL_C20_AMarkIsWrittenOnce(t *testing.T) {
	root := t.TempDir()
	first, second := Mark{"p", "1", "fast"}, Mark{"p", "2", "fast"}
	for _, m := range []Mark{first, second} {
		if got, err := WriteMark(root, m); err != nil || got != first {
			t.Errorf("the mark is %+v, %v", got, err)
		}
	}
	if err := RemoveMark(root, second); err == nil {
		t.Error("another's mark was taken away")
	}
	if err := RemoveMark(root, first); err != nil {
		t.Error(err)
	}
	if all, err := os.ReadDir(root); err != nil || len(all) != 0 {
		t.Errorf("%v is left, %v", all, err)
	}
}

func TestL_C20_TheSentences(t *testing.T) {
	for want, got := range map[string]*Refused{
		"No volume with this name is mounted.":                                                           Refuse(RefusedVolumeUnknown),
		"Storages need the library layout v2.":                                                           Refuse(RefusedLayoutLegacy),
		"The volume holds a library's folder or files of titles.":                                        Refuse(RefusedInUse),
		"The volume is a storage of another platform.":                                                   Refuse(RefusedMarked),
		"The volume can't be a storage: it can't be written to.":                                         RefuseUnfit(CantWrite),
		"The volume can't be a storage: a file can't be renamed on it.":                                  RefuseUnfit(CantRename),
		"The volume can't be a storage: it doesn't tell capitals from small letters.":                    RefuseUnfit(NoCapitals),
		"12 titles lie on this storage.":                                                                 RefuseHolds(12),
		"1 title lies on this storage.":                                                                  RefuseHolds(1),
		"12 titles are on their way to this storage.":                                                    RefuseOnTheWay(12),
		"1 title is on its way to this storage.":                                                         RefuseOnTheWay(1),
		"The storage “fast” is away. Nothing was changed.":                                               RefuseAway("fast"),
		"The storage of this title is away.":                                                             RefuseAway(""),
		"This title is kept on the storage “fast”. Put the file into its folder “/fast/.work/incoming”.": RefuseOther("fast", "/fast/.work/incoming", ""),
		"This title is kept on the storage “fast”. Put the file into its folder “/fast/.work/incoming”. Its name is “fast:/.work/incoming”.": RefuseOther("fast", "/fast/.work/incoming", "fast:/.work/incoming"),
	} {
		if got.Message != want || got.Status < 400 || got.Code == "" {
			t.Errorf("%+v, want %q", got, want)
		}
	}
}
