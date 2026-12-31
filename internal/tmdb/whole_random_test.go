package tmdb

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/details"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// regexpNames are the names the rows of a title are read under, with none.
var regexpNames = regexp.MustCompile(`(?m)^[a-z_]+: $`)

// times is how often a test does what it does at random: n, or as often as the
// environment says.
func times(t testing.TB, name string, n int) int {
	if said, err := strconv.Atoi(os.Getenv(name)); err == nil && said > 0 {
		return said
	}
	return n
}

// lotName are the names of the two films of the title k: one of the old films'
// kind, which its file's name finds, and one of the new films'.
func lotName(k int) (home, other string) {
	c := "C" + string(rune('a'+k))
	return "Oldmark" + c, "Newmark" + c
}

func lotFilms(k int) (home, other int64) { return int64(9500 + k), int64(9600 + k) }

// lotTitle is a title of the random sequences, and what the model says of it.
type lotTitle struct {
	k     int
	id    string
	film  int64  // the match it has
	hand  bool   // a person made it
	files int64  // the film its details file names, 0 for none
	words string // the description a person wrote, "" for none
	looks bool   // an analyzer's marks took the place of the looked-up ones
}

// said is what the catalog says of a title a match gives, in one line, and what
// it says where the film is that.
func (w *wholeWorld) said(t testing.TB, id string) string {
	t.Helper()
	one := func(sql string) string {
		return `(SELECT COALESCE(string_agg(x, ',' ORDER BY x), '') FROM (` + sql + `) q(x))`
	}
	return columnOf(t, w.st, `SELECT concat_ws('; ', title, COALESCE(description, '-'), COALESCE(tagline, '-'), COALESCE(originaltitle, '-'),
			COALESCE(year::text, '-'), COALESCE(durationms::text, '-'), COALESCE(certification, '-'), COALESCE(min_age::text, '-'),
			COALESCE(NULLIF(originallanguage, ''), '-'), COALESCE(rating::text, '-'), `+strings.Join([]string{
		one(`SELECT source || ' ' || externalid FROM com_nalet_katalog_itemexternalids WHERE item_id = i.id`),
		one(`SELECT g.name FROM com_nalet_katalog_itemgenres ig JOIN com_nalet_katalog_genres g ON g.id = ig.genre_id WHERE ig.item_id = i.id`),
		one(`SELECT p.name FROM com_nalet_katalog_itempeople ip JOIN com_nalet_katalog_people p ON p.id = ip.person_id WHERE ip.item_id = i.id`),
		one(`SELECT source || ' ' || externalid FROM com_nalet_katalog_itemtrailerlinks WHERE item_id = i.id`),
		one(`SELECT kind || ' ' || convert_from(bytes, 'UTF8') FROM com_nalet_katalog_itemartworkdata WHERE item_id = i.id`),
		one(`SELECT title FROM com_nalet_katalog_itemchapters WHERE item_id = i.id`),
	}, ", ")+`) FROM com_nalet_katalog_items i WHERE i.id = $1`, id)
}

func (w *wholeWorld) wanted(film int64, words string) string {
	of, name := w.lot[film], ""
	if name = of.name; name == "" { // the film that has nothing
		if words == "" {
			words = "-"
		}
		return "Barefilm; " + words + "; -; -; -; -; -; -; und; -; tmdb 9303; ; ; ; backdrop frame backdrop,poster frame poster; "
	}
	if words == "" {
		words = name + " words"
	}
	low, family := strings.ToLower(name), name[:len("Oldmark")]
	return fmt.Sprintf("%s Harbour; %s; %s line; %s Original; %d; %d; %s; %s; %s; %v; imdb tt000%d,tmdb %d,tmdb-collection %d; %s Drama; "+
		"%s Actor,%s Director; tmdb %skey; backdrop %s backdrop,poster %s poster; %s Chapter",
		name, words, name, name, of.year, of.minutes*60_000, of.cert, of.cert, map[string]string{"fr": "fra", "ja": "jpn"}[of.language], of.vote, film, film, of.set, name,
		name, name, low, low, low, family)
}

