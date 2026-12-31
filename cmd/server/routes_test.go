package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/auth/authtest"
	"github.com/zaentrum/katalog-manager/internal/automation"
	"github.com/zaentrum/katalog-manager/internal/capability"
	"github.com/zaentrum/katalog-manager/internal/compliance"
	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/events"
	"github.com/zaentrum/katalog-manager/internal/export"
	"github.com/zaentrum/katalog-manager/internal/extras"
	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/moves"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/rest"
	"github.com/zaentrum/katalog-manager/internal/retry"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/storageops"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
	"github.com/zaentrum/katalog-manager/internal/stream"
)

// fakes stands in for every integration the GraphQL operations call, and
// records each call.
type fakes struct {
	st    *store.Store
	mu    sync.Mutex
	calls []string
}

func (f *fakes) called(c string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, c)
}

// take returns the calls made since the last take.
func (f *fakes) take() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.calls
	f.calls = nil
	return c
}

func (f *fakes) Trigger(ctx context.Context, source string, _ model.ScanBy) (string, error) {
	f.called("scan " + source)
	j, err := f.st.StartScanJob(ctx, source, "test-host/fake")
	if err != nil {
		return "", err
	}
	return j.ID, nil
}

// TriggerLibrary records the library's scan as the scanner does, one at a time,
// and runs none.
func (f *fakes) TriggerLibrary(ctx context.Context, library string, by model.ScanBy) (string, error) {
	f.called("scan library " + library)
	j, _, err := f.st.StartLibraryScan(ctx, library, by, "test-host/fake")
	if err != nil {
		return "", err
	}
	return j.ID, nil
}
func (f *fakes) EnrichOne(_ context.Context, id string) (string, string, error) {
	f.called("enrich " + id)
	return "done", "", nil
}
func (f *fakes) IdentifyOne(_ context.Context, id, _ string, _ *int64) (string, string, error) {
	f.called("identify " + id)
	return "done", "", nil
}
func (f *fakes) IdentifyAsked(_ context.Context, id, _ string, _ *int64, ask store.MatchAsk) (string, string, error) {
	f.called("identify " + id + ", " + askedWords(ask))
	return "done", "", nil
}

// askedWords are what is said of a match, in words.
func askedWords(ask store.MatchAsk) string {
	seen := "nothing"
	if ask.Seen != nil {
		seen = *ask.Seen
	}
	return fmt.Sprintf("seen %s, file wrong %v", seen, ask.FileWrong)
}
func (f *fakes) MatchCandidates(_ context.Context, id, _ string, _ *int) ([]graph.MatchCandidate, error) {
	f.called("match candidates " + id)
	return []graph.MatchCandidate{{TmdbID: 1, Title: "A Film"}}, nil
}
func (f *fakes) DescribeByHand(_ context.Context, id string, on bool, seen *string) error {
	f.called(fmt.Sprintf("describe %s by hand %v, ", id, on) + askedWords(store.MatchAsk{Seen: seen}))
	return nil
}
func (f *fakes) EnrichPending(context.Context, int32, string) (int32, error) {
	f.called("enrich pending")
	return 0, nil
}
func (f *fakes) BackfillEpisodeBackdrops(context.Context) (int32, int32, error) {
	f.called("backfill backdrops")
	return 0, 0, nil
}
func (f *fakes) RetryNotFound(context.Context, string) (int32, error) {
	f.called("retry not found")
	return 0, nil
}
func (f *fakes) RefreshPeople(context.Context, bool) (graph.PeopleRefreshResult, error) {
	f.called("refresh people")
	return graph.PeopleRefreshResult{}, nil
}
func (f *fakes) BackfillRatings(context.Context, bool) (graph.RatingsBackfillResult, error) {
	f.called("backfill ratings")
	return graph.RatingsBackfillResult{}, nil
}
func (f *fakes) PackageItem(_ context.Context, id string) (graph.PackageResult, error) {
	f.called("package " + id)
	return graph.PackageResult{}, nil
}
func (f *fakes) ValidateItem(_ context.Context, id string) (graph.ValidateResult, error) {
	f.called("validate " + id)
	return graph.ValidateResult{Code: "ok", Message: "ok"}, nil
}
func (f *fakes) RemoveItem(_ context.Context, id string, files, packages bool, _ string) (graph.RemoveResult, error) {
	f.called(fmt.Sprintf("remove %s, files %v, packages %v", id, files, packages))
	return graph.RemoveResult{Deleted: true, ItemsRemoved: 1}, nil
}
func (f *fakes) RemoveExpecting(_ context.Context, id string, files, packages bool, _ string, episodes int32) (graph.RemoveResult, error) {
	f.called(fmt.Sprintf("remove %s with %d episodes, files %v, packages %v", id, episodes, files, packages))
	return graph.RemoveResult{Deleted: true, ItemsRemoved: 1}, nil
}
func (f *fakes) RemoveAsked(_ context.Context, id string, files, packages bool, _ string, episodes *int32, ask store.MatchAsk) (graph.RemoveResult, error) {
	n := "any"
	if episodes != nil {
		n = fmt.Sprint(*episodes)
	}
	f.called(fmt.Sprintf("remove %s with %s episodes, files %v, packages %v, %s", id, n, files, packages, askedWords(ask)))
	return graph.RemoveResult{Deleted: true, ItemsRemoved: 1}, nil
}
func (f *fakes) PreviewRemoval(_ context.Context, id string) (graph.RemovalPreview, error) {
	f.called("preview the removal of " + id)
	return graph.RemovalPreview{Items: 1}, nil
}
func (f *fakes) Leftovers(_ context.Context, titleID string, _, _ int32) (graph.LeftoverPage, error) {
	f.called("list the leftovers of " + titleID)
	return graph.LeftoverPage{}, nil
}
func (f *fakes) RemoveLeftovers(_ context.Context, titleID string) (graph.LeftoverRemoval, error) {
	f.called("remove the leftovers of " + titleID)
	return graph.LeftoverRemoval{}, nil
}
func (f *fakes) RetryStep(_ context.Context, itemID, step string) (graph.RetryStepResult, error) {
	f.called("retry " + itemID + " " + step)
	return graph.RetryStepResult{ItemID: itemID, Step: step, Message: "left alone"}, nil
}
func (f *fakes) RetryFailed(_ context.Context, step string) (graph.RetryFailedResult, error) {
	f.called("retry the failed " + step)
	return graph.RetryFailedResult{Message: "none"}, nil
}
func (f *fakes) ReencodeItem(_ context.Context, id string) (graph.ReencodeResult, error) {
	f.called("reencode " + id)
	return graph.ReencodeResult{ItemID: id, Titles: 1, Busy: 1, Message: "left alone"}, nil
}
func (f *fakes) ReplaceSource(_ context.Context, in graph.ReplaceSourceRequest) (graph.ReplaceSourceResult, error) {
	f.called(fmt.Sprintf("replace the file of %s%s with %s, delete %v, reencode %v", in.ItemID, in.ItemPath, in.Path,
		in.DeleteOldFile, in.Reencode))
	return graph.ReplaceSourceResult{ItemID: in.ItemID, OldPath: "/media/a-film.mkv", Path: in.Path, Replaced: true,
		Reencode: &graph.ReencodeResult{ItemID: in.ItemID, Titles: 1, Reencoded: 1, Message: "encoding it again"}, Message: "replaced"}, nil
}
func (f *fakes) ReplaceSourceDone(_ context.Context, itemID, key string) (*graph.ReplaceSourceResult, error) {
	f.called("what the replace of " + itemID + " asked with " + key + " did")
	return &graph.ReplaceSourceResult{ItemID: itemID, Path: "/media/a-film-1080p.mkv", Replaced: true, Repeated: true,
		FileState: "present", Message: "a replace asked with the key " + key + " gave the title its file already"}, nil
}
func (f *fakes) Overview(context.Context, string, int32, int32) (graph.ProcessingOverview, error) {
	f.called("processing overview")
	return graph.ProcessingOverview{}, nil
}
func (f *fakes) ClearReencodeQueue(_ context.Context, states []string) (int32, error) {
	f.called("clear the re-encode queue " + strings.Join(states, ","))
	return 2, nil
}
func (f *fakes) Policy(context.Context) (graph.RetryPolicyInfo, error) {
	f.called("retry policy")
	return graph.RetryPolicyInfo{MaxAttempts: 3}, nil
}

