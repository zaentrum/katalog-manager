package library

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"path/filepath"
	"slices"
	"sort"

	"github.com/zaentrum/katalog-manager/internal/storage"
)

// The deletion check asked of the records as they lie in an item's folder,
// each read as the contract's validator reads it: what can't be read is
// missing, and keeps the original.

// recordsAsked is what the check is asked with of an original's own files.
type recordsAsked struct {
	record any // its source record, nil: none that can be read
	probe  any // the probe kept beside it, nil: none, or not the one its record was written of
}

// contractRecords are the source record and the probe of the source sid. The
// probe is the kept one only where its bytes are those the record names
// (probe.sha256): another one says nothing of the file.
func contractRecords(itemDir, sid string) recordsAsked {
	d, err := readWritten(filepath.Join(SourceDir(itemDir, sid), "source.json"), false)
	if err != nil {
		return recordsAsked{}
	}
	out := recordsAsked{record: d}
	path := filepath.Join(SourceDir(itemDir, sid), ProbeFile)
	b, err := storage.ReadFile(path)
	if err != nil || pyGet(d, "sourceId") != sid || contractSHA(pyGet(d, "probe"), "sha256") != "sha256:"+SHA256(b) {
		return out
	}
	if p, err := readWritten(path, false); err == nil {
		out.probe = p
	}
	return out
}

// contractPackages are the package records of every version of the title,
// finished or not, nil of one that is there and can't be read.
func contractPackages(itemDir string) []any {
	var out []any
	entries, err := storage.ReadDir(filepath.Join(itemDir, "versions"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return []any{nil}
	}
	for _, e := range entries {
		p := filepath.Join(itemDir, "versions", e.Name(), PackageFile)
		if _, err := storage.Lstat(p); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if d, err := readWritten(p, true); err == nil {
			out = append(out, d)
		} else {
			out = append(out, nil)
		}
	}
	return out
}

// contractStanding is what PackageStanding says of the package pkg of the
// version folder dir, by the files beside it.
func contractStanding(dir string, pkg any) string {
	sha := func(name string) *string {
		b, err := storage.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil
		}
		s := "sha256:" + SHA256(b)
		return &s
	}
	var marker *string
	if b, err := storage.ReadFile(filepath.Join(dir, CompleteFile)); err == nil {
		text := string(b)
		marker = &text
	}
	record := ""
	if s := sha(PackageFile); s != nil {
		record = *s
	}
	return PackageStanding(pkg, marker, record, sha(SumsFile))
}

// contractAsked is what the contract's deletion check says of the originals
// sourceIDs of the version versionID of the item folder itemDir: {key: why}.
// It is asked of the whole version, every original its record names, as its
// package is made of all of them; the catalog's read of an original counts
// where the gate is asked of it alone.
//
// Of a title's master made of another original (f.Master) no version stands
// for the original: the check says of it alone what no person's word lets
// go, as the validator asks of an original whose version is gone, and
// contractAgainstMaster what the master has less of.
func contractAsked(itemDir, versionID string, sourceIDs []string, f GateFacts) map[string]string {
	readsOf := func(sid string, probe any) []any {
		if f.CaptionsNotAsked || f.Captions == nil || len(sourceIDs) != 1 || sourceIDs[0] != sid {
			return nil
		}
		report := f.Captions.Report
		if report == nil && reportOfRead != nil {
			report = reportOfRead(f.Captions)
		}
		return []any{contractRead(report, probe)}
	}
	packages := contractPackages(itemDir)
	dir := VersionDir(itemDir, versionID)
	var version, pkg any
	if d, err := readWritten(filepath.Join(dir, VersionFile), true); err == nil {
		version = d
	}
	if d, err := readWritten(filepath.Join(dir, PackageFile), true); err == nil {
		pkg = d
	}
	if !f.Master {
		of := VersionGateOf{Version: version, Package: pkg, Standing: contractStanding(dir, pkg), Packages: packages}
		ids, _ := sourceIDList(pyDict(version))
		for _, sid := range sourceIDs {
			if !slices.Contains(ids, sid) {
				// one its version's record doesn't name: asked beside them, which
				// the check takes for no record of the version's
				ids = append(ids, sid)
			}
		}
		for _, sid := range ids {
			r := contractRecords(itemDir, sid)
			of.Sources, of.Probes = append(of.Sources, r.record), append(of.Probes, r.probe)
			of.Reads = append(of.Reads, readsOf(sid, r.probe))
		}
		return VersionGate(of)
	}
	out := heldWhy{}
	for _, sid := range sourceIDs {
		r := contractRecords(itemDir, sid)
		reads := readsOf(sid, r.probe)
		out.addAll(ContractAlone(sid, r.record, r.probe, packages, reads))
		out.addAll(contractAgainstMaster(version, r.record, r.probe, pkg, packages, reads))
	}
	return out
}

