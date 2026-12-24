package itemactions

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

const theOther = "01010101-0000-4000-8000-000000000001"

// alsoAt adds another title whose file the catalog has at path.
func (f *replacing) alsoAt(t *testing.T, path string) {
	t.Helper()
	storetest.AddItem(t, f.st, theOther, "movie", "The other", "")
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary) VALUES ('a-other', $1, $2, true)`,
		theOther, path)
}

// drop has the film given its new file, the old one asked to go.
func (f *replacing) drop(t *testing.T) graph.ReplaceSourceResult {
	t.Helper()
	res, err := f.svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: f.cur, DeleteOldFile: true})
	if err != nil || !res.Replaced {
		t.Fatalf("ReplaceSource: %+v, %v", res, err)
	}
	return res
}

func secondName(t *testing.T, old, name string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(old, name); err != nil {
		t.Fatal(err)
	}
}

// otherSpelling renames the old file to name, and answers the path spelled as
// spelled; the test is skipped where the disk takes the two for two names.
func (f *replacing) otherSpelling(t *testing.T, name, spelled string) string {
	t.Helper()
	p := f.write(t, "media/"+name, 1000)
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_playbackassets SET path = $2 WHERE id = $1`, "a-bunny", p)
	f.old = p
	alias := filepath.Join(filepath.Dir(p), spelled)
	if !there(alias) {
		t.Skip("the disk takes two spellings of a name for two names")
	}
	return alias
}