func (f *fakes) PipelineRules(context.Context) (graph.PipelineRules, error) {
	f.called("pipeline rules")
	return graph.PipelineRules{}, nil
}
func (f *fakes) Report(_ context.Context, c graph.ComplianceFilter, o graph.ComplianceOrder, first int32, after string) (
	graph.ComplianceReport, error) {
	f.called(fmt.Sprintf("compliance report %s %s %q %s %v %d %q", c.Kind, strings.Join(c.Rules, ","), c.Search, o.Sort,
		o.Descending, first, after))
	return graph.ComplianceReport{}, nil
}
func (f *fakes) Matching(_ context.Context, c graph.ComplianceFilter) (graph.ComplianceMatching, error) {
	f.called(fmt.Sprintf("compliance matching %s %s %q", c.Kind, strings.Join(c.Rules, ","), c.Search))
	return graph.ComplianceMatching{Queueable: []string{"m1"}, AlreadyQueued: 1}, nil
}
func (f *fakes) Refresh(_ context.Context, kind string) (bool, error) {
	f.called("refresh compliance " + kind)
	return true, nil
}
func (f *fakes) EnqueueReencode(_ context.Context, req graph.ReencodeRequest) (graph.ReencodeEnqueued, error) {
	f.called("rework " + strings.Join(req.Items, ","))
	return graph.ReencodeEnqueued{Queued: int32(len(req.Items))}, nil
}
func (f *fakes) Changed(expected, now int32) graph.ComplianceQueued {
	f.called(fmt.Sprintf("say the matching titles changed from %d to %d", expected, now))
	return graph.ComplianceQueued{Message: "changed"}
}
func (f *fakes) Start(_ context.Context, req library.ListRequest) (library.ListRun, error) {
	what := strings.Join(req.Items, ",")
	var from *string
	if req.FromRun != "" {
		what, from = "the dry run "+req.FromRun, &req.FromRun
	}
	f.called(fmt.Sprintf("retire the originals of %s, dry run %v", what, req.DryRun))
	return library.ListRun{ID: "r1", State: library.RunRunning, DryRun: req.DryRun, FromRun: from, RequestedBy: req.By,
		StartedAt: time.Date(2026, 10, 27, 9, 0, 0, 0, time.UTC), Total: len(req.Items), Pending: len(req.Items)}, nil
}
func (f *fakes) Stop(_ context.Context, by string) (*library.ListRun, error) {
	f.called("stop the retire run")
	at, why := time.Date(2026, 10, 27, 9, 5, 0, 0, time.UTC), "stopped by "+by+" (stopRetireRun)"
	return &library.ListRun{ID: "r1", State: library.RunStopped, RequestedBy: "an-admin", StartedAt: at.Add(-5 * time.Minute),
		FinishedAt: &at, Error: &why, Total: 2, Retired: 1, Pending: 1}, nil
}
func (f *fakes) Latest(context.Context) (*library.ListRun, error) {
	f.called("the retire run")
	at := time.Date(2026, 10, 27, 9, 5, 0, 0, time.UTC)
	return &library.ListRun{ID: "r1", State: library.RunDone, DryRun: true, RequestedBy: "an-admin",
		StartedAt: at.Add(-5 * time.Minute), FinishedAt: &at, Total: 1, WouldRetire: 1, Bytes: 4e9}, nil
}
func (f *fakes) Items(_ context.Context, id string, first, after int, result string) ([]library.ListItem, error) {
	f.called(fmt.Sprintf("the titles of retire run %s: %d after %d, %q", id, first, after, result))
	r, src := library.ListWouldRetire, "s1"
	return []library.ListItem{{Position: 1, ItemID: "m1", Result: &r, SourceID: &src}}, nil
}
func (f *fakes) Queued(_ context.Context, res graph.ReencodeEnqueued, matching bool) (graph.ComplianceQueued, error) {
	f.called(fmt.Sprintf("say %d queued, %d already, %d skipped, matching %v", res.Queued, res.AlreadyQueued, len(res.Skipped),
		matching))
	return graph.ComplianceQueued{Queued: res.Queued, Message: "queued"}, nil
}

// fakeExtra is the extra the fakes answer with.
func fakeExtra(id, itemID string) *model.Extra {
	return &model.Extra{ID: id, ItemID: itemID, Kind: "trailer", Title: "Trailer", RegisteredBy: "api", State: "pending"}
}

