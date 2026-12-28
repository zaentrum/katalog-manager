// Package codecs is the one table of the names of codecs and formats: what a
// title's files say (K.C43) and the rules report write them from it. Each name
// is written with plain hyphens; a column that must not break one puts its own.
package codecs

import (
	"strconv"
	"strings"
)

// video are the video codecs by what their codes start with: a package's codec
// string ("hvc1.2.4.L120.90") or a probe's name ("hevc").
var video = []struct{ prefix, name string }{
	{"avc1", "H.264"}, {"avc3", "H.264"}, {"h264", "H.264"},
	{"hev1", "HEVC"}, {"hvc1", "HEVC"}, {"dvh1", "HEVC"}, {"dvhe", "HEVC"}, {"hevc", "HEVC"}, {"h265", "HEVC"},
	{"av01", "AV1"}, {"av1", "AV1"}, {"vp09", "VP9"}, {"vp9", "VP9"},
	{"mpeg2", "MPEG-2"}, {"mpeg4", "MPEG-4"}, {"mp4v", "MPEG-4"}, {"vc1", "VC-1"}, {"vc-1", "VC-1"},
}

// Video is the name of a video codec, and whether the table has it; the code as
// it is for one it has not.
func Video(codec string) (string, bool) {
	c := strings.ToLower(strings.TrimSpace(codec))
	for _, v := range video {
		if strings.HasPrefix(c, v.prefix) {
			return v.name, true
		}
	}
	return codec, false
}

// BitDepth is the bits of a sample a package's codec string says its picture
// has, 0 where it says none: by HEVC's profile, 8 of profile 1 and 10 of
// profile 2; 10 of a Dolby Vision code; the depth an AV1 or a VP9 string names;
// by H.264's profile, 10 of High 10 and 8 of the profiles below it.
func BitDepth(codec string) int {
	parts := strings.Split(strings.ToLower(strings.TrimSpace(codec)), ".")
	field := func(i int) string {
		if i < len(parts) {
			return parts[i]
		}
		return ""
	}
	switch parts[0] {
	case "hvc1", "hev1":
		// the profile, behind the letter of its profile space where it has one
		switch strings.TrimLeft(field(1), "abc") {
		case "1":
			return 8
		case "2":
			return 10
		}
	case "dvh1", "dvhe", "dva1", "dvav", "dav1":
		return 10
	case "av01", "vp09":
		if n, err := strconv.Atoi(field(3)); err == nil && (n == 8 || n == 10 || n == 12) {
			return n
		}
	case "avc1", "avc3":
		// profile, constraints and level, two hex digits each
		if p := field(1); len(p) == 6 {
			switch p[:2] {
			case "42", "4d", "58", "64": // Baseline, Main, Extended, High
				return 8
			case "6e": // High 10
				return 10
			}
		}
	}
	return 0
}

// Audio is the name of an audio codec, from a package's codec string or a
// probe's name and the profile a probe gives it ("DTS-HD MA", "Dolby TrueHD +
// Dolby Atmos"), with " Atmos" where the profile says so, and whether the table
// has it; the code as it is for one it has not.
func Audio(codec, profile string) (string, bool) {
	c := strings.ToLower(strings.TrimSpace(codec))
	p := strings.ToLower(profile)
	name := ""
	switch {
	case c == "eac3" || strings.HasPrefix(c, "ec-3"):
		name = "E-AC-3"
	case c == "ac3" || strings.HasPrefix(c, "ac-3"):
		name = "AC-3"
	case c == "truehd" || c == "mlp":
		name = "TrueHD"
	case c == "dts" || c == "dca":
		switch {
		case strings.Contains(p, "ma"):
			name = "DTS-HD MA"
		case strings.Contains(p, "hra"):
			name = "DTS-HD HRA"
		case strings.Contains(p, "express"):
			name = "DTS Express"
		case strings.Contains(p, "es"):
			name = "DTS-ES"
		default:
			name = "DTS"
		}
		if strings.Contains(p, "dts:x") {
			name += " + DTS:X"
		}
	case c == "aac" || strings.HasPrefix(c, "mp4a.40.2") || strings.HasPrefix(c, "mp4a.40.5") || c == "mp4a":
		name = "AAC"
	case c == "mp3" || c == "mp4a.40.34" || c == "mp4a.6b":
		name = "MP3"
	case c == "flac":
		name = "FLAC"
	case c == "opus":
		name = "Opus"
	case c == "vorbis":
		name = "Vorbis"
	case strings.HasPrefix(c, "pcm"):
		name = "PCM"
	default:
		return codec, false
	}
	if strings.Contains(p, "atmos") && (strings.HasPrefix(name, "E") || name == "TrueHD") {
		name += " Atmos"
	}
	return name, true
}

// Subtitle is the name of a subtitle format, from a package's word ("pgs") or a
// probe's codec ("hdmv_pgs_subtitle"); the code as it is for one the table has
// not.
func Subtitle(format string) string {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "webvtt", "vtt":
		return "WebVTT"
	case "subrip", "srt":
		return "SRT"
	case "ass":
		return "ASS"
	case "ssa":
		return "SSA"
	case "pgs", "sup", "hdmv_pgs_subtitle":
		return "PGS"
	case "vobsub", "dvd_subtitle":
		return "VobSub"
	case "dvb", "dvb_subtitle":
		return "DVB"
	case "xsub":
		return "XSUB"
	}
	return format
}

// Range is the name of a picture's range, from a record's word ("sdr", "hdr10",
// "dolby-vision") or a package's ("SDR", "PQ", "HLG"); the word as it is for
// one the table has not.
func Range(word string) string {
	switch strings.ToLower(strings.TrimSpace(word)) {
	case "sdr":
		return "SDR"
	case "pq", "hdr10":
		return "HDR10"
	case "hdr10plus", "hdr10+":
		return "HDR10+"
	case "hlg":
		return "HLG"
	case "dolby-vision":
		return "Dolby Vision"
	}
	return word
}

// Layout is a count of channels as its layout, "2.0", "5.1", "7.1"; "" for
// none.
func Layout(channels int) string {
	if l, ok := map[int]string{1: "1.0", 2: "2.0", 3: "2.1", 4: "4.0", 5: "5.0", 6: "5.1", 7: "6.1", 8: "7.1"}[channels]; ok {
		return l
	}
	if channels > 0 {
		return strconv.Itoa(channels) + " channels"
	}
	return ""
}
