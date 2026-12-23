package itemactions

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// takeTheTurn has another connection hold the turn of the removals that delete
// files until leave.
func (r *removing) takeTheTurn(t *testing.T) (leave func()) {
	t.Helper()
	tx, err := r.st.Pool().Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := lockTurn(tx); err != nil {
		t.Fatal(err)
	}
	return func() { _ = tx.Rollback(context.Background()) }
}

func lockTurn(tx pgx.Tx) error {
	_, err := tx.Exec(context.Background(), `SELECT pg_advisory_xact_lock(hashtext('katalog-removed-files/' || current_schema()))`)
	return err
}

// waiting waits until n connections of this catalog's database wait for the
// turn.
func (r *removing) waiting(t *testing.T, n int) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if storetest.Count(t, r.st, `SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND NOT granted
			AND objid = (hashtext('katalog-removed-files/' || current_schema())::bigint & 4294967295)::oid`) >= n {
			return
		}
	}
	t.Fatalf("never %d waited for the turn", n)
}

// While another removal deletes files, the first item is refused after a wait,
// nothing removed. A removal without the files waits for no one.
func TestAFirstItemWithoutATurnRefusesTheRemoval(t *testing.T) {
	both(t, func(t *testing.T, layout string) {
		ctx := context.Background()
		r := newRemoving(t, layout)
		r.svc.turnWait = time.Second
		leave := r.takeTheTurn(t)
		begin := time.Now()
		_, err := r.svc.RemoveItem(ctx, series, true, true, "")
		if took := time.Since(begin); took > 4*r.svc.turnWait {
			t.Errorf("it was refused after %s: it waited more than once", took)
		}
		refusal(t, err, codeItemBusy, "nothing was removed", "another removal is deleting files, try again")
		r.untouched(t, "refused", rmAll()...)
		if res, err := r.svc.RemoveItem(ctx, rmElsewhere, false, false, ""); err != nil || !res.Deleted {
			t.Errorf("without the files: %+v, %v", res, err)
		}
		leave()
		if res, err := r.svc.RemoveItem(ctx, series, true, true, ""); err != nil || res.ItemsRemoved != 6 {
			t.Errorf("once the other is done: %+v, %v", res, err)
		}
	})
}

// A later item of a series waits for its turn again: it goes when it gets one,
// and else the series stops there, saying what is gone and what is left.
func TestALaterItemWaitsAgainForItsTurn(t *testing.T) {
	for _, ends := range []bool{true, false} {
		r := newRemoving(t, "legacy")
		r.svc.turnWait = 150 * time.Millisecond
		done := make(chan struct{})
		took := make(chan error, 1)
		r.re.asItGoes(rmDirect, func() { // it has the turn: the next is another's
			tx, err := r.st.Pool().Begin(context.Background())
			if err != nil {
				t.Error(err)
				return
			}
			go func() {
				defer func() { _ = tx.Rollback(context.Background()) }()
				took <- lockTurn(tx)
				if ends {
					time.Sleep(350 * time.Millisecond) // more than two waits
					return
				}
				<-done
			}()
			r.waiting(t, 1)
		})
		begin := time.Now()
		res, err := r.svc.RemoveItem(context.Background(), series, true, true, "")
		took2 := time.Since(begin)
		close(done)
		if err := <-took; err != nil {
			t.Fatal(err)
		}
		if ends {
			if err != nil || res.ItemsRemoved != 6 || len(res.Errors) != 0 {
				t.Errorf("RemoveItem: %+v, %v", res, err)
			}
			continue
		}
		msg := refusal(t, err, codeRemovalUnfinished, "1 of 6 items were removed", "another removal is deleting files, try again", "5 left")
		if strings.Contains(msg, "may be gone") {
			t.Errorf("%q says that something of the item that stays may be gone", msg)
		}
		if r.has(t, rmDirect) || there(r.original[rmDirect]) {
			t.Error("the item said to be gone is not")
		}
		r.untouched(t, "without a turn", series, rmSeason, rmRetired, rmSeasonal, rmSeasonalRetired)
		if took2 < turnTries*r.svc.turnWait || took2 > 20*time.Second {
			t.Errorf("it stopped after %s", took2)
		}
	}
}

