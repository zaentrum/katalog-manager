package chapters

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/storage/storagetest"
)

// Of the titles of a storage that is away none is handed out, none counts as
// failed, and a claim of one ends for no silence; the other storage's go on.
func TestL_C23_NoChaptersAreReadOnAnAwayStorage(t *testing.T) {
	ctx := context.Background()
	for _, way := range storagetest.Ways {
		t.Run(way.Name, func(t *testing.T) {
			l := newLib(t)
			for n := range 3 {
				l.title(uid('a', n+1), uid('b', n+1), opts{chapters: true})
			}
			cfg := l.cfg()
			two := storagetest.New(t, l.st, &cfg, t.TempDir()+"/fast")
			for n := range 2 {
				two.KeepOnFast(t, l.st, uid('a', n+1), filepath.Join(l.root, "incoming", uid('a', n+1)))
			}
			now := night
			s := New(l.st, cfg).WithClock(func() time.Time { return now })
			setting(t, l.st, SettingBackfill, "on")
			setting(t, l.st, SettingInflight, "3")
			claim := func(what, want string) Job {
				t.Helper()
				c, err := s.Claim(ctx, "analyzer-0", 1)
				if err != nil {
					t.Fatal(err)
				}
				if want == "" && len(c.Items) == 0 {
					return Job{}
				}
				if len(c.Items) != 1 || c.Items[0].ID != want {
					t.Fatalf("%s: handed out %+v (%s), want %q", what, c.Items, c.Idle, want)
				}
				return c.Items[0]
			}
			first := claim("both there", uid('a', 1))
			back := way.Take(t, two, two.Fast)
			third := claim("away", uid('a', 3))
			claim("away, and no other", "")
			if r, err := s.Record(ctx, third.ID, header(third.Path, three(), 3)); err != nil || r.State != StateRead {
				t.Errorf("a read of the other storage: %+v, %v", r, err)
			}
			r, err := s.Record(ctx, first.ID, Report{Read: failed(first.Path, "it can't be read", false).Read, Token: first.Token})
			if err != nil || r.Failures != 0 || r.State == StateUnreadable {
				t.Errorf("a failure while the storage is away: %+v, %v", r, err)
			}
			if r, err = ReadOf(ctx, l.st.Pool(), uid('a', 2)); err != nil || r != nil && (r.Failures != 0 || r.Transients != 0) {
				t.Errorf("the title never handed out: %+v, %v", r, err)
			}
			back()
			claim("back", uid('a', 2))
			now = now.Add(48 * time.Hour)
			claim("back for long", uid('a', 1))
		})
	}
}

// A claim whose lease ended while the storage was away ends as if it had not
// been made: no backoff, no failure.
func TestL_C23_AClaimThatEndsWithItsStorageAwayIsNoFailure(t *testing.T) {
	ctx := context.Background()
	l := newLib(t)
	l.title(uid('a', 1), uid('b', 1), opts{chapters: true})
	cfg := l.cfg()
	two := storagetest.New(t, l.st, &cfg, t.TempDir()+"/fast")
	two.KeepOnFast(t, l.st, uid('a', 1), filepath.Join(l.root, "incoming", uid('a', 1)))
	now := night
	s := New(l.st, cfg).WithClock(func() time.Time { return now })
	setting(t, l.st, SettingBackfill, "on")
	if c, err := s.Claim(ctx, "analyzer-0", 1); err != nil || len(c.Items) != 1 {
		t.Fatalf("%+v, %v", c, err)
	}
	now = now.Add(DefaultLease + time.Second)
	back := two.Stall(two.Fast)
	if _, err := s.Claim(ctx, "analyzer-0", 1); err != nil {
		t.Fatal(err)
	}
	back()
	if r, err := ReadOf(ctx, l.st.Pool(), uid('a', 1)); err != nil || r.Transients != 0 || r.Failures != 0 || r.NextAttemptAt != nil {
		t.Errorf("the claim: %+v, %v", r, err)
	}
}
