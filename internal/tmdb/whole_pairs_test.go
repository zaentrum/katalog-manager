package tmdb

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/details"
	"github.com/zaentrum/katalog-manager/internal/events"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/retry"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// gaveUp notes the statements the database gave up as a deadlock, which the
// service itself tries again and so hides.
type gaveUp struct {
	mu  sync.Mutex
	all []string
}

func (g *gaveUp) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, g, q.SQL)
}

func (g *gaveUp) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryEndData) {
	var said *pgconn.PgError
	if errors.As(q.Err, &said) && said.Code == "40P01" {
		g.mu.Lock()
		defer g.mu.Unlock()
		sql, _ := ctx.Value(g).(string)
		g.all = append(g.all, strings.Join(strings.Fields(sql), " ")+": "+said.Detail)
	}
}

func (g *gaveUp) take() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := g.all
	g.all = nil
	return out
}

// sent is an event bus that takes everything.
type sent struct{}

func (sent) Enabled() bool { return true }

func (sent) Publish(_ context.Context, msgs []events.Message) []error {
	return make([]error, len(msgs))
}

// ended is a look-up's or an identify's end as an error, nil for a match, and for
// a title that is left as it is described by hand.
func ended(status, msg string, err error) error {
	if err == nil && status != statusDone && msg != describedByHand {
		err = errors.New(status + " " + msg)
	}
	return err
}

// writers are the other writers of a movie, each writing on the world other.
func writers(t *testing.T, other *wholeWorld) map[string]func(id string, n int) error {
	t.Helper()
	ctx := context.Background()
	worker := func(method, path, body, typ string) error {
		as := auth.WithPrincipal(ctx, &auth.Principal{Subject: "worker", Client: "a-worker"})
		req := httptest.NewRequest(method, path, strings.NewReader(body)).WithContext(as)
		req.Header.Set("Content-Type", typ)
		rec := httptest.NewRecorder()
		other.routes.ServeHTTP(rec, req)
		if rec.Code >= 400 {
			return fmt.Errorf("%s %s: %d %s", method, path, rec.Code, rec.Body)
		}
		return nil
	}
	other.film(9105, "Oldmark Second", 1993, 90, 4.1, "fr", 910, "6")
	steps := processing.New(other.st.Pool())
	sweeps := retry.New(other.st, steps.Policy(), sent{}, time.Hour)
	mine, err := other.st.CreateCollection(ctx, "By hand", nil, "test")
	if err != nil {
		t.Fatal(err)
	}
	return map[string]func(id string, n int) error{
		"a sweep": func(id string, _ int) error { return ended(other.s.EnrichOne(ctx, id)) },
		"another identify": func(id string, n int) error {
			film := int64(9105)
			return ended(other.s.IdentifyOne(ctx, id, "", &film))
		},
		"what is still due":    func(string, int) error { return other.s.DueMatchesPass(ctx) },
		"the series of films":  func(string, int) error { return other.s.FilmSeriesPass(ctx) },
		"the people's refresh": func(string, int) error { _, err := other.s.RefreshPeople(ctx, true); return err },
		"an analyzer's marks": func(id string, n int) error {
			other.analyzed(t, id, time.Duration(n%3)*time.Millisecond)
			return nil
		},
		"an analyzer's chapters": func(id string, _ int) error {
			return worker(http.MethodPut, "/api/chapters/items/"+id, `{"chapters": [{"title": "Of the file", "startMs": 0, "endMs": 5}]}`, "application/json")
		},
		"the report of a step": func(id string, n int) error {
			return worker(http.MethodPut, "/api/analyze/items/"+id+"/steps/"+[]string{"tidb", "chapter", "silence"}[n%3],
				`{"status": "`+[]string{"in_progress", "done"}[n%2]+`"}`, "application/json")
		},
		"a frame of the file": func(id string, _ int) error {
			return worker(http.MethodPut, "/api/artwork/"+id+"/poster", "\xff\xd8\xff frame poster", "image/jpeg")
		},
		"the retries' sweep": func(string, int) error { _, _, err := sweeps.Sweep(ctx); return err },
		"a person's edit": func(id string, _ int) error {
			tagline := "By hand"
			_, err := other.st.UpdateItem(ctx, id, store.ItemWrite{Tagline: &tagline})
			return err
		},
		"an age by hand": func(id string, n int) error {
			age := int32(n % 18)
			_, err := other.st.SetMinAgeOverride(ctx, id, &age, "test")
			return err
		},
		"a hold": func(id string, n int) error { _, err := other.st.SetHold(ctx, id, n%2 == 0, "test", ""); return err },
		"a scan": func(id string, n int) error {
			_, err := other.st.PutDetails(ctx, id, []store.SidecarFile{{ItemID: id, Role: store.SidecarDetails, Path: "/films/" + id + ".nfo",
				Readable: true, Gave: details.Gave{Description: fmt.Sprintf("Of the file, %d", n)}}}, nil)
			return err
		},
		"the record on disk": func(string, int) error { _, _, err := other.project.Pass(ctx); return err },
		"the retire job": func(string, int) error {
			_, err := library.NewRetirer(other.st.Pool(), other.cfg, steps).Pass(ctx)
			return err
		},
		"a move to another storage": func(id string, _ int) error {
			err := pgx.BeginFunc(ctx, other.st.Pool(), func(tx pgx.Tx) error { return store.HoldTitle(ctx, tx, []string{id}) })
			if store.HeldUp(err) {
				return nil // it waits for nobody, and tries again later
			}
			return err
		},
		"a collection by hand": func(id string, n int) error {
			if n%2 == 0 {
				_, err := other.st.AddToCollection(ctx, mine.ID, []string{id}, "test", nil)
				return err
			}
			_, err := other.st.RemoveFromCollection(ctx, mine.ID, id, "test", nil)
			return err
		},
		"a hand-over": func(id string, _ int) error {
			return pgx.BeginFunc(ctx, other.st.Pool(), func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `SELECT 1 FROM com_nalet_katalog_items WHERE id = $1 FOR NO KEY UPDATE`, id); err != nil {
					return err
				}
				if err := store.DropFileMatch(ctx, tx, id); err != nil {
					return err
				}
				return other.st.DropRating(ctx, tx, id)
			})
		},
		"a delete": func(id string, n int) error {
			if n%4 != 0 {
				return nil
			}
			_, err := other.st.DeleteItem(ctx, id, store.Deletion{By: "test"})
			return err
		},
	}
}

