package itemactions

import (
	"context"
	"errors"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/events"
	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/retry"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// sentBus is the event bus as the re-encode sees it: what was sent, "topic
// item step status type"; down, nothing can be sent; off, there is none.
type sentBus struct {
	mu        sync.Mutex
	off, down bool
	sent      []string
}

func (b *sentBus) Enabled() bool { return !b.off }

func (b *sentBus) Publish(_ context.Context, msgs []events.Message) []error {
	b.mu.Lock()
	defer b.mu.Unlock()
	errs := make([]error, len(msgs))
	for i, m := range msgs {
		if b.down {
			errs[i] = errors.New("broker: not the leader")
			continue
		}
		e := m.Event
		b.sent = append(b.sent, strings.Join([]string{m.Topic, e.ItemID, e.Step, e.Status, e.Type}, " "))
	}
	return errs
}

func (b *sentBus) take() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := b.sent
	b.sent = nil
	sort.Strings(out)
	return out
}

// analysed is newReplacing with the film as the pipeline left it: every step
// done, the marks the analyzer found (an intro, the credits), one intro an
// admin set by hand, and its chapters; its re-encode the service's own,
// sending on the bus.
func analysed(t *testing.T) (*replacing, *sentBus) {
	t.Helper()
	f := newReplacing(t)
	b := &sentBus{}
	f.svc.WithReencoder(retry.New(f.st, processing.DefaultPolicy(), b, 0))
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status)
		SELECT 'st-bunny-' || s, $1, s, 'done' FROM unnest(ARRAY['tidb', 'chapter', 'blackframe', 'silence', 'subtitle']) s`, bunny)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_mediasegments (id, item_id, kind, startms, endms, source) VALUES
		('m-intro', $1, 'intro', 1000, 30000, 'chromaprint'), ('m-credits', $1, 'credits', 500000, 590000, 'blackframe'),
		('m-hand', $1, 'recap', 0, 900, 'manual')`, bunny)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemchapters (id, item_id, startms, endms, title, ordinal) VALUES
		('c-1', $1, 0, 1000, 'Opening', 1), ('c-2', $1, 1000, 596000, 'The meadow', 2)`, bunny)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemframes (item_id, kind, contenttype, bytes)
		VALUES ($1, 'poster', 'image/jpeg', 'of the old file')`, bunny)
	return f, b
}

// framesOf is how many frames of its file the item has.
func framesOf(t *testing.T, st *store.Store, item string) int {
	t.Helper()
	return storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_itemframes WHERE item_id = $1`, item)
}

// marksOf are the item's marks, "kind start source", by start.
func marksOf(t *testing.T, st *store.Store, item string) []string {
	t.Helper()
	return linesOf(t, st, `SELECT kind || ' ' || startms || ' ' || source FROM com_nalet_katalog_mediasegments
		WHERE item_id = $1 ORDER BY startms, id`, item)
}

// stepsOfItem are the item's steps, "step status".
func stepsOfItem(t *testing.T, st *store.Store, item string) []string {
	t.Helper()
	return linesOf(t, st, `SELECT step || ' ' || status FROM com_nalet_katalog_itemprocessingsteps
		WHERE item_id = $1 ORDER BY step`, item)
}

func linesOf(t *testing.T, st *store.Store, sql string, args ...any) []string {
	t.Helper()
	rows, err := st.Pool().Query(context.Background(), sql, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// The marks the film has: the intro storetest.AddFacets set by hand, the
// recap an admin added, and what the analyzer found; a re-encode leaves the
// hand-set ones.
var (
	allMarks  = []string{"intro 0 manual", "recap 0 manual", "intro 1000 chromaprint", "credits 500000 blackframe"}
	handMarks = []string{"intro 0 manual", "recap 0 manual"}
)

func chaptersOf(t *testing.T, st *store.Store, item string) int {
	t.Helper()
	return storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_itemchapters WHERE item_id = $1`, item)
}

