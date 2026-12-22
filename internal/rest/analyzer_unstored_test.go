package rest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// analysis is a film m1 and its analysis as the analyzer reports it.
type analysis struct {
	t     *testing.T
	st    *store.Store
	h     http.Handler
	token string
}

func newAnalysis(t *testing.T, st *store.Store) *analysis {
	t.Helper()
	storetest.AddItem(t, st, "m1", "movie", "A Film", "")
	h, iss := server(t, st, testConfig(t.TempDir()))
	return &analysis{t: t, st: st, h: h, token: iss.Service(t, "zaentrum-manager")}
}

func (a *analysis) do(method, path, body string, want int) string {
	a.t.Helper()
	w := do(a.h, method, "/api/analyze/items/m1"+path, body, a.token)
	if w.Code != want {
		a.t.Fatalf("%s %s %s: %d %s, want %d", method, path, body, w.Code, w.Body.String(), want)
	}
	return w.Body.String()
}

func (a *analysis) report(step, status string) {
	a.t.Helper()
	a.do(http.MethodPut, "/steps/"+step, `{"status": "`+status+`"}`, http.StatusOK)
}

// failed is the answer to the analyzer's report that it gives up on the
// title.
type failed struct {
	StepsSkipped  int       `json:"stepsSkipped"`
	UnstoredSteps *[]string `json:"unstoredSteps"`
}

func (a *analysis) fail(body string) failed {
	a.t.Helper()
	var f failed
	if err := json.Unmarshal([]byte(a.do(http.MethodPost, "/fail", body, http.StatusOK)), &f); err != nil {
		a.t.Fatal(err)
	}
	return f
}

// unstored is the answer's list of the steps failed as not stored, in order;
// "none" when the answer has no such list.
func (f failed) unstored() string {
	if f.UnstoredSteps == nil {
		return "none"
	}
	s := slices.Clone(*f.UnstoredSteps)
	slices.Sort(s)
	return "[" + strings.Join(s, " ") + "]"
}

// step is a step's status and failures in a row, as "failed 1".
func (a *analysis) step(name string) string {
	a.t.Helper()
	var status string
	var failures int
	if err := a.st.Pool().QueryRow(context.Background(), `SELECT status, COALESCE((to_jsonb(s)->>'failures')::int, -1)
		FROM com_nalet_katalog_itemprocessingsteps s WHERE item_id = 'm1' AND step = $1`, name).Scan(&status, &failures); err != nil {
		a.t.Fatalf("step %s: %v", name, err)
	}
	return fmt.Sprintf("%s %d", status, failures)
}

func (a *analysis) wantSteps(when string, want map[string]string) {
	a.t.Helper()
	for name, w := range want {
		if got := a.step(name); got != w {
			a.t.Errorf("%s: %s is %q, want %q", when, name, got, w)
		}
	}
}

// running is an analysis under way: chapter and blackframe have found
// segments and are not done, silence waits, subtitle is done.
func (a *analysis) running() {
	a.t.Helper()
	a.report("chapter", "in_progress")
	a.report("blackframe", "in_progress")
	a.report("silence", "pending")
	a.report("subtitle", "done")
}

// The steps a failure names as not stored fail with the title, each counting a
// failure and scheduled for a retry, before the rest are skipped; the answer
// lists them. The same report again counts nothing more.
func TestAFailureNamesTheStepsNotStored(t *testing.T) {
	a := newAnalysis(t, storetest.Open(t))
	a.running()
	body := `{"reason": "http 422", "unstoredSteps": ["chapter", "blackframe"]}`
	want := map[string]string{"scan": "failed 1", "chapter": "failed 1", "blackframe": "failed 1",
		"silence": "skipped 0", "subtitle": "done 0"}
	got := a.fail(body)
	if got.unstored() != "[blackframe chapter]" || got.StepsSkipped != 1 {
		t.Errorf("the answer: %s, %d skipped", got.unstored(), got.StepsSkipped)
	}
	a.wantSteps("the report", want)
	if n := storetest.Count(t, a.st, `SELECT count(*) FROM com_nalet_katalog_itemprocessingsteps
		WHERE step IN ('chapter', 'blackframe') AND error = 'segments not stored: http 422'
		  AND lasterror = error AND nextretryat IS NOT NULL`); n != 2 {
		t.Errorf("%d steps say why and wait for a retry, want 2", n)
	}
	got = a.fail(body)
	if got.unstored() != "[blackframe chapter]" || got.StepsSkipped != 0 {
		t.Errorf("the answer again: %s, %d skipped", got.unstored(), got.StepsSkipped)
	}
	a.wantSteps("the report again", want)
}