// An old file that something of the catalog reaches by another path stays, and
// the answer says so; so does one of which it cannot be told.
func TestAnOldFileReachedByAnotherPathStays(t *testing.T) {
	for name, c := range map[string]struct {
		set  func(t *testing.T, f *replacing)
		says string
	}{
		"through a linked folder": {func(t *testing.T, f *replacing) {
			link(t, filepath.Dir(f.old), filepath.Join(f.dir, "media", "linked"))
			f.alsoAt(t, filepath.Join(f.dir, "media", "linked", filepath.Base(f.old)))
		}, "it is a file of item " + theOther + " too, by "},
		"by a link of another name": {func(t *testing.T, f *replacing) {
			p := filepath.Join(f.dir, "media", "Other.mkv")
			link(t, f.old, p)
			f.alsoAt(t, p)
		}, "it is a file of item " + theOther + " too, by "},
		"by a relative link to a link in a linked folder": {func(t *testing.T, f *replacing) {
			first, p := filepath.Join(f.dir, "media", "a", "First.mkv"), filepath.Join(f.dir, "media", "b", "Second.mkv")
			mkdir(t, filepath.Dir(first))
			mkdir(t, filepath.Dir(p))
			link(t, "../"+filepath.Base(f.old), first)
			link(t, filepath.Dir(first), filepath.Join(f.dir, "media", "b", "in"))
			link(t, "in/First.mkv", p)
			f.alsoAt(t, p)
		}, "it is a file of item " + theOther + " too, by "},
		"by a link, though the file has a second name": {func(t *testing.T, f *replacing) {
			secondName(t, f.old, filepath.Join(f.dir, "media", "Second name.mkv"))
			p := filepath.Join(f.dir, "media", "Other.mkv")
			link(t, f.old, p)
			f.alsoAt(t, p)
		}, "it is a file of item " + theOther + " too, by "},
		"by a link on another volume": {func(t *testing.T, f *replacing) {
			p := filepath.Join(f.dir, "volume", "Other.mkv")
			mkdir(t, filepath.Dir(p))
			link(t, f.old, p)
			f.alsoAt(t, p)
		}, "it is a file of item " + theOther + " too, by "},
		"in other letter case": {func(t *testing.T, f *replacing) {
			f.alsoAt(t, f.otherSpelling(t, "Small Copy.mkv", "small copy.MKV"))
		}, "it is a file of item " + theOther + " too, by "},
		"in other letter case, though the file has a second name": {func(t *testing.T, f *replacing) {
			alias := f.otherSpelling(t, "Small Copy.mkv", "small copy.MKV")
			secondName(t, f.old, filepath.Join(f.dir, "media", "Second name.mkv"))
			f.alsoAt(t, alias)
		}, "it is a file of item " + theOther + " too, by "},
		"in another Unicode form, though the file has a second name": {func(t *testing.T, f *replacing) {
			alias := f.otherSpelling(t, "Caf\u00e9.mkv", "Cafe\u0301.mkv")
			secondName(t, f.old, filepath.Join(f.dir, "media", "Second name.mkv"))
			f.alsoAt(t, alias)
		}, "it is a file of item " + theOther + " too, by "},
		"an extra, by a link": {func(t *testing.T, f *replacing) {
			p := filepath.Join(f.dir, "extras", "Featurette.mkv")
			link(t, f.old, p)
			storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemextras (id, item_id, kind, title, registeredby, sourcepath)
				VALUES ('x-by-link', $1, 'other', 'Other', 'api', $2)`, bunny, p)
		}, "it is extra x-by-link of item " + bunny + ", by "},
		"an original the library keeps": {func(t *testing.T, f *replacing) {
			storetest.AddItem(t, f.st, theOther, "movie", "The other", "")
			storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, arrivalpath, sizebytes)
				VALUES ('src-other', $1, 'x.mkv', $2, 1000)`, theOther, f.old)
		}, "it is an original of item " + theOther},
		"a link that leads in a circle": {func(t *testing.T, f *replacing) {
			p := filepath.Join(f.dir, "media", "Circle.mkv")
			link(t, "Circle.mkv", p)
			f.alsoAt(t, p)
		}, "whether it is the file of item " + theOther + " at "},
		"a folder's link that leads in a circle": {func(t *testing.T, f *replacing) {
			link(t, "circle", filepath.Join(f.dir, "media", "circle"))
			f.alsoAt(t, filepath.Join(f.dir, "media", "circle", "Other.mkv"))
		}, "whether it is the file of item " + theOther + " at "},
		"a folder that may not be read": {func(t *testing.T, f *replacing) {
			if os.Geteuid() == 0 {
				t.Skip("nothing is kept from root")
			}
			p := f.write(t, "media/closed/Other.mkv", 10)
			f.alsoAt(t, p)
			if err := os.Chmod(filepath.Dir(p), 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(filepath.Dir(p), 0o755) })
		}, "whether it is the file of item " + theOther + " at "},
		"the old file is a folder's link": {func(t *testing.T, f *replacing) {
			p := f.write(t, "media/other/Other.mkv", 10)
			if err := os.Remove(f.old); err != nil {
				t.Fatal(err)
			}
			link(t, filepath.Dir(p), f.old)
			f.alsoAt(t, filepath.Join(f.old, "Other.mkv"))
		}, "it leads to a folder"},
		"a volume that is not mounted": {func(t *testing.T, f *replacing) {
			if err := os.RemoveAll(filepath.Join(f.dir, "extras")); err != nil {
				t.Fatal(err)
			}
			mkdir(t, filepath.Join(f.dir, "extras"))
		}, "is missing or empty"},
		"a library's folder on a volume that is not mounted": {func(t *testing.T, f *replacing) {
			folderOn(t, f.st, "archive", "/shows")
			f.alsoAt(t, filepath.Join(f.dir, "archive", "shows", "Other.mkv"))
		}, "the volume of the library's folder archive:/shows is not mounted"},
		"a link into a volume that is not mounted": {func(t *testing.T, f *replacing) {
			storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_itemextras`)
			if err := os.RemoveAll(filepath.Join(f.dir, "extras")); err != nil {
				t.Fatal(err)
			}
			p := filepath.Join(f.dir, "media", "Away.mkv")
			link(t, filepath.Join(f.dir, "extras", "Away.mkv"), p)
			f.alsoAt(t, p)
		}, "whose folder is not there"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newReplacing(t)
			c.set(t, f)
			res := f.drop(t)
			if res.OldFileDeleted || !there(f.old) || !strings.Contains(res.Message, "; the old file is kept: ") ||
				!strings.Contains(res.Message, c.says) {
				t.Errorf("%+v; the old file is there: %v; want it kept, saying %q", res, there(f.old), c.says)
			}
		})
	}
}

// An old file nothing else of the catalog needs is deleted: also one another
// title has under a second name of its own (a hard link), which stays, and one
// that is a link itself, whose file another title has.
func TestAnOldFileNothingElseReachesIsDeleted(t *testing.T) {
	for name, set := range map[string]func(t *testing.T, f *replacing) (stays string){
		"alone": func(t *testing.T, f *replacing) string { return "" },
		"a second name in its folder": func(t *testing.T, f *replacing) string {
			p := filepath.Join(filepath.Dir(f.old), "Second name.mkv")
			secondName(t, f.old, p)
			f.alsoAt(t, p)
			return p
		},
		"a second name in another folder": func(t *testing.T, f *replacing) string {
			p := filepath.Join(filepath.Dir(f.old), "other", filepath.Base(f.old))
			secondName(t, f.old, p)
			f.alsoAt(t, p)
			return p
		},
		"a file of its name in another folder": func(t *testing.T, f *replacing) string {
			p := f.write(t, "media/other/"+filepath.Base(f.old), 1000)
			f.alsoAt(t, p)
			return p
		},
		"a link that leads nowhere": func(t *testing.T, f *replacing) string {
			p := filepath.Join(f.dir, "media", "Nowhere.mkv")
			link(t, filepath.Join(f.dir, "media", "none.mkv"), p)
			f.alsoAt(t, p)
			return ""
		},
		"the old file is the link": func(t *testing.T, f *replacing) string {
			p := filepath.Join(f.dir, "media", "The file.mkv")
			if err := os.Rename(f.old, p); err != nil {
				t.Fatal(err)
			}
			link(t, p, f.old)
			f.alsoAt(t, p)
			return p
		},
		"the title's own original": func(t *testing.T, f *replacing) string {
			storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, arrivalpath, sizebytes)
				VALUES ('src-own', $1, 'x.mkv', $2, 1000)`, bunny, f.old)
			return ""
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newReplacing(t)
			stays := set(t, f)
			res := f.drop(t)
			if !res.OldFileDeleted || there(f.old) || !strings.Contains(res.Message, "; the old file is deleted;") {
				t.Errorf("%+v; the old file is there: %v", res, there(f.old))
			}
			if stays != "" {
				if _, err := os.Stat(stays); err != nil {
					t.Errorf("the other title's file is gone: %v", err)
				}
			}
		})
	}
}