// ContractAlone is what the contract's check keeps an original for whatever
// package stands for it: of its record, its probe, the packages of its title
// and its reads alone, the keys no person's word lets go.
func ContractAlone(sid string, record, probe any, packages, reads []any) map[string]string {
	out := VersionGate(VersionGateOf{Version: Doc{{"sourceIds", []any{sid}}}, Sources: []any{record}, Probes: []any{probe},
		Packages: packages, Reads: [][]any{reads}})
	for k := range out {
		if !NeverAccepted(k) {
			delete(out, k)
		}
	}
	return out
}

// contractAgainstMaster is what the title's master, whose package pkg is made
// of another original, has less of than the original of record and probe, by
// the contract's functions: what the essences computed of both say, the
// picture, its light, the file, its chapters, and its length and its pictures,
// of which the master may have more. Which stream a track of the master was
// made of says nothing of this original's: its tracks are counted
// (TrackCounts), and of where its sounds start only whether the master says
// it. packages are the package records of every version of the title.
func contractAgainstMaster(version, record, probe, pkgV any, packages, reads []any) (lost map[string]string) {
	defer func() {
		if r := recover(); r != nil {
			x, ok := r.(raised)
			if !ok {
				panic(r)
			}
			lost = map[string]string{"records": "a record can't be read: " + x.why}
		}
	}()
	pkg, ok := pkgV.(Doc)
	if !ok {
		return map[string]string{"package": "it has no package, or one that can't be read"}
	}
	s := pyDict(record)
	streams, plan := pyGet(s, "streams"), contractPlanOfRecord(s, probe)
	essence := contractEssenceAsRead(contractSourceEssence(streams, pyGet(pyDict(probe), "chapters"), contractRecordOffList(s), plan),
		reads, plan)
	scans := []any{pyGet(contractPictureOf(streams), "captionScan")}
	for _, r := range reads {
		scans = append(scans, pyGet(pyDict(r), "scan"))
	}
	var told []Doc
	for _, x := range scans {
		if contractScanTellsNone(x, plan) {
			told = append(told, x.(Doc))
		}
	}
	held := heldWhy{}
	held.addAll(contractPictureLost(probe, pkg, contractFramesTold(told)))
	held.addAll(contractFileUnseen(probe))
	if why := contractLightLost(s, probe, plan, scans); why != "" {
		held.add("hdr10Plus", why)
	}
	for _, why := range []string{contractChaptersLost(version, []any{probe}), contractChaptersHidden(probe, told)} {
		if why != "" {
			held.add("chapters", why)
		}
	}
	if of := contractLengthsOf(s, probe); of == nil {
		held["duration"] = "how long the original is can't be told"
	} else if ms, ok := contractNumber(pyGet(pkg, "durationMs")); !ok || ms/1000 < longest(of)-of.slack {
		held["duration"] = fmt.Sprintf("the package says it is %s ms long, the original is %.3f s",
			pyRepr(pyGet(pkg, "durationMs")), of.whole)
	} else if why := masterShort(pkg, of); why != "" {
		held["duration"] = why
	}
	if why := masterFewer(pkg, plan, packages); why != "" {
		held["pictures"] = why
	}
	if why := masterStartsUntold(pkg); why != "" {
		held["soundStart"] = why
	}
	// what the master says of its own HDR10 metadata is of its own original
	own := Doc{{"hdr10Metadata", pyGet(essenceOf(pkg), "hdr10Metadata") == true}}
	out := map[string]string{}
	for k := range contractDeletionGate([]Doc{essence}, contractPackageEssence(pkg, own, nil), held) {
		if slices.Contains(masterAsked, k) || !NeverAccepted(k) {
			out[k] = held[k]
		}
	}
	return out
}

