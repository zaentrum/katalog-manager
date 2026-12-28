package compliance

import (
	"context"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/storage/storagetest"
)

// The check looks at no title of a storage that is away: what it found last
// stays, and the title waits. Those of the other storage are checked.
func TestL_C23_TheCheckKeepsWhatItFoundOnAnAwayStorage(t *testing.T) {
	ctx := context.Background()
	for _, way := range storagetest.Ways {
		t.Run(way.Name, func(t *testing.T) {
			_, st, dir := library4(t)
			cfg := config.Config{LibraryRoot: dir}
			two := storagetest.New(t, st, &cfg, t.TempDir()+"/fast")
			s := New(st, cfg)
			lost, within := uuid(4), uuid(2) // one without its tracks, and one within the rules
			two.KeepOnFast(t, st, lost, library.Paths{Root: dir}.MovieDir(lost))
			if n, err := s.Pass(ctx); err != nil || n != 8 {
				t.Fatalf("the first pass checked %d, %v", n, err)
			}
			before := reportOf(t, s, graph.ComplianceFilter{}, 100, "")
			for _, id := range []string{lost, within} {
				s.Touch(ctx, id)
			}
			back := way.Take(t, two, two.Fast)
			n, err := s.Pass(ctx)
			after := reportOf(t, s, graph.ComplianceFilter{}, 100, "")
			back()
			if err != nil || n != 1 {
				t.Errorf("the pass checked %d, %v; want the other storage's title", n, err)
			}
			if rowsOf(after) != rowsOf(before) || after.Pending != 1 {
				t.Errorf("the report, %d pending:\n%s\nwas\n%s", after.Pending, rowsOf(after), rowsOf(before))
			}
			// Packaged again there with its sound: it is seen once the storage is back.
			own := library.PathsOf(cfg).On(two.Set.Named("fast"))
			librarytest.WriteSource(t, library.SourceDir(own.MovieDir(lost), uuid(2004)), map[string]any{"sourceId": uuid(2004),
				"streams": []any{}, "essence": map[string]any{"surround": false, "maxAudioChannels": 2}}, nil)
			if n, err := s.Pass(ctx); err != nil || n != 1 {
				t.Errorf("with the storage back the pass checked %d, %v", n, err)
			}
			if rowsOf(reportOf(t, s, graph.ComplianceFilter{}, 100, "")) == rowsOf(before) {
				t.Error("the title was not checked again")
			}
		})
	}
}
