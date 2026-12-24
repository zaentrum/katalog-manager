package library

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// The contract's deletion check and its port, side by side: the schemas'
// tools/libv2_records.py is vendored in testdata/contract/tools, its sha256
// in SHA256SUMS beside it.
const (
	recordLogicFile = contractDir + "/tools/libv2_records.py"
	gateVectors     = contractDir + "/gate-vectors.jsonl.gz"
	gateChanges     = contractDir + "/gate-changes.py"
)

// The port is of the record logic that is vendored: its number, the form of
// its scan and its closed lists (its plan's numbers: TestTheWindowPlanIsOne).
// A vendored file of another logic fails here until the port follows it.
func TestThePortIsTheContracts(t *testing.T) {
	contractFiles(t)
	b, err := os.ReadFile(recordLogicFile)
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	number := regexp.MustCompile(`(?m)^LIBV2_RECORDS = (\d+)`).FindStringSubmatch(text)
	if number == nil || number[1] != strconv.Itoa(RecordLogic) {
		t.Errorf("the vendored record logic is %v, and the port is of %d: follow what changed in the deletion check, "+
			"then raise RecordLogic", number, RecordLogic)
	}
	py := contractPython(t)
	said, err := exec.Command(py, "-I", "-B", "-c", `import importlib.util, json, sys
s = importlib.util.spec_from_file_location("rec", sys.argv[1]); m = importlib.util.module_from_spec(s); s.loader.exec_module(m)
as_list = lambda v: sorted(v) if isinstance(v, (set, frozenset, dict)) else list(v)
print(json.dumps({k: as_list(getattr(m, k)) for k in sys.argv[2:]} | {"form": m.CAPTION_SCAN["form"]}))`,
		recordLogicFile, "NEVER_ACCEPTED", "CARRIED_KEYS", "LOSS_FLAGS", "LOSS_COUNTS", "LOSS_LANGUAGES", "ENCODERS", "CONTAINERS",
		"VIDEO_CODECS", "SUBTITLE_CODECS", "DATA_CODECS", "DATA_TAGS", "CAPTION_CODECS", "CAPTION_TAGS").CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, said)
	}
	var of map[string]json.RawMessage
	if err := json.Unmarshal(said, &of); err != nil {
		t.Fatalf("%v: %s", err, said)
	}
	if string(of["form"]) != strconv.Itoa(ScanForm) {
		t.Errorf("the plan's scan has form %s, the port's %d", of["form"], ScanForm)
	}
	for name, mine := range map[string][]string{"NEVER_ACCEPTED": contractNever, "CARRIED_KEYS": contractCarried, "LOSS_FLAGS": lossFlags,
		"LOSS_COUNTS": lossCounts, "LOSS_LANGUAGES": lossLanguages, "ENCODERS": TranscoderEncoders, "CONTAINERS": CaptionContainers,
		"VIDEO_CODECS": CaptionCodecs, "SUBTITLE_CODECS": SubtitleCodecs, "DATA_CODECS": DataCodecs, "DATA_TAGS": DataTags,
		"CAPTION_CODECS": CaptionStreamCodecs, "CAPTION_TAGS": CaptionStreamTags} {
		var theirs []string
		if err := json.Unmarshal(of[name], &theirs); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		a, b := slices.Clone(mine), slices.Clone(theirs)
		sort.Strings(a)
		sort.Strings(b)
		if !slices.Equal(a, b) {
			t.Errorf("%s: the port has %v, the record logic %v", name, a, b)
		}
	}
}

// contractPython is the python3 the record logic runs in: CI has one.
func contractPython(t *testing.T) string {
	t.Helper()
	py, err := exec.LookPath("python3")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("the comparison with the contract needs python3, which CI has: none is on the PATH")
		}
		t.Skip("no python3 on the PATH: the port is not held to the record logic")
	}
	return py
}

// comparedPort is what a comparison of the port with the record logic found.
type comparedPort struct {
	asked, held int
	keys        map[string]int // how often the record logic held each key, its stream left out
	raised      int            // questions the record logic raised at: kept by the port
	apart       map[string]int // questions the port alone couldn't read, by why
	wrong       []string
	loose       int // of the wrong ones, those the port let more go
}