// A title given another file that is not encoded again is analysed all the
// same; its transcode and package are left as they are, and the chain passes
// over them.
func TestAReplacedFileThatIsNotEncodedIsStillAnalysed(t *testing.T) {
	f, b := analysed(t)

	res, err := f.svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: f.cur})
	if err != nil || !res.Replaced || res.Reencode != nil {
		t.Fatalf("ReplaceSource: %+v, %v", res, err)
	}
	if got := marksOf(t, f.st, bunny); !slices.Equal(got, handMarks) {
		t.Errorf("the marks: %v, want %v", got, handMarks)
	}
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_removedmarks WHERE item_id = $1`, bunny); n != 1 {
		t.Errorf("%d records of a removed mark after the replace, want the one", n)
	}
	if n := framesOf(t, f.st, bunny); n != 0 {
		t.Errorf("%d frames of the old file are left", n)
	}
	want := []string{"blackframe pending", "chapter pending", "package done", "scan pending", "silence pending",
		"subtitle pending", "tidb pending", "transcode done"}
	if got := stepsOfItem(t, f.st, bunny); !slices.Equal(got, want) {
		t.Errorf("the steps: %v, want %v", got, want)
	}
	if got, want := b.take(), []string{events.TopicEnriched + " " + bunny + " analyze reencode movie"}; !slices.Equal(got, want) {
		t.Errorf("sent %v, want %v", got, want)
	}
	if !strings.Contains(res.Message, "the analyzer is told to read the new file ("+events.TopicEnriched+" sent)") {
		t.Errorf("the message: %s", res.Message)
	}
}

// A file that holds what the title's file holds is that file at another place:
// nothing read of it is forgotten, and nothing is analysed again. One of the
// same size that holds something else is another file.
func TestAFileThatOnlyMovedIsNotAnalysedAgain(t *testing.T) {
	f, b := analysed(t)
	moved := f.write(t, "media/moved/BigBuckBunny_320x180.mp4", 1000) // the old file's bytes
	steps := stepsOfItem(t, f.st, bunny)

	res, err := f.svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: moved})
	if err != nil || !res.Replaced {
		t.Fatalf("ReplaceSource: %+v, %v", res, err)
	}
	if got := marksOf(t, f.st, bunny); !slices.Equal(got, allMarks) {
		t.Errorf("the marks: %v, want %v", got, allMarks)
	}
	if n := chaptersOf(t, f.st, bunny); n != 3 {
		t.Errorf("%d chapters, want 3", n)
	}
	if n := framesOf(t, f.st, bunny); n != 1 {
		t.Errorf("%d frames, want the one", n)
	}
	if got := stepsOfItem(t, f.st, bunny); !slices.Equal(got, steps) {
		t.Errorf("the steps: %v, want %v", got, steps)
	}
	if got := b.take(); len(got) != 0 {
		t.Errorf("sent %v, want nothing", got)
	}
	if !strings.Contains(res.Message, "the new file holds what the old one did: its marks and chapters stay") {
		t.Errorf("the message: %s", res.Message)
	}

	other := f.write(t, "media/Big Buck Bunny (2008) recut.mp4", 1000)
	writeBytes(t, other, []byte("another cut"))
	if _, err := f.svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: other}); err != nil {
		t.Fatal(err)
	}
	if got := marksOf(t, f.st, bunny); !slices.Equal(got, handMarks) {
		t.Errorf("after a file of the same size that holds something else: %v", got)
	}
}

// With the library's v2 layout the title's source says what the old file
// held, also once the original was retired on purpose: the very same file
// given back keeps what was read of it, another does not.
func TestARetiredTitleGivenItsVeryFileBackKeepsItsMarks(t *testing.T) {
	f, b := analysed(t)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('l', 'library.layout', 'v2')`)
	f.cfg.LibraryRoot, f.cfg.WorkRoot = f.dir, f.dir+"/.work"
	f.cfg.ArrivalsRoot = f.dir + "/.work/incoming"
	svc := New(f.st, f.cfg, processing.New(f.st.Pool()), nil).WithReencoder(retry.New(f.st, processing.DefaultPolicy(), b, 0))

	back := f.write(t, ".work/incoming/Bunny (2008).mkv", 1000)
	size, qh1, err := library.QH1(back)
	if err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_playbackassets WHERE id = 'a-bunny'`)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, sizebytes, qh1, state, deletedat)
		VALUES ('s-gone', $1, 'Bunny (2008).mkv', $2, $3, 'deleted', now())`, bunny, size, qh1)

	res, err := svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: back})
	if err != nil || !res.Replaced {
		t.Fatalf("ReplaceSource: %+v, %v", res, err)
	}
	if got := marksOf(t, f.st, bunny); !slices.Equal(got, allMarks) {
		t.Errorf("the very same file back: the marks %v, want %v", got, allMarks)
	}
	if got := b.take(); len(got) != 0 {
		t.Errorf("sent %v, want nothing", got)
	}

	better := f.write(t, ".work/incoming/Bunny 4K.mkv", 9000)
	if _, err := svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: better}); err != nil {
		t.Fatal(err)
	}
	if got := marksOf(t, f.st, bunny); !slices.Equal(got, handMarks) {
		t.Errorf("another file: the marks %v, want %v", got, handMarks)
	}
	// The old original gone from where it was, its source still says what it
	// held: a copy of it is no other file.
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_mediasegments (id, item_id, kind, startms, endms, source)
		VALUES ('m-new', $1, 'credits', 500000, 590000, 'blackframe')`, bunny)
	if err := os.Rename(better, better+".away"); err != nil {
		t.Fatal(err)
	}
	copied := f.write(t, ".work/incoming/Bunny 4K again.mkv", 9000)
	if _, err := svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: copied}); err != nil {
		t.Fatal(err)
	}
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_mediasegments WHERE id = 'm-new'`); n != 1 {
		t.Error("a copy of the old original, gone from its place, was taken for another file")
	}
}