func (f *fakes) AddExtra(_ context.Context, in graph.AddExtraRequest) (graph.AddExtraResult, error) {
	f.called("add extra " + in.ItemID + " " + in.Path)
	return graph.AddExtraResult{Extra: fakeExtra("x1", in.ItemID), Created: true}, nil
}
func (f *fakes) RemoveExtra(_ context.Context, id, _ string) (*model.Extra, error) {
	f.called("remove extra " + id)
	return fakeExtra(id, "m1"), nil
}
func (f *fakes) PackageExtra(_ context.Context, id string) (graph.ExtraPackagingResult, error) {
	f.called("package extra " + id)
	return graph.ExtraPackagingResult{Extras: []*model.Extra{fakeExtra(id, "m1")}, Queued: 1, Message: "packaging it again"}, nil
}
func (f *fakes) PackageExtras(_ context.Context, itemID string) (graph.ExtraPackagingResult, error) {
	f.called("package extras " + itemID)
	return graph.ExtraPackagingResult{Extras: []*model.Extra{}, Message: "the title has no extras"}, nil
}

// CheckSecret checks the TMDB key as TMDB would: it refuses refusedToken,
// cannot be asked about uncheckedToken and takes any other; it checks no
// other key.
func (f *fakes) CheckSecret(_ context.Context, key, value string) graph.SecretCheck {
	f.called("check " + key)
	switch {
	case key != "tmdb.api_key":
		return graph.SecretCheck{}
	case value == refusedToken:
		return graph.SecretCheck{Status: graph.SecretRefused, Message: "TMDB refused the token (HTTP 401)"}
	case value == uncheckedToken:
		return graph.SecretCheck{Status: graph.SecretUnchecked, Message: "could not check the token with TMDB (HTTP 503): it is saved all the same"}
	}
	return graph.SecretCheck{Status: graph.SecretValid, Message: "TMDB took the token"}
}

// The secrets the instance holds; no answer may carry one.
const tmdbSecret, fanartSecret, omdbSecret = "tmdb-secret-token", "fanart-secret-key", "omdb-secret-key"

// The TMDB tokens an admin sets; no answer may carry one either.
const refusedToken, uncheckedToken, goodToken = "a-token-tmdb-refuses", "a-token-tmdb-cannot-check", "a-token-tmdb-takes"

// instance is the service as main wires it, on a test database, with fakes
// for its integrations and a test issuer whose tokens it takes.
type instance struct {
	url string
	iss *authtest.Issuer
	st  *store.Store
	cfg config.Config
	f   *fakes
	// check is the library's compliance check, and list the runner of the
	// lists of originals to retire, when the instance is wired with it
	// (wiring.compliance).
	check *compliance.Service
	list  *library.RetireList
	// every answer's body, to be searched for a secret
	mu      sync.Mutex
	answers []string
}

var streamKey = []byte("0123456789abcdef0123456789abcdef")

func newInstance(t *testing.T) *instance {
	t.Helper()
	return newInstanceWith(t, nil)
}

// newInstanceWith is newInstance with the pipeline's retries pipeline makes
// of the instance's store (nil: a fake).
func newInstanceWith(t *testing.T, pipeline func(*store.Store) graph.Pipeline) *instance {
	t.Helper()
	return newInstanceWired(t, wiring{pipeline: pipeline})
}

// wiring is what an instance is wired with instead of a fake: the
// pipeline's retries, the extras, the event bus the REST routes announce
// on and what gives a title another file (encoding it again through the
// pipeline), each made of the instance's store and configuration; and,
// with compliance, the library's compliance check, whose rework goes
// through the pipeline's queue.
// titleActions is what packages, validates and removes titles.
type titleActions interface {
	graph.Packager
	graph.Validator
	graph.Remover
	graph.LeftoverKeeper
}

type wiring struct {
	pipeline   func(*store.Store) graph.Pipeline
	extras     func(*store.Store, config.Config) *extras.Service
	events     *events.Producer
	sources    func(*store.Store, config.Config, graph.Pipeline) graph.SourceReplacer
	compliance bool
	// matches finds the titles one may be matched to, and has one described by
	// hand, in place of the fakes.
	matches func(*store.Store, config.Config) graph.Matcher
	// actions packages, validates and removes titles in place of the fakes.
	actions func(*store.Store, config.Config) titleActions
	// gate puts the gate that keeps a call's key behind the sign-in, as main
	// wires it, checking passes against the keys of the portal-api at portal.
	gate   bool
	portal string
}

