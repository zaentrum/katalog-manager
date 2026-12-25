package library

import (
	"encoding/json"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
)

// Of two packages that prove the same file whole frames, one counting 25006
// pictures and one 25000, the most is what the title's package is held to:
// in either order the original is kept for pictures.
func TestTheMostPicturesOfTwoPackagesKeep(t *testing.T) {
	w := wholeRecords(t, wholeSource, 0, "", "")
	more := wholeRecords(t, wholeSource, 0, "", "")
	more.verified(t)["frames"], more.verified(t)["packets"] = json.Number("25006"), json.Number("25006")
	read := func(v any) any {
		d, err := DecodeDoc(librarytest.JSON(t, map[string]any{"v": v}))
		if err != nil {
			t.Fatal(err)
		}
		return pyGet(d, "v")
	}
	pkg, other := read(w.Package), read(more.Package)
	for name, packages := range map[string][]any{"25006 first": {other, pkg}, "25000 first": {pkg, other}} {
		got := VersionGate(VersionGateOf{Version: read(w.Version), Sources: []any{read(w.Source)}, Package: pkg, Packages: packages,
			Probes: []any{read(w.Probe)}, Reads: [][]any{{}}})
		if _, kept := got["pictures"]; !kept {
			t.Errorf("%s: %v; want it kept for pictures", name, got)
		}
	}
	got := VersionGate(VersionGateOf{Version: read(w.Version), Sources: []any{read(w.Source)}, Package: pkg, Packages: []any{pkg},
		Probes: []any{read(w.Probe)}, Reads: [][]any{{}}})
	if len(got) != 0 {
		t.Errorf("one package of 25000: %v; want it let go", got)
	}
}
