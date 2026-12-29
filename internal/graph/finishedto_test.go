package graph

import (
	"fmt"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

func TestL_C31_FinishedToIsAnswered(t *testing.T) {
	f := newMovesAPI(t, true)
	const fields = `{ finishedTo toGo notMoved }`
	f.want(t, `{ storage(name: "media") `+fields+` }`, `{"storage":{"finishedTo":"stay","toGo":null,"notMoved":null}}`)
	for i := range 3 {
		id := fmt.Sprintf("3f0c0000-0000-4000-8000-00000000000%d", i+1)
		storetest.AddItem(t, f.st, id, "movie", "Sintel", "")
		storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemversions (id, item_id, state, dir, completedat)
			VALUES ($1, $1, 'complete', '/v', '2026-03-05T12:00:00Z'::timestamptz - make_interval(days => $2))`, id, i)
	}
	f.want(t, `{ storageMoves(state: TO_GO) { total } }`, `{"storageMoves":{"total":0}}`)

	// The question before it, and the change.
	plan := `{ storage(name: "media") { plan: passPlan(to: "fast") { to titles sizeBytes freeBytes fits } none: passPlan { to } stay: passPlan(to: "stay") { to } } }`
	f.want(t, plan, `{"storage":{"plan":{"to":"fast","titles":3,"sizeBytes":0,"freeBytes":536870912000,"fits":true},"none":null,"stay":null}}`)
	print := f.as(as(admin), `{ storage(name: "media") { fingerprint } }`, nil)
	f.want(t, `mutation { updateStorage(name: "media", finishedTo: "fast") `+fields+` }`, `{"updateStorage":{"finishedTo":"fast","toGo":3,"notMoved":0}}`)
	if f.as(as(admin), `{ storage(name: "media") { fingerprint } }`, nil) == print {
		t.Error("the fingerprint doesn't change with finishedTo")
	}
	f.want(t, `mutation { updateStorage(name: "media", leaveFree: 3) { finishedTo } }`, `{"updateStorage":{"finishedTo":"fast"}}`)

	// What it refuses, as the question does.
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_storages (id, name, newtitles, leavefree, whenfull) VALUES ('large', 'large', false, 5, 'wait')`)
	const chain = "STORAGE_PASSES_ON The storage “media” passes its finished titles on to “fast”."
	for args, want := range map[string]string{
		`name: "fast", finishedTo: "large"`:  chain,
		`name: "large", finishedTo: "media"`: chain,
		`name: "media", finishedTo: "none"`:  "NOT_FOUND unknown storage: none",
		`name: "media", finishedTo: "media"`: "NOT_FOUND unknown storage: media",
	} {
		f.want(t, `mutation { updateStorage(`+args+`) { name } }`, want)
		of := strings.Split(strings.ReplaceAll(args, "finishedTo", "to"), ", ")
		f.want(t, `{ storage(`+of[0]+`) { passPlan(`+of[1]+`) { to } } }`, want)
	}
	f.want(t, `mutation { moveTitle(itemId: "`+movedFilm+`", storage: "media") { id } }`, chain)
	f.want(t, `{ movePlan(itemId: "`+movedFilm+`", storage: "media") { to } }`, chain)

	// What is to go, a page at a time, the one finished longest first; and what stays.
	page := `{ storageMoves(storage: "media", state: TO_GO, first: 2%s) { total nextCursor rows { id itemId title from to state reason waitsFor since until done askedBy } } }`
	row := func(n int, day int) string {
		id := fmt.Sprintf("3f0c0000-0000-4000-8000-00000000000%d", n)
		return `{"id":"` + id + `","itemId":"` + id + `","title":"Sintel","from":"media","to":"fast","state":"TO_GO","reason":null,"waitsFor":null,` +
			fmt.Sprintf(`"since":"2026-03-0%dT12:00:00Z","until":null,"done":null,"askedBy":null}`, day)
	}
	got := f.as(as(admin), fmt.Sprintf(page, ""), nil)
	_, after, _ := strings.Cut(got, `"nextCursor":"`)
	after, _, _ = strings.Cut(after, `"`)
	if want := `{"storageMoves":{"total":3,"nextCursor":"` + after + `","rows":[` + row(3, 3) + `,` + row(2, 4) + `]}}`; got != want || after == "" {
		t.Errorf("the first page\n got  %s\n want %s", got, want)
	}
	f.want(t, fmt.Sprintf(page, `, after: "`+after+`"`), `{"storageMoves":{"total":3,"nextCursor":null,"rows":[`+row(1, 5)+`]}}`)
	f.want(t, `{ storageMoves(state: TO_GO, after: "x") { total } }`, "BAD_CURSOR "+badCursor(t, f))
	f.want(t, `{ storageMoves(itemId: "`+movedFilm+`", state: TO_GO) { total } }`, `{"storageMoves":{"total":1}}`)
	f.want(t, `{ storageMoves(storage: "fast", state: TO_GO) { total } }`, `{"storageMoves":{"total":3}}`) // on their way there
	f.want(t, `{ storageMoves(storage: "large", state: TO_GO) { total } }`, `{"storageMoves":{"total":0}}`)
	f.want(t, `{ storageMoves { total } }`, `{"storageMoves":{"total":0}}`)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_storagemoves (id, item_id, "from", "to", state, reason, orderedby, since)
		SELECT 'm', $1, i.id, o.id, 'stays', 'damaged', 'field', now() FROM com_nalet_katalog_storages i, com_nalet_katalog_storages o
		WHERE i.name = 'media' AND o.name = 'fast'`, movedFilm)
	f.want(t, `{ storage(name: "media") `+fields+` }`, `{"storage":{"finishedTo":"fast","toGo":2,"notMoved":1}}`)
	f.want(t, `{ storageMoves(state: TO_GO) { total } }`, `{"storageMoves":{"total":2}}`)
	f.want(t, `{ storageMoves(state: STAYS) { rows { itemId reason askedBy } } }`, `{"storageMoves":{"rows":[{"itemId":"`+movedFilm+`","reason":"DAMAGED","askedBy":null}]}}`)
}

func TestL_C31_OneStorageSaysNothingOfIt(t *testing.T) {
	f := newStoragesAPI(t, false)
	f.want(t, `{ storages { finishedTo toGo notMoved passPlan(to: "fast") { to } } }`, `{"storages":[{"finishedTo":null,"toGo":null,"notMoved":null,"passPlan":null}]}`)
	f.want(t, `mutation { updateStorage(name: "media", finishedTo: "fast") { name } }`, "NOT_FOUND unknown storage: media")
	newMovesAPI(t, false).want(t, `{ storageMoves(state: TO_GO) { total rows { id } } }`, `{"storageMoves":{"total":0,"rows":[]}}`)
}
