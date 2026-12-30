package itemactions

import (
	"context"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// K.C48: a title given another file forgets the name and year its match was
// searched by, which were the old file's; the match stays, and the length speaks
// with the new file's.
func TestKC48AReplacedFileForgetsTheNameSearched(t *testing.T) {
	f := newReplacing(t)
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_matches SET matchminutes = 100, matchyear = 2000, searchname = 'Quorvex',
		searchyear = 2008, searched = true, namediffers = true WHERE item_id = $1`, bunny)
	row := func() string {
		var out string
		if err := f.st.Pool().QueryRow(context.Background(), `SELECT concat_ws(' ', tmdbid, revision, matchminutes,
				matchyear, COALESCE(searchname, '-'), COALESCE(searchyear::text, '-'), searched::text, namediffers::text)
			FROM com_nalet_katalog_matches WHERE item_id = $1`, bunny).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	res, err := f.svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: f.cur})
	if err != nil || !res.Replaced {
		t.Fatalf("ReplaceSource: %+v, %v", res, err)
	}
	if got, want := row(), "1 1 100 2000 - - true false"; got != want {
		t.Errorf("the match: %q, want %q", got, want)
	}
	// The new file, once probed, is what is measured.
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_playbackassets SET durationms = 7800000 WHERE id = 'a-bunny'`)
	got, err := f.st.MatchChecksOf(context.Background(), []string{bunny})
	if err != nil || got[bunny] == nil {
		t.Fatalf("the check: %v %v", got[bunny], err)
	}
	if c := got[bunny]; !c.Length || c.FileMinutes == nil || *c.FileMinutes != 130 || c.Year || c.Name {
		t.Errorf("the check: %+v", *c)
	}
}
