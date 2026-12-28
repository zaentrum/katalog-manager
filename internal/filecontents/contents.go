// Package filecontents says what is in a title's file (K.C43): its video, its
// audio tracks and its subtitles, read from the records the library keeps, a
// package's package.json and an original's source.json. No media file is read.
package filecontents

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/zaentrum/katalog-manager/internal/codecs"
)

// Contents is what is in a file.
type Contents struct {
	Video     *Video // nil for a file without a picture
	Audio     []Audio
	Subtitles []Subtitle
}

// Video is the picture of a file.
type Video struct {
	Codec         string // by its name; "" where the record says none
	BitDepth      int    // 0 where the record says none, as are Width and Height
	Width, Height int
	Range         string // "" where the record says none
	// BitrateKbps is the picture's own bit rate, 0 where the record says
	// none: a file's overall rate is not it.
	BitrateKbps int
	// Copied is that a package's video is the original's, not encoded again.
	Copied bool
}

// Audio is one sound track.
type Audio struct {
	Language string // the record's code, "" where unknown
	Variant  string // a region or a dialect, as "Latin American"
	Codec    string // by its name, "Atmos" with it where the record says so
	Channels int
	Default  bool
	Purpose  string // main, commentary, description
}

// Subtitle is one subtitle.
type Subtitle struct {
	Language string
	Variant  string
	Kind     string // dialogue, sdh, forced, signs-songs, commentary, lyrics
	Format   string // by its name
	Added    bool   // added later: not of the file
}

// errNoRecord is a record that holds no tracks.
var errNoRecord = errors.New("no record of a file")

type rendition struct {
	Codec       string `json:"codec"`
	Language    string `json:"language"`
	Variant     string `json:"variant"`
	Channels    int    `json:"channels"`
	Default     bool   `json:"default"`
	Purpose     string `json:"purpose"`
	ObjectAudio string `json:"objectAudio"`
}

// FromPackage reads what a package holds from its record, package.json: the
// top video rendition, every audio rendition, the surround ones after the
// others, and its subtitles.
func FromPackage(data []byte) (*Contents, error) {
	var p struct {
		Renditions *struct {
			Video []struct {
				Codec      string `json:"codec"`
				Width      int    `json:"width"`
				Height     int    `json:"height"`
				VideoRange string `json:"videoRange"`
				HDR        *bool  `json:"hdr"`
				BitrateBps int    `json:"bitrateBps"`
				Encoder    string `json:"encoder"`
			} `json:"video"`
			Audio         []rendition `json:"audio"`
			AudioSurround []rendition `json:"audioSurround"`
		} `json:"renditions"`
		Subtitles []struct {
			Language string `json:"language"`
			Variant  string `json:"variant"`
			Purpose  string `json:"purpose"`
			Forced   bool   `json:"forced"`
			Format   string `json:"format"`
		} `json:"subtitles"`
		Essence struct {
			DolbyVision bool `json:"dolbyVision"`
		} `json:"essence"`
	}
	if err := json.Unmarshal(data, &p); err != nil {
		return nil, err
	}
	if p.Renditions == nil {
		return nil, errNoRecord
	}
	out := &Contents{Audio: []Audio{}, Subtitles: []Subtitle{}}
	if len(p.Renditions.Video) > 0 {
		v := p.Renditions.Video[0]
		name, _ := codecs.Video(v.Codec)
		// the depth from the codec string: the essence's is a guess
		video := &Video{Codec: name, BitDepth: codecs.BitDepth(v.Codec), Width: v.Width, Height: v.Height,
			Copied: v.Encoder == "copy"}
		if !video.Copied {
			video.BitrateKbps = v.BitrateBps / 1000
		}
		switch {
		case p.Essence.DolbyVision && v.VideoRange != "SDR":
			video.Range = codecs.Range("dolby-vision")
		case v.VideoRange != "":
			video.Range = codecs.Range(v.VideoRange)
		case v.HDR != nil && !*v.HDR: // an older record says no range
			video.Range = codecs.Range("sdr")
		case v.HDR != nil:
			video.Range = "HDR"
		}
		out.Video = video
	}
	for _, a := range append(append([]rendition{}, p.Renditions.Audio...), p.Renditions.AudioSurround...) {
		out.Audio = append(out.Audio, Audio{Language: Known(a.Language), Variant: a.Variant,
			Codec: audioName(a.Codec, "", a.ObjectAudio), Channels: a.Channels, Default: a.Default, Purpose: a.Purpose})
	}
	for _, s := range p.Subtitles {
		out.Subtitles = append(out.Subtitles, Subtitle{Language: Known(s.Language), Variant: s.Variant,
			Kind: kind(s.Purpose, s.Forced), Format: codecs.Subtitle(s.Format)})
	}
	return out, nil
}

