package scanner

import (
	"context"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/details"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C9 of the specification: with the files beside titles read, one show
// is not made two and two are not made one. Every title here is made up.

// showsOf is the catalog's shows: "title|scan title|episodes" each.
func showsOf(t *testing.T, st *store.Store) string {
	t.Helper()
	var s string
	if err := st.Pool().QueryRow(context.Background(), `SELECT string_agg(concat_ws('|', s.title, COALESCE(s.scantitle, '-'),
			(SELECT count(*) FROM com_nalet_katalog_items e WHERE e.parent_id = s.id)::text), ', '
			ORDER BY s.scantitle, s.createdat)
		FROM com_nalet_katalog_items s WHERE s.type = 'series'`).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

// A show enrichment renamed is found by the folder of that name too, in the
// default folder and in an added one, with the files beside titles read, not
// read, and on a catalog without migration 071.
func TestLC9ARenamedShowStaysOne(t *testing.T) {
	without := map[string]string{
		"read":     "",
		"not read": `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('s', 'scan.sidecars', 'off')`,
		"without the migration": `DROP TABLE com_nalet_katalog_sidecarfiles, com_nalet_katalog_handfields,
			com_nalet_katalog_beforefiles, com_nalet_katalog_genresgone`,
	}
	for name, first := range without {
		for _, where := range []string{"the default folder", "an added folder"} {
			t.Run(name+" in "+where, func(t *testing.T) {
				st := storetest.Open(t)
				if first != "" {
					storetest.Exec(t, st, first)
				}
				var f *legacy
				dir := "series/"
				if where == "an added folder" {
					f, dir = newShare(t, st), "cartoons/"
					addFolder(t, st, "cartoons", "shows", "/media/cartoons")
				} else {
					f = newLegacy(t, st)
				}
				f.write(t, dir+"Lamp St/Lamp St S01E01.mkv")
				f.scan(t)
				storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET title = 'Lamp Street', sorttitle = 'lamp street'
					WHERE type = 'series'`)
				f.write(t, dir+"Lamp Street/Lamp Street S02E01.mkv")
				f.scan(t)
				if got, want := showsOf(t, st), "Lamp Street|lamp st|2"; got != want {
					t.Errorf("shows %q, want %q", got, want)
				}
			})
		}
	}
}

// A title typed by hand keeps no file's name to be found by: the sort title a
// file gave goes with the file, and a folder of the file's name is another show.
func TestLC9ASortTitleOfAFileGoesWithIt(t *testing.T) {
	for _, set := range []string{"on", "off, then on"} {
		t.Run(set, func(t *testing.T) {
			f := newLegacy(t, storetest.Open(t))
			f.put(t, "series/Blue Boat/Blue Boat S01E01.mkv", "1")
			f.scan(t)
			f.put(t, "series/Blue Boat/tvshow.nfo", nfo("tvshow", `<title>Red Cart</title>`))
			f.scan(t)
			var id string
			if err := f.st.Pool().QueryRow(context.Background(), `SELECT id FROM com_nalet_katalog_items
				WHERE type = 'series'`).Scan(&id); err != nil {
				t.Fatal(err)
			}
			typed := "A Boat"
			if _, err := f.st.UpdateItem(context.Background(), id, store.ItemWrite{Title: &typed}); err != nil {
				t.Fatal(err)
			}
			if set != "on" {
				// While the files are not read, the file's sort title finds
				// nothing all the same.
				if _, err := f.st.SetSettingByKey(context.Background(), "scan.sidecars", "off"); err != nil {
					t.Fatal(err)
				}
				f.put(t, "series/Red Cart/Red Cart S01E01.mkv", "2")
				f.scan(t)
				if got, want := showsOf(t, f.st), "A Boat|blue boat|1, Red Cart|red cart|1"; got != want {
					t.Fatalf("not read: shows %q, want %q", got, want)
				}
				if _, err := f.st.SetSettingByKey(context.Background(), "scan.sidecars", "on"); err != nil {
					t.Fatal(err)
				}
			}
			f.remove(t, "series/Blue Boat/tvshow.nfo")
			f.scan(t)
			var sortTitle string
			if err := f.st.Pool().QueryRow(context.Background(), `SELECT sorttitle FROM com_nalet_katalog_items
				WHERE id = $1`, id).Scan(&sortTitle); err != nil {
				t.Fatal(err)
			}
			if sortTitle != "blue boat" {
				t.Errorf("sort title %q once the file is gone", sortTitle)
			}
		})
	}
}

// A year a file gave chooses no show among those of a name: the year before the
// file does.
func TestLC9AFilesYearChoosesNoShow(t *testing.T) {
	f := newLegacy(t, storetest.Open(t))
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_items (id, type, title, sorttitle, scantitle, year, createdat)
		VALUES ('old', 'series', 'Harbor Watch', 'harbor watch', 'harbor watch', 2001, now() - interval '2 days'),
			('new', 'series', 'Harbor Watch', 'harbor watch', 'harbor watch', 2001, now() - interval '1 day')`)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_beforefiles (item_id, title, sorttitle, year, fileyear)
		VALUES ('new', 'Harbor Watch', 'harbor watch', 2011, 2001)`)
	file := f.write(t, "series/Harbor Watch (2011)/Harbor Watch S01E01.mkv")
	f.scan(t)
	var parent string
	if err := f.st.Pool().QueryRow(context.Background(), `SELECT e.parent_id FROM com_nalet_katalog_items e
		JOIN com_nalet_katalog_playbackassets a ON a.item_id = e.id WHERE a.path = $1`, file).Scan(&parent); err != nil {
		t.Fatal(err)
	}
	if parent != "new" {
		t.Errorf("the episode is under %q, want the show of 2011", parent)
	}
}

// A details file is read no further than one may be large, whatever its size.
func TestLC9ADetailsFileIsReadNoFurtherThanItsBound(t *testing.T) {
	f := newLegacy(t, storetest.Open(t))
	p := f.put(t, "huge.nfo", string(make([]byte, 3*details.MaxSize)))
	data, err := readDetailsFile(p)
	if err != nil || len(data) != details.MaxSize+1 {
		t.Errorf("read %d bytes, %v", len(data), err)
	}
}