func (c *comparedPort) add(o *comparedPort) {
	c.asked, c.held, c.raised, c.loose = c.asked+o.asked, c.held+o.held, c.raised+o.raised, c.loose+o.loose
	c.wrong = append(c.wrong, o.wrong...)
	for k, n := range o.keys {
		c.keys[k] += n
	}
	for k, n := range o.apart {
		c.apart[k] += n
	}
}

// comparePort asks the port each question of the lines r (gate-vectors.py,
// gate-changes.py) and holds its answer to the record logic's: the same keys,
// each with the same reason, word for word. Two kinds of answer may differ,
// and both keep the original: where the record logic raises, the port holds
// it, for whoever asks it keeps on an error; and where the port meets a time
// only Python's float() reads (portOnlyReads), which it takes for one it
// can't read.
func comparePort(t *testing.T, r io.Reader) *comparedPort {
	out := &comparedPort{keys: map[string]int{}, apart: map[string]int{}}
	var docs []any
	wrong := func(loose bool, format string, args ...any) {
		if loose {
			out.loose++
		}
		out.wrong = append(out.wrong, fmt.Sprintf(format, args...))
	}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		line, err := DecodeDoc(sc.Bytes())
		if err != nil {
			t.Errorf("a line that can't be read: %v: %.200s", err, sc.Text())
			return out
		}
		if d, has := line.Get("doc"); has {
			docs = append(docs, d)
			continue
		}
		take := func(v any) any {
			if d, ok := v.(Doc); ok {
				return pyGet(d, "is")
			}
			n, _ := contractCount(v)
			return docs[n]
		}
		all := func(v any) []any {
			var list []any
			for _, x := range pyList(v) {
				list = append(list, take(x))
			}
			return list
		}
		if q, has := line.Get("standing"); has {
			of := pyList(q)
			marker, isMarker := of[1].(string)
			record, isRecord := of[2].(string)
			sums, isSums := of[3].(string)
			out.asked++
			m, s := &marker, &sums
			if !isMarker {
				m = nil
			}
			if !isSums {
				s = nil
			}
			want, _ := pyGet(line, "says").(string)
			if got := PackageStanding(take(of[0]), m, record, s); got != want || !isRecord && of[2] != nil {
				wrong(got == "" && want != "", "what stands of %v: %q; want %q", pyRepr(of[1:]), got, want)
			}
			continue
		}
		q, has := line.Get("gate")
		if !has {
			continue
		}
		of := pyList(q)
		ask := VersionGateOf{Version: take(of[0]), Sources: all(of[1]), Package: take(of[2]), Packages: all(of[4]), Probes: all(of[5])}
		ask.Standing, _ = of[3].(string)
		for _, x := range pyList(of[6]) {
			if _, isList := x.([]any); isList {
				ask.Reads = append(ask.Reads, all(x))
			} else {
				// no list of reads: one that can't be read, as the record logic takes it
				ask.Reads = append(ask.Reads, []any{nil})
			}
		}
		out.asked++
		got := VersionGate(ask)
		name, _ := pyGet(line, "is").(string)
		if text, raised := pyGet(line, "says").(string); raised {
			out.raised++
			if got["closedCaptions"] == "" || got["interlaced"] == "" {
				wrong(true, "%s: the record logic %s, and the port keeps it for %v", name, text, got)
			}
			continue
		}
		want := map[string]string{}
		for _, f := range pyDict(pyGet(line, "says")) {
			want[f.Key], _ = f.Value.(string)
			kind, _, _ := strings.Cut(f.Key, ":")
			out.keys[kind]++
		}
		if len(want) > 0 {
			out.held++
		}
		if why := got["closedCaptions"]; strings.HasPrefix(why, portOnlyReads) {
			out.apart[why]++
			continue
		}
		var lines []string
		loose := false
		for k, why := range want {
			if mine, has := got[k]; !has {
				loose = true
				lines = append(lines, fmt.Sprintf("lets go of %s (%s)", k, why))
			} else if mine != why {
				lines = append(lines, fmt.Sprintf("%s: says %q, want %q", k, mine, why))
			}
		}
		for k, why := range got {
			if _, has := want[k]; !has {
				lines = append(lines, fmt.Sprintf("holds %s (%s)", k, why))
			}
		}
		if len(lines) > 0 {
			sort.Strings(lines)
			wrong(loose, "%s: %s", name, strings.Join(lines, "; "))
		}
	}
	if err := sc.Err(); err != nil {
		t.Error(err)
	}
	return out
}

