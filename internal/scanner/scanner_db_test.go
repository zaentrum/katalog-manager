package scanner

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// A file a replace deletes while the scan that met it waits to write its row
// makes no title.
func TestAScanMakesNoTitleOfAFileThatWentMeanwhile(t *testing.T) {
	ctx := context.Background()
	st := storetest.Open(t)
	root := t.TempDir()
	file := filepath.Join(root, "Sintel (2010).mkv")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	beside, err := pgx.ConnectConfig(ctx, st.Pool().Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer beside.Close(ctx)
	tx, err := beside.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `LOCK TABLE com_nalet_katalog_playbackassets IN SHARE MODE`); err != nil {
		t.Fatal(err)
	}
	s := New(st, config.Config{NFSRoot: root}, processing.New(st.Pool()), nil)
	done := make(chan scanResult, 1)
	go func() {
		res, err := s.walk(ctx, func() {})
		if err != nil {
			t.Error(err)
		}
		done <- res
	}()
	waiting := false
	for end := time.Now().Add(20 * time.Second); !waiting && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks WHERE NOT granted
			AND relation = 'com_nalet_katalog_playbackassets'::regclass)`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
	if !waiting {
		t.Error("the scan did not wait to write its row")
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if res := <-done; res.itemsInserted != 0 || res.failed != 0 {
		t.Errorf("the scan made %d titles, %d files failed", res.itemsInserted, res.failed)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_items`); n != 0 {
		t.Errorf("%d titles of a file that is gone", n)
	}
}

// The subtitle files beside a film are recorded, each with the language its
// name gives and a label, and none is the default: not the first the
// directory lists (Film.de.srt before Film.en.srt), and not one an earlier
// scan marked so. A file of another film, or one that is no subtitle, is not
// the film's.
func TestSubtitleFilesBesideAFilmAreNeverTheDefault(t *testing.T) {
	st := storetest.Open(t)
	const movie = "f3f3f3f3-0000-4000-8000-000000000003"
	root := t.TempDir()
	dir := filepath.Join(root, "Example (2024)")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	feature := filepath.Join(dir, "Example (2024).mkv")
	for _, f := range []string{"Example (2024).mkv", "Example (2024).de.srt", "Example (2024).en.srt",
		"Example (2024).vtt", "Example (2024).pt-BR.ass", "Other (2020).en.srt", "Example (2024).nfo"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	storetest.AddItem(t, st, movie, "movie", "Example", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary)
		VALUES ('asset-feature', $1, $2, true)`, movie, feature)
	// an earlier scan marked the first file the default
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_subtitleassets (id, item_id, path, format, lang, label, isdefault)
		VALUES ('sub-de', $1, $2, 'srt', 'de', 'Deutsch', true)`, movie, filepath.Join(dir, "Example (2024).de.srt"))

	s := New(st, config.Config{NFSRoot: root}, processing.New(st.Pool()), nil)
	for run := 1; run <= 2; run++ {
		s.scanSidecars(context.Background(), st.Pool(), feature, movie)
		rows, err := st.Pool().Query(context.Background(), `SELECT path, format, COALESCE(lang, '-'), label, isdefault
			FROM com_nalet_katalog_subtitleassets WHERE item_id = $1 ORDER BY path`, movie)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for rows.Next() {
			var path, format, lang, label string
			var def bool
			if err := rows.Scan(&path, &format, &lang, &label, &def); err != nil {
				t.Fatal(err)
			}
			got = append(got, strings.Join([]string{filepath.Base(path), format, lang, label, strconv.FormatBool(def)}, " "))
		}
		rows.Close()
		want := []string{
			"Example (2024).de.srt srt de Deutsch false",
			"Example (2024).en.srt srt en English false",
			"Example (2024).pt-BR.ass ass pt-br Português false",
			"Example (2024).vtt vtt - Subtitles false",
		}
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("scan %d:\n%s\nwant:\n%s", run, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_subtitleassets WHERE id = 'sub-de'`); n != 1 {
		t.Error("the file an earlier scan recorded did not keep its row")
	}
}

// A scan takes a file it meets through a link for a title as it did before it
// read the file again under its lock: the file the link leads to is read.
func TestAScanTakesAFileThroughALink(t *testing.T) {
	st := storetest.Open(t)
	root, elsewhere := t.TempDir(), t.TempDir()
	target := filepath.Join(elsewhere, "Example (2024).mkv")
	if err := os.WriteFile(target, []byte("a film"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "Example (2024).mkv")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	s := New(st, config.Config{NFSRoot: root}, processing.New(st.Pool()), nil)
	res, err := s.walk(context.Background(), func() {})
	if err != nil {
		t.Fatal(err)
	}
	if res.itemsInserted != 1 || storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_playbackassets WHERE path = $1`, link) != 1 {
		t.Errorf("a file through a link: %d title(s) made, want one of the link's path", res.itemsInserted)
	}
}

// A file a scan met that is a folder once the scan has its lock - another
// put one at its name while the scan waited - makes no title, with the
// legacy layout too.
func TestAScanMakesNoTitleOfAFolderAtTheNameItMet(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	root := t.TempDir()
	path := filepath.Join(root, "Example (2024).mkv")
	if err := os.WriteFile(path, []byte("a film"), 0o644); err != nil {
		t.Fatal(err)
	}
	tx, err := st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('com_nalet_katalog_playbackassets:' || $1))`, path); err != nil {
		t.Fatal(err)
	}
	s := New(st, config.Config{NFSRoot: root}, processing.New(st.Pool()), nil)
	done := make(chan scanResult, 1)
	go func() {
		res, err := s.walk(ctx, func() {})
		if err != nil {
			t.Error(err)
		}
		done <- res
	}()
	select {
	case res := <-done:
		t.Fatalf("the scan did not wait for the lock: %+v", res)
	case <-time.After(400 * time.Millisecond):
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = tx.Rollback(ctx)
	select {
	case res := <-done:
		if res.itemsInserted != 0 {
			t.Errorf("the scan made %d title(s) of a folder", res.itemsInserted)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the scan did not end once the lock was let go")
	}
}