// masterAsked are the keys no person's word lets an original go by that a
// master made of another original is asked for. The rest are of the original
// alone (ContractAlone), or of a package made of it.
var masterAsked = []string{"duration", "pictures", "soundStart"}

// masterFewer is why the master's package pkg is not known to have as many
// pictures as the original of the plan plan, "" where it is, or where no
// read-through counted the original's (interlaced keeps it then). Picture
// counts are compared, whatever the rates: a master at a lower rate that has
// fewer is kept for them too, and one that is longer has more.
func masterFewer(pkg Doc, plan *contractPlan, packages []any) string {
	top := topRendition(pkg)
	had, read := contractPicturesRead(packages, plan)
	if has, ok := contractCount(pyGet(top, "pictures")); !ok {
		return "its package does not say how many pictures its top video rendition has (pictures " + pyRepr(pyGet(top, "pictures")) + ")"
	} else if read && has < had-pictureEnds {
		return fmt.Sprintf("its top video rendition has %d pictures, the original %d", has, had)
	}
	return ""
}

// masterStartsUntold is why the master's package pkg does not say where its
// picture and each of its sounds start, "" where it does.
func masterStartsUntold(pkg Doc) string {
	shown := pyGet(topRendition(pkg), "startMs")
	_, ok := contractWhole(shown)
	for _, a := range soundRenditions(pkg) {
		if _, okSound := contractWhole(pyGet(a, "startMs")); !ok || !okSound {
			return fmt.Sprintf("its package does not say where its picture and its sounds start (startMs %s and %s)", pyRepr(shown),
				pyRepr(pyGet(a, "startMs")))
		}
	}
	return ""
}

// masterShort is why the master's package pkg is shorter than the original of
// the lengths of by what its renditions say, "" where it isn't: its picture
// ends before the original's does, or a sound of it before every stream of the
// original.
func masterShort(pkg Doc, of *originalLengths) string {
	top, least := topRendition(pkg), of.picture
	if !contractRenditionLasts(top, least, math.Inf(1), of.slack) {
		return fmt.Sprintf("its top video rendition does not say that it lasts to the end (%s ms)", pyRepr(pyGet(top, "durationMs")))
	}
	for _, n := range of.sounds {
		least = math.Min(least, n)
	}
	for _, a := range soundRenditions(pkg) {
		if !contractRenditionLasts(a, least, math.Inf(1), of.slack) {
			return fmt.Sprintf("a rendition of a sound of it does not say that it lasts to the end (%s ms)", pyRepr(pyGet(a, "durationMs")))
		}
	}
	return ""
}

// longest is where the last of an original's picture and sounds ends.
func longest(of *originalLengths) float64 {
	most := of.picture
	for _, n := range of.sounds {
		most = math.Max(most, n)
	}
	return most
}

// contractBytes are the bytes ("sha256:<hex>") the scans the check went by read
// of the original sid of the item folder itemDir: its record's scan and the
// catalog's read's, each where it tells that there are no closed captions. ""
// where none does, or they read different ones.
func contractBytes(itemDir, sid string, f GateFacts) string {
	of := contractRecords(itemDir, sid)
	plan := contractPlanOfRecord(pyDict(of.record), of.probe)
	scans := []any{pyGet(contractPictureOf(pyGet(pyDict(of.record), "streams")), "captionScan")}
	if f.Captions != nil {
		scans = append(scans, pyGet(pyDict(contractRead(f.Captions.Report, of.probe)), "scan"))
	}
	sha := ""
	for _, x := range scans {
		if !contractScanTellsNone(x, plan) {
			continue
		}
		s := contractSHA(x, "sha256")
		if s == "" || sha != "" && s != sha {
			return ""
		}
		sha = s
	}
	return sha
}

// askDisk is contractDeletionProblems, which tests of the retire job whose
// packages are no whole ones leave out: the service asks it of every original
// (TestTheServiceAsksTheContractsCheck).
var askDisk = contractDeletionProblems

// contractLosses are the keys of a check's answer a person may accept, in
// order: what an original-deleted event names, all of them and no other.
func contractLosses(held map[string]string) []string {
	out := []string{}
	for k := range held {
		if !NeverAccepted(k) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}
