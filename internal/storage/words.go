package storage

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"
)

// The refusals of what is asked of storages, and why something waits for one
// (the specification's section Words).
const (
	RefusedNotFound      = "NOT_FOUND"
	RefusedVolumeUnknown = "VOLUME_UNKNOWN"
	RefusedLayoutLegacy  = "LAYOUT_LEGACY"
	RefusedInUse         = "STORAGE_IN_USE"
	RefusedMarked        = "STORAGE_MARKED"
	RefusedUnfit         = "STORAGE_UNFIT"
	RefusedHoldsTitles   = "STORAGE_HOLDS_TITLES"
	RefusedAway          = "STORAGE_AWAY"
	RefusedOther         = "STORAGE_OTHER"
	RefusedFull          = "STORAGE_FULL"
	RefusedPassesOn      = "STORAGE_PASSES_ON"
	RefusedUnavailable   = "UNAVAILABLE"
	RefusedBadInput      = "BAD_INPUT"
	// How a file is named to the other services: a name that is none, and a
	// file that has none.
	RefusedFileName = "FILE_NAME"
	RefusedNoVolume = "NO_VOLUME"

	WaitsNoRoom = "no-room"
	WaitsAway   = "storage-away"
)

// Refused is what was asked refused: its code, its sentence and the status a
// REST route answers it with.
type Refused struct {
	Status        int
	Code, Message string
}

func (e *Refused) Error() string { return e.Message }

// Extensions are the GraphQL error's extensions: its code.
func (e *Refused) Extensions() map[string]any { return map[string]any{"code": e.Code} }

// Refuse is the refusal of the code, with its sentence.
func Refuse(code string) *Refused {
	r := sentences[code]
	return &Refused{Status: r.status, Code: code, Message: r.text}
}

var sentences = map[string]struct {
	status int
	text   string
}{
	RefusedVolumeUnknown: {http.StatusBadRequest, "No volume with this name is mounted."},
	RefusedFileName: {http.StatusBadRequest,
		"A file is named by its volume and a path: “media:/.work/incoming/film.mkv”."},
	// Nothing is wrong with what was asked, nor with the title: a worker asks
	// again for a while and marks nothing.
	RefusedNoVolume:     {http.StatusInternalServerError, "This file lies on no volume the catalog has mounted."},
	RefusedLayoutLegacy: {http.StatusConflict, "Storages need the library layout v2."},
	RefusedInUse:        {http.StatusConflict, "The volume holds a library's folder or files of titles."},
	RefusedMarked:       {http.StatusConflict, "The volume is a storage of another platform."},
	RefusedUnavailable:  {http.StatusServiceUnavailable, "The catalog's storages can't be changed until its database is updated."},
}

// unfit is the end of STORAGE_UNFIT's sentence, by an Unfit's Why.
var unfit = map[string]string{
	CantWrite:  "it can't be written to.",
	CantRename: "a file can't be renamed on it.",
	NoCapitals: "it doesn't tell capitals from small letters.",
}

// RefuseUnfit refuses a volume that can't be a storage, by an Unfit's Why.
func RefuseUnfit(why string) *Refused {
	return &Refused{http.StatusBadRequest, RefusedUnfit, "The volume can't be a storage: " + unfit[why]}
}

// RefuseHolds refuses to take out a storage that n titles lie on.
func RefuseHolds(n int) *Refused {
	text := fmt.Sprintf("%d titles lie on this storage.", n)
	if n == 1 {
		text = "1 title lies on this storage."
	}
	return &Refused{http.StatusConflict, RefusedHoldsTitles, text}
}

// RefuseOnTheWay is RefuseHolds of a storage no title lies on, and n go to.
func RefuseOnTheWay(n int) *Refused {
	text := fmt.Sprintf("%d titles are on their way to this storage.", n)
	if n == 1 {
		text = "1 title is on its way to this storage."
	}
	return &Refused{http.StatusConflict, RefusedHoldsTitles, text}
}

// RefuseFull refuses to move a title to the storage of the name, which could not
// hold it were it empty.
func RefuseFull(name string) *Refused {
	return &Refused{http.StatusConflict, RefusedFull, fmt.Sprintf("The storage “%s” has no room for this title.", name)}
}

// RefusePassesOn refuses what the storage of the name is asked for while its finished
// titles go to the storage to: to take titles that would go on from there, and that
// storage to pass its own on.
func RefusePassesOn(name, to string) *Refused {
	return &Refused{http.StatusConflict, RefusedPassesOn, fmt.Sprintf("The storage “%s” passes its finished titles on to “%s”.", name, to)}
}

// RefuseAway refuses what would change something on the storage of the name,
// which is away; without a name, or with that of one this process does not know,
// on the storage of a title.
func RefuseAway(name string) *Refused {
	text := "The storage of this title is away."
	if name != "" && name != unknown.Name {
		text = fmt.Sprintf("The storage “%s” is away. Nothing was changed.", name)
	}
	return &Refused{http.StatusServiceUnavailable, RefusedAway, text}
}

// RefuseAwayLeft is RefuseAway of a file that replaces another and may have been
// given its name path already.
func RefuseAwayLeft(name, path string) *Refused {
	r := RefuseAway(name)
	r.Message = strings.TrimSuffix(r.Message, " Nothing was changed.") +
		fmt.Sprintf(" The title keeps its file. The new file may lie at “%s” too.", path)
	return r
}

// RefuseOther refuses a file for a title of the storage of the name that lies
// on another: folder is where it has to be, and folderName its name,
// volume:/path, said after it (L.C41); "" for a folder that has none. An addon
// reads the folder out of the first two sentences, which stay as they are.
func RefuseOther(name, folder, folderName string) *Refused {
	text := fmt.Sprintf("This title is kept on the storage “%s”. Put the file into its folder “%s”.", name, folder)
	if folderName != "" {
		text += fmt.Sprintf(" Its name is “%s”.", folderName)
	}
	return &Refused{http.StatusConflict, RefusedOther, text}
}

var saidTwice = regexp.MustCompile(`“([^“”]*)”\. Its name is “([^“”]*)”\.`)

// SaidOnce leaves out of a sentence the name RefuseOther says after a folder
// that is said by that name itself, as one whose paths are written as names is.
func SaidOnce(text string) string {
	return saidTwice.ReplaceAllStringFunc(text, func(said string) string {
		if m := saidTwice.FindStringSubmatch(said); m[1] == m[2] {
			return "“" + m[1] + "”."
		}
		return said
	})
}
