package tmdb

import (
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store"
)

// Change K.C48: a name differs only where a person would say so. Every name and
// film here is made up.

// kcPair is a name searched and a match's title, with the year searched and the
// match's (0: none).
type kcPair struct {
	name, title     string
	searched, match int
}

// kcSame are pairs of one name.
var kcSame = []kcPair{
	// A year after the name that is the one searched for or the match's own.
	{"Quorvex 2010", "Quorvex", 2010, 0},
	{"Quorvex 2010", "Quorvex", 0, 2010},
	{"Quorvex 2010", "Quorvex", 2010, 2011},
	{"Quorvex 2011", "Quorvex", 2010, 2011},
	{"Quorvex (2010)", "Quorvex", 2010, 0},
	{"Quorvex [2010]", "Quorvex", 0, 2010},
	{"Quorvex ( 2010 )", "Quorvex", 2010, 2010},
	{"Quorvex(2010)", "Quorvex", 0, 2010},
	{"Quorvex.2010", "Quorvex", 2010, 0},
	{"Quorvex_2010", "Quorvex", 2010, 0},
	{"Quorvex - 2010", "Quorvex", 2010, 0},
	{"Quorvex, 2010", "Quorvex", 2010, 0},
	{"Quorvex 2010.", "Quorvex", 2010, 0},
	{"Quorvex", "Quorvex (2010)", 0, 2010},
	{"Quorvex", "Quorvex 2010", 2010, 2010},
	{"Quorvex 2 2010", "Quorvex 2", 2010, 2010},
	{"2010 (1999)", "2010", 1999, 0},
	{"The Quorvex 1999", "Quorvex", 1999, 1999},
	{"Quorvex 2010", "Quorvex 2010", 2010, 2010},
	{"Quorvex 1999", "Quorvex 1999", 0, 2001},
	// Letters no accent comes off.
	{"Smorgas Vex", "Smørgås Vex", 0, 0},
	{"Smørgas Vex", "Smorgas Vex", 0, 0},
	{"Lodz Quorvex", "Łódź Quorvex", 0, 0},
	{"LODZ", "łódź", 0, 0},
	{"Aether Vex", "Æther Vex", 0, 0},
	{"Vex Aero", "Vex Ærø", 0, 0},
	{"Dorde Vex", "Đorđe Vex", 0, 0},
	{"Strasse Vex", "Straße Vex", 0, 0},
	{"GROSSE VEX", "Große Vex", 0, 0},
	{"Grosse Vex", "GROẞE VEX", 0, 0},
	{"Oeuvre Quor", "Œuvre Quor", 0, 0},
	{"Thorn Vex", "Þorn Vex", 0, 0},
	{"Gud Vex", "Guð Vex", 0, 0},
	{"Hal Vex", "Ħal Vex", 0, 0},
	{"Sen Vex", "Şen Vex", 0, 0},
	{"Istanbul Vex", "İstanbul Vex", 0, 0},
	{"Kapi Vex", "Kapı Vex", 0, 0},
	{"Sorvex", "Sǿrvex", 0, 0},
	{"Quorvex", "Quorvéx", 0, 0},
	{"Francois Vex", "François Vex", 0, 0},
	{"Senor Quor", "Señor Quor", 0, 0},
	// Umlauts spelled out or left off.
	{"Ueber Vex", "Über Vex", 0, 0},
	{"Uber Vex", "Über Vex", 0, 0},
	{"Koenig Vex", "König Vex", 0, 0},
	{"Maerz Quor", "März Quor", 0, 0},
	{"Über Vex", "Ueber Vex", 0, 0},
	{"U\u0308ber Vex", "Ueber Vex", 0, 0},
	// "&" and the words for it.
	{"Vex and Quor", "Vex & Quor", 0, 0},
	{"Vex & Quor", "Vex and Quor", 0, 0},
	{"Vex und Quor", "Vex & Quor", 0, 0},
	{"Vex et Quor", "Vex & Quor", 0, 0},
	{"Vex&Quor", "Vex and Quor", 0, 0},
	{"Vex ＆ Quor", "Vex und Quor", 0, 0},
	{"Vex Quor", "Vex & Quor", 0, 0},
	{"Vex AND Quor", "Vex & Quor", 0, 0},
	{"The Vex and the Quor", "Vex & the Quor", 0, 0},
	{"A & Quor", "A and Quor", 0, 0},
	// An article behind the name.
	{"Quorvex, The", "The Quorvex", 0, 0},
	{"Quorvex, The", "Quorvex", 0, 0},
	{"Quorvex, the", "THE QUORVEX", 0, 0},
	{"Quorvex, Der", "Der Quorvex", 0, 0},
	{"Quorvex, Die", "Die Quorvex", 0, 0},
	{"Quorvex, Das", "Das Quorvex", 0, 0},
	{"Quorvex, A", "A Quorvex", 0, 0},
	{"Quorvex, An", "An Quorvex", 0, 0},
	{"Quorvex ,The", "The Quorvex", 0, 0},
	{"Stone Quorvex, The", "The Stone Quorvex", 0, 0},
	{"The Quorvex", "Quorvex, The", 0, 0},
	{"Quorvex The", "Quorvex, The", 0, 0},
	{"Quorvex, The (2010)", "The Quorvex", 2010, 0},
	{"Quorvex, The 2010", "The Quorvex", 0, 2010},
	{"Quorvex (2010), The", "The Quorvex", 2010, 0},
	{"Vex and Quor, The", "The Vex & Quor", 0, 0},
	// Case, punctuation, spaces and a leading article, as before.
	{"quorvex", "QUORVEX", 0, 0},
	{"Quor-Vex", "QuorVex", 0, 0},
	{"Quor vex", "Quorvex", 0, 0},
	{"Quorvex", "Quorvex!", 0, 0},
	{"Quorvex: The Return", "Quorvex - The Return", 0, 0},
	{"Dont Vex", "Don't Vex", 0, 0},
	{"Mr Vex", "Mr. Vex", 0, 0},
	{"AI Quorvex", "A.I. Quorvex", 0, 0},
	{"A I Quorvex", "A.I. Quorvex", 0, 0},
	{"L Quorvex", "L'Quorvex", 0, 0},
	{"Quorvex Vol 2", "Quorvex Vol. 2", 0, 0},
	{"Quorvex 3", "Quorvex³", 0, 0},
	{"The Quorvex", "Quorvex", 0, 0},
	{"Quorvex", "A Quorvex", 0, 0},
	{"Die Quorvex", "Quorvex", 0, 0},
	{"Eine Quorvex", "Quorvex", 0, 0},
	{"Война и мир", "ВОЙНА И МИР", 0, 0},
	{"Ёлки", "Елки", 0, 0},
	{"ぜろ", "ぜろ", 0, 0},
	{"ガ", "カ\u3099", 0, 0},
	{"中文", "中文", 0, 0},
	{"हिन्दी", "हिन्दी", 0, 0},
	{"Quorvex", "???", 0, 0},
	{"!!!", "Quorvex", 0, 0},
	{"&", "Quorvex", 0, 0},
}