// portOnlyReads begins the one reason the port gives and the record logic
// doesn't: a time written with an underscore between its digits, or in the
// digits of another script, which no probe writes and Python's float() reads.
const portOnlyReads = "a record can't be read: a time is written "

// say fails t for each answer that is wrong, the first few in full.
func (c *comparedPort) say(t *testing.T) {
	t.Helper()
	t.Logf("%d questions, %d of them held, %d the record logic raised at; of times the port alone doesn't read: %v; held by key: %v",
		c.asked, c.held, c.raised, c.apart, c.keys)
	for i, w := range c.wrong {
		if i == 40 {
			break
		}
		t.Errorf("%.700s", w)
	}
	if len(c.wrong) > 0 {
		t.Errorf("%d answers of %d are not the record logic's, %d of them let go of what it keeps", len(c.wrong), c.asked, c.loose)
	}
}

// The port answers every question the schemas' own tests ask of the check as
// the record logic does, keys and reasons (gate-vectors.py wrote them, of
// the vendored logic).
func TestThePortAnswersTheContractsOwnVectors(t *testing.T) {
	contractFiles(t)
	f, err := os.Open(gateVectors)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(z)
	if err != nil {
		t.Fatal(err)
	}
	first, rest, _ := strings.Cut(string(b), "\n")
	if want := fmt.Sprintf(`{"logic": %d, "form": %d}`, RecordLogic, ScanForm); first != want {
		t.Fatalf("the vectors are of %s, the port of %s: write them again (gate-vectors.py)", first, want)
	}
	c := comparePort(t, strings.NewReader(rest))
	c.say(t)
	if c.asked < vectorsLeast {
		t.Errorf("%d questions; want %d at least", c.asked, vectorsLeast)
	}
}

// vectorsLeast and changesLeast are how many questions there are at least:
// fewer compare fewer.
const (
	vectorsLeast = 1040
	changesLeast = 340000
)

// contractKeys are all keys the check gives, a stream's index and a language
// left out.
var contractKeys = slices.Concat(contractNever, lossFlags[:len(lossFlags)-1], lossCounts, lossLanguages, []string{"frameRate",
	"maxVideoWidth", "videoRange", "hdr10Plus", "chapters", "pictureMetadata", "alpha", "chroma", "programs", "audioTrack",
	"audioChannels", "subtitleTrack", "subtitleCues", "styledSubtitle", "font", "attachment", "dataStream"})

// The port answers as the record logic where the titles its tests let go, and
// some they keep, are changed in one place, and in two: every place of every
// record left out, null, of another type, a little more or less, at the edges
// of a count, or saying what another record says there (gate-changes.py,
// which asks the vendored logic); and of titles made of these, with more
// scans, qualities and sounds, and their numbers at the edges of what the
// check allows. KATALOG_TEST_GATE_CHANGES sets how many values a place of a
// title but the first takes, how many changes of two places there are, and how
// many titles are made ("3 100000 100000").
func TestThePortAnswersAsTheContract(t *testing.T) {
	contractFiles(t)
	py := contractPython(t)
	many := []string{"1", "20000", "30000"}
	if n := strings.Fields(os.Getenv("KATALOG_TEST_GATE_CHANGES")); len(n) == 3 {
		many = n
	}
	const shards = 3
	all := &comparedPort{keys: map[string]int{}, apart: map[string]int{}}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for shard := range shards {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmd := exec.Command(py, "-I", "-B", filepath.FromSlash(gateChanges), gateVectors, many[0], many[1], many[2], strconv.Itoa(shard), strconv.Itoa(shards))
			var said strings.Builder
			cmd.Stderr = &said
			pipe, err := cmd.StdoutPipe()
			if err == nil {
				err = cmd.Start()
			}
			if err != nil {
				t.Error(err)
				return
			}
			c := comparePort(t, pipe)
			_, _ = io.Copy(io.Discard, pipe)
			if err := cmd.Wait(); err != nil {
				t.Errorf("gate-changes.py: %v: %s", err, said.String())
			}
			mu.Lock()
			defer mu.Unlock()
			all.add(c)
		}()
	}
	wg.Wait()
	all.say(t)
	if all.asked < changesLeast {
		t.Errorf("%d questions; want %d at least", all.asked, changesLeast)
	}
	for _, k := range contractKeys {
		if all.keys[k] == 0 {
			t.Errorf("no question is held for %s: nothing compares it", k)
		}
	}
}
