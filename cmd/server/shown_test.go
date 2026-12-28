package main

import (
	"fmt"
	"strings"
	"testing"
)

// An error leaves the GraphQL endpoint with the files it names written as a
// storage and the path within it (K.C39). The library refuses a text where it
// wants a number, and says the text.
func TestK_C39_AnErrorLeavesWithoutTheContainersPaths(t *testing.T) {
	in := newInstance(t)
	path := in.cfg.LibraryVolumes["archive"] + "/films/x.mkv"
	_, _, errs := in.limited(t, "/query", in.iss.Admin(t), fmt.Sprintf(`{ scanJobs(limit: %q) { id } }`, path), nil)
	said := strings.Join(errs, "\n")
	if !strings.Contains(said, "archive:/films/x.mkv") || strings.Contains(said, in.cfg.LibraryVolumes["archive"]) {
		t.Errorf("the errors: %q", said)
	}
}