// K.C49: an identify beside each other writer of the title, over and over: none
// waits for the other for good, the title is one film after every round, and
// wholly the last one identified at the end.
func TestKC49AnIdentifyBesideEveryOtherWriter(t *testing.T) {
	ctx := context.Background()
	rounds := times(t, "KATALOG_TEST_ROUNDS", 12)
	base := newWholeWorld(t)
	dead := &gaveUp{}
	w := base.on(t, base.beside(t, dead))
	other := base.on(t, base.beside(t, dead))
	for name, do := range writers(t, other) {
		t.Run(name, func(t *testing.T) {
			id := base.title(t)
			dead.take()
			longest := time.Duration(0)
			for n := range rounds {
				film := []int64{newFilm, oldFilm, bareFilm}[n%3]
				ahead := time.Duration(rand.IntN(6000)-2000) * time.Microsecond
				both := make(chan error, 2)
				began := time.Now()
				go func() {
					time.Sleep(max(0, -ahead))
					status, msg, err := w.s.IdentifyOne(ctx, id, "", &film)
					if err = ended(status, msg, err); err != nil && name == "a delete" {
						err = nil
					}
					both <- err
				}()
				go func() {
					time.Sleep(max(0, ahead))
					both <- do(id, n)
				}()
				for range 2 {
					select {
					case err := <-both:
						if err != nil {
							t.Errorf("round %d: %v", n, err)
						}
					case <-time.After(30 * time.Second):
						t.Fatalf("round %d: one waits for the other for good", n)
					}
				}
				longest = max(longest, time.Since(began))
				if storetest.Count(t, base.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE id = $1`, id) == 0 {
					id = base.title(t)
					continue
				}
				if rows := base.rows(t, id); len(films9(rows)) != 1 {
					t.Fatalf("round %d: it is of %v", n, films9(rows))
				}
				if t.Failed() {
					break
				}
			}
			if gave := dead.take(); len(gave) > 0 {
				t.Errorf("%d deadlocks, the first: %s", len(gave), gave[0])
			}
			base.settle(t)
			w.identify(t, id, newFilm)
			base.projected(t)
			if got := base.one(t, id, "at the end"); got != newFilm {
				t.Errorf("at the end it is %d", got)
			}
			t.Logf("%d rounds, the longest %v", rounds, longest.Round(time.Millisecond))
			storetest.Exec(t, base.st, `DELETE FROM com_nalet_katalog_items WHERE id = $1`, id)
		})
	}
}