// kcDifferent are pairs of two names.
var kcDifferent = []kcPair{
	// A number that is part of the name.
	{"Quorvex 2", "Quorvex", 0, 0},
	{"Quorvex", "Quorvex 2", 0, 0},
	{"Quorvex 2", "Quorvex 3", 0, 0},
	{"Quorvex 2", "Quorvex", 2010, 2010},
	{"Quorvex 2 2010", "Quorvex", 2010, 2010},
	{"Quorvex 10", "Quorvex 1", 0, 0},
	{"Quorvex 2049", "Quorvex", 2017, 2017},
	{"Quorvex 2049", "Quorvex", 0, 0},
	{"Quorvex 2010", "Quorvex", 0, 0},
	{"Quorvex 2010", "Quorvex", 2012, 2012},
	{"Quorvex (2010)", "Quorvex", 1999, 1998},
	{"Quorvex [1999]", "Quorvex", 2010, 2010},
	{"Quorvex", "Quorvex 2010", 1999, 1999},
	{"Quorvex 4", "Quorvex 5", 0, 0},
	{"Quorvex 12", "Quorvex 21", 0, 0},
	{"Quorvex 2 2", "Quorvex 2", 0, 0},
	{"The Quorvex 2", "The Quorvex 3", 0, 0},
	{"Quorvex Zero", "Quorvex 0", 0, 0},
	{"Quorvex Zwei", "Quorvex 2", 0, 0},
	{"Quorvex 2010 Return", "Quorvex", 2010, 2010},
	{"Quorvex 2010 Return", "Quorvex Return", 2010, 2010},
	{"Quorvex2010", "Quorvex", 2010, 2010},
	{"Quorvex 20100", "Quorvex", 2010, 2010},
	{"Quorvex 201", "Quorvex", 201, 201},
	{"2010", "Quorvex", 2010, 2010},
	{"1999", "2000", 1999, 2000},
	{"Quorvex II", "Quorvex", 0, 0},
	{"Quorvex II", "Quorvex III", 0, 0},
	{"Quorvex 1", "Quorvex ½", 0, 0},
	{"Vex 7", "Vex 8", 0, 0},
	{"Seven Vex", "Seven Vex 2", 0, 0},
	{"Quorvex Part 1", "Quorvex Part 2", 0, 0},
	{"Quorvex Vol 2", "Quorvex Vol 3", 0, 0},
	{"Quorvex 3", "Quorvex", 0, 0},
	{"Quorvex, The 2", "The Quorvex", 0, 0},
	// Other words.
	{"Quorvex", "Vexquor", 0, 0},
	{"Quorvex", "Quorvax", 0, 0},
	{"Quorvex", "Quorve", 0, 0},
	{"Quorvex", "Quorvexx", 0, 0},
	{"Quorvex", "Quorvex Returns", 0, 0},
	{"Quorvex", "Return of Quorvex", 0, 0},
	{"Quorvex", "Quorvex: The Return", 0, 0},
	{"Quorvex", "Quorvex - The Movie", 0, 0},
	{"Stone Quorvex", "Quorvex Stone", 0, 0},
	{"Red Vex", "Blue Vex", 0, 0},
	{"Vex", "Vox", 0, 0},
	{"Quorvex", "Quor", 0, 0},
	{"Quorvex Extended", "Quorvex", 0, 0},
	{"Quorvex", "Another", 0, 0},
	{"Seven Vex", "7 Vex", 0, 0},
	{"The", "Quorvex", 0, 0},
	{"Und", "Quorvex", 0, 0},
	{"Vexes", "Vex", 0, 0},
	{"Quorvexa", "Quorvex", 0, 0},
	{"Ice Vex", "Ace Vex", 0, 0},
	{"Night Quorvex", "Knight Quorvex", 0, 0},
	{"Quorvex Rising", "Quorvex Falling", 0, 0},
	{"Quorvex of Vex", "Quorvex and Vex", 0, 0},
	{"The Vex of Quor", "The Quor of Vex", 0, 0},
	{"Ein Quorvex Morgen", "Ein Quorvex Gestern", 0, 0},
	{"Stone", "Ston", 0, 0},
	// "&" and its words stand for nothing else.
	{"Vex and Quor", "Vex or Quor", 0, 0},
	{"Vex or Quor", "Vex & Quor", 0, 0},
	{"Vex und Quor", "Vex oder Quor", 0, 0},
	{"Vex y Quor", "Vex & Quor", 0, 0},
	{"Vex ant Quor", "Vex & Quor", 0, 0},
	{"Vex and", "Vex Quor", 0, 0},
	{"Vex & Quor", "Vex & Vex", 0, 0},
	{"Vex and Quor", "Quor and Vex", 0, 0},
	{"Undine", "&ine", 0, 0},
	{"Andvex", "Vex", 0, 0},
	{"Etvex", "Vex", 0, 0},
	{"Vex at Quor", "Vex & Quor", 0, 0},
	{"A & Quor", "Quor", 0, 0},
	{"A and Quor", "Quor", 0, 0},
	{"Die und Quor", "Quor", 0, 0},
	// An article that is none, or not the same word.
	{"Die Hart", "Die Hard", 0, 0},
	{"Der Vater Vex", "The Father Vex", 0, 0},
	{"Le Quorvex", "Quorvex", 0, 0},
	{"La Quorvex", "Quorvex", 0, 0},
	{"Quorvex, Le", "Quorvex", 0, 0},
	{"Quorvex The", "The Quorvex", 0, 0},
	{"Quorvex Die", "Quorvex", 0, 0},
	{"Quorvex, Theo", "Quorvex", 0, 0},
	{"Quorvex, An Ode", "Quorvex Ode", 0, 0},
	{"Quorvex, The Return", "Quorvex Return", 0, 0},
	{"Vex The Quor", "Vex Quor", 0, 0},
	{"Theta Vex", "Ta Vex", 0, 0},
	{"Another Vex", "Other Vex", 0, 0},
	{"Die", "Das", 0, 0},
	// Letters that are not the same.
	{"Smorgas Vex", "Smurgas Vex", 0, 0},
	{"Smoergas Vex", "Smörgos Vex", 0, 0},
	{"Lotz Quorvex", "Łódź Quorvex", 0, 0},
	{"Ather Vex", "Æther Vex", 0, 0},
	{"Orn Vex", "Þorn Vex", 0, 0},
	{"Strase Vex", "Straße Vex", 0, 0},
	{"Oever Vex", "Über Vex", 0, 0},
	{"Ueber Vex", "Uber Vex", 0, 0},
	{"Boet", "Bot", 0, 0},
	{"Aex", "Ox", 0, 0},
	// Other scripts.
	{"Война", "Мир", 0, 0},
	{"せろ", "ぜろ", 0, 0},
	{"किताब", "कताब", 0, 0},
	{"中文", "中国", 0, 0},
	{"مرحبا", "مرحب", 0, 0},
	{"Quorvex", "Квор", 0, 0},
	{"Кворвекс 2", "Кворвекс", 0, 0},
	// A release's rest is no part of the match's name.
	{"Quorvex Russian", "Quorvex", 0, 0},
	{"Quorvex Complete", "Quorvex", 0, 0},
	{"Quorvex Criterion", "Quorvex", 2010, 2010},
}