// What comes after the turn in an item's transaction waits as long as it did.
func TestAfterItsTurnAnItemWaitsAsBefore(t *testing.T) {
	ctx := context.Background()
	r := newRemoving(t, "legacy")
	tx, err := r.st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var before, after string
	if err := tx.QueryRow(ctx, `SELECT current_setting('lock_timeout')`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if err := (&removal{s: r.svc}).takeTurn(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, `SELECT current_setting('lock_timeout')`).Scan(&after); err != nil || after != before {
		t.Errorf("lock_timeout is %s, %v; it was %s", after, err, before)
	}
}

// A removal whose caller goes before anything of it was deleted deletes nothing:
// while it waits for its turn, as its item is asked for, and as its files are.
// One that has begun runs to its end.
func TestARemovalWhoseCallerHasGone(t *testing.T) {
	// reached by a link, so that every look goes over the files
	kept := func(t *testing.T, r *removing) {
		by := filepath.Join(r.root(), "By.mkv")
		link(t, r.original[rmDirect], by)
		r.share(t, rmElsewhere, by)
	}
	atLook := func(r *removing, nth int, leave func()) {
		looks := 0
		r.svc.looking = func(stage string) {
			if stage == "to look" {
				if looks++; looks == nth {
					leave()
				}
			}
		}
	}
	for name, lay := range map[string]func(t *testing.T, r *removing, leave func()){
		"waiting for its turn": func(t *testing.T, r *removing, leave func()) {
			r.svc.turnWait = time.Minute
			t.Cleanup(r.takeTheTurn(t))
			go func() {
				time.Sleep(300 * time.Millisecond)
				leave()
			}()
		},
		"as its item is asked for":   func(t *testing.T, r *removing, leave func()) { r.re.asItGoes(rmDirect, leave) },
		"as its files are asked for": func(t *testing.T, r *removing, leave func()) { atLook(r, 2, leave) },
		"with a file that stays": func(t *testing.T, r *removing, leave func()) {
			kept(t, r)
			atLook(r, 2, leave)
		},
	} {
		t.Run(name, func(t *testing.T) {
			both(t, func(t *testing.T, layout string) {
				r := newRemoving(t, layout)
				ctx, leave := context.WithCancel(context.Background())
				defer leave()
				lay(t, r, leave)
				begin := time.Now()
				// a file that stays alone leaves nothing to delete but the row
				packages := name != "with a file that stays"
				if res, err := r.svc.RemoveItem(ctx, rmDirect, true, packages, ""); err == nil {
					t.Errorf("RemoveItem: %+v", res)
				}
				if ctx.Err() == nil {
					t.Fatal("the caller never went")
				}
				if took := time.Since(begin); took > 30*time.Second {
					t.Errorf("it ended after %s", took)
				}
				r.untouched(t, name, rmDirect)
			})
		})
	}
	t.Run("the packages alone", func(t *testing.T) {
		both(t, func(t *testing.T, layout string) {
			r := newRemoving(t, layout)
			ctx, leave := context.WithCancel(context.Background())
			defer leave()
			atLook(r, 1, leave) // the folder's, which a removal without the files asks for
			if res, err := r.svc.RemoveItem(ctx, rmDirect, false, true, ""); err == nil || ctx.Err() == nil {
				t.Errorf("RemoveItem: %+v; the caller has gone: %v", res, ctx.Err())
			}
			r.untouched(t, "the packages alone", rmDirect)
		})
	})
	t.Run("once a file of its first item is gone", func(t *testing.T) {
		both(t, func(t *testing.T, layout string) {
			r := newRemoving(t, layout)
			ctx, leave := context.WithCancel(context.Background())
			defer leave()
			r.svc.looking = func(string) {
				if !there(r.original[rmDirect]) {
					leave()
				}
			}
			res, err := r.svc.RemoveItem(ctx, rmDirect, true, true, "")
			if ctx.Err() == nil {
				t.Fatal("the caller never went")
			}
			if err != nil || !res.Deleted || res.PackagesRemoved != 1 || r.has(t, rmDirect) || there(r.pkg[rmDirect]) {
				t.Errorf("RemoveItem: %+v, %v; its row is there: %v", res, err, r.has(t, rmDirect))
			}
		})
	})
	t.Run("once an item is gone", func(t *testing.T) {
		both(t, func(t *testing.T, layout string) {
			r := newRemoving(t, layout)
			ctx, leave := context.WithCancel(context.Background())
			defer leave()
			r.re.asItGoes(rmRetired, leave)
			if res, err := r.svc.RemoveItem(ctx, series, true, true, ""); err != nil || res.ItemsRemoved != 6 || ctx.Err() == nil {
				t.Errorf("RemoveItem: %+v, %v", res, err)
			}
		})
	})
}

// As many removals as the pool has connections, all waiting for their turn: what
// else the service is asked is answered meanwhile, and each is refused.
func TestRemovalsThatWaitLeaveThePoolToOthers(t *testing.T) {
	r := newRemoving(t, "legacy")
	r.svc.turnWait = 2 * time.Second
	n := int(r.st.Pool().Config().MaxConns)
	ids := make([]string, n)
	for i := range ids {
		ids[i] = fmt.Sprintf("d%07d-0000-4000-8000-000000000001", i)
		r.original[ids[i]] = filepath.Join(r.root(), "many", ids[i]+".mkv")
		librarytest.Write(t, r.original[ids[i]], []byte("x"))
		storetest.AddItem(t, r.st, ids[i], "movie", "T"+ids[i], "")
		file(t, r.st, ids[i], r.original[ids[i]])
	}
	leave := r.takeTheTurn(t)
	defer leave()
	ends := make(chan error, n)
	for _, id := range ids {
		go func() {
			_, err := r.svc.RemoveItem(context.Background(), id, true, false, "")
			ends <- err
		}()
	}
	r.waiting(t, max(1, n/2))
	for range 5 {
		ctx, stop := context.WithTimeout(context.Background(), 500*time.Millisecond)
		var one int
		if err := r.st.Pool().QueryRow(ctx, `SELECT 1`).Scan(&one); err != nil {
			t.Errorf("another request, %d removals waiting on a pool of %d: %v", n, n, err)
		}
		stop()
	}
	for range n {
		select {
		case err := <-ends:
			refusal(t, err, codeItemBusy, "nothing was removed", "another removal is deleting files, try again")
		case <-time.After(30 * time.Second):
			t.Fatal("removals still wait")
		}
	}
	r.untouched(t, "refused", ids...)
}

// A removal for which no place is left is refused after a wait, and ends with its
// caller.
func TestARemovalWaitsForItsPlaceNoLongerThanForItsTurn(t *testing.T) {
	r := newRemoving(t, "legacy")
	r.svc.places = make(chan struct{}, 1)
	r.svc.places <- struct{}{}
	r.svc.turnWait = 100 * time.Millisecond
	ctx, leave := context.WithTimeout(context.Background(), 10*time.Second)
	defer leave()
	_, err := r.svc.RemoveItem(ctx, rmDirect, true, false, "")
	refusal(t, err, codeItemBusy, "nothing was removed", "another removal is deleting files, try again")
	r.svc.turnWait = time.Minute
	short, leave := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer leave()
	if _, err := r.svc.RemoveItem(short, rmDirect, true, false, ""); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("%v; want it to end with its caller", err)
	}
	r.untouched(t, "without a place", rmDirect)
	<-r.svc.places
	for range 2 { // each leaves its place
		if _, err := r.svc.RemoveItem(context.Background(), rmDirect, true, false, ""); err != nil && !errors.Is(err, ErrUnknownItem) {
			t.Error(err)
		}
	}
}