// writeBytes writes b at the start of the file at path, which keeps its size.
func writeBytes(t *testing.T, path string, b []byte) {
	t.Helper()
	h, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	if _, err := h.WriteAt(b, 0); err != nil {
		t.Fatal(err)
	}
}

// A replace while the transcode runs leaves that run alone, and the title is
// analysed all the same. A title never analysed gets the analyzer's steps, so
// that an event that comes to nothing is one the sweep sees.
func TestAReplaceWhileTheTitleIsEncodedStillAnalysesIt(t *testing.T) {
	f, b := analysed(t)
	storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_itemprocessingsteps WHERE item_id = $1 AND step NOT IN ('scan', 'transcode')`, bunny)
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemprocessingsteps SET status = 'in_progress', modifiedat = localtimestamp
		WHERE item_id = $1 AND step = 'transcode'`, bunny)

	res, err := f.svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: f.cur, Reencode: true})
	if err != nil || res.Reencode == nil || res.Reencode.Busy != 1 || res.Reencode.Reencoded != 0 {
		t.Fatalf("ReplaceSource: %+v, %v", res, err)
	}
	want := []string{"blackframe pending", "chapter pending", "scan pending", "silence pending", "subtitle pending",
		"tidb pending", "transcode in_progress"}
	if got := stepsOfItem(t, f.st, bunny); !slices.Equal(got, want) {
		t.Errorf("the steps: %v, want %v", got, want)
	}
	if got, want := b.take(), []string{events.TopicEnriched + " " + bunny + " analyze reencode movie"}; !slices.Equal(got, want) {
		t.Errorf("sent %v, want %v", got, want)
	}
	// its triggers are noted as sent: the reaper watches them
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_itemprocessingsteps WHERE item_id = $1
		AND step <> 'scan' AND status = 'pending' AND dispatchedat IS NOT NULL`, bunny); n != 5 {
		t.Errorf("%d analysis steps are noted as sent, want 5", n)
	}
}

// Without an event bus the old file's marks go all the same and the analysis
// waits; an analysis that could not be sent is failed, and sent again by the
// sweep. Neither fails the replace.
func TestAReplaceWhoseAnalysisCannotBeSent(t *testing.T) {
	f, b := analysed(t)
	b.off = true
	res, err := f.svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: f.cur, Reencode: true})
	if err != nil || !res.Replaced || res.Reencode == nil || !strings.HasPrefix(res.Reencode.Message, "cannot re-encode: no event bus") ||
		!strings.Contains(res.Message, "its analysis waits, unsent: no event bus") {
		t.Fatalf("without a bus: %+v, %v", res, err)
	}
	if got := marksOf(t, f.st, bunny); !slices.Equal(got, handMarks) {
		t.Errorf("without a bus, the marks: %v", got)
	}
	want := []string{"blackframe pending", "chapter pending", "package done", "scan pending", "silence pending",
		"subtitle pending", "tidb pending", "transcode done"}
	if got := stepsOfItem(t, f.st, bunny); !slices.Equal(got, want) {
		t.Errorf("without a bus, the steps: %v, want %v", got, want)
	}

	b.off, b.down = false, true
	next := f.write(t, "media/Big Buck Bunny (2008) Remastered.mkv", 20)
	res, err = f.svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: next, Reencode: true})
	if err != nil || !res.Replaced || res.Reencode == nil || res.Reencode.NotSent != 1 ||
		!strings.Contains(res.Message, "the analysis of the new file could not be sent (broker: not the leader)") {
		t.Fatalf("with the bus down: %+v, %v", res, err)
	}
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_itemprocessingsteps WHERE item_id = $1
		AND step = ANY($2) AND status = 'failed' AND error LIKE 'the analysis of the new file could not be sent%'`,
		bunny, processing.AnalyzerSteps); n != 5 {
		t.Errorf("%d analysis steps are failed, want 5", n)
	}
}