func TestKC48ANameDiffersOnlyWhereAPersonWouldSaySo(t *testing.T) {
	if len(kcSame)+len(kcDifferent) < 200 || len(kcDifferent) < len(kcSame) {
		t.Fatalf("%d pairs of one name and %d of two: at least 200, half of them that differ", len(kcSame), len(kcDifferent))
	}
	years := func(p kcPair) []int { return []int{p.searched, p.match} }
	for _, p := range kcSame {
		if nameDiffers(p.name, years(p), p.title) {
			t.Errorf("%q differs from %q (%d, %d)", p.name, p.title, p.searched, p.match)
		}
	}
	for _, p := range kcDifferent {
		if !nameDiffers(p.name, years(p), p.title) {
			t.Errorf("%q does not differ from %q (%d, %d)", p.name, p.title, p.searched, p.match)
		}
	}
}

// K.C48: the year searched and the match's own reach the comparison.
func TestKC48AYearAfterTheNameIsNoDifference(t *testing.T) {
	for _, c := range []struct {
		name     string
		searched int
		want     string
	}{
		{"Quorvex 2010", 2010, "settled same"},
		{"Quorvex 2020", 0, "settled same"}, // the match's own
		{"Quorvex 2", 2010, "settled differs"},
	} {
		st, f, s := films(t)
		f.details("movie/10", map[string]any{"title": "Quorvex", "original_title": "Quorvex", "release_date": "2020-01-01"})
		aFilm(t, st, "Quorvex", c.searched)
		storedName(t, st, c.name)
		kcIdentify(t, s, anAutomation(), "", 10)
		var kept string
		if err := st.Pool().QueryRow(t.Context(), `SELECT searchname FROM com_nalet_katalog_matches WHERE item_id = $1`,
			kcFilm).Scan(&kept); err != nil || kept != c.name {
			t.Fatalf("the name kept of %q: %q %v", c.name, kept, err)
		}
		got := column(t, st, `SELECT CASE WHEN searched THEN 'settled ' ELSE 'open ' END ||
			CASE WHEN namediffers THEN 'differs' ELSE 'same' END FROM com_nalet_katalog_matches WHERE item_id = $1`, kcFilm)
		if got != c.want {
			t.Errorf("%q searched with %d: %q, want %q", c.name, c.searched, got, c.want)
		}
	}
}