// An item is asked for with all its files before the first of them goes: here
// an extra's, of which it cannot be told once the removal was checked.
func TestAnItemIsAskedForBeforeTheFirstOfItsFilesGoes(t *testing.T) {
	r := newRemoving(t, "legacy")
	shut := filepath.Join(r.root(), "shut")
	trailer, second := filepath.Join(shut, "trailer.mkv"), filepath.Join(shut, "second.mkv")
	librarytest.Write(t, trailer, []byte("a trailer"))
	if err := os.Link(trailer, second); err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, r.st, `INSERT INTO com_nalet_katalog_itemextras (id, item_id, kind, title, registeredby, state, sourcepath)
		VALUES ('x', $1, 'trailer', 'T', 'api', 'ready', $2)`, rmDirect, trailer)
	t.Cleanup(func() { _ = os.Chmod(shut, 0o755) })
	r.re.asItGoes(rmDirect, func() {
		// two names in a folder that cannot be listed: one, or one in two spellings
		r.share(t, rmElsewhere, second)
		if err := os.Chmod(shut, 0o311); err != nil {
			t.Error(err)
		}
	})
	_, err := r.svc.RemoveItem(context.Background(), rmDirect, true, false, "")
	if _, readable := os.ReadDir(shut); readable == nil {
		t.Skip("whoever runs this reads any folder")
	}
	refusal(t, err, codeFolderNotThere, "nothing was removed", trailer, "cannot be told")
	r.untouched(t, "refused", rmDirect)
	if !there(trailer) {
		t.Error("the extra's file is gone")
	}
}

