package library

import (
	"fmt"
	"math"
	"math/big"
	"slices"
	"strings"
)

// What a package says of its own content in numbers, held to what the reads
// of its originals counted, as the contract's deletion check compares them:
// where each sound starts against the picture (soundStart), how many pictures
// the top rendition has (pictures), and how many lines each subtitle has
// (subtitleCues). A number neither side gives is one not known.

const (
	// soundApartMS is how many milliseconds a sound may start earlier or later
	// than in its original, against the picture, by each reading of each scan
	// (SOUND_APART_MS).
	soundApartMS = 50
	// pictureEnds is how many pictures the top rendition may have fewer, or
	// more, than each original (PICTURE_ENDS).
	pictureEnds = 2
	// emptyCues is how many cues of a subtitle of text may have none left, or
	// emptyShare of them (EMPTY_CUES, EMPTY_SHARE).
	emptyCues  = 2
	emptyShare = 0.02
)

// contractWhole is the record logic's gate_whole: v where it is a whole
// number of either sign a signed 64-bit one holds, but the least of them.
func contractWhole(v any) (int64, bool) {
	n, ok := contractInt(v)
	if !ok || !n.IsInt64() || n.Int64() == math.MinInt64 {
		return 0, false
	}
	return n.Int64(), true
}

// startTold is when a stream of an original starts, by a scan of its packets:
// the time of its first packet and how long the samples are its codec put in
// front, in seconds, each only where the scan tells it.
type startTold struct{ at, priming *float64 }

// contractStartsTold is the record logic's starts_told: what each scan of an
// original's packets that tells none (told) says of its starts, by the index
// of the stream; nil where there is no such scan.
func contractStartsTold(told []Doc) []map[int64]startTold {
	var out []map[int64]startTold
	for _, scan := range told {
		of := map[int64]startTold{}
		for _, x := range pyDictsOf(pyGet(scan, "starts")) {
			var s startTold
			if at, ok := contractNumber(pyGet(x, "at")); ok {
				s.at = &at
			}
			if priming, ok := contractNumber(pyGet(x, "priming")); ok {
				s.priming = &priming
			}
			of[indexOf(x, "index")] = s
		}
		out = append(out, of)
	}
	return out
}

// linesTold are how many lines or pictures each subtitle stream of an
// original holds, by its index: nil of one a scan can't count. The map is nil
// where no scan of its packets tells that it has no captions.
type linesTold map[int64]*int64

// contractLinesTold is the record logic's lines_told: the most of every scan.
func contractLinesTold(told []Doc) linesTold {
	if len(told) == 0 {
		return nil
	}
	out := linesTold{}
	for _, scan := range told {
		for _, x := range pyDictsOf(pyGet(scan, "subtitles")) {
			i := indexOf(x, "index")
			events, ok := contractCount(pyGet(x, "events"))
			had, seen := out[i]
			switch {
			case !ok:
				out[i] = nil
			case !seen:
				out[i] = &events
			case had != nil && events > *had:
				out[i] = &events
			}
		}
	}
	return out
}

// streamsOfKind are the streams of a probe of the kind kind.
func streamsOfKind(probe any, kind string) []Doc {
	return slices.DeleteFunc(pyDictsOf(pyGet(pyDict(probe), "streams")), func(st Doc) bool { return pyGet(st, "codec_type") != kind })
}

// contractSoundShifted is the record logic's sound_shifted: why a sound of a
// package is not known to start where it does in its original, "" where it is;
// starts is what the scans of the first original say (contractStartsTold).
func contractSoundShifted(probes []any, pkg Doc, starts []map[int64]startTold) string {
	for n, p := range probes {
		if n > 0 && len(streamsOfKind(p, "audio")) > 0 {
			return "it is made of several originals, and nothing says where the sound of a later one starts in it"
		}
	}
	if len(probes) == 0 {
		return ""
	}
	film := contractFilmOf(probes[0])
	if film == nil {
		return ""
	}
	shownV := pyGet(topRendition(pkg), "startMs")
	shown, okShown := contractWhole(shownV)
	for _, st := range streamsOfKind(probes[0], "audio") {
		i := indexOf(st, "index")
		for _, a := range soundRenditions(pkg) {
			if i == noIndex || indexOf(a, "sourceStreamIndex") != i {
				continue
			}
			start, ok := contractWhole(pyGet(a, "startMs"))
			if !ok || !okShown {
				return fmt.Sprintf("its package does not say where its picture and its sound %d start (startMs %s and %s)", i,
					pyRepr(shownV), pyRepr(pyGet(a, "startMs")))
			}
			for _, told := range starts {
				picture, sound := told[indexOf(film, "index")], told[i]
				if picture.at == nil || sound.at == nil || sound.priming == nil {
					return fmt.Sprintf("where sound %d starts in the original, or its picture, is not told by the scan of its packets", i)
				}
				if why := contractApart(i, start, shown, *picture.at, *sound.at, *sound.priming); why != "" {
					return why
				}
			}
		}
	}
	return ""
}