// The new file is the old one's name in other letter case: it stays.
func TestANewFileThatIsTheOldInOtherLetterCaseStays(t *testing.T) {
	f := newReplacing(t)
	f.cur = f.otherSpelling(t, "Small Copy.mkv", "small copy.mkv")
	res := f.drop(t)
	if res.OldFileDeleted || !there(f.cur) || !strings.Contains(res.Message, "the old file is kept: the new one leads to it") {
		t.Errorf("%+v; the title's file is there: %v", res, there(f.cur))
	}
}

// waits is until n of the test catalog's sessions wait for a lock of the kind.
func waits(t *testing.T, on *pgx.Conn, kind string, n int) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if waiting(t, on, kind) >= n {
			return
		}
	}
	t.Fatalf("%d never waited", n)
}

// waiting is how many of the sessions of the test catalog of on wait for a lock of
// the kind; the tests of other packages run beside it, each in a schema of its own
// (an advisory lock names none).
func waiting(t *testing.T, on *pgx.Conn, kind string) (n int) {
	t.Helper()
	if err := on.QueryRow(context.Background(), `SELECT count(*) FROM pg_locks l WHERE NOT l.granted AND l.locktype = $1
		AND l.pid IN (SELECT h.pid FROM pg_locks h JOIN pg_class c ON c.oid = h.relation
				WHERE h.granted AND c.relnamespace = to_regnamespace(current_schema())
			UNION SELECT l.pid WHERE $1 = 'advisory' OR l.relation IN (
			to_regclass('com_nalet_katalog_playbackassets'), to_regclass('com_nalet_katalog_itemsources')))`, kind).
		Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A session of another catalog on the server that waits is none of this one's: a
// test that took it for its own went on before its replace was that far.
func TestAWaitInAnotherCatalogIsNoneOfThisOnes(t *testing.T) {
	ctx := context.Background()
	f, other := newReplacing(t), newReplacing(t)
	holds, err := other.beside(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := holds.Exec(ctx, `LOCK TABLE com_nalet_katalog_playbackassets IN ROW EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	asks := other.beside(t)
	go func() {
		_, err := asks.Exec(ctx, `BEGIN; LOCK TABLE com_nalet_katalog_items IN ACCESS SHARE MODE;
			LOCK TABLE com_nalet_katalog_playbackassets IN SHARE MODE; COMMIT`)
		ended <- err
	}()
	waits(t, other.beside(t), "relation", 1)
	if n := waiting(t, f.beside(t), "relation"); n != 0 {
		t.Errorf("%d of this catalog's sessions wait; want none", n)
	}
	if err := holds.Rollback(ctx); err != nil {
		t.Error(err)
	}
	if err := <-ended; err != nil {
		t.Error(err)
	}
}

// beside is a connection to the test catalog that is none of its pool's.
func (f *replacing) beside(t *testing.T) *pgx.Conn {
	t.Helper()
	c, err := pgx.ConnectConfig(context.Background(), f.st.Pool().Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	return c
}

// What another writer is writing as the old file is to go is waited for, and
// counts; so does what became of the file meanwhile. One that takes too long
// keeps the file.
func TestTheOldFileIsAskedForOnceMoreAsItGoes(t *testing.T) {
	for name, c := range map[string]struct {
		then  func(t *testing.T, f *replacing, tx pgx.Tx)
		wait  time.Duration
		goes  bool
		says  string
		still string
	}{
		"a title takes it": {then: func(t *testing.T, f *replacing, tx pgx.Tx) {
			if err := tx.Commit(context.Background()); err != nil {
				t.Error(err)
			}
		}, says: "it is a file of item " + theOther + " too, by "},
		"no title takes it": {then: func(t *testing.T, f *replacing, tx pgx.Tx) { _ = tx.Rollback(context.Background()) },
			goes: true, says: "deleted"},
		"another file takes its place": {then: func(t *testing.T, f *replacing, tx pgx.Tx) {
			if err := os.Rename(f.write(t, "elsewhere.mkv", 77), f.old); err != nil {
				t.Error(err)
			}
			_ = tx.Rollback(context.Background())
		}, says: "it changed meanwhile"},
		"it is written where it lies": {then: func(t *testing.T, f *replacing, tx pgx.Tx) {
			f.write(t, "media/"+filepath.Base(f.old), 1001)
			_ = tx.Rollback(context.Background())
		}, says: "it changed meanwhile"},
		"it is written where it lies, as long as it was": {then: func(t *testing.T, f *replacing, tx pgx.Tx) {
			f.write(t, "media/"+filepath.Base(f.old), 1000)
			_ = tx.Rollback(context.Background())
		}, says: "it changed meanwhile"},
		"the other never ends": {wait: 200 * time.Millisecond, says: "whether the catalog holds it still could not be read: "},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			f := newReplacing(t)
			f.svc.fileWait = c.wait
			p := filepath.Join(f.dir, "media", "Other.mkv")
			link(t, f.old, p)
			storetest.AddItem(t, f.st, theOther, "movie", "The other", "")
			tx, err := f.beside(t).Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(ctx, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary)
				VALUES ('a-other', $1, $2, true)`, theOther, p); err != nil {
				t.Fatal(err)
			}
			done := make(chan graph.ReplaceSourceResult, 1)
			go func() {
				res, err := f.svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: f.cur, DeleteOldFile: true})
				if err != nil {
					t.Error(err)
				}
				done <- res
			}()
			if c.then != nil {
				waits(t, f.beside(t), "relation", 1)
				c.then(t, f, tx)
			}
			res := <-done
			if res.OldFileDeleted != c.goes || there(f.old) == c.goes || !strings.Contains(res.Message, "the old file is "+
				map[bool]string{true: "", false: "kept: "}[c.goes]+c.says) {
				t.Errorf("%+v; the old file is there: %v", res, there(f.old))
			}
		})
	}
}