// storedName gives the film of aFilm its name as a file's, a year after it and
// all.
func storedName(t *testing.T, st *store.Store, name string) {
	t.Helper()
	if _, err := st.Pool().Exec(t.Context(), `UPDATE com_nalet_katalog_items SET title = $2 WHERE id = $1`, kcFilm, name); err != nil {
		t.Fatal(err)
	}
}

// K.C48: the words of a release's description, and those of them that are words
// of titles too, which count only beside another.
func TestKC48TheWordsOfARelease(t *testing.T) {
	for raw, want := range map[string]string{
		// A word of a release wherever it stands.
		"Quorvex TRUEFRENCH": "-",
		"Quorvex DoVi":       "-",
		"Quorvex HSBS":       "-",
		"Quorvex H-SBS":      "-",
		"Quorvex NTSC":       "-",
		// A word of titles too, alone.
		"Quorvex Complete":          "Quorvex Complete",
		"The Complete Quorvex":      "The Complete Quorvex",
		"The Russian Quorvex":       "The Russian Quorvex",
		"Quorvex Criterion":         "Quorvex Criterion",
		"Theatrical Quorvex":        "Theatrical Quorvex",
		"Nordic Quorvex":            "Nordic Quorvex",
		"Hindi Quorvex":             "Hindi Quorvex",
		"Quorvex 3D":                "Quorvex 3D",
		"Quorvex Pal":               "Quorvex Pal",
		"Polish Quorvex":            "Polish Quorvex",
		"Quorvex Russian Dolls":     "Quorvex Russian Dolls",
		"The Russian (2010) 1080p":  "The Russian",
		"The.Russian.Quorvex.1080p": "The.Russian.Quorvex",
		// And beside another word of a release, on either side.
		"Quorvex Russian 1080p":          "-",
		"Quorvex 1080p Russian":          "-",
		"Quorvex.Russian.1080p.BluRay":   "-",
		"Quorvex_HINDI_720p":             "-",
		"Quorvex NORDiC WEB-DL":          "-",
		"Quorvex (2010) NORDiC 2160p":    "-",
		"Quorvex THEATRICAL 1080p":       "-",
		"Quorvex Criterion BluRay":       "-",
		"Quorvex COMPLETE UHD":           "-",
		"Quorvex PAL DVD":                "-",
		"Quorvex 3D 1080p":               "-",
		"Quorvex Swedish x265":           "-",
		"Quorvex H.264 Danish":           "-",
		"Quorvex Norwegian 1920x1080":    "-",
		"Quorvex Criterion German":       "-",
		"Quorvex German Russian":         "-",
		"Quorvex Russian -GRP":           "-",
		"Quorvex.2010.Finnish.1080p":     "-",
		"Quorvex 2010 Complete.WEB.x264": "-",
	} {
		got := keptSearch(store.SearchedName{Name: &raw})
		name := "-"
		if got.Name != nil {
			name = *got.Name
		}
		if name != want {
			t.Errorf("%q is kept as %q, want %q", raw, name, want)
		}
	}
}