// contractApart is why the sound i of a package, which starts at start
// against its picture at shown (ms), is not in step with its original's, which
// starts at sound with priming in front of it against the picture at picture
// (s), "" where it is: by the reading that counts the priming and by the one
// that doesn't, both.
func contractApart(i, start, shown int64, picture, sound, priming float64) string {
	between, _ := new(big.Float).SetInt(new(big.Int).Sub(big.NewInt(start), big.NewInt(shown))).Float64()
	apart := between - pyRound3((sound-picture)*1000)
	skipped := between - pyRound3((sound+priming-picture)*1000)
	how := "heard"
	if math.Abs(skipped) > math.Abs(apart) {
		apart = skipped
		if priming != 0 {
			how = "left out"
		}
	}
	if math.Abs(apart) <= soundApartMS {
		return ""
	}
	way, front := "earlier", ""
	if apart > 0 {
		way = "later"
	}
	if priming != 0 {
		front = fmt.Sprintf(", where the %s ms its codec put in front of it are %s", noDecimals(priming*1000), how)
	}
	return fmt.Sprintf("sound %d starts %s ms %s against the picture than in the original%s", i, noDecimals(math.Abs(apart)), way, front)
}

// noDecimals is a number as an f-string's :.0f writes it.
func noDecimals(x float64) string {
	if math.IsInf(x, 0) {
		return strings.TrimPrefix(strings.ToLower(fmt.Sprintf("%f", x)), "+")
	}
	return fmt.Sprintf("%.0f", x)
}

// contractPicturesRead is how many pictures the read-throughs of an original
// counted that a decoder gives, all but its leading ones, the most of the
// packages that prove it whole frames (contractFramesProven), and whether one
// did.
func contractPicturesRead(packages []any, plan *contractPlan) (int64, bool) {
	counted, read := int64(0), false
	for _, k := range packages {
		if !contractFramesProven(k, plan) {
			continue
		}
		v := pyDict(pyGet(pyDict(pyGet(pyDict(k), "scan")), "verified"))
		packets, ok1 := contractCount(pyGet(v, "packets"))
		leading, ok2 := contractCount(pyGet(v, "leading"))
		if !ok1 || !ok2 {
			pyRaise("a read-through that proves whole frames counts no pictures")
		}
		counted, read = max(counted, packets-leading), true
	}
	return counted, read
}

// contractPicturesLost is the record logic's pictures_lost: why the top video
// rendition of a package is not known to have every picture of its originals,
// "" where it is, or where no read-through counted theirs (interlaced keeps
// the original then).
func contractPicturesLost(records, probes []any, pkg Doc, packages []any) string {
	top := topRendition(pkg)
	has, ok := contractCount(pyGet(top, "pictures"))
	if !ok {
		return "its package does not say how many pictures its top video rendition has (pictures " + pyRepr(pyGet(top, "pictures")) + ")"
	}
	rate, okRate := contractRateOf(pyGet(top, "frameRate"))
	had, least, lasts := *pyWhole(0), *pyWhole(0), 0.0
	for i := range min(len(records), len(probes)) {
		plan := contractPlanOfRecord(pyDict(records[i]), probes[i])
		counted, read := contractPicturesRead(packages, plan)
		if !read {
			return ""
		}
		kept := *pyWhole(counted)
		if share := rate * plan.step; okRate && share < 1-rateSlack {
			kept = kept.times(pyNum{f: share})
		}
		had, least = had.add(*pyWhole(counted)), least.add(kept)
		of := contractLengthsOf(records[i], probes[i])
		if of == nil {
			pyRaise("how long an original read through is can't be told")
		}
		lasts += of.whole + contractTolerance(plan)
	}
	ends := int64(pictureEnds * len(records))
	most := had
	// a rate past what a number holds fills any length
	if filled := (pyNum{f: math.Min(lasts*rate, math.MaxFloat64)}); filled.over(had) {
		most = filled
	}
	if n := *pyWhole(has); least.plus(-ends).over(n) || n.over(most.plus(ends)) {
		return fmt.Sprintf("its top video rendition has %d pictures, the original %s", has, had.text())
	}
	return ""
}