func newInstanceWired(t *testing.T, w wiring) *instance {
	t.Helper()
	pipeline := w.pipeline
	st := storetest.Open(t)
	storetest.Exec(t, st, `CREATE VIEW katalogservice_items AS SELECT id, createdat, createdby, modifiedat, modifiedby,
		type, title, sorttitle, year, description, rating, durationms, parent_id, seasonnumber, episodenumber, tagline,
		NULL::varchar AS posterurl, NULL::varchar AS backdropurl, NULL::bigint AS runtimemin, NULL::varchar AS yeartext
		FROM com_nalet_katalog_items`)
	storetest.AddItem(t, st, "m1", "movie", "A Film", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary)
		VALUES ('src-m1', 'm1', '/media/a-film.mkv', true)`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, createdat, modifiedat, item_id, step, status,
		attempts, error, failures, lasterror) VALUES ('st-m1', now(), now(), 'm1', 'transcode', 'failed', 3, 'ffmpeg exited 1', 1, 'ffmpeg exited 1')`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_people (id, name) VALUES ('p1', 'Ada')`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES
		('set-tmdb', 'tmdb.api_key', $1), ('set-fanart', 'fanart.api_key', $2),
		('set-langs', 'packager.languages', 'en,de'), ('set-gone', 'scanner.old', 'x')`, tmdbSecret, fanartSecret)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_scanjobs (id, source, status) VALUES ('scan-1', 'nfs', 'done')`)

	iss := authtest.NewIssuer(t)
	dir := t.TempDir()
	cfg := config.Config{AdminRole: "zaentrum-admin", AddonRole: "zaentrum-addon", RolesClaim: auth.DefaultRolesClaim,
		ServiceClients: []string{"zaentrum-manager"}, NFSRoot: dir + "/media", PackagesRoot: dir + "/packages",
		LibraryRoot: dir + "/library", ExtrasRoot: dir + "/extras", LibraryVolumes: map[string]string{"archive": dir + "/archive"},
		Storages: &storage.Set{}, StreamSigningKey: base64.StdEncoding.EncodeToString(streamKey)}
	if err := os.MkdirAll(dir+"/archive/films", 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	jwt, err := auth.NewJWTVerifier(ctx, iss.URL, cfg.Audience, false, false)
	if err != nil {
		t.Fatal(err)
	}
	sv, err := auth.NewStreamVerifier(base64.StdEncoding.EncodeToString(streamKey))
	if err != nil {
		t.Fatal(err)
	}
	f := &fakes{st: st}
	var pipe graph.Pipeline = f
	if pipeline != nil {
		pipe = pipeline(st)
	}
	var x graph.Extras = f
	var taker rest.ExtraTaker
	if w.extras != nil {
		svc := w.extras(st, cfg)
		x, taker = svc, svc
	}
	var sources graph.SourceReplacer = f
	if w.sources != nil {
		sources = w.sources(st, cfg, pipe)
	}
	var reencode rest.Reencoder
	if q, ok := pipe.(rest.Reencoder); ok {
		reencode = q
	}
	services := graph.Services{Scanner: f, Enricher: f, Matches: f, People: f, Ratings: f, Packager: f, Validator: f, Remover: f,
		Leftovers: f, Pipeline: pipe, Secrets: f, Extras: x, Sources: sources, Compliance: f, Rework: f, Retirement: f}
	deps := rest.Deps{Store: st, Cfg: cfg, Steps: processing.New(st.Pool()), Events: w.events, Extras: taker, Reencode: reencode}
	if r, ok := pipe.(*retry.Service); ok {
		deps.Analyses = r
	}
	if w.matches != nil {
		services.Matches = w.matches(st, cfg)
	}
	if w.actions != nil {
		a := w.actions(st, cfg)
		services.Packager, services.Validator, services.Remover, services.Leftovers = a, a, a, a
	}
	var check *compliance.Service
	var list *library.RetireList
	if w.compliance {
		check = compliance.New(st, cfg)
		services.Compliance, deps.Compliance = check, check
		if q, ok := pipe.(graph.Rework); ok {
			services.Rework = q
		}
		if r, ok := pipe.(*retry.Service); ok {
			r.WithCompliance(check)
		}
		list = library.NewRetireList(st.Pool(), cfg, processing.New(st.Pool()), check)
		services.Retirement = list
	}
	exports := export.New(st, cfg)
	services.Export, deps.Export = exports, exports
	storages := storageops.New(st, cfg)
	services.Storages, deps.Storages = storages, storages
	services.Moves = moves.New(st, cfg)
	schema := graph.MustSchema(graph.NewResolver(st, cfg, services))
	r := chi.NewRouter()
	authn := auth.NewMiddleware(jwt, sv).Handler
	if w.gate {
		gate, err := automation.New(capability.Descriptor(), w.portal, st, cfg.Policy())
		if err != nil {
			t.Fatal(err)
		}
		authn = gate.Authenticate(authn)
	}
	routes(r, authn, cfg.Policy(), schema, stream.NewBroker().Handler, rest.New(deps))
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	in := &instance{url: srv.URL, iss: iss, st: st, cfg: cfg, f: f, check: check, list: list}
	t.Cleanup(func() {
		for _, a := range in.answers {
			for _, s := range []string{tmdbSecret, fanartSecret, omdbSecret, refusedToken, uncheckedToken, goodToken} {
				if strings.Contains(a, s) {
					t.Errorf("an answer carries a secret: %s", a)
				}
			}
		}
	})
	return in
}

type gqlAnswer struct {
	Data   json.RawMessage `json:"data"`
	Errors []struct {
		Message    string         `json:"message"`
		Extensions map[string]any `json:"extensions"`
	} `json:"errors"`
}

func (in *instance) record(body string) {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.answers = append(in.answers, body)
}

// gql posts a document to path with token, and returns the HTTP status and
// the GraphQL answer.
func (in *instance) gql(t *testing.T, path, token, doc string) (int, gqlAnswer) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"query": doc})
	req, err := http.NewRequest(http.MethodPost, in.url+path, strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	in.record(string(raw))
	var a gqlAnswer
	if resp.StatusCode == http.StatusOK {
		if err := json.Unmarshal(raw, &a); err != nil {
			t.Fatalf("%s: %s is not a GraphQL answer", doc, raw)
		}
	}
	return resp.StatusCode, a
}

// fingerprint is everything the operations could change in the database.
func fingerprint(t *testing.T, st *store.Store) string {
	t.Helper()
	var b strings.Builder
	for _, table := range []string{"com_nalet_katalog_items", "com_nalet_katalog_itemgenres", "com_nalet_katalog_itemtags",
		"com_nalet_katalog_genres", "com_nalet_katalog_settings", "com_nalet_katalog_scanjobs",
		"com_nalet_katalog_itemprocessingsteps", "com_nalet_katalog_itemtracklanguages", "com_nalet_katalog_itemextras",
		"com_nalet_katalog_libraries", "com_nalet_katalog_libraryfolders", "com_nalet_katalog_exporttickets"} {
		var rows string
		if err := st.Pool().QueryRow(context.Background(),
			`SELECT coalesce(string_agg(x::text, '|' ORDER BY x::text), '') FROM `+table+` x`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		b.WriteString(table + ":" + rows + "\n")
	}
	return b.String()
}

// operations calls every root field of the schema, each with what its fakes
// record for an admin (none for a field that calls no integration).
var operations = []struct{ doc, calls string }{
	{`{ item(id: "m1") { id title processingSteps { step status failures lastError nextRetryAt dispatchedAt updatedAt }
		tracks { kind ordinal sourceLanguage languageOverride effectiveLanguage }
		extras(removed: true) { id kind title state playable sourcePath removedAt }
		library { recorded hold dir versions { id state } sources { id state } events { id kind } } } }`, ""},
	{`{ items(limit: 5) { id } }`, ""},
	{`{ titles(first: 5) { total nextCursor rows { id match } } }`, ""},
	{`{ episodeGaps(first: 5) { total unknownSeries nextCursor rows { series { id } airDate } } }`, ""},
	{`{ movies { id } }`, ""},
	{`{ series { id } }`, ""},
	{`{ episodes { id } }`, ""},
	{`{ albums { id } }`, ""},
	{`{ searchItems(q: "Film") { total items { id } } }`, ""},
	{`{ catalogStats { movies series episodes people } }`, ""},
	{`{ scanJob(id: "none") { id } }`, ""},
	{`{ scanJobs { id } }`, ""},
	{`{ activity { id } }`, ""},
	{`{ settings { key valueText isSecret isSet updatedAt } }`, ""},
	{`{ setting(id: "set-gone") { key } }`, ""},
	{`{ extra(id: "extra-gone") { id } }`, ""},
	{`{ genres { name } }`, ""},
	{`{ people { id } }`, ""},
	{`{ person(id: "p1") { id name } }`, ""},
	{`{ enrichStatus { tmdbEnabled } }`, ""},
	{`{ enrichmentStatusCodes { code } }`, ""},
	{`{ deletedItems { id } }`, ""},
	{`{ referenceSync { kind } }`, ""},
	{`{ processingOverview(step: "transcode") { failedTotal steps { step failed } failed { itemId } retry { available }
		reencodeQueue { queued sent done failed idle oldest { itemId state enqueuedAt } newest { itemId } } } }`, "processing overview"},
	{`{ retryPolicy { available automatic maxAttempts reason } }`, "retry policy"},
	{`{ pipelineRules { transcoder { worker version reportedAt rules { key label value } } packager { worker } } }`, "pipeline rules"},
	{`{ libraryCompliance(kind: MOVIE, rules: [OVER_BITRATE_CAP], search: "Film", first: 10) { rules { transcoder { worker } }
		notEvaluated evaluatedAt evaluating pending total nextCursor summary { rule titles } rows { itemId findings { rule } }
		matching { titles originalBytes packageBytes estimatedBytes } queueable { titles originalBytes packageBytes estimatedBytes }
		queue { queued processing processed failed } } }`,
		`compliance report movie OVER_BITRATE_CAP "Film" PACKAGE_SIZE true 10 ""`},

	{`mutation { triggerScan(source: "nfs") { id status } }`, "scan nfs"},
	{`mutation { enrichOne(id: "m1") { status } }`, "enrich m1"},
	{`mutation { identify(id: "m1", title: "A Film", tmdbId: 1) { status } }`, "identify m1"},
	{`{ matchCandidates(id: "m1", title: "A Film", year: 2020) { tmdbId title originalTitle year minutes description posterUrl
		inLibrary { id } } }`, "match candidates m1"},
	{`mutation { describeByHand(id: "m1", on: true) { id match } }`, "describe m1 by hand true, seen nothing, file wrong false"},
	{`mutation { describeByHand(id: "m1", on: true, seen: "s") { id match } }`, "describe m1 by hand true, seen s, file wrong false"},
	{`mutation { enrichPending(limit: 1) { queued } }`, "enrich pending"},
	{`mutation { refreshPeople(all: false) { titlesRead } }`, "refresh people"},
	{`mutation { backfillRatings(all: false) { titlesRead countries } }`, "backfill ratings"},
	{`mutation { setMinAgeOverride(id: "m1", minAge: 12) { id ageRating { effectiveMinAge } } }`, ""},
	{`mutation { setTrackLanguage(itemId: "m1", kind: "audio", ordinal: 0, language: "zxx") { id tracks { effectiveLanguage } } }`, ""},
	{`mutation { backfillEpisodeBackdrops { artwork } }`, "backfill backdrops"},
	{`mutation { backfillSourceProbes { assets filled unknown } }`, ""},
	{`mutation { backfillSourceSizes }`, ""},
	{`mutation { backfillSourceTracks { titles recorded audioTracks subtitleTracks failed errors } }`, ""},
	{`mutation { retryNotFound { reset } }`, "retry not found"},
	{`mutation { retryStep(itemId: "m1", step: "transcode") { retried message } }`, "retry m1 transcode"},
	{`mutation { retryFailed(step: "package") { retried message } }`, "retry the failed package"},
	{`mutation { reencodeItem(id: "m1") { itemId titles reencoded busy notSent message } }`, "reencode m1"},
	{`mutation { clearReencodeQueue(states: ["done", "failed"]) }`, "clear the re-encode queue done,failed"},
	{`mutation { queueRework(items: ["m1"]) { queued alreadyQueued skipped skippedTitles { itemId title reason } message
		queuedText alreadyText notQueuedText } }`, "rework m1; say 1 queued, 0 already, 0 skipped, matching false"},
	{`mutation { queueReworkMatching(kind: EPISODE, rules: [NO_SURROUND], expected: 1, fingerprint: "` + graph.Fingerprint([]string{"m1"}) +
		`") { queued alreadyQueued skipped message } }`,
		`compliance matching episode NO_SURROUND ""; rework m1; say 1 queued, 1 already, 0 skipped, matching true`},
	{`mutation { refreshCompliance(kind: MOVIE) }`, "refresh compliance movie"},
	{`mutation { retireOriginals(items: ["m1", "m2"]) { id state dryRun fromRun requestedBy startedAt total pending } }`,
		"retire the originals of m1,m2, dry run true"},
	{`mutation { retireOriginals(fromRun: "r0", dryRun: false) { id state dryRun fromRun } }`,
		"retire the originals of the dry run r0, dry run false"},
	{`mutation { stopRetireRun { id state error finishedAt retired pending } }`, "stop the retire run"},
	{`{ retireRun { id state dryRun finishedAt wouldRetire bytes items(first: 50, result: WOULD_RETIRE) { position itemId
		sourceId versionId result reason at } } }`, `the retire run; the titles of retire run r1: 50 after 0, "would-retire"`},
	{`{ libraryStorage { packagesBytes originalsBytes extrasBytes titles unsized
		largest(limit: 10, offset: 0) { id title type year packageBytes originalBytes totalBytes unsized } } }`, ""},
	{`{ pictureAreas { titles letterboxed toMeasure backfill window idle } }`, ""},
	{`{ chapterReads { missing missingPackaged read fromRecord none unconfirmed unreadable accepted failed held replaced
		backfill window maxRecordsPerHour idle } }`, ""},
	{`{ captionReads { originals read withCaptions toRead packaged packagesRead packagesWithCaptions failed inFlight
		handedOutLastHour lastReadAt backfill window maxInFlight maxPerHour lease idle problems extrasGated
		awaitingRecord awaitingScan scanned scansInconclusive scansFailed scanProblems { state reason originals }
		scanning scansLastDay scan maxScansPerDay scannerSeenAt scanIdle } }`, ""},
	{`mutation { retryCaptionScans }`, ""},
	{`mutation { acceptChapterReads(items: ["m1"]) { accepted refused } }`, ""},
	{`mutation { acceptChapterReads(items: ["m1"], take: RECORD) { accepted refused } }`, ""},
	{`mutation { revertChapterReplacement(items: ["m1"]) { accepted refused } }`, ""},
	{`mutation { replaceSource(itemId: "m1", path: "/media/a-film-1080p.mkv", deleteOldFile: true) { itemId oldPath path
		replaced oldFileDeleted oldSidecars reencode { reencoded busy notSent message } message } }`,
		"replace the file of m1 with /media/a-film-1080p.mkv, delete true, reencode true"},
	{`{ replaceSourceDone(itemId: "m1", key: "tg_1") { itemId path replaced repeated fileState message } }`,
		"what the replace of m1 asked with tg_1 did"},
	{`mutation { packageItem(id: "m1") { status } }`, "package m1"},
	{`mutation { validateItem(id: "m1") { code } }`, "validate m1"},
	{`mutation { createItem(input: {type: "movie", title: "Made Here"}) { id } }`, ""},
	{`mutation { updateItem(id: "m1", input: {tagline: "Edited"}) { id tagline } }`, ""},
	{`mutation { updateItemFields(id: "m1", set: {tagline: "Edited"}) { id tagline } }`, ""},
	{`mutation { deleteItem(id: "m1", deleteFiles: true, deletePackages: true) { deleted } }`, "remove m1, files true, packages true"},
	{`mutation { deleteItem(id: "m1", seen: "s", fileWrong: true) { deleted } }`,
		"remove m1 with any episodes, files false, packages false, seen s, file wrong true"},
	{`mutation { identify(id: "m1", tmdbId: 7, seen: "s", fileWrong: true) { status } }`, "identify m1, seen s, file wrong true"},
	{`mutation { answerMatch(id: "m1", seen: "s", answer: RIGHT) { revision answer { answer at } } }`, ""},
	{`mutation { setItemGenres(id: "m1", genres: ["Drama"]) { id } }`, ""},
	{`mutation { setItemTags(id: "m1", tags: ["cc"]) { id } }`, ""},
	{`mutation { createSetting(key: "scanner.depth", valueText: "3") { id } }`, ""},
	{`mutation { updateSetting(id: "set-langs", valueText: "en") { id valueText } }`, ""},
	{`mutation { deleteSetting(id: "set-gone") }`, ""},
	{`mutation { setSecretSetting(key: "omdb.api_key", value: "` + omdbSecret + `") { key valueText isSet check { status } } }`, "check omdb.api_key"},
	{`mutation { clearSecretSetting(key: "fanart.api_key") }`, ""},
	{`mutation { addExtra(itemId: "m1", path: "/extras/a-film/trailer.mov", kind: "trailer") { created extra { id state } } }`,
		"add extra m1 /extras/a-film/trailer.mov"},
	{`mutation { removeExtra(id: "x1", reason: "a duplicate") { id removedAt } }`, "remove extra x1"},
	{`mutation { packageExtra(id: "x1") { queued busy notSent message extras { id state } } }`, "package extra x1"},
	{`mutation { packageExtras(itemId: "m1") { queued message extras { id } } }`, "package extras m1"},
	{`mutation { holdOriginal(id: "m1", hold: true) { hold versions { id } } }`, ""},
	{`{ removalPreview(id: "m1") { items files packages onlyCopies refused } }`, "preview the removal of m1"},
	{`{ leftovers(titleId: "gone") { total unread rows { titleId state } } }`, "list the leftovers of gone"},
	{`mutation { removeLeftovers(titleId: "gone") { removed bytes kept { path state } } }`, "remove the leftovers of gone"},
	{`{ supersededOriginals(held: true, first: 10) { itemId title source { id hold holdLosses decision } } }`, ""},
	{`mutation { decideSupersededOriginal(sourceId: "s-held", decision: KEEP) { itemId source { decision } } }`, ""},
	{`{ libraries { id name folders { name titles } } }`, ""},
	{`{ library(id: "movies") { id kind isFirst titles } }`, ""},
	{`{ libraryCount }`, ""},
	{`{ defaultFolder }`, ""},
	{`{ titlesFingerprint(itemIds: ["m1"]) }`, ""},
	{`mutation { createLibrary(name: "Kids", kind: SHOWS) { id } }`, ""},
	{`mutation { updateLibrary(id: "movies", scanMode: MANUAL) { id scanMode } }`, ""},
	{`mutation { moveTitles(itemIds: ["m1"], library: "movies") }`, ""},
	{`mutation { deleteLibrary(id: "spare") }`, ""},
	{`{ folderChoices(volume: "archive", forLibrary: "movies") { folders { name path canAdd code reason } more above { name } } }`, ""},
	{`mutation { addLibraryFolder(library: "movies", volume: "archive", path: "/films") { id folders { name } } }`, "scan library movies"},
	{`mutation { removeLibraryFolder(library: "movies", folder: "added") { id folders { name } } }`, ""},
	{`mutation { scanLibrary(id: "movies") { id status } }`, "scan library movies"},
	{`mutation { scanLibraries(ids: ["movies"]) { id status } }`, "scan library movies"},
	{`{ scans(library: "movies") { total rows { id } } }`, ""},
	{`{ scanFiles(scan: "scan-1", show: ADDED) { total rows { path } } }`, ""},
	{`{ collections { total rows { id name } } }`, ""},
	{`{ collection(id: "kept") { name items { id } } }`, ""},
	{`mutation { createCollection(name: "Made Here") { id } }`, ""},
	{`mutation { updateCollection(id: "kept", description: "Words") { id } }`, ""},
	{`mutation { addToCollection(id: "kept", itemIds: ["m1"]) { id added } }`, ""},
	{`mutation { removeFromCollection(id: "kept", itemId: "m1") { id } }`, ""},
	{`mutation { moveInCollection(id: "kept", itemId: "m1", position: 1) { id } }`, ""},
	{`mutation { releaseCollection(id: "kept") { id madeBy } }`, ""},
	{`mutation { deleteCollection(id: "kept") }`, ""},
	{`{ exportOptions(itemId: "m1") { itemId name package { available code } original { available } lacks } }`, ""},
	{`mutation { requestExport(itemId: "m1", source: ORIGINAL) { url expiresAt } }`, ""},
	{`{ storages { name titles sizeBytes freeBytes } }`, ""},
	{`{ storage(name: "media") { name titles } }`, ""},
	{`mutation { addStorage(volume: "archive") { name } }`, ""},
	{`mutation { updateStorage(name: "archive", newTitles: true) { name } }`, ""},
	{`mutation { removeStorage(name: "archive") }`, ""},
	{`mutation { takePlace(kind: MOVIE, use: NEW, bytes: 100) { storage folder waits } }`, ""},
	{`{ movePlan(itemId: "m1", storage: "media") { title from to sizeBytes episodes } }`, ""},
	{`{ storageMoves(itemId: "m1", state: WAITING) { total nextCursor rows { id title from to state reason since } } }`, ""},
	{`mutation { moveTitle(itemId: "m1", storage: "media") { id state } }`, ""},
	{`mutation { endMove(itemId: "m1") }`, ""},
	{`{ matchChecks(first: 1) { total nextCursor rows { item { id } matchCheck { revision nameDiffers } } } }`, ""},
}

