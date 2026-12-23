package itemactions

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// A file another title reaches, by whatever path, outlives the removal of the
// title it lies with: the preview and the answer say which title has it. One of
// which that cannot be told refuses the removal, and nothing goes.
func TestAFileAnotherTitleReachesOutlivesARemoval(t *testing.T) {
	both(t, func(t *testing.T, layout string) {
		for _, w := range librarytest.Ways() {
			t.Run(w.Name, func(t *testing.T) {
				r := newRemoving(t, layout)
				file := r.original[rmDirect]
				at := w.To(t, file)
				r.share(t, rmElsewhere, at)
				want := "media: " + file + " is a file of item " + rmElsewhere + " too: it stays"
				if w.Untold {
					want = "media: " + file + " stays: whether it is the file of item " + rmElsewhere + " at " + at + " cannot be told"
				}
				plan, err := r.svc.PreviewRemoval(context.Background(), rmDirect)
				if err != nil || plan.Files != 0 || len(plan.Kept) != 1 || !strings.HasPrefix(plan.Kept[0], want) {
					t.Errorf("PreviewRemoval: %+v, %v; want no file, saying %q", plan, err, want)
				}
				res, err := r.svc.RemoveItem(context.Background(), rmDirect, true, false, "")
				if w.Untold {
					refusal(t, err, codeFolderNotThere, "nothing was removed", file, "cannot be told", ", "+at+": ")
					if plan.Refused == nil {
						t.Error("the preview says no refusal")
					}
					r.untouched(t, "refused", rmDirect)
					return
				}
				if err != nil || !res.Deleted || res.FilesRemoved != 0 || len(res.Errors) != 1 || !strings.HasPrefix(res.Errors[0], want) {
					t.Errorf("RemoveItem: %+v, %v; want the file kept, saying %q", res, err, want)
				}
				if !there(file) || r.has(t, rmDirect) {
					t.Errorf("the file is there: %v; the title: %v", there(file), r.has(t, rmDirect))
				}
			})
		}
	})
}

// A file two episodes of a series have, by whatever path, goes with the second:
// neither keeps it for the other. The link that led to it is a file of the
// second, and goes too.
func TestAFileTwoEpisodesReachGoesWithTheSeries(t *testing.T) {
	both(t, func(t *testing.T, layout string) {
		for _, w := range librarytest.Ways() {
			if w.Untold {
				continue
			}
			t.Run(w.Name, func(t *testing.T) {
				r := newRemoving(t, layout)
				file := r.original[rmDirect]
				at := w.To(t, file)
				r.share(t, rmSeasonal, at)
				res, err := r.svc.RemoveItem(context.Background(), series, true, false, "")
				if err != nil || !res.Deleted || len(res.Errors) != 0 {
					t.Errorf("RemoveItem: %+v, %v", res, err)
				}
				if there(file) || there(at) {
					t.Errorf("the file is there: %v; the second path: %v", there(file), there(at))
				}
			})
		}
	})
}