// Track names one stream of an original among those of its kind, from 0, as an
// admin's language of a track does.
type Track struct {
	Kind    string // audio, subtitle
	Ordinal int
}

// FromSource reads what an original holds from its record, source.json: its
// picture, its audio streams and its subtitle streams, and after those the
// subtitle files that came with it (sidecars). languages are those an admin set
// for its tracks, which win over the record's.
func FromSource(data []byte, languages map[Track]string) (*Contents, error) {
	var s struct {
		Streams []struct {
			Type        string `json:"type"`
			Codec       string `json:"codec"`
			Profile     any    `json:"profile"`
			Language    string `json:"language"`
			LanguageRaw string `json:"languageRaw"`
			Variant     string `json:"variant"`
			Purpose     string `json:"purpose"`
			Channels    int    `json:"channels"`
			ObjectAudio string `json:"objectAudio"`
			BitDepth    int    `json:"bitDepth"`
			Width       int    `json:"width"`
			Height      int    `json:"height"`
			Bitrate     int    `json:"bitrate"`
			HDR         *struct {
				Format string `json:"format"`
			} `json:"hdr"`
			Dispositions struct {
				Default     bool `json:"default"`
				Forced      bool `json:"forced"`
				AttachedPic bool `json:"attachedPic"`
			} `json:"dispositions"`
		} `json:"streams"`
		Sidecars []struct {
			Kind            string `json:"kind"`
			Format          string `json:"format"`
			Language        string `json:"language"`
			Forced          bool   `json:"forced"`
			HearingImpaired bool   `json:"hearingImpaired"`
			Purpose         string `json:"purpose"`
		} `json:"sidecars"`
	}
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, err
	}
	if len(s.Streams) == 0 {
		return nil, errNoRecord
	}
	out := &Contents{Audio: []Audio{}, Subtitles: []Subtitle{}}
	for _, x := range s.Streams {
		profile, _ := x.Profile.(string)
		language := x.LanguageRaw
		if language == "" {
			language = x.Language
		}
		switch x.Type {
		case "video":
			if out.Video != nil || x.Dispositions.AttachedPic {
				continue // a cover is no picture of the film
			}
			name, _ := codecs.Video(x.Codec)
			out.Video = &Video{Codec: name, BitDepth: x.BitDepth, Width: x.Width, Height: x.Height, BitrateKbps: x.Bitrate / 1000}
			if x.HDR != nil {
				out.Video.Range = codecs.Range(x.HDR.Format)
			}
		case "audio":
			if set, ok := languages[Track{"audio", len(out.Audio)}]; ok {
				language = set
			}
			out.Audio = append(out.Audio, Audio{Language: Known(language), Variant: x.Variant,
				Codec: audioName(x.Codec, profile, x.ObjectAudio), Channels: x.Channels, Default: x.Dispositions.Default,
				Purpose: x.Purpose})
		case "subtitle":
			if set, ok := languages[Track{"subtitle", len(out.Subtitles)}]; ok {
				language = set
			}
			out.Subtitles = append(out.Subtitles, Subtitle{Language: Known(language), Variant: x.Variant,
				Kind: kind(x.Purpose, x.Dispositions.Forced), Format: codecs.Subtitle(x.Codec)})
		}
	}
	// behind the file's own: an admin's language of a track counts those only
	for _, x := range s.Sidecars {
		if x.Kind != "subtitle" {
			continue
		}
		k := kind(x.Purpose, x.Forced)
		if k == "dialogue" && x.HearingImpaired {
			k = "sdh"
		}
		out.Subtitles = append(out.Subtitles, Subtitle{Language: Known(x.Language), Kind: k, Format: codecs.Subtitle(x.Format)})
	}
	return out, nil
}

// audioName is the codec's name, with what the record says of objects in it.
func audioName(codec, profile, object string) string {
	name, _ := codecs.Audio(codec, profile)
	switch {
	case object == "atmos" && !strings.Contains(name, "Atmos"):
		name += " Atmos"
	case object == "dts-x" && !strings.Contains(name, "DTS:X"):
		name += " + DTS:X"
	}
	return name
}

// Known is a language's code, "" for none and for one that says it is unknown.
func Known(code string) string {
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "", "und", "unk", "unknown":
		return ""
	}
	return strings.TrimSpace(code)
}

// kind is a subtitle's kind, from its purpose and whether it is flagged forced.
func kind(purpose string, forced bool) string {
	switch {
	case forced && (purpose == "" || purpose == "dialogue" || purpose == "unknown"):
		return "forced"
	case purpose == "" || purpose == "unknown":
		return "dialogue"
	}
	return purpose
}