// answered is the code an operation that is done for its caller comes to here,
// where the instance has nothing of the kind.
var answered = map[string]string{
	"addStorage":    storage.RefusedLayoutLegacy,
	"updateStorage": storage.RefusedNotFound,
	"removeStorage": storage.RefusedNotFound,
	"movePlan":      storage.RefusedNotFound,
	"moveTitle":     storage.RefusedNotFound,
	"endMove":       storage.RefusedNotFound,
	"answerMatch":   "MATCH_CHANGED",
}

// handsOver reports whether an operation is an addon's too, which hands files
// over.
func handsOver(doc string) bool {
	return strings.Contains(doc, "replaceSource") || strings.Contains(doc, "takePlace")
}

// theServices reports whether an operation is the service account's too.
func theServices(doc string) bool {
	return strings.Contains(doc, "triggerScan") || strings.Contains(doc, "replaceSourceDone") || strings.Contains(doc, "takePlace")
}

// keptCollection is the collection "kept" of a series of films, with m1 in it.
const keptCollection = `WITH c AS (INSERT INTO com_nalet_katalog_collections (id, name, filmseries)
		VALUES ('kept', 'Kept', '1') ON CONFLICT (id) DO NOTHING)
	INSERT INTO com_nalet_katalog_collectionitems (collection_id, item_id, position) VALUES ('kept', 'm1', 1)
	ON CONFLICT DO NOTHING`

