package moves

import (
	"context"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/storage/storagetest"
)

// When a title is finished, each point by itself: what holds it up, and what does not
// any more.
func TestL_C27_WhenATitleIsFinished(t *testing.T) {
	w := newWorld(t)
	w.movie(film)
	src := sourceOf(film)
	const undone = `UPDATE com_nalet_katalog_itemprocessingsteps SET status = 'done', nextretryat = NULL`
	step := func(is string) string { return `UPDATE com_nalet_katalog_itemprocessingsteps SET ` + is }
	area := func(claimed string) string {
		return `INSERT INTO com_nalet_katalog_pictureareas (id, kind, item_id, claimedat) VALUES ('pa', 'item', '` + film + `', ` + claimed + `)`
	}
	version := func(state string) string {
		return `INSERT INTO com_nalet_katalog_itemversions (id, item_id, sourceids, state) VALUES ('v9', '` + film + `', '{}', '` + state + `')`
	}
	encode := func(state string) string {
		return `INSERT INTO com_nalet_katalog_reencodequeue (id, item_id, state) VALUES ('q', '` + film + `', '` + state + `')`
	}
	place := func(renewed string) string {
		return `INSERT INTO com_nalet_katalog_storageplaces (id, storage_id, item_id, bytes, askedfor, askedby, renewedat)
			VALUES ('p1', '` + storagetest.MediaID + `', '` + film + `', 5, 'arrival', 'ada', ` + renewed + `)`
	}
	extra := func(state, retry, removed string) string {
		return `INSERT INTO com_nalet_katalog_itemextras (id, item_id, kind, title, registeredby, state, nextretryat, removedat)
			VALUES ('x1', '` + film + `', 'trailer', 'x', 'api', '` + state + `', ` + retry + `, ` + removed + `)`
	}
	old := `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, sizebytes, state, supersededby)
		VALUES ('old', '` + film + `', 'old.mkv', 1, 'superseded', '` + src + `')`
	const (
		noArea, noVersion = `DELETE FROM com_nalet_katalog_pictureareas`, `DELETE FROM com_nalet_katalog_itemversions WHERE id = 'v9'`
		noEncode, noPlace = `DELETE FROM com_nalet_katalog_reencodequeue`, `DELETE FROM com_nalet_katalog_storageplaces`
		noExtra, noOld    = `DELETE FROM com_nalet_katalog_itemextras`, `DELETE FROM com_nalet_katalog_itemsources WHERE id = 'old'`
		hold, noHold      = `UPDATE com_nalet_katalog_items SET retirehold = true`, `UPDATE com_nalet_katalog_items SET retirehold = false`
		goes              = `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('o', 'library.originals', 'delete-after-package')`
		noGoes            = `DELETE FROM com_nalet_katalog_settings WHERE id = 'o'`
	)
	for _, c := range []struct {
		name, want string
		is, undo   []string
	}{
		{"nothing", "", nil, nil},
		{"a step that is asked for", "work", []string{step(`status = 'pending'`)}, []string{undone}},
		{"a step that runs", "work", []string{step(`status = 'in_progress'`)}, []string{undone}},
		{"a step that is tried again", "work", []string{step(`status = 'failed', nextretryat = now()`)}, []string{undone}},
		{"a step that failed for good", "", []string{step(`status = 'failed'`)}, []string{undone}},
		{"a picture area that is read", "work", []string{area(`now()`)}, []string{noArea}},
		{"a claim of a day ago", "", []string{area(`now() - interval '25 hours'`)}, []string{noArea}},
		{"chapters that are read", "work", []string{`INSERT INTO com_nalet_katalog_chapterreads (item_id, claimedat) VALUES ('` + film + `', now())`},
			[]string{`DELETE FROM com_nalet_katalog_chapterreads`}},
		{"captions that are read", "work", []string{`INSERT INTO com_nalet_katalog_sourcecaptions (source_id, item_id, state, claimedat)
			VALUES ('` + src + `', '` + film + `', 'pending', now())`}, []string{`DELETE FROM com_nalet_katalog_sourcecaptions`}},
		{"no whole version", "file-gone", []string{`UPDATE com_nalet_katalog_itemversions SET state = 'removed'`},
			[]string{`UPDATE com_nalet_katalog_itemversions SET state = 'complete'`}},
		{"an original alone", "", []string{`UPDATE com_nalet_katalog_itemversions SET state = 'taken'`},
			[]string{`UPDATE com_nalet_katalog_itemversions SET state = 'complete'`}},
		{"a version that is built", "work", []string{version("building")}, []string{noVersion}},
		{"a newer version that failed for good", "", []string{version("building"), step(`status = 'failed'`)}, []string{noVersion, undone}},
		{"a replaced version with time left", "work", []string{version("superseded")}, []string{noVersion}},
		{"an encode that is queued", "work", []string{encode("queued")}, []string{noEncode}},
		{"an encode that was sent", "work", []string{encode("sent")}, []string{noEncode}},
		{"an encode that is done", "", []string{encode("done")}, []string{noEncode}},
		{"a place that is promised", "work", []string{place(`now()`)}, []string{noPlace}},
		{"a place that lapsed", "", []string{place(`now() - interval '7 hours'`)}, []string{noPlace}},
		{"an extra that is packaged", "work", []string{extra("packaging", "NULL", "NULL")}, []string{noExtra}},
		{"an extra that is ready", "", []string{extra("ready", "NULL", "NULL")}, []string{noExtra}},
		{"an extra that failed for good", "", []string{extra("failed", "NULL", "NULL")}, []string{noExtra}},
		{"an extra that is tried again", "work", []string{extra("failed", "now()", "NULL")}, []string{noExtra}},
		{"an extra whose file is missing", "", []string{extra("missing", "NULL", "NULL")}, []string{noExtra}},
		{"an extra that was removed", "", []string{extra("packaging", "NULL", "now()")}, []string{noExtra}},
		{"an original that is being retired", "original", []string{`UPDATE com_nalet_katalog_itemsources SET state = 'retiring'`},
			[]string{`UPDATE com_nalet_katalog_itemsources SET state = 'present'`}},
		{"an original that is to go", "original", []string{goes}, []string{noGoes}},
		{"an original that is to go, and is held", "", []string{goes, hold}, []string{noGoes, noHold}},
		{"an original another file took the place of", "original", []string{old}, []string{noOld}},
		{"one another file took the place of, and is held", "", []string{old, hold}, []string{noOld, noHold}},
		{"an original that is to go, on a further storage", "", []string{goes, `UPDATE com_nalet_katalog_items SET storage_id = '` + storagetest.FastID + `'`},
			[]string{noGoes, `UPDATE com_nalet_katalog_items SET storage_id = NULL`}},
	} {
		for _, sql := range c.is {
			w.exec(sql)
		}
		ctx := context.Background()
		set, err := library.ReadSettings(ctx, w.st.Pool())
		must(t, err)
		pl, err := library.PlaceOf(ctx, w.st.Pool(), film)
		must(t, err)
		got, err := library.Finished(ctx, w.st.Pool(), set, pl, []string{film}, time.Now())
		if err != nil || got != c.want {
			t.Errorf("%s: %q, not %q: %v", c.name, got, c.want, err)
		}
		for _, sql := range c.undo {
			w.exec(sql)
		}
	}
}
