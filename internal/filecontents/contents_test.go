package filecontents

import (
	"fmt"
	"testing"
)

func TestK_C43_APackagesPicture(t *testing.T) {
	for _, tc := range []struct{ video, essence, want string }{
		// the depth is the codec string's, whatever the essence says
		{`{"codec":"hvc1.1.6.L120.90","videoRange":"SDR","encoder":"x265","bitrateBps":2500000}`, `{"videoBitDepth":10}`,
			"HEVC 8 SDR 2500 false"},
		// a copy's bit rate is the original's, not said of the package
		{`{"codec":"hvc1.2.4.L120.90","videoRange":"PQ","encoder":"copy","bitrateBps":2500000}`, `{"videoBitDepth":8}`,
			"HEVC 10 HDR10 0 true"},
		{`{"codec":"avc1.640028","hdr":false,"bitrateBps":900000}`, `{}`, "H.264 8 SDR 900 false"},
		{`{"codec":"avc1.6e0028","hdr":true}`, `{}`, "H.264 10 HDR 0 false"},
		{`{"codec":"h264"}`, `{"videoBitDepth":8}`, "H.264 0  0 false"},
		{`{"codec":"dvh1.08.06","videoRange":"PQ"}`, `{"dolbyVision":true}`, "HEVC 10 Dolby Vision 0 false"},
	} {
		c, err := FromPackage([]byte(`{"renditions":{"video":[` + tc.video + `]},"essence":` + tc.essence + `}`))
		if err != nil {
			t.Fatal(err)
		}
		v := c.Video
		if got := fmt.Sprintf("%s %d %s %d %v", v.Codec, v.BitDepth, v.Range, v.BitrateKbps, v.Copied); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.video, got, tc.want)
		}
	}
}

func TestK_C43_APackagesTracks(t *testing.T) {
	c, err := FromPackage([]byte(`{"renditions":{"video":[],
		"audio":[{"codec":"mp4a.40.2","language":"und","channels":2,"default":true,"purpose":"main"}],
		"audioSurround":[{"codec":"ec-3","language":"eng","channels":6,"objectAudio":"atmos","purpose":"main"}]},
		"subtitles":[{"language":"eng","format":"webvtt","purpose":"dialogue","forced":true},
			{"language":"UND","format":"pgs"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := fmt.Sprint(c.Audio), "[{  AAC 2 true main} {eng  E-AC-3 Atmos 6 false main}]"; got != want {
		t.Errorf("audio %s, want %s", got, want)
	}
	if got, want := fmt.Sprint(c.Subtitles), "[{eng  forced WebVTT false} {  dialogue PGS false}]"; got != want {
		t.Errorf("subtitles %s, want %s", got, want)
	}
}

func TestK_C43_AnOriginalsTracks(t *testing.T) {
	c, err := FromSource([]byte(`{"streams":[
		{"type":"video","codec":"mjpeg","width":600,"height":900,"dispositions":{"attachedPic":true}},
		{"type":"video","codec":"hevc","width":1920,"height":804,"bitDepth":10,"bitrate":2000000,"hdr":{"format":"sdr"}},
		{"type":"audio","codec":"truehd","languageRaw":"eng","channels":8,"objectAudio":"atmos","purpose":"main"},
		{"type":"subtitle","codec":"subrip","languageRaw":"eng","purpose":"dialogue","dispositions":{"forced":true}}]}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := fmt.Sprint(*c.Video), "{HEVC 10 1920 804 SDR 2000 false}"; got != want {
		t.Errorf("video %s, want %s", got, want)
	}
	if got, want := fmt.Sprint(c.Audio), "[{eng  TrueHD Atmos 8 false main}]"; got != want {
		t.Errorf("audio %s, want %s", got, want)
	}
	if got, want := fmt.Sprint(c.Subtitles), "[{eng  forced SRT false}]"; got != want {
		t.Errorf("subtitles %s, want %s", got, want)
	}
}

// The subtitle files that came with an original are its own: behind its
// tracks, of the file, and not counted by an admin's language of a track.
func TestK_C43_TheSubtitleFilesThatCameWithAnOriginal(t *testing.T) {
	c, err := FromSource([]byte(`{"streams":[{"type":"subtitle","codec":"subrip","languageRaw":"eng"}],"sidecars":[
		{"file":"a","kind":"subtitle","format":"srt","language":"de","forced":false,"hearingImpaired":false},
		{"file":"b","kind":"subtitle","format":"ass","language":"de","hearingImpaired":true,"purpose":"dialogue"},
		{"file":"c","kind":"subtitle","format":"vtt","language":"und","forced":true},
		{"file":"d","kind":"subtitle","format":"srt","language":null,"purpose":"signs-songs"},
		{"file":"e","kind":"nfo"},{"file":"f","kind":"image"}]}`),
		map[Track]string{{"subtitle", 0}: "fra", {"subtitle", 1}: "ita"})
	if err != nil {
		t.Fatal(err)
	}
	want := "[{fra  dialogue SRT false} {de  dialogue SRT false} {de  sdh ASS false}" +
		" {  forced WebVTT false} {  signs-songs SRT false}]"
	if got := fmt.Sprint(c.Subtitles); got != want {
		t.Errorf("subtitles %s\nwant %s", got, want)
	}
}
