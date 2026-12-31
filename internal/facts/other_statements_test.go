package facts

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The facts of originals, versions and scans are written by the triggers of
// migrations 089 and 091, or by the statement itself (fact_write). So every statement
// that writes what they are told by is listed here, with what it tells: a new
// one is added with what it is.
var otherStatements = map[string]string{
	// an original deleted, by the event it was claimed with
	"internal/library/retire.go noteDeleted":      "itemsources.state: retired",
	"internal/library/retire_extras.go noteExtra": "itemextras.sourcedeletedat: retired",

	// an original kept
	"internal/library/retire.go hold":                      "itemsources.keptfor itemsources.state: kept",
	"internal/library/retire.go fail":                      "itemsources.keptfor itemsources.state: kept, where the gate is why",
	"internal/library/retire_list.go note":                 "itemsources.keptfor: kept, but for a dry run",
	"internal/library/retire_extras.go tellKeptExtras":     "itemextras.keptfor: kept",
	"internal/library/retire_superseded.go holdSuperseded": "itemsources.keptfor itemsources.supersededdecision: kept; an admin's accept it takes back is no hold",

	// a hold
	"internal/store/holds.go SetHold":                 "items.retirehold: held or released, by tellHold",
	"internal/store/holds.go SetHoldOfNobody":         "items.retirehold: held or released, by tellHold",
	"internal/store/holds.go ReleaseOwnHold":          "items.retirehold: released, by tellHold",
	"internal/store/otherfacts.go tellHold":           "fact_write: held or released",
	"internal/library/superseded.go DecideSuperseded": "itemsources.keptfor itemsources.supersededdecision: held, or released where it was kept; an accept forgets what was told",

	// a file that is not its title's match
	"internal/store/matchanswers.go TellFileWrong": "fact_write: other or part, by whoever holds the match",

	// a check of a version
	"internal/library/retire.go verify":       "itemversions.verifiedat: whole, where it was a full one",
	"internal/library/verify_new.go verifyAs": "itemversions.verifiedat: whole",
	"internal/library/filled.go noteFilled":   "itemversions.verifiedat: whole, where the fill read every file",
	"internal/moves/switch.go switchTo":       "itemversions.verifiedat: whole, where the move read every file",
	"internal/library/checks.go KeepFailure":  "itemversions.failedat itemversions.verifiedat: broken, by the trigger of migration 091, where the check found the files broken",

	// a scan's end
	"internal/store/scans.go EndScan":                "scanjobs.status: done or failed",
	"internal/store/scans.go FailScansOf":            "scanjobs.status: failed",
	"internal/store/jobs.go FinishScanJob":           "scanjobs.status: done or failed",
	"internal/store/jobs.go FailInterruptedScanJobs": "scanjobs.status: failed",
	"internal/store/jobs.go FailSilentScanJobs":      "scanjobs.status: failed",

	// what tells nothing
	"internal/library/adopt.go apply":                       "itemsources.state itemversions.verifiedat: nothing, a title taken over with what is there",
	"internal/library/adopt.go restore":                     "itemextras.sourcedeletedat itemsources.keptfor itemsources.state itemsources.supersededdecision: nothing, a takeover reverted",
	"internal/library/retire.go claim":                      "itemsources.state: nothing, a deletion that begins",
	"internal/library/retire.go callOff":                    "itemsources.state: nothing, a deletion called off",
	"internal/library/retire_superseded.go claimSuperseded": "itemsources.state: nothing, a deletion that begins",
	"internal/library/sources.go AddSource":                 "itemsources.state: nothing, an original recorded",
	"internal/library/superseded.go Supersede":              "itemsources.state: nothing, an original whose place another took",
	"internal/store/jobs.go StartScanJob":                   "scanjobs.status: nothing, a scan that begins",
	"internal/store/scans.go insertScan":                    "scanjobs.status: nothing, a scan that begins",
	"internal/tmdb/texts.go putTexts":                       "items.retirehold: nothing, a title's texts, whose columns are put together there",
	"internal/tmdb/whole.go emptyFields":                    "items.retirehold: nothing, the texts a match gave, whose columns are put together there",
	"internal/tmdb/wholeseries.go emptyUnder":               "items.retirehold: nothing, the texts a match gave the episodes, whose columns are put together there",
	"internal/tmdb/whole.go putMatchIn":                     "items.retirehold: nothing, that a title is matched, whose columns are put together there",
}

// toldBy are the columns that say what is told, by table.
var toldBy = map[string][]string{
	"com_nalet_katalog_itemsources":  {"state", "keptfor", "supersededdecision"},
	"com_nalet_katalog_itemextras":   {"sourcedeletedat", "keptfor"},
	"com_nalet_katalog_items":        {"retirehold"},
	"com_nalet_katalog_itemversions": {"verifiedat", "failedat"},
	"com_nalet_katalog_scanjobs":     {"status"},
}

