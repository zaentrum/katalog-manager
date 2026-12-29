package itemactions

import (
	"context"
	"slices"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/events"
	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/retry"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// stopped is the service stopping once a replace is committed: nothing of the
// analysis or the encode is sent.
type stopped struct{ Reencoder }

func (stopped) AnalyzeReplaced(context.Context, string, bool) (graph.ReencodeResult, string, error) {
	return graph.ReencodeResult{}, "", nil
}

// A replace whose analysis was never sent, the service having stopped between
// its commit and the send, strands nothing: its steps are noted as sent with
// the replace, so the sweep takes them for failed after their timeout and
// sends them. So are those of a title never analysed, which gets the steps.
func TestAnAnalysisNeverSentIsSentByTheSweep(t *testing.T) {
	f, b := analysed(t)
	storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_itemprocessingsteps WHERE item_id = $1
		AND step NOT IN ('transcode', 'package')`, bunny)
	f.svc.WithReencoder(stopped{})
	if res, err := f.svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: f.cur}); err != nil || !res.Replaced {
		t.Fatalf("ReplaceSource: %+v, %v", res, err)
	}

	retries := retry.New(f.st, processing.DefaultPolicy(), b, 0)
	sweep := func() {
		t.Helper()
		if _, _, err := retries.Sweep(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	sweep()
	if got := b.take(); len(got) != 0 {
		t.Errorf("sent %v within the steps' timeout", got)
	}
	// the steps' timeout passes, then the backoff of the failure it counts
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemprocessingsteps SET dispatchedat = dispatchedat - interval '3 hours'
		WHERE item_id = $1`, bunny)
	sweep()
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemprocessingsteps SET nextretryat = now() - interval '1 second'
		WHERE item_id = $1 AND nextretryat IS NOT NULL`, bunny)
	sweep()
	if got, want := b.take(), []string{events.TopicEnriched + " " + bunny + " analyze retry movie"}; !slices.Equal(got, want) {
		t.Errorf("sent %v, want %v", got, want)
	}
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_itemprocessingsteps WHERE item_id = $1
		AND step = ANY($2) AND status = 'pending'`, bunny, processing.AnalyzerSteps); n != 5 {
		t.Errorf("%d analysis steps wait for the retry, want 5", n)
	}
}

// An analysis that ends without the analyzer saying so, its runs taken for
// dead until no attempt is left, holds nothing back either: the sweep sends
// the transcode that waits for it, once, and only then. A transcode that
// waits for another reason, or whose analyzer reported the failures and so
// told the transcoder itself, is left alone.
func TestTheSweepSendsTheTranscodeOfAnAnalysisThatIsOverForGood(t *testing.T) {
	f, b := analysed(t)
	retries := retry.New(f.st, processing.DefaultPolicy(), b, 0)
	f.svc.WithReencoder(retries)
	if _, err := f.svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: f.cur, Reencode: true}); err != nil {
		t.Fatal(err)
	}
	b.take()
	storetest.AddItem(t, f.st, "queued", "movie", "Queued By Hand", "")
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status) VALUES
		('q-s', 'queued', 'silence', 'failed'), ('q-t', 'queued', 'transcode', 'pending')`)

	steps := func(set, step string) {
		t.Helper()
		storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemprocessingsteps SET `+set+`, dispatchedat = NULL
			WHERE item_id = $1 AND step = ANY(string_to_array($2, ','))`, bunny, step)
	}
	swept := func(what string, want ...string) {
		t.Helper()
		if _, _, err := retries.Sweep(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := b.take(); !slices.Equal(got, want) {
			t.Errorf("%s: sent %v, want %v", what, got, want)
		}
	}
	steps(`status = 'failed', failures = 3, nextretryat = NULL`, "tidb,chapter,blackframe,subtitle")
	steps(`status = 'in_progress', modifiedat = localtimestamp`, "silence")
	swept("a pass under way")
	steps(`status = 'failed', failures = 1, nextretryat = now() + interval '1 hour'`, "silence")
	swept("a pass to be retried")
	// the analyzer tells the transcoder itself after a pass whose steps it
	// reported failed
	steps(`status = 'failed', failures = 3, nextretryat = NULL, lasterror = 'the header could not be read'`, "silence")
	swept("every pass over, the failures reported")
	steps(`status = 'in_progress', failures = 2, modifiedat = localtimestamp - interval '3 hours'`, "silence")
	swept("every pass over, the last one silent", events.TopicAnalyzed+" "+bunny+" transcode reencode movie")
	swept("the next pass")
}

// A catalog without migration 033 keeps no dispatch: a replace there has the
// analysis wait, and is no error.
func TestAReplaceWhereStepsKeepNoRetry(t *testing.T) {
	f, _ := analysed(t)
	// with them go the triggers of 088, which read them
	storetest.Exec(t, f.st, `ALTER TABLE com_nalet_katalog_itemprocessingsteps DROP COLUMN failures, DROP COLUMN lasterror,
		DROP COLUMN nextretryat CASCADE, DROP COLUMN dispatchedat`)

	res, err := f.svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: f.cur})
	if err != nil || !res.Replaced {
		t.Fatalf("ReplaceSource: %+v, %v", res, err)
	}
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_itemprocessingsteps WHERE item_id = $1
		AND step = ANY($2) AND status = 'pending'`, bunny, processing.AnalyzerSteps); n != 5 {
		t.Errorf("%d analysis steps wait, want 5", n)
	}
}
