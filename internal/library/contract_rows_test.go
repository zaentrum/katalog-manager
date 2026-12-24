package library

import (
	"encoding/json"
	"os/exec"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// contractRow is one condition of the deletion check: a whole title, whose
// original the check lets go, changed in what the condition reads alone, and
// the keys it is kept for then, by blanks between them ("": it goes still).
// A change is "<place> = <JSON>", or "- <place>" of what is left out, one a
// line; a place is a path in the title's source, probe, package, version or
// read, where read = "again" is a second read of the original, as its own.
type contractRow struct{ is, change, keeps string }

const (
	bothKeys = "closedCaptions interlaced"
	picture  = "source/streams/0"
	atFilm   = "probe/streams/0"
	scanned  = picture + "/captionScan"
	readThru = "package/scan/verified"
	sampled  = "package/scan/idet"
	top      = "package/renditions/video/0"
	heard    = "package/renditions/audio/0"
	told     = "package/subtitles/0"
	// where the scan says the picture and the sound start, and its lines
	filmAt   = scanned + "/starts/0"
	soundAt  = scanned + "/starts/1"
	lines    = scanned + "/subtitles/0"
	again    = "read = \"again\"\nread/scan"
	qh1Of    = `"sha256:5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a"`
	otherSHA = `"sha256:1111111111111111111111111111111111111111111111111111111111111111"`
	// a picture that ends 5 s before its sound does, as the file's tags say
	endsEarly = atFilm + `/tags/DURATION = "00:16:35.000000000"` + "\n" + `probe/streams/1/tags/DURATION = "00:16:40.000000000"` + "\n" +
		picture + "/captionSpan/end = 995.0\n" + readThru + "/packets = 24875\n" + readThru + "/frames = 24875\n" + readThru +
		"/offCadence = 0\n"
)

var contractRows = []contractRow{
	{"the whole title goes", "", ""},

	// how a value is read
	{"streams that are no list", "source/streams = {}", bothKeys},
	{"windows that are no list", picture + "/captionWindows = {}", bothKeys},
	{"a number written as text", `package/durationMs = "1000000"`, "duration"},
	{"a number too large for a double", "package/durationMs = 1" + strings.Repeat("0", 400), "duration"},
	{"a count written with a point", "source/file/sizeBytes = 4294967296.0", bothKeys},
	{"a count above 2^63-1", scanned + "/packets = 9223372036854775808", "closedCaptions"},
	{"a count past what a double holds", heard + "/channels = 1" + strings.Repeat("0", 400), "maxAudioChannels audioChannels:1 records"},
	{"a probe's count in digits", atFilm + `/nb_frames = "25000"`, ""},
	{"a probe's count with an exponent", atFilm + `/nb_frames = "1e3"`, bothKeys},
	{"a probe's count with a blank", atFilm + `/nb_frames = " 900"`, bothKeys},
	{"a picture's start in hexadecimal, the file's stated", atFilm + `/start_time = "0x0p0"`, ""},
	{"a probe's seconds in hexadecimal", atFilm + `/start_time = "0x0p0"` + "\n" + `probe/format/start_time = "0x0p0"`, bothKeys},
	{"a probe's seconds as a boolean", atFilm + "/start_time = false\nprobe/format/start_time = false", bothKeys},
	{"a mark of a cover on a film's codec", atFilm + "/disposition/attached_pic = 1", ""},
	{"a second picture whose mark is text", `probe/streams/2 = {"index": 2, "codec_type": "video", "codec_name": "mjpeg", "disposition": {"attached_pic": "1"}}`,
		bothKeys},
	{"a rate of 0/0, the other rate stated", atFilm + `/avg_frame_rate = "0/0"`, ""},
	{"a rate of 0/0 and no other", atFilm + `/avg_frame_rate = "0/0"` + "\n- " + atFilm + "/r_frame_rate", bothKeys + " frameRate"},
	{"a rate that is missing, the other rate stated", "- " + atFilm + "/avg_frame_rate", bothKeys + " frameRate"},
	{"a rate that is no ratio", atFilm + `/avg_frame_rate = "25"`, bothKeys + " frameRate"},
	{"a rate below one frame a second", atFilm + `/avg_frame_rate = "1/2"`, bothKeys},
	{"a rate no number holds", atFilm + `/avg_frame_rate = "` + strings.Repeat("9", 400) + `/1"`, bothKeys + " frameRate duration"},
	{"a time with a separator before it", atFilm + `/start_time = "\u001c0"` + "\n" + `probe/format/start_time = "\u001c0"`, bothKeys + " duration"},
	{"a window off its place by less than a millisecond", picture + "/captionWindows/1/start = 100.0004", ""},
	{"a file's qh1 in capitals", "source/file/fixity/qh1 = " + strings.ReplaceAll(qh1Of, "5a", "5A"), bothKeys},
	{"a qh1 beside fixity", "source/file/qh1 = " + qh1Of + "\n- source/file/fixity/qh1", bothKeys},
	{"a flag of the package that is no boolean", heard + `/default = "yes"`, ""},
	{"an essence that says 1 for true", "source/essence/closedCaptionsKnown = 1", "records"},

	// null against absent
	{"a picture never scanned", "- " + scanned, "closedCaptions"},
	{"a scan that is null", scanned + " = null", "closedCaptions"},
	{"a deletion's read without a scan", "read/windows = " + "[]", "closedCaptions"},
	{"a signature that is null", picture + "/captionSignature = null", "closedCaptions"},
	{"a signature that found captions", picture + "/captionSignature = true", "closedCaptions"},
	{"no signature beside the scan", "- " + picture + "/captionSignature", ""},
	{"windows that name no file", "- " + picture + "/captionSizeBytes\n- " + picture + "/captionQh1", "closedCaptions"},
	{"windows that name half a file", "- " + picture + "/captionQh1", bothKeys},
	{"windows of another file", picture + "/captionSizeBytes = 5", bothKeys},
	{"windows whose file is null", picture + "/captionSizeBytes = null\n" + picture + "/captionQh1 = null", bothKeys},
	{"a window that counts no fields", "- " + picture + "/captionWindows/2/interlacedFrames", "closedCaptions"},
	{"a window whose count of fields is null", picture + "/captionWindows/2/interlacedFrames = null", "interlaced"},
	{"a window that counts a field", picture + "/captionWindows/2/interlacedFrames = 1", "interlaced"},
	{"a window whose count of repeats is null", picture + "/captionWindows/2/repeatFrames = null", "interlaced"},
	{"a window that says no captions", picture + "/captionWindows/2/captions = null", "closedCaptions"},
	{"a window that shows captions", picture + "/captionWindows/2/captions = true", "closedCaptions"},
	{"a window too few", "- " + picture + "/captionWindows/5", "closedCaptions"},
	{"a window of 23 frames", picture + "/captionWindows/3/frames = 23", "closedCaptions"},
	{"a gop that is null", picture + "/captionGop = null", ""},
	{"an offList that is null", "source/offList = null", bothKeys},
	{"an offList that names something", `source/offList = ["codec:vc1"]`, bothKeys},
	{"a count of frames that is null", atFilm + "/nb_frames = null", bothKeys},
	{"a tag that counts more frames than were read", atFilm + `/tags/NUMBER_OF_FRAMES-eng = "25001"`, bothKeys},
	{"a probe that names no size", "- probe/format/size", ""},
	{"a probe of another size", `probe/format/size = "7"`, bothKeys},
	{"a probe whose size is null", "probe/format/size = null", bothKeys},
	{"a probe of another container", `probe/format/format_name = "avi"`, bothKeys},
	{"no field order in the probe", "- " + atFilm + "/field_order", "interlaced"},
	{"no field order in the record", "- " + picture + "/fieldOrder", "interlaced"},
	{"a picture in fields", atFilm + `/field_order = "tt"` + "\n" + picture + `/fieldOrder = "tt"`, "interlaced"},
	{"a package without a scan", "- package/scan", "interlaced"},
	{"a package whose scan is null", "package/scan = null", "interlaced"},
	{"a scan that doesn't say who judged", "- package/scan/judgedBy", "interlaced"},
	{"a scan that doesn't say its order", "- package/scan/order", "interlaced"},
	{"a read-through that gives no form", "- " + readThru + "/form", "interlaced"},
	{"a read-through that names no file", "- " + readThru + "/qh1", "interlaced"},
	{"a read-through without a sha256", "- " + readThru + "/sha256", "interlaced"},
	{"a read-through whose sha256 is null", readThru + "/sha256 = null", "interlaced"},
	{"a scan that says nothing of HDR10+", "- " + scanned + "/hdr10plus", "closedCaptions"},
	{"a scan without a sha256", "- " + scanned + "/sha256", "closedCaptions"},
	{"a record whose sha256 is null", "source/file/fixity/sha256 = null", bothKeys},
	{"a record of another sha256", "source/file/fixity/sha256 = " + otherSHA, bothKeys},
	{"a scan that doesn't say where it ends", "- " + scanned + "/endsAt", "closedCaptions"},
	{"a scan that ends before its file", scanned + "/endsAt = 4294967295", "closedCaptions"},
	{"a scan whose endsAt is null", scanned + "/endsAt = null", "closedCaptions"},
	{"a Matroska file's scan without its chapters", "- " + scanned + "/chapters", "chapters"},
	{"a scan of more chapters than the probe lists", scanned + "/chapters = 1", "chapters"},
	{"a scan whose chapters are null", scanned + "/chapters = null", "closedCaptions"},
	{"a scan without its first frame", "- " + scanned + "/firstFrame", "videoRange"},
	{"a scan whose first frame is null", scanned + "/firstFrame = null", "closedCaptions"},
	{"a first frame without its transfer", "- " + scanned + "/firstFrame/transfer", "closedCaptions"},
	{"a first frame that names no colours", scanned + "/firstFrame/transfer = null", ""},
	{"a first frame whose side data is null", scanned + "/firstFrame/sideData = null", "closedCaptions"},
	{"a first frame in PQ", scanned + `/firstFrame/transfer = "smpte2084"`, "videoRange hdr10Metadata"},
	{"a first frame with HDR10 metadata", scanned + `/firstFrame/sideData = ["Mastering display metadata"]`, "hdr10Metadata"},
	{"a first frame with Dolby Vision", scanned + `/firstFrame/sideData = ["Dolby Vision Metadata"]`, "dolbyVision"},
	{"a first frame of two views", scanned + `/firstFrame/sideData = ["Stereo 3D"]`, "stereo3d"},
	{"a first frame with HDR10+", scanned + `/firstFrame/sideData = ["HDR Dynamic Metadata SMPTE2094-40 (HDR10+)"]`, "hdr10Plus"},
	{"a first frame with something nobody listed", scanned + `/firstFrame/sideData = ["Something"]`, "pictureMetadata"},
	{"a package that names its original", `package/sourceIds = ["` + wholeSource + `"]`, ""},
	{"a package of another original", `package/sourceIds = ["` + wholeVersion + `"]`, "sources"},
	{"a package whose sourceIds are null", "package/sourceIds = null", "sources"},
	{"a record that doesn't know its captions", "- source/essence/closedCaptionsKnown", "records"},
	{"a rendition without its length", "- " + top + "/durationMs", "duration"},
	{"a rendition without its segments", "- " + top + "/segments", "duration"},
	{"a rendition of no segment", top + "/segments = 0", "duration"},
	{"a rendition that says no encoder", "- " + top + "/encoder", "copiedPicture"},
	{"a rendition that was copied", top + `/encoder = "copy"`, "copiedPicture"},
	{"a rendition without a rate", "- " + top + "/frameRate", "frameRate"},
	{"a rendition without a range", "- " + top + "/videoRange", "videoRange"},
	{"a rendition without a width", "- " + top + "/width", "maxVideoWidth"},
	{"a rendition without a height", "- " + top + "/height", "maxVideoWidth"},
	{"a sound without its channels", "- " + heard + "/channels", "audioChannels:1"},
	{"a top rendition that names no stream", "- " + top + "/sourceStreamIndex", "sources"},
	{"a top rendition of another stream", top + "/sourceStreamIndex = 1", "sources"},
	{"a probe that gives no ratio of its samples", "- " + atFilm + "/sample_aspect_ratio", ""},
	{"samples that aren't square", atFilm + `/sample_aspect_ratio = "4:3"`, "maxVideoWidth"},
	{"a probe that counts no streams", "- probe/format/nb_streams", "records"},
	{"a probe that counts a stream more", "probe/format/nb_streams = 4", "records"},
	{"a probe with an error", "probe/error = null", "records"},
	{"a record that names no ffprobe", "source/probe/version = null", "records"},
	{"a record of an old ffprobe", `source/probe/version = "ffprobe version 7.0.2 Copyright"`, "records"},
	{"a record of an ffprobe nobody can place", `source/probe/version = "ffprobe version N-118000-g1234567"`, "records"},
	{"a record of a later ffprobe", `source/probe/version = "ffprobe version n8.0 Copyright"`, ""},
	{"a probe that counts no programmes", "- probe/format/nb_programs", "programs"},
	{"a file of two programmes", "probe/format/nb_programs = 2", "programs"},
	{"a file of two programmes, listed", "probe/programs = [{}, {}]", "programs"},
	{"a picture without its pixel format", "- " + atFilm + "/pix_fmt", "alpha"},
	{"a picture with alpha", atFilm + `/pix_fmt = "yuva420p"`, "alpha"},
	{"a picture with alpha beside it", atFilm + `/tags/ALPHA_MODE = "1"`, "alpha"},
	{"side data that is null", atFilm + "/side_data_list = null", "pictureMetadata"},
	{"a crop", atFilm + `/side_data_list = [{"side_data_type": "Frame Cropping"}]`, "pictureMetadata"},
	{"a picture that names no primaries", atFilm + "/color_primaries = null", ""},
	{"another shape than its samples say", atFilm + `/display_aspect_ratio = "16:9"`, "maxVideoWidth"},
	{"a shape nobody states", atFilm + `/display_aspect_ratio = "0:1"`, ""},
	{"a read-through whose count is null", readThru + "/seen = null", "interlaced"},
	{"a sample that is null", sampled + " = null", "interlaced"},

	// exact sets
	{"a scan with a key more", scanned + "/zz = 1", "closedCaptions"},
	{"a word in capitals", "package/scan/found = \"Progressive\"", "interlaced"},
	{"a scan of the form before", scanned + "/form = 4", "closedCaptions"},
	{"a scan of the form before, without its lists", scanned + "/form = 4\n- " + scanned + "/subtitles\n- " + scanned + "/starts", "closedCaptions"},
	{"a scan of an older form", scanned + "/form = 3", "closedCaptions"},
	{"a scan of the first form", scanned + "/form = 1", "closedCaptions"},
	{"a scan of form 0", scanned + "/form = 0", "closedCaptions"},
	{"a scan of no form", "- " + scanned + "/form", "closedCaptions"},
	{"a scan of a form to come", scanned + "/form = 6", "closedCaptions"},
	{"a scan without its subtitles", "- " + scanned + "/subtitles", "closedCaptions"},
	{"a scan whose subtitles are null", scanned + "/subtitles = null", "closedCaptions"},
	{"a scan that lists a subtitle twice", scanned + `/subtitles = [{"index": 2, "events": 900}, {"index": 2, "events": 900}]`, "closedCaptions"},
	{"a scan that says more of a subtitle", lines + "/zz = 1", "closedCaptions"},
	{"a scan that says no lines of a subtitle", "- " + lines + "/events", "closedCaptions"},
	{"a scan whose lines are text", lines + `/events = "900"`, "closedCaptions"},
	{"a scan whose lines are below 0", lines + "/events = -1", "closedCaptions"},
	{"a scan of a subtitle without its index", lines + "/index = null", "closedCaptions"},
	{"a scan without its starts", "- " + scanned + "/starts", "closedCaptions"},
	{"a scan whose starts are null", scanned + "/starts = null", "closedCaptions"},
	{"a scan that lists a start twice", scanned + `/starts = [{"index": 0, "at": 0.0, "priming": 0.0}, {"index": 0, "at": 0.0, "priming": 0.0}]`,
		"closedCaptions"},
	{"a scan that says more of a start", soundAt + "/zz = 1", "closedCaptions"},
	{"a scan that leaves the priming out", "- " + soundAt + "/priming", "closedCaptions"},
	{"a scan that leaves a start out", "- " + soundAt + "/at", "closedCaptions"},
	{"a scan whose start is text", soundAt + `/at = "0"`, "closedCaptions"},
	{"a scan whose priming is below 0", soundAt + "/priming = -0.001", "closedCaptions"},
	{"a scan whose start no double holds", soundAt + "/at = 1" + strings.Repeat("0", 400), "closedCaptions"},
	{"an encoder nobody listed", top + `/encoder = "av1_nvenc"`, "copiedPicture"},
	{"a filter nobody listed", `package/scan/filter = "yadif"`, "interlaced"},

	// the plan of an original
	{"no probe", "probe = null", bothKeys + " records"},
	{"two films", "probe/streams/1 = " + `{"index": 1, "codec_type": "video", "codec_name": "h264"}`, bothKeys},
	{"no length", "- probe/format/duration\nsource/container/durationMs = null", bothKeys + " duration"},
	{"a scan that ends a second early", scanned + "/span/end = 999.0", "closedCaptions"},
	{"a scan of fewer packets than its span has", scanned + "/packets = 24000", "closedCaptions"},
	{"a scan of another codec", scanned + `/codec = "hevc"`, "closedCaptions"},
	{"a scan of another file", scanned + "/qh1 = " + otherSHA, "closedCaptions"},
	{"a scan that was cut short", scanned + "/complete = false", "closedCaptions"},
	{"a scan that found captions, cut short", scanned + "/complete = false\n" + scanned + "/captions = true", "closedCaptions"},
	{"a picture that ends before its sound, every packet read", endsEarly + scanned + "/span/end = 995.0\n" + scanned + "/packets = 24875", ""},
	{"a picture that ends before its sound, not scanned", endsEarly + "- " + scanned, "closedCaptions"},
	{"a picture whose tag says it ends early, a scan that ends later", endsEarly, "closedCaptions"},
	{"windows out of their order", picture + "/captionWindows/1/start = 299.0\n" + picture + "/captionWindows/1/end = 300.92", "closedCaptions"},

	// what the file is
	{"a stream of captions", "source/streams/2/codec = \"eia_608\"\nprobe/streams/2/codec_name = \"eia_608\"", "closedCaptions"},
	{"a codec off the lists", atFilm + `/codec_name = "vc1"` + "\n" + picture + `/codec = "vc1"`, bothKeys},
	{"a picture of 608 lines", atFilm + "/height = 608\n" + picture + "/height = 608", bothKeys},
	{"captions said anywhere", "package/renditions/video/0/closedCaptions = true", "closedCaptions"},

	// fields
	{"a read-through of fewer frames than packets", readThru + "/frames = 24999", "interlaced"},
	{"a read-through whose missing frames lead", readThru + "/frames = 24999\n" + readThru + "/leading = 1\n" + readThru + "/offCadence = 0", ""},
	{"a read-through of 17 leading pictures", readThru + "/leading = 17", "interlaced"},
	{"a read-through that wasn't whole", readThru + "/complete = false", "interlaced"},
	{"a read-through of chunks in fields", readThru + "/chunksInFields = 1", "interlaced"},
	{"a read-through of another file", readThru + "/sizeBytes = 5", "interlaced"},
	{"a read-through of other bytes", readThru + "/sha256 = " + otherSHA, bothKeys},
	{"a read-through of another stream", readThru + "/streamIndex = 1", "interlaced"},
	{"a read-through at another rate", `package/scan/frameRate = "24/1"`, "interlaced"},
	{"a read-through of half the film", readThru + "/packets = 12500\n" + readThru + "/frames = 12500", "interlaced"},
	{"a sample more combed than whole", sampled + "/tff = 900\n" + sampled + "/progressive = 50", "interlaced"},
	{"found fields", `package/scan/found = "fields"`, "interlaced"},
	{"done something to them", `package/scan/done = "deinterlaced-field"`, "interlaced"},
	// the values of a proof
	{"judged by something else", `package/scan/judgedBy = "flags"`, "interlaced"},
	{"a proof whose field order is another", `package/scan/fieldOrder = "tt"`, "interlaced"},
	{"a proof that says an order", `package/scan/order = "tff"`, "interlaced"},
	{"a proof that says why not", readThru + `/why = "combed"`, "interlaced"},
	{"a proof that saw an order", "package/scan/orderSeen = true", "interlaced"},
	{"a proof of a form to come", readThru + "/form = 2", "interlaced"},
	{"a sample found something else", readThru + `/sampleFound = "film"`, "interlaced"},
	{"a sample did something else", readThru + `/sampleDone = "progressive"`, "interlaced"},
	{"frames in another order", readThru + "/otherOrder = 1", "interlaced"},
	{"frames matched unsurely", readThru + "/matchedUnsure = 1", "interlaced"},
	{"a frame dropped", readThru + "/droppedDistinct = 1", "interlaced"},
	{"a cycle nobody could tell", readThru + "/uncertainCycles = 1", "interlaced"},
	{"fields seen", readThru + "/seen = 1", "interlaced"},
	{"frames marked as fields", readThru + "/interlacedFrames = 1", "interlaced"},
	{"50 frames without a verdict", readThru + "/blindRun = 50", "interlaced"},
	{"too many repeats", readThru + "/repeats = 126", "interlaced"},
	{"too few frames judged", readThru + "/determined = 12499", "interlaced"},
	{"too many combed", readThru + "/combedOut = 46", "interlaced"},
	{"two combed in a row", readThru + "/combedOutRun = 2", "interlaced"},
	{"more off the cadence than can be", readThru + "/offCadence = 5001", "interlaced"},
	{"a sample whose sum is another", sampled + "/frames = 999", "interlaced"},
	{"a sample without a whole window", sampled + "/windows/whole = 0", "interlaced"},
	{"a sample with an unsure window", sampled + "/windows/unsure = 1", "interlaced"},
	{"a sample that combs over its cap", sampled + "/matchedCombed = 46", "interlaced"},

	// what the records say of the file and of the package
	{"a source nobody can read", "source = null", bothKeys},
	{"a stream the record lacks", "- source/streams/2", "records"},
	{"another language in the record", `source/streams/1/language = "de"`, "records"},
	{"another essence in the record", "source/essence/surround = true", "records"},
	{"an essence with a key more", "source/essence/zz = 1", "records"},
	{"another essence in the package", "package/essence/surround = true", "records"},
	{"an essence with a key of no name", "source/essence/ = null", "records"},
	{"a package's essence with a key of no name", "package/essence/ = null", "records"},
	{"a package's essence without a key", "- package/essence/surround", "records"},
	{"no package", "package = null", "package"},
	{"a version of another original", `version/sourceIds = ["` + wholeVersion + `"]`, "sources"},
	{"a version whose originals are no list", "version/sourceIds = null", "sources"},

	// the picture
	{"another rate, below", top + `/frameRate = "24/1"`, "frameRate"},
	{"another rate, above", top + `/frameRate = "50/1"`, "frameRate"},
	{"a rate that is a number", top + "/frameRate = 25", "frameRate"},
	{"another range", top + `/videoRange = "PQ"`, "videoRange"},
	{"narrower", top + "/width = 1280", "maxVideoWidth"},
	{"narrower by two pixels", top + "/width = 1918", ""},
	{"wider than its height allows", top + "/width = 2560", "maxVideoWidth"},
	{"of another shape", top + "/height = 1080", "maxVideoWidth"},
	{"lower", top + "/height = 720\n" + top + "/width = 1728", "maxVideoHeight maxVideoWidth"},
	{"a transfer nobody can place", atFilm + `/color_transfer = "linear"`, "videoRange"},
	{"primaries of a wide range and no transfer", "- " + atFilm + "/color_transfer\n" + atFilm + `/color_primaries = "bt2020"` + "\n" +
		scanned + "/firstFrame/transfer = null", "videoRange"},
	{"a picture in PQ", atFilm + `/color_transfer = "smpte2084"`, "videoRange hdr10Metadata"},
	{"a picture in PQ, packaged so, its metadata unsaid", atFilm + `/color_transfer = "smpte2084"` + "\n" + scanned +
		`/firstFrame/transfer = "smpte2084"` + "\n" + top + `/videoRange = "PQ"`, "hdr10Metadata"},
	{"a picture in HLG", atFilm + `/color_transfer = "arib-std-b67"`, "videoRange"},
	{"Dolby Vision by its side data", atFilm + `/side_data_list = [{"side_data_type": "DOVI configuration record"}]`, "records"},
	{"Dolby Vision by its tag", atFilm + `/codec_tag_string = "dvh1"`, "records"},
	{"HDR10+ in the probe", atFilm + `/side_data_list = [{"side_data_type": "HDR10+ Dynamic Metadata (SMPTE 2094-40)"}]`, "hdr10Plus"},
	{"HDR10+ in the scan", scanned + "/hdr10plus = true", "hdr10Plus"},
	{"two views by a tag", atFilm + `/tags/stereo_mode = "left_right"`, "records"},
	{"two views by their ids", atFilm + `/view_ids_available = "0,1"`, "records"},

	// the sounds, the subtitles and the rest
	{"a sound nobody carries", "package/renditions/audio = []", "audioTrack:1"},
	{"a sound of another language", heard + `/language = "de"`, "audioTrack:1"},
	{"a sound of fewer channels", heard + "/channels = 1", "audioChannels:1"},
	{"a sound whose probe tells no channels", "- probe/streams/1/channels", "audioChannels:1"},
	{"a sound nobody can place", `probe/streams/1/codec_name = "dts"`, "losslessAudio"},
	{"a sound with objects", `source/streams/1/objectAudio = "atmos"`, "objectAudio"},
	{"a commentary", `source/streams/1/purpose = "commentary"`, "commentaryTracks"},
	{"a described sound", `source/streams/1/purpose = "description"`, "audioDescriptionTracks"},
	{"a commentary in subtitles", `source/streams/2/purpose = "commentary"`, "commentarySubtitles"},
	{"subtitles for the deaf", `source/streams/2/purpose = "sdh"`, "sdhSubtitleLanguages:en"},
	{"forced subtitles", `source/streams/2/purpose = "forced"`, "forcedSubtitleLanguages:en"},
	{"a sound of samples", `probe/streams/1/codec_name = "pcm_s32le"`, "records"},
	{"a subtitle nobody carries", "package/subtitles = []", "subtitleTrack:2 subtitleTracks subtitleLanguages:en"},
	{"a subtitle of another stream", "package/subtitles/0/sourceStreamIndex = 1", "subtitleTrack:2"},
	{"a subtitle from a file beside the original", `package/subtitles/0/fromSidecar = "sources/x/subtitle-1.en.srt"`, "subtitleTrack:2"},
	{"a subtitle as pictures", `package/subtitles/0/format = "pgs"`, "subtitleTrack:2"},
	{"a styled subtitle", `probe/streams/2/codec_name = "ass"`, "styledSubtitle:2"},
	{"a font", `probe/streams/2 = {"index": 2, "codec_type": "attachment", "tags": {"mimetype": "font/ttf", "filename": "a.ttf"}}`, "font:2"},
	{"another attachment", `probe/streams/2 = {"index": 2, "codec_type": "attachment", "tags": {"mimetype": "text/plain", "filename": "a"}}`, "attachment:2"},
	{"a stream of data", `probe/streams/2 = {"index": 2, "codec_type": "data", "codec_name": "epg"}`, "dataStream:2"},
	{"a chapter the version hasn't", `probe/chapters = [{"id": 0, "start_time": "0.000000", "end_time": "10.000000"}]`, "chapters"},
}

// countRows are the numbers a package says of its own content beside those of
// its original (contract_counts.go), its rate and its colour detail.
var countRows = []contractRow{
	// where a sound starts: 50 ms either way
	{"a sound 50 ms later", heard + "/startMs = 50", ""},
	{"a sound 51 ms later", heard + "/startMs = 51", "soundStart"},
	{"a sound 50 ms earlier", heard + "/startMs = -50", ""},
	{"a sound 51 ms earlier", heard + "/startMs = -51", "soundStart"},
	{"a sound as late as its original's", soundAt + "/at = 0.4\n" + heard + "/startMs = 400", ""},
	{"a sound that lost how late it was", soundAt + "/at = 0.4", "soundStart"},
	{"a picture that starts late in the original alone", filmAt + "/at = 0.083", "soundStart"},
	{"a picture that starts late in the package alone", top + "/startMs = 83", "soundStart"},
	{"a picture and a sound that start late in the package", top + "/startMs = 83\n" + heard + "/startMs = 83", ""},
	{"a sound 50.0004 ms off", soundAt + "/at = 0.0500004", ""},
	{"a sound 50.0006 ms off", soundAt + "/at = 0.0500006", "soundStart"},
	// by both readings of what the codec put in front
	{"50 ms in front of it, left out", soundAt + "/priming = 0.05", ""},
	{"51 ms in front of it, left out", soundAt + "/priming = 0.051", "soundStart"},
	{"51 ms in front of it, heard", soundAt + "/priming = 0.051\n" + heard + "/startMs = 51", "soundStart"},
	{"51 ms in front of it, between the two", soundAt + "/priming = 0.051\n" + heard + "/startMs = 25", ""},
	// a start nobody says
	{"a sound that says no start", "- " + heard + "/startMs", "soundStart"},
	{"a sound whose start is null", heard + "/startMs = null", "soundStart"},
	{"a sound whose start is text", heard + `/startMs = "0"`, "soundStart"},
	{"a sound whose start has a point", heard + "/startMs = 0.0", "soundStart"},
	{"a sound whose start is past 2^63", heard + "/startMs = -9223372036854775808", "soundStart"},
	{"a picture that says no start", "- " + top + "/startMs", "soundStart"},
	{"a picture whose start is null", top + "/startMs = null", "soundStart"},
	{"a scan that can't tell when the sound starts", soundAt + "/at = null", "soundStart"},
	{"a scan that can't tell what is in front of it", soundAt + "/priming = null", "soundStart"},
	{"a scan that can't tell when the picture starts", filmAt + "/at = null", "soundStart"},
	{"a scan that lists no start of the sound", "- " + soundAt, "soundStart"},
	{"a scan that lists no start of the picture", "- " + filmAt, "soundStart"},
	{"a second rendition of the sound out of step", `package/renditions/audioSurround = [{"id": "s0", "sourceStreamIndex": 1, "language": "eng", ` +
		`"channels": 2, "segments": 167, "durationMs": 1000000, "startMs": 60}]`, "soundStart"},
	{"a second scan as the first", again + "/captions = false", ""},
	{"a second scan the sound is out of step by", again + "/starts/1/at = 0.06", "soundStart"},
	{"a second scan that can't tell", again + "/starts/1/priming = null", "soundStart"},

	// how many pictures
	{"two pictures fewer", top + "/pictures = 24998", ""},
	{"three pictures fewer", top + "/pictures = 24997", "pictures"},
	{"as many as fill its length, and two", top + "/pictures = 25015", ""},
	{"more than fill its length", top + "/pictures = 25016", "pictures"},
	{"a picture that says no number", "- " + top + "/pictures", "pictures"},
	{"a number of pictures that is null", top + "/pictures = null", "pictures"},
	{"a number of pictures that is text", top + `/pictures = "25000"`, "pictures"},
	{"a number of pictures with a point", top + "/pictures = 25000.0", "pictures"},
	{"a number of pictures below 0", top + "/pictures = -25000", "pictures"},
	{"leading pictures no decoder gives", readThru + "/frames = 24990\n" + readThru + "/leading = 10\n" + readThru + "/offCadence = 0\n" +
		top + "/pictures = 24988", ""},
	{"one fewer than without its leading pictures", readThru + "/frames = 24990\n" + readThru + "/leading = 10\n" + readThru +
		"/offCadence = 0\n" + top + "/pictures = 24987", "pictures"},
	{"a lower rate, its pictures fewer still", top + "/frameRate = \"24/1\"\n" + top + "/pictures = 23997", "pictures frameRate"},

	// how many lines
	{"one line fewer", told + "/cues = 899", "subtitleCues:2"},
	{"one line more", told + "/cues = 901", ""},
	{"no line", told + "/cues = 0", "subtitleCues:2"},
	{"a subtitle that says no number", "- " + told + "/cues", "subtitleCues:2"},
	{"a number of lines that is null", told + "/cues = null", "subtitleCues:2"},
	{"a number of lines that is text", told + `/cues = "900"`, "subtitleCues:2"},
	{"18 lines without text of 900", told + "/emptyCues = 18", ""},
	{"19 lines without text of 900", told + "/emptyCues = 19", "subtitleCues:2"},
	{"2 lines without text of 3", lines + "/events = 3\n" + told + "/cues = 3\n" + told + "/emptyCues = 2", ""},
	{"3 lines without text of 4", lines + "/events = 4\n" + told + "/cues = 4\n" + told + "/emptyCues = 3", "subtitleCues:2"},
	{"2 lines without text of 2", lines + "/events = 2\n" + told + "/cues = 2\n" + told + "/emptyCues = 2", "subtitleCues:2"},
	{"a subtitle that says nothing of its empty lines", "- " + told + "/emptyCues", "subtitleCues:2"},
	{"a scan that can't count the lines", lines + "/events = null", "subtitleCues:2"},
	{"a scan that lists no such subtitle", "- " + lines, "subtitleCues:2"},
	{"an original without a line, a package that says none", lines + "/events = 0\n- " + told + "/cues", ""},
	{"a second scan that counts one line more", again + "/subtitles/0/events = 901", "subtitleCues:2"},
	{"a second scan that can't count", again + "/subtitles/0/events = null", "subtitleCues:2"},
	{"a second scan that counts fewer", again + "/subtitles/0/events = 1", ""},
	{"a second scan that counts fewer, and a line fewer than the first", again + "/subtitles/0/events = 1\n" + told + "/cues = 899",
		"subtitleCues:2"},
	{"a script whose lines are fewer", `probe/streams/2/codec_name = "ass"` + "\n" + told +
		`/styled = {"path": "subs/0.ass", "format": "ass", "cues": 899, "emptyCues": 0}`, "subtitleCues:2"},
	{"pictures that are fewer", `probe/streams/2/codec_name = "hdmv_pgs_subtitle"` + "\n" + told + `/format = "pgs"` + "\n" + told +
		"/cues = 899", "subtitleCues:2"},

	// the rate the top rendition is held to
	{"a rate that goes up", atFilm + `/r_frame_rate = "50/1"`, "frameRate"},
	{"a rate that goes up, packaged so", atFilm + `/r_frame_rate = "50/1"` + "\n" + top + `/frameRate = "50/1"`, ""},
	{"a rate nobody says the highest of", "- " + atFilm + "/r_frame_rate", "frameRate"},
	{"a highest rate that is null", atFilm + "/r_frame_rate = null", "frameRate"},
	{"a highest rate of 0/0", atFilm + `/r_frame_rate = "0/0"`, "frameRate"},
	{"a highest rate within the slack", atFilm + `/r_frame_rate = "25002/1000"`, ""},
	{"a highest rate below the average", atFilm + `/r_frame_rate = "24/1"`, "frameRate"},
	{"a highest rate below it, one picture's worth", atFilm + `/r_frame_rate = "24/1"` + "\n" + atFilm + `/duration = "1.000000"`, bothKeys},
	{"a highest rate below it, more than a picture's worth", atFilm + `/r_frame_rate = "24/1"` + "\n" + atFilm + `/duration = "1.010000"`, bothKeys + " frameRate"},
	{"a highest rate below it, a length of 0", atFilm + `/r_frame_rate = "24/1"` + "\n" + atFilm + `/duration = "0"`, "frameRate"},
	{"twice the rate, in no transport stream", atFilm + `/codec_name = "mpeg1video"` + "\n" + atFilm + `/r_frame_rate = "50/1"`, "frameRate"},

	// the colour detail
	{"a picture in 4:2:2", atFilm + `/pix_fmt = "yuv422p"`, "chroma"},
	{"a picture in 4:4:4 of 10 bits", atFilm + `/pix_fmt = "yuv444p10le"`, "chroma"},
	{"a picture in RGB", atFilm + `/pix_fmt = "gbrp"`, "chroma"},
	{"a picture whose pixels nobody states", atFilm + "/pix_fmt = null", "chroma"},
	{"a grey picture", atFilm + `/pix_fmt = "gray"`, ""},
	{"a picture in nv12", atFilm + `/pix_fmt = "nv12"`, ""},
}

// Each number a package says of its content is held to its original's, at the
// edges of what may be between them, and one it doesn't say, or no scan
// counted, keeps the original; the record logic says the same of each.
func TestThePackagesOwnNumbersAreHeldToItsOriginal(t *testing.T) { askRows(t, countRows) }

// A change that keeps an original for a number of its package keeps it for no
// other key: what the package says of one thing is no word of another.
func TestANumberKeepsForItsOwnKeyAlone(t *testing.T) {
	for _, r := range countRows {
		want := strings.Fields(r.keeps)
		if len(want) != 1 || want[0] == "chroma" || want[0] == "frameRate" || strings.Contains(r.change, "codec_name") {
			continue
		}
		b, err := json.Marshal(r.changed(t))
		if err != nil {
			t.Fatal(err)
		}
		d, err := DecodeDoc(b)
		if err != nil {
			t.Fatal(err)
		}
		pkg := pyGet(d, "package")
		reads := []any{}
		if x, has := d.Get("read"); has {
			reads = append(reads, x)
		}
		got := VersionGate(VersionGateOf{Version: pyGet(d, "version"), Sources: []any{pyGet(d, "source")}, Package: pkg, Packages: []any{pkg},
			Probes: []any{pyGet(d, "probe")}, Reads: [][]any{reads}})
		if len(got) != 1 || got[want[0]] == "" {
			t.Errorf("%s: kept for %v; want %s alone", r.is, got, r.keeps)
		}
	}
}

// changed is the record of a row's change of the title: its records by name.
func (r contractRow) changed(t *testing.T) map[string]any {
	t.Helper()
	w := wholeRecords(t, wholeSource, 0, "", "")
	// through JSON once: the records as they are read of the disk
	docs := map[string]any{"source": w.Source, "probe": w.Probe, "package": w.Package, "version": w.Version}
	for _, line := range strings.Split(r.change, "\n") {
		if line == "" {
			continue
		}
		at, value, puts := strings.Cut(line, " = ")
		at = strings.TrimPrefix(at, "- ")
		var v any
		if puts {
			dec := json.NewDecoder(strings.NewReader(value))
			dec.UseNumber()
			if err := dec.Decode(&v); err != nil {
				t.Fatalf("%s: %s: %v", r.is, value, err)
			}
		}
		path := strings.Split(at, "/")
		if at == "read" && v == "again" {
			// the title's own read, as a deletion's captionsRead has it
			r := map[string]any{"windows": w.Read["captionWindows"]}
			for _, k := range []string{"span", "gop", "sizeBytes", "qh1", "scan"} {
				r[k] = w.Read[k]
			}
			docs["read"] = r
			continue
		}
		if len(path) == 1 {
			docs[at] = v
			continue
		}
		if path[0] == "read" && docs["read"] == nil {
			docs["read"] = map[string]any{path[1]: v}
			continue
		}
		var where any = docs[path[0]]
		var above any
		last := ""
		for _, k := range path[1 : len(path)-1] {
			above, last = where, k
			switch x := where.(type) {
			case map[string]any:
				where = x[k]
			case []any:
				i, err := strconv.Atoi(k)
				if err != nil || i >= len(x) {
					t.Fatalf("%s: no %s", r.is, at)
				}
				where = x[i]
			}
		}
		k := path[len(path)-1]
		switch x := where.(type) {
		case map[string]any:
			if _, has := x[k]; !has && !puts {
				t.Fatalf("%s: the title says nothing at %s", r.is, at)
			}
			if puts {
				x[k] = v
			} else {
				delete(x, k)
			}
		case []any:
			i, err := strconv.Atoi(k)
			if err != nil || i >= len(x) {
				t.Fatalf("%s: no %s", r.is, at)
			}
			if puts {
				x[i] = v
			} else if m, ok := above.(map[string]any); ok {
				m[last] = append(slices.Clone(x[:i]), x[i+1:]...)
			} else {
				t.Fatalf("%s: %s", r.is, at)
			}
		default:
			t.Fatalf("%s: nothing at %s", r.is, at)
		}
	}
	return docs
}

// Every condition of the contract's check, one by one: of a title that goes,
// one change of what the condition reads keeps the original for the key it
// names, or doesn't, as the row says; and the record logic answers the same
// question with the same keys and the same reasons.
func TestEveryConditionOfTheCheckKeepsByItsName(t *testing.T) { askRows(t, contractRows) }

// askRows asks the port each row, and the record logic all of them.
func askRows(t *testing.T, rows []contractRow) {
	t.Helper()
	contractFiles(t)
	var ask []any
	var mine []map[string]string
	for _, r := range rows {
		docs := r.changed(t)
		reads := []any{}
		if x, has := docs["read"]; has {
			reads = append(reads, x)
		}
		q := []any{docs["version"], docs["source"], docs["package"], docs["probe"], reads}
		b, err := json.Marshal(q)
		if err != nil {
			t.Fatal(err)
		}
		doc, err := DecodeDoc([]byte(`{"q": ` + string(b) + `}`))
		if err != nil {
			t.Fatal(err)
		}
		of := pyList(pyGet(doc, "q"))
		var packages []any
		if of[2] != nil {
			packages = []any{of[2]}
		}
		standing := ""
		if of[2] == nil {
			standing = "no package"
		}
		got := VersionGate(VersionGateOf{Version: of[0], Sources: []any{of[1]}, Package: of[2], Standing: standing, Packages: packages,
			Probes: []any{of[3]}, Reads: [][]any{pyList(of[4])}})
		ask, mine = append(ask, append(q, standing)), append(mine, got)
		want := strings.Fields(r.keeps)
		if len(want) == 0 && len(got) > 0 {
			t.Errorf("%s: kept for %v; want it let go", r.is, got)
		}
		for _, k := range want {
			if _, has := got[k]; !has {
				t.Errorf("%s: kept for %v; want it kept for %s", r.is, got, k)
			}
		}
	}
	in, err := json.Marshal(ask)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(contractPython(t), "-I", "-B", "-c", `import importlib.util, json, sys
s = importlib.util.spec_from_file_location("rec", sys.argv[1]); m = importlib.util.module_from_spec(s); s.loader.exec_module(m)
out = []
for version, source, package, probe, reads, standing in json.load(sys.stdin):
    out.append({k: w or "" for k, w in m.version_gate(version, [source], package, standing or None, [package] if package else [], [probe], [reads]).items()})
print(json.dumps(out))`, recordLogicFile)
	cmd.Stdin = strings.NewReader(string(in))
	said, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var theirs []map[string]string
	if err := json.Unmarshal(said, &theirs); err != nil || len(theirs) != len(mine) {
		t.Fatalf("%v: %d answers of %d", err, len(theirs), len(mine))
	}
	for i, r := range rows {
		if a, b := saidWhy(mine[i]), saidWhy(theirs[i]); a != b {
			t.Errorf("%s: the port says %s, the record logic %s", r.is, a, b)
		}
	}
}

// saidWhy is an answer of the check in one line, its keys in order.
func saidWhy(held map[string]string) string {
	var out []string
	for k, why := range held {
		out = append(out, k+": "+why)
	}
	sort.Strings(out)
	return strings.Join(out, "; ")
}