var (
	writeOf   = regexp.MustCompile(`(?is)\b(INSERT\s+INTO|UPDATE)\s+(com_nalet_katalog_\w+)\b`)
	columnsOf = regexp.MustCompile(`(?is)^INSERT\s+INTO\s+\w+(?:\s+AS\s+\w+)?\s*\(([^)]*)\)`)
	calls     = regexp.MustCompile(`(?i)\bfact_write\s*\(`)
)

// tellsBy are the columns of toldBy the statements of sql write, "table.column",
// and fact_write where it calls it. A row written from another as a whole, or
// a SET built elsewhere, may write any.
func tellsBy(sql string) (out []string) {
	if calls.MatchString(sql) {
		out = append(out, "fact_write")
	}
	for _, at := range writeOf.FindAllStringSubmatchIndex(sql, -1) {
		from, table := sql[at[0]:], sql[at[4]:at[5]]
		for _, column := range toldBy[table] {
			var writes bool
			if strings.EqualFold(from[:1], "I") {
				m := columnsOf.FindStringSubmatch(from)
				writes = m == nil || slices.ContainsFunc(strings.Split(m[1], ","), func(c string) bool { return strings.TrimSpace(c) == column })
			} else if m := setOf.FindStringSubmatch(from); m != nil {
				writes = strings.Contains(m[1], "‹") || regexp.MustCompile(`(^|,)\s*`+column+`\s*=`).MatchString(m[1])
			}
			if writes {
				out = append(out, strings.TrimPrefix(table, "com_nalet_katalog_")+"."+column)
			}
		}
	}
	return out
}

// tellers are the declarations under root with such a statement, and what it
// writes.
func tellers(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for name, d := range declared(t, root) {
		by := map[string]bool{}
		for _, s := range d.texts {
			if !statement.MatchString(s.own) && !calls.MatchString(s.own) {
				continue
			}
			for _, c := range tellsBy(s.whole) {
				by[c] = true
			}
		}
		if len(by) > 0 {
			out[name] = strings.Join(slices.Sorted(maps.Keys(by)), " ")
		}
	}
	return out
}

// Every statement of the service that writes what an original, a version or a
// scan is told by is listed with it, and with what it tells.
func TestEveryStatementAnOtherFactIsToldByIsKnown(t *testing.T) {
	found := tellers(t, "../..")
	for _, name := range slices.Sorted(maps.Keys(found)) {
		listed, ok := otherStatements[name]
		if !ok {
			t.Errorf("%s writes %s and is not listed: say in otherStatements what it tells", name, found[name])
		} else if by, _, _ := strings.Cut(listed, ": "); by != found[name] {
			t.Errorf("%s writes %s and is listed with %s", name, found[name], by)
		}
	}
	for name := range otherStatements {
		if _, ok := found[name]; !ok {
			t.Errorf("%s is listed and writes nothing that is told", name)
		}
	}
}

// The reader sees such a statement in each form one is written in.
func TestTheOtherStatementsAreReadInTheFormsTheyAreWritten(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "x.go"), []byte("package x\n\nconst table = `com_nalet_katalog_itemsources`\n"+`
func deleted()  { q("UPDATE com_nalet_katalog_itemsources s SET state = 'deleted', error = NULL WHERE id = $1") }
func named()    { q("UPDATE " + table + " SET error = NULL, keptfor = $2") }
func with()     { q("WITH k AS (UPDATE com_nalet_katalog_itemsources SET keptfor = $1 WHERE true) UPDATE com_nalet_katalog_scanjobs SET status = 'done'") }
func inserted() { q("INSERT INTO com_nalet_katalog_itemversions (id, verifiedat) VALUES ($1, now())") }
func whole()    { q("INSERT INTO com_nalet_katalog_itemsources SELECT * FROM jsonb_populate_record(NULL::x, $1)") }
func built()    { q("UPDATE com_nalet_katalog_items SET " + columns() + " WHERE id = $1") }
func called()   { q("SELECT fact_write('catalog.original.settled', $1, NULL, $2)") }
func none()     { q("UPDATE com_nalet_katalog_itemsources SET error = 'x' WHERE state = 'present'"); q("SELECT state FROM com_nalet_katalog_itemsources") }
`), 0o644); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"x.go deleted": "itemsources.state", "x.go named": "itemsources.keptfor",
		"x.go with": "itemsources.keptfor scanjobs.status", "x.go inserted": "itemversions.verifiedat",
		"x.go whole": "itemsources.keptfor itemsources.state itemsources.supersededdecision", "x.go built": "items.retirehold",
		"x.go called": "fact_write"}
	if got := tellers(t, root); !maps.Equal(got, want) {
		t.Errorf("read: %v\nwant: %v", got, want)
	}
}