// K.C49: random sequences of an identify, a sweep, a change list, the scan of a
// details file that gives an id, a person's edit, an analyzer's result and a
// delete, on a dozen titles by four servers at once, some while the reference
// database fails: at no moment is a title two films, and at the end of each
// sequence it is the film the model says, wholly.
func TestKC49RandomSequences(t *testing.T) {
	ctx := context.Background()
	w := newWholeWorld(t)
	seed := uint64(times(t, "KATALOG_TEST_SEED", int(time.Now().UnixNano()%1_000_000)))
	sequences := times(t, "KATALOG_TEST_SEQUENCES", 40)
	t.Logf("seed %d, %d sequences", seed, sequences)
	rng := rand.New(rand.NewPCG(seed, 1))

	var servers [4]*Service
	var stores [4]*store.Store
	for i := range servers {
		stores[i] = w.beside(t, nil)
		servers[i] = w.service(t, stores[i])
	}
	made := 0
	add := func(k int) *lotTitle {
		made++
		home, _ := lotFilms(k)
		name, _ := lotName(k)
		x := &lotTitle{k: k, id: fmt.Sprintf("c4910000-0000-4000-8000-%012d", made), film: home}
		storetest.AddItem(t, w.st, x.id, "movie", name+" Harbour", "")
		if err := store.NamedBy(ctx, w.st.Pool(), store.ByFile, x.id); err != nil {
			t.Fatal(err)
		}
		for _, sql := range []string{
			`INSERT INTO com_nalet_katalog_itemframes (item_id, kind, contenttype, bytes)
				SELECT $1::varchar, k, 'image/jpeg', convert_to('frame ' || k, 'UTF8') FROM unnest(ARRAY['poster', 'backdrop']) k`,
			`INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary)
				VALUES (gen_random_uuid()::varchar, $1::varchar, '/media/' || $1::varchar || '.mkv', true)`,
			`INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status, startedat, finishedat)
				VALUES (gen_random_uuid()::varchar, $1::varchar, 'tidb', 'done', now(), now())`,
		} {
			storetest.Exec(t, w.st, sql, x.id)
		}
		if status, msg, err := w.s.EnrichOne(ctx, x.id); err != nil || status != statusDone {
			t.Fatalf("its first match: %s %q %v", status, msg, err)
		}
		w.recorded(t, x.id)
		return x
	}
	titles := make([]*lotTitle, 12)
	for k := range titles {
		home, other := lotFilms(k)
		of, new := lotName(k)
		w.film(home, of, 1991, 101, 4.1, "fr", 700+int64(k), "6")
		w.film(other, new, 2012, 122, 8.2, "ja", 800+int64(k), "16")
		titles[k] = add(k)
	}

	// Whoever reads while they are at work.
	stop, read := make(chan struct{}), sync.WaitGroup{}
	var ids sync.Map
	looks := 0
	for _, x := range titles {
		ids.Store(x.k, x.id)
	}
	read.Add(1)
	go func() {
		defer read.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			id, _ := ids.Load(i % 12)
			rows := w.rows(t, id.(string))
			if of := films9(rows); len(of) > 1 {
				t.Errorf("seed %d: read meanwhile, %s is %q and %q", seed, id, says(rows, of[0]), says(rows, of[1]))
				return
			}
			looks++
			time.Sleep(2 * time.Millisecond)
		}
	}()

	did := map[string]int{}
	for n := range sequences {
		three := rng.Perm(12)[:3]
		failing := rng.IntN(4) == 0
		if failing {
			w.f.failWhen(func(string, url.Values) int {
				if rand.IntN(5) == 0 {
					return []int{500, 429, 503}[rand.IntN(3)]
				}
				return 0
			})
		}
		type done struct {
			what    string
			k       int
			film    int64
			words   string
			at      time.Time
			deleted bool
		}
		var mu sync.Mutex
		var all []done
		var log []string
		var wg sync.WaitGroup
		for i := range servers {
			type op struct {
				what string
				k    int
				film int64
				wait time.Duration
			}
			var ops []op
			for range 3 {
				o := op{k: three[rng.IntN(3)], wait: time.Duration(rng.IntN(4000)) * time.Microsecond}
				home, other := lotFilms(o.k)
				o.film = []int64{oldFilm, newFilm, bareFilm, home, other}[rng.IntN(5)]
				switch p := rng.IntN(100); {
				case p < 34:
					o.what = "identify"
				case p < 50:
					o.what = "sweep"
				case p < 60:
					o.what = "change list"
				case p < 72:
					o.what, o.film = "details file", []int64{home, other}[rng.IntN(2)]
				case p < 82:
					o.what = "hand edit"
				case p < 97:
					o.what = "analyzer"
				default:
					o.what = "delete"
				}
				ops = append(ops, o)
			}
			s, st := servers[i], stores[i]
			wg.Add(1)
			go func() {
				defer wg.Done()
				for j, o := range ops {
					x := titles[o.k]
					time.Sleep(o.wait)
					d := done{what: o.what, k: o.k}
					said := ""
					switch o.what {
					case "identify":
						status, _, err := s.IdentifyOne(ctx, x.id, "", &o.film)
						if said = fmt.Sprint(status, err); err == nil && status == statusDone {
							d.film = o.film
						} else if err != nil && !failing {
							t.Errorf("seed %d, sequence %d: identify: %v", seed, n, err)
						}
					case "sweep":
						status, msg, err := s.EnrichOne(ctx, x.id)
						said = fmt.Sprint(status, msg, err)
					case "change list":
						_, err := s.refreshChanged(ctx, "movie", changeHit{entityID: x.id, tmdbID: x.film})
						said = fmt.Sprint(err)
					case "details file":
						if _, err := st.PutDetails(ctx, x.id, []store.SidecarFile{{ItemID: x.id, Role: store.SidecarDetails,
							Path: "/films/" + x.id + ".nfo", Readable: true,
							Gave: details.Gave{IDs: map[string]string{"tmdb": fmt.Sprint(o.film)}}}}, nil); err == nil {
							d.film = o.film
						}
						status, msg, err := s.EnrichOne(ctx, x.id)
						said = fmt.Sprint(status, msg, err)
					case "hand edit":
						words := fmt.Sprintf("Words %d of %d by %d", j, n, i)
						if got, err := st.UpdateItem(ctx, x.id, store.ItemWrite{Description: &words}); err == nil && got != nil {
							d.words = words
						}
					case "analyzer":
						said = w.analyzed(t, x.id, o.wait)
					case "delete":
						gone, err := st.DeleteItem(ctx, x.id, store.Deletion{By: "test"})
						d.deleted, said = gone, fmt.Sprint(gone, err)
					}
					d.at = time.Now()
					mu.Lock()
					all = append(all, d)
					log = append(log, fmt.Sprintf("server %d: %s of %d (%d): %s", i, o.what, o.k, o.film, said))
					did[o.what]++
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
		if failing {
			w.f.failWhen(nil)
			for _, k := range three { // as the retries do
				_, _, _ = w.s.EnrichOne(ctx, titles[k].id)
			}
		}
		w.settle(t)

		wrong := func(format string, args ...any) {
			t.Fatalf("seed %d, sequence %d: %s\n%s", seed, n, fmt.Sprintf(format, args...), strings.Join(log, "\n"))
		}
		for _, k := range three {
			x := titles[k]
			var hands, files []int64
			var words []string
			gone := false
			for _, d := range all {
				if d.k != k {
					continue
				}
				x.looks = x.looks || d.what == "analyzer"
				gone = gone || d.deleted
				switch {
				case d.what == "identify" && d.film != 0:
					hands = append(hands, d.film)
				case d.what == "details file" && d.film != 0:
					files = append(files, d.film)
				case d.words != "":
					words = append(words, d.words)
				}
			}
			if gone {
				// A record handed out meanwhile begins a version; a removal, which
				// holds the title's lock too, leaves none.
				storetest.Exec(t, w.st, `DELETE FROM com_nalet_katalog_itemversions WHERE item_id = $1`, x.id)
				if left := strings.Join(strings.Fields(regexpNames.ReplaceAllString(w.rows(t, x.id), "")), " "); left != "" {
					wrong("deleted, and there is still %s", left)
				}
				storetest.Exec(t, w.st, `DELETE FROM com_nalet_katalog_facts WHERE itemid = $1`, x.id)
				titles[k] = add(k)
				ids.Store(k, titles[k].id)
				continue
			}
			was := x.film
			film, _ := strconv.ParseInt(columnOf(t, w.st, `SELECT externalid FROM com_nalet_katalog_itemexternalids
				WHERE item_id = $1 AND source = 'tmdb'`, x.id), 10, 64)
			if len(files) > 0 {
				x.files, _ = strconv.ParseInt(columnOf(t, w.st, `SELECT gave->'ids'->>'tmdb' FROM com_nalet_katalog_sidecarfiles
					WHERE item_id = $1`, x.id), 10, 64)
			}
			switch {
			case len(hands) > 0:
				if !slices.Contains(hands, film) {
					wrong("title %d was matched by hand to %v and is %d", k, hands, film)
				}
				x.hand = true
			case x.hand && film != was:
				wrong("title %d was matched by hand to %d and is %d", k, was, film)
			case !x.hand && len(files) > 0 && film != x.files:
				wrong("the file of title %d says %d, and it is %d", k, x.files, film)
			case !x.hand && len(files) == 0 && film != was:
				wrong("title %d was %d and is %d", k, was, film)
			}
			x.film = film
			said := w.said(t, x.id)
			if len(words) > 0 {
				x.words = strings.Split(said, "; ")[1]
				if !slices.Contains(words, x.words) {
					wrong("title %d is described %q, a person wrote %q", k, x.words, words)
				}
			}
			if want := w.wanted(film, x.words); said != want {
				wrong("title %d is\n%s\nwant\n%s", k, said, want)
			}
			// An analyzer's marks take the place of all that nobody set by hand.
			switch intro := columnOf(t, w.st, `SELECT label FROM com_nalet_katalog_mediasegments
				WHERE item_id = $1 AND source = 'chaptersdb'`, x.id); {
			case film == bareFilm && intro == "", film != bareFilm && intro == w.lot[film].name[:len("Oldmark")]+" Intro":
				x.looks = false
			case intro != "" || !x.looks:
				wrong("title %d is %d, its opening %q", k, film, intro)
			}
			if of := films9(w.rows(t, x.id)); len(of) != 1 {
				wrong("title %d is of %v", k, of)
			}
			if of := films9(w.record(t, x.id)); len(of) != 1 {
				wrong("the record of title %d is of %v", k, of)
			}
			if marks := columnOf(t, w.st, `SELECT label FROM com_nalet_katalog_mediasegments WHERE item_id = $1 AND source = 'tidb'`,
				x.id); marks != "" && marks != fmt.Sprintf("Look of %d", film) {
				wrong("title %d is %d, its marks %q", k, film, marks)
			}
			// One fact for each match, each beginning where the last ended.
			chain := `SELECT COALESCE(data->'before'->>'tmdb', '-') || '>' || (data->'after'->>'tmdb') FROM com_nalet_katalog_facts
				WHERE topic = 'catalog.item.matched' AND itemid = $1 ORDER BY id`
			rows, err := w.st.Pool().Query(ctx, chain, x.id)
			if err != nil {
				t.Fatal(err)
			}
			steps, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			at := "-"
			for _, step := range steps {
				from, to, _ := strings.Cut(step, ">")
				if from != at || to == from {
					wrong("the facts of title %d are %v", k, steps)
				}
				at = to
			}
			if at != fmt.Sprint(film) {
				wrong("the facts of title %d are %v, and it is %d", k, steps, film)
			}
		}
	}
	close(stop)
	read.Wait()
	t.Logf("%v; read %d times meanwhile", did, looks)
}

// analyzed is an analyzer's pass over the title: it reads its record, looks its
// marks up by the id in it, which takes it a while, and gives them back.
func (w *wholeWorld) analyzed(t testing.TB, id string, takes time.Duration) string {
	as := auth.WithPrincipal(context.Background(), &auth.Principal{Subject: "worker", Client: "a-worker"})
	call := func(method, path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		w.routes.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)).WithContext(as))
		return rec
	}
	rec := call(http.MethodGet, "/api/analyze/items/"+id, "")
	// A title deleted while its record is put together has it fail.
	if rec.Code == http.StatusNotFound || rec.Code != http.StatusOK &&
		columnOf(t, w.st, `SELECT count(*)::text FROM com_nalet_katalog_items WHERE id = $1`, id) == "0" {
		return "no title"
	}
	var item struct {
		MatchRevision *int64  `json:"matchRevision"`
		MovieTmdbID   *string `json:"movieTmdbId"`
	}
	err := json.Unmarshal(rec.Body.Bytes(), &item)
	if w.unmatched && err == nil && rec.Code == http.StatusOK && item.MovieTmdbID == nil {
		return "no match"
	}
	if err != nil || rec.Code != http.StatusOK || item.MovieTmdbID == nil {
		t.Errorf("the analyzer's record: %d %s %v", rec.Code, rec.Body, err)
		return ""
	}
	time.Sleep(takes)
	body := map[string]any{"segments": []map[string]any{{"kind": "recap", "startMs": 1, "endMs": 2, "source": "tidb",
		"label": "Look of " + *item.MovieTmdbID}}}
	if item.MatchRevision != nil {
		body["matchRevision"] = *item.MatchRevision
	}
	js, _ := json.Marshal(body)
	rec = call(http.MethodPut, "/api/segments/items/"+id, string(js))
	if rec.Code != http.StatusOK && rec.Code != http.StatusNotFound {
		t.Errorf("the analyzer's marks: %d %s", rec.Code, rec.Body)
	}
	return *item.MovieTmdbID + " " + strings.TrimSpace(rec.Body.String())
}
