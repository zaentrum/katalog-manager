package graph

import (
	"context"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// deletedItems answers from the log: newest first, since inclusive, times in UTC.
func TestDeletedItemsQuery(t *testing.T) {
	st := storetest.Open(t)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_deleteditems (id, type, title, deletedat, deletedby, reason) VALUES
		('a', 'movie', 'Oldest', '2026-09-30 22:30:00', 'subject-1', NULL),
		('b', 'episode', 'Middle', '2026-10-01 08:00:00', 'katalog-manager/scanner', NULL),
		('c', 'series', 'Newest', '2026-10-02 12:00:00.250', 'subject-2', 'a duplicate')`)
	schema := MustSchema(NewResolver(st, testConfig, Services{}))

	resp := schema.Exec(as(admin), `{
		deletedItems(since: "2026-10-01T10:00:00+02:00") { id type title deletedAt deletedBy reason }
	}`, "", nil)
	if len(resp.Errors) > 0 {
		t.Fatal(resp.Errors)
	}
	want := `{"deletedItems":[` +
		`{"id":"c","type":"series","title":"Newest","deletedAt":"2026-10-02T12:00:00.25Z","deletedBy":"subject-2","reason":"a duplicate"},` +
		`{"id":"b","type":"episode","title":"Middle","deletedAt":"2026-10-01T08:00:00Z","deletedBy":"katalog-manager/scanner","reason":null}]}`
	if got := string(resp.Data); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

// fakeRemover records the call the deleteItem mutation makes.
type fakeRemover struct {
	id                          string
	deleteFiles, deletePackages bool
	reason                      string
	expected                    *int32
}

func (f *fakeRemover) RemoveExpecting(ctx context.Context, id string, deleteFiles, deletePackages bool, reason string, episodes int32) (RemoveResult, error) {
	f.expected = &episodes
	return f.RemoveItem(ctx, id, deleteFiles, deletePackages, reason)
}

func (f *fakeRemover) RemoveAsked(ctx context.Context, id string, deleteFiles, deletePackages bool, reason string, episodes *int32, _ store.MatchAsk) (RemoveResult, error) {
	f.expected = episodes
	return f.RemoveItem(ctx, id, deleteFiles, deletePackages, reason)
}

func (f *fakeRemover) RemoveItem(_ context.Context, id string, deleteFiles, deletePackages bool, reason string) (RemoveResult, error) {
	f.id, f.deleteFiles, f.deletePackages, f.reason = id, deleteFiles, deletePackages, reason
	return RemoveResult{Deleted: true, ItemsRemoved: 1, OnlyCopies: []string{"A Film (1991)"}}, nil
}

func (f *fakeRemover) PreviewRemoval(_ context.Context, id string) (RemovalPreview, error) {
	f.id = id
	why := "nothing was removed: its package is running"
	return RemovalPreview{Items: 6, Seasons: 1, Episodes: 4, Files: 2, Packages: 5, OnlyCopies: []string{"A Show · S01E02"},
		Unlinked: []string{"A Show · S02E01"}, Kept: []string{"it stays"}, Refused: &why}, nil
}

// The console asks before a removal what it would take, and a removal says
// which titles' only copy went.
func TestTheRemovalPreviewAndTheOnlyCopies(t *testing.T) {
	rm := &fakeRemover{}
	schema := MustSchema(NewResolver(nil, testConfig, Services{Remover: rm}))
	for _, c := range []struct{ query, want string }{
		{`{ removalPreview(id: "x") { items seasons episodes files packages onlyCopies unlinked kept refused } }`,
			`{"removalPreview":{"items":6,"seasons":1,"episodes":4,"files":2,"packages":5,"onlyCopies":["A Show · S01E02"],` +
				`"unlinked":["A Show · S02E01"],"kept":["it stays"],"refused":"nothing was removed: its package is running"}}`},
		{`mutation { deleteItem(id: "x") { onlyCopies } }`, `{"deleteItem":{"onlyCopies":["A Film (1991)"]}}`},
	} {
		resp := schema.Exec(as(admin), c.query, "", nil)
		if len(resp.Errors) > 0 || string(resp.Data) != c.want || rm.id != "x" {
			t.Errorf("%s: %s, %v; want %s", c.query, resp.Data, resp.Errors, c.want)
		}
	}
}

// The reason an operator gives travels to the remover, which keeps it in the
// deletion log; without one, the remover gets none.
func TestDeleteItemPassesTheReason(t *testing.T) {
	for _, tc := range []struct{ query, reason string }{
		{`mutation { deleteItem(id: "x", reason: "a duplicate") { deleted } }`, "a duplicate"},
		{`mutation { deleteItem(id: "x") { deleted } }`, ""},
	} {
		rm := &fakeRemover{}
		schema := MustSchema(NewResolver(nil, testConfig, Services{Remover: rm}))
		resp := schema.Exec(as(admin), tc.query, "", nil)
		if len(resp.Errors) > 0 {
			t.Fatalf("%s: %v", tc.query, resp.Errors)
		}
		if rm.id != "x" || rm.reason != tc.reason {
			t.Errorf("%s: remover got %+v, want id x and reason %q", tc.query, *rm, tc.reason)
		}
	}
}

// The number of episodes the caller was told travels to the remover, 0 as
// any other; without one, none is expected.
func TestDeleteItemPassesTheEpisodesExpected(t *testing.T) {
	for args, want := range map[string]int32{`, expectedEpisodes: 4`: 4, `, expectedEpisodes: 0`: 0, ``: -1, `, expectedEpisodes: null`: -1} {
		rm := &fakeRemover{}
		schema := MustSchema(NewResolver(nil, testConfig, Services{Remover: rm}))
		q := `mutation { deleteItem(id: "x", deletePackages: true, reason: "r"` + args + `) { deleted } }`
		if resp := schema.Exec(as(admin), q, "", nil); len(resp.Errors) > 0 {
			t.Fatalf("%s: %v", q, resp.Errors)
		}
		got := int32(-1)
		if rm.expected != nil {
			got = *rm.expected
		}
		if got != want || rm.id != "x" || rm.deleteFiles || !rm.deletePackages || rm.reason != "r" {
			t.Errorf("%s: the remover got %+v, %d episodes expected; want %d", q, *rm, got, want)
		}
	}
}

// Nothing leaves the disk unless the delete asks for it: a flag omitted is
// false, for the source media and the packages alike, and each flag asked
// for travels to the remover as it was given, as the console sends both.
func TestADeleteKeepsTheFilesUnlessAsked(t *testing.T) {
	for _, tc := range []struct {
		args            string
		files, packages bool
	}{
		{``, false, false},
		{`, reason: "a duplicate"`, false, false},
		{`, deleteFiles: false, deletePackages: false`, false, false},
		{`, deletePackages: true`, false, true},
		{`, deleteFiles: true`, true, false},
		{`, deleteFiles: true, deletePackages: false`, true, false},
		{`, deleteFiles: false, deletePackages: true`, false, true},
		{`, deleteFiles: true, deletePackages: true`, true, true},
		{`, deleteFiles: null, deletePackages: null`, false, false},
	} {
		rm := &fakeRemover{}
		schema := MustSchema(NewResolver(nil, testConfig, Services{Remover: rm}))
		q := `mutation { deleteItem(id: "x"` + tc.args + `) { deleted } }`
		if resp := schema.Exec(as(admin), q, "", nil); len(resp.Errors) > 0 {
			t.Fatalf("%s: %v", q, resp.Errors)
		}
		if rm.deleteFiles != tc.files || rm.deletePackages != tc.packages {
			t.Errorf("%s: the remover was asked to delete files %v, packages %v; want %v, %v",
				q, rm.deleteFiles, rm.deletePackages, tc.files, tc.packages)
		}
	}
	// as the console asks, with variables
	rm := &fakeRemover{}
	schema := MustSchema(NewResolver(nil, testConfig, Services{Remover: rm}))
	resp := schema.Exec(as(admin), `mutation($id:ID!,$f:Boolean,$p:Boolean){ deleteItem(id:$id, deleteFiles:$f, deletePackages:$p){ deleted } }`,
		"", map[string]any{"id": "x", "f": false, "p": true})
	if len(resp.Errors) > 0 || rm.deleteFiles || !rm.deletePackages {
		t.Errorf("the console's delete of the packages only: %v, files %v, packages %v", resp.Errors, rm.deleteFiles, rm.deletePackages)
	}
}
