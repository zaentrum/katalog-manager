package library

import (
	"encoding/json"
	"math"
	"slices"
	"strings"
	"testing"
)

// masterRows are what a title's master, made of another original, has less of
// than one it took the place of. The contract has no question for it: its own
// is asked of the version made of an original.
var masterRows = []contractRow{
	{"a master as good", "", ""},
	{"a master of another original's file", `package/sourceIds = ["` + wholeVersion + `"]` + "\n" + `version/sourceIds = ["` + wholeVersion + `"]`, ""},
	{"a longer master", "package/durationMs = 2000000\n" + top + "/durationMs = 2000000\n" + heard + "/durationMs = 2000000", ""},
	{"a master of half the film", "package/durationMs = 500000", "duration"},
	{"a master that says it is whole, its picture half as long", top + "/durationMs = 500000", "duration"},
	{"a master that says it is whole, its sound half as long", heard + "/durationMs = 500000", "duration"},
	{"a master whose picture is shorter by 540 ms", top + "/durationMs = 999460", ""},
	{"a master whose picture is shorter by 541 ms", top + "/durationMs = 999459", "duration"},
	{"a master whose picture has no segments", top + "/segments = 0", "duration"},
	{"a master whose picture says no length", "- " + top + "/durationMs", "duration"},
	{"a sound that ends early in both", `probe/streams/1/tags/DURATION = "00:15:00.000000000"` + "\n" + heard + "/durationMs = 900000", ""},
	{"an original nobody times", "- probe/format/duration\nsource/container/durationMs = null", "duration"},
	{"a narrower master", top + "/width = 1280", "maxVideoWidth"},
	{"a master in another range", top + `/videoRange = "PQ"`, "videoRange"},
	{"an original of two programmes", "probe/format/nb_programs = 2", "programs"},
	{"an original with a sound nobody can place", `probe/streams/1/codec_name = "dts"`, "losslessAudio"},
	{"an original with alpha", atFilm + `/pix_fmt = "yuva420p"`, "alpha"},
	{"an original with a crop", atFilm + `/side_data_list = [{"side_data_type": "Frame Cropping"}]`, "pictureMetadata"},
	{"an original with HDR10+", scanned + "/hdr10plus = true", "hdr10Plus"},
	{"an original with a chapter the version hasn't", `probe/chapters = [{"id": 0, "start_time": "0.000000", "end_time": "10.000000"}]`, "chapters"},
	{"an original with a hidden chapter", scanned + "/chapters = 1", "chapters"},
	{"a master of two pictures fewer", top + "/pictures = 24998", ""},
	{"a master of three pictures fewer", top + "/pictures = 24997", "pictures"},
	{"a longer master, of more pictures", top + "/durationMs = 2000000\n" + top + "/pictures = 50000", ""},
	{"a master that says no number of pictures", "- " + top + "/pictures", "pictures"},
	{"a master whose sound starts elsewhere", heard + "/startMs = 1000", ""},
	{"a master whose sound says no start", "- " + heard + "/startMs", "soundStart"},
	{"a master whose picture says no start", top + "/startMs = null", "soundStart"},
	{"a master of fewer colours", atFilm + `/pix_fmt = "yuv422p"`, "chroma"},
	{"a master at the average of a rate that goes up", atFilm + `/r_frame_rate = "50/1"`, "frameRate"},
	{"no package", "package = null", "package"},
	{"a time nobody reads", `probe/format/duration = "1_000.0"`, "records"},
}

func TestAMasterThatHasLessKeepsTheOriginalItReplaced(t *testing.T) {
	for _, r := range masterRows {
		b, err := json.Marshal(r.changed(t))
		if err != nil {
			t.Fatal(err)
		}
		d, err := DecodeDoc(b)
		if err != nil {
			t.Fatal(err)
		}
		got := contractAgainstMaster(pyGet(d, "version"), pyGet(d, "source"), pyGet(d, "probe"), pyGet(d, "package"),
			[]any{pyGet(d, "package")}, nil)
		want := strings.Fields(r.keeps)
		if len(want) == 0 && len(got) > 0 {
			t.Errorf("%s: kept for %v; want it let go", r.is, got)
		}
		for _, k := range want {
			if _, has := got[k]; !has {
				t.Errorf("%s: kept for %v; want it kept for %s", r.is, got, k)
			}
		}
		for k := range got {
			if NeverAccepted(k) && !slices.Contains(want, k) {
				t.Errorf("%s: kept for %s, which is not the master's to answer", r.is, k)
			}
		}
	}
	// no sound to go by: the picture's length alone
	if why := masterShort(Doc{}, &originalLengths{picture: math.MaxFloat64}); why == "" {
		t.Error("a master without a picture is as long as any original")
	}
}