// A named step the catalog set waiting again meanwhile stays waiting: what the
// pass found is not of the title as it is. It is neither failed nor skipped.
func TestAStepSetWaitingAgainIsNotFailedAsUnstored(t *testing.T) {
	a := newAnalysis(t, storetest.Open(t))
	a.running()
	if _, err := processing.New(a.st.Pool()).ResetForItems(context.Background(), []string{"m1"},
		[]string{"blackframe"}); err != nil {
		t.Fatal(err)
	}
	got := a.fail(`{"reason": "http 422", "unstoredSteps": ["chapter", "blackframe"]}`)
	if got.unstored() != "[chapter]" {
		t.Errorf("the answer lists %s, want [chapter]", got.unstored())
	}
	a.wantSteps("the report", map[string]string{"scan": "failed 1", "chapter": "failed 1", "blackframe": "pending 0",
		"silence": "skipped 0"})
}

// So too where the other steps that wait or run are failed rather than
// skipped, the analysis being of a new file or the transcode waiting for it.
func TestAStepSetWaitingAgainStaysSoWhereTheOthersAreFailed(t *testing.T) {
	for name, waits := range map[string]func(a *analysis){
		"a new file": func(a *analysis) {
			a.do(http.MethodPut, "/steps/blackframe", `{"status": "pending", "details": "`+processing.NewFileNote+`"}`,
				http.StatusOK)
		},
		"a transcode waits": func(a *analysis) {
			a.report("transcode", "pending")
			if _, err := processing.New(a.st.Pool()).ResetForItems(context.Background(), []string{"m1"},
				[]string{"blackframe"}); err != nil {
				a.t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := newAnalysis(t, storetest.Open(t))
			a.running()
			waits(a)
			got := a.fail(`{"reason": "http 422", "unstoredSteps": ["chapter", "blackframe"]}`)
			if got.unstored() != "[chapter]" {
				t.Errorf("the answer lists %s, want [chapter]", got.unstored())
			}
			a.wantSteps("the report", map[string]string{"scan": "failed 1", "chapter": "failed 1",
				"blackframe": "pending 0", "silence": "failed 1"})
		})
	}
}

// A name that is no analysis step refuses the whole report: nothing of it is
// written.
func TestAFailureNamingNoAnalysisStepIsRefused(t *testing.T) {
	a := newAnalysis(t, storetest.Open(t))
	a.running()
	for _, name := range []string{"nope", "transcode", "scan"} {
		out := a.do(http.MethodPost, "/fail", `{"reason": "r", "unstoredSteps": ["chapter", "`+name+`"]}`,
			http.StatusBadRequest)
		if !strings.Contains(out, "not an analysis step: "+name) {
			t.Errorf("%s: %s", name, out)
		}
	}
	a.wantSteps("after the refusals", map[string]string{"chapter": "in_progress 0", "silence": "pending 0"})
	if n := storetest.Count(t, a.st, `SELECT count(*) FROM com_nalet_katalog_itemprocessingsteps
		WHERE step IN ('scan', 'transcode')`); n != 0 {
		t.Errorf("%d steps written by a refused report", n)
	}
}

// A report without the list, an older analyzer's, is answered without one and
// does what it did. A step the title's failure skipped keeps its count, so a
// failure reported for it afterwards goes on counting.
func TestAFailureWithoutUnstoredStepsIsAsBefore(t *testing.T) {
	a := newAnalysis(t, storetest.Open(t))
	a.report("chapter", "failed")
	a.report("chapter", "in_progress")
	got := a.fail(`{"reason": "r"}`)
	if got.unstored() != "none" || got.StepsSkipped != 1 {
		t.Errorf("the answer: %s, %d skipped", got.unstored(), got.StepsSkipped)
	}
	a.wantSteps("the report", map[string]string{"scan": "failed 1", "chapter": "skipped 1"})
	a.report("chapter", "failed")
	a.wantSteps("failed after the title", map[string]string{"chapter": "failed 2"})
	// An empty list is a list: the answer has one too.
	if got := a.fail(`{"unstoredSteps": []}`); got.unstored() != "[]" {
		t.Errorf("an empty list is answered %s", got.unstored())
	}
}