// anew makes again, before each caller of an operation, what it makes or
// deletes only once.
var anew = map[string]string{
	"createLibrary": `DELETE FROM com_nalet_katalog_libraries WHERE id = 'kids'`,
	"deleteLibrary": `INSERT INTO com_nalet_katalog_libraries (id, name, kind) VALUES ('spare', 'Spare', 'shows')
		ON CONFLICT (id) DO UPDATE SET deletedat = NULL`,
	"addLibraryFolder": `DELETE FROM com_nalet_katalog_libraryfolders WHERE volume = 'archive'`,
	"removeLibraryFolder": `WITH others AS (DELETE FROM com_nalet_katalog_libraryfolders WHERE volume = 'archive' AND id <> 'added')
		INSERT INTO com_nalet_katalog_libraryfolders (id, library_id, volume, path) VALUES ('added', 'movies', 'archive', '/other')`,
	"createCollection":     `DELETE FROM com_nalet_katalog_collections WHERE name = 'Made Here'`,
	"updateCollection":     keptCollection,
	"addToCollection":      keptCollection,
	"removeFromCollection": keptCollection,
	"moveInCollection":     keptCollection,
	"releaseCollection":    keptCollection,
	"deleteCollection":     keptCollection,
}

var rootField = regexp.MustCompile(`^(?:mutation )?\{ (\w+)`)

