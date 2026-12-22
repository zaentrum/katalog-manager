package auth

import (
	"log"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// A person may be limited to some of the catalog's libraries: their access
// token carries the claim libraries, a list of library ids, and they are
// served the titles of those alone. A stream token chino-api mints for such a
// person carries the list too. A caller whose token carries no list sees every
// library; one whose claim is no list of library ids, or an empty one, sees
// none, so a claim gone wrong shows less, never more, and the service says so
// once.

// LibrariesClaim is the claim of an access token that limits its person to
// some libraries.
const LibrariesClaim = "libraries"

// streamLibrariesMark is the mark of a stream token's user part that carries
// the libraries of its person, "<subject>;libraries=<id>,<id>", before the
// marks for the height and the cap, as chino-api's auth.Signer mints it.
const streamLibrariesMark = ";" + LibrariesClaim + "="

var malformedLibraries sync.Once

// libraryID is a library's id as the catalog gives it (061_libraries.sql).
var libraryID = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// Libraries are the ids of the libraries p sees, from its token's libraries
// claim, or the ones its stream token carries, none of them for a list that is
// empty or no list of library ids; limited is false for a caller without one,
// and with the service's auth off: it sees every library.
func (p *Principal) Libraries() (ids []string, limited bool) {
	if p == nil {
		return nil, false
	}
	if p.Stream {
		return p.streamLibraries, p.streamLimited
	}
	v, ok := p.Claims[LibrariesClaim]
	if !ok {
		return nil, false
	}
	if ids, ok := libraryIDs(v); ok {
		return ids, true
	}
	malformedLibraries.Do(func() {
		log.Printf("auth: the %s claim of %s is no list of library ids (%T): it sees no library "+
			"(said once, of the first such caller)", LibrariesClaim, p.Subject, v)
	})
	return nil, true
}

// libraryIDs reads a claim's value, as JSON decodes it, as a list of library
// ids, at least one.
func libraryIDs(v any) ([]string, bool) {
	list, ok := v.([]any)
	if !ok || len(list) == 0 {
		return nil, false
	}
	ids := make([]string, len(list))
	for i, item := range list {
		id, ok := item.(string)
		if !ok || !libraryID.MatchString(id) {
			return nil, false
		}
		ids[i] = id
	}
	return ids, true
}

// splitLibraries takes the libraries out of the user part of a stream token:
// what is before their mark, and the ids; limited is false when it carries no
// such mark. A mark that names no library, holds anything but library ids, or
// stands twice, names none.
func splitLibraries(user string) (subject string, ids []string, limited bool) {
	i := strings.Index(user, streamLibrariesMark)
	if i < 0 {
		return user, nil, false
	}
	rest := user[i+len(streamLibrariesMark):]
	value, _, _ := strings.Cut(rest, ";")
	ids = strings.Split(value, ",")
	if strings.Contains(rest, streamLibrariesMark) || slices.ContainsFunc(ids, func(id string) bool { return !libraryID.MatchString(id) }) {
		ids = nil
	}
	return user[:i], ids, true
}