// contractCuesShort is the record logic's cues_short: why a subtitle of a
// package, or its script (x), is not known to have the lines of the
// original's stream, "" where it is. text: it is one of text; read: the
// original's packets were read, had the lines they hold, nil where they
// weren't counted.
func contractCuesShort(x Doc, text, read bool, had *big.Int) string {
	cues, okCues := contractCount(pyGet(x, "cues"))
	empty, okEmpty := contractCount(pyGet(x, "emptyCues"))
	if read && had != nil && had.Sign() == 0 {
		return ""
	}
	if !okCues || (text && !okEmpty) {
		also := ""
		if text {
			also = ", emptyCues " + pyRepr(pyGet(x, "emptyCues"))
		}
		return "does not say how many lines it has (cues " + pyRepr(pyGet(x, "cues")) + also + ")"
	}
	switch {
	case !read:
		return ""
	case had == nil:
		return "can't be held to the original: no scan of its packets counted its lines"
	case big.NewInt(cues).Cmp(had) < 0:
		return fmt.Sprintf("has %d lines, the original %s", cues, had)
	case text && (cmpCount(empty, math.Max(emptyCues, float64(emptyShare*float64(cues)))) > 0 || empty >= cues):
		return fmt.Sprintf("has %d lines without text, of %d", empty, cues)
	}
	return ""
}

// contractCuesLost is the record logic's cues_lost: the subtitles of a package
// that are not known to have every line of their stream, {key: why}. ids are
// the originals' sourceIds, probes their probes and lines what the scans of
// their packets counted, one for each.
func contractCuesLost(ids, probes []any, pkg Doc, lines []linesTold) heldWhy {
	out, several := heldWhy{}, len(ids) > 1
	streams := make([][]Doc, len(probes))
	for n, p := range probes {
		streams[n] = streamsOfKind(p, "subtitle")
	}
	for n := range min(len(ids), len(streams)) {
		for _, st := range streams[n] {
			i, pictures := indexOf(st, "index"), contractSubtitleForm(pyGet(st, "codec_name")) == "image"
			of, same := contractRenditionsOf(st, pkg, ids[n], several)
			what, from := "subtitle", slices.DeleteFunc(same, func(x Doc) bool { return !contractAsForm(x, pictures) })
			if pyGet(contractProbeFacts(st), "styled") == true {
				if scripts := contractScriptsOf(of, ids[n], several); len(scripts) > 0 {
					what, from = "script", scripts
				}
			}
			var whys []string
			for _, x := range from {
				read, had := contractLinesOf(x, i, n, ids, streams, lines)
				whys = append(whys, contractCuesShort(x, !pictures, read, had))
			}
			if len(whys) == 0 || slices.Contains(whys, "") {
				continue
			}
			key := "subtitleCues:" + indexText(i)
			if several {
				key = "subtitleCues:" + pyFormat(ids[n]) + ":" + indexText(i)
			}
			out[key] = fmt.Sprintf("its %s of stream %s %s", what, indexText(i), whys[0])
		}
	}
	return out
}

// contractLinesOf are the lines the stream i holds of every original the
// rendition or script x is of, the original n among them: whether the packets
// of each were read, and how many they are in all, nil where one of them
// can't be counted.
func contractLinesOf(x Doc, i int64, n int, ids []any, streams [][]Doc, lines []linesTold) (read bool, had *big.Int) {
	named, had := pyList(pyGet(x, "sourceIds")), new(big.Int)
	for m, told := range lines {
		also := m < len(streams) && m < len(ids) && pyInList(ids[m], named) &&
			slices.ContainsFunc(streams[m], func(s Doc) bool { return indexOf(s, "index") == i })
		if m != n && !also {
			continue
		}
		if told == nil {
			return false, nil
		}
		read = true
		if events := told[i]; events != nil && had != nil {
			had.Add(had, big.NewInt(*events))
		} else {
			had = nil
		}
	}
	return read, had
}