// taking has another writer give another title the file of an episode, by a
// link, and removes the episode, which waits for it to end.
func (r *removing) taking(t *testing.T) (tx pgx.Tx, done chan graph.RemoveResult, failed chan error) {
	t.Helper()
	ctx := context.Background()
	at := filepath.Join(r.root(), "Another name.mkv")
	link(t, r.original[rmDirect], at)
	conn, err := pgx.ConnectConfig(ctx, r.st.Pool().Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(ctx) })
	if tx, err = conn.Begin(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary) VALUES ('a-late', $1, $2, false)`,
		rmElsewhere, at); err != nil {
		t.Fatal(err)
	}
	done, failed = make(chan graph.RemoveResult, 1), make(chan error, 1)
	go func() {
		res, err := r.svc.RemoveItem(ctx, rmDirect, true, false, "")
		done <- res
		failed <- err
	}()
	return tx, done, failed
}

// A title that takes the file while its removal waits keeps it.
func TestAFileTakenWhileItsTitleIsRemovedStays(t *testing.T) {
	both(t, func(t *testing.T, layout string) {
		for _, takes := range []bool{true, false} {
			r := newRemoving(t, layout)
			tx, done, failed := r.taking(t)
			on, err := pgx.ConnectConfig(context.Background(), r.st.Pool().Config().ConnConfig)
			if err != nil {
				t.Fatal(err)
			}
			waits(t, on, "relation", 1)
			_ = on.Close(context.Background())
			if takes {
				err = tx.Commit(context.Background())
			} else {
				err = tx.Rollback(context.Background())
			}
			if err != nil {
				t.Fatal(err)
			}
			res, err := <-done, <-failed
			if err != nil || !res.Deleted || there(r.original[rmDirect]) != takes || (len(res.Errors) == 1) != takes {
				t.Errorf("another title takes it: %v: %+v, %v; the file is there: %v", takes, res, err, there(r.original[rmDirect]))
			}
		}
	})
}

// A catalog whose files are written all the while cannot be asked: the title is
// left as it is, busy, with nothing of it gone.
func TestARemovalThatCannotAskLeavesTheTitle(t *testing.T) {
	both(t, func(t *testing.T, layout string) {
		r := newRemoving(t, layout)
		r.svc.fileWait = 50 * time.Millisecond
		tx, done, failed := r.taking(t)
		<-done
		refusal(t, <-failed, codeItemBusy, "whether another title has "+r.original[rmDirect]+" could not be asked")
		if err := tx.Rollback(context.Background()); err != nil {
			t.Fatal(err)
		}
		r.untouched(t, "busy", rmDirect)
		if res, err := r.svc.RemoveItem(context.Background(), rmDirect, true, false, ""); err != nil || res.FilesRemoved != 1 {
			t.Errorf("RemoveItem once it can: %+v, %v", res, err)
		}
	})
}

// A removal waits more than once for who writes the catalog's files: one that
// ends after the first wait ran out refuses nothing.
func TestARemovalThatCannotAskAtOnceAsksAgain(t *testing.T) {
	r := newRemoving(t, "legacy")
	r.svc.fileWait = 500 * time.Millisecond
	tx, done, failed := r.taking(t)
	time.Sleep(1200 * time.Millisecond)
	if err := tx.Rollback(context.Background()); err != nil {
		t.Fatal(err)
	}
	if res, err := <-done, <-failed; err != nil || res.FilesRemoved != 1 || there(r.original[rmDirect]) {
		t.Errorf("RemoveItem: %+v, %v; the file is there: %v", res, err, there(r.original[rmDirect]))
	}
}

// A removal and a replace with the library's v2 layout, which writes the asset of
// its title before the source, never wait for each other: both are done, and
// the removal, whose wait runs out first, leaves its title whole.
func TestARemovalAndAReplaceWaitForEachOtherInNoCircle(t *testing.T) {
	for _, wait := range []time.Duration{0, 10 * time.Millisecond} {
		t.Run("waiting "+wait.String(), func(t *testing.T) {
			iv := newInVersion(t)
			st := iv.f.st
			l := &v2Library{st: st, cfg: iv.f.cfg, p: library.PathsOf(iv.f.cfg), svc: iv.svc}
			file, _ := l.title(t, v2Film, "movie", "", true)
			storetest.SlowAsset(t, st, iv.arrive)
			iv.svc.fileWait = wait
			replaced := make(chan error, 1)
			go func() {
				res, err := iv.svc.ReplaceSource(asAddon, graph.ReplaceSourceRequest{ItemID: bunny, Path: iv.handed, DeleteOldFile: true})
				if err == nil && !res.OldFileSuperseded {
					err = errors.New(res.Message)
				}
				replaced <- err
			}()
			storetest.Writing(t, st)
			res, err := iv.svc.RemoveItem(asOperator, v2Film, true, false, "")
			if wait == 0 && (err != nil || res.FilesRemoved != 1 || there(file)) {
				t.Errorf("RemoveItem: %+v, %v; the file is there: %v", res, err, there(file))
			}
			if wait > 0 {
				refusal(t, err, codeItemBusy, "could not be asked")
				if !there(file) || storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_items WHERE id = $1`, v2Film) != 1 {
					t.Errorf("the title is not whole; its file is there: %v", there(file))
				}
			}
			if err := <-replaced; err != nil {
				t.Errorf("the replace: %v", err)
			}
		})
	}
}

// An extra's file goes with its title only when no other title reaches it.
func TestAnExtrasFileAnotherTitleReachesOutlivesARemoval(t *testing.T) {
	for _, w := range librarytest.Ways() {
		t.Run(w.Name, func(t *testing.T) {
			f := newReplacing(t)
			file := filepath.Join(f.dir, "extras", "big-buck-bunny", "trailer.mov")
			at := w.To(t, file)
			f.alsoAt(t, at)
			res, err := f.svc.RemoveItem(asOperator, bunny, true, false, "")
			if w.Untold {
				refusal(t, err, codeFolderNotThere, "nothing was removed", theOther)
			} else if err != nil || !res.Deleted || !strings.Contains(strings.Join(res.Errors, "\n"), theOther) {
				t.Errorf("RemoveItem: %+v, %v", res, err)
			}
			if _, err := os.Stat(file); err != nil {
				t.Errorf("the file of the other title: %v", err)
			}
		})
	}
}

// A root an earlier removal emptied is no disk that is away: a title whose file
// was there and is gone keeps no other's.
func TestARootARemovalEmptiedKeepsNoFile(t *testing.T) {
	r := newRemoving(t, "legacy")
	ctx := context.Background()
	gone := filepath.Join(r.root(), "Gone", "gone.mkv")
	r.share(t, rmElsewhere, gone)
	if res, err := r.svc.RemoveItem(ctx, rmDirect, true, false, ""); err != nil || res.FilesRemoved != 1 {
		t.Fatalf("RemoveItem of the first: %+v, %v", res, err)
	}
	if res, err := r.svc.RemoveItem(ctx, rmSeasonal, true, false, ""); err != nil || res.FilesRemoved != 1 || len(res.Errors) != 0 {
		t.Fatalf("RemoveItem of the last file: %+v, %v", res, err)
	}
	in := filepath.Join(r.cfg.LibraryRoot, "movies", "x.mkv")
	librarytest.Write(t, in, []byte("x"))
	look := r.svc.lookAt(r.svc.mountsOf(false, nil))
	for _, h := range look.Ask(ctx, r.st.Pool(), library.Going{Path: in, Real: in}) {
		if h.Why != "" {
			t.Errorf("a file asked for after the root was emptied: %q", h.Why)
		}
	}
}