// A title given other files at once: its marks and chapters are the newest
// file's alone to say, none of an older one is left, and each replace told
// the analyzer.
func TestTwoReplacesAtOnceAnalyseTheTitle(t *testing.T) {
	f, b := analysed(t)
	next := f.write(t, "media/Big Buck Bunny (2008) Remastered.mkv", 20)
	var wg sync.WaitGroup
	for _, p := range []string{f.cur, next} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := f.svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: p, Reencode: true}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if got := marksOf(t, f.st, bunny); !slices.Equal(got, handMarks) {
		t.Errorf("the marks: %v", got)
	}
	if got := b.take(); len(got) != 2 {
		t.Errorf("sent %v, want the analyzer told twice", got)
	}
}

// A title given another file and encoded again is analysed again first: the
// marks and chapters read of the old file are gone, the mark set by hand
// stays, its analysis waits, and the analyzer is told, not the transcoder,
// which the analyzer tells once it is done. The package stays, to play until
// the new one is made.
func TestAReplacedFileIsAnalysedAgain(t *testing.T) {
	f, b := analysed(t)

	res, err := f.svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: f.cur, Reencode: true})
	if err != nil || !res.Replaced || res.Reencode == nil || res.Reencode.Reencoded != 1 || res.Reencode.Busy != 0 ||
		res.Reencode.NotSent != 0 {
		t.Fatalf("ReplaceSource: %+v, %v", res, err)
	}
	if got := marksOf(t, f.st, bunny); !slices.Equal(got, handMarks) {
		t.Errorf("the marks: %v, want %v", got, handMarks)
	}
	if n := chaptersOf(t, f.st, bunny); n != 0 {
		t.Errorf("%d chapters of the old file stay", n)
	}
	want := []string{"blackframe pending", "chapter pending", "package pending", "scan pending", "silence pending",
		"subtitle pending", "tidb pending", "transcode pending"}
	if got := stepsOfItem(t, f.st, bunny); !slices.Equal(got, want) {
		t.Errorf("the steps: %v, want %v", got, want)
	}
	if got, want := b.take(), []string{events.TopicEnriched + " " + bunny + " analyze reencode movie"}; !slices.Equal(got, want) {
		t.Errorf("sent %v, want %v", got, want)
	}
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_playbackassets WHERE item_id = $1
		AND kind = 'packaged'`, bunny); n != 1 {
		t.Error("the package of the old file is gone before the new one is made")
	}
}