// An old file whose name an ingest or a scan holds now is being taken in: it
// stays.
func TestAnOldFileBeingTakenInStays(t *testing.T) {
	f := newReplacing(t)
	if _, err := f.beside(t).Exec(context.Background(),
		`SELECT pg_advisory_lock(hashtext('com_nalet_katalog_playbackassets:' || $1))`, f.old); err != nil {
		t.Fatal(err)
	}
	res := f.drop(t)
	if res.OldFileDeleted || !there(f.old) || !strings.Contains(res.Message, "the old file is kept: an ingest or a scan has its name now") {
		t.Errorf("%+v; the old file is there: %v", res, there(f.old))
	}
}

// A catalog that cannot be asked keeps the file.
func TestAnOldFileStaysWhereTheCatalogCannotBeAsked(t *testing.T) {
	f := newReplacing(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	gone, said := f.svc.dropOldFile(ctx, f.st.Pool(), source{itemID: bunny, path: f.old}, f.cur, true, nil)
	if gone || !there(f.old) || !strings.Contains(said, "whether the catalog holds it still could not be read: ") {
		t.Errorf("%v, %q; the old file is there: %v", gone, said, there(f.old))
	}
}

// A replace whose old file is asked to go asks for no second connection while
// it holds its file's name: with as many ingests or scans of the name waiting
// as the pool has other connections, it ends.
func TestAReplaceNeedsNoSecondConnection(t *testing.T) {
	t.Run("legacy", func(t *testing.T) {
		f := newReplacing(t)
		needsNoSecondConnection(t, f, f.svc, f.cur, f.cur)
	})
	t.Run("v2", func(t *testing.T) {
		iv := newInVersion(t)
		needsNoSecondConnection(t, iv.f, iv.svc, iv.handed, iv.arrive)
	})
}

// needsNoSecondConnection gives the film the file at path, whose name the
// replace locks is name.
func needsNoSecondConnection(t *testing.T, f *replacing, svc *Service, path, name string) {
	t.Helper()
	pool, first := f.st.Pool(), f.beside(t)
	const lock = `hashtext('com_nalet_katalog_playbackassets:' || $1)`
	if _, err := first.Exec(context.Background(), `SELECT pg_advisory_lock(`+lock+`)`, name); err != nil {
		t.Fatal(err)
	}
	done := make(chan string, 1)
	go func() {
		res, err := svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: path, DeleteOldFile: true})
		if err != nil || !res.OldFileDeleted && !res.OldFileSuperseded {
			t.Errorf("%+v, %v", res, err)
		}
		done <- res.Message
	}()
	waits(t, first, "advisory", 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var all sync.WaitGroup
	n := int(pool.Config().MaxConns) - 1
	for range n {
		all.Add(1)
		go func() {
			defer all.Done()
			tx, err := pool.Begin(ctx)
			if err != nil {
				return
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			_, _ = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(`+lock+`)`, name)
			<-ctx.Done() // the pool stays full until the replace is done
		}()
	}
	waits(t, first, "advisory", n+1)
	if _, err := first.Exec(context.Background(), `SELECT pg_advisory_unlock(`+lock+`)`, name); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
		cancel()
	case <-time.After(15 * time.Second):
		t.Errorf("the replace waits for a second connection of the pool's %d", pool.Config().MaxConns)
		cancel()
		<-done
	}
	all.Wait()
}