// A refusal names five of the places in the way, with their titles and what puts
// each right, and how many more there are; the preview says the same.
func TestARefusalNamesThePlacesInTheWay(t *testing.T) {
	both(t, func(t *testing.T, layout string) {
		ctx := context.Background()
		r := newRemoving(t, layout)
		for i := range 7 {
			id := fmt.Sprintf("f%07d-0000-4000-8000-000000000001", i)
			p := filepath.Join(r.root(), fmt.Sprintf("Gone Film %d", i), "Gone.mkv")
			mkdir(t, filepath.Dir(p))
			storetest.AddItem(t, r.st, id, "movie", fmt.Sprintf("Gone Film %d", i), "")
			file(t, r.st, id, p)
		}
		_, err := r.svc.RemoveItem(ctx, series, true, true, "")
		msg := refusal(t, err, codeFolderNotThere, "nothing was removed", "and 2 more; put that right, or remove without deleteFiles")
		r.untouched(t, "refused", rmAll()...)
		for i := range 7 {
			said := fmt.Sprintf("Gone Film %d (f%07d-0000-4000-8000-000000000001), %s: the folder ",
				i, i, filepath.Join(r.root(), fmt.Sprintf("Gone Film %d", i), "Gone.mkv"))
			if strings.Contains(msg, said) != (i < 5) {
				t.Errorf("%q; place %d", msg, i)
			}
		}
		if n := strings.Count(msg, "(mount the disk or, if the file is gone, delete the empty folder)"); n != 5 {
			t.Errorf("%q says %d times what puts it right", msg, n)
		}
		if plan, err := r.svc.PreviewRemoval(ctx, series); err != nil || plan.Refused == nil || *plan.Refused != msg {
			t.Errorf("PreviewRemoval: %+v, %v; want %q", plan, err, msg)
		}
		// as it says: the folders deleted, or the title removed
		for i := range 6 {
			if err := os.Remove(filepath.Join(r.root(), fmt.Sprintf("Gone Film %d", i))); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := r.svc.RemoveItem(ctx, "f0000006-0000-4000-8000-000000000001", false, false, ""); err != nil {
			t.Fatal(err)
		}
		if res, err := r.svc.RemoveItem(ctx, series, true, true, ""); err != nil || res.ItemsRemoved != 6 {
			t.Errorf("once each is put right: %+v, %v", res, err)
		}
	})
}
