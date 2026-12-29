package graph

import (
	"testing"

	"github.com/zaentrum/katalog-manager/internal/moves"
	"github.com/zaentrum/katalog-manager/internal/storage/storagetest"
	"github.com/zaentrum/katalog-manager/internal/storageops"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

func newMovesAPI(t *testing.T, second bool) *storagesAPI {
	t.Helper()
	f := newStoragesAPI(t, second)
	cfg := testConfig
	cfg.Share, cfg.LibraryRoot, cfg.WorkRoot, cfg.ArrivalsRoot, cfg.ExtrasRoot = f.media, "", "", "", ""
	if second {
		cfg.Storages, cfg.LibraryVolumes = f.two.Set, map[string]string{"fast": f.two.Fast}
	}
	f.schema = MustSchema(NewResolver(f.st, cfg, Services{Storages: storageops.New(f.st, cfg), Moves: moves.New(f.st, cfg), Scanner: &fakeScanner{}}))
	return f
}

const (
	movedFilm   = "3f0c0000-0000-4000-8000-000000000001"
	movedSeries = "5e1e0000-0000-4000-8000-000000000001"
	movedFirst  = "5e1e0000-0000-4000-8000-0000000000e1"
)

func TestL_C27_TheMovesAreAnswered(t *testing.T) {
	f := newMovesAPI(t, true)
	storetest.AddItem(t, f.st, movedFilm, "movie", "Sintel", "")
	storetest.AddItem(t, f.st, movedSeries, "series", "Pioneer One", "")
	storetest.AddItem(t, f.st, movedFirst, "episode", "Earthfall", movedSeries)
	f.want(t, `{ movePlan(itemId: "`+movedSeries+`", storage: "fast") { itemId title from to sizeBytes episodes } }`,
		`{"movePlan":{"itemId":"`+movedSeries+`","title":"Pioneer One","from":"media","to":"fast","sizeBytes":0,"episodes":1}}`)
	f.want(t, `mutation { moveTitle(itemId: "`+movedSeries+`", storage: "fast") { itemId title from to state reason copiedBytes until askedBy } }`,
		`{"moveTitle":[{"itemId":"`+movedSeries+`","title":"Pioneer One","from":"media","to":"fast","state":"WAITING","reason":"TURN","copiedBytes":0,`+
			`"until":null,"askedBy":"admin-1"},{"itemId":"`+movedFirst+`","title":"Earthfall","from":"media","to":"fast","state":"WAITING","reason":"TURN",`+
			`"copiedBytes":0,"until":null,"askedBy":"admin-1"}]}`)
	f.want(t, `mutation { removeStorage(name: "fast") }`, "STORAGE_HOLDS_TITLES 2 titles are on their way to this storage.")
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_storagemoves SET state = 'moved', reason = NULL, since = '2026-03-01T12:00:00Z',
		switchedat = '2026-03-01T12:00:00Z' WHERE item_id = $1`, movedFirst)
	f.want(t, `{ storageMoves(state: MOVED) { total nextCursor rows { itemId state reason since until } } }`,
		`{"storageMoves":{"total":1,"nextCursor":null,"rows":[{"itemId":"`+movedFirst+`","state":"MOVED","reason":null,`+
			`"since":"2026-03-01T12:00:00Z","until":"2026-03-02T12:00:00Z"}]}}`)
	for word, enum := range map[string]string{"no-room": "NO_ROOM", "storage-away": "STORAGE_AWAY", "not-mounted": "NOT_MOUNTED", "work": "WORK",
		"original": "ORIGINAL", "hours": "HOURS", "turn": "TURN", "retry": "RETRY", "damaged": "DAMAGED", "file-gone": "FILE_GONE",
		"not-a-file": "NOT_A_FILE", "failed": "FAILED"} {
		storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_storagemoves SET reason = $1 WHERE state = 'waiting'`, word)
		f.want(t, `{ storageMoves(itemId: "`+movedSeries+`", state: WAITING) { rows { reason } } }`, `{"storageMoves":{"rows":[{"reason":"`+enum+`"}]}}`)
	}
	// An episode on a storage of its own: what would move lies on two.
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_storages (id, name, newtitles, leavefree, whenfull) VALUES ('large', 'large', false, 5, 'wait')`)
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET storage_id = 'large' WHERE id = $1`, movedFirst)
	f.want(t, `{ movePlan(itemId: "`+movedSeries+`", storage: "fast") { from to episodes } }`, `{"movePlan":{"from":null,"to":"fast","episodes":1}}`)
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET storage_id = NULL`)
	storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_storages WHERE id = 'large'`)
	// Where an order stands, and a move in words.
	stands := `{ storageMoves(itemId: "` + movedSeries + `", storage: "fast") { state over } }`
	f.want(t, stands, `{"storageMoves":{"state":"WAITING","over":null}}`)
	f.want(t, `{ storageMoves(itemId: "`+movedSeries+`") { state over } }`, `{"storageMoves":{"state":null,"over":null}}`)
	f.want(t, `{ storageMoves(storage: "fast") { state over } }`, `{"storageMoves":{"state":null,"over":null}}`)
	f.want(t, `{ storageMoves(itemId: "`+movedSeries+`", storage: "media") { state over } }`, `{"storageMoves":{"state":"MOVED","over":null}}`)
	f.want(t, `{ storageMoves(itemId: "3f0c0000-0000-4000-8000-00000000dead", storage: "fast") { state over } }`, `{"storageMoves":{"state":"STAYS","over":"removed"}}`)
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_storagemoves SET reason = 'not-mounted', bytes = 100, copied = 50, readback = 30 WHERE state = 'waiting'`)
	f.want(t, `{ storageMoves(state: WAITING) { rows { waitsFor file done } } }`, `{"storageMoves":{"rows":[{"waitsFor":"fast: not mounted","file":null,"done":"40 %"}]}}`)
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_storagemoves SET state = 'stays', reason = 'file-gone', file = 'versions/1/original.mkv', copied = 0, readback = 0
		WHERE state = 'waiting'`)
	f.want(t, `{ storageMoves(state: STAYS) { rows { waitsFor file done } } }`,
		`{"storageMoves":{"rows":[{"waitsFor":"file gone","file":"versions/1/original.mkv","done":null}]}}`)
	f.want(t, stands, `{"storageMoves":{"state":"STAYS","over":null}}`)

	f.want(t, `mutation { endMove(itemId: "`+movedSeries+`") }`, `{"endMove":true}`)
	f.want(t, stands, `{"storageMoves":{"state":"STAYS","over":"ended"}}`) // nothing goes on there
	f.want(t, `mutation { endMove(itemId: "`+movedSeries+`") }`, "NOT_FOUND No move of this title waits or runs.")
	f.want(t, `mutation { moveTitle(itemId: "`+movedFilm+`", storage: "none") { id } }`, "NOT_FOUND unknown storage: none")
	f.want(t, `mutation { moveTitle(itemId: "`+movedFilm+`", storage: "media") { id } }`, `{"moveTitle":[]}`)
	f.want(t, `{ storageMoves(after: "x") { total } }`, "BAD_CURSOR "+badCursor(t, f))
	defer storagetest.Ways[0].Take(t, f.two, f.two.Fast)()
	f.want(t, `mutation { moveTitle(itemId: "`+movedFilm+`", storage: "fast") { id } }`, "STORAGE_AWAY The storage “fast” is away. Nothing was changed.")
}

// badCursor is the sentence of a cursor that is none.
func badCursor(t *testing.T, f *storagesAPI) string {
	t.Helper()
	got := f.as(as(admin), `{ scans(after: "x") { total } }`, nil)
	return got[len("BAD_CURSOR "):]
}

func TestL_C27_WithOneStorageNothingMoves(t *testing.T) {
	f := newMovesAPI(t, false)
	storetest.AddItem(t, f.st, movedFilm, "movie", "Sintel", "")
	f.want(t, `mutation { moveTitle(itemId: "`+movedFilm+`", storage: "media") { id } }`, `{"moveTitle":[]}`)
	f.want(t, `mutation { moveTitle(itemId: "`+movedFilm+`", storage: "fast") { id } }`, "NOT_FOUND unknown storage: fast")
	f.want(t, `{ storageMoves { total rows { id } } }`, `{"storageMoves":{"total":0,"rows":[]}}`)
	f.want(t, `mutation { endMove(itemId: "`+movedFilm+`") }`, "NOT_FOUND No move of this title waits or runs.")
}
