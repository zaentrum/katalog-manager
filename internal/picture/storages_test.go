package picture

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/storage/storagetest"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Of the titles of a storage that is away none is handed out, none counts as
// failed, and a claim of one ends for no silence; the other storage's go on.
func TestL_C23_NoPictureIsMeasuredOnAnAwayStorage(t *testing.T) {
	ctx := context.Background()
	for _, way := range storagetest.Ways {
		t.Run(way.Name, func(t *testing.T) {
			st := storetest.Open(t)
			l := lib{t, t.TempDir()}
			for _, m := range []string{"1", "2", "3"} {
				storetest.AddItem(t, st, "m"+m, "movie", "Film "+m, "")
				l.version(st, "m"+m, "v"+m, "complete", "s"+m, false)
			}
			cfg := config.Config{LibraryRoot: l.root, PackagesRoot: filepath.Join(l.root, "packages")}
			two := storagetest.New(t, st, &cfg, t.TempDir()+"/fast")
			for _, m := range []string{"m1", "m2"} {
				two.KeepOnFast(t, st, m, filepath.Join(l.root, "movies", m))
			}
			now := night
			s := New(st, cfg).WithClock(func() time.Time { return now })
			setting(t, st, SettingBackfill, "on")
			setting(t, st, SettingInflight, "3")
			first := claimOne(t, s, "analyzer-0", "m1")
			back := way.Take(t, two, two.Fast)
			third := claimOne(t, s, "analyzer-0", "m3")
			if c, err := s.Claim(ctx, "analyzer-0", 1, "picture/2"); err != nil || len(c.Items) != 0 {
				t.Errorf("handed out while the storage is away: %+v, %v", c.Items, err)
			}
			if a, err := s.Record(ctx, KindItem, "m3", measured(third)); err != nil || a.State != StateMeasured {
				t.Errorf("a title of the other storage: %+v, %v", a, err)
			}
			a, err := s.Record(ctx, KindItem, "m1", Report{Path: first.Path, Method: "picture/2", Error: "it can't be read", Token: first.Token})
			if err != nil || a.Failures != 0 || a.State == StateUnknown {
				t.Errorf("a failure while the storage is away: %+v, %v", a, err)
			}
			back()
			claimOne(t, s, "analyzer-0", "m2")
			now = now.Add(48 * time.Hour)
			if c, err := s.Claim(ctx, "analyzer-0", 3, "picture/2"); err != nil || len(c.Items) != 2 {
				t.Errorf("once it is back for long: %+v (%s), %v; want both", c.Items, c.Idle, err)
			}
			// m2's lease ended, and its storage was away lately: that is no failure.
			if a, err := Of(ctx, st.Pool(), KindItem, "m2"); err != nil || a.Failures != 0 {
				t.Errorf("a claim whose storage was away: %+v, %v", a, err)
			}
		})
	}
}