// Where the analysis is of a new file, a named step fails once and still says
// that it is of a new file, and the others fail with it.
func TestAStepNotStoredOfANewFileStaysOfTheNewFile(t *testing.T) {
	a := newAnalysis(t, storetest.Open(t))
	for _, step := range []string{"chapter", "silence"} {
		a.do(http.MethodPut, "/steps/"+step, `{"status": "pending", "details": "`+processing.NewFileNote+`"}`,
			http.StatusOK)
	}
	a.do(http.MethodPut, "/steps/chapter", `{"status": "in_progress", "details": "`+processing.NewFileNote+`"}`,
		http.StatusOK)
	if got := a.fail(`{"reason": "r", "unstoredSteps": ["chapter"]}`); got.unstored() != "[chapter]" {
		t.Errorf("the answer lists %s", got.unstored())
	}
	a.wantSteps("the report", map[string]string{"chapter": "failed 1", "silence": "failed 1"})
	if n := storetest.Count(t, a.st, `SELECT count(*) FROM com_nalet_katalog_itemprocessingsteps
		WHERE step IN ('chapter', 'silence') AND details = $1`, processing.NewFileNote); n != 2 {
		t.Errorf("%d steps say they are of a new file, want 2", n)
	}
}

// The title's failure, the steps not stored and the skipping of the rest are
// one transaction: when the last fails, nothing is written.
func TestAFailureIsRecordedWholeOrNotAtAll(t *testing.T) {
	a := newAnalysis(t, storetest.Open(t))
	a.running()
	storetest.Exec(t, a.st, `CREATE FUNCTION no_skip() RETURNS trigger LANGUAGE plpgsql AS
		$$ BEGIN RAISE EXCEPTION 'no step is skipped'; END $$`)
	storetest.Exec(t, a.st, `CREATE TRIGGER no_skip BEFORE UPDATE ON com_nalet_katalog_itemprocessingsteps
		FOR EACH ROW WHEN (NEW.status = 'skipped') EXECUTE FUNCTION no_skip()`)
	a.do(http.MethodPost, "/fail", `{"reason": "r", "unstoredSteps": ["chapter"]}`, http.StatusInternalServerError)
	a.wantSteps("after the failed report", map[string]string{"chapter": "in_progress 0", "silence": "pending 0"})
	if n := storetest.Count(t, a.st, `SELECT count(*) FROM com_nalet_katalog_itemprocessingsteps
		WHERE step = 'scan'`); n != 0 {
		t.Errorf("the title's failure was written without the rest")
	}
}

// A catalog without migration 033 takes the report too, as the first thing it
// is told: the steps are put in the table directly, so that the report is what
// finds the columns missing.
func TestAFailureNamesTheStepsNotStoredWithoutTheRetriesMigration(t *testing.T) {
	a := newAnalysis(t, storetest.OpenBase(t))
	storetest.Exec(t, a.st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status) VALUES
		('p1', 'm1', 'chapter', 'in_progress'), ('p2', 'm1', 'blackframe', 'in_progress')`)
	if got := a.fail(`{"reason": "r", "unstoredSteps": ["chapter"]}`); got.unstored() != "[chapter]" {
		t.Errorf("the answer lists %s", got.unstored())
	}
	a.wantSteps("the report", map[string]string{"scan": "failed -1", "chapter": "failed -1", "blackframe": "skipped -1"})
}

// The step list says that the failure report takes the steps not stored, so
// the analyzer knows before it sends it.
func TestTheStepListSaysAFailureTakesUnstoredSteps(t *testing.T) {
	a := newAnalysis(t, storetest.Open(t))
	a.running()
	var list struct {
		Steps              map[string]string `json:"steps"`
		TakesUnstoredSteps bool              `json:"takesUnstoredSteps"`
	}
	if err := json.Unmarshal([]byte(a.do(http.MethodGet, "/steps", "", http.StatusOK)), &list); err != nil {
		t.Fatal(err)
	}
	if !list.TakesUnstoredSteps || list.Steps["chapter"] != "in_progress" {
		t.Errorf("the step list: %+v", list)
	}
}
