package codecs

import "testing"

func TestK_C43_CodecsByTheirNames(t *testing.T) {
	for code, want := range map[string]string{
		"hevc": "HEVC", "hvc1.2.4.L120.90": "HEVC", "hev1.1.6.L93": "HEVC", "h264": "H.264", "avc1.640028": "H.264",
		"av1": "AV1", "av01.0.08M.10": "AV1", "vp9": "VP9", "mpeg2video": "MPEG-2", "vc1": "VC-1", "mpeg4": "MPEG-4",
		"wmv3": "wmv3",
	} {
		if got, _ := Video(code); got != want {
			t.Errorf("video %q: %q, want %q", code, got, want)
		}
	}
	for _, c := range []struct{ codec, profile, want string }{
		{"aac", "LC", "AAC"}, {"mp4a.40.2", "", "AAC"}, {"ec-3", "", "E-AC-3"},
		{"eac3", "Dolby Digital Plus + Dolby Atmos", "E-AC-3 Atmos"}, {"ac3", "", "AC-3"}, {"dts", "DTS", "DTS"},
		{"dts", "DTS-HD MA", "DTS-HD MA"}, {"truehd", "Dolby TrueHD + Dolby Atmos", "TrueHD Atmos"},
		{"flac", "", "FLAC"}, {"opus", "", "Opus"}, {"mp3", "", "MP3"}, {"pcm_s24le", "", "PCM"}, {"wmav2", "", "wmav2"},
	} {
		if got, _ := Audio(c.codec, c.profile); got != c.want {
			t.Errorf("audio %q %q: %q, want %q", c.codec, c.profile, got, c.want)
		}
	}
	for code, want := range map[string]string{"webvtt": "WebVTT", "subrip": "SRT", "hdmv_pgs_subtitle": "PGS", "pgs": "PGS",
		"dvd_subtitle": "VobSub", "ass": "ASS", "mov_text": "mov_text"} {
		if got := Subtitle(code); got != want {
			t.Errorf("subtitle %q: %q, want %q", code, got, want)
		}
	}
}

func TestK_C43_TheBitDepthACodecStringSays(t *testing.T) {
	for code, want := range map[string]int{
		"hvc1.1.6.L120.90": 8, "hvc1.2.4.L120.90": 10, "hev1.A2.4.L93": 10, "hvc1.4.10.L120": 0, "hevc": 0,
		"dvh1.08.06": 10, "dvhe.05.06": 10, "dav1.10.06": 10,
		"av01.0.08M.08": 8, "av01.0.08M.10": 10, "av01.2.19H.12": 12, "av01": 0, "vp09.02.10.10": 10, "vp09.00.41.08": 8,
		"avc1.6e0028": 10, "avc1.640028": 8, "avc3.4d401f": 8, "avc1.42e01e": 8, "avc1.7a0028": 0, "h264": 0, "": 0,
	} {
		if got := BitDepth(code); got != want {
			t.Errorf("%q: %d bit, want %d", code, got, want)
		}
	}
}