// operations calls every root field of the schema, as introspection lists
// them.
func TestOperationsCallEveryRootField(t *testing.T) {
	in := newInstance(t)
	_, a := in.gql(t, "/api/manage/query", in.iss.Viewer(t),
		`{ __schema { queryType { fields { name } } mutationType { fields { name } } } }`)
	var s struct {
		Schema struct {
			QueryType, MutationType struct{ Fields []struct{ Name string } }
		} `json:"__schema"`
	}
	if err := json.Unmarshal(a.Data, &s); err != nil || len(a.Errors) > 0 {
		t.Fatalf("introspection as a viewer: %s %v", a.Data, a.Errors)
	}
	var fields, called []string
	for _, f := range append(s.Schema.QueryType.Fields, s.Schema.MutationType.Fields...) {
		fields = append(fields, f.Name)
	}
	for _, op := range operations {
		called = append(called, rootField.FindStringSubmatch(op.doc)[1])
	}
	sort.Strings(fields)
	sort.Strings(called)
	called = slices.Compact(called) // a field the operations call more than one way
	if !slices.Equal(fields, called) {
		t.Errorf("the root fields:\n %v\nthe operations call:\n %v", fields, called)
	}
}

// Every operation, through the service as main wires it and with the bearer
// tokens of a realm: refused with FORBIDDEN to a viewer, another
// confidential client, an addon (on all but replaceSource and
// replaceSourceDone, which an addon carries out for an admin who asked it)
// and (on all but triggerScan and replaceSourceDone) the service account —
// replaceSource's here deletes the old file, an admin's or an addon's —
// before anything is read or changed; done for an admin, also one signed in
// with the CLI, whose token names no audience, for an addon its
// replaceSource and replaceSourceDone, and for the service account the
// latter; and no answer carries a secret.
func TestEveryOperationIsForWhomItIsFor(t *testing.T) {
	in := newInstance(t)
	iss := in.iss
	storetest.Exec(t, in.st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, sizebytes, state, supersededby, supersededat)
		VALUES ('s-held', 'm1', 'A Film (1999).mkv', 100, 'superseded', 's-new', now())`)
	refused := []struct{ name, token string }{
		{"a viewer", iss.Viewer(t)},
		{"another confidential client", iss.Service(t, "zaentrum-other")},
		{"an addon", iss.Addon(t)},
	}
	service := iss.Service(t, "zaentrum-manager")
	addon := struct{ name, token string }{"an addon", iss.Addon(t)}
	allowed := []struct{ name, token string }{{"an admin", iss.Admin(t)}, {"an admin through the CLI", iss.CLIAdmin(t)}}

	// m1's original is there, so that a link to it is made for an admin
	original := filepath.Join(t.TempDir(), "a-film.mkv")
	if err := os.WriteFile(original, []byte("a film"), 0o644); err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, in.st, `UPDATE com_nalet_katalog_playbackassets SET path = $1 WHERE id = 'src-m1'`, original)

	before := fingerprint(t, in.st)
	for _, op := range operations {
		var callers []struct{ name, token string }
		for _, c := range refused {
			if c.name != addon.name || !handsOver(op.doc) {
				callers = append(callers, c)
			}
		}
		if !theServices(op.doc) {
			callers = append(callers, struct{ name, token string }{"the service account", service})
		}
		for _, c := range callers {
			code, a := in.gql(t, "/api/manage/query", c.token, op.doc)
			field := rootField.FindStringSubmatch(op.doc)[1]
			// a nullable field is null, a non-null one nulls the data
			nothing := string(a.Data) == "null" || string(a.Data) == `{"`+field+`":null}`
			if code != http.StatusOK || len(a.Errors) != 1 || a.Errors[0].Extensions["code"] != "FORBIDDEN" ||
				!strings.HasPrefix(a.Errors[0].Message, "forbidden: "+field+" ") ||
				!strings.Contains(a.Errors[0].Message, " requires the zaentrum-admin ") || !nothing {
				t.Errorf("%s: %s: %d %s %v, want it refused with FORBIDDEN", c.name, op.doc, code, a.Data, a.Errors)
			}
		}
	}
	if calls := in.f.take(); len(calls) > 0 {
		t.Errorf("refused callers reached the integrations: %q", calls)
	}
	if after := fingerprint(t, in.st); after != before {
		t.Errorf("refused callers changed the database:\nbefore %s\nafter  %s", before, after)
	}

	for _, op := range operations {
		callers := slices.Clone(allowed)
		if handsOver(op.doc) {
			callers = append(callers, addon)
		}
		if theServices(op.doc) {
			callers = append(callers, struct{ name, token string }{"the service account", service})
		}
		for _, c := range callers {
			if sql := anew[rootField.FindStringSubmatch(op.doc)[1]]; sql != "" {
				storetest.Exec(t, in.st, sql)
			}
			code, a := in.gql(t, "/api/manage/query", c.token, op.doc)
			if why := answered[rootField.FindStringSubmatch(op.doc)[1]]; why != "" {
				if len(a.Errors) != 1 || a.Errors[0].Extensions["code"] != why {
					t.Errorf("%s: %s: %d %s %v, want %s", c.name, op.doc, code, a.Data, a.Errors, why)
				}
			} else if code != http.StatusOK || len(a.Errors) > 0 || len(a.Data) == 0 || string(a.Data) == "null" {
				t.Errorf("%s: %s: %d %s %v, want it done", c.name, op.doc, code, a.Data, a.Errors)
			}
			if calls := strings.Join(in.f.take(), "; "); calls != op.calls {
				t.Errorf("%s: %s called %q, want %q", c.name, op.doc, calls, op.calls)
			}
		}
	}
	if n := storetest.Count(t, in.st, `SELECT count(*) FROM com_nalet_katalog_settings WHERE key = 'omdb.api_key' AND valuetext = $1`, omdbSecret); n != 1 {
		t.Errorf("the admins' setSecretSetting stored %d omdb keys, want it set", n)
	}
	if n := storetest.Count(t, in.st, `SELECT count(*) FROM com_nalet_katalog_settings WHERE key = 'fanart.api_key'`); n != 0 {
		t.Errorf("the admins' clearSecretSetting left %d fanart keys", n)
	}
}

// GraphQL answers at all four of its mount points, the same for each: a
// viewer is refused the settings, an admin is not; anyone may ask
// __typename (zae doctor does, to see the console's API is up). Without a
// token nothing answers but 401.
func TestGraphQLAtEveryMountPoint(t *testing.T) {
	in := newInstance(t)
	viewer, admin := in.iss.Viewer(t), in.iss.Admin(t)
	for _, path := range []string{"/query", "/graphql", "/api/manage/query", "/api/manage/graphql"} {
		if _, a := in.gql(t, path, viewer, `{ settings { key } }`); len(a.Errors) != 1 || a.Errors[0].Extensions["code"] != "FORBIDDEN" {
			t.Errorf("%s: a viewer's settings: %s %v", path, a.Data, a.Errors)
		}
		if _, a := in.gql(t, path, admin, `{ settings { key } }`); len(a.Errors) > 0 {
			t.Errorf("%s: an admin's settings: %v", path, a.Errors)
		}
		if _, a := in.gql(t, path, viewer, `{ __typename }`); string(a.Data) != `{"__typename":"Query"}` {
			t.Errorf("%s: a viewer's __typename: %s %v", path, a.Data, a.Errors)
		}
		if code, _ := in.gql(t, path, "", `{ __typename }`); code != http.StatusUnauthorized {
			t.Errorf("%s without a token: %d, want 401", path, code)
		}
	}
}

// The console's live stream, what the pipeline does to which title, is an
// admin's: refused to a viewer and the service account, and to no token.
func TestTheLiveStreamIsAnAdmins(t *testing.T) {
	in := newInstance(t)
	for _, tc := range []struct {
		name, token string
		code        int
	}{
		{"a viewer", in.iss.Viewer(t), http.StatusForbidden},
		{"the service account", in.iss.Service(t, "zaentrum-manager"), http.StatusForbidden},
		{"no token", "", http.StatusUnauthorized},
		{"an admin", in.iss.Admin(t), http.StatusOK},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, in.url+"/api/manage/stream", nil)
		if tc.token != "" {
			req.Header.Set("Authorization", "Bearer "+tc.token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			cancel()
			t.Fatalf("%s: %v", tc.name, err)
		}
		ct := resp.Header.Get("Content-Type")
		resp.Body.Close()
		cancel()
		if resp.StatusCode != tc.code || tc.code == http.StatusOK && !strings.HasPrefix(ct, "text/event-stream") {
			t.Errorf("%s: %d %s, want %d", tc.name, resp.StatusCode, ct, tc.code)
		}
	}
}
