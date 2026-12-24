#!/usr/bin/env python3
"""Validate a zaentrum library v2 tree against the JSON Schemas and the rules that span files.

Usage:
  validate-library-v2.py [--check-media | --check-checksums] [--schemas URL-or-dir] [--shard AA ...]
                         ROOT [ROOT ...]

ROOT is a folder holding movies/, series/ and people/. In v2 the database is the working copy and
this tree is the record that can rebuild it: every file is either written once (item, source,
version, package, event, extra) or replaced whole by the one service that owns it (metadata,
person). Nothing here is merged, so the rules below are about records agreeing with each other and
with the bytes beside them, never about a document being up to date.

  layout       only movies/, series/ and people/ at the root, beside entries whose name begins with a
               dot — .work/, where the platform keeps what is not the record — which are not looked
               at, and, as a note until the migration's cleanup moves them aside, the folders of the
               store before the library (media/, packages/, extras/, incoming/); shard folders of two
               characters; itemId
               and personId equal the folder name and its shard; an item folder holds only item.json,
               checksums.sha256, metadata.json, metadata/, sources/, versions/, events/, extras/ (a
               series: episodes/ instead of sources/ and versions/; an episode: no extras/) — so no
               media can sit in the item folder; every source and every event is a folder of its own
  covered      every write-once folder proves its records: an item folder's checksums.sha256 lists
               exactly item.json, a source folder's lists exactly source.json, its probe and its
               sidecars, an event folder's exactly event.json, and each digest matches the file; a
               version is one chain — .complete holds sha256:<hex> of package.json, package.json the
               hash of checksums.sha256, and checksums.sha256 lists version.json beside the package
               files and never .complete, package.json or itself. Projections are not covered: they
               are replaced whole, and an image's name is its own hash
  people       a person folder holds person.json and the images it lists, at most one portrait of them
               primary; a death is not before the birth; a credit whose person has no folder is a
               note, not an error, because the person may not have been projected yet
  versions     every version is a folder under versions/ whose name is its versionId; its sourceIds
               name source records that exist and its originalFiles are those sources' file names,
               each with its fixity while it is kept (a source without one says why in probe.note);
               package.json exists exactly when .complete does, and a version taken in before anything
               packaged it holds its originals alone, and the subtitles attached to it since in its
               subs/ — no package, and nothing unfinished; a package is canonical exactly when
               the version keeps no original; lossless means no losses; chapters are ordered and
               kept when the original carried them; every track — a 5.1 companion's too — says what
               it is for and the playlist flags do not contradict it; a rendition is in an audio group
               the HLS layout names; a video rendition whose init segment carries HDR10 static
               metadata says it is in PQ; a subtitle made from a sidecar names one a source of the version
               keeps, and an extra's never does; a source a version is made of whose original no version
               folder lists (one a version-removed event removed counts while its folder is there) and
               no original-deleted event names is gone outside the record: a note
  names        no record names a file as it arrived, and no file in the record is named so: a source's
               file.name, a version's and an extra's originalFiles and what an extra was packaged from
               are original.<ext>, or original-<n>.<ext> for a part, a source's sidecars are copies of
               subtitle files named subtitle-<n>.<lang>[.forced][.sdh].<ext>, without originalName, a
               source says nothing of where its original came from (origin), no record keeps a
               container title tag, and a probe names its file as its record does and keeps no title
               tag either — library-v2-neutral-names.py gives a tree written before 2026-10-08 the names
  metadata     same item and type as item.json, and reference ids of its type; every image exists
               with the recorded hash, size, content type and dimensions, is named by its own content
               hash, is listed once as each kind it is — bytes of several kinds share one file — and
               nothing unlisted sits in metadata/ (the same for a person's images beside person.json);
               at most one image of a kind is primary, in a series one per kind and season;
               library.primaryVersionId and library.versionLabels name versions that are really there
  series       an episode names its enclosing series, agrees with it on the reference id, numbers
               itself consistently, does not collide with another episode, and sits in a season the
               series' metadata lists; its own numbering does not contradict the numbers item.json
               was created with, and no two episodes claim one place in one ordering
  covering     one file, several episodes: a source's covers lists the episodes its file holds, the
               holder first — the episode whose folder keeps the source — and the others after it in
               episode order, and a movie's file covers none; an episode whose projection names a
               holder (library.coveredBy) is a later episode of the holder's season, keeps no source
               or version of its own, is listed by a source of the holder, plays and labels only
               versions of the holder (primaryVersionId, versionLabels) — the one it plays made from
               a source that covers it — and the holder's numbering ends (episodeEnd) at the place of
               the last episode it covers, a covered episode's own at none. A covers entry no
               projection agrees with — an episode unlinked since, or never recorded — an episodeEnd
               no covered episode explains, and a holder whose file has no source yet are notes
  events       the folder name is the event's own moment, eventId and kind; every source, version, package
               and extra it names exists, or is a version a version-removed event of the same item
               removed — or that version's package, by the packageId an event of the item pairs with
               it — because the events that named a version are its history and stay valid once it is
               gone (a version-removed or extra-removed event's own subject may be gone, and a folder
               it names is ignored altogether, an extra's with a note for the sweep; an episode has no
               extra to remove); a deletion names one of its
               version's own sources when it names one — and always when the version never kept the
               original in its folder, so it was deleted outside the record — and accepts no more than
               the deletion gate — what every source of the version is, minus what its package carries,
               both computed here from their records and the kept probe with the same code every reader
               computes it with (the shared gate block), and never taken from an essence a record
               states: a loss a record states and none was computed is held too — and never one of
               NEVER_ACCEPTED (closedCaptions, interlaced, package: no whole and current package,
               records: a record or a probe that can't be read or contradicts another, duration: a
               package not known to be as long, copiedPicture: one whose picture is no known encoder's,
               sources: one not known to be made of every original of its version, soundStart: one
               not known to start each sound where the original has it, pictures: one not known to
               have every picture); one dated 2026-12-23 or later accepts every loss there is and
               deletes no original the gate keeps (where the sounds start, the pictures and the lines
               of a subtitle from 2027-01-01 on, a note before), one dated 2026-11-16 or later none it
               keeps by the captions, the fields, the closed lists or a record that can't be read, and
               one before is a note of what was lost; the read a deletion carries (captionsRead) tells
               none — by the plan, the six windows at their places, on frames of their own, each of
               half its packets and 24 frames, or the whole picture, over its record's span, and a
               scan of every packet that found no caption signature —, reports a
               span that is its record's within a frame step and 0.5 s, counted no interlaced frame and
               is dated no later than the deletion - every such event, whatever became of its version,
               its source's every read in the item counted; a
               package-superseded event names a successor that exists in another version folder
  captions     a source's essence knows its closed captions exactly when the shared rule says so
               (captions_known; one that says none by its windows alone, from before record logic 12,
               is a note), carries them when a stream, the signature, a scan or a window says so, and is
               in fields where a window counted interlaced frames; a caption window counts no more
               frames than it decoded; a source's kept probe is a probe that gives no key twice, its
               offList what the closed lists say of it, its picture the probe's film (film_of), of its
               codec and its field order; no record gives NaN or Infinity
  JSON         no record gives a key twice
  extras       bonus material sits in extras/<extraId>/ inside its movie or series, never an
               episode; each folder is named by its extraId and holds extra.json, the originals it
               names and/or a package (hls/ subs/ trickplay/); originals describes exactly the files
               originalFiles names, and packagedFrom the ones a package that keeps none was made from; its checksums.sha256 lists extra.json and every file beside it,
               the originals included, and never itself, package.json or .complete; a packaged extra
               closes the chain a version does and carries no trailers, one that keeps only its
               original is finished by its checksums file, and one that never finished is a note;
               only a series' extra names a season, and only one the series' metadata lists;
               library.extras names extras that are there
  checksums    the checksums file matches its recorded hash and file count; a package adopted with
               its checksums pending has no checksums file yet and is a note, counted (pending) —
               and a problem with --no-pending, once a migration says every one is filled
  --check-media  no file under an item folder is a hard link shared with another path — but, with
               --shared-originals, a version's original, which a migration that keeps the old
               library beside this one leaves under its old path too (a note, counted); every
               original a version names is there with its size and qh1, unless an original-deleted
               event covers it — in which case it must NOT be there; every rendition folder, 5.1
               companion, subtitle, subtitle HLS rendition, master playlist and trickplay sheet a
               package names exists and the cues cover the duration;
               checksums.sha256 lists exactly version.json and the package's files, with their total
               size (pending, the folder holds the files and the bytes the record counted) — a
               subtitle attached to the version, after its package completed or while it was taken in
               before anything packaged it, named by its bytes as
               subs/attached-<sha256>.<lang>[.forced][.sdh].vtt, is no file of a package, and is
               counted (attached) — and an extra's lists files of that total; an extra's every
               original has the size and qh1 extra.json records
  --check-checksums  also hash every package file and every file an extra's checksums list, an
               extra's originals against the sha256 extra.json records, and each attached subtitle
               against the hash its name gives it (implies --check-media)

The schemas are loaded from the library/v2 folder next to this tool by default; pass
--schemas https://zaentrum.github.io/schemas/library/v2 to use the published copies.
Needs: pip install "jsonschema[format-nongpl]>=4.23" referencing
"""
import argparse, datetime, hashlib, json, os, re, sys, urllib.request
from jsonschema import Draft202012Validator, FormatChecker, validators
from jsonschema.exceptions import best_match
from referencing import Registry, Resource

HERE = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "library", "v2")
NAMES = ["defs", "item", "metadata", "person", "source", "version", "package", "event", "extra"]
DOCUMENTS = ["item", "metadata", "person", "source", "version", "package", "event", "extra"]
BASE = "https://zaentrum.github.io/schemas/library/v2/"

CATEGORIES = (("movies", "movie"), ("series", "series"))
ROOT_ENTRIES = {"movies", "series", "people"}
# The folders of the store the platform kept before the library, at the same root: the migration
# empties them of everything the catalog knows, and its cleanup moves what is left to .work/legacy/.
OLD_STORE = ("media", "packages", "extras", "incoming")
SUMS = "checksums.sha256"
# a version's original, relative to its item folder: versions/<versionId>/original[-n].<ext>
SHARED_ORIGINAL = re.compile(r"^versions/[^/]+/original(-\d+)?\.[a-z0-9]+$")
ITEM_ENTRIES = {"item.json", SUMS, "metadata.json", "metadata", "sources", "versions", "events", "extras"}
SERIES_ENTRIES = {"item.json", SUMS, "metadata.json", "metadata", "episodes", "events", "extras"}
VERSION_ENTRIES = {"version.json", "package.json", SUMS, ".complete", "hls", "subs", "trickplay", "trailers"}
PACKAGE_DIRS = ("hls", "subs", "trickplay", "trailers")
# An extra's package is the folders of a version's, without trailers: a trailer of its own is an extra.
EXTRA_DIRS = ("hls", "subs", "trickplay")
EXTRA_ENTRIES = {"extra.json", "package.json", SUMS, ".complete", *EXTRA_DIRS}
# Each link of a version's chain holds the hash of the next one down, so none of them can be listed by
# the checksums file it sits above.
CHAIN = (".complete", "package.json", SUMS)
EVENT_KINDS = ("original-deleted", "version-removed", "package-superseded", "source-removed", "extra-removed", "note")
EVENT_FOLDER = re.compile(r"^(\d{8}T\d{6}Z)-([0-9a-f]{8})-(" + "|".join(EVENT_KINDS) + r")$")
OLD_EVENT_FILE = re.compile(r"^\d{8}T\d{6}Z(?:-[0-9a-f]{8})?-(" + "|".join(EVENT_KINDS) + r")\.json$")
SUM_LINE = re.compile(r"^([0-9a-f]{64})  (.+)$")
COMPLETE = re.compile(r"^sha256:[0-9a-f]{64}$")
UPGRADE = "library-v2-upgrade.py upgrades a tree from before 2026-10-02 (b) in place"
UUID = re.compile(r"^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")
VTT_CUE = re.compile(r"^(\d+):(\d\d):(\d\d)\.(\d{3}) --> (\d+):(\d\d):(\d\d)\.(\d{3})")
OS_ARTEFACTS = re.compile(r"^(\.DS_Store|\._.*|Thumbs\.db|desktop\.ini|@eaDir|\.@__thumb|#recycle|\.AppleDouble)$")
EXT_TYPE = {"jpg": "image/jpeg", "png": "image/png", "webp": "image/webp"}
IMAGE_NAME = re.compile(r"^([0-9a-f]{64})\.(jpg|png|webp)$")
SWEEP = "library-v2-sweep.py collects it once it is older than the grace period"
# The names the library gives an original — in a version's or an extra's folder, in its source's record,
# among what an extra was packaged from — and the copy a source keeps of a subtitle file that came with it:
# nothing of the name either arrived under, and only [a-z0-9.-]. libv2_records.py makes them.
ORIGINAL_NAME = re.compile(r"^original(-[0-9]+)?\.[a-z0-9]{1,8}$")
SUBTITLE_COPY = re.compile(r"^subtitle-[0-9]+\.[a-z]{2,8}(\.forced)?(\.sdh)?\.[a-z0-9]{1,8}$")
# A subtitle attached to a version after its package completed — or while it is taken in, before anything
# packaged it — relative to the version folder: in its subs/, named by the hex sha256 of its bytes, its
# BCP 47 language in lower case and its flags. It is no file of a package, and no checksums list it: its
# name is its check. libv2_records.py
# (ATTACHED_SUBTITLE_RE) and katalog-manager, which writes it, read the name the same way.
ATTACHED_SUBTITLE = re.compile(r"^subs/attached-([0-9a-f]{64})\.[a-z0-9]+(-[a-z0-9]+)*(\.forced)?(\.sdh)?\.vtt$")
NEUTRAL ="library-v2-neutral-names.py gives a tree written before 2026-10-08 the names the library gives its files"
ID_KEYS = {"schema", "itemId", "seriesId", "sourceId", "versionId", "packageId", "eventId", "personId", "file",
           "path", "dir", "vttPath", "manifestPath", "originalFile", "name", "language", "type", "kind",
           "tmdbMovie", "tmdbTv", "tmdbSeason", "tmdbEpisode", "tmdbCollection", "imdb", "tvdb", "tmdbPerson",
           "sha256", "qh1", "ref"}
FREE_TEXT = {"overview", "tagline", "notes", "note", "detail", "reason"}
INT64 = (-(1 << 63), (1 << 63) - 1)


# ==== the deletion gate, shared ====
# From here to the end of this block the text is the same, byte for byte, in tools/libv2_records.py,
# tools/validate-library-v2.py and tools/library-v2-rebuild.py: every reader computes the gate with it, and
# test-library-v2-tools.py holds the three copies equal. It needs nothing but the modules json and re.
#
# A picture's closed captions are read in windows, by ONE plan for every reader: library/v2/caption-windows.json,
# whose bytes are CAPTION_PLAN_JSON here, held to the file by test-library-v2-tools.py and to its pinned sha256
# by every repository that vendors it. It is data the code checks itself against, not configuration: nothing
# reads it at run time from a path a setting could change. The plan's span is what the gate knows without
# reading (plan_of: the stored probe's picture start_time + duration); the start, then 10, 30, 50, 70 and 90 %
# of it, each but the start at most CAPTION_TAIL_S short of its end (plan_places), CAPTION_PACKETS packets
# each, at least CAPTION_MIN_FRAMES of them decoded (half, and 24 at least), each starting at its place by
# the plan's slack (window_lands: max(10 s, gop + 0.5 s), up to 30 s before it where no keyframe lies between,
# of a gop of 0 within the tolerance alone). A read whose span is not the plan's within the tolerance
# (caption_tolerance: a frame step and 0.5 s) tells nothing. Where two places lie closer than a window reaches (plan_short), the picture is read
# whole (a window that says so, whole, and counts its packets), and tells none only where every packet of it
# was decoded (windows_tell_none). Windows are samples: they never tell none alone. None is told only where a scan
# of every packet of the picture (the plan's scan: captionScan of a record, scan of a deletion's captionsRead),
# asked for when a deletion is considered, tells none beside them (read_tells_none); a read without one is not known.
CAPTION_PLAN_JSON = r'''{
  "schema": "zaentrum.library.caption-windows/2",
  "note": "The plan every reader of an original's closed captions reads its windows by, and the data it checks itself against: not configuration. tools/libv2_records.py carries these bytes in its code and its tests hold them to this file; every other reader vendors this file, pinned by its sha256, and a copy that differs fails its build. No installation edits it, and nothing reads it from a path a setting could change.",
  "start": true,
  "at": [0.1, 0.3, 0.5, 0.7, 0.9],
  "minRate": 1,
  "endTolerance": {"frameSteps": 1, "s": 0.5, "words": "frameStep + 0.5: one frame step of the picture plus 0.5 s, the same on every side: both the start and the end of a read's measured span, and both the first frame and the end of a whole read, lie within it of the plan's span"},
  "tailS": 30,
  "packets": 48,
  "minFrames": 24,
  "packetsShare": 0.5,
  "gopPackets": 1200,
  "placeSlack": {"s": 10, "gopPlus": 0.5, "backS": 30, "words": "a window's first frame lies within max(10 s, gop + 0.5 s) of its place, before or after it; or up to backS before it where the packets from its seek show no keyframe between its first frame and its place (keyframeBefore); of a gop of 0 a window counts only at its own place, within endTolerance"},
  "shortReach": {"packets": 48, "gop": true, "s": 0.5, "words": "packets x frameStep + gop + 0.5"},
  "wholeLeadingMax": 16,
  "again": {"gop": true, "words": "a window that decoded fewer frames than it needs (packetsShare, minFrames) is read once more, packets and the packets of a gop (gop / frameStep) from the same place, the start's from the file's first packet: in a transport stream a seek lands between two keyframes, and a decoder gives nothing before the next. What the second read decoded is the window where it is more; it counts by the same rules"},
  "soundTail": {"maxS": 10, "frameSteps": 1, "words": "where the stored probe is Matroska and gives the picture no duration, its picture may end up to maxS before the file: where every tag of the picture that starts DURATION is a time h:mm:ss.f, the longest of them is where it ends, that is more than endTolerance and at most maxS before the file's end, and a sound's own such tag ends within endTolerance of the file's end. The scan of its packets then ends within frameSteps of that tag, to a millisecond, not within endTolerance: a tag that is short would else let a package be short by as much again. Any other picture ends where the file does, and is held where it doesn't; so is one that runs on past such a tag, or starts late in a file whose tags count from its own start"},
  "bounds": {"threads": 1, "addressSpaceMiB": 1280, "cpuS": 600, "timeoutS": 180},
  "scan": {
    "form": 5,
    "codecs": {"h264": "sei", "hevc": "sei", "av1": "t35", "mpeg1video": "userData", "mpeg2video": "userData"},
    "signatures": {"t35": ["b500314741393403", "b500314741393404", "b500314741393405"], "sei": ["b500314741393403", "b500314741393404", "b500314741393405", "04..b5002f03"], "userData": ["000001b24741393403", "000001b2434301f8", "000001b20301", "000001b20381", "000001b20502", "000001b2bb02", "000001b29902", "000001b24741393404", "000001b24741393405", "000001b20209", "000001b20602", "000001b273522106"]},
    "hdr10plus": ["b5003c000104"],
    "firstFrame": [48, 480],
    "bounds": {"threads": 1, "addressSpaceMiB": 1280, "cpuS": 7200, "stallS": 120, "timeoutS": 21600},
    "words": {
      "read": "every packet of the picture, none decoded, from the file's first to its last - those before the first keyframe and those an MP4's edit list hides among them - searched for the signatures of its codec's kind (codecs), across the packets' borders too. A signature is bytes in hex, two digits a byte, and .. is one byte of any value. t35, A53 cc_data in an ITU-T T.35 message (country b5, provider 0031, GA94, type 3) as AV1 carries it, and beside it the two other kinds of line 21 data GA94 carries, additional EIA-608 data (type 4) and luma PAM data (type 5); sei, the same as H.264 and HEVC carry it, prefix or suffix, and DirecTV's message (country b5, provider 002f, type 3) behind its SEI payload type 04 and its size of one byte: the message's four bytes alone would be met by chance in every few GB, the five fixed ones in about one file in eleven of 100 GB, which is kept then without need; userData, A53, DVD, SCTE-20 and Dish Network (05 02) captions in an MPEG-1 or MPEG-2 picture's user data, every form a release of ffmpeg's decoder reads - an older one not the last, so a decoded window may show none of it -, and the forms it does not: the two ReplayTV recorders write (bb 02, 99 02), GA94 of types 4 and 5, and what other readers of captions know, Divicom's (02 09), DirecTV's (06 02) and a GXF file's line 21 packets (73 52 21 06). A picture of a codec that is not in codecs is not scanned, and is not known. The same packets, of every codec, are searched for HDR10+ (hdr10plus): SMPTE ST 2094-40 in an ITU-T T.35 message, country b5, provider 003c, code 0001, application 04. A scan of form 1 did not look for it, nor hash the file; one of form 2 said where what it read ends (endsAt) without a look at what lies among a Matroska file's attachments and cues, and one of form 3 without one at its tracks, its chapters and its tags' binaries, at what lies among an MP4's tables and at where they say its samples are, and at an AVI's index; one of form 4 did not say when its picture and its sounds start",
      "record": "{form, codec, complete, packets, span, captions, hdr10plus, sizeBytes, qh1, sha256, endsAt, chapters, firstFrame, subtitles, starts}: form, this form's number; codec, the codec the picture was read as; captions, whether a packet carries a signature, true being enough on its own however far the scan came; complete, whether it was read to its end without an error, a line on stderr or a bound hit, the file the same after it as before; packets and span, of a complete scan, how many packets it read and their first presentation time to the last one's end; sizeBytes and qh1, required of a complete scan, the size and the qh1 (sha256(first 64 KiB || last 64 KiB || uint64be(size)), as a source record's file.fixity writes it) of the file it read, both taken from the open file it read, before the first packet and again after the last, never from a path before or after: what binds the scan to the file; hdr10plus and sha256, required of a complete scan from form 2 on, whether a packet carries the signature of HDR10+, and the sha256 of every byte of the file, read from the same open file after the packets and before the last look at it: a qh1 is of the file's two ends alone; endsAt, where what the packets are of ends in the file, in bytes from its start, the file's size where nothing else is in it: a Matroska file's one segment, an MP4's one movie, each byte of whose data its tracks' tables name, counted once, an AVI's chunks, each with at most 64 KiB in parts no reader looks at (free boxes, void elements, junk, data no table names, what stands among an MP4's tables or behind their entries, a Matroska tag's binary, what is no entry of an AVI's index) and 1 MiB of metadata around the tables, a Matroska file with 1 MiB of cues at most and as many attached files and tracks as the probe lists, what lies beside those among its attachments being in a part no reader looks at; zeros, read as such, hold nothing and count for none, up to 16 MiB of them in a Matroska file's voids before its first cluster, room kept for an index, or behind an MP4's last box where its tables name no more than its data holds and nothing in it says that a part of it lies there; a transport stream's packets to the last byte, with at most 64 KiB of streams the probe does not list; left out where that can't be told; chapters, of a Matroska file, how many it holds, those of every edition, those in a chapter and those behind its clusters counted: a probe lists fewer of them, and the version's record keeps those the probe lists, so another number is a loss of its own (chapters), and so is none given; firstFrame, {primaries, transfer, matrix, sideData}, what the first decoded frame of the picture says of its light, its colours by ffprobe's names, null each where it says none, and the types of its side data: the frame of the first of as many packets as firstFrame's first number, or as its second where those give none, read from the same open file; subtitles, required of a complete scan from form 5 on, [{index, events}], one for each subtitle stream of the file, none where it has none: events, how many of its packets hold a line or a picture, counted in the second reader's read of the packets, null where they don't tell it (a transport stream's, one for a part of a picture; teletext, its pages over and over); and starts, required of one from form 5 on too, [{index, at, priming}], one for the picture and one for each sound of the file: at, when it starts, in seconds on the file's own timeline, to a thousandth: the picture at the presentation time of its first keyframe, a sound at that of its first packet; its decoding time where the container keeps no other (an AVI); null where no packet tells it; priming, how long the samples are that the sound's codec put in front of it, in seconds, to a thousandth, never counted in at: of a Matroska file the probe's initial_padding over its sample_rate, of an MP4 the first packet's skip_samples times the stream's time_base, the whole fraction, as they count in the track's timescale and not in the sample_rate, null where that is no fraction above 0, 0 of any other container, which has no word for them, and of the picture, null where that can't be told. One release of ffprobe takes them off a sound's start and another doesn't, but these are the same in all; the gate asks a package to be in step by both. at is taken from that same read of the packets, which passes over an MP4's edit lists, so of an MP4 from one more read of the first packets of each, as those lists have them: of pictures they hide, the first one behind them that is shown, null where more packets follow than were read and fewer than wholeLeadingMax of those read lie behind it. A probe reads the first few MB of a file alone, and may give a stream whose first packet lies behind them the start of another: no start_time of it says where a sound starts (soundStart). A probe may give the colours a container writes, and a stream may say others, or have HDR10 metadata no container lists: the wider range of the two counts; what one of them leaves open, naming no transfer but a sign of another range than SDR, is not known, unless the other names PQ or HLG; a transfer on no list in either, or PQ in one and HLG in the other, is not known whatever else is said; and a scan that doesn't say it leaves the range unknown (videoRange). The windows of a read name the file they were read of the same way, sizeBytes and qh1 beside them (a record's captionSizeBytes and captionQh1), taken from the open file before the first window and again after the last, and each counts its interlaced frames (interlacedFrames): windows that name no file, or leave a count out, tell nothing, and those of another file than the record's hold the original, whatever the scan beside them says. A source record keeps a scan only where it is complete or captions is true, and one of an older form whose captions is false counts as no scan",
      "none": "a scan tells none only where it can be read whole as record says, with no key but its own, its sizeBytes and its qh1 are both the source record's (file.sizeBytes, file.fixity.qh1; a record without either is one no scan speaks for), its sha256 is the record's where that gives one (file.fixity.sha256), its endsAt is its sizeBytes, its form is this one, its codec is in codecs and is the stored probe's picture's, it is complete, captions is false, packets is at least the number of pictures the container says it holds (the most any count of the stored probe's picture says, nb_frames or a tag that starts NUMBER_OF_FRAMES, each in digits alone; none given holds nothing, one that can't be read tells no none), packets x frameStep >= end - start - endTolerance, and both ends of its span lie within endTolerance of the plan's, the end within a frame step where the picture's own tag gave the plan's (soundTail)",
      "notSeen": "a scan that tells none tells it of these signatures and of nothing else. Closed captions it does not see, and no decoded window does either unless its decoder exports them: a T.35 message of another country, provider or identifier than those above, DirecTV's of 255 bytes or more, or one in an SEI message of another payload type (a user data unregistered one, type 5, among them); user data of an MPEG-1 or MPEG-2 picture that begins otherwise; captions in the picture itself, line 21 in its first lines or text burnt in; data a container keeps beside a packet and not in it (a Matroska block's additions); a part of the file its demuxer does not hand on (samples of a second description), but for what endsAt says; and anything in a stream that is encrypted. Streams of captions of their own, and heights that keep line 21, are the closed lists' to say. Nor does hdr10plus see what a container keeps beside a packet, or another maker's metadata of a scene's light, but what the first frame has of it. firstFrame is that one frame alone: a picture whose range or metadata change behind it says no more than its beginning",
      "when": "only when a deletion of the original is considered, never for every analysis: it reads every byte of the original. A read without a scan is one of windows alone, and is not read again to be safe: it is not known"
    }
  },
  "words": {
    "picture": "the stored probe's film: its one video stream that is no cover by the closed lists' rule, a cover being all of these - marked as an attachment (the attached_pic disposition as the number 1 or true, or both a filename and a mimetype tag, never one alone), of a cover's codec (mjpeg, png, bmp; its mimetype, where it has one, image/*, and never in the codec's stead), of at most one frame by every count it is given (nb_frames, a tag that starts NUMBER_OF_FRAMES), each in digits alone - a count that is there but can't be read is no cover's - and of no length of its own (no tag that starts DURATION) -, wherever a cover lies; any other video stream may be the picture: where none is, or two could each be it, there is no plan",
    "end": "the stored probe's picture start_time + duration; the format's start_time where the picture gives none; where it gives no duration, the record's container.durationMs, and the format's duration only where the record gives none; but for a Matroska file whose sound runs on after the picture, the end its own tag gives the picture (soundTail)",
    "frameStep": "one over the stored probe's picture avg_frame_rate, or its r_frame_rate only where avg_frame_rate is exactly the text 0/0, each a ratio num/den of digits alone (no space, sign or point): what the gate can know without reading; an avg_frame_rate that is missing or no such ratio gives no plan, with no fallback to r_frame_rate, and so does a stated rate below minRate frames a second (0/1 among them); without a plan the read is not known; no reader measures a frame step of its own, which the gate could not check",
    "wholeComplete": "packets - leading <= frames <= packets: leading the stream's own leading pictures, the packets before its first keyframe in decode order and the first gop's packets timed before that keyframe, at most wholeLeadingMax; a decoder that outputs the leading pictures too is complete as well; a read that gives no leading is not complete; every picture it decoded has a time; and its packets at frameStep cover the plan's span within endTolerance (packets x frameStep >= end - start - endTolerance)"
  },
  "rule": "The picture is the stored probe's film by the closed lists' cover rule (picture); where two streams could each be it there is no plan. The plan's span is what the gate knows without reading: from the stored probe's picture start_time (the format's where the picture gives none) to that plus its duration (where the picture gives none, the record's container.durationMs, and the format's duration only where the record gives none; of a Matroska file whose sound runs on, the end its tag gives the picture, soundTail); frameStep is one over the stored probe's picture avg_frame_rate, or its r_frame_rate only where avg_frame_rate is exactly 0/0 (frameStep); where avg_frame_rate is missing or no ratio, or the probe states a rate below minRate frames a second, there is no plan, and the read is not known. A number that is NaN or Infinity is no number stated. A read places six windows on it: the start, at the start itself, never capped by the tail; then each of at, at start + at x (end - start), at most tailS short of the end and never before the start - never half the span or any other share of it. A reader measures the end of the picture's last video packet, and the first frame of its start: a read whose measured span does not lie with both its start and its end within endTolerance of the plan's start and end fails, and tells nothing; it reports its span beside the file's length (duration), and a validator holds the span a read reports to its record's plan within endTolerance. gop is the longest run between two keyframes among the picture's first gopPackets packets, at frameStep, and 0 where they list fewer than two keyframes; a read reports it, and one whose gop is above gopPackets x frameStep is not known. Each window decodes packets packets from the keyframe its seek lands on, once more and further where they gave too few frames (again), and counts only where it decoded at least packetsShare of them and at least minFrames frames, and its first frame lies at its place by placeSlack. The six tell none only where all six are such windows, one at each place, none shows captions, and their spans, in the order of their places, are disjoint and rise: a file whose gop is 0 never tells none of windows that overlap or don't start at their own places. Where two of the places lie closer than shortReach (packets x frameStep + gop + 0.5 s), as on a span too short for six disjoint windows at most tailS short of its end, the read is the whole picture, every packet decoded: one window at 0, whole: true, with its frames, its packets and its leading pictures (leading) counted. It stands for the six, and tells none only where it is complete by wholeComplete - it decoded every packet but the stream's own leading pictures, the packets before its first keyframe in decode order and the first gop's packets timed before that keyframe, at most wholeLeadingMax, or those too -, none shows captions, and its first frame and its end lie within endTolerance of the plan's start and end. A record tells the two apart by their shape: six windows, or one whole window alone; a picture whose places lie closer than shortReach tells none by a whole read alone, and a whole read of a picture long enough for six windows is accepted too: it is the stronger proof. Every read, a window's, the keyframe listings, the end's and the short picture's whole read alike, runs under the same bounds, on every side: threads decoding threads, addressSpaceMiB of address space, cpuS of CPU time and timeoutS seconds of wall time for each read; a bound that is hit means not known, never none. The scan of every packet (scan) is not bound by these: it has bounds of its own. Windows are samples, and any decoded read shows only what its decoder exports: captions that lie only between two windows, before the first keyframe, after the last window or in an SEI the decoder does not export are not seen. So windows, or a whole read, that show captions are enough to say them, and never say none alone: none is told, of any codec, only where the read tells none as above and a scan of every packet of the picture tells none too (scan, none). Any other read is not known, and the original is kept."
}
'''
CAPTION_PLAN = json.loads(CAPTION_PLAN_JSON)
CAPTION_PACKETS = CAPTION_PLAN["packets"]
CAPTION_WINDOWS = (0.0, *CAPTION_PLAN["at"]) if CAPTION_PLAN["start"] else tuple(CAPTION_PLAN["at"])
CAPTION_TAIL_S = float(CAPTION_PLAN["tailS"])
CAPTION_GOP_PACKETS = CAPTION_PLAN["gopPackets"]
CAPTION_MIN_FRAMES = max(CAPTION_PLAN["minFrames"], -(-CAPTION_PACKETS * CAPTION_PLAN["packetsShare"] // 1))
CAPTION_BOUNDS = CAPTION_PLAN["bounds"]
CAPTION_SCAN = CAPTION_PLAN["scan"]
# The closed lists of how closed captions and fields are carried, kept the same as the analyzer's, by its
# names: the containers (CONTAINERS, ffprobe's format_name); the codecs of the film's picture (VIDEO_CODECS),
# of them those whose packets carry A53 the decoder does not export (SCANNED_CODECS: HEVC's suffix SEI); one
# film, beside attached pictures (an image the container marks as an attached file, of no length of its own:
# COVER_CODECS); streams of captions of their own (CAPTION_CODECS, CAPTION_TAGS); the subtitle streams
# (SUBTITLE_CODECS) and data streams (DATA_CODECS, DATA_TAGS) that carry none; audio and attachments of any
# kind; and no picture of an analog capture's height, whose blanking lines keep line 21 (VBI_HEIGHTS). A file
# with anything off them is one whose captions and fields can't be told (off_list, in the analyzer's offList
# names: container:flv, stream:data:bin_data, video-streams:2, codec:vc1, picture:vbi-lines), and the gate
# keeps it.
CONTAINERS = ("matroska,webm", "mov,mp4,m4a,3gp,3g2,mj2", "mpegts", "mpeg", "avi")
VIDEO_CODECS = ("h264", "hevc", "mpeg1video", "mpeg2video", "av1")
SCANNED_CODECS = ("hevc",)
COVER_CODECS = ("mjpeg", "png", "bmp")
CAPTION_CODECS = ("eia_608",)
CAPTION_TAGS = ("c608", "c708")
SUBTITLE_CODECS = ("subrip", "srt", "ass", "ssa", "webvtt", "mov_text", "text", "microdvd", "hdmv_pgs_subtitle",
                   "dvd_subtitle", "dvb_subtitle", "dvb_teletext")
DATA_CODECS = ("scte_35", "timed_id3", "epg")
DATA_TAGS = ("tmcd",)
# And an MP4's chapter track (chapter_track), by this rule, the same words in the analyzer, the record logic and
# the check made before an original is retired: a data stream is the file's chapter track, and on the list, only where all of these hold in
# the stored probe: the container is the MP4 family (mov,mp4,m4a,3gp,3g2,mj2); the stream is codec_type data,
# codec_name bin_data, codec_tag_string text; the file has chapters; the stream's sample count (nb_frames)
# equals the number of chapters; and it is the file's only such stream. A probe that lacks the tag or the
# count leaves it off the list. A package loses no chapters by it: they come from the catalog's marks, the
# build hands them to the packager, and the version keeps them.
CHAPTER_CONTAINER = "mov,mp4,m4a,3gp,3g2,mj2"
CHAPTER_CODEC, CHAPTER_TAG = "bin_data", "text"
VBI_HEIGHTS = (486, 512, 608)
# The one word, of a picture's field order (ffprobe's field_order) and of a scan's found, that says a picture
# is whole frames, as it is written. Every other — tt, bb, tb, bt, unknown, a word not known here, the same
# word written otherwise, and no field order at all, which is how ffprobe's JSON gives an unknown one — says
# it may be in fields.
WHOLE_FRAMES = "progressive"
# What an original carries that a package can fail to carry, in the terms an original-deleted event accepts.
# 'chapters' is not here (the version keeps the marks, not the file); 'closedCaptions' and 'interlaced' are
# the gate's own rules, which no event accepts (deletion_gate).
LOSS_FLAGS = ("surround", "losslessAudio", "objectAudio", "hdr10Metadata", "dolbyVision", "stereo3d",
              "imageSubtitles", "styledSubtitles", "fonts", "closedCaptions")
LOSS_COUNTS = ("maxAudioChannels", "maxVideoHeight", "videoBitDepth", "subtitleTracks",
               "commentaryTracks", "commentarySubtitles", "audioDescriptionTracks")
LOSS_LANGUAGES = ("audioLanguages", "subtitleLanguages", "sdhSubtitleLanguages", "forcedSubtitleLanguages")


# The largest count the gate reads: a signed 64-bit whole number's, as every reader in every language holds one.
GATE_COUNT_MAX = (1 << 63) - 1


def gate_dict(v):
    """v where it is an object, else an empty one: what a record gives in another shape says nothing."""
    return v if isinstance(v, dict) else {}


def gate_list(v):
    """v where it is a list, else an empty one."""
    return v if isinstance(v, list) else []


def gate_number(v):
    """v where it is a finite number (no boolean, no text, no NaN or infinity, no whole number too large for a
    float), as a float, else None: not stated."""
    if not isinstance(v, (int, float)) or isinstance(v, bool):
        return None
    try:
        v = float(v)
    except OverflowError:
        return None
    return v if v == v and abs(v) != float("inf") else None


def gate_digits(v):
    """A count as a probe states it - a whole number from 0 to GATE_COUNT_MAX, or the same written in digits
    alone - as an int, else None: "1e3", " 900", "+900", "0x384", "1_0", 9.0 and ["900"] are no counts."""
    try:
        return gate_count(int(v) if isinstance(v, str) and re.fullmatch(r"[0-9]+", v) else v)
    except ValueError:  # more digits than Python reads as a number
        return None


def gate_mark(v):
    """Whether a disposition marks a stream: the number 1 or true, nothing else ("1", "0" or 2 are no mark)."""
    return v is True or type(v) is int and v == 1


def gate_count(v, top=None):
    """v where it is a whole number from 0 to GATE_COUNT_MAX (to top, where given), else None."""
    if not isinstance(v, int) or isinstance(v, bool) or not 0 <= v <= (GATE_COUNT_MAX if top is None else top):
        return None
    return v


def window_of(w):
    """One entry of a picture's or a read's caption windows as every reader reads it: (window, sound). sound: it
    is a window — an object whose at is a number from 0 to 1, start and end numbers, end not before start,
    frames a whole number from 0, captions a boolean (null too, of one that decoded no frame; never true of
    one), and interlacedFrames and repeatFrames, where it gives them, whole numbers from 0 to frames; a read of
    the whole picture (whole true) at 0, its packets (packets) a whole number from frames, its leading pictures
    (leading), where it gives them, a whole number from 0 to wholeLeadingMax; keyframeBefore, where
    it gives it, a boolean (the packets from its seek show no keyframe between its first frame and its place).
    window: the window as
    a record keeps it; of an entry that is no window, a failed one (frames 0, captions false, at its fraction
    where it has one), never left out."""
    d = w if isinstance(w, dict) else {}
    at, start, end = gate_number(d.get("at")), gate_number(d.get("start")), gate_number(d.get("end"))
    frames, captions = gate_count(d.get("frames")), d.get("captions")
    counts = {k: d[k] for k in ("interlacedFrames", "repeatFrames") if k in d}
    whole = {k: d[k] for k in ("whole", "packets", "leading") if k in d}
    keyed = {"keyframeBefore": True} if d.get("keyframeBefore") is True else {}
    sound = (isinstance(w, dict) and at is not None and 0 <= at <= 1 and start is not None and end is not None
             and end >= start and frames is not None
             and (isinstance(captions, bool) and not (frames == 0 and captions) or captions is None and frames == 0)
             and all(gate_count(v, frames) is not None for v in counts.values())
             and ("keyframeBefore" not in d or isinstance(d["keyframeBefore"], bool))
             and (not whole or whole.get("whole") is True and at == 0 and gate_count(whole.get("packets")) is not None
                  and whole["packets"] >= frames
                  and ("leading" not in whole or gate_count(whole["leading"], CAPTION_PLAN["wholeLeadingMax"]) is not None)))
    if not sound:
        a = at if at is not None and 0 <= at <= 1 else 0.0
        p = start if start is not None else 0.0
        return {"at": round(a, 3), "start": round(p, 3), "end": round(p, 3), "frames": 0, "captions": False}, False
    return ({"at": round(at, 3), "start": round(start, 3), "end": round(end, 3), "frames": frames,
             "captions": captions is True, **counts, **whole, **keyed}, True)


def caption_windows_of(windows):
    """The caption windows a manifest, a reading or a record gives, as a record keeps them (window_of), in their
    order, every entry: one that is no window is a failed one. None for anything that is no list."""
    return [window_of(w)[0] for w in windows] if isinstance(windows, list) else None


def windows_show(windows):
    """Whether a window of windows (as given) is one that decoded frames and shows captions."""
    return isinstance(windows, list) and any(s and w["captions"] for w, s in map(window_of, windows))


def gate_seconds(v):
    """A time or a length as ffprobe gives one ('12.345000') or a record keeps one (a number), as seconds, or
    None."""
    if isinstance(v, bool):
        return None
    try:
        t = float(v)
    except (TypeError, ValueError, OverflowError):
        return None
    return t if t == t and abs(t) != float("inf") else None


def frame_step_of(stream):
    """One over the frame rate of a probe's picture stream (the plan's frameStep), in seconds: its avg_frame_rate,
    or its r_frame_rate only where avg_frame_rate is exactly "0/0", each a ratio 'num/den' of digits alone (no
    space, sign or point). None - no plan - where the rate it takes is no such ratio, or below minRate frames a
    second (one a second, 0/1 among them: a slower one would stretch the tolerance past any window). An
    avg_frame_rate that is missing or no ratio gives none, and so does a slow one: r_frame_rate stands in for
    "0/0" alone."""
    ratio = lambda v: re.fullmatch(r"([0-9]+)/([0-9]+)", v) if isinstance(v, str) else None
    avg = gate_dict(stream).get("avg_frame_rate")
    m = ratio(gate_dict(stream).get("r_frame_rate")) if avg == "0/0" else ratio(avg)
    try:
        num, den = (int(m.group(1)), int(m.group(2))) if m else (0, 0)
        step = den / num if num > 0 and den > 0 else None
    except (ValueError, OverflowError):  # digits past what a number holds, or a step too large for a float
        return None
    return step if step is not None and 0 < step <= 1 / CAPTION_PLAN["minRate"] else None


def sha256_told(told, key="sha256"):
    """The sha256 a record names by key, None where it gives none that can be one."""
    value = gate_dict(told).get(key)
    return value if isinstance(value, str) and re.fullmatch(r"sha256:[0-9a-f]{64}", value) else None


def file_told(read):
    """(size, qh1) of the file a scan or a read-through read ({sizeBytes, qh1}), each None where it gives none a file
    can have."""
    return gate_count(gate_dict(read).get("sizeBytes")), sha256_told(read, "qh1")


def file_recorded(file):
    """(size, qh1) of the file block of a source record (file: {sizeBytes, fixity: {qh1}}), each None where it gives none
    a file can have. A qh1 anywhere else in it is none: a source record's fixity says it."""
    return gate_count(gate_dict(file).get("sizeBytes")), sha256_told(gate_dict(file).get("fixity"), "qh1")


def frame_counts(st):
    """Every count of its frames a probe's stream is given - nb_frames, a tag that starts NUMBER_OF_FRAMES, in any
    case -, each a whole number in digits alone (gate_digits), None where one is there but can't be read."""
    return ([gate_digits(st["nb_frames"])] if "nb_frames" in st else []) \
        + [gate_digits(v) for k, v in gate_dict(st.get("tags")).items() if str(k).lower().startswith("number_of_frames")]


def plan_of(probe, duration_ms=None, file=None):
    """The plan's span of the picture of a stored probe, as the gate knows it without reading: {start, end, told, step,
    codec, index, file, sha256, pictures}, told whether its own tag gave the end (picture_ends), codec its picture's
    codec_name, index its stream's, file the size and the qh1 of the
    record's file (its file block, file: file_recorded), sha256 what its fixity gives for one, in a list, empty where
    it gives none, and pictures how many pictures the container says it holds - the
    most any of its counts says (frame_counts), 0 where it gives none, None where one of them can't be read -, what a
    scan of its packets (scan_tells_none) and a read-through of its frames (frames_proven) are held to; start its picture's start_time (the format's where the picture gives none), end that plus its duration -
    where the picture gives none, the record's container.durationMs (duration_ms), and the format's duration
    only where the record gives none; or the end its own tag gives it, where the sound of a Matroska file runs on after
    it (picture_ends) -, step its frame step (frame_step_of); its picture the probe's film
    (film_of). None where the probe is no probe, has no film or more than one, or gives no start, length or
    frame rate: where the probe states no rate there is no plan,
    and no reader measures one of its own, which the gate could not check."""
    if not isinstance(probe, dict) or not isinstance(probe.get("streams"), list):
        return None
    fmt = gate_dict(probe.get("format"))
    picture = film_of(probe)
    if picture is None:
        return None
    start = gate_seconds(picture.get("start_time"))
    if start is None:
        start = gate_seconds(fmt.get("start_time"))
    length = gate_seconds(picture.get("duration"))
    if length is None or length <= 0:
        ms = gate_number(duration_ms)
        length = ms / 1000 if ms is not None and ms > 0 else gate_seconds(fmt.get("duration"))
    step = frame_step_of(picture)
    if start is None or length is None or length <= 0 or step is None:
        return None
    end = start + length
    told = picture_ends(probe, picture, end, step)
    counts = frame_counts(picture)
    return {"start": start, "end": end if told is None else told, "told": told is not None, "step": step,
            "codec": picture.get("codec_name"), "index": gate_count(picture.get("index")), "file": file_recorded(file),
            "sha256": [v for k, v in gate_dict(gate_dict(file).get("fixity")).items() if k == "sha256"],
            "pictures": None if None in counts else max(counts, default=0)}


def tag_end(st):
    """The end Matroska's tags give a stream of a probe, in seconds from the start of the file: the longest of its tags
    that start DURATION, each a time h:mm:ss.f as a text; None where it has none, or one that is no such time."""
    ends = []
    for k, v in gate_dict(st.get("tags")).items():
        if str(k).upper().startswith("DURATION"):
            m = re.fullmatch(r"([0-9]{1,6}):([0-5][0-9]):([0-5][0-9](?:\.[0-9]{1,12})?)", v) if isinstance(v, str) else None
            ends.append(int(m.group(1)) * 3600 + int(m.group(2)) * 60 + float(m.group(3)) if m else None)
    return None if None in ends else max(ends, default=None)


def picture_ends(probe, picture, end, step):
    """Where the picture of a Matroska file ends whose sound runs on after it, in seconds, or None where that isn't told
    and the picture ends where the file does (end, seconds; the plan's soundTail): Matroska gives a stream no
    duration, so the file's is all a probe says of it but for a tag. The picture has no duration of its own, its tags
    say that it ends before the file, by more than the tolerance (caption_tolerance: within it the file's end does as
    well, and a tag that is short would be one more tolerance a package may lack) and by soundTail's maxS at most, and a
    sound's own tag says that it is the sound that ends there, within the tolerance. That the picture does end where the
    tag says, the reads of the file bear out: the scan of every packet ends within one frame step of it
    (scan_tells_none), the read-through of every frame and the windows are held to the plan's end, and a file cut off, or
    one with a hole in it, holds less than its tags say."""
    if gate_dict(probe.get("format")).get("format_name") != CONTAINERS[0] or gate_seconds(picture.get("duration")) is not None:
        return None
    told, slack = tag_end(picture), caption_tolerance({"step": step})
    if told is None or told <= 0 or not slack < end - told <= CAPTION_PLAN["soundTail"]["maxS"]:
        return None
    sounds = [tag_end(x) for x in probe["streams"] if isinstance(x, dict) and x.get("codec_type") == "audio"]
    return told if any(x is not None and abs(x - end) <= slack for x in sounds) else None


def film_of(probe):
    """The film of a probe: its one video stream that is no cover by the closed lists' rule (attached_picture:
    the attachment marks, an image, no length of its own), wherever a cover lies among its streams; None where
    there is none, or where two streams could each be it."""
    films = [x for x in gate_list(gate_dict(probe).get("streams")) if isinstance(x, dict)
             and x.get("codec_type") == "video" and not attached_picture(x)]
    return films[0] if len(films) == 1 else None


def caption_tolerance(plan):
    """How far a read's span may lie from the plan's, at either end, and a window's first frame after its place:
    the plan's endTolerance, a frame step and 0.5 s."""
    t = CAPTION_PLAN["endTolerance"]
    return t["frameSteps"] * plan["step"] + t["s"]


def window_lands(start, place, gop, plan, keyed=False):
    """Whether a window whose first frame is at start lies at its place (seconds) by the plan's slack
    (placeSlack): within max(10 s, gop + 0.5 s) of it, before or after; or up to 30 s before it where the packets
    from its seek show no keyframe between its first frame and its place (keyed, its keyframeBefore). Of a gop
    of 0 - fewer than two keyframes listed - only at its own place, within the tolerance (caption_tolerance)."""
    if not gop:
        return abs(start - place) <= caption_tolerance(plan)
    slack = CAPTION_PLAN["placeSlack"]
    return abs(start - place) <= max(slack["s"], gop + slack["gopPlus"]) \
        or keyed is True and place - slack["backS"] <= start <= place


def plan_places(plan):
    """Where the plan's windows lie on the plan's span (plan_of), in seconds, one for each of CAPTION_WINDOWS:
    the start at the start itself, never capped by the tail; each other at start + at x (end - start), at most
    CAPTION_TAIL_S short of the end and never before the start."""
    start, end = plan["start"], plan["end"]
    return [start if at == 0 else max(start, min(start + at * (end - start), end - CAPTION_TAIL_S))
            for at in CAPTION_WINDOWS]


def plan_short(plan, gop):
    """Whether the plan's windows can't be read on frames of their own: two of its places (plan_places) lie
    closer than a window reaches, its packets at the frame step from a keyframe up to gop before its place, and
    0.5 s (the plan's shortReach). Such a picture is read whole."""
    r = CAPTION_PLAN["shortReach"]
    reach = r["packets"] * plan["step"] + (gop if r["gop"] else 0.0) + r["s"]
    places = sorted(plan_places(plan))
    return any(b - a < reach for a, b in zip(places, places[1:]))


def frames_complete(read):
    """Whether a read that decoded frames of a stream's packets decoded all of it, by the plan (wholeComplete), the one
    range every read of a whole picture is held to, a caption read's and a read-through's of its fields alike: at least
    every packet but the stream's own leading pictures (leading: the packets before its first keyframe in decode order
    and the first gop's packets timed before it, at most wholeLeadingMax) and no more than its packets - a decoder that
    outputs the leading pictures too is complete as well. One that gives no leading is not complete."""
    frames, packets = gate_count(read.get("frames")), gate_count(read.get("packets"))
    leading = gate_count(read.get("leading"), CAPTION_PLAN["wholeLeadingMax"])
    return None not in (frames, packets, leading) and frames > 0 and packets - leading <= frames <= packets


def whole_complete(w):
    """Whether a read of the whole picture (a window as window_of keeps it) is complete by the plan (frames_complete)."""
    return frames_complete(w)


def caption_read_of(picture):
    """A record's picture's caption read, as read_tells_none reads one: its windows (captionWindows), the span
    the read measured (captionSpan), the gop it found (captionGop), the file its windows were read of
    (captionSizeBytes, captionQh1) and the scan of its packets (captionScan)."""
    picture = gate_dict(picture)
    return {"windows": picture.get("captionWindows"), "span": picture.get("captionSpan"), "gop": picture.get("captionGop"),
            "sizeBytes": picture.get("captionSizeBytes"), "qh1": picture.get("captionQh1"), "scan": picture.get("captionScan")}


def windows_tell_none(read, plan):
    """Whether the windows of a read (a record's picture's, caption_read_of, or a deletion's captionsRead: {windows,
    span, gop}) show no closed captions, all of them read - what a read needs to tell none, and not enough alone:
    windows are samples (read_tells_none) -, by the plan (CAPTION_PLAN) over the plan's span the gate
    knows (plan_of): every entry of its windows is a window and none shows captions; the span it measured is the
    plan's within the tolerance at either end (caption_tolerance); its gop a number from 0 (0 where it gives
    none) to the run CAPTION_GOP_PACKETS packets take at the frame step; and its windows are the plan's six - one at each of CAPTION_WINDOWS, each of at least
    CAPTION_MIN_FRAMES frames (half its CAPTION_PACKETS packets, and 24 at least), its first frame at its place
    (plan_places) by the plan's slack (window_lands), their spans, in the order of their places, disjoint
    and rising, of a picture whose places are not too close (plan_short) -, or the one read of the whole picture
    that is complete (whole_complete: every packet decoded but the stream's own leading pictures), of packets
    enough at the frame step to cover the plan's span within the tolerance, over that span within the tolerance.
    Anything else - no plan, a failed or malformed window, one too few (a read of five, without the start), one
    of fewer frames than that, elsewhere than its place, two on the same frames, six of a picture too
    short for them, a span that is not the plan's, a whole read that missed a packet or gives no leading - is not
    known: of a gop of 0 none that overlap or don't start at their places."""
    if plan is None or not isinstance(read, dict):
        return False
    windows = read.get("windows")
    if not isinstance(windows, list) or not windows:
        return False
    checked = [window_of(w) for w in windows]
    if not all(s for _, s in checked):
        return False
    ws = sorted((w for w, _ in checked), key=lambda w: w["at"])
    if any(w["captions"] for w in ws):
        return False
    tol = caption_tolerance(plan)
    span = gate_dict(read.get("span"))
    first, last = gate_number(span.get("start")), gate_number(span.get("end"))
    if first is None or last is None or abs(first - plan["start"]) > tol or abs(last - plan["end"]) > tol:
        return False
    gop = 0.0 if read.get("gop") is None else gate_number(read.get("gop"))
    if gop is None or gop < 0 or gop > CAPTION_GOP_PACKETS * plan["step"]:
        return False
    if any(w.get("whole") for w in ws):
        w = ws[0]
        return (len(ws) == 1 and whole_complete(w) and w["packets"] * plan["step"] >= plan["end"] - plan["start"] - tol
                and abs(w["start"] - plan["start"]) <= tol and abs(w["end"] - plan["end"]) <= tol)
    if plan_short(plan, gop) or len(ws) != len(CAPTION_WINDOWS):
        return False
    for w, at, place in zip(ws, CAPTION_WINDOWS, plan_places(plan)):
        if abs(w["at"] - at) > 1e-3 or w["frames"] < CAPTION_MIN_FRAMES \
                or not window_lands(w["start"], place, gop, plan, w.get("keyframeBefore")):
            return False
    return all(b["start"] >= a["end"] and b["start"] > a["start"] for a, b in zip(ws, ws[1:]))


def windows_tell(read, plan):
    """Whether the windows of a read (windows_tell_none's) count for the gate: they tell none by the plan
    (windows_tell_none), name the file they were read of, by its size and its qh1 (sizeBytes, qh1: file_told), both
    the record's (the plan's file), and count the interlaced frames of each of them (interlacedFrames; 0 is a count).
    Windows that name no file, as every one read before 2026-12-23, tell nothing: what they show none of may be another
    file's. Nor do windows one of which leaves the count out: its frames may be fields, and it doesn't say."""
    return windows_tell_none(read, plan) and None not in plan["file"] and file_told(read) == plan["file"] \
        and all("interlacedFrames" in w for w in read["windows"])


# What a scan of every packet says, and nothing else: one that says more is one the gate doesn't know how to read.
SCAN_KEYS = ("form", "codec", "complete", "packets", "span", "captions", "hdr10plus", "sizeBytes", "qh1", "sha256", "endsAt", "chapters", "firstFrame", "subtitles", "starts")
FRAME_WORDS = ("primaries", "transfer", "matrix")  # beside sideData: what a scan's firstFrame says, and nothing else


def frame_told(frame):
    """Whether what a scan says of its first frame (firstFrame) can be read: its three colours, a text or null each, and the types of its
    side data, a list of texts."""
    return isinstance(frame, dict) and set(frame) == {*FRAME_WORDS, "sideData"} and all(frame[k] is None or isinstance(frame[k], str) for k in FRAME_WORDS) \
        and isinstance(frame["sideData"], list) and all(isinstance(x, str) for x in frame["sideData"])


def events_told(subtitles):
    """Whether what a scan says of the subtitle streams of its file (subtitles) can be read: a list of {index, events}, each stream once,
    events how many of its packets hold a line or a picture, null where its container doesn't tell."""
    return isinstance(subtitles, list) and all(isinstance(x, dict) and set(x) == {"index", "events"} and gate_count(x["index"]) is not None and (
        x["events"] is None or gate_count(x["events"]) is not None) for x in subtitles) and len({x["index"] for x in subtitles}) == len(subtitles)


def times_told(starts):
    """Whether what a scan says of when the picture and the sounds of its file start (starts) can be read: a list of {index, at, priming}, each
    stream once, at a number of seconds and priming one from 0, how long the samples are its codec put in front, each null where nothing tells it."""
    return isinstance(starts, list) and all(isinstance(x, dict) and set(x) == {"index", "at", "priming"} and gate_count(x["index"]) is not None
                                            and all(x[k] is None or gate_number(x[k]) is not None for k in ("at", "priming"))
                                            and (x["priming"] is None or x["priming"] >= 0) for x in starts) \
        and len({x["index"] for x in starts}) == len(starts)


def scan_of(scan):
    """A scan of every packet of a picture (the plan's scan: a record's captionScan, or scan of a deletion's
    captionsRead) where it can be read as one, else None: an object of SCAN_KEYS alone whose form is a whole number
    from 1, codec a text, complete and captions booleans and, where it is complete, packets a whole number from 0,
    span {start, end}, numbers, end not before start, sizeBytes and qh1 those of the file it read (file_told), and from
    form 2 on hdr10plus a boolean and sha256 that of the whole file (sha256_told), and from form 5 on subtitles and
    starts; endsAt and chapters, where they are given, each a whole number from 0, and firstFrame, subtitles and starts,
    too, ones that can be read (frame_told, events_told, times_told)."""
    if not isinstance(scan, dict) or not gate_count(scan.get("form")) or not isinstance(scan.get("codec"), str) \
            or not isinstance(scan.get("complete"), bool) or not isinstance(scan.get("captions"), bool) \
            or any(k not in SCAN_KEYS for k in scan) or any(k in scan and gate_count(scan[k]) is None for k in ("endsAt", "chapters")) \
            or "firstFrame" in scan and not frame_told(scan["firstFrame"]) or "subtitles" in scan and not events_told(scan["subtitles"]) \
            or "starts" in scan and not times_told(scan["starts"]):
        return None
    if scan["complete"]:
        span = gate_dict(scan.get("span"))
        start, end = gate_number(span.get("start")), gate_number(span.get("end"))
        if gate_count(scan.get("packets")) is None or start is None or end is None or end < start \
                or None in file_told(scan) or scan["form"] >= 2 and not (
                    isinstance(scan.get("hdr10plus"), bool) and sha256_told(scan)) or scan["form"] >= 5 and not ("subtitles" in scan and "starts" in scan):
            return None
    return scan


def scan_shows(scan):
    """Whether a scan (as given, whatever else of it can be read) says a packet carries a caption signature: enough
    on its own, however far it came."""
    return isinstance(scan, dict) and scan.get("captions") is True


def scan_tells_none(scan, plan):
    """Whether a scan tells that no packet of its picture carries a caption signature, by the plan (its scan, none)
    over the plan's span the gate knows (plan_of): it can be read as one (scan_of), is of the plan's form, read the
    file the record describes - the size and the qh1 it took of the file it read are both the record's, and so is its
    sha256 where the record gives one -, and nothing of that file lies past what it read or beside it (endsAt, contents_end,
    is the file's size: a film put behind the first is in no packet of it), was read as the codec the stored probe gives its picture, one whose signature the plan knows (codecs), to its end
    (complete), found none, and its own counts bear the end out: as many packets at least as the container says it
    holds pictures (the plan's pictures), and enough at the frame step to cover the plan's span, and a span that is the
    plan's, within the tolerance at either end (caption_tolerance). No scan, one
    cut short, of another form or of a codec the plan knows no signature of is not known."""
    scan = scan_of(scan)
    if plan is None or scan is None or scan["complete"] is not True or scan["captions"] is not False \
            or scan["form"] != CAPTION_SCAN["form"] or scan["codec"] not in CAPTION_SCAN["codecs"] \
            or scan["codec"] != plan["codec"] or None in plan["file"] or file_told(scan) != plan["file"] \
            or any(x != sha256_told(scan) for x in plan["sha256"]) or gate_count(scan.get("endsAt")) != plan["file"][0] \
            or plan["pictures"] is None or scan["packets"] < plan["pictures"]:
        return False
    tol = caption_tolerance(plan)
    # an end the picture's own tag gave is not the file's: every packet read has to end there, but for its rounding
    at_end = CAPTION_PLAN["soundTail"]["frameSteps"] * plan["step"] + 0.001 if plan["told"] else tol
    return (scan["packets"] * plan["step"] >= plan["end"] - plan["start"] - tol
            and abs(scan["span"]["start"] - plan["start"]) <= tol and abs(scan["span"]["end"] - plan["end"]) <= at_end)


def scan_outdated(scan):
    """Whether a scan is one of an older form than the plan's (its scan, form) that found none: it looked for less than
    the plan does now, so it is read as no scan at all, and a new read may say what it could not. One that found a
    signature found it, whatever its form, and one of a newer form is not this reader's to put aside."""
    scan = scan_of(scan)
    return scan is not None and scan["form"] < CAPTION_SCAN["form"] and scan["captions"] is False


def read_shows(read):
    """Whether a read (a record's picture's, caption_read_of, or a deletion's captionsRead) shows closed captions: a
    window of it does (windows_show), or its scan (scan_shows)."""
    return isinstance(read, dict) and (windows_show(read.get("windows")) or scan_shows(read.get("scan")))


def read_tells_none(read, plan):
    """Whether a read tells that its picture carries no closed captions, the one answer by which the gate may let an
    original go: its windows show none, all of them read, of the record's own file (windows_tell), AND a scan of every
    packet of the picture tells none (scan_tells_none). Windows alone, six or the whole picture decoded, are not known."""
    return windows_tell(read, plan) and scan_tells_none(read.get("scan"), plan)


def read_unclear(read, plan):
    """Whether a read was made and does not say clearly that its picture carries no closed captions: it is no
    object, its windows don't tell none of the record's file (windows_tell), or it carries a scan, null too, that doesn't
    (scan_tells_none: one cut short, of another file, codec or form, too short). One of windows alone that tell none
    says less, not otherwise, and so does one whose scan counts as none (scan_outdated)."""
    return not isinstance(read, dict) or not windows_tell(read, plan) \
        or "scan" in read and not scan_outdated(read["scan"]) and not scan_tells_none(read["scan"], plan)


def windows_count_fields(windows):
    """Whether windows (as given) put their picture in fields: a window counted interlaced frames, or says a
    count it can't be read for (no whole number from 0 to its frames, or one of an entry that is no window);
    one that is no list, of a read that has no windows, too."""
    if not isinstance(windows, list):
        return True
    for w in windows:
        if not isinstance(w, dict):
            continue
        frames = gate_count(w.get("frames"))
        for key in ("interlacedFrames", "repeatFrames"):
            if key in w and gate_count(w[key], frames) is None:
                return True
        if gate_count(w.get("interlacedFrames"), frames):
            return True
    return False


def picture_of(streams):
    """The picture of a record's streams: its first video stream that is no attached picture, or None."""
    return next((x for x in gate_list(streams) if isinstance(x, dict) and x.get("type") == "video"
                 and not gate_dict(x.get("dispositions")).get("attachedPic")), None)


def captions_known(streams, off, plan):
    """Whether a source's essence knows its closed captions, of its record's streams, what of its file is off
    the closed lists (off) and the plan's span of its stored probe (plan_of): a stream that is closed captions
    of its own, or its picture's caption signature, says them; or its picture's caption windows, or the scan of its
    packets, show them (read_shows); or its picture's read tells none (read_tells_none: its windows and a scan of
    every packet of it, by the plan), of a file on the lists (off empty), of the codec its probe gives, and with no
    captionSignature that says otherwise. A record of windows alone, as every one written before record logic 12
    is, whatever its captionSignature false says, is not known."""
    picture = picture_of(streams) or {}
    if any(x.get("closedCaptions") is True for x in gate_list(streams) if isinstance(x, dict)
           and x.get("type") in ("subtitle", "data")) or picture.get("captionSignature") is True:
        return True
    read = caption_read_of(picture)
    if read_shows(read):
        return True
    return (read_tells_none(read, plan) and not off and picture.get("codec") == plan["codec"]
            and ("captionSignature" not in picture or picture["captionSignature"] is False))


def field_order_word(order):
    """A field order as in_fields reads it: as written, and unknown where none is given."""
    return order if isinstance(order, str) and order else "unknown"


def read_through(verified):
    """Whether a scan's read-through of the whole title (verified) bore out whole frames and read all of it: ok
    and complete true, and its counts adding up as a whole caption read's do (frames_complete): it decoded every packet
    of the stream but, at most, its leading pictures. One without leading (a scan from before that rule), or without
    packets, is never complete."""
    return isinstance(verified, dict) and verified.get("ok") is True and verified.get("complete") is True \
        and frames_complete(verified)


# What the values of a scan have to be for it to prove that an original has no fields (frames_proven), beside those that
# have to be 0. Each value's one meaning is written in library/v2/package.schema.json (scan), with these limits, and form
# is the number of those meanings: a writer that measures otherwise writes another. The schema says when a frame combs
# (verified); the limits are those the transcoder's own sample and read-through take, but for determinedShare and
# windowEdges, which are the gate's:
#   combedFrames, combedShare, combedRun  frames that comb, each alone, a misreading of fine detail: at most 2, or 0.2 %
#                      of the frames determined, never two in a row - woven fields come in runs;
#   repeatShare        frames one of whose fields is the one before's: at most 0.5 % of them; a pulldown repeats one in
#                      every 5 or 12;
#   blindRun           a stretch, not black, of which no frame was determined, so nobody judged it: under 50 frames;
#   determinedShare    of all frames, those determined: half at least - video of little motion, most of whose frames
#                      can't be told, looks whole in the few that can;
#   windows, windowFrames  the sample: five windows at most, of 200 frames each;
#   windowCombed       a window is whole where fewer than 10 of its frames comb, as they are and after the field matching:
#                      so in the whole sample at most 9 for each of the five windows do, 45, either way. The same holds
#                      of the frames that repeat a field: whole frames repeat none, but for a misreading here and there,
#                      a 3:2 pulldown repeats 80 in a window and the slowest, one field in every 12 frames, 16: fewer than
#                      10 are no pulldown. These caps are of the sample alone, whatever the length of the title: a share
#                      of a long one is more than its whole sample;
#   windowEdges        a window of the sample has a first and a last frame judged without a neighbour: so many frames
#                      a window may comb in the sample, or repeat a field, beyond what the read-through of them all saw.
FIELDS_PROOF = {"form": 1, "combedFrames": 2, "combedShare": 0.002, "combedRun": 1, "repeatShare": 0.005, "blindRun": 49,
                "determinedShare": 0.5, "windows": 5, "windowFrames": 200, "windowCombed": 9, "windowEdges": 2}
# How far two frame rates may lie apart and be one, as a share: 23.976 is 24000/1001, 24 is not.
RATE_SLACK = 1e-4
# The filters a picture of whole frames may have gone through: none (null), or the mark that its frames are whole, which
# changes no picture.
FIELDS_FILTERS = ("setfield=prog",)


def proof_values(scan):
    """What the values of a scan that found progressive say of whole frames, {name: True, False or None}: True, it is
    given and agrees, by the meaning and the limit package.schema.json gives it (FIELDS_PROOF); False, it is given and
    says otherwise, or can't be read; None, it isn't given, or is of another form of these meanings. A value that says
    nothing of fields where frames are whole (offCadence and the 3:2 blocks, of every such frame; matchedDetermined and
    matchedRun, which matchedCombed says enough of) is here only where it can't be what it is said to be: a block on a
    3:2 cadence repeats a field, so a sample has no more of those blocks than of the frames that repeat one. Which file
    and which stream were read, and how far, is frames_proven's to hold to the original."""
    v, i = gate_dict(scan.get("verified")), scan.get("idet")
    out = {}

    def word(name, doc, key, good):
        out[name] = None if doc.get(key) is None else doc[key] == good

    def none(name, doc, key, also=()):
        out[name] = None if key not in doc else doc[key] is None or doc[key] in also

    def count(name, good=lambda n: n == 0, doc=v):
        n = gate_count(doc.get(name))
        out[name] = None if name not in doc else n is not None and good(n)
        return n

    word("judgedBy", scan, "judgedBy", "pictures")
    word("fieldOrder", scan, "fieldOrder", WHOLE_FRAMES)
    none("order", scan, "order")
    none("orderBy", scan, "orderBy")
    out["orderSeen"] = None if scan.get("orderSeen") is None else scan["orderSeen"] is False
    none("filter", scan, "filter", FIELDS_FILTERS)
    out["form"] = None if gate_count(v.get("form")) != FIELDS_PROOF["form"] else True
    none("why", v, "why")
    word("sampleFound", v, "sampleFound", WHOLE_FRAMES)
    word("sampleDone", v, "sampleDone", scan.get("done"))
    frames = gate_count(v.get("frames")) or 0
    for name in ("chunksInFields", "otherOrder", "matchedUnsure", "droppedDistinct", "uncertainCycles", "seen",
                 "interlacedFrames"):
        count(name)
    count("blindRun", lambda n: n <= FIELDS_PROOF["blindRun"])
    repeats = count("repeats", lambda n: n <= FIELDS_PROOF["repeatShare"] * frames)
    seen = count("determined", lambda n: FIELDS_PROOF["determinedShare"] * frames <= n <= frames)
    few = max(FIELDS_PROOF["combedFrames"], FIELDS_PROOF["combedShare"] * (frames if seen is None else seen))
    combed = count("combedOut", lambda n: n <= min(few, frames))
    count("combedOutRun", lambda n: n <= FIELDS_PROOF["combedRun"] and (combed is None or (n == 0) == (combed == 0)))
    if "offCadence" in v and gate_count(v["offCadence"], frames // 5) is None:
        out["offCadence"] = False
    if i is None:
        out["idet"] = None if "idet" not in scan else False
        return out
    if not isinstance(i, dict):
        out["idet"] = False
        return out
    told = {k: gate_count(i.get(k)) for k in ("frames", "tff", "bff", "progressive", "undetermined", "repeatedTop",
                                              "repeatedBottom", "matchedCombed")}
    windows = gate_dict(i.get("windows"))
    kinds = {k: gate_count(windows.get(k)) for k in ("film", "video", "whole", "unsure", "detail")}
    if any(k in i and n is None for k, n in told.items()) or any(k in windows and n is None for k, n in kinds.items()) \
            or "windows" in i and not isinstance(i["windows"], dict) \
            or any(k in i and gate_count(i[k]) is None for k in ("matchedDetermined", "matchedRun", "cadenceBlocks",
                                                                 "otherBlocks", "blindBlocks")) \
            or any(kinds[k] for k in ("film", "video", "unsure", "detail")):
        out["idet"] = False
        return out
    edges = FIELDS_PROOF["windowEdges"] * (kinds["whole"] or 0)
    cap = FIELDS_PROOF["windows"] * FIELDS_PROOF["windowCombed"]
    again = (told["repeatedTop"] or 0) + (told["repeatedBottom"] or 0)
    more = (told["tff"] or 0) + (told["bff"] or 0) > min(cap, (few if combed is None else combed) + edges) \
        or again > min(cap, (FIELDS_PROOF["repeatShare"] * frames if repeats is None else repeats) + edges) \
        or (told["matchedCombed"] or 0) > cap or (gate_count(i.get("cadenceBlocks")) or 0) > again \
        or (told["frames"] or 0) > FIELDS_PROOF["windows"] * FIELDS_PROOF["windowFrames"] \
        or (kinds["whole"] or 0) > FIELDS_PROOF["windows"]
    if None in told.values() or None in kinds.values():
        out["idet"] = False if more else None
        return out
    out["idet"] = not more and kinds["whole"] > 0 and told["frames"] > 0 \
        and told["frames"] == told["tff"] + told["bff"] + told["progressive"] + told["undetermined"]
    return out


def scan_against(pkg):
    """Why the scan of the package record pkg, which lets its title's originals go by scan_holds, keeps them all the
    same, or None: one of its values says otherwise than that the title is whole frames, or can't be read
    (proof_values). A value that isn't given says nothing: such a scan is no proof (frames_proven), and holds nothing."""
    if not isinstance(pkg, dict) or not isinstance(pkg.get("scan"), dict) or scan_holds(pkg) is not None:
        return None
    against = [k for k, good in proof_values(pkg["scan"]).items() if good is False]
    return "the scan of a package of the title found progressive, and says otherwise itself: " + ", ".join(against) \
        if against else None


def scan_holds(pkg):
    """Why the scan of the package record pkg keeps its title's originals in fields, or None where the package has
    none, which proves nothing (frames_proven), or where it says no fields: one whose found is exactly progressive,
    whose read-through of the whole title is ok and complete (read_through), whose done is progressive or none,
    and whose own counts don't say otherwise: its read-through counted no chunk in fields (chunksInFields), and
    its examination (idet), where it gives one, no more top- and bottom-field pictures than whole frames. A record
    that is no object, a scan that is no object, any other found (unknown, blank, not text, a word not known here,
    progressive without its read-through, or with counts that say fields, or counts that can't be read) and any
    other done keep them."""
    if not isinstance(pkg, dict):
        return "a package record of the title can't be read"
    scan = pkg.get("scan")
    if scan is None:
        return None
    if not isinstance(scan, dict):
        return "the scan of a package of the title is no object"
    found, done, verified = scan.get("found"), scan.get("done"), scan.get("verified")
    if found != WHOLE_FRAMES:
        return f"the scan of a package of the title found {found!r}"
    if not read_through(verified):
        return "the scan of a package of the title found progressive without its whole title read through"
    if done not in ("progressive", "none"):
        return f"the scan of a package of the title says {done!r} was done"
    fields_seen = gate_count(verified.get("chunksInFields", 0))
    idet = scan.get("idet")
    if fields_seen is None or fields_seen > 0:
        return "the scan of a package of the title found progressive, but its read-through counted chunks in fields"
    if idet is not None:
        counts = {k: gate_count(idet.get(k, 0)) if isinstance(idet, dict) else None
                  for k in ("tff", "bff", "progressive")}
        if None in counts.values() or counts["tff"] + counts["bff"] > counts["progressive"]:
            return ("the scan of a package of the title found progressive, but its examination counted more fields "
                    "than frames")
    return None


def in_fields(sources, packages=(), probes=(), reads=()):
    """Why the originals of a version are in fields as the deletion gate reads it, widely, or None where nothing
    says so. sources are their source records, probes the probes kept of them (ffprobe.json), packages the
    package records of every version of the title, of other sources too, and reads the reads their deletion
    events carry (captionsRead). In fields: a record marked so (its essence's interlaced); a picture of a record,
    or a video stream of a probe that is no cover by the closed lists' rule (attached_picture), whose field
    order is not exactly progressive (tt, bb, tb, bt, unknown, a word written
    otherwise, none given, since ffprobe's JSON leaves an unknown one out); a caption window of a picture or of
    a read that counted interlaced frames, or a count that can't be read (windows_count_fields); a read that is
    no object or has no windows; or the scan of any package of the title that doesn't let it go (scan_holds).
    None is no proof that there are no fields: windows are samples, and a package without a scan says nothing; what
    proves it is asked beside this (frames_proven, held_since). No word of what a scan says was done lets an original go."""
    for s in sources:
        if not isinstance(s, dict):
            return "a source record of it can't be read"
        if gate_dict(s.get("essence")).get("interlaced") is True:
            return "its record is marked interlaced"
        for x in gate_list(s.get("streams")):
            if isinstance(x, dict) and x.get("type") == "video" and not gate_dict(x.get("dispositions")).get("attachedPic"):
                if field_order_word(x.get("fieldOrder")) != WHOLE_FRAMES:
                    return f"its record's field order is {field_order_word(x.get('fieldOrder'))!r}"
                if "captionWindows" in x and windows_count_fields(x.get("captionWindows")):
                    return "a caption window of its picture counted interlaced frames, or a count it can't be read for"
    for p in probes:
        for x in gate_list(gate_dict(p).get("streams")):
            if isinstance(x, dict) and x.get("codec_type") == "video" and not attached_picture(x):
                if field_order_word(x.get("field_order")) != WHOLE_FRAMES:
                    return f"its probe's field order is {field_order_word(x.get('field_order'))!r}"
    for r in reads:
        if not isinstance(r, dict) or windows_count_fields(r.get("windows")):
            return "the read its deletion carries counted interlaced frames, or can't be read"
    for pkg in packages:
        why = scan_holds(pkg)
        if why:
            return why
    return None


def caption_stream(s):
    """Whether the probe's stream s is closed captions of its own (CAPTION_CODECS, CAPTION_TAGS), whatever its
    kind."""
    return str(s.get("codec_name") or "").lower() in CAPTION_CODECS \
        or str(s.get("codec_tag_string") or "").lower() in CAPTION_TAGS


def attached_picture(st):
    """Whether a video stream of a probe is a cover, a still picture the container holds as an attached file, as the
    analyzer reads it - all of these: marked as one (the attached_pic disposition, the number 1 or true:
    gate_mark; or Matroska's filename and mimetype tags, both); an image of a cover's codec (COVER_CODECS: JPEG,
    PNG, BMP), its mimetype, where it has one, image/*, and without one the attached_pic disposition (an MP4
    cover); and of no length of its own: every count of its frames it is given (nb_frames, a tag that starts
    NUMBER_OF_FRAMES) a whole number in digits alone (gate_digits) and none above one - a count that is there but
    can't be read is no cover's -, and no tag that starts DURATION (the duration ffprobe gives a stream is the
    file's where the container gives none, so it is no mark). A stream of any other codec - a webp image among
    them - is a video stream, whatever its marks say. Tags are read without case; two keys that differ only by it
    and disagree are there, and make it no image, so no cover."""
    raw = gate_dict(st.get("tags"))
    tags = {str(k).lower(): v for k, v in raw.items()}
    clash = any(tags[str(k).lower()] != v for k, v in raw.items())
    pic = gate_mark(gate_dict(st.get("disposition")).get("attached_pic"))
    marked = pic or ("filename" in tags and "mimetype" in tags)
    mime = str(tags.get("mimetype") or "").strip().lower()
    image = not clash and st.get("codec_name") in COVER_CODECS \
        and (mime.startswith("image/") if "mimetype" in tags else pic)
    one_frame = all(n is not None and n <= 1 for n in frame_counts(st))
    length = any(k.startswith("duration") for k in tags)
    return marked and image and one_frame and not length


def chapter_stream(st):
    """codec_type data, codec_name bin_data, codec_tag_string text, each exactly so."""
    return isinstance(st, dict) and st.get("codec_type") == "data" and st.get("codec_name") == CHAPTER_CODEC \
        and st.get("codec_tag_string") == CHAPTER_TAG


def chapter_track(st, probe):
    """Whether a data stream of a probe is the file's chapter track, and on the list: only where all of these
    hold in the stored probe: the container is the MP4 family (mov,mp4,m4a,3gp,3g2,mj2); the stream is
    codec_type data, codec_name bin_data, codec_tag_string text; the file has chapters; the stream's sample
    count (nb_frames, in digits alone) equals the number of chapters; and it is the file's only such stream. A
    probe that lacks the tag or the count, or gives either otherwise (TEXT, " 3", "+3"), leaves it off the list."""
    fmt = gate_dict(probe.get("format"))
    marks = len(gate_list(probe.get("chapters")))
    counted = gate_digits(st.get("nb_frames")) == marks
    return fmt.get("format_name") == CHAPTER_CONTAINER and chapter_stream(st) and marks > 0 and counted \
        and sum(1 for x in gate_list(probe.get("streams")) if chapter_stream(x)) == 1


def probe_shape(probe):
    """Why the probe kept of a source (ffprobe.json) can't be read as one, or None: it is no object, its format
    is no object, or its streams no list of objects, or none."""
    if not isinstance(probe, dict):
        return "its probe can't be read"
    if not isinstance(probe.get("format"), dict) or not isinstance(probe.get("streams"), list) \
            or not probe["streams"] or not all(isinstance(x, dict) for x in probe["streams"]):
        return "its probe is no probe: no format, or no list of streams"
    return None


def off_list(probe):
    """What of the file a probe describes is off the closed lists of how captions and fields are carried, in the
    analyzer's offList names and in the order the probe gives them: its container (container:<format_name>),
    each stream (stream:<codec_type>:<codec, else its tag, else none>), the count of its films
    (video-streams:<n>), each film's codec (codec:<codec_name>), its picture (picture:vbi-lines). Empty for a
    file on them."""
    probe = gate_dict(probe)
    off, films = [], []
    name = str(gate_dict(probe.get("format")).get("format_name") or "none")
    if name not in CONTAINERS:
        off.append(f"container:{name}")
    for st in gate_list(probe.get("streams")):
        if not isinstance(st, dict):
            continue
        kind, codec = str(st.get("codec_type") or "none"), str(st.get("codec_name") or "none")
        tag = str(st.get("codec_tag_string") or "").lower()
        if codec == "unknown":
            codec = "none"
        what = codec if codec != "none" or not tag or tag.startswith("[") else tag
        if codec in CAPTION_CODECS or tag in CAPTION_TAGS:
            continue
        if kind == "video":
            if not attached_picture(st):
                films.append(st)
        elif kind in ("audio", "attachment") or (kind == "subtitle" and codec in SUBTITLE_CODECS) \
                or (kind == "data" and (codec in DATA_CODECS or tag in DATA_TAGS or chapter_track(st, probe))):
            continue
        else:
            off.append(f"stream:{kind}:{what}")
    if len(films) > 1:
        off.append(f"video-streams:{len(films)}")
    for st in films:
        codec = str(st.get("codec_name") or "none")
        if codec not in VIDEO_CODECS and f"codec:{codec}" not in off:
            off.append(f"codec:{codec}")
    if any(st.get("height") in VBI_HEIGHTS for st in films):
        off.append("picture:vbi-lines")
    return off


def record_off_list(record):
    """What of the file a source record describes is off the closed lists: its offList, where it keeps one (a
    list of words; one of another shape can't be read: off), else as its container and streams say it — a data
    stream's tag, which a record does not keep, is no tag, and a video stream an attached picture by its
    disposition alone —, of a record written before record logic 11."""
    record = gate_dict(record)
    if "offList" in record:
        off = record["offList"]
        return list(off) if isinstance(off, list) and all(isinstance(x, str) and x for x in off) \
            else ["offList:unreadable"]
    name = gate_dict(record.get("container")).get("format") or "none"
    off = [] if name in CONTAINERS else [f"container:{name}"]
    films = []
    for x in gate_list(record.get("streams")):
        if not isinstance(x, dict):
            off.append("stream:unreadable")
            continue
        kind, codec = x.get("type") or "none", x.get("codec") or "none"
        if codec == "unknown":
            codec = "none"
        if codec in CAPTION_CODECS or (kind in ("subtitle", "data") and x.get("closedCaptions")):
            continue
        if kind == "video":
            if not gate_dict(x.get("dispositions")).get("attachedPic"):
                films.append(x)
        elif kind in ("audio", "attachment") or (kind == "subtitle" and codec in SUBTITLE_CODECS) \
                or (kind == "data" and codec in DATA_CODECS):
            continue
        else:
            off.append(f"stream:{kind}:{codec}")
    if len(films) > 1:
        off.append(f"video-streams:{len(films)}")
    for x in films:
        if (x.get("codec") or "none") not in VIDEO_CODECS and f"codec:{x.get('codec') or 'none'}" not in off:
            off.append(f"codec:{x.get('codec') or 'none'}")
    if any(x.get("height") in VBI_HEIGHTS for x in films):
        off.append("picture:vbi-lines")
    return off


def says(v):
    """Whether a field that says a thing is there says so: it is given and is not none, false, 0 or empty."""
    return v not in (None, False, 0, "", "0", "false", "False") and v != [] and v != {}


def captions_said(sources, packages=(), probes=()):
    """Where a field of the records says there are closed captions, or None where none does: of a source record,
    closedCaptions of its essence or of any stream, a stream marked captions (its dispositions), and a caption signature,
    a window or a scan that shows them of any stream, a second picture's too; of a probe, closed_captions of any stream,
    a stream marked captions (its disposition) and side data named closed captions; of a package of the title, its
    essence's closedCaptions and any video rendition's, or a window of it that shows them. Whatever says there are none
    beside it, one of these is enough (gate_holds)."""
    for s in map(gate_dict, sources):
        if says(gate_dict(s.get("essence")).get("closedCaptions")):
            return "its record's essence says closed captions"
        for x in map(gate_dict, gate_list(s.get("streams"))):
            if says(x.get("closedCaptions")) or says(gate_dict(x.get("dispositions")).get("captions")) \
                    or says(x.get("captionSignature")) or read_shows(caption_read_of(x)):
                return "a stream of its record says closed captions"
    for p in map(gate_dict, probes):
        for x in map(gate_dict, gate_list(p.get("streams"))):
            if says(x.get("closed_captions")) or says(gate_dict(x.get("disposition")).get("captions")) \
                    or any("closed captions" in str(gate_dict(d).get("side_data_type")).lower()
                           for d in gate_list(x.get("side_data_list"))):
                return "a stream of its probe says closed captions"
    for k in map(gate_dict, packages):
        if says(gate_dict(k.get("essence")).get("closedCaptions")) or any(
                says(v.get("closedCaptions")) or windows_show(v.get("captionWindows"))
                for v in map(gate_dict, gate_list(gate_dict(k.get("renditions")).get("video")))):
            return "a package of the title says closed captions"
    return None


def probe_of_another(record, probe):
    """Why the probe kept beside a source record is not of the file the record describes, or None: it gives a size
    (format.size) that is not the record's (file.sizeBytes), or a container (format.format_name) where the record
    gives another (container.format). The plan's span, the film and its field order are the probe's word, so a probe
    of another file lets nothing go."""
    fmt, record = gate_dict(gate_dict(probe).get("format")), gate_dict(record)
    if "size" in fmt and (gate_digits(fmt["size"]) is None or gate_digits(fmt["size"]) != file_recorded(record.get("file"))[0]):
        return "its probe is of a file of another size than its record's"
    box = gate_dict(record.get("container"))
    if "format" in box and "format_name" in fmt and box["format"] != fmt["format_name"]:
        return "its probe is of a file of another container than its record's"
    return None


def windows_of_another(record):
    """Why the caption windows of a source record's picture are not of the file the record describes, or None: they name
    a file (captionSizeBytes, captionQh1, either of them) that is not the record's (file_told). Windows that name none
    are not said to be another's: they tell nothing (windows_tell)."""
    record = gate_dict(record)
    picture = picture_of(record.get("streams")) or {}
    if ("captionSizeBytes" in picture or "captionQh1" in picture) \
            and file_told(caption_read_of(picture)) != file_recorded(record.get("file")):
        return "the caption windows of its record's picture were read of another file than its record's"
    return None


def frames_proven(pkg, plan):
    """Whether the package record pkg proves that the picture of an original has no fields, over the plan's span of the
    original (plan_of) and its file: its scan says so (scan_holds: found and done, a read-through of the whole title,
    ok, complete, every packet but the leading pictures), every value of it that speaks of fields is given and agrees
    (proof_values), and its read-through (verified)
    - was of the very original: the size and the qh1 of the file it read (sizeBytes, qh1: file_told) are both the
      record's. A scan that names no file, as every one before 2026-12-23, may be of another original, or of a package;
      Its sha256 is that of every byte it read, and the record's where that gives one (that it is the caption scan's
      too, bytes_differ holds);
    - was of its picture: the index and the codec of the stream it read (streamIndex, codec) are the probe's film's;
    - read as many packets at least as the container says the original holds pictures, and as many at the frame step as the
      plan's span is long, within the tolerance (caption_tolerance): too few leave a part unread, and too many are not
      this original's;
    and the package has the original's frame rate (frameRate), as whole frames nothing was done to have. One value that
    is missing, null where a value is meant, or of another type, and there is no proof; so is a package without a scan."""
    if plan is None or None in plan["file"] or plan["pictures"] is None or plan["index"] is None or scan_holds(pkg) is not None:
        return False
    scan = gate_dict(pkg.get("scan"))
    verified = gate_dict(scan.get("verified"))
    packets, step = gate_count(verified.get("packets")), frame_step_of({"avg_frame_rate": scan.get("frameRate")})
    return (all(proof_values(scan).values()) and file_told(verified) == plan["file"]
            and sha256_told(verified) is not None and all(x == verified["sha256"] for x in plan["sha256"])
            and gate_count(verified.get("streamIndex")) == plan["index"] and verified.get("codec") == plan["codec"]
            and isinstance(plan["codec"], str) and step is not None and abs(step - plan["step"]) <= RATE_SLACK * plan["step"]
            and packets is not None and packets >= plan["pictures"]
            and abs(packets * plan["step"] - (plan["end"] - plan["start"])) <= caption_tolerance(plan))


def held_since(sources, packages=(), probes=()):
    """What holds an original since 2026-12-23 alone ({key: why}), beside what gate_holds held it for before: a probe
    (probe_of_another), or caption windows (windows_of_another), of another file than its record, for both keys; a field anywhere that says there are closed captions
    (captions_said); and, for interlaced, a scan of any package of the title that found progressive and says otherwise
    itself (scan_against), and that no package of the title proves the picture of each source to have no fields
    (frames_proven), windows being samples."""
    out = {}
    probes = list(probes)
    why = next(filter(None, map(scan_against, packages)), None)
    if why:
        out["interlaced"] = why
    for i, s in enumerate(sources):
        probe = probes[i] if i < len(probes) else None
        why = probe_of_another(s, probe) or windows_of_another(s)
        if why:
            out.setdefault("closedCaptions", why)
            out.setdefault("interlaced", why)
        s = gate_dict(s)
        plan = plan_of(probe, gate_dict(s.get("container")).get("durationMs"), s.get("file"))
        if not any(frames_proven(k, plan) for k in packages):
            out.setdefault("interlaced", "no scan of a package of the title read every frame of this very file and found "
                                         "it progressive")
    why = captions_said(sources, packages, probes)
    if why:
        out.setdefault("closedCaptions", why)
    return out


def gate_holds(sources, packages=(), probes=(), reads=()):
    """What the deletion gate keeps the originals of a version for that their essences may not say, read from
    their records, {key: why}. sources are their source records, one for each, or None where it can't be read;
    probes the probes kept of them, one for each, in their order, None where there is none or it can't be read
    (the plan's span of a record's picture is its probe's: plan_of); packages and
    reads as in_fields'. Both keys, closedCaptions and interlaced: no source; a record that can't be read, or
    whose streams are no list; a probe that can't be read as one (probe_shape); a probe that gives no one film
    (film_of), or whose film is not its record's picture; a record or a probe off the closed lists
    (record_off_list, off_list); a read that is no object or has no list of windows. interlaced: in
    fields (in_fields). closedCaptions: a stream of a record or a probe that is closed captions of its own
    (caption_stream), as of records written before they said so; a record's picture that says it carries them
    (a caption signature found, a scan or windows that show them), whatever its essence says; a captionSignature
    that is no boolean, or a scan - the record's, or a read's - that can't be read (scan_of); a record's picture of
    another codec than its probe's film; a scan the record keeps that doesn't tell none (scan_tells_none), whatever a
    deletion's read says, but one of an older form that found none, which counts as no scan (scan_outdated); an essence that says it
    knows its captions where its record's streams and its probe's plan don't bear that out (captions_known), as one
    of a record written before record logic 12 by its windows alone - but where those do tell none by the plan
    (windows_tell_none), it is the only source and every read given tells none over its plan (read_tells_none):
    the scan its record lacks is the read's, then, and so is the file its record's windows don't name. And, last, what
    holds it since 2026-12-23 alone (held_since): a probe or windows of another file, any field that says closed
    captions, whatever the rest says, and a picture no read-through of the very file proved to have no fields."""
    out = {}

    def both(why):
        out.setdefault("closedCaptions", why)
        out.setdefault("interlaced", why)

    if not sources:
        both("no source of it is known")
    for s in sources:
        if not isinstance(s, dict):
            both("a source record of it can't be read")
    good = [s for s in sources if isinstance(s, dict)]
    why = in_fields(good, packages, [p for p in probes if isinstance(p, dict)], reads)
    if why:
        out.setdefault("interlaced", why)
    probes = list(probes)
    probe_of = {id(s): probes[i] if i < len(probes) else None for i, s in enumerate(sources)}
    for s in good:
        streams = s.get("streams")
        if not isinstance(streams, list):
            both("its record's streams can't be read")
            streams = []
        if any(isinstance(x, dict) and x.get("type") in ("subtitle", "data")
               and (x.get("closedCaptions") or str(x.get("codec") or "").lower() in CAPTION_CODECS)
               for x in streams):
            out.setdefault("closedCaptions", "a stream of its record is closed captions of its own")
        picture = picture_of(streams) or {}
        if "captionSignature" in picture and not isinstance(picture["captionSignature"], bool):
            out.setdefault("closedCaptions", "its record's captionSignature of its picture is no boolean")
        if "captionScan" in picture and scan_of(picture["captionScan"]) is None:
            out.setdefault("closedCaptions", "its record's scan of its picture's packets can't be read")
        if picture.get("captionSignature") is True or read_shows(caption_read_of(picture)):
            out.setdefault("closedCaptions", "its record's picture carries closed captions")
        off = record_off_list(s)
        if off:
            both("off the closed lists: " + ", ".join(off))
        probe = probe_of.get(id(s))
        if probe_shape(probe) is None:
            film = film_of(probe)
            if film is None:
                both("its probe gives no one film: none, or two streams that could each be it")
            elif not picture or picture.get("index") != film.get("index"):
                both("its record's picture is not its probe's film")
            elif picture.get("codec") != film.get("codec_name"):
                out.setdefault("closedCaptions", f"its record's picture is {picture.get('codec')}, where its probe's "
                                                 f"film is {film.get('codec_name')}")
        essence = gate_dict(s.get("essence"))
        plan = plan_of(probe, gate_dict(s.get("container")).get("durationMs"), s.get("file"))
        scanned = len(sources) == 1 and bool(reads) and all(read_tells_none(r, plan) for r in reads) \
            and windows_tell_none(caption_read_of(picture), plan)
        if essence.get("closedCaptionsKnown") is True and not captions_known(streams, off, plan) and not scanned:
            out.setdefault("closedCaptions", "its essence says it knows its closed captions, which its record's "
                                             "streams don't bear out")
        if "captionScan" in picture and not scan_outdated(picture["captionScan"]) \
                and not scan_tells_none(picture["captionScan"], plan):
            out.setdefault("closedCaptions", "its record's scan of its picture's packets does not tell that there are "
                                             "no closed captions, whatever another read says")
    for p in probes:
        why = probe_shape(p)
        if why:
            both(why)
            continue
        if any(caption_stream(x) for x in p["streams"]):
            out.setdefault("closedCaptions", "a stream of its probe is closed captions of its own")
        off = off_list(p)
        if off:
            both("off the closed lists: " + ", ".join(off))
    for r in reads:
        if not isinstance(r, dict) or not isinstance(r.get("windows"), list):
            both("the read its deletion carries can't be read")
        elif "scan" in r and scan_of(r["scan"]) is None:
            out.setdefault("closedCaptions", "the scan of the read its deletion carries can't be read")
    for key, why in held_since(sources, packages, probes).items():
        out.setdefault(key, why)
    return out


def essence_as_read(essence, reads, plan):
    """The essence of a source as the reads its deletion events carry (captionsRead: {windows, span, gop, scan, at};
    one, or a list of them) tell it over the plan's span of its stored probe (plan_of), the worst deciding:
    where one of them shows captions, it carries them, known; where every one tells none (read_tells_none, by
    the plan: its windows and a scan of every packet), it knows its captions, carried where its record says so; where
    one is unclear (read_unclear), its captions are not known, whatever its record and the other reads say; where one
    counted interlaced frames, or a count of it can't be read, its picture is in fields. A read of windows alone that
    tell none says nothing more: the essence as its record says it. Whether the file is on the closed lists is its record's and its probe's to say
    (gate_holds), not a read's."""
    essence = gate_dict(essence)
    reads = [] if reads is None else list(reads) if isinstance(reads, (list, tuple)) else [reads]
    if not reads:
        return essence
    out = dict(essence)
    windows = [gate_dict(r).get("windows") for r in reads]
    if any(read_shows(r) for r in reads):
        out.update(closedCaptions=True, closedCaptionsKnown=True)
    elif all(read_tells_none(r, plan) for r in reads):
        out.update(closedCaptions=essence.get("closedCaptions") is not False, closedCaptionsKnown=True)
    elif any(read_unclear(r, plan) for r in reads):
        out.pop("closedCaptionsKnown", None)
    if any(windows_count_fields(w) for w in windows):
        out["interlaced"] = True
    return out


# ---- what the originals and the package carry, computed from their records: a stated essence is trusted nowhere
ISO639 = {
    "eng": "en", "ger": "de", "deu": "de", "fre": "fr", "fra": "fr", "ita": "it", "spa": "es", "jpn": "ja",
    "chi": "zh", "zho": "zh", "dut": "nl", "nld": "nl", "por": "pt", "rus": "ru", "pol": "pl", "cze": "cs",
    "ces": "cs", "ukr": "uk", "hin": "hi", "kor": "ko", "swe": "sv", "nor": "no", "nob": "nb", "dan": "da",
    "fin": "fi", "tur": "tr", "ara": "ar", "heb": "he", "hun": "hu", "gre": "el", "ell": "el", "rum": "ro",
    "ron": "ro", "tha": "th", "vie": "vi", "ind": "id", "may": "ms", "msa": "ms", "cat": "ca", "hrv": "hr",
    "slv": "sl", "slo": "sk", "slk": "sk", "srp": "sr", "bul": "bg", "est": "et", "lav": "lv", "lit": "lt",
    "ice": "is", "isl": "is", "fil": "fil", "tel": "te", "tam": "ta", "und": "und", "zxx": "zxx", "mul": "mul",
    "baq": "eu", "eus": "eu", "glg": "gl", "kan": "kn", "mal": "ml", "ben": "bn", "mar": "mr", "urd": "ur",
    "per": "fa", "fas": "fa", "wel": "cy", "cym": "cy", "arm": "hy", "hye": "hy", "geo": "ka", "kat": "ka",
    "mac": "mk", "mkd": "mk", "alb": "sq", "sqi": "sq", "tgl": "tl", "lao": "lo", "khm": "km", "bur": "my",
    "mya": "my", "sin": "si", "nep": "ne", "pan": "pa", "guj": "gu", "tib": "bo", "bod": "bo", "mon": "mn",
    "kaz": "kk", "uzb": "uz", "aze": "az", "bel": "be", "bos": "bs", "gle": "ga", "bre": "br", "ltz": "lb",
    "afr": "af", "swa": "sw", "zul": "zu", "xho": "xh", "amh": "am", "som": "so", "hau": "ha", "yor": "yo",
    "ibo": "ig", "epo": "eo", "lat": "la", "yid": "yi", "jav": "jv", "sun": "su", "mao": "mi", "mri": "mi",
    "grn": "gn", "que": "qu", "nno": "nn", "fao": "fo", "kal": "kl", "iku": "iu", "tat": "tt", "kur": "ku",
    "pus": "ps", "tuk": "tk", "kir": "ky", "tgk": "tg", "mlt": "mt", "roh": "rm", "sco": "sco", "haw": "haw",
}


def lang(raw):
    """(BCP 47 code, the code the file carried) — 'eng' becomes 'en' and keeps 'eng' beside it."""
    if not raw:
        return None, None
    r = str(raw).strip().lower()
    if re.fullmatch(r"[a-z]{2}(-[a-z0-9]{2,8})?", r):
        return r, None
    if r in ISO639:
        return ISO639[r], r
    if re.fullmatch(r"[a-z]{3}", r):
        return r, None
    return "und", r


# The subtitles that are pictures and those that are styled, and the sound that is lossless, by ffprobe's codec_name;
# the formats of a package's subtitle that is one of pictures; and the format of a subtitle's styled original: an ASS
# or SSA script, as libass reads either (its [Script Info] says which), its text and styles as the stream or the file
# had them.
IMAGE_SUBS = ("hdmv_pgs_subtitle", "dvd_subtitle", "dvb_subtitle", "xsub")
STYLED_SUBS = ("ass", "ssa")
LOSSLESS_AUDIO = ("truehd", "mlp", "flac", "alac", "s302m", "wmalossless", "mp4als", "tak", "wavpack", "ape", "tta")
# The sound that is known to be lossy, all of adpcm_* beside it, and DTS of these profiles; every other pcm_* is lossless. Of a sound
# that is on neither list nobody here knows it (sound_told).
LOSSY_AUDIO = ("aac", "aac_latm", "ac3", "eac3", "ac4", "mp1", "mp2", "mp3", "opus", "vorbis", "speex", "wmav1", "wmav2", "wmapro",
               "wmavoice", "pcm_alaw", "pcm_mulaw", "amr_nb", "amr_wb", "cook", "ra_144", "ra_288", "qdm2", "nellymoser", "atrac3", "atrac3p")
LOSSY_DTS = ("DTS", "DTS-ES", "DTS 96/24", "DTS-HD HRA", "DTS Express")
IMAGE_FORMATS = ("pgs", "sup", "vobsub", "dvb")
STYLED_FORMATS = ("ass",)
# What says an attachment is a font (font_named): a MIME type in any of the words a font's carries —
# font/ttf, font/otf, font/collection, application/x-truetype-font, application/vnd.ms-opentype,
# application/font-sfnt, application/x-font-ttf — or a font's file name.
FONT_MIME_RE = re.compile(r"font|opentype|truetype|sfnt", re.I)
FONT_FILE_RE = re.compile(r"\.(ttf|otf|ttc|woff2?)$", re.I)


def font_named(mime, filename):
    """Whether an attachment is a font by its MIME type or its file name."""
    return bool(mime and FONT_MIME_RE.search(str(mime)) or filename and FONT_FILE_RE.search(str(filename).strip()))


def sound_kind(codec, profile):
    """(lossless, objectAudio) of a sound stream by ffprobe's codec_name and profile."""
    codec, profile = str(codec or "").lower(), str(profile or "")
    return (codec in LOSSLESS_AUDIO or codec.startswith("pcm_") and codec not in LOSSY_AUDIO or codec == "dts" and "MA" in profile,
            "atmos" if "atmos" in profile.lower() else "dts-x" if "dts:x" in profile.lower() else "none")


def sound_told(codec, profile):
    """Whether it is known of a sound stream that it is lossless, or that it is not."""
    codec = str(codec or "").lower()
    return sound_kind(codec, profile)[0] or codec in LOSSY_AUDIO or codec.startswith("adpcm_") or codec == "dts" and profile in LOSSY_DTS


def subtitle_form(codec):
    """image for a subtitle stream of pictures, by ffprobe's codec_name, else text."""
    return "image" if str(codec or "").lower() in IMAGE_SUBS else "text"


def bit_depth(st):
    """The bits a sample of a probe's video stream has: bits_per_raw_sample, else as its pix_fmt says: the number before le
    or be at its end, one of more than 8 (yuv420p10le, gray10le, p010le, rgb48le: 16), or 8 where it gives no order of
    bytes; None untold, or of another one that gives an order (rgb565le)."""
    bits = gate_digits(st.get("bits_per_raw_sample"))
    if bits:
        return bits
    pixels = st.get("pix_fmt") if isinstance(st.get("pix_fmt"), str) else ""
    m = re.search(r"(9|1[0246]|48|64)(?:le|be)$", pixels)
    if m:
        return min(16, int(m.group(1)))
    return 8 if pixels and not pixels.endswith(("le", "be")) else None


def side_data(st):
    """The side data of a probe's stream, [(its type, the entry)]."""
    return [(str(x.get("side_data_type") or ""), x) for x in map(gate_dict, gate_list(st.get("side_data_list")))]


# The codec tags that say Dolby Vision, of HEVC, H.264, AV1 and VVC, and a transport stream's (DOVI): a container that has one needs no
# configuration record beside it for its picture to have it, and a probe then lists none. In any case, as every word of a tag.
DOLBY_VISION_TAGS = ("dvh1", "dvhe", "dva1", "dvav", "dav1", "dvc1", "dvi1", "dovi")


def dolby_vision(st):
    """Whether a probe's video stream has Dolby Vision: its side data (DOVI, Dolby Vision) or its codec's tag says so."""
    return any("dovi" in kind.lower() or "dolby vision" in kind.lower() for kind, _ in side_data(st)) \
        or str(st.get("codec_tag_string")).strip().lower() in DOLBY_VISION_TAGS


def tags_of(st, name):
    """What a probe's stream says under the tag name, in any case, each value as a text in small letters; none is left out."""
    return [str(v).strip().lower() for k, v in gate_dict(st.get("tags")).items() if str(k).lower() == name and v not in (None, "")]


def stereo3d(st):
    """How a probe's video stream holds two views, None for one: its Stereo 3D side data says it, unknown where that gives no type,
    or its stereo_mode tag, or its codec lists more than one view (view_ids_available: multiview)."""
    said = [str(x.get("type") or "unknown").lower() for kind, x in side_data(st) if "stereo 3d" in kind.lower()] + tags_of(st, "stereo_mode")
    if len(re.findall(r"[0-9]+", str(st.get("view_ids_available")))) > 1:
        said.append("multiview")
    return next((x for x in said if x not in ("mono", "2d")), None)


# What a probe may list beside a picture (side_data_type) that says nothing a package loses, or that is compared by its own name:
# the metadata of HDR10 (hdr10Metadata), HDR10+ (hdr10Plus), Dolby Vision (dolbyVision), two views (stereo3d); a buffer's size;
# and how the picture is turned, which the README leaves out. Any other is named (pictureMetadata).
PICTURE_SIDE_DATA = ("Mastering display metadata", "Content light level metadata", "DOVI configuration record", "Stereo 3D",
                     "HDR10+ Dynamic Metadata (SMPTE 2094-40)", "HDR Dynamic Metadata SMPTE2094-40 (HDR10+)", "CPB properties", "Display Matrix")
# The same of its first frame, by the words a frame has for them (a scan's firstFrame): what is compared by its own name, how it is turned or
# cut for a screen, its time, the grain a decoder adds and a note of its encoder.
FRAME_SIDE_DATA = ("Mastering display metadata", "Content light level metadata", "Dolby Vision RPU Data", "Dolby Vision Metadata", "Stereo 3D",
                   "HDR Dynamic Metadata SMPTE2094-40 (HDR10+)", "3x3 displaymatrix", "AVPanScan", "GOP timecode", "SMPTE 12-1 timecode",
                   "Film grain parameters", "H.26[45] User Data Unregistered SEI message")
# The pix_fmt of a picture that has no transparency. One that is not of these has it (yuva420p, rgba), or isn't known.
OPAQUE = re.compile(r"(yuvj?4(00|10|11|20|22|40|44)p|yuyv422|uyvy422|gray|gbrp|nv(12|16|20|21|24)|p[024]1[026]|x2(rgb|bgr)10|(rgb|bgr)(24|48))(9|1[0246])?(le|be)?")
# The pix_fmt of a picture whose colour detail 4:2:0 holds whole: 4:2:0 itself, and grey, which has no colour. Any other has more
# (4:2:2, 4:4:4, 4:1:1, 4:4:0, RGB, a palette) or isn't known to have no more; 4:1:0, which no codec on the closed lists has, is
# named with them.
CHROMA_HELD = re.compile(r"(yuv[aj]?420p|nv(12|21)|p01[026]|gray|ya)(8|9|1[0246])?(le|be)?")


def picture_unseen(film):
    """What the probe of an original says of its picture (film) that no package keeps and no other key names, {key: why}:
    pictureMetadata, side data that is not on the list (PICTURE_SIDE_DATA), as a crop, a sphere or another maker's metadata of its
    light; alpha, a transparent picture, by its pix_fmt (OPAQUE) or a tag alpha_mode; and chroma, more colour detail than 4:2:0
    holds, or a pix_fmt that doesn't say (CHROMA_HELD): no record of a package says the sampling of its rendition, and every
    encode is 4:2:0."""
    out, side = {}, film.get("side_data_list", [])
    other = ["what can't be read"] if not isinstance(side, list) else [kind or "without a name" for kind, _ in side_data(film) if kind not in PICTURE_SIDE_DATA]
    if other:
        out["pictureMetadata"] = f"its probe lists beside its picture what no package keeps: {', '.join(other)}"
    if not OPAQUE.fullmatch(str(film.get("pix_fmt"))) or any(x != "0" for x in tags_of(film, "alpha_mode")):
        out["alpha"] = f"its picture is transparent, or may be ({film.get('pix_fmt')}), and no package's is"
    if not CHROMA_HELD.fullmatch(str(film.get("pix_fmt"))):
        out["chroma"] = f"its picture has more colour detail than 4:2:0, or may have ({film.get('pix_fmt')}), and every encode is 4:2:0"
    return out


def gate_same(a, b):
    """Whether two values of records are one: of the same JSON type and equal, all the way down (1 is not true, nor 1.0)."""
    return json.dumps(a, sort_keys=True) == json.dumps(b, sort_keys=True)


def probe_facts(st):
    """What a probe says of a stream that its record has to repeat: its kind, codec and language; of a video stream
    whether it is a cover, its size, its bit depth, its HDR10 metadata, Dolby Vision and two views; of sound its
    channels, one where the probe gives none, as a record writes it, and what it is by its codec and profile; of a
    subtitle its form; of an attachment whether it is a font."""
    kind, codec = st.get("codec_type"), st.get("codec_name")
    out = {"kind": kind, "codec": codec, "language": lang(gate_dict(st.get("tags")).get("language"))}
    if kind == "video":
        said = side_data(st)
        out.update(cover=attached_picture(st), width=st.get("width"), height=st.get("height"), bitDepth=bit_depth(st),
                   dolbyVision=dolby_vision(st), stereo3d=stereo3d(st),
                   hdr10Metadata=any(("Mastering display" in k or "Content light" in k) and set(x) > {"side_data_type"}
                                     for k, x in said))
    elif kind == "audio":
        out.update(channels=gate_digits(st.get("channels")) or 1, sound=sound_kind(codec, st.get("profile")))
    elif kind == "subtitle":
        out.update(form=subtitle_form(codec), styled=str(codec or "").lower() in STYLED_SUBS)
    elif kind == "attachment":
        out.update(font=font_named(gate_dict(st.get("tags")).get("mimetype"), gate_dict(st.get("tags")).get("filename")))
    return out


def record_facts(x):
    """The same of a stream of a source record. An attachment that is a font by its first bytes alone is no font by what
    its probe says, and its record says by which bytes (signature)."""
    kind = x.get("type")
    out = {"kind": kind, "codec": x.get("codec"), "language": (x.get("language"), x.get("languageRaw"))}
    if kind == "video":
        hdr = gate_dict(x.get("hdr"))
        out.update(cover=gate_dict(x.get("dispositions")).get("attachedPic", False), width=x.get("width"),
                   height=x.get("height"), bitDepth=x.get("bitDepth"), dolbyVision=hdr.get("format") == "dolby-vision",
                   stereo3d=x.get("stereo3d"),
                   hdr10Metadata=bool(hdr.get("masteringDisplay") or hdr.get("contentLightLevel")))
    elif kind == "audio":
        out.update(channels=x.get("channels"), sound=(x.get("lossless"), x.get("objectAudio")))
    elif kind == "subtitle":
        out.update(form=x.get("form"), styled=x.get("styled"))
    elif kind == "attachment":
        out.update(font=x.get("role") == "font" and not x.get("signature"))
    return out


def record_against_probe(record, probe):
    """Why a source record is not the one of the probe kept beside it, or None: the two list the same streams, by their
    index, and the record says of each what the probe does (probe_facts, record_facts). A stream the record leaves out
    would be lost without a word."""
    streams, of = gate_dict(record).get("streams"), gate_dict(probe).get("streams")
    if not isinstance(streams, list) or not isinstance(of, list) or not all(isinstance(x, dict) for x in streams + of):
        return "the streams of its record, or of its probe, can't be read"
    mine, theirs = ([gate_count(x.get("index")) for x in side] for side in (streams, of))
    if None in mine + theirs or len(set(mine)) < len(mine) or len(set(theirs)) < len(theirs):
        return "a stream of its record, or of its probe, has no index of its own"
    if set(mine) != set(theirs):
        return "its record and its probe do not list the same streams: " \
            + ", ".join(str(i) for i in sorted(set(mine) ^ set(theirs)))
    told = {gate_count(x.get("index")): record_facts(x) for x in streams}
    for st in of:
        i = gate_count(st.get("index"))
        facts = probe_facts(st)
        if told[i]["kind"] != facts["kind"]:
            return f"stream {i} is {facts['kind']} by its probe, {told[i]['kind']} by its record"
        other = [k for k in facts if not gate_same(facts[k], told[i][k])]
        if other:
            return f"its record says otherwise than its probe of stream {i}: {', '.join(other)}"
    return None


# The lowest release of ffprobe a probe is taken from: an older one has no word for object sound (6.1) or a second view (7.1), and lists
# neither as if there were none.
FFPROBE_LEAST = (7, 1)


def probe_unsure(record, probe):
    """Why the probe kept beside a source record may not say all that its file holds, or None: it holds an error; it lists other than as
    many streams as its format counts (nb_streams), or that count can't be read; or the record doesn't say that an ffprobe of FFPROBE_LEAST
    or later wrote it (probe.version, the first line of ffprobe -version), a build without a release's number too."""
    many, listed = gate_digits(gate_dict(probe.get("format")).get("nb_streams")), len(probe["streams"])
    if "error" in probe:
        return "its probe holds an error: it was not read to its end"
    if many != listed:
        return f"its probe lists {listed} streams, and counts {'none' if many is None else many}"
    version = gate_dict(record.get("probe")).get("version")
    release = re.match(r"ffprobe version n?([0-9]{1,3})\.([0-9]{1,3})(?![0-9])", version) if isinstance(version, str) else None
    if not release or tuple(map(int, release.groups())) < FFPROBE_LEAST:
        return f"its probe is not known to be of an ffprobe of {'.'.join(map(str, FFPROBE_LEAST))} or later ({version!r})"
    return None


def track_essence(audio, subs, closed_captions):
    """What a file's or a package's tracks are for, the same for both."""
    def langs(items, purposes):
        return sorted({lang(x.get("language"))[0] for x in items if x.get("purpose") in purposes and x.get("language")})
    return {"commentarySubtitles": sum(1 for x in subs if x.get("purpose") == "commentary"),
            "audioDescriptionTracks": sum(1 for x in audio if x.get("purpose") == "description"),
            "sdhSubtitleLanguages": langs(subs, ("sdh",)),
            "forcedSubtitleLanguages": langs(subs, ("forced", "signs-songs")),
            "closedCaptions": bool(closed_captions)}


def most_channels(tracks):
    """The most channels a track has, 0 of no track; None where a track doesn't say how many it has."""
    counts = [gate_count(x.get("channels")) for x in tracks]
    return None if None in counts else max(counts, default=0)


def source_essence(streams, chapters, off=None, plan=None):
    """What a file carries, reduced to what a package can fail to carry. Its closed captions are its
    first picture's, or a stream's that is closed captions of its own (closedCaptions of a subtitle or
    data stream), and known (closedCaptionsKnown) where such a stream or the picture's caption signature
    (captionSignature) says them, or where the picture's caption read tells them — a window or the scan of its
    packets shows them, or every window was read and none does, AND a scan of every packet of it (captionScan)
    found no caption signature, of a file on the closed lists of how captions are carried (off,
    its off_list, empty): of a stream read in windows alone, however many of them, of one a window of which could
    not be read (no frames, captions false) and none
    shows them, or of a file off the lists, closedCaptions false says nothing was seen, not that there is
    nothing, and the deletion gate keeps the original for it.
    Its picture is in fields (interlaced) where its field order marks it so (tt, bb, tb, bt) or a caption
    window of it counted interlaced frames (windows_count_fields). The picture's read tells none as
    read_tells_none holds it over the plan's span of its probe (plan, plan_of): six at their places, on
    frames of their own, each of half its packets and 24 frames, or the whole picture, and the scan (captions_known)."""
    streams = [x for x in gate_list(streams) if isinstance(x, dict)]
    a, sub = ([x for x in streams if x.get("type") == kind] for kind in ("audio", "subtitle"))
    v0 = picture_of(streams) or {}
    hdr = gate_dict(v0.get("hdr"))
    most = most_channels(a)
    words = lambda items: sorted({x["language"] for x in items if x.get("language") and isinstance(x["language"], str)})
    return {
        "maxAudioChannels": most, "surround": None if most is None else most > 2,
        "losslessAudio": any(x.get("lossless") for x in a),
        "objectAudio": any(x.get("objectAudio") in ("atmos", "dts-x") for x in a),
        "maxVideoHeight": v0.get("height"), "videoBitDepth": v0.get("bitDepth"),
        "hdr10Metadata": bool(hdr.get("masteringDisplay") or hdr.get("contentLightLevel")),
        "dolbyVision": hdr.get("format") == "dolby-vision", "stereo3d": bool(v0.get("stereo3d")),
        "interlaced": (v0.get("fieldOrder") or "progressive") not in ("progressive", "unknown", None)
        or "captionWindows" in v0 and windows_count_fields(v0.get("captionWindows")),
        "audioLanguages": words(a), "subtitleLanguages": words(sub),
        "subtitleTracks": len(sub), "imageSubtitles": any(x.get("form") == "image" for x in sub),
        "styledSubtitles": any(x.get("styled") for x in sub),
        "fonts": any(x.get("type") == "attachment" and x.get("role") == "font" for x in streams),
        "chapters": bool(chapters),
        "commentaryTracks": sum(1 for x in a if x.get("purpose") == "commentary"),
        **track_essence(a, sub, v0.get("closedCaptions", False)
                        or any(x.get("closedCaptions") for x in streams if x.get("type") in ("subtitle", "data"))),
        **({"closedCaptionsKnown": True} if captions_known(streams, off, plan) else {}),
    }


def says_hdr10(videos):
    """Whether the top one of a package's video renditions is in PQ, and every one of them in PQ says that it carries the original's HDR10
    metadata (hdr10Metadata), as the packager read it from the stream's side data and its first frames."""
    pq = [x for x in videos if x.get("videoRange") == "PQ"]
    return bool(pq) and pq[0] is videos[0] and all(x.get("hdr10Metadata") is True for x in pq)


def package_essence(man, source=None, streams=None):
    """What a package carries, in the terms of a source's essence. The 5.1 companions under
    renditions.audioSurround count for the channels and the languages it carries; a track is counted
    once, by its stereo rendition, for what a track is for. A top video rendition that is the
    original's own stream, copied (encoder 'copy'), in PQ, carries the HDR10 metadata in its bitstream
    when the original — source, its essence — had it, and so does a package every video rendition of
    which in PQ, the top one among them, says its init segment carries the original's (hdr10Metadata),
    encoded or not. One in PQ that says nothing of it — one whose init segment could not take it — and
    anything else re-encoded is taken to have lost it.

    A package has closed captions when its top video rendition says its own stream carries them
    (closedCaptions): CEA-608/708 captions in the stream's SEI, as the packager read them from the
    rendition's frames — a copy of the original's stream keeps the original's, an encode those
    its encoder wrote. The top rendition is the package's full picture, as a source's essence has the
    captions of its first video stream: what a lower rung lacks, the top one still carries. A top
    rendition that says nothing of them has none, and neither has the package.

    A package that says what its picture is as far as fields go (scan) has what was done of it (scan: its done),
    and none says nothing of it.

    A package has styled subtitles when a subtitle keeps its styled original (styled), and fonts when
    it lists a font file (fonts). Where the source's streams are given — a source record's streams —
    it has them only when it carries them for every stream that has them: each styled subtitle stream
    by a subtitle made from it that keeps its original, each font attachment by a font file taken from
    it, both by sourceStreamIndex. A styled track kept as WebVTT alone, or a font left out, so leaves
    the package without them, and the deletion gate names them. Of a package of several originals, where none are
    given, one is enough: which of them it lacks, the gate says of each by itself (tracks_lost)."""
    man = gate_dict(man)
    ren = gate_dict(man.get("renditions"))
    vids, auds, more, subs, files = ([x for x in gate_list(v) if isinstance(x, dict)] for v in (
        ren.get("video"), ren.get("audio"), ren.get("audioSurround"), man.get("subtitles"), man.get("fonts")))
    every = auds + more
    v0 = vids[0] if vids else {}
    codec = v0.get("codec") if isinstance(v0.get("codec"), str) else ""
    copied_pq = v0.get("encoder") == "copy" and v0.get("videoRange") == "PQ"
    named = lambda x: isinstance(x.get("path"), str) and bool(x["path"].strip())
    styled = {gate_count(x.get("sourceStreamIndex")) for x in subs if named(gate_dict(x.get("styled")))
              and x["styled"].get("format") in STYLED_FORMATS}
    fonts = {gate_count(x.get("sourceStreamIndex")) for x in files if named(x)}
    most = most_channels([dict(x, channels=x.get("channels") or 0) for x in every])
    words = lambda items: sorted({lang(x["language"])[0] for x in items if x.get("language")})
    done = gate_dict(man.get("scan")).get("done")

    def carried(taken, has):
        # every stream of the source that has it is one the package took it from
        return bool(taken) and (streams is None or all(gate_count(x.get("index")) in taken - {None} for x in gate_list(streams)
                                                       if isinstance(x, dict) and has(x)))

    return {
        "maxAudioChannels": most, "surround": None if most is None else most > 2,
        "losslessAudio": False, "objectAudio": False, "maxVideoHeight": v0.get("height"),
        "videoBitDepth": 10 if codec.startswith(("hev1.2", "hvc1.2")) else (8 if codec else None),
        "hdr10Metadata": bool((copied_pq or says_hdr10(vids)) and gate_dict(source).get("hdr10Metadata")),
        "dolbyVision": False,
        "stereo3d": False, "interlaced": False,
        "audioLanguages": words(every), "subtitleLanguages": words(subs),
        "subtitleTracks": len(subs),
        "imageSubtitles": any(x.get("format") in IMAGE_FORMATS for x in subs),
        "styledSubtitles": carried(styled, lambda x: x.get("type") == "subtitle" and x.get("styled")),
        "fonts": carried(fonts, lambda x: x.get("type") == "attachment" and x.get("role") == "font"),
        "chapters": False,
        "commentaryTracks": sum(1 for x in auds if x.get("purpose") == "commentary"),
        **track_essence(auds, subs, v0.get("closedCaptions") is True),
        **({"scan": done.strip()} if isinstance(done, str) and done.strip() else {}),
    }


# The keys of the gate no person's answer lets an original go by: its closed captions and its fields (ADR-0015), and what
# is not known because the records can't be held to each other (records), or the package is not there to stand for it
# (package), not known to be as long (duration), not known to be made of every original of its version, or its picture of
# their film (sources), or its
# picture is not an encode of a known encoder (copiedPicture): what proves a package's picture whole is that its frames
# were decoded and encoded, and nothing proves it of a copy; or a sound that is not known to start where it did (soundStart),
# or a picture not known to have all its pictures (pictures): a film out of step, or with a hole in it, is no whole one. Every
# other key is a loss a person may accept by its name.
CARRIED_KEYS = ("closedCaptions", "interlaced")
NEVER_ACCEPTED = (*CARRIED_KEYS, "package", "records", "duration", "copiedPicture", "sources", "soundStart", "pictures")
# The encoders a rendition's encoder may name.
ENCODERS = ("hevc_nvenc", "h264_nvenc", "libx265", "libx264")


def essence_against(stated, computed, skip=()):
    """Which keys of an essence as a record states it are not what its own record makes of it (computed): left out,
    another value, or one the record gives no reason for. skip, those another rule holds. All of them where the essence
    is no object."""
    stated = gate_dict(stated)
    return sorted(k for k in set(stated) | set(computed) if k not in skip
                  and not (k in stated and k in computed and gate_same(stated[k], computed[k])))


def source_against(record, probe):
    """Why what a source record says its original carries can't be relied on, or None: it is not the record of the probe
    kept beside it (record_against_probe), that probe may not say all (probe_unsure), or its stated essence is not what its own streams and the probe's chapters
    make (source_essence). What it knows of its closed captions is gate_holds' to hold."""
    if not isinstance(record, dict):
        return "a source record of it can't be read"
    why = record_against_probe(record, probe) or probe_unsure(record, probe)
    if why:
        return why
    other = essence_against(record.get("essence"), source_essence(record.get("streams"), gate_dict(probe).get("chapters")),
                            ("closedCaptionsKnown",))
    return "the essence its record states is not what its streams and its probe say: " + ", ".join(other) if other else None


def package_against(package, essence, streams):
    """Why what a package record says it carries can't be relied on, or None: its stated essence is not what its own
    renditions, subtitles and fonts make (package_essence) for the original of essence, whose record's streams are
    streams."""
    other = essence_against(gate_dict(package).get("essence"), package_essence(package, essence, streams))
    return "the essence its package states is not what its renditions, subtitles and fonts say: " + ", ".join(other) \
        if other else None


def package_standing(package, marker, record_sha, sums_sha):
    """Why the package of a version does not stand for an original, or None where it does: its record (package) is
    there and can be read; it is finished, the text of its .complete marker (marker, None: there is none) being the
    sha256:<hex> of package.json (record_sha); it is not stale (state is complete); and its checksums are filled and
    are the file beside it (sums_sha, the sha256:<hex> of checksums.sha256, None: there is none), none pending."""
    if not isinstance(package, dict):
        return "it has no package, or one that can't be read"
    if not isinstance(marker, str) or not isinstance(record_sha, str) or marker.strip() != record_sha:
        return "its package is not finished: no .complete beside it that names its record"
    if package.get("state") != "complete":
        return f"its package is {package.get('state')!r}, not complete"
    sums = gate_dict(package.get("checksums"))
    if "pending" in sums or not isinstance(sums.get("sha256"), str):
        return "the checksums of its package are pending"
    if sums["sha256"] != sums_sha:
        return "the checksums file of its package is not there, or not the one its record names"
    return None


# The range a picture's light is coded in, by ffprobe's color_transfer: the VIDEO-RANGE of a rendition of the same. Any
# other word is of no range known here; none at all, or unknown, is SDR but of a Dolby Vision picture, one with HDR10 metadata, or one
# whose primaries or matrix are of another than SDR: each of them none, unknown or one of these.
PQ_TRANSFERS = ("smpte2084",)
HLG_TRANSFERS = ("arib-std-b67",)
SDR_TRANSFERS = ("bt709", "smpte170m", "smpte240m", "bt470m", "bt470bg", "bt1361e", "iec61966-2-1", "iec61966-2-4",
                 "bt2020-10", "bt2020-12")
SDR_PRIMARIES = ("bt709", "bt470m", "bt470bg", "smpte170m", "smpte240m", "film")
SDR_MATRICES = ("bt709", "fcc", "bt470bg", "smpte170m", "smpte240m", "gbr")
# How far a width may lie under the original's and be the same: an encoder rounds a side to an even number.
WIDTH_SLACK = 2
# What says no ratio of a picture's samples: they are taken as square then.
NO_RATIO = (None, "0:1", "N/A")


def lit(st):
    """Whether a stream or a frame lists HDR10 metadata among its side data, whatever that says."""
    return any("Mastering display" in kind or "Content light" in kind for kind, _ in side_data(st))


def frames_told(scans):
    """What the first frame of a picture says by each scan of its packets (firstFrame), in the words of a probe's stream, None of a scan that
    doesn't say it."""
    return [{"color_primaries": x["primaries"], "color_transfer": x["transfer"], "color_space": x["matrix"], "side_data_list": [
        {"side_data_type": kind} for kind in x["sideData"]]} if x else None for x in (scan.get("firstFrame") for scan in scans)]


def video_range(film, frames=()):
    """PQ, HLG or SDR, the range of a probe's picture stream, None where that isn't told. The probe gives what the container says, where it says
    anything, and the stream may say another: frames are its first frame's own words (frames_told), and the wider range counts. PQ and
    HLG both, or a word that is none of a range known here, tell none, and neither does one of them that names no transfer and has a sign of
    another range than SDR, unless another names PQ or HLG."""
    names, untold = set(), False
    for x in (film, *frames):
        transfer = x.get("color_transfer")
        name = next((name for name, words in (("PQ", PQ_TRANSFERS), ("HLG", HLG_TRANSFERS), ("SDR", SDR_TRANSFERS)) if transfer in words), None)
        if name:
            names.add(name)
        elif transfer not in (None, "unknown"):
            return None
        else:
            untold = untold or x.get("color_primaries") not in (None, "unknown", *SDR_PRIMARIES) \
                or x.get("color_space") not in (None, "unknown", *SDR_MATRICES) or dolby_vision(x) or lit(x)
    wide = names & {"PQ", "HLG"}
    return None if len(wide) > 1 or untold and not wide else wide.pop() if wide else "SDR"


def shown_width(width, ratio):
    """The width a picture is shown at, its samples as wide as ratio says ('64:45'; none or 0:1: as wide as high), or None
    where either can't be read."""
    width = gate_count(width)
    if width is None or ratio in NO_RATIO:
        return width
    m = re.fullmatch(r"([0-9]{1,9}):([0-9]{1,9})", ratio) if isinstance(ratio, str) else None
    return width * int(m.group(1)) / int(m.group(2)) if m and int(m.group(1)) and int(m.group(2)) else None


def square(ratio):
    """Whether a ratio of samples shown_width can read says they are as wide as high, or none says otherwise."""
    return ratio in NO_RATIO or len(set(ratio.split(":"))) == 1


def rate_of(value):
    """Frames a second as a package gives them, a ratio ('24000/1001') or a decimal ('23.976'), None for neither."""
    step = frame_step_of({"avg_frame_rate": value})
    if step is not None:
        return 1 / step
    return float(value) if isinstance(value, str) and re.fullmatch(r"[0-9]{1,6}(\.[0-9]{1,9})?", value) and float(value) > 0 else None


def sound_length(st, plan):
    """How far after the start of the picture (plan's) a sound of a probe ends, in seconds, or None where the probe says
    nothing of its own length: its start and duration, else the longest DURATION tag Matroska gives it (h:mm:ss), which
    counts from the start of the file and is taken whole. A tag of 0 is one nobody filled in, and one that can't be read
    hides none that can: a picture's have to be read all (tag_end), as its end is moved by them; a sound's only say more."""
    length = gate_seconds(st.get("duration"))
    if length is not None and length > 0:
        start = gate_seconds(st.get("start_time"))
        return (plan["start"] if start is None else start) + length - plan["start"]
    ends = []
    for k, v in gate_dict(st.get("tags")).items():
        if str(k).lower().startswith("duration"):
            m = re.fullmatch(r"([0-9]{1,6}):([0-9]{2}):([0-9]{2}(?:\.[0-9]{1,12})?)", v) if isinstance(v, str) else None
            if m:
                ends.append(int(m.group(1)) * 3600 + int(m.group(2)) * 60 + float(m.group(3)))
    return max((x for x in ends if x > 0), default=None)


def lengths_of(record, probe):
    """(picture, {index of a sound: its length}, file, tolerance) of an original in seconds: the plan's span of its
    picture, each of its sounds (sound_length; one the probe gives no length, or that ends before the picture starts, is as
    long as the file), the longest of
    those and what the container says, and how far a package may be off (caption_tolerance). None without a plan."""
    plan = plan_of(probe, gate_dict(gate_dict(record).get("container")).get("durationMs"), gate_dict(record).get("file"))
    if plan is None:
        return None
    picture = plan["end"] - plan["start"]
    whole = max(picture, gate_seconds(gate_dict(probe.get("format")).get("duration")) or 0)
    sounds = {gate_count(st.get("index")): sound_length(st, plan) for st in gate_list(probe.get("streams"))
              if isinstance(st, dict) and st.get("codec_type") == "audio"}
    sounds = {i: whole if n is None or n <= 0 else n for i, n in sounds.items()}
    return picture, sounds, max([whole, *sounds.values()]), caption_tolerance(plan)


def rendition_lasts(rendition, least, most, slack):
    """Whether a rendition of a package has segments, and its last ends (durationMs) from least to most seconds after its
    start, within slack."""
    ends = gate_number(rendition.get("durationMs"))
    return ends is not None and (gate_count(rendition.get("segments")) or 0) > 0 and least - slack <= ends / 1000 <= most + slack


def sounds_end(of):
    """{index of a sound: where it ends} in a package of the originals of lengths_of, joined in their order: in the last of
    them that has it, behind the whole length of each before it."""
    ends, before = {}, 0
    for _, sounds, whole, _ in of:
        ends.update({i: before + n for i, n in sounds.items()})
        before += whole
    return ends


def length_lost(records, probes, package):
    """Why the package of a version isn't as long as its originals, or None: the length it states, the end of its top video
    rendition's last segment, and of every rendition of a sound of theirs, are the originals' own (lengths_of), of
    several joined in their order, each behind the whole of the one before, its longest stream: the picture ends where the
    last one's does, a sound where it does in the last that has it (sounds_end), within the tolerance of each. A length
    that is missing, 0 or can't be read is not."""
    of = [lengths_of(r, p) for r, p in zip(records, probes)]
    if not of or None in of:
        return "how long the original is can't be told"
    whole, slack = (sum(x[i] for x in of) for i in (2, 3))
    picture, sounds = whole - of[-1][2] + of[-1][0], sounds_end(of)
    length = gate_number(package.get("durationMs"))
    if length is None or not picture - slack <= length / 1000 <= whole + slack \
            or length / 1000 < max([picture, *sounds.values()]) - slack:
        return f"the package says it is {package.get('durationMs')!r} ms long, the original is {whole:.3f} s"
    ren = gate_dict(package.get("renditions"))
    top = gate_dict(next(iter(gate_list(ren.get("video"))), None))
    if not rendition_lasts(top, picture, whole, slack):
        return f"its top video rendition does not say that it lasts to the end ({top.get('durationMs')!r} ms)"
    for a in map(gate_dict, gate_list(ren.get("audio")) + gate_list(ren.get("audioSurround"))):
        i = gate_count(a.get("sourceStreamIndex"))
        if i in sounds and not rendition_lasts(a, sounds[i], whole, slack):
            return f"its rendition of sound {i} does not say that it lasts to the end ({a.get('durationMs')!r} ms)"
    return None


def of_original(x, source, several):
    """Whether a rendition, a script or a font of a package is of the original source: it names it (sourceIds), or names none where
    there is one original alone (several false)."""
    return source in gate_list(x.get("sourceIds")) or not several and "sourceIds" not in x


def renditions_of(st, package, source, several):
    """(the renditions a package has of a sound or a subtitle st of an original's probe, those of them in its language), a language
    the original doesn't tell being any: of its stream (sourceStreamIndex) and of that original (of_original). A subtitle made from a
    file beside the original is of no stream."""
    ren, i, told = gate_dict(package.get("renditions")), gate_count(st.get("index")), lang(gate_dict(st.get("tags")).get("language"))[0]
    entries = gate_list(ren.get("audio")) + gate_list(ren.get("audioSurround")) if st.get("codec_type") == "audio" \
        else [x for x in gate_list(package.get("subtitles")) if "fromSidecar" not in gate_dict(x)]
    of = [x for x in map(gate_dict, entries) if i is not None and gate_count(x.get("sourceStreamIndex")) == i and of_original(x, source, several)]
    return of, [x for x in of if told in (None, "und") or lang(x.get("language"))[0] == told]


def scripts_of(entries, source, several):
    """The scripts the subtitles entries of a package keep beside them (styled) of the original source: each a file, in one of
    STYLED_FORMATS."""
    return [x for x in (gate_dict(y.get("styled")) for y in entries) if isinstance(x.get("path"), str) and x["path"].strip()
            and x.get("format") in STYLED_FORMATS and of_original(x, source, several)]


def as_form(x, pictures):
    """Whether a subtitle of a package is one of pictures, where pictures says so, or one of text."""
    return isinstance(x.get("format"), str) and (x["format"] in IMAGE_FORMATS) == pictures


def tracks_lost(probe, package, source=None, several=False):
    """The streams of an original its package has none of, {key: why}, each by its index in the probe. A sound or a
    subtitle needs a rendition that names it (sourceStreamIndex), in its language where it has one, a sound with as many
    channels, a subtitle of pictures as pictures and one of text as text; a subtitle made from a file beside the
    original, or attached, stands for no stream. A styled subtitle needs its script beside that (styled), and a font its
    file, each by the same index. An attachment that is no font, a cover, and a stream of data but an MP4's chapter track
    have no place in a package.

    source is the original's sourceId, and several whether the package is made of more than it: each of them has a stream
    of that index then, and another sound or subtitle there, perhaps. So the key names the original too (audioTrack:<sourceId>:3),
    and a rendition of a sound, a subtitle, a script and a font each have to say which of them they are of (sourceIds): all whose
    stream was joined in it, or the one it was taken from."""
    found, out = {}, {}
    named = lambda x: isinstance(x.get("path"), str) and bool(x["path"].strip())  # noqa: E731
    for st in map(gate_dict, gate_list(gate_dict(probe).get("streams"))):
        i, kind, codec = gate_count(st.get("index")), st.get("codec_type"), st.get("codec_name")
        told, facts = lang(gate_dict(st.get("tags")).get("language"))[0], probe_facts(st)
        of, same = renditions_of(st, package, source, several)
        if kind == "audio":
            most, had = most_channels(same), gate_digits(st.get("channels"))
            if not same:
                found["audioTrack", i] = f"no rendition is of sound {i} ({codec}, {told})"
            elif not had or most is None or most < had:
                found["audioChannels", i] = f"sound {i} has {had or 'an untold number of'} channels, its renditions {most} at most"
        elif kind == "subtitle":
            pictures = subtitle_form(codec) == "image"
            if not any(as_form(x, pictures) for x in same):
                found["subtitleTrack", i] = f"no subtitle is of stream {i} ({codec}, {told}), as {'pictures' if pictures else 'text'}"
            if facts["styled"] and not scripts_of(of, source, several):
                found["styledSubtitle", i] = f"no subtitle keeps the script of the styled stream {i} ({codec}, {told})"
        elif kind == "attachment" and facts["font"]:
            if i is None or not any(gate_count(x.get("sourceStreamIndex")) == i and named(x) and of_original(x, source, several)
                                    for x in map(gate_dict, gate_list(package.get("fonts")))):
                found["font", i] = f"no font file is of attachment {i} ({codec})"
        elif kind == "attachment" or kind == "video" and attached_picture(st):
            found["attachment", i] = f"attachment {i} ({codec}) is no font, and in no package"
        elif kind not in ("video", "attachment") and not chapter_track(st, probe):
            found["dataStream", i] = f"stream {i} ({kind}, {codec}) is in no package"
    for (key, i), why in found.items():
        out[f"{key}:{source}:{i}" if several else f"{key}:{i}"] = why
    return out


def frame_lost(frame):
    """What the first frame of an original's picture has (frame, of frames_told) that no package keeps, {key: why}: Dolby Vision, two views, HDR10+,
    and side data that is on no list (FRAME_SIDE_DATA)."""
    out = {key: f"its first frame has {what}, which no package does" for key, has, what in (
        ("dolbyVision", dolby_vision, "Dolby Vision"), ("stereo3d", stereo3d, "a word of two views"), ("hdr10Plus", probe_hdr10plus, "HDR10+")) if has(frame)}
    other = [kind or "without a name" for kind, _ in side_data(frame) if kind not in FRAME_SIDE_DATA]
    if other:
        out["pictureMetadata"] = f"its first frame has what no package keeps: {', '.join(other)}"
    return out


def top_step_of(film, container):
    """One over the frame rate the top rendition of a package is held to (frameRate), None where the probe of the original
    (film, its picture) doesn't tell it. It is the plan's frame step (frame_step_of), the average, where the probe's two rates
    agree within RATE_SLACK. An r_frame_rate above the average is the one: the original's rate varies, and a package at the
    average may have fewer pictures than its fastest part. An original whose probe says no r_frame_rate is not known to have one
    rate.

    An r_frame_rate below the average by more than RATE_SLACK doesn't tell the rate either: ffprobe takes it from the pictures
    at the start, so a file that gets faster later has the slower rate there, and no rate is known that keeps its pictures.
    Only where the average has no more than one picture more than r_frame_rate holds in the length of the stream (its duration,
    which the probe then has to say) is it one rate: a last picture that lasts shorter than the others, and times rounded to
    milliseconds, leave that much in a short file.

    MPEG-1 alone has, at one rate, an r_frame_rate of twice it in a transport and a program stream (container, the probe's
    format_name): ffprobe takes it there from the rate the stream states, and counts fields. MPEG-1 has neither field pictures
    nor repeated fields, so exactly twice the average is one rate. In any other container it is read as any codec's."""
    step, fastest = frame_step_of(film), frame_step_of({"avg_frame_rate": film.get("r_frame_rate")})
    if step is None or fastest is None:
        return None
    streamed = film.get("codec_name") == "mpeg1video" and container in CONTAINERS[2:4]
    if streamed and abs(step / fastest - 2) <= 2 * RATE_SLACK:
        return step
    if step > fastest * (1 + RATE_SLACK):
        return fastest
    if fastest > step * (1 + RATE_SLACK):
        seconds = gate_seconds(film.get("duration"))
        if seconds is None or seconds <= 0 or seconds * (1 / step - 1 / fastest) > 1 + RATE_SLACK:
            return None
    return step


def picture_lost(probe, package, frames=()):
    """What the top video rendition of a package doesn't have as the original's picture does, {key: why}: its frame rate
    (frameRate, top_step_of), which is no higher either, as frames that were made up or a wrong count are no picture of it; its width as
    shown (maxVideoWidth) and its range (videoRange), by its probe and its first frame (frames, of frames_told: one for each scan that
    read it, None for one that doesn't say). What either doesn't say is lost. So is the HDR10 metadata of a picture in PQ whose
    probe lists none, or of one whose first frame has it (hdr10Metadata), as it may lie in the stream alone, unless the package says that
    it has it (says_hdr10); and what picture_unseen and frame_lost name.

    The package's picture has the original's shape, width to height as shown, but for WIDTH_SLACK of each side, and the original's own is
    the one its probe says it is shown in (display_aspect_ratio), where it says one: maxVideoWidth.

    Where the original's samples are not square the package states the ratio of its own (sampleAspectRatio, 1:1 where they
    were made square): one that says nothing may be shown too narrow or too wide. And it is no wider than its height allows
    then, as a width that was written as shown would count the ratio twice."""
    film, out = film_of(probe), {}
    if film is None:
        return out
    top = gate_dict(next(iter(gate_list(gate_dict(package.get("renditions")).get("video"))), None))
    step, rate = top_step_of(film, gate_dict(gate_dict(probe).get("format")).get("format_name")), rate_of(top.get("frameRate"))
    if step is None or rate is None or not 1 - RATE_SLACK <= rate * step <= 1 + RATE_SLACK:
        out["frameRate"] = (f"the original has {film.get('avg_frame_rate')} frames a second, its r_frame_rate is "
                            f"{film.get('r_frame_rate')}, its package has {top.get('frameRate')!r}")
    told, ratio, shown = film.get("sample_aspect_ratio"), top.get("sampleAspectRatio"), film.get("display_aspect_ratio")
    had, has = shown_width(film.get("width"), told), shown_width(top.get("width"), ratio)
    high, less = gate_count(film.get("height")), gate_count(top.get("height"))
    if had is None or has is None or has + WIDTH_SLACK < had:
        out["maxVideoWidth"] = f"the original is shown {had} wide, its package {has}"
    elif not square(told) and (ratio in NO_RATIO or not high or not less or has * high > (had + WIDTH_SLACK) * less):
        out["maxVideoWidth"] = f"the original's samples are {told}, {had} x {high} as shown, its package's {ratio!r}, {has} x {less}"
    elif not high or not less or has * high > (had + WIDTH_SLACK) * (less + WIDTH_SLACK) or had * less > (has + WIDTH_SLACK) * (high + WIDTH_SLACK):
        out["maxVideoWidth"] = f"the original is shown {had} x {high}, its package {has} x {less}: another shape"
    elif shown not in NO_RATIO and abs((shown_width(high, shown) or 0) - had) > WIDTH_SLACK:
        out["maxVideoWidth"] = f"the original's samples are {told}, {had} x {high} as shown, and its probe says it is shown {shown}"
    seen = [x for x in frames if x]
    light = video_range(film, seen)
    if light is None or top.get("videoRange") != light:
        out["videoRange"] = f"the original's range is {light or 'not told'}, its package's {top.get('videoRange') or 'not told'}"
    elif len(seen) < len(frames):
        out["videoRange"] = "whether its first frame is of the range its probe says is not known: the scan of its packets doesn't say it"
    videos = [x for x in gate_list(gate_dict(package.get("renditions")).get("video")) if isinstance(x, dict)]
    if any(map(lit, seen)) and not says_hdr10(videos):
        out["hdr10Metadata"] = "its first frame has HDR10 metadata, and its package doesn't say that it has it"
    elif light == "PQ" and not probe_facts(film)["hdr10Metadata"] and not says_hdr10(videos):
        out["hdr10Metadata"] = "whether its picture has HDR10 metadata is not known: its probe lists none, which may lie in the stream alone"
    out.update(picture_unseen(film))
    for frame in seen:
        for key, why in frame_lost(frame).items():
            out.setdefault(key, why)
    return out


def picture_of_another(probes, package):
    """Why the top video rendition of a package is not known to be made of its originals' film, or None: it names the stream it was
    made of (sourceStreamIndex), and that is the film's (film_of) in every one of them. A cover's, or no stream at all, is a
    picture of who knows what."""
    top = gate_dict(next(iter(gate_list(gate_dict(package.get("renditions")).get("video"))), None))
    made = gate_count(top.get("sourceStreamIndex"))
    for film in filter(None, map(film_of, probes)):
        if made is None or made != gate_count(film.get("index")):
            return f"its top video rendition is made of stream {top.get('sourceStreamIndex')!r}, and the original's film is stream {film.get('index')!r}"
    return None


def copied_picture(package):
    """Why the picture of a package is not known to be an encode of its original's, or None: the encoder of its top video
    rendition is none of ENCODERS - copy, one not known here, or none given."""
    top = gate_dict(next(iter(gate_list(gate_dict(package.get("renditions")).get("video"))), None))
    return None if top.get("encoder") in ENCODERS else \
        f"its top video rendition is not known to be encoded (encoder {top.get('encoder')!r}): nothing proves a copy whole"


def sources_unnamed(version, records, package):
    """Why the originals of a version are not known to be the ones its package was made of, or None: records are those of
    the sources the version names (sourceIds), each once and in its order; and a package of more than one names them all
    itself (its sourceIds, the same in the same order), as one made of the first file alone looks no different. One of one
    original names it, or its own scan names the file that was read (verified) and that is it: by neither it may be made
    of any file, whatever another package of the title proves. What it names it is held to, both."""
    ids = gate_dict(version).get("sourceIds")
    if not isinstance(ids, list) or not ids or not all(isinstance(i, str) and i for i in ids) or len(set(ids)) < len(ids):
        return "the originals its version was made from can't be read"
    if [gate_dict(r).get("sourceId") for r in records] != ids:
        return "the source records are not those its version names"
    if isinstance(package, dict) and (len(ids) > 1 or "sourceIds" in package) and package.get("sourceIds") != ids:
        return f"the version is made of {len(ids)} originals, and its package does not say that it is made of them"
    read = gate_dict(gate_dict(gate_dict(package).get("scan")).get("verified"))
    if ("qh1" in read or "sizeBytes" in read) and file_told(read) not in [file_recorded(gate_dict(r).get("file")) for r in records]:
        return "the file its package's scan read is none of the version's originals"
    if isinstance(package, dict) and "sourceIds" not in package and None in file_told(read):
        return "its package does not say what it was made of: neither its sources nor the file its scan read"
    return None


def chapters_lost(version, probes):
    """Why chapters of the originals are lost, or None: the version keeps the marks (chapters), and has fewer of them than
    the files, marks at one time counted once on either side. The chapter track of an MP4 is on the closed lists because of
    them."""
    had = sum(len({str(gate_dict(c).get("start_time", f"no time {n}")) for n, c in enumerate(gate_list(gate_dict(p).get("chapters")))}) for p in probes)
    kept = len({gate_count(gate_dict(c).get("startMs")) for c in gate_list(gate_dict(version).get("chapters"))} - {None})
    return f"the originals have {had} chapters, the version keeps {kept}" if kept < had else None


def chapters_hidden(probe, scans):
    """Why the probe of an original is not known to list all chapters of its file, or None: a scan of its packets that tells none
    (scans) counts the chapters a Matroska file holds (chapters), and it is another number, or no scan says it. A probe lists
    those of one time once and none in a chapter, and no field here says which edition one is of: none of them is in the
    version's record. A person may accept that, by the key chapters."""
    if gate_dict(gate_dict(probe).get("format")).get("format_name") != CONTAINERS[0]:
        return None
    listed = len(gate_list(probe.get("chapters")))
    held = next((x.get("chapters") for x in scans if x.get("chapters") != listed), listed)
    if held is None:
        return "how many chapters its file holds is not told by the scan of its packets"
    return None if held == listed else f"its file holds {held} chapters and its probe lists {listed}: it has more than one edition of them, chapters in a chapter, two at one time or some no probe reads"


def probe_hdr10plus(st):
    """Whether a probe's video stream lists the metadata of HDR10+ (SMPTE ST 2094-40)."""
    return any("2094-40" in kind for kind, _ in side_data(st))


def light_lost(record, probe, plan, scans):
    """Why the HDR10+ of an original's picture is lost, or None: its probe or a scan of its packets says it has it, or its
    range is PQ or not known and no scan that tells none looked for it and found none (hdr10plus). A probe seldom lists it, as
    it lies in the packets, and no package carries it. A picture in SDR or HLG has none but where something says so."""
    film = film_of(probe)
    if film is None:
        return None
    said = [gate_dict(x)["hdr10plus"] for x in scans if "hdr10plus" in gate_dict(x)]
    hdr = gate_dict(gate_dict(picture_of(gate_dict(record).get("streams"))).get("hdr"))
    if probe_hdr10plus(film) or hdr.get("format") == "hdr10plus" or any(x is not False for x in said):
        return "its picture carries HDR10+, which no package does"
    if video_range(film) in ("SDR", "HLG") or any(scan_tells_none(x, plan) for x in scans):
        return None
    return "whether its picture carries HDR10+ is not known: no scan of its packets looked for it"


def bytes_differ(plan, scans, packages):
    """Why the scan of an original's packets and the read-through of its frames are not known to be of the same bytes, or
    None: the scans that tell none give one sha256 of the whole file, and a package of the title whose read-through
    proves its frames whole (frames_proven) gives the same. None too where no scan tells none, or no package proves them:
    closedCaptions and interlaced hold it then."""
    seen = {x["sha256"] for x in scans if scan_tells_none(x, plan)}
    read = {gate_dict(gate_dict(k.get("scan")).get("verified")).get("sha256") for k in packages if frames_proven(k, plan)}
    return "its caption scan and the read-through of its frames read other bytes: their sha256 differ" \
        if len(seen) > 1 or seen and read and not seen & read else None


def file_unseen(probe):
    """What the probe of an original says of its file that can't be held to a package, {key: why}: a sound of which it isn't known whether
    it is lossless (losslessAudio, sound_told), and more than one programme, or no count of them (programs): a package is of one."""
    out, many = {}, gate_digits(gate_dict(gate_dict(probe).get("format")).get("nb_programs"))
    for st in map(gate_dict, gate_list(gate_dict(probe).get("streams"))):
        if st.get("codec_type") == "audio" and not sound_told(st.get("codec_name"), st.get("profile")):
            out["losslessAudio"] = f"whether sound {st.get('index')} ({st.get('codec_name')}, {st.get('profile')}) is lossless is not known"
    listed = len(gate_list(gate_dict(probe).get("programs")))
    if many is None or max(many, listed) > 1:
        out["programs"] = f"the file has {'an untold number of' if many is None else max(many, listed)} programmes, and a package is of one"
    return out


# How many milliseconds a sound may start earlier or later in a package than in its original, against the picture, by either of two readings:
# with the samples the original's codec put in front of it and without them. Which of the two a package was made of goes by the release of
# ffmpeg that read the original, so a right package has all of them between the two (AC-3 and E-AC-3 5 ms, Opus 7, MP3 23, AAC 21 at 48 kHz
# and 43 at 24 kHz, HE-AAC 44 at 48 kHz, and 88 at 24 kHz, which is always kept), and a millisecond of rounding on either side. 50 lies just
# above that, and is hardly more than one picture of a film (42 ms). The defect known counts the delay of reordered pictures on one side alone, two pictures as a rule: 83 ms at 24
# pictures a second, 80 at 25, 67 at 29.97, all seen. Above 40 pictures a second two are less, 40 ms at 50 and 33 at 60, and aren't.
SOUND_APART_MS = 50
# How many pictures the top rendition of a package may have fewer, or more, than each original: one at either end, which one decoder hands on
# and another doesn't, as the last of a file cut off. One that is lost elsewhere counts for one of them.
PICTURE_ENDS = 2
# How many cues of a text subtitle may have no text left: so many, or this share of them. A file has a few lines of nothing but a tag or a
# space, and each of them is a cue; a conversion that lost the text leaves many of them so, or all.
EMPTY_CUES, EMPTY_SHARE = 2, 0.02


def gate_whole(v):
    """v where it is a whole number of either sign, no boolean, and none a signed 64-bit one can't hold, else None."""
    return v if isinstance(v, int) and not isinstance(v, bool) and abs(v) <= GATE_COUNT_MAX else None


def sound_shifted(probes, package, starts):
    """Why a sound of a package is not known to start where it does in its original, or None: of every rendition of it, where it starts after
    the top video rendition (startMs of both) is where the sound starts after the picture in the original by the scan of its packets (starts:
    starts_told of the first original), within SOUND_APART_MS, by the time of its first packet and by that behind the samples its codec put in
    front of it, both, as a reader of the file may count them or not, and by every scan there is. A start neither says is not known; a probe's start_time says none, as it may be
    filled in with another stream's. Where no scan of the original tells none, closedCaptions keeps it, and only a number the package doesn't
    give is named. Of several originals the first alone has a start in the package; where a
    later one has a sound, nothing says where that one starts, and it is not known. A sound without a rendition is audioTrack's."""
    streams = [[st for st in map(gate_dict, gate_list(gate_dict(p).get("streams"))) if st.get("codec_type") == "audio"] for p in probes]
    if any(streams[1:]):
        return "it is made of several originals, and nothing says where the sound of a later one starts in it"
    film, ren = film_of(probes[0]) if streams else None, gate_dict(package.get("renditions"))
    if film is None:
        return None
    shown = gate_dict(next(iter(gate_list(ren.get("video"))), None)).get("startMs")
    for st in streams[0]:
        i = gate_count(st.get("index"))
        for a in map(gate_dict, gate_list(ren.get("audio")) + gate_list(ren.get("audioSurround"))):
            if i is None or gate_count(a.get("sourceStreamIndex")) != i:
                continue
            if None in (gate_whole(shown), gate_whole(a.get("startMs"))):
                return f"its package does not say where its picture and its sound {i} start (startMs {shown!r} and {a.get('startMs')!r})"
            for told in starts or ():
                (picture, _), (sound, before) = told.get(gate_count(film.get("index")), (None, None)), told.get(i, (None, None))
                if None in (picture, sound, before):
                    return f"where sound {i} starts in the original, or its picture, is not told by the scan of its packets"
                apart, skipped = max(((a["startMs"] - shown - round((sound + x - picture) * 1000, 3), x) for x in (0, before)), key=lambda x: abs(x[0]))
                if abs(apart) > SOUND_APART_MS:
                    return f"sound {i} starts {abs(apart):.0f} ms {'later' if apart > 0 else 'earlier'} against the picture than in the original" + (
                        f", where the {before * 1000:.0f} ms its codec put in front of it are {'left out' if skipped else 'heard'}" if before else "")
    return None


def pictures_lost(records, probes, package, packages):
    """Why the top video rendition of a package is not known to have every picture of its originals, or None: it says how many it has
    (pictures), and they are those a read-through of each original counted (verified, of a package of the title that proves it whole
    frames: frames_proven) but its leading pictures, which no decoder gives; or as many of them as its frame rate has, where that is lower (frameRate names that).
    Not more either, but for those that fill the length of the original at that rate: a gap is filled with held pictures, and a
    varying rate may be made even. PICTURE_ENDS for each original on either side. Without such a read-through the count is not compared: interlaced
    keeps the original then."""
    top = gate_dict(next(iter(gate_list(gate_dict(package.get("renditions")).get("video"))), None))
    has, rate = gate_count(top.get("pictures")), rate_of(top.get("frameRate"))
    if has is None:
        return f"its package does not say how many pictures its top video rendition has (pictures {top.get('pictures')!r})"
    had, least, lasts = 0, 0, 0
    for record, probe in zip(records, probes):
        plan = plan_of(probe, gate_dict(gate_dict(record).get("container")).get("durationMs"), gate_dict(record).get("file"))
        read = [k["scan"]["verified"] for k in packages if frames_proven(k, plan)]
        if not read:
            return None
        counted, share = max(v["packets"] - v["leading"] for v in read), 1 if rate is None else rate * plan["step"]
        had, least = had + counted, least + counted * (share if share < 1 - RATE_SLACK else 1)
        lasts += lengths_of(record, probe)[2] + caption_tolerance(plan)
    ends = PICTURE_ENDS * len(records)
    if not least - ends <= has <= max(had, lasts * (rate or 0)) + ends:
        return f"its top video rendition has {has} pictures, the original {had}"
    return None


def lines_told(scans):
    """{index of a subtitle stream of an original: how many of its packets hold a line or a picture} as the scans of its packets that tell none
    (scan_tells_none) say it (subtitles), the most where they differ, None where one can't count them. None where there is no such scan."""
    told = {}
    for x in (x for scan in scans for x in scan.get("subtitles", ())):
        told.setdefault(x["index"], []).append(x["events"])
    return {i: None if None in n else max(n) for i, n in told.items()} if scans else None


def starts_told(scans):
    """What each scan of an original's packets that tells none (scan_tells_none) says of its starts, a list of {index of the picture or a
    sound: (when its first packet is, how long the samples in front of it are), in seconds, None each where it isn't told}: a sound has to be in step
    by every one of them. None where there is no such scan."""
    return [{x["index"]: (gate_number(x["at"]), gate_number(x["priming"])) for x in scan["starts"]} for scan in scans] or None


def cues_short(x, text, read, had):
    """Why a subtitle of a package, or its script (x), is not known to have the lines of the original's stream, or None. It says how many it
    has (cues) and, of text (text), a script too, how many of them have none left (emptyCues). read is whether the original's packets were read, and had how many
    lines they hold, None where they weren't counted: x has no fewer - more are none lost, as where a line was split -, and at most
    EMPTY_CUES or EMPTY_SHARE of them without text, and not all."""
    cues, empty = gate_count(x.get("cues")), gate_count(x.get("emptyCues"))
    if read and had == 0:
        return None
    if cues is None or text and empty is None:
        return f"does not say how many lines it has (cues {x.get('cues')!r}" + (f", emptyCues {x.get('emptyCues')!r})" if text else ")")
    if not read:
        return None
    if had is None:
        return "can't be held to the original: no scan of its packets counted its lines"
    if cues < had:
        return f"has {cues} lines, the original {had}"
    if text and (empty > max(EMPTY_CUES, EMPTY_SHARE * cues) or empty >= cues):
        return f"has {empty} lines without text, of {cues}"
    return None


def cues_lost(ids, probes, package, lines):
    """The subtitles of a package that are not known to have every line of their stream, {key: why}, by its index, as tracks_lost names one
    (subtitleCues:2, or with its original, subtitleCues:<sourceId>:2). ids are the originals' sourceIds, probes their probes and lines
    what the scans of their packets counted (lines_told), one for each. One of the renditions of a stream has to have them (cues_short), of the
    pictures as pictures and the text as text; of a styled stream its script, where the package keeps it. One of several originals has the
    lines of each it is of. A stream without a rendition is subtitleTrack's. Where no scan of the original tells none, closedCaptions keeps
    it, and only a number the package doesn't give is named."""
    out, several = {}, len(ids) > 1
    streams = [[st for st in map(gate_dict, gate_list(gate_dict(p).get("streams"))) if st.get("codec_type") == "subtitle"] for p in probes]
    for n, source in enumerate(ids[:len(streams)]):
        for st in streams[n]:
            i, pictures, whys = gate_count(st.get("index")), subtitle_form(st.get("codec_name")) == "image", []
            of, same = renditions_of(st, package, source, several)
            scripts = scripts_of(of, source, several) if probe_facts(st)["styled"] else []
            for x in scripts or [x for x in same if as_form(x, pictures)]:
                also = [m for m, of_m in enumerate(streams) if ids[m:m + 1] and ids[m] in gate_list(x.get("sourceIds")) and any(gate_count(s.get("index")) == i for s in of_m)]
                counted = [told for m, told in enumerate(lines) if m == n or m in also]
                read = bool(counted) and None not in counted
                events = [c.get(i) for c in counted] if read else []
                whys.append(cues_short(x, not pictures, read, None if None in events else sum(events)))
            if whys and None not in whys:
                out[f"subtitleCues:{source}:{i}" if several else f"subtitleCues:{i}"] = f"its {'script' if scripts else 'subtitle'} of stream {i} {whys[0]}"
    return out


def compared(records, probes, package, frames=(), packages=(), lines=(), starts=()):
    """What a version's package has less of than its originals beyond what the essences say, {key: why}: the length
    (duration, which no deletion accepts, nor a picture that is a copy, copiedPicture, or of another stream, sources), where its sounds start
    (soundStart: sound_shifted) and how many pictures it has (pictures: pictures_lost), neither accepted either, the
    picture (picture_lost), each stream by itself (tracks_lost), the lines of its subtitles (cues_lost) and what the probe says of the file (file_unseen). records
    are the source records, probes the kept probe of each and frames what its first frame says (frames_told), a list for each, packages the
    package records of every version of the title, lines what the scans counted of each original's subtitles (lines_told) and starts when they
    say its picture and its sounds start (starts_told). What is not compared, on purpose, and so not named, is the
    README's list ("What the gate does not compare"). Nothing without a package: package holds then."""
    if not isinstance(package, dict):
        return {}
    out, why = {}, length_lost(records, probes, package)
    if why:
        out["duration"] = why
    why = copied_picture(package)
    if why:
        out["copiedPicture"] = why
    for key, why in (("sources", picture_of_another(probes, package)), ("soundStart", sound_shifted(probes[:len(records)], package, starts[0] if starts else None)),
                     ("pictures", pictures_lost(records, probes, package, packages))):
        if why:
            out[key] = why
    out.update(cues_lost([gate_dict(r).get("sourceId") for r in records], probes, package, lines))
    for n, (record, probe) in enumerate(zip(records, probes)):
        for k, reason in {**picture_lost(probe, package, frames[n] if n < len(frames) else ()), **file_unseen(probe), **tracks_lost(
                probe, package, gate_dict(record).get("sourceId"), len(records) > 1)}.items():
            out.setdefault(k, reason)
    return out


def version_gate(version, sources, package, standing, packages=(), probes=(), reads=()):
    """What deleting the originals of a version costs, {key: why; None where the key says it itself}: the whole gate, which
    every reader asks, and which computes both sides itself. version is the version's record (None: none that can be
    read), sources the source records of the version, one for
    each source it names (None of one that can't be read), probes the probe kept of each and reads the reads
    (captionsRead) of its deletions, a list for each, both in the order of sources; package is the version's own
    package record (None: none, or none that can be read), standing what package_standing says of it, and packages the
    package records of every version of the title.

    What the originals carry is made of their records' streams and their probes (source_essence), as the reads tell it
    (essence_as_read), and what the package carries of its renditions, subtitles and fonts (package_essence): what is
    stated is only held to that. The losses are deletion_gate's, and those of a closer look at the length, the picture and
    each stream (compared), HDR10+ (hdr10Plus, light_lost) and the chapters the version keeps (chapters, chapters_lost) and the file holds beyond those
    its probe lists (chapters, chapters_hidden).
    NEVER_ACCEPTED are the keys no person's answer lets an original go by: gate_holds' two, held too where the caption scan
    and the read-through read other bytes (bytes_differ);
    records, where a record is not its probe's, or a stated essence is not what its record says (source_against,
    package_against); package, where the package does not stand (package_standing); duration, where it is not known to
    be as long as the original (length_lost); copiedPicture, where its picture is no known encoder's (copied_picture);
    sources, where it is not known to be made of every original of the version (sources_unnamed), or its picture of their film
    (picture_of_another); soundStart, where a sound is not known to start where it did (sound_shifted); pictures, where its picture is not
    known to have every picture of theirs (pictures_lost).

    It reads no file. Whoever deletes asks deletion_problems (in the record logic) right before it: whether the original's
    file is still the one that was read, and every file of the package still there with the bytes it was hashed with."""
    sources, probes, given = list(sources), list(probes), list(reads)
    probes += [None] * (len(sources) - len(probes))
    # reads that are no list are one that can't be read, and keep the original
    reads = [of if isinstance(of, list) else [of] for of in given] or [[] for _ in sources]
    held, essences, chapters, frames, lines, starts = gate_holds(sources, packages, probes, [r for of in reads for r in of]), [], [], [], [], []
    if len(probes) != len(sources) or len(reads) != len(sources):
        held["records"] = "its probes, or the reads of its deletions, are not one for each of its originals"
    for s, probe, of in zip(sources, probes, reads):
        why = source_against(s, probe)
        if why:
            held.setdefault("records", why)
        s = gate_dict(s)
        plan = plan_of(probe, gate_dict(s.get("container")).get("durationMs"), s.get("file"))
        carries = source_essence(s.get("streams"), gate_dict(probe).get("chapters"), record_off_list(s), plan)
        if carries.get("closedCaptionsKnown") is True and gate_dict(s.get("essence")).get("closedCaptionsKnown") is not True:
            held.setdefault("records", "the essence its record states does not know its closed captions, where its streams do")
        essences.append(essence_as_read(carries, of, plan))
        scans = [x["scan"] for x in (caption_read_of(picture_of(s.get("streams"))), *map(gate_dict, of)) if "scan" in x]
        told = [x for x in scans if scan_tells_none(x, plan)]
        chapters.append(chapters_hidden(probe, told))
        frames.append(frames_told(told))
        lines.append(lines_told(told))
        starts.append(starts_told(told))
        why = bytes_differ(plan, scans, packages)
        if why:
            for key in CARRIED_KEYS:
                held.setdefault(key, why)
        why = light_lost(s, probe, plan, scans)
        if why:
            held.setdefault("hdr10Plus", why)
    for key, why in (("sources", sources_unnamed(version, sources, package)), ("chapters", "; ".join(filter(None, [chapters_lost(version, probes), *chapters])))):
        if why:
            held.setdefault(key, why)
    alone = essences[0] if len(essences) == 1 else None
    streams = gate_dict(sources[0]).get("streams") if len(sources) == 1 else None
    if standing:
        held.setdefault("package", standing)
    if isinstance(package, dict):
        why = package_against(package, alone, streams)
        if why:
            held.setdefault("records", why)
    for k, why in compared(sources, probes, package, frames, packages, lines, starts).items():
        held.setdefault(k, why)
    said = {"closedCaptions": "its closed captions are carried" if any(e.get("closedCaptions") is True for e in essences)
            else "its closed captions are not known", "interlaced": "it is marked as fields"}
    return {k: held.get(k) or said.get(k) for k in deletion_gate(essences, package_essence(package, alone, streams), held)}


def deletion_gate(sources, package, held):
    """What the essences of a version's sources have that its package's has not, sorted: a part of version_gate, which
    computes them, and never the whole answer. Nothing records it, so every reader computes it the same way, and an
    original-deleted event accepts no more than it - never one of NEVER_ACCEPTED, which keep the original.

    sources are the essences of the version's sources (as their deletions' reads tell them: essence_as_read),
    package its package's, and held what gate_holds says of their records, each of its keys lost: required,
    as a reader that has only the essences reads neither the lists, the probes, the packages' scans nor the
    reads. An original whose closed captions are carried, or not known (closedCaptions not false, or
    closedCaptionsKnown not true), is kept - closedCaptions - whatever its package carries; an original in fields
    (interlaced not false) is kept - interlaced - whatever was done to make its package progressive. No source
    at all keeps both. A flag counts only as true or false: of an original anything but false may be carried, and of a
    package anything but true is not. A count of either side that is no number, or languages that are no list, can't be
    told kept: lost. A fact left out is one not known, and is read so."""
    lost = set()
    sources, package = [gate_dict(s) for s in sources], gate_dict(package)
    if not sources:
        lost |= {"closedCaptions", "interlaced"}
    for key in LOSS_FLAGS:
        if any(s.get(key) is not False for s in sources) and package.get(key) is not True:
            lost.add(key)
    if any(s.get("closedCaptions") is not False or s.get("closedCaptionsKnown") is not True for s in sources):
        lost.add("closedCaptions")
    if any(s.get("interlaced") is not False for s in sources):
        lost.add("interlaced")
    for key in LOSS_COUNTS:
        had = [gate_number(s.get(key)) for s in sources]
        kept = gate_number(package.get(key))
        if had and (kept is None or None in had or kept < max(had)):
            lost.add(key)
    for key in LOSS_LANGUAGES:
        kept = gate_list(package.get(key))
        lost |= {f"{key}:{x}" for s in sources for x in gate_list(s.get(key)) if x not in kept}
        if any(not isinstance(s.get(key), list) for s in sources):
            lost.add(f"{key}:unreadable")
    lost |= set(held)
    return sorted(lost)
# ==== the deletion gate, shared: end ====


def windows_of(stream):
    """The caption windows a picture or a rendition keeps, or None, the schema having held each to its
    shape."""
    w = (stream or {}).get("captionWindows")
    return w if isinstance(w, list) else None


# From this moment on an original-deleted event that deletes an original the gate keeps is an error, before
# it a note of what was lost (ADR-0015).
RULE_FROM = datetime.datetime(2026, 11, 16, tzinfo=datetime.timezone.utc)
# From when on windows alone no longer say an original has no closed captions (record logic 12): a deletion dated then
# or later needs the scan of every packet; one dated from RULE_FROM on and before it that the windows allowed is a note.
# From the same moment on the whole gate holds a deletion (version_gate): the records it rests on hold each other, the
# version's package stands, and every loss it names is accepted by its name. And from it on a record written states the
# essence its own words make. An older deletion or record is a note of it.
SCAN_FROM = datetime.datetime(2026, 12, 23, tzinfo=datetime.timezone.utc)
# From when on a deletion is held to where the sounds start and to how many pictures and lines the package has (record
# logic 20: soundStart, pictures and subtitleCues:<index>). No package said them before it, so an older deletion is a
# note of it, and every record on disk stays valid.
COUNTS_FROM = datetime.datetime(2027, 1, 1, tzinfo=datetime.timezone.utc)
# The form of the scan the gate took until record logic 20. An original deleted by one before COUNTS_FROM went by the rule of its day.
FORM_BEFORE = 4


def by_counts(key):
    """Whether a key of the gate is one of those record logic 20 brought (COUNTS_FROM)."""
    return key in ("soundStart", "pictures") or key.startswith("subtitleCues:")


def moment(timestamp):
    """A timestamp as an aware datetime, or the earliest one of a text that is none."""
    try:
        t = datetime.datetime.fromisoformat(str(timestamp).replace("Z", "+00:00"))
    except ValueError:
        return datetime.datetime.min.replace(tzinfo=datetime.timezone.utc)
    return t if t.tzinfo else t.replace(tzinfo=datetime.timezone.utc)


def no_constant(name):
    """json's parse_constant: NaN, Infinity and -Infinity are no JSON numbers a record holds."""
    raise ValueError(f"{name} is no number a record holds")


def no_overflow(text):
    """json's parse_float: a number written past what a float holds (1e999) is Infinity, no number a record holds."""
    if abs(float(text)) == float("inf"):
        no_constant(text)
    return float(text)


def never_held(e, src):
    """Whether an original-deleted event e records an original the library never held - history, not a deletion:
    it names its source, whose record src keeps no fixity, and it accepted nothing and carries no read. A source
    without fixity whose original a version lists is refused (Checker.originals_kept), so no original the library
    held is one of these."""
    return bool(e.get("sourceId")) and isinstance(src, dict) and isinstance(src.get("file"), dict) \
        and "fixity" not in src["file"] and not e.get("accepted") and "captionsRead" not in e


def parse(f, **how):
    """The JSON document in the open file f, read as how says (json.load's arguments). One nested deeper than Python
    reads is no record: a ValueError, as any other that can't be read."""
    try:
        return json.load(f, **how)
    except RecursionError:
        raise ValueError("it is nested deeper than a record is") from None


def load_strict(p):
    """The JSON document at p, refusing a key given twice in an object, and NaN or Infinity (ValueError)."""
    twice = []

    def pairs(items):
        keys = [k for k, _ in items]
        twice.extend(k for k in dict.fromkeys(keys) if keys.count(k) > 1)
        return dict(items)

    with open(p, encoding="utf-8") as f:
        doc = parse(f, object_pairs_hook=pairs, parse_constant=no_constant, parse_float=no_overflow)
    if twice:
        raise ValueError(f"gives the key {', '.join(dict.fromkeys(twice))} twice: which one is meant can't be told")
    return doc


def readable(p):
    """The JSON object at p, or None where there is none or it can't be read - a key given twice, NaN or Infinity
    among them (load_strict; the checks of the record there say why)."""
    try:
        doc = load_strict(p)
    except (OSError, ValueError):
        return None
    return doc if isinstance(doc, dict) else None


def kept_probe(d, src):
    """The probe kept beside the source record src in the item folder d (sources/<sourceId>/ffprobe.json), or None
    where there is none, it can't be read, or it is not the one the record was written of (probe.sha256)."""
    sid = gate_dict(src).get("sourceId")
    if not d or not isinstance(sid, str) or not UUID.match(sid):
        return None
    path = os.path.join(d, "sources", sid, "ffprobe.json")
    probe = readable(path)
    return probe if probe is not None and sha_file(path) == gate_dict(src.get("probe")).get("sha256") else None


def plan_for(d, src):
    """The plan's span of a source record's picture (plan_of), of the probe kept beside it in the item folder d,
    its container's length and its file; None where either can't be read."""
    src = gate_dict(src)
    return plan_of(kept_probe(d, src), gate_dict(src.get("container")).get("durationMs"), src.get("file"))


def reads_by_source(events):
    """The reads (captionsRead) the original-deleted events of an item carry, by the source each names, every one
    of them, whichever version's event it is."""
    out = {}
    for e in events:
        if e["kind"] == "original-deleted" and e.get("sourceId") and "captionsRead" in e:
            out.setdefault(e["sourceId"], []).append(e["captionsRead"])
    return out


def title_records(d, records):
    """What the gate reads beside the source records records of a version of the item folder d (None of one that can't
    be read), as (packages, probes): the package record of every version of the title, finished or not, None of one
    there that can't be read; and the probe kept of each source (kept_probe), None where there is none to go by."""
    probes = [kept_probe(d, r) for r in records]
    base = os.path.join(d, "versions")
    names = listdir(base) if os.path.isdir(base) else []
    packages = [readable(os.path.join(base, n, "package.json")) for n in names
                if UUID.match(n) and os.path.isfile(os.path.join(base, n, "package.json"))]
    return packages, probes


def title_gate(d, version, records, package, standing, reads=()):
    """version_gate() of the version record version (None: none) of the item folder d, its source records records, its package (None: none) and what
    is said of it (standing_of), of what lies beside them (title_records) and of the reads their deletion events carry,
    a list for each record."""
    packages, probes = title_records(d, records)
    return version_gate(version, records, package, standing, packages, probes, reads)


def form_forgiven(d, version, records, package, standing, reads):
    """title_gate() with every scan of FORM_BEFORE that found no captions taken for one of the plan's form that says nothing of the starts and
    the lines, or None where the records and the reads have no such scan: what of the gate isn't for the older form alone. For the date
    rule of a deletion already made (Checker.gate_rule) and what it accepted; no original goes by it."""
    found = []

    def taken(x, key):
        """The picture's record, or the read, x with its scan (key) as one of the plan's form."""
        if not isinstance(x, dict) or not scan_outdated(x.get(key)) or x[key]["form"] != FORM_BEFORE:
            return x
        found.append(x)
        return {**x, key: {"subtitles": [], "starts": [], **x[key], "form": CAPTION_SCAN["form"]}}
    records = [{**r, "streams": [taken(st, "captionScan") for st in r["streams"]]} if isinstance(r, dict) and isinstance(r.get("streams"), list) else r for r in records]
    reads = [[taken(x, "scan") for x in of] for of in reads]
    return title_gate(d, version, records, package, standing, reads) if found else None


def standing_of(vp, package):
    """package_standing() of the package record package of the version folder vp, by the files beside it."""
    try:
        with open(os.path.join(vp, ".complete"), encoding="utf-8") as f:
            marker = f.read()
    except (OSError, ValueError):
        marker = None
    named = [os.path.join(vp, n) for n in ("package.json", SUMS)]
    return package_standing(package, marker, *(sha_file(p) if os.path.isfile(p) else None for p in named))


def known_by_windows(streams, off, plan):
    """Whether a source's essence knew it has no closed captions by the rule before record logic 12: its windows
    alone told none (of an HEVC picture, with captionSignature false). What a record written by it says stays
    valid; the gate does not take it (captions_known)."""
    picture = picture_of(streams) or {}
    return (windows_tell_none(caption_read_of(picture), plan) and not off
            and (picture.get("codec") not in SCANNED_CODECS or picture.get("captionSignature") is False))


def kept_by_windows(d, records, reads):
    """What the gate kept the originals of the source records records of the item folder d for (of CARRIED_KEYS) by
    the rule before SCAN_FROM, when windows that told none were enough, of an HEVC picture with captionSignature
    false beside them: of the same records and of the reads their deletions carry (reads, one list a record). A
    record or a read that carries a scan is one of the rule of today, by which the caller found its original kept; and
    what holds an original since then alone (held_since) is not of that rule.
    For the date rule of a deletion made before then alone (Checker.gate_rule); no original goes by it."""
    essences, bare = [], []
    for r, of in zip(records, reads):
        if not isinstance(r, dict) or not isinstance(r.get("essence"), dict):
            return set(CARRIED_KEYS)
        streams, plan = r.get("streams"), plan_for(d, r)
        picture = picture_of(streams) or {}
        if "captionScan" in picture or any(isinstance(x, dict) and "scan" in x for x in of):
            return set(CARRIED_KEYS)
        signed = picture.get("codec") not in SCANNED_CODECS or picture.get("captionSignature") is False
        known = signed and (bool(of) and all(windows_tell_none(x, plan) for x in of)
                            or r["essence"].get("closedCaptionsKnown") is True
                            and known_by_windows(streams, record_off_list(r), plan))
        # what the windows told is known here, so the gate asks only what else keeps the original
        essence = {k: v for k, v in essence_as_read(r["essence"], of, plan).items() if k != "closedCaptionsKnown"}
        essences.append(dict(essence, closedCaptions=essence.get("closedCaptions") is not False, closedCaptionsKnown=known))
        bare.append(dict(r, essence=essence))
    packages, probes = title_records(d, records)
    since = held_since(bare, packages, probes)
    held = {k: why for k, why in gate_holds(bare, packages, probes, [x for of in reads for x in of]).items()
            if since.get(k) != why}
    return set(deletion_gate(essences, {}, held)) & set(CARRIED_KEYS)


def listdir(d):
    """Directory entries without the files operating systems and NAS software drop into shared folders."""
    return sorted(n for n in os.listdir(d) if not OS_ARTEFACTS.match(n))


def attached_only(vp):
    """Whether the subs/ of the version folder vp holds subtitles attached to the version and nothing
    else, each a file directly in it named as one is (ATTACHED_SUBTITLE): a version taken in before
    anything packaged it keeps the ones attached to it since there, which are no package."""
    subs = os.path.join(vp, "subs")
    names = listdir(subs) if os.path.isdir(subs) and not os.path.islink(subs) else []
    return bool(names) and all(os.path.isfile(os.path.join(subs, n)) and not os.path.islink(os.path.join(subs, n))
                               and ATTACHED_SUBTITLE.match(f"subs/{n}") for n in names)


def sha_file(p):
    h = hashlib.sha256()
    with open(p, "rb") as f:
        for chunk in iter(lambda: f.read(1 << 20), b""):
            h.update(chunk)
    return "sha256:" + h.hexdigest()


def qh1(p):
    """sha256(first 64 KiB || last 64 KiB || uint64be(size)): cheap proof a large file is the one recorded."""
    size = os.path.getsize(p)
    h = hashlib.sha256()
    with open(p, "rb") as f:
        h.update(f.read(65536))
        if size > 65536:
            f.seek(max(size - 65536, 0))
            h.update(f.read(65536))
    h.update(size.to_bytes(8, "big"))
    return "sha256:" + h.hexdigest()


def stamp_of(timestamp):
    """The <YYYYMMDDTHHMMSSZ> an event file name carries, from the event's own 'at'."""
    t = datetime.datetime.fromisoformat(timestamp.replace("Z", "+00:00"))
    return t.astimezone(datetime.timezone.utc).strftime("%Y%m%dT%H%M%SZ")


def sniff_image(p):
    """(content type, width, height) from the file header; None where unknown."""
    with open(p, "rb") as f:
        b = f.read(1 << 24)
    if b[:8] == b"\x89PNG\r\n\x1a\n" and len(b) >= 24:
        return "image/png", int.from_bytes(b[16:20], "big"), int.from_bytes(b[20:24], "big")
    if b[:4] == b"RIFF" and b[8:12] == b"WEBP":
        chunk = b[12:16]
        if chunk == b"VP8X" and len(b) >= 30:
            return "image/webp", 1 + int.from_bytes(b[24:27], "little"), 1 + int.from_bytes(b[27:30], "little")
        if chunk == b"VP8 " and len(b) >= 30:
            return "image/webp", int.from_bytes(b[26:28], "little") & 0x3FFF, int.from_bytes(b[28:30], "little") & 0x3FFF
        if chunk == b"VP8L" and len(b) >= 25:
            v = int.from_bytes(b[21:25], "little")
            return "image/webp", (v & 0x3FFF) + 1, ((v >> 14) & 0x3FFF) + 1
        return "image/webp", None, None
    if b[:2] == b"\xff\xd8":
        i = 2
        while i + 9 < len(b):
            if b[i] != 0xFF:
                i += 1
                continue
            m = b[i + 1]
            if m in (0xC0, 0xC1, 0xC2, 0xC3, 0xC5, 0xC6, 0xC7, 0xC9, 0xCA, 0xCB, 0xCD, 0xCE, 0xCF):
                return "image/jpeg", int.from_bytes(b[i + 7:i + 9], "big"), int.from_bytes(b[i + 5:i + 7], "big")
            if m in (0xD8, 0x01) or 0xD0 <= m <= 0xD7:
                i += 2
                continue
            i += 2 + int.from_bytes(b[i + 2:i + 4], "big")
        return "image/jpeg", None, None
    return None, None, None


def read_checksums(path):
    entries = {}
    for line in open(path, encoding="utf-8"):
        line = line.rstrip("\n")
        if not line:
            continue
        digest, _, rel = line.partition("  ")
        entries[rel] = digest
    return entries


def read_sums(path):
    """A sha256sum file as ({name: hex digest}, [lines that are not '<64 hex>  <name>'])."""
    entries, bad = {}, []
    with open(path, encoding="utf-8", errors="replace") as f:
        for line in f:
            line = line.rstrip("\n")
            m = SUM_LINE.match(line)
            if m:
                entries[m.group(2)] = m.group(1)
            elif line:
                bad.append(line)
    return entries, bad


def package_files(vp, folders=PACKAGE_DIRS):
    """Every file of the package in a version folder, relative to it: the rendition, subtitle,
    trickplay and trailer folders. The records, the chain above them and the original beside them are
    not part of the package."""
    out = []
    for d in folders:
        for root, dirs, files in os.walk(os.path.join(vp, d)):
            dirs[:] = sorted(x for x in dirs if not OS_ARTEFACTS.match(x))
            out += [os.path.relpath(os.path.join(root, f), vp) for f in sorted(files) if not OS_ARTEFACTS.match(f)]
    return sorted(out)


def extra_files(xp, originals):
    """Every file an extra's checksums must list, relative to its folder: extra.json, the originals
    that are there and every file of its package. Only the chain above them is left out."""
    named = [n for n in ["extra.json", *originals] if os.path.isfile(os.path.join(xp, n))]
    return sorted(named + package_files(xp, EXTRA_DIRS))


def walk_keys(o):
    if isinstance(o, dict):
        for k, v in o.items():
            yield k
            yield from walk_keys(v)
    elif isinstance(o, list):
        for v in o:
            yield from walk_keys(v)


def walk_strings(o, key=None):
    if isinstance(o, dict):
        for k, v in o.items():
            yield from walk_strings(v, k)
    elif isinstance(o, list):
        for v in o:
            yield from walk_strings(v, key)
    elif isinstance(o, str):
        yield key, o


# ---------------------------------------------------------------- schemas
def load_schemas(where):
    fc = FormatChecker()
    if "date-time" not in fc.checkers:
        raise SystemExit('date-time values cannot be checked in this environment: pip install "jsonschema[format-nongpl]>=4.23"')
    docs = {}
    for n in NAMES:
        if where.startswith("http"):
            with urllib.request.urlopen(f"{where.rstrip('/')}/{n}.schema.json", timeout=30) as r:
                docs[n] = json.load(r)
        else:
            docs[n] = json.load(open(os.path.join(where, f"{n}.schema.json")))
    registry = Registry().with_resources((BASE + f"{n}.schema.json", Resource.from_contents(d)) for n, d in docs.items())
    # JSON Schema counts 7.0 as an integer; the readers of the playback fields do not.
    types = Draft202012Validator.TYPE_CHECKER.redefine(
        "integer", lambda checker, x: isinstance(x, int) and not isinstance(x, bool) and INT64[0] <= x <= INT64[1])
    Strict = validators.extend(Draft202012Validator, type_checker=types)
    for n, d in docs.items():
        Draft202012Validator.check_schema(d)
        if d["$id"] != BASE + f"{n}.schema.json":
            raise SystemExit(f"{n}.schema.json: $id {d['$id']} is not {BASE}{n}.schema.json")
    return {n: Strict(docs[n], registry=registry, format_checker=fc) for n in DOCUMENTS}


def describe(e):
    """A short, specific reason: the deepest relevant error, never a dump of the whole document."""
    if e.context:
        ctx = list(e.context)
        if e.instance is not None:
            # an object that fails a "value or null" choice: the null branch's complaint is noise
            ctx = [c for c in ctx if not (c.validator == "type" and c.validator_value == "null")] or ctx
        deepest = max(len(c.absolute_path) for c in ctx)
        return describe(best_match([c for c in ctx if len(c.absolute_path) == deepest]))
    where = e.json_path
    if e.validator == "not" and isinstance(e.instance, dict):
        forbidden = [r for sub in (e.validator_value.get("anyOf") or [e.validator_value]) for r in (sub.get("required") or [])]
        present = [f for f in forbidden if f in e.instance]
        return f"{where}: must not have {', '.join(present) or 'this combination'} here"
    msg = e.message
    r = repr(e.instance)
    if len(r) > 80 and r in msg:
        msg = msg.replace(r, "<value>")
    return f"{where}: {msg[:240]}"


# ---------------------------------------------------------------- checker
class Checker:
    def __init__(self, validators, check_media, check_checksums=False, shared_originals=False, no_pending=False):
        self.v = validators
        self.check_media = check_media or check_checksums
        self.check_checksums = check_checksums
        # a migration that keeps the old library beside this one: a version's original is the old
        # path's file too, a hard link; and, once it says its checksums are filled, none is pending
        self.shared_originals = shared_originals
        self.no_pending = no_pending
        self.pending, self.shared = 0, 0
        self.errors = []
        self.notes = []
        self.root_dir = None
        self.only_shards = None  # --shard: the shards to look at; None, every one
        self.counts = {"movie": 0, "series": 0, "episode": 0, "people": 0, "versions": 0, "packages": 0,
                       "sources": 0, "images": 0, "events": 0, "extras": 0, "attached": 0}

    def err(self, where, msg):
        self.errors.append(f"{where}: {msg}")

    def note(self, where, msg):
        """Something worth knowing that is not wrong: the tree is still a valid record."""
        self.notes.append(f"{where}: {msg}")

    def load(self, p):
        twice = []

        def pairs(items):
            keys = [k for k, _ in items]
            twice.extend(sorted({k for k in keys if keys.count(k) > 1}))
            return dict(items)

        try:
            with open(p, encoding="utf-8") as f:
                doc = parse(f, object_pairs_hook=pairs, parse_constant=no_constant, parse_float=no_overflow)
        except FileNotFoundError:
            self.err(p, "missing")
            return None
        except OSError as e:
            self.err(p, f"can't be read: {e}")
            return None
        except ValueError as e:
            self.err(p, f"not JSON: {e}")
            return None
        if twice:
            self.err(p, f"gives the key {', '.join(dict.fromkeys(twice))} twice: which one is meant can't be told")
        return doc

    def document(self, kind, p, required=True):
        """Load one record and check it against its schema. Returns (document, whether it is valid);
        a document that fails its schema is still returned, so the checks that only need a name or an
        id can still run and report what is really wrong."""
        if not required and not os.path.isfile(p):
            return None, True
        doc = self.load(p)
        if doc is None:
            return None, False
        if not isinstance(doc, dict):
            self.err(p, "not a JSON object")
            return None, False
        return doc, self.schema_ok(kind, doc, p)

    def covered(self, folder, names, what):
        """folder/checksums.sha256 lists exactly names — no more, no fewer — and each digest is that of
        the file now there: the proof a write-once file is still the bytes that were written with it."""
        sums = os.path.join(folder, SUMS)
        if not os.path.isfile(sums):
            self.err(sums, f"missing: {what} is covered by a checksums file written with it "
                           f"({UPGRADE})")
            return
        entries, bad = read_sums(sums)
        for line in bad[:3]:
            self.err(sums, f"not a sha256sum line: {line[:80]!r}")
        for name in sorted(set(names) - set(entries)):
            self.err(sums, f"does not list {name}")
        for name in sorted(set(entries) - set(names)):
            self.err(sums, f"lists {name}, which is not {what}")
        for name in sorted(set(names) & set(entries)):
            f = os.path.join(folder, name)
            if os.path.isfile(f) and sha_file(f).split(":", 1)[1] != entries[name]:
                self.err(f, f"does not match the checksum {SUMS} recorded for it: changed after it was written")

    def schema_ok(self, kind, doc, where):
        errs = list(self.v[kind].iter_errors(doc))
        for e in sorted(errs, key=lambda e: list(map(str, e.absolute_path))):
            self.err(where, describe(e))
        for k, s in walk_strings(doc):
            if (k in ID_KEYS and ("\n" in s or "\r" in s)) or (k not in FREE_TEXT and s != s.rstrip("\r\n")):
                self.err(where, f"{k} contains a line break: {s!r}")
                errs.append(k)
        for k in walk_keys(doc):
            if k != k.strip():
                self.err(where, f"key {k!r} has surrounding whitespace")
                errs.append(k)
        return not errs

    # ------------------------------------------------------------ one item folder
    def item(self, d, expect_type, series=None):
        try:
            self._item(d, expect_type, series)
        except Exception as e:  # a malformed record must not stop the run
            self.err(d, f"cannot check: {type(e).__name__}: {e}")

    def _item(self, d, expect_type, series):
        ip = os.path.join(d, "item.json")
        item, valid = self.document("item", ip)
        if item is None:
            return
        folder = os.path.basename(d.rstrip("/"))
        if item.get("itemId") != folder:
            self.err(ip, f"itemId {item.get('itemId')} does not match folder {folder}")
        if item.get("type") != expect_type:
            self.err(ip, f"type {item.get('type')} where {expect_type} was expected")
        self.counts[expect_type] += 1
        self.covered(d, {"item.json"}, "item.json")

        allowed = SERIES_ENTRIES if expect_type == "series" else ITEM_ENTRIES
        for name in listdir(d):
            if name == "extras" and expect_type == "episode":
                self.err(os.path.join(d, name), "an episode has no extras: bonus material belongs to its series, "
                                                "in the series' own extras/ folder, where it may name its season")
            elif name not in allowed:
                self.err(os.path.join(d, name), f"unexpected entry in a {expect_type} folder"
                                                f"{'; media belongs in versions/<versionId>/' if expect_type != 'series' else ''}")
        events = self.events(d)
        removed = {e["versionId"] for e in events if e["kind"] == "version-removed" and e.get("versionId")}
        retired = {e["extraId"] for e in events if e["kind"] == "extra-removed" and e.get("extraId")}
        sources, versions, packages = {}, {}, {}
        if expect_type != "series":
            sources = self.sources(d)
            versions, packages = self.versions(d, sources, events, removed)
            self.originals_kept(d, sources, versions, events, removed)
            self.held_deletions(d, sources, events, versions)
        extras =self.extras(d, retired) if expect_type != "episode" else {}
        meta = self.metadata(d, item, versions, removed, extras, retired)
        if not valid:
            return  # the rules that span files assume the documented shape
        self.extra_seasons(d, expect_type, extras, meta)
        if expect_type == "episode":
            for e in events:
                if e["kind"] == "extra-removed":
                    self.err(e["where"], "an episode has no extras, so none can be removed from it")

        # the ids it was created with, and the ones the database holds now
        for where, ids in ((ip, item.get("externalIds") or {}),
                           (os.path.join(d, "metadata.json"), (meta or {}).get("externalIds") or {})):
            if expect_type == "movie" and set(ids) & {"tmdbTv", "tmdbSeason", "tmdbEpisode"}:
                self.err(where, "a movie carries series or episode reference ids")
            if expect_type == "series" and set(ids) & {"tmdbMovie", "tmdbSeason", "tmdbEpisode", "tmdbCollection"}:
                self.err(where, "a series carries movie, season or episode reference ids")
            if expect_type == "episode" and set(ids) & {"tmdbMovie", "tmdbCollection"}:
                self.err(where, "an episode carries movie reference ids")
        if expect_type == "episode":
            self.episode(ip, item, meta, series)
            if series is not None:
                # what the rules of a file that covers several episodes read of each episode, once they
                # have all been read: they span episode folders
                series["members"][item["itemId"]] = {
                    "dir": d, "item": item, "meta": meta, "sources": sources, "versions": versions,
                    "removed": removed,
                    "dropped": {e["sourceId"] for e in events if e["kind"] == "source-removed" and e.get("sourceId")}}
        elif expect_type == "movie":
            for sid, src in sorted(sources.items()):
                if src.get("covers"):
                    self.err(os.path.join(d, "sources", sid, "source.json"),
                             "covers names episodes, and a movie's file holds none: only an episode's file covers episodes")

        self.event_subjects(events, sources, versions, packages, removed, extras, retired)
        if expect_type == "series":
            self.series(d, item, meta)
        if self.check_media:
            self.hard_links(d)

    # ------------------------------------------------------------ metadata.json + metadata/
    def metadata(self, d, item, versions=(), removed=(), extras=(), retired=()):
        where = os.path.join(d, "metadata.json")
        meta, valid = self.document("metadata", where)
        if meta is None:
            return None
        if meta.get("itemId") != item.get("itemId"):
            self.err(where, "itemId differs from item.json")
        if meta.get("type") != item.get("type"):
            self.err(where, "type differs from item.json")
        if not valid:
            return None
        md = os.path.join(d, "metadata")
        seasons = {s["number"] for s in (meta.get("series") or {}).get("seasons") or []}
        numbers = [s["number"] for s in (meta.get("series") or {}).get("seasons") or []]
        if len(numbers) != len(set(numbers)):
            self.err(where, "series.seasons lists a season number twice")
        listed = self.images(md, meta["images"], "metadata.json")
        self.primaries(where, meta["images"], series=item.get("type") == "series")
        for img in meta["images"]:
            f = os.path.join(md, img["file"])
            if item.get("type") != "series" and img.get("season") is not None:
                self.err(f, "season-specific image on a non-series item")
            if img.get("season") is not None and img["season"] not in seasons:
                self.err(f, f"names season {img['season']}, which metadata.json does not describe")
        if os.path.isdir(md):
            for name in listdir(md):
                if name not in listed:
                    self.unlisted(os.path.join(md, name), "metadata.json")
        self.projected_decisions(where, meta, versions, removed, extras, retired)
        self.credits(where, meta)
        return meta

    def images(self, folder, entries, owner):
        """The images a projection lists, each against the file it names in folder: there, named by
        the hash of its own content, of the recorded size, type and dimensions. An entry is an image
        as one kind, so bytes that are several kinds — a backdrop that is the poster — are an entry
        of each, sharing the one file; a kind lists a file once (in a series once for the series
        itself and once for each season). Returns the names listed."""
        listed, kinds, digests = set(), set(), {}
        for img in entries:
            name = img["file"]
            f = os.path.join(folder, name)
            as_kind = (name, img["kind"], img.get("season"))
            if as_kind in kinds:
                self.err(f, f"listed twice in {owner} as a {img['kind']}"
                            + (f" of season {img['season']}" if img.get("season") is not None else ""))
            kinds.add(as_kind)
            listed.add(name)
            if not os.path.isfile(f):
                self.err(f, f"listed in {owner} but does not exist")
                continue
            self.counts["images"] += 1
            if name not in digests:  # a file several kinds share is hashed once
                digests[name] = sha_file(f)
            digest = digests[name]
            if digest != img["sha256"]:
                self.err(f, f"sha256 does not match {owner}")
            if name.rsplit(".", 1)[0] != digest.split(":", 1)[1]:
                self.err(f, "file name is not the hash of its own content")
            if os.path.getsize(f) != img["sizeBytes"]:
                self.err(f, f"size {os.path.getsize(f)} != recorded {img['sizeBytes']}")
            ctype, w, h = sniff_image(f)
            if ctype != img["contentType"]:
                self.err(f, f"content is {ctype or 'not a known image'} but recorded as {img['contentType']}")
            if EXT_TYPE.get(name.rsplit(".", 1)[-1]) != img["contentType"]:
                self.err(f, f"extension does not match {img['contentType']}")
            for label, actual, recorded in (("width", w, img.get("width")), ("height", h, img.get("height"))):
                if recorded is not None and actual is None:
                    self.err(f, f"{label} is recorded as {recorded} but cannot be read from the file")
                elif recorded is not None and actual != recorded:
                    self.err(f, f"{label} is {actual} but recorded as {recorded}")
        return listed

    def primaries(self, where, entries, series=False):
        """At most one image of a kind is primary in a projection: the one a reader shows. In a series'
        metadata.json that is one per kind and season, since a season's poster stands for the season,
        not the series. A schema cannot count, so the rule is here."""
        marked = {}
        for img in entries:
            if img.get("primary") is True:
                marked.setdefault((img["kind"], img.get("season")), []).append(img["file"])
        for (kind, season), files in sorted(marked.items(), key=lambda x: (x[0][0], x[0][1] is not None, x[0][1] or 0)):
            if len(files) > 1:
                scope = "" if not series else " for the series itself" if season is None else f" for season {season}"
                self.err(where, f"{len(files)} {kind} images{scope} are primary ({', '.join(f[:12] + '…' for f in files)}): "
                                f"at most one image of a kind may be"
                                + (", for the series itself and for each season" if series else ""))

    def unlisted(self, f, owner):
        """A file beside a projection that the projection does not list. An image named by the hash of
        its own bytes is one an earlier projection listed and a later one dropped: garbage the sweep
        collects, not a broken record, so it is a note. Anything else is an error."""
        m = IMAGE_NAME.match(os.path.basename(f))
        if m and os.path.isfile(f) and sha_file(f).split(":", 1)[1] == m.group(1):
            self.note(f, f"an image {owner} no longer lists; {SWEEP}")
        elif m and os.path.isfile(f):
            self.err(f, f"not listed in {owner}, and not named by the hash of its own content")
        else:
            self.err(f, f"not listed in {owner}" + ("" if owner == "metadata.json" else
                                                     f": not person.json and not an image {owner} lists"))

    def credits(self, where, meta):
        """A credit keys a person the database holds. Without a record in people/ the tree cannot
        restore that person's texts and images, which is worth saying — but the person may simply
        not have been projected yet, so it is a note."""
        for c in meta.get("credits") or []:
            pid = c["personId"]
            if not os.path.isfile(os.path.join(self.root_dir or "", "people", pid[:2], pid, "person.json")):
                self.note(where, f"credit {c['name']!r} ({c['role']}) names person {pid}, who has no "
                                 f"people/{pid[:2]}/{pid}/person.json yet")

    def projected_decisions(self, where, meta, versions, removed, extras=(), retired=()):
        """metadata.library holds what the database decided about this item's storage, so every
        version and every extra it names has to be one that is really there. The versions a covered
        episode names are its holder's, in another episode's folder, and covering() checks them once
        every episode of the series has been read."""
        lib = meta.get("library") or {}
        primary = lib.get("primaryVersionId")
        if primary and primary not in versions and not lib.get("coveredBy"):
            self.err(where, f"library.primaryVersionId {primary} names "
                            + ("a version that was removed" if primary in removed else "no version folder"))
        for vid in sorted(lib.get("versionLabels") or {}) if not lib.get("coveredBy") else []:
            if vid not in versions:
                self.err(where, f"library.versionLabels names {vid}, which is "
                                + ("a removed version" if vid in removed else "no version folder"))
        for xid in sorted(lib.get("extras") or {}):
            if xid not in extras:
                self.err(where, f"library.extras names {xid}, which is "
                                + ("a removed extra" if xid in retired else "no extras/<extraId>/ folder of this item"))

    # ------------------------------------------------------------ events/
    def events(self, d):
        """events/<YYYYMMDDTHHMMSSZ>-<eventId8>-<kind>/, each holding event.json and the checksums
        written with it."""
        base = os.path.join(d, "events")
        out = []
        if not os.path.isdir(base):
            return out
        for name in listdir(base):
            p = os.path.join(base, name)
            m = EVENT_FOLDER.match(name)
            if not m or not os.path.isdir(p):
                self.err(p, f"an event record in the layout before 2026-10-02 (b): each event is a folder "
                            f"events/<YYYYMMDDTHHMMSSZ>-<eventId8>-<kind>/ holding event.json ({UPGRADE})"
                         if OLD_EVENT_FILE.match(name) and os.path.isfile(p) else
                         "not an events/<YYYYMMDDTHHMMSSZ>-<8 hex of the eventId>-<kind>/ folder")
                continue
            ep = os.path.join(p, "event.json")
            for entry in listdir(p):
                if entry not in ("event.json", SUMS):
                    self.err(os.path.join(p, entry), "not event.json or the checksums written with it")
            ev, valid = self.document("event", ep)
            if ev is None or not valid:
                continue
            self.counts["events"] += 1
            self.covered(p, {"event.json"}, "event.json")
            if m.group(3) != ev["kind"]:
                self.err(ep, f"folder name says {m.group(3)} but the record's kind is {ev['kind']}")
            if m.group(1) != stamp_of(ev["at"]):
                self.err(ep, f"folder name says {m.group(1)} but the record happened at {stamp_of(ev['at'])}")
            if not ev["eventId"].startswith(m.group(2)):
                self.err(ep, f"folder name says {m.group(2)}, which does not start the eventId {ev['eventId']}")
            out.append({"where": ep, **ev})
        return out

    # ------------------------------------------------------------ sources/
    def sources(self, d):
        """sources/<sourceId>/, each holding source.json, the probe and sidecars it names, and the
        checksums written with all of them."""
        base = os.path.join(d, "sources")
        records = {}
        if not os.path.isdir(base):
            return records
        for name in listdir(base):
            p = os.path.join(base, name)
            if not os.path.isdir(p):
                self.err(p, f"a source record in the layout before 2026-10-02 (b): each source is a folder "
                            f"sources/<sourceId>/ holding source.json ({UPGRADE})"
                         if name.endswith(".json") and UUID.match(name[:-5]) else "not a sources/<sourceId>/ folder")
                continue
            if not UUID.match(name):
                self.err(p, "a source folder is named by its sourceId")
                continue
            sp = os.path.join(p, "source.json")
            if not os.path.isfile(sp):
                self.err(p, "a source folder without its source.json record")
                continue
            src, valid = self.document("source", sp)
            if src is None or not valid:
                continue
            self.counts["sources"] += 1
            if src["sourceId"] != name:
                self.err(sp, f"sourceId {src['sourceId']} does not match the folder name")
                continue
            records[name] = src
            self.source_files(d, sp, src)
            self.neutral_source(d, sp, src)
            self.attachments(sp, src)
            self.captions(sp, src, d)
            probe = kept_probe(d, src)
            if probe is not None:
                self.states(sp, src.get("takenAt"), source_against(src, probe))
            named = {"source.json"} | {os.path.basename(x["file"]) for x in src.get("sidecars") or []} | \
                ({os.path.basename(src["probe"]["file"])} if src["probe"].get("file") else set())
            for entry in listdir(p):
                if entry not in named and entry != SUMS:
                    self.err(os.path.join(p, entry), "not the record, the probe, a sidecar or the checksums of this source")
            self.covered(p, named, "source.json, its probe or one of its sidecars")
        return records

    def states(self, where, at, why):
        """A record written at at that contradicts itself, or its probe (why, None: it doesn't): an error from SCAN_FROM on,
        before it a note. The deletion gate keeps the original either way."""
        if why and moment(at) >= SCAN_FROM:
            self.err(where, f"{why}: the deletion gate computes both, and keeps the original where they differ")
        elif why:
            self.note(where, f"{why}: written before 2026-12-23, it stays valid, and the deletion gate keeps the original")

    def attachments(self, where, src):
        """An attachment is a font by its MIME type or its name, or by the signature its first bytes are,
        which its stream then says (signature) — and only a font says one. A record written before
        record logic 10 that calls a font by its MIME type or name something else is a note."""
        for x in src.get("streams") or []:
            if x.get("type") != "attachment":
                continue
            claims = font_named(x.get("mimetype"), x.get("filename"))
            if x.get("signature") and x.get("role") != "font":
                self.err(where, f"attachment stream {x['index']} says a font's signature, {x['signature']}, "
                                f"but its role is {x.get('role')}")
            elif x.get("role") == "font" and not claims and not x.get("signature"):
                self.err(where, f"attachment stream {x['index']} is a font by neither its MIME type nor its name, "
                                f"and says no signature its bytes are")
            elif claims and x.get("role") != "font":
                # a record written before record logic 10 read fewer MIME types and names as a font's, and
                # keeps what it said: its source counts no font there, so the deletion gate holds none
                self.note(where, f"attachment stream {x['index']} is a font by its MIME type or its name, but its "
                                 f"record calls it {x.get('role')}: the deletion gate counts no font there")

    def windows(self, where, what, windows):
        """A window that decoded no frame could not be read, and shows no captions (false, or a reader's
        null); one that decoded frames says whether they show them; each fraction once, none ending before
        it starts, and none counting more interlaced or repeating frames than it decoded."""
        for w in windows or []:
            if w["frames"] == 0 and w["captions"]:
                self.err(where, f"{what}'s caption window at {w['at']} decoded no frame and says it shows "
                                f"captions: a window that could not be read shows none")
            elif w["frames"] > 0 and w["captions"] is None:
                self.err(where, f"{what}'s caption window at {w['at']} decoded {w['frames']} frames and says "
                                f"nothing of captions: null is a failed window's, of no frame")
            if w["end"] < w["start"]:
                self.err(where, f"{what}'s caption window at {w['at']} ends before it starts")
            for k in ("interlacedFrames", "repeatFrames"):
                if w.get(k, 0) > w["frames"]:
                    self.err(where, f"{what}'s caption window at {w['at']} counts {w[k]} {k} of the {w['frames']} "
                                    f"frames it decoded")
        ats = [w["at"] for w in windows or []]
        if len(ats) != len(set(ats)):
            self.err(where, f"{what} keeps a caption window at one fraction twice")
        wholes = [w for w in windows or [] if w.get("whole")]
        if wholes and (len(windows) != 1 or wholes[0]["at"] != 0):
            self.err(where, f"{what} keeps a read of the whole picture beside other windows, or not at 0: a read is "
                            f"the plan's six windows, or the whole picture alone")
        for w in wholes:
            if w.get("packets") is None or w["packets"] < w["frames"]:
                self.err(where, f"{what}'s read of the whole picture counts {w.get('packets')} packets of the "
                                f"{w['frames']} frames it decoded")

    def captions(self, where, src, d=None):
        """A source's essence knows its closed captions exactly when the shared rule says so (captions_known): a
        stream that is closed captions of its own, its picture's caption signature, a window or a scan that shows
        them, or a read that tells none (read_tells_none: its windows and a scan of every packet, by the plan over
        the span its kept probe gives: plan_for) of a file on the closed lists. One that says it knows by its
        windows alone, as record logic 11 wrote it (known_by_windows), stays valid: a note, and not known to the
        gate. Its captionSignature says what its scan says, of the picture's own codec (the schema refuses a scan that
        was cut short and found none). It carries them when such a
        stream, the signature, a scan or a window says so, or the probe did; its picture is in fields where a window counted
        interlaced frames. Its kept probe is a probe, its offList what the closed lists say of it (off_list),
        and its picture's field order the one the probe gives."""
        streams = src.get("streams") or []
        picture = picture_of(streams) or {}
        essence = src.get("essence") or {}
        windows = windows_of(picture)
        self.windows(where, "the picture", windows)
        own = any(x.get("closedCaptions") for x in streams if x.get("type") in ("subtitle", "data"))
        scan = picture.get("captionScan")
        signed = picture.get("captionSignature") is True or scan_shows(scan)
        shows = windows_show(windows)
        known, off, plan = bool(essence.get("closedCaptionsKnown")), record_off_list(src), plan_for(d, src)
        if known and not captions_known(streams, off, plan) and known_by_windows(streams, off, plan):
            self.note(where, "the essence knows its picture has no closed captions by its caption windows alone, or by "
                             "windows that don't name the file they were read of or count their interlaced frames, as "
                             "records were written before record logic 12: captions between two windows are not "
                             "seen, so to the deletion gate they are not known, and its original is kept")
        elif known != captions_known(streams, off, plan):
            self.err(where, "the essence knows the closed captions exactly when a stream that is closed captions "
                            "of its own, the picture's caption signature or its caption read tell them: a window or "
                            "a scan shows them, or the read tells none by the plan - the six windows at their places, on "
                            "frames of their own, each of half its packets and 24 frames, or the whole picture, over the span its "
                            "probe gives, and a complete scan of every packet of it over that span -, of a file on the "
                            "closed lists")
        if scan is not None:
            says = True if scan["captions"] else False if scan["complete"] else None
            if picture.get("captionSignature") is not says:
                self.err(where, f"the picture's captionSignature is {picture.get('captionSignature')}, where the scan "
                                f"of its packets says {says}")
            if scan["codec"] != picture.get("codec"):
                self.err(where, f"the scan of the picture's packets read them as {scan['codec']}, where the picture is "
                                f"{picture.get('codec')}")
            if scan["complete"] and file_told(scan) != file_recorded(src.get("file")):
                self.err(where, f"the scan of the picture's packets read another file than the record's: "
                                f"{scan['sizeBytes']} bytes, {scan['qh1']}")
            whole = gate_dict(gate_dict(src.get("file")).get("fixity")).get("sha256")
            if scan["complete"] and whole is not None and "sha256" in scan and scan["sha256"] != whole:
                self.err(where, f"the scan of the picture's packets read other bytes than the record's file has: "
                                f"{scan['sha256']}, where its fixity says {whole}")
        why = windows_of_another(src)
        if why:
            self.err(where, f"{why}: {picture.get('captionSizeBytes')} bytes, {picture.get('captionQh1')}")
        if (shows or signed) and not picture.get("closedCaptions"):
            self.err(where, "a caption window or the caption signature of the picture shows closed captions its "
                            "stream does not say")
        if (own or picture.get("closedCaptions")) and essence and not essence.get("closedCaptions"):
            self.err(where, "a stream carries closed captions the essence does not say")
        pf = (src.get("probe") or {}).get("file")
        if d and isinstance(pf, str) and os.path.isfile(os.path.join(d, pf)):
            probe = readable(os.path.join(d, pf))
            why = probe_shape(probe)
            if why:
                self.err(where, f"{why} ({pf}): the deletion gate keeps its original, and the record says what it "
                                f"can't hold it to")
            elif "offList" in src:  # a record of record logic 11, which writes all of these from its probe
                if (src.get("container") or {}).get("format") != probe["format"].get("format_name"):
                    self.err(where, f"the container's format is {(src.get('container') or {}).get('format')!r}, where its "
                                    f"probe gives {probe['format'].get('format_name')!r}")
                if isinstance(src.get("offList"), list) and src["offList"] != off_list(probe):
                    self.err(where, f"offList says {src['offList']}, where the closed lists say {off_list(probe)} "
                                    f"of its probe")
                film = film_of(probe)
                if film is not None and (not picture or picture.get("index") != film.get("index")):
                    self.err(where, f"the record's picture is stream {picture.get('index') if picture else None}, where "
                                    f"its probe's film (by the closed lists' cover rule) is stream {film.get('index')}")
                elif film is not None and picture.get("codec") != film.get("codec_name"):
                    self.err(where, f"the picture's codec is {picture.get('codec')!r}, where its probe's film is "
                                    f"{film.get('codec_name')!r}")
                elif film is not None and picture.get("fieldOrder") != film.get("field_order"):
                    self.err(where, f"the picture's field order is {picture.get('fieldOrder')!r}, where its probe "
                                    f"gives {film.get('field_order')!r}")
        if windows is not None and windows_count_fields(windows) and essence and essence.get("interlaced") is not True:
            self.err(where, "a caption window of the picture counted interlaced frames, and the essence does not "
                            "say the picture is in fields (interlaced)")

    def deletion_read(self, where, read, at=None, plan=None):
        """The read an original-deleted event carries (captionsRead): its windows hold as a picture's, it shows
        no captions, it counted no interlaced frame, it was made no later than the deletion at (ADR-0015), and the
        span it reports is its record's - the plan's span of the record's kept probe (plan) - within the plan's
        tolerance at either end. One that does not tell the original's captions by the plan (read_tells_none:
        the six windows, or the whole picture read, of its record's file, and a scan of every packet; a read of five
        windows without the start, made before the plan, one that names no file and one of windows alone among them) is
        a note: it tells nothing, and the gate holds the deletion to what the records tell
        (Checker.version)."""
        windows = read.get("windows") or []
        self.windows(where, "the read", windows)
        span = read.get("span") if isinstance(read.get("span"), dict) else {}
        first, last = gate_number(span.get("start")), gate_number(span.get("end"))
        if first is not None and last is not None and plan is not None:
            tol = caption_tolerance(plan)
            if abs(first - plan["start"]) > tol or abs(last - plan["end"]) > tol:
                self.err(where, f"the read it carries reports the span {span['start']}-{span['end']} s, where its "
                                f"record's probe gives {plan['start']:.3f}-{plan['end']:.3f} s: not within one frame "
                                f"step and 0.5 s ({tol:.3f} s)")
        if not windows:
            self.err(where, "the read it carries has no window: a read that tells nothing allows no deletion")
        elif read_shows(read):
            self.err(where, "the read it carries shows closed captions: an original that has them is not retired "
                            "(ADR-0015)")
        elif not windows_tell_none(read, plan):
            self.note(where, "the read it carries does not tell the original's captions by the plan (the six windows, "
                             "or the whole picture read, over its record's span): a window failed, lies off its place, "
                             "shares its frames with another or decoded fewer than half its packets, the start is missing, "
                             "its span is not its record's, or its record's probe gives no span; it tells nothing")
        elif not windows_tell(read, plan):
            self.note(where, "the read it carries has windows that show no captions, and does not name its record's "
                             "file by size and qh1 (sizeBytes, qh1), so they may be another file's, or has a window that "
                             "does not count its interlaced frames (interlacedFrames): it tells nothing")
        elif not scan_tells_none(read.get("scan"), plan):
            self.note(where, "the read it carries has windows that show no captions, and no scan of every packet of the "
                             "picture that tells none (complete, of the plan's form, of its record's file by size and "
                             "qh1, of its codec and over its span): captions between two windows are not seen, so it "
                             "tells nothing")
        if windows_count_fields(windows):
            self.err(where, "the read it carries counted interlaced frames: an original in fields is not retired "
                            "(ADR-0015)")
        if at and read.get("at") and moment(read["at"]) > moment(at):
            self.err(where, f"the read it carries is dated {read['at']}, after the deletion it allowed ({at})")

    def source_files(self, d, where, src):
        pf, psha = src["probe"].get("file"), src["probe"].get("sha256")
        if pf:
            if pf != f"sources/{src['sourceId']}/ffprobe.json":
                self.err(where, f"probe file {pf} is not sources/{src['sourceId']}/ffprobe.json")
            f = os.path.join(d, pf)
            if not os.path.isfile(f):
                self.err(f, "probe file missing")
            elif sha_file(f) != psha:
                self.err(f, "probe sha256 does not match the source record")
        elif psha:
            self.err(where, "records a probe sha256 but no probe file")
        for sc in src.get("sidecars") or []:
            if not sc["file"].startswith(f"sources/{src['sourceId']}/"):
                self.err(where, f"sidecar {sc['file']} is not in sources/{src['sourceId']}/")
            f = os.path.join(d, sc["file"])
            if not os.path.isfile(f):
                self.err(f, "sidecar missing")
                continue
            if "sizeBytes" in sc and os.path.getsize(f) != sc["sizeBytes"]:
                self.err(f, "sidecar size does not match the source record")
            if "sha256" in sc and sha_file(f) != sc["sha256"]:
                self.err(f, "sidecar sha256 does not match the source record")

    def neutral_source(self, d, where, src):
        """A source record names no file as it arrived and says nothing of where it came from: its file is
        named as the library names an original, it has no origin, it keeps no container title tag, its
        sidecars are copies of subtitle files named as the library names them, without the names they
        came with, and its probe names the file as the record does and keeps no title tag either."""
        name = src["file"]["name"]
        if not ORIGINAL_NAME.match(name):
            self.err(where, f"file.name {name!r} is a name the original arrived under, not the one the library gives "
                            f"it (original.<ext>, original-<n>.<ext>): no record names a file as it arrived ({NEUTRAL})")
        if "origin" in src:
            self.err(where, f"origin names where the original came from, which no record says ({NEUTRAL})")
        tags = src["container"].get("tags") or {}
        if src["container"].get("title") is not None or any(str(k).lower() == "title" for k in tags):
            self.err(where, f"keeps the container's title tag, which routinely names where a file came from ({NEUTRAL})")
        for sc in src.get("sidecars") or []:
            copy = os.path.basename(sc["file"])
            if sc["kind"] != "subtitle" or not SUBTITLE_COPY.match(copy):
                self.err(where, f"sidecar {sc['file']} is not the copy of a subtitle file under the name the library "
                                f"gives it (subtitle-<n>.<lang>[.forced][.sdh].<ext>), and nothing else that came with "
                                f"the original is kept ({NEUTRAL})")
            if "originalName" in sc:
                self.err(where, f"sidecar {sc['file']} names the file it was copied from (originalName) ({NEUTRAL})")
        pf = src["probe"].get("file")
        f = os.path.join(d, pf) if pf else None
        if not f or not os.path.isfile(f):
            return  # source_files says so
        try:
            fmt = (load_strict(f) or {}).get("format")
        except (OSError, ValueError, AttributeError) as e:
            self.err(f, f"the probe cannot be read: {e}")
            return
        if not isinstance(fmt, dict):
            return
        if "filename" in fmt and fmt["filename"] != name:
            self.err(f, f"format.filename {str(fmt['filename'])[:80]!r} is not the name the library gives the original, "
                        f"{name}: a probe names the file as its record does ({NEUTRAL})")
        if any(str(k).lower() == "title" for k in fmt.get("tags") or {}):
            self.err(f, f"keeps the container's title tag (format.tags.title), which a probe the library keeps leaves "
                        f"out ({NEUTRAL})")

    # ------------------------------------------------------------ versions/
    def held_deletions(self, d, sources, events, versions):
        """Every original-deleted event is held to the gate of the source it names, whatever became of its version:
        one whose version this item no longer counts - a version-removed event removed it, or its folder is gone -
        gets the date rule (RULE_FROM) and its read the checks (deletion_read) one of a version that is there gets
        (Checker.version), its source's essence as every read of it in the item tells it. Its package gone, what it
        accepted beyond the gate's own keys can't be held to it. From RULE_FROM on an event names the source whose
        original it deletes, one event a source, so that no later removal changes what it is held to; an older one
        that names none, its version gone, can no longer be held to its gate: a note."""
        reads = reads_by_source(events)
        for e in events:
            if e["kind"] != "original-deleted":
                continue
            sid = e.get("sourceId")
            if not sid and moment(e["at"]) >= RULE_FROM:
                self.err(e["where"], "names no source: from 2026-11-16 on an original-deleted event names the source "
                                     "whose original it deletes (sourceId), one event a source")
            if e.get("versionId") in versions:
                continue
            if not sid:
                self.note(e["where"], f"names no source, and its version {e.get('versionId')} is gone: it can no "
                                      f"longer be held to its gate")
            self.accepted_never(e)
            if e.get("captionsRead"):
                self.deletion_read(e["where"], e["captionsRead"], e.get("at"), plan_for(d, sources.get(sid)) if sid else None)
            if not sid:
                continue
            src = sources.get(sid)
            of = reads.get(sid, [])
            # its package is gone with its version, so neither it nor what it failed to carry can be asked for; nor which
            # other originals the version had: the event names the one it deleted
            gate, forgiven = ({k: why for k, why in x.items() if k in NEVER_ACCEPTED} if x is not None else None for x in (
                f(d, {"sourceIds": [sid]}, [src], None, None, [of]) for f in (title_gate, form_forgiven)))
            self.gate_rule(e, gate, src, lambda: kept_by_windows(d, [src], [of]), forgiven)

    def accepted_never(self, e):
        """What an original-deleted event accepts that no deletion does (NEVER_ACCEPTED) is an error at any date."""
        never = sorted(set(e.get("accepted") or []) & set(NEVER_ACCEPTED))
        if never:
            self.err(e["where"], f"accepted names {', '.join(never)}, which no deletion accepts: an original that "
                                 f"has closed captions or whose captions are not known, one in fields, one whose "
                                 f"records contradict each other and one whose package does not stand, or does not show "
                                 f"its sounds in step and all its pictures, are kept (ADR-0015)")

    def gate_rule(self, e, gate, src=None, before=None, forgiven=None):
        """The date rule of an original-deleted event e by its gate (gate, version_gate's {key: why}). For closed captions
        and fields (CARRIED_KEYS, ADR-0015): from RULE_FROM on an error, before it a note of what was lost; and a note
        where it is dated before SCAN_FROM and the rule until then, by windows alone, let its original go (before, what
        kept_by_windows says). For every other key no deletion accepts, and for each loss the event does not accept by
        its name: from SCAN_FROM on an error, before it a note - those record logic 20 brought (by_counts) an error
        only from COUNTS_FROM on, a note until then. Before COUNTS_FROM a note too where the gate names a key for the older
        form of its scan alone (FORM_BEFORE): one that is not in forgiven (form_forgiven, None where no scan is of it); what
        forgiven names beside, by that scan, is held to the rules above. At any date a
        note where the event records an original the library never held (never_held, its source's record src)."""
        told = lambda keys: "; ".join(f"{k}: {gate[k]}" if gate[k] else k for k in keys)  # noqa: E731
        accepted, day = set(e.get("accepted") or []), moment(e["at"])
        if forgiven is not None and day < COUNTS_FROM and not never_held(e, src):
            by_form = sorted(set(gate) - set(forgiven) - accepted)
            if by_form:
                self.note(e["where"], f"deleted, before 2027-01-01, by a scan of form {FORM_BEFORE}, which the gate takes no more ({told(by_form)})")
            # and what that scan does say counts, as it did when the original went: of a scan it doesn't take the gate says nothing else
            gate = {k: why for k, why in {**gate, **{k: why for k, why in forgiven.items() if not by_counts(k)}}.items() if k not in by_form}
        keeps = sorted(set(gate) & set(CARRIED_KEYS))
        unknown = sorted(set(gate) & set(NEVER_ACCEPTED) - set(CARRIED_KEYS))
        unnamed = sorted(set(gate) - set(NEVER_ACCEPTED) - accepted)
        if never_held(e, src):
            if gate:
                self.note(e["where"], f"records an original the library never held - its source record keeps no fixity, "
                                      f"and it accepted nothing and carries no read -: history, not a deletion "
                                      f"({told(sorted(gate))})")
            return
        late = sorted(k for k in unknown + unnamed if by_counts(k)) if day < COUNTS_FROM else []
        unknown, unnamed = [k for k in unknown if k not in late], [k for k in unnamed if k not in late]
        if late:
            self.note(e["where"], f"deleted, before 2027-01-01, an original whose package doesn't show that it has its "
                                  f"sounds in step, all its pictures and all its lines ({told(late)})")
        if unknown and day >= SCAN_FROM:
            self.err(e["where"], f"deletes an original the gate keeps ({told(unknown)}): from 2026-12-23 on, no original "
                                 f"is retired whose records contradict each other, or without a package that stands for it")
        elif unknown:
            self.note(e["where"], f"deleted, before 2026-12-23, an original the gate keeps today ({told(unknown)})")
        if unnamed and day >= SCAN_FROM:
            self.err(e["where"], f"deletes an original whose loss nobody accepted ({told(unnamed)}): from 2026-12-23 on, "
                                 f"accepted names every loss the gate does")
        elif unnamed:
            self.note(e["where"], f"deleted, before 2026-12-23, an original of which more is lost than it accepted "
                                  f"({told(unnamed)})")
        if not keeps:
            return
        why = told(keeps)
        if RULE_FROM <= day < SCAN_FROM and before is not None and not before():
            self.note(e["where"], f"deleted, before 2026-12-23, an original whose windows alone told no closed captions: "
                                  f"the gate keeps it today ({why}), as captions between two windows are not seen")
        elif day >= RULE_FROM:
            self.err(e["where"], f"deletes an original the gate keeps ({why}): from 2026-11-16 on, no original "
                                 f"that has closed captions, whose captions are not known, that is in fields or "
                                 f"not proven to have none is retired (ADR-0015)")
        else:
            self.note(e["where"], f"deleted, before 2026-11-16, an original the gate keeps today ({why}): what "
                                  f"it carried of them is lost with it")

    def originals_kept(self, d, sources, versions, events, removed):
        """Every source a version of the item is made of has its original listed by a version folder - one a
        version-removed event removed too, while its folder is there - or an original-deleted event that
        names it says it was deleted. An original gone without one - its folder removed by hand, or a package
        a tree of v1 kept alone - is gone outside the record: a note, as the rebuild counts it deleted."""
        folders = dict(versions)
        for vid in removed:
            try:
                with open(os.path.join(d, "versions", vid, "version.json"), encoding="utf-8") as f:
                    folders[vid] = parse(f)
            except (OSError, ValueError):
                continue
        name_of = lambda s: (sources.get(s) or {}).get("file", {}).get("name")  # noqa: E731
        listed = {s for v in folders.values() if isinstance(v, dict) for s in v.get("sourceIds") or []
                  if s in sources and name_of(s) in (v.get("originalFiles") or [])}
        # an original a version lists, kept or deleted since, is one the library held: its record carries its
        # fixity, so a record without one is an original the library never held (never_held)
        for s in sorted(listed):
            if isinstance(sources[s].get("file"), dict) and "fixity" not in sources[s]["file"]:
                self.err(os.path.join(d, "sources", s, "source.json"),
                         f"keeps no fixity, though a version lists its original ({name_of(s)}): the record of an "
                         f"original the library holds or held carries the file's fixity")
        deleted = {e["sourceId"] for e in events if e["kind"] == "original-deleted" and e.get("sourceId")}
        for vid, v in sorted(versions.items()):
            for s in v["sourceIds"]:
                if s in sources and s not in listed and s not in deleted:
                    self.note(os.path.join(d, "versions", vid, "version.json"),
                              f"is made of source {s}, whose original no version folder lists and no "
                              f"original-deleted event says was deleted: it is gone outside the record, and the "
                              f"rebuild counts it as deleted, its loss as the gate says")

    def versions(self, d, sources, events, removed):
        base = os.path.join(d, "versions")
        versions, packages = {}, {}
        if os.path.isdir(base):
            for name in listdir(base):
                p = os.path.join(base, name)
                if not os.path.isdir(p):
                    self.err(p, "every version is a folder under versions/")
                    continue
                if not UUID.match(name):
                    self.err(p, "a version folder is named by its versionId")
                    continue
                if name in removed:
                    continue  # a version-removed event says to ignore this folder, so nothing in it counts
                got = self.version(d, p, name, sources, events)
                if got:
                    versions[name] = got[0]
                    if got[1]:
                        packages[got[1]["packageId"]] = got[1]
        return versions, packages

    def version(self, d, vp, vid, sources, events):
        where = os.path.join(vp, "version.json")
        v, valid = self.document("version", where)
        if v is None or not valid:
            return None
        self.counts["versions"] += 1
        if v["versionId"] != vid:
            self.err(where, f"versionId {v['versionId']} does not match folder {vid}")
        for name in listdir(vp):
            if name not in VERSION_ENTRIES and name not in v["originalFiles"]:
                self.err(os.path.join(vp, name), "not a record, the package or an original this version names")
        for sid in v["sourceIds"]:
            if sid not in sources:
                self.err(where, f"names source {sid}, which has no record under sources/")
        named = {sources[s]["file"]["name"] for s in v["sourceIds"] if s in sources}
        for name in v["originalFiles"]:
            if named and name not in named:
                self.err(where, f"originalFiles names {name}, which is not the file name of any source this version names")
            if not ORIGINAL_NAME.match(name):
                self.err(where, f"originalFiles names {name!r}, which is not a name the library gives an original "
                                f"(original.<ext>, original-<n>.<ext>) ({NEUTRAL})")
        for kind in ("chapters", "segments"):
            marks = v.get(kind) or []
            if any(m["endMs"] < m["startMs"] for m in marks):
                self.err(where, f"a {kind[:-1]} ends before it starts")
        chapters = v.get("chapters") or []
        if any(chapters[i]["startMs"] > chapters[i + 1]["startMs"] for i in range(len(chapters) - 1)):
            self.err(where, "chapters are not in timeline order")
        if bool(chapters) != (v.get("chaptersFrom") is not None):
            self.err(where, "chaptersFrom must be set exactly when there are chapters")
        if any((sources[s]["essence"].get("chapters") for s in v["sourceIds"] if s in sources)) and not chapters:
            self.err(where, "the original carries chapter marks but the version keeps none")

        marker = os.path.isfile(os.path.join(vp, ".complete"))
        pkg, pkg_valid = self.document("package", os.path.join(vp, "package.json"), required=False)
        pkg = pkg if pkg_valid else None
        has_package = os.path.isfile(os.path.join(vp, "package.json"))
        if has_package != marker:
            self.err(vp, "package.json exists exactly when .complete does, and here only "
                         + ("package.json" if has_package else ".complete") + " is present")
        elif not marker and any(os.path.exists(os.path.join(vp, n)) for n in PACKAGE_DIRS + (SUMS,)
                                if not (n == "subs" and attached_only(vp))):
            # a version taken in keeps the subtitles attached to it since in its subs/, which is no package
            self.note(vp, f"a package that never finished: no .complete beside it; {SWEEP}")
        if pkg is not None:
            self.counts["packages"] += 1
            made_from = [sources[s] for s in v["sourceIds"] if s in sources]
            self.package(vp, v, pkg, streams=made_from[0].get("streams") or None if len(made_from) == 1 else None)
            self.from_sidecars(vp, v, pkg, sources)
            if marker:
                self.chain(vp)
        deletions = [x for x in events if x["kind"] == "original-deleted" and x.get("versionId") == vid]
        # every read of a source in the item, whichever version's event carries it; one of an event that names no
        # source is its version's one source's
        reads_of = reads_by_source(events)
        own = [e["captionsRead"] for e in deletions if "captionsRead" in e and not e.get("sourceId")]

        def reads_for(sid):
            return reads_of.get(sid, []) + (own if len(v["sourceIds"]) == 1 else [])

        # the gate of the version, whichever of its originals an event deletes: what its package carries is made of all
        # of them. An event accepts no more than it names; one from before SCAN_FROM no more than the essences stated
        # then did either
        gate, stated, recs, theirs = {}, set(), [sources.get(s) for s in v["sourceIds"]], [reads_for(s) for s in v["sourceIds"]]
        forgiven = None
        if deletions:
            gate = title_gate(d, v, recs, pkg, standing_of(vp, pkg), theirs)
            forgiven = form_forgiven(d, v, recs, pkg, standing_of(vp, pkg), theirs)
            stated = set(deletion_gate([gate_dict(gate_dict(r).get("essence")) for r in recs], (pkg or {}).get("essence"), {}))
        gone, whole = set(), False
        for e in deletions:
            if not v["originalFiles"] and not e.get("sourceId"):
                self.err(e["where"], f"version {vid} keeps no original in its folder, so an original-deleted event for "
                                     f"it records one deleted outside the record, and names its source (sourceId)")
            self.accepted_never(e)
            if e.get("captionsRead"):
                # one that names no source is held to no record's span: none it could be held to once its version
                # is gone
                self.deletion_read(e["where"], e["captionsRead"], e.get("at"),
                                   plan_for(d, sources.get(e["sourceId"])) if e.get("sourceId") else None)
            self.gate_rule(e, gate, sources.get(e.get("sourceId")), lambda: kept_by_windows(d, recs, theirs), forgiven)
            over = sorted(set(e.get("accepted") or []) - set(gate) - set(NEVER_ACCEPTED)
                          - (stated if moment(e["at"]) < SCAN_FROM else set())
                          - {k for k in forgiven or () if moment(e["at"]) < COUNTS_FROM and not by_counts(k)})
            if over:
                self.err(e["where"], f"accepted names {', '.join(over)}, which the records do not say the "
                                     f"package failed to carry; a person may accept less than the gate, never more")
            if e.get("sourceId"):
                if e["sourceId"] not in v["sourceIds"]:
                    self.err(e["where"], f"names source {e['sourceId']}, which version {vid} was not made from")
                gone.add(e["sourceId"])
            else:
                whole = True
        if self.check_media:
            self.media(vp, v, pkg, sources, gone, whole)
        return v, pkg

    def package(self, vp, v, pkg, what="version", streams=None):
        """A package and the record it was made for, v: a version's or an extra's. streams are the streams
        of the one record it was made from, as that record keeps them — None where that can't be told."""
        where = os.path.join(vp, "package.json")
        if pkg["fidelity"]["lossless"] != (not pkg["fidelity"]["losses"]):
            self.err(where, "fidelity.lossless must be true exactly when losses is empty")
        if (pkg["role"] == "canonical") != (not v["originalFiles"]):
            self.err(where, f"role must be 'canonical' exactly when the {what} keeps no original "
                            f"({what}.json originalFiles is empty)"
                            + ("; a deletion afterwards is an event, not a rewrite" if what == "version" else ""))
        audio = pkg["renditions"]["audio"]
        surround = pkg["renditions"].get("audioSurround") or []
        video = pkg["renditions"]["video"]
        subs = pkg.get("subtitles") or []
        for kind, items in (("video", video), ("audio", audio + surround), ("subtitle", subs)):
            ids = [x["id"] for x in items]
            if len(ids) != len(set(ids)):
                self.err(where, f"{kind} rendition ids are not unique")
        for x in video:
            if x.get("hdr10Metadata") and x.get("videoRange") != "PQ":
                self.err(where, f"video rendition {x['id']} says its init segment carries HDR10 static metadata, "
                                f"which only a rendition in PQ carries")
        if audio and sum(1 for a in audio if a.get("default")) != 1:
            self.err(where, f"exactly one audio rendition must be default, found {sum(1 for a in audio if a.get('default'))}")
        if sum(1 for a in surround if a.get("default")) > 1:
            self.err(where, "more than one 5.1 companion is default")
        if sum(1 for s in subs if s.get("default") and not s.get("forced")) > 1:
            self.err(where, "more than one non-forced subtitle is default")
        for kind, x in [("audio", a) for a in audio + surround] + [("subtitle", s) for s in subs]:
            if x.get("purposeFrom") == "assumed" and x.get("purpose") not in ("dialogue", "main"):
                self.err(where, f"{kind} {x['id']} purpose {x.get('purpose')} cannot be assumed; only dialogue or main can")
            if (x.get("purposeFrom") is None) != (x.get("purpose") in (None, "unknown")):
                self.err(where, f"{kind} {x['id']} needs purposeFrom exactly when its purpose is known")
        for x in subs:
            if x.get("forced") and x.get("purpose") not in (None, "forced", "signs-songs", "unknown"):
                self.err(where, f"subtitle {x['id']} is flagged forced but its purpose is {x['purpose']}")
            if x.get("default") and (x.get("forced") or x.get("purpose") in ("forced", "signs-songs")):
                self.err(where, f"subtitle {x['id']} is a forced track flagged default: a reader would open with it instead of no subtitles")
        # a styled original and a font file are files of the package: in its subs/, each one its checksums list
        cs = pkg["checksums"]
        sums = os.path.join(vp, cs["file"])
        own = set(read_checksums(sums)) if not cs.get("pending") and os.path.isfile(sums) else None
        for named, path in [(f"the styled original of subtitle {x['id']}", x["styled"]["path"]) for x in subs
                            if x.get("styled")] + [("a font file", f["path"]) for f in pkg.get("fonts") or []]:
            if not path.startswith("subs/") or path in {x["path"] for x in subs}:
                self.err(where, f"{named} is {path}: a package keeps it in its subs/, a file of its own")
            elif own is not None and path not in own:
                self.err(where, f"{named} is {path}, which is no file of the package: {cs['file']} lists none of "
                                f"that name")
        # the essence has them when the package carries them for every stream of its source that has them,
        # by the stream each was made from (libv2_records.package_essence); of a source whose streams can't
        # be told, when it carries any
        essence = pkg.get("essence") or {}
        styled = {x.get("sourceStreamIndex") for x in subs if x.get("styled")}
        fonts = {f.get("sourceStreamIndex") for f in pkg.get("fonts") or []}
        for flag, taken, has, said in (
                ("styledSubtitles", styled, lambda x: x.get("type") == "subtitle" and x.get("styled"),
                 "styled subtitle stream(s) {} of the source keep no styled original in the package"),
                ("fonts", fonts, lambda x: x.get("type") == "attachment" and x.get("role") == "font",
                 "font attachment(s) {} of the source are no font file of the package")):
            if not essence.get(flag):
                continue
            left = [x.get("index") for x in streams or [] if has(x) and x.get("index") not in taken]
            if not taken:
                self.err(where, "the essence has styled subtitles, but no subtitle keeps its styled original"
                         if flag == "styledSubtitles" else "the essence has fonts, but the package lists no font file")
            elif left:
                self.err(where, f"the essence has {'styled subtitles' if flag == 'styledSubtitles' else 'fonts'}, "
                                f"but the " + said.format(", ".join(str(i) for i in left)))
        self.states(where, pkg.get("createdAt"), package_against(
            pkg, source_essence(streams, None) if streams else None, streams))
        # what the picture is as far as fields go: the essence has what the record's scan says was done
        if essence.get("scan") != (pkg.get("scan") if isinstance(pkg.get("scan"), dict) else {}).get("done"):
            self.err(where, f"the essence's scan is {essence.get('scan')}, but the package's scan says "
                            f"{(pkg.get('scan') or {}).get('done')} was done")
        if essence.get("closedCaptionsKnown"):
            self.err(where, "a package's essence never knows closed captions it did not read from its own frames: "
                            "closedCaptionsKnown is a source's")
        if bool(essence.get("closedCaptions")) != bool(video and video[0].get("closedCaptions")):
            self.err(where, "the essence has closed captions exactly when the top video rendition's stream carries them")
        for x in video:
            windows = windows_of(x)
            self.windows(where, f"video rendition {x['id']}", windows)
            if windows is not None and bool(x.get("closedCaptions")) != any(w["captions"] for w in windows):
                self.err(where, f"video rendition {x['id']} carries closed captions exactly when a caption window of "
                                f"it shows them")
        hls = pkg.get("hls")
        if hls:
            for a in audio + surround:
                if a.get("group") and a["group"] not in hls["audioGroups"]:
                    self.err(where, f"audio rendition {a['id']} is in group {a['group']}, which hls.audioGroups does not name")
            if hls.get("subtitleGroup") and not any(x.get("hls") for x in subs):
                self.err(where, f"hls.subtitleGroup names {hls['subtitleGroup']}, but no subtitle has an HLS rendition")
        if what == "extra":
            for x in subs:
                if x.get("fromSidecar"):
                    self.err(where, f"subtitle {x['id']} is made from {x['fromSidecar']}, but an extra has no source "
                                    f"record, so none of its subtitles is made from a source's sidecar")
        cs = pkg["checksums"]
        f = os.path.join(vp, cs["file"])
        if cs.get("pending"):
            # adopted before anything hashed its files: the chain closes when they are (fill-checksums)
            self.pending += 1
            if what != "version":
                self.err(where, f"an {what}'s checksums are never pending: only a version adopted by a migration")
            elif os.path.isfile(f):
                self.err(where, f"checksums file {cs['file']} is here while the record says its checksums are pending")
            elif self.no_pending:
                self.err(where, "checksums are pending: no file of this package was ever hashed "
                                "(library-v2-fill-checksums.py closes the chain)")
        elif not os.path.isfile(f):
            self.err(where, f"checksums file {cs['file']} missing")
        elif sha_file(f) != cs["sha256"]:
            self.err(where, f"checksums file {cs['file']} does not match its recorded sha256")
        elif len(read_checksums(f)) != cs["files"]:
            self.err(where, f"checksums file lists {len(read_checksums(f))} files, the record says {cs['files']}")

    def from_sidecars(self, vp, v, pkg, sources):
        """A subtitle made from a sidecar names the copy of it a source of this version keeps: one its
        source.json lists among its sidecars, in the source folder. The sidecar is the record of what
        the subtitle was made from, kept after the original and the file beside it are gone."""
        where = os.path.join(vp, "package.json")
        for x in pkg.get("subtitles") or []:
            f = x.get("fromSidecar")
            if not f:
                continue
            sid = f.split("/")[1] if f.startswith("sources/") and f.count("/") == 2 else None
            if sid not in v["sourceIds"]:
                self.err(where, f"subtitle {x['id']} is made from {f}, which is no sidecar of a source this version "
                                f"was made from (sources/<sourceId>/<name>)")
            elif sid in sources and f not in {sc["file"] for sc in sources[sid].get("sidecars") or []}:
                self.err(where, f"subtitle {x['id']} is made from {f}, which source {sid} does not list among its sidecars")

    def head(self, vp, what="version"):
        """.complete, the head of the chain: sha256:<hex> of the package.json beside it, and nothing else."""
        mark = os.path.join(vp, ".complete")
        with open(mark, "rb") as f:
            body = f.read().decode("utf-8", "replace").strip()
        if not COMPLETE.match(body):
            self.err(mark, f"holds {body[:40]!r}, not sha256:<hex> of package.json, the head of the chain "
                           f"that covers this {what}" + (f" ({UPGRADE})" if what == "version" else ""))
        elif body != sha_file(os.path.join(vp, "package.json")):
            self.err(mark, "does not name this package.json: package.json changed after the package completed")

    def chain_links(self, sums):
        """The sha256sum file sums as {name: digest}, with what is wrong with it said: a line that is
        not one, and a link of the chain listed below itself."""
        listed, bad = read_sums(sums)
        for line in bad[:3]:
            self.err(sums, f"not a sha256sum line: {line[:80]!r}")
        why = {".complete": "which is written after it and holds the hash of package.json",
               "package.json": "which holds the hash of this file", SUMS: "itself"}
        for name in CHAIN:
            if name in listed:
                self.err(sums, f"lists {name}, {why[name]}: a link of the chain cannot be listed below itself")
        return listed

    def chain(self, vp):
        """.complete -> package.json -> checksums.sha256 -> version.json and every package file. The
        records are checked always; the package files, which can be many and large, with
        --check-media and --check-checksums."""
        self.head(vp)
        sums = os.path.join(vp, SUMS)
        if not os.path.isfile(sums):
            return  # package() says so
        listed = self.chain_links(sums)
        vj = os.path.join(vp, "version.json")
        if "version.json" not in listed:
            self.err(sums, f"does not list version.json, the record its package was made for ({UPGRADE})")
        elif sha_file(vj).split(":", 1)[1] != listed["version.json"]:
            self.err(vj, f"does not match the checksum {SUMS} recorded for it: changed after the package completed")

    # ------------------------------------------------------------ the bytes
    def media(self, vp, v, pkg, sources, gone, whole):
        """gone: sources an original-deleted event named one by one; whole: an event that named none,
        so every original of the version is gone."""
        for name in v["originalFiles"]:
            f = os.path.join(vp, name)
            sid = next((s for s in v["sourceIds"] if s in sources and sources[s]["file"]["name"] == name), None)
            src = sources.get(sid)
            if whole or sid in gone:
                if os.path.isfile(f):
                    self.err(f, "an original-deleted event names this original, but it is still here")
            elif not os.path.isfile(f):
                self.err(f, "original file missing, and no original-deleted event says it was removed")
            elif src and os.path.getsize(f) != src["file"]["sizeBytes"]:
                self.err(f, f"original is {os.path.getsize(f)} bytes, its source record says {src['file']['sizeBytes']}")
            elif src and (src["file"].get("fixity") or {}).get("qh1") and qh1(f) != src["file"]["fixity"]["qh1"]:
                self.err(f, "original does not match its qh1 fixity")
        if pkg is None:
            if not any(os.path.isfile(os.path.join(vp, n)) for n in ("package.json", ".complete")):
                # taken in before anything packaged it: the subtitles attached to it since, in its subs/,
                # are counted and held to their names as beside a package
                self.attached_subtitles(vp, self.beside(vp, package_files(vp, ("subs",)), {})[1])
            return
        where = os.path.join(vp, "package.json")
        self.playable(vp, pkg)
        cs = pkg["checksums"]
        if cs.get("pending"):
            # nothing to hash against yet: the folder holds the files and the bytes the record counted
            files, attached = self.beside(vp, package_files(vp), {})
            on_disk = files + (["version.json"] if os.path.isfile(os.path.join(vp, "version.json")) else [])
            total = sum(os.path.getsize(os.path.join(vp, rel)) for rel in on_disk)
            if len(on_disk) != cs["files"]:
                self.err(where, f"the package holds {len(on_disk)} files, the record counted {cs['files']}")
            elif total != cs["bytes"]:
                self.err(where, f"the package's files total {total} bytes, the record counted {cs['bytes']}")
            self.attached_subtitles(vp, attached)
        elif os.path.isfile(os.path.join(vp, cs["file"])):
            listed = read_checksums(os.path.join(vp, cs["file"]))
            files, attached = self.beside(vp, package_files(vp), listed)
            self.attached_subtitles(vp, attached)
            on_disk = files + (["version.json"] if os.path.isfile(os.path.join(vp, "version.json")) else [])
            for rel in sorted(set(on_disk) - set(listed)):
                self.err(where, f"package file {rel} is not in {cs['file']}")
            for rel in sorted(set(listed) - set(on_disk) - set(CHAIN)):
                self.err(where, f"{cs['file']} lists {rel}, which is not a file of this package")
            present = [rel for rel in listed if rel in set(on_disk)]
            total = sum(os.path.getsize(os.path.join(vp, rel)) for rel in present)
            if len(present) == len(listed) and total != cs["bytes"]:
                self.err(where, f"the files {cs['file']} lists total {total} bytes, the record says {cs['bytes']}")
            if self.check_checksums:
                for rel in present:
                    if sha_file(os.path.join(vp, rel)).split(":", 1)[1] != listed[rel]:
                        self.err(where, f"{rel} does not match its checksum")

    def beside(self, vp, files, listed):
        """The files of the package in vp, files without the subtitles attached to the version — after its
        package completed, or before, while it was taken in — and those apart: each in subs/, named as one
        is, and not listed (listed: the checksums, {} while they are pending or there are none) — one the
        checksums list is a file of the chain."""
        attached = [rel for rel in files if rel not in listed and ATTACHED_SUBTITLE.match(rel.replace(os.sep, "/"))]
        return [rel for rel in files if rel not in attached], attached

    def attached_subtitles(self, vp, attached):
        """The subtitles attached to the version in vp: no file of its package, counted, and with
        --check-checksums each one's bytes held to the hash its name gives them — a problem of its own,
        since no checksum covers them."""
        self.counts["attached"] += len(attached)
        if not self.check_checksums:
            return
        for rel in attached:
            digest = sha_file(os.path.join(vp, rel))
            if digest.split(":", 1)[1] != ATTACHED_SUBTITLE.match(rel.replace(os.sep, "/")).group(1):
                self.err(os.path.join(vp, rel), f"an attached subtitle whose bytes hash to {digest}, not to the one its "
                                                f"name says: changed since it was attached, or named for other bytes")

    def playable(self, vp, pkg):
        """Every rendition folder — the 5.1 companions' too — subtitle, subtitle HLS rendition and styled
        original, font file, master playlist and trickplay sheet the package in vp names is there, and
        the trickplay cues cover its duration."""
        where = os.path.join(vp, "package.json")
        ren = pkg["renditions"]
        if not ren["video"]:
            self.err(where, "a package needs at least one video rendition")
        for r in ren["video"] + ren["audio"] + (ren.get("audioSurround") or []):
            if not os.path.isdir(os.path.join(vp, r["dir"])):
                self.err(where, f"rendition dir {r['dir']} missing")
        for sub in pkg.get("subtitles") or []:
            if not os.path.isfile(os.path.join(vp, sub["path"])):
                self.err(where, f"subtitle {sub['path']} missing")
            if sub.get("hls") and not os.path.isdir(os.path.join(vp, sub["hls"])):
                self.err(where, f"the HLS rendition {sub['hls']} of subtitle {sub['id']} is missing")
            if sub.get("styled") and not os.path.isfile(os.path.join(vp, sub["styled"]["path"])):
                self.err(where, f"the styled original {sub['styled']['path']} of subtitle {sub['id']} is missing")
        for font in pkg.get("fonts") or []:
            if not os.path.isfile(os.path.join(vp, font["path"])):
                self.err(where, f"font {font['path']} missing")
        if pkg.get("hls") and not os.path.isfile(os.path.join(vp, pkg["hls"]["master"])):
            self.err(where, f"master playlist {pkg['hls']['master']} missing")
        tp = pkg.get("trickplay")
        if tp:
            vtt = os.path.join(vp, tp["vttPath"])
            if not os.path.isfile(vtt):
                self.err(where, f"trickplay {tp['vttPath']} missing")
            else:
                self.trickplay(where, tp, vtt, pkg["durationMs"])

    def trickplay(self, where, tp, vtt, duration_ms):
        """Every sprite sheet the VTT names exists, and the cues cover the whole duration."""
        base = os.path.dirname(vtt)
        cues, sheets = 0, set()
        for line in open(vtt, encoding="utf-8", errors="replace"):
            line = line.strip()
            if VTT_CUE.match(line):
                cues += 1
            elif line and not line.startswith("WEBVTT") and "#xywh=" in line:
                sheets.add(line.split("#", 1)[0])
        for sheet in sorted(sheets):
            if not os.path.isfile(os.path.join(base, sheet)):
                self.err(where, f"trickplay sprite sheet {sheet} named by the VTT is missing")
        expected = duration_ms // (tp["intervalSec"] * 1000)
        if cues < expected:
            self.err(where, f"trickplay covers {cues} of {expected} thumbnails")

    def hard_links(self, d):
        """A library is portable only if its files are its own: a hard link ties a file to another path."""
        linked = []
        for root, dirs, files in os.walk(d):
            dirs[:] = sorted(x for x in dirs if not OS_ARTEFACTS.match(x) and not (root == d and x == "episodes"))
            for f in sorted(files):
                p = os.path.join(root, f)
                if not OS_ARTEFACTS.match(f) and not os.path.islink(p) and os.stat(p).st_nlink > 1:
                    rel = os.path.relpath(p, d)
                    if self.shared_originals and SHARED_ORIGINAL.match(rel.replace(os.sep, "/")):
                        self.shared += 1  # the old library's file too, until that library is gone
                        continue
                    linked.append(rel)
        if linked:
            self.err(d, f"{len(linked)} file(s) are hard links shared with another path, e.g. {linked[0]}; "
                        f"the library must hold independent files")

    # ------------------------------------------------------------ extras/
    def extras(self, d, retired=()):
        """extras/<extraId>/, each a write-once folder: extra.json, the originals it keeps and/or a
        package, and the checksums written with them. Returns {extraId: the record, or None when it
        does not hold to its schema} for every extra folder that holds an extra.json. The folder of an
        extra an extra-removed event retired is ignored, whatever it holds."""
        base = os.path.join(d, "extras")
        found = {}
        if not os.path.isdir(base):
            return found
        for name in listdir(base):
            p = os.path.join(base, name)
            if name in retired:
                self.note(p, f"the folder of an extra an extra-removed event removed: it is ignored, and {SWEEP}")
                continue
            if not os.path.isdir(p):
                self.err(p, "every extra is a folder under extras/: extras/<extraId>/ holding extra.json")
                continue
            if not UUID.match(name):
                self.err(p, "an extra folder is named by its extraId")
                continue
            xp = os.path.join(p, "extra.json")
            if not os.path.isfile(xp):
                self.err(p, "an extra folder without its extra.json record")
                continue
            x, valid = self.document("extra", xp)
            found[name] = x if valid else None
            if x is None or not valid:
                continue
            self.counts["extras"] += 1
            if x["extraId"] != name:
                self.err(xp, f"extraId {x['extraId']} does not match folder {name}")
            self.extra(p, x)
        return found

    def extra(self, xp, x):
        """What one extra folder holds, whether it finished, and the checksums that cover it. A
        packaged extra is finished by its .complete, one that keeps only its original by its checksums
        file, written last; anything else never finished, and is a note, as a package that never
        finished is."""
        for name in listdir(xp):
            if name not in EXTRA_ENTRIES and name not in x["originalFiles"]:
                self.err(os.path.join(xp, name), "not a record, the package or an original this extra names")
        if [o["name"] for o in x["originals"]] != x["originalFiles"]:
            self.err(os.path.join(xp, "extra.json"), "originals describes other files than originalFiles names: "
                                                     "each original has one entry, in the same order")
        for what, names in (("originalFiles", x["originalFiles"]), ("packagedFrom", [o["name"] for o in x.get("packagedFrom") or []])):
            for name in names:
                if not ORIGINAL_NAME.match(name):
                    self.err(os.path.join(xp, "extra.json"), f"{what} names {name!r}, which is not a name the library "
                                                             f"gives an original (original.<ext>, original-<n>.<ext>) "
                                                             f"({NEUTRAL})")
        tags = (x.get("container") or {}).get("tags") or {}
        if (x.get("container") or {}).get("title") is not None or any(str(k).lower() == "title" for k in tags):
            self.err(os.path.join(xp, "extra.json"), f"keeps the container's title tag, which routinely names where a "
                                                     f"file came from ({NEUTRAL})")
        marker = os.path.isfile(os.path.join(xp, ".complete"))
        has_package = os.path.isfile(os.path.join(xp, "package.json"))
        if x.get("packagedFrom") and x["originalFiles"]:
            self.err(os.path.join(xp, "extra.json"), "packagedFrom describes the originals of an extra that keeps none, "
                                                     "and this one keeps its originals: originals describes them")
        elif x.get("packagedFrom") and not marker and not any(os.path.exists(os.path.join(xp, n)) for n in EXTRA_DIRS):
            self.err(os.path.join(xp, "extra.json"), "packagedFrom says what the package was made from, but this extra "
                                                     "has no package")
        if has_package != marker:
            self.err(xp, "package.json exists exactly when .complete does, and here only "
                         + ("package.json" if has_package else ".complete") + " is present")
            return
        pkg = None
        if not marker:
            if any(os.path.exists(os.path.join(xp, n)) for n in EXTRA_DIRS):
                self.note(xp, f"an extra whose package never finished: no .complete beside it; {SWEEP}")
                return
            if not os.path.isfile(os.path.join(xp, SUMS)):
                self.note(xp, "an extra that never finished: no checksums.sha256 beside it, so neither the "
                              "database nor a rebuild uses it until the writer that took it in finishes it")
                return
            if not x["originalFiles"]:
                self.err(os.path.join(xp, "extra.json"), "an extra that holds neither an original nor a package")
        else:
            pkg, ok = self.document("package", os.path.join(xp, "package.json"))
            pkg = pkg if ok else None
            if pkg is not None:
                self.package(xp, x, pkg, what="extra", streams=x.get("streams") or None)
                if pkg.get("trailers"):
                    self.err(os.path.join(xp, "package.json"), "an extra's package lists no trailers: a trailer "
                                                               "that is a file of its own is an extra of kind trailer")
            self.head(xp, "extra")
        self.extra_covered(xp, x)
        if self.check_media:
            self.extra_originals(xp, x)
            if pkg is not None:
                self.playable(xp, pkg)
                self.extra_total(xp, pkg)

    def extra_covered(self, xp, x):
        """checksums.sha256 lists extra.json and every file beside it — the originals and every file of
        the package — and nothing else: never itself, package.json or .complete, the links above it.
        Listing is a walk of the folder; of the digests, extra.json's is checked always and the rest,
        which can be large, with --check-checksums."""
        sums = os.path.join(xp, SUMS)
        if not os.path.isfile(sums):
            return  # package() says so; an extra without a package and without checksums never finished
        listed = self.chain_links(sums)
        for name in x["originalFiles"]:
            if not os.path.isfile(os.path.join(xp, name)):
                self.err(os.path.join(xp, name), "an original extra.json names is not here: an extra keeps its "
                                                 "originals for as long as it exists")
        present = extra_files(xp, x["originalFiles"])
        for rel in sorted(set(present) - set(listed)):
            self.err(sums, f"does not list {rel}: an extra's checksums cover extra.json and every file beside it")
        for rel in sorted(set(listed) - set(present) - set(CHAIN) - set(x["originalFiles"])):
            self.err(sums, f"lists {rel}, which is not a file of this extra")
        xj = os.path.join(xp, "extra.json")
        if "extra.json" in listed and sha_file(xj).split(":", 1)[1] != listed["extra.json"]:
            self.err(xj, f"does not match the checksum {SUMS} recorded for it: changed after it was written")
        if self.check_checksums:
            for rel in sorted(set(present) & set(listed) - {"extra.json"}):
                if sha_file(os.path.join(xp, rel)).split(":", 1)[1] != listed[rel]:
                    self.err(os.path.join(xp, rel), "does not match its checksum")

    def extra_originals(self, xp, x):
        """Each original against the fixity extra.json records: its size and qh1, and with
        --check-checksums its sha256 when recorded — the checks a version's original gets from its
        source record."""
        for o in x["originals"]:
            f = os.path.join(xp, o["name"])
            if not os.path.isfile(f):
                continue  # extra_covered says so
            if os.path.getsize(f) != o["sizeBytes"]:
                self.err(f, f"original is {os.path.getsize(f)} bytes, extra.json says {o['sizeBytes']}")
            elif qh1(f) != o["fixity"]["qh1"]:
                self.err(f, "original does not match the qh1 fixity extra.json records")
            elif self.check_checksums and o["fixity"].get("sha256") and sha_file(f) != o["fixity"]["sha256"]:
                self.err(f, "original does not match the sha256 extra.json records")

    def extra_total(self, xp, pkg):
        """The files an extra's checksums list add up to the size its package record says."""
        cs = pkg["checksums"]
        sums = os.path.join(xp, cs["file"])
        if not os.path.isfile(sums):
            return
        listed = read_checksums(sums)
        present = [rel for rel in listed if os.path.isfile(os.path.join(xp, rel))]
        total = sum(os.path.getsize(os.path.join(xp, rel)) for rel in present)
        if len(present) == len(listed) and total != cs["bytes"]:
            self.err(os.path.join(xp, "package.json"),
                     f"the files {cs['file']} lists total {total} bytes, the record says {cs['bytes']}")

    def extra_seasons(self, d, expect_type, extras, meta):
        """A season is something only a series has, and an extra can only belong to one its projection
        knows."""
        seasons = {s["number"] for s in ((meta or {}).get("series") or {}).get("seasons") or []}
        for xid, x in sorted(extras.items()):
            if not x or "seasonNumber" not in x:
                continue
            where = os.path.join(d, "extras", xid, "extra.json")
            if expect_type != "series":
                self.err(where, f"names season {x['seasonNumber']}, but only a series' extra belongs to a season")
            elif meta is not None and x["seasonNumber"] not in seasons:
                self.err(where, f"season {x['seasonNumber']}, which the series' metadata.json does not list")

    # ------------------------------------------------------------ events against the records
    def event_subjects(self, events, sources, versions, packages, removed, extras=(), retired=()):
        # A version a version-removed event of this item removed is gone from the item, not from its
        # history: the events that named it — the deletion of its original, the supersession of its
        # package — stay valid once its folder is ignored or deleted. That folder is not read, so the
        # events say which package was its: the packageId an event of this item names beside it, as
        # its subject or as a successor. A removal among another item's events removes nothing here.
        pairs = [(e.get("versionId"), e.get("packageId")) for e in events] + \
                [((e.get("supersededBy") or {}).get("versionId"), (e.get("supersededBy") or {}).get("packageId"))
                 for e in events]
        was = {pid for vid, pid in pairs if vid in removed and pid}
        known_versions, known_packages = set(versions) | set(removed), set(packages) | was
        version_what = "version folder under versions/, nor one a version-removed event of this item removed"
        package_what = "package of any version, nor the package of one a version-removed event of this item removed"
        for e in events:
            subjects = [("sourceId", e.get("sourceId"), sources, "source record under sources/"),
                        ("packageId", e.get("packageId"), known_packages, package_what)]
            if e["kind"] != "version-removed":
                # the one event whose subject is allowed to be gone: that is what it records
                subjects.append(("versionId", e.get("versionId"), known_versions, version_what))
            if e["kind"] != "extra-removed":
                # and its counterpart for an extra
                subjects.append(("extraId", e.get("extraId"), extras, "extra folder under extras/"))
            by = e.get("supersededBy") or {}
            subjects += [("supersededBy.versionId", by.get("versionId"), known_versions, version_what),
                         ("supersededBy.packageId", by.get("packageId"), known_packages, package_what)]
            for field, value, known, what in subjects:
                if value and value not in known:
                    self.err(e["where"], f"{field} {value} names no {what}"
                                         + (", and a removed extra is not one" if value in retired else ""))
            if by.get("versionId") and by["versionId"] == e.get("versionId"):
                self.err(e["where"], "supersededBy names the version it supersedes; a re-package is a new folder")

    # ------------------------------------------------------------ series and episodes
    def series(self, d, item, meta):
        ed = os.path.join(d, "episodes")
        folders = set()
        if os.path.isdir(ed):
            for name in listdir(ed):
                if os.path.isdir(os.path.join(ed, name)):
                    folders.add(name)
                else:
                    self.err(os.path.join(ed, name), "unexpected file among the episode folders")
        context = {"itemId": item["itemId"], "tmdbTv": (item.get("externalIds") or {}).get("tmdbTv"),
                   "seasons": {s["number"] for s in ((meta or {}).get("series") or {}).get("seasons") or []},
                   "listed": {}, "places": {}, "where": os.path.join(d, "metadata.json"),
                   "folders": folders, "members": {}}
        for name in sorted(folders):
            self.item(os.path.join(ed, name), "episode", series=context)
        try:
            self.covering(context)
        except Exception as e:  # a malformed record must not stop the run
            self.err(ed, f"cannot check the episodes a file covers: {type(e).__name__}: {e}")

    def episode(self, where, item, meta, series):
        if series is None:
            self.err(where, "episode outside a series folder")
            return
        if item["seriesId"] != series["itemId"]:
            self.err(where, f"seriesId {item['seriesId']} is not the enclosing series {series['itemId']}")
        tv = (item.get("externalIds") or {}).get("tmdbTv")
        if tv and series["tmdbTv"] and tv != series["tmdbTv"]:
            self.err(where, f"externalIds.tmdbTv {tv} differs from the series' {series['tmdbTv']}")
        season, number = item["seasonNumber"], item["episodeNumber"]
        code = item.get("episodeCode")
        if code and (int(code[1:code.index("E")]), int(code[code.index("E") + 1:])) != (season, number):
            self.err(where, f"episodeCode {code} differs from seasonNumber {season} and episodeNumber {number}")
        if series["seasons"] and season not in series["seasons"]:
            self.err(where, f"season {season}, which the series' metadata.json does not list")
        other = series["listed"].get((season, number))
        if other:
            self.err(where, f"S{season:02d}E{number:02d} is already the numbering of episode {other}")
        series["listed"][(season, number)] = item["itemId"]
        self.numbering(os.path.join(os.path.dirname(where), "metadata.json"), item, meta, series)

    def numbering(self, where, item, meta, series):
        """The episode's place in each ordering. Nothing on the series repeats it, so the only things
        to check are that it does not contradict the numbers item.json was created with, and that no
        two episodes of the series claim one place in one ordering."""
        mine = ((meta or {}).get("library") or {}).get("numbering") or {}
        aired = mine.get("aired")
        if aired and (aired.get("season"), aired["episode"]) != (item["seasonNumber"], item["episodeNumber"]):
            self.err(where, f"library.numbering.aired is S{aired.get('season')}E{aired['episode']}, but item.json was "
                            f"created with S{item['seasonNumber']}E{item['episodeNumber']}")
        for name, place in sorted(mine.items()):
            at = (name, place.get("season"), place["episode"])
            other = series["places"].get(at)
            if other:
                self.err(where, f"library.numbering.{name} puts this episode where {other} already is")
            series["places"][at] = item["itemId"]

    def covering(self, series):
        """One file, several episodes. The file is its holder's — the first episode it covers, whose
        folder keeps its source and versions — and its source's covers lists the episodes it holds,
        the holder first; every other one keeps its own item and projection and nothing else, and its
        projection names the holder (library.coveredBy) and plays and labels the holder's versions. The
        rules span the episode folders of a series, so they run once all of them have been read.

        covers is written once and coveredBy projected, so the two can part: the database may no longer
        count an episode as covered, or a projection may not say so yet. Where a record and a projection
        merely part like that it is a note; where a projection contradicts the records, an error."""
        members, folders = series["members"], series["folders"]
        number = lambda m: (m["item"]["seasonNumber"], m["item"]["episodeNumber"])
        code = lambda m: f"S{m['item']['seasonNumber']:02d}E{m['item']['episodeNumber']:02d}"
        lib = lambda m: (m["meta"] or {}).get("library") or {}
        meta_of = lambda m: os.path.join(m["dir"], "metadata.json")
        covered_by = {iid: lib(m)["coveredBy"] for iid, m in sorted(members.items()) if lib(m).get("coveredBy")}

        # the source records: what a file of several episodes holds, its holder first, in episode order
        for iid, m in sorted(members.items()):
            for sid, src in sorted(m["sources"].items()):
                covers = src.get("covers") or []
                if not covers:
                    continue
                where = os.path.join(m["dir"], "sources", sid, "source.json")
                if covers[0] != iid:
                    self.err(where, f"covers begins with {covers[0]}: a file's holder — the episode whose folder keeps "
                                    f"its source, the first episode it covers — is listed first")
                twice = sorted({c for c in covers if covers.count(c) > 1})
                if twice:
                    self.err(where, f"covers lists {', '.join(twice)} more than once")
                places = [(number(members[c]), c) for c in dict.fromkeys(covers) if c in members]
                if any(a[0] >= b[0] for a, b in zip(places, places[1:])):
                    self.err(where, "covers lists the episodes the file holds out of episode order: "
                                    + ", ".join(f"{c} ({code(members[c])})" for _, c in places))
                for c in covers[1:] if sid not in m["dropped"] else []:
                    if c == iid:
                        continue
                    if c not in folders:
                        self.note(where, f"covers {c}, which has no episode folder in this series: an episode the "
                                         f"database removed since, or one it never recorded")
                    elif c in members and covered_by.get(c) != iid:
                        self.note(where, f"covers {c} ({code(members[c])}), whose projection does not name this "
                                         f"episode as the holder of its file (library.coveredBy): unlinked since the "
                                         f"source was recorded, or not linked yet")

        # the covered episodes: nothing of their own but their item and projection, and their holder's versions
        held = {}
        for iid, holder in sorted(covered_by.items()):
            m, where = members[iid], meta_of(members[iid])
            for sub in ("sources", "versions"):
                p = os.path.join(m["dir"], sub)
                if os.path.isdir(p) and listdir(p):
                    self.err(p, f"a covered episode keeps no {sub[:-1]} of its own: the file that covers it is its "
                                f"holder's, {holder}, whose folder keeps its source and versions")
            if holder == iid:
                self.err(where, "library.coveredBy names this episode itself: a covered episode names the holder "
                                "whose file covers it, another episode of its series")
                continue
            if holder not in members:
                if holder not in folders:  # one that is there but cannot be read says so itself
                    self.err(where, f"library.coveredBy names {holder}, which is no episode of this series")
                continue
            h = members[holder]
            if covered_by.get(holder):
                self.err(where, f"library.coveredBy names {holder}, which is covered by {covered_by[holder]} itself: a "
                                f"file has one holder, the first episode it covers, and every other episode it "
                                f"covers names that one")
                continue
            if number(m)[0] != number(h)[0] or number(m) <= number(h):
                self.err(where, f"this episode is {code(m)} and its holder {holder} {code(h)}: a file's holder is the "
                                f"first episode it covers, and the others follow it in its season")
            else:
                held.setdefault(holder, []).append(iid)
            counted = {sid: s for sid, s in h["sources"].items() if sid not in h["dropped"]}
            holding = {sid for sid, s in counted.items() if iid in (s.get("covers") or [])[1:]}
            if counted and not holding:
                self.err(where, f"library.coveredBy names {holder}, but no source of {holder} covers this episode: "
                                f"the source of a file that holds several episodes lists every one of them "
                                f"(source.json covers)")
            elif not counted:
                self.note(where, f"covered by {holder}, whose file has no source recorded yet")
            primary = lib(m).get("primaryVersionId")
            if primary and primary in h["removed"]:
                self.err(where, f"library.primaryVersionId {primary} names a version of its holder {holder} that was "
                                f"removed")
            elif primary and primary not in h["versions"]:
                self.err(where, f"library.primaryVersionId {primary} names no version folder of its holder {holder}: a "
                                f"covered episode plays a version of the episode whose file covers it")
            elif primary and not set(h["versions"][primary]["sourceIds"]) & holding:
                self.err(where, f"library.primaryVersionId {primary} names a version of {holder} made from no source "
                                f"that covers this episode")
            for vid in sorted(lib(m).get("versionLabels") or {}):
                if vid not in h["versions"]:
                    self.err(where, f"library.versionLabels names {vid}, which is "
                                    + (f"a removed version of its holder {holder}" if vid in h["removed"]
                                       else f"no version folder of its holder {holder}"))
            for name, place in sorted((lib(m).get("numbering") or {}).items()):
                if place.get("episodeEnd") is not None:
                    self.err(where, f"library.numbering.{name}.episodeEnd is {place['episodeEnd']}, and this episode is "
                                    f"covered by {holder}: only the holder, whose file it is, numbers the last episode "
                                    f"the file covers")

        # the holders: where the last episode a file covers sits, in each ordering the holder has a place in
        for iid, m in sorted(members.items()):
            if iid in covered_by:
                continue
            last = members[max(held[iid], key=lambda c: number(members[c]))] if held.get(iid) else None
            for name, place in sorted((lib(m).get("numbering") or {}).items()):
                end = place.get("episodeEnd")
                if last is None:
                    if end is not None:
                        self.note(meta_of(m), f"library.numbering.{name}.episodeEnd is {end}, and no episode names this "
                                              f"one as the holder of its file (library.coveredBy)")
                    continue
                theirs = ((lib(last).get("numbering") or {}).get(name) or {}).get("episode") if name != "aired" \
                    else last["item"]["episodeNumber"]
                if theirs is not None and end != theirs:
                    self.err(meta_of(m), f"library.numbering.{name}.episodeEnd is {'null' if end is None else end}, but "
                                         f"the last episode its file covers, {last['item']['itemId']} ({code(last)}), is "
                                         f"episode {theirs} there: the holder's place ends where that one sits")

    # ------------------------------------------------------------ people/
    def person(self, d):
        try:
            self._person(d)
        except Exception as e:  # a malformed record must not stop the run
            self.err(d, f"cannot check: {type(e).__name__}: {e}")

    def _person(self, d):
        where = os.path.join(d, "person.json")
        doc, valid = self.document("person", where)
        if doc is None:
            return
        self.counts["people"] += 1
        folder = os.path.basename(d.rstrip("/"))
        if doc.get("personId") != folder:
            self.err(where, f"personId {doc.get('personId')} does not match folder {folder}")
        if not valid:
            return
        listed = self.images(d, doc["images"], "person.json")
        self.primaries(where, doc["images"])
        for name in listdir(d):
            if name != "person.json" and name not in listed:
                self.unlisted(os.path.join(d, name), "person.json")
        born, died = doc.get("birthDate"), doc.get("deathDate")
        if born and died and died[:min(len(born), len(died))] < born[:min(len(born), len(died))]:
            self.err(where, f"deathDate {died} is before birthDate {born}")
        if self.check_media:
            self.hard_links(d)

    def shards(self, base, what):
        """The <aa>/<id>/ folders of one category, with the rules every category shares; with --shard,
        those of the shards named alone."""
        for shard in listdir(base):
            if self.only_shards is not None and shard not in self.only_shards:
                continue
            sd = os.path.join(base, shard)
            if not os.path.isdir(sd):
                self.err(sd, "unexpected file among the shard folders")
                continue
            if not re.fullmatch(r"[0-9a-f]{2}", shard):
                self.err(sd, f"shard folders are the first two characters of {what} id")
            for name in listdir(sd):
                p = os.path.join(sd, name)
                if name[:2] != shard:
                    self.err(p, f"{what.split()[-1]} folder is not in shard {name[:2]}")
                if not os.path.isdir(p):
                    self.err(p, "unexpected file in a shard folder")
                    continue
                yield p

    # ------------------------------------------------------------ roots
    def root(self, r):
        self.root_dir = r
        found = 0
        # the root's own entries are checked once: without --shard, or with the shard 00
        for name in (listdir(r) if self.only_shards is None or "00" in self.only_shards else []):
            if name.startswith("."):
                continue  # .work/ and every other dot-entry: what is beside the record is not the record
            if name in OLD_STORE and os.path.isdir(os.path.join(r, name)):
                self.note(os.path.join(r, name), "a folder of the store before the library: the migration's cleanup "
                                                 "moves what is left in it to .work/legacy/")
                continue
            if name == "_swept":
                self.err(os.path.join(r, name), "the quarantine of a library-v2-sweep.py --apply from before "
                                                "2026-10-06 that did not finish; the next --apply finishes it")
            elif name not in ROOT_ENTRIES:
                self.err(os.path.join(r, name), "a library root holds only movies/, series/ and people/, and "
                                                "entries whose name begins with a dot, such as .work/")
        for category, kind in CATEGORIES:
            base = os.path.join(r, category)
            if not os.path.isdir(base):
                continue
            for p in self.shards(base, "an item"):
                self.item(p, kind)
                found += 1
        if os.path.isdir(os.path.join(r, "people")):
            for p in self.shards(os.path.join(r, "people"), "a person"):
                self.person(p)
        if not found and self.only_shards is None:
            self.err(r, "no items found under movies/ or series/")


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("roots", nargs="+")
    ap.add_argument("--schemas", default=HERE)
    ap.add_argument("--check-media", action="store_true")
    ap.add_argument("--check-checksums", action="store_true",
                    help="also hash every package file against its checksums file (implies --check-media)")
    ap.add_argument("--shared-originals", action="store_true",
                    help="a version's original may be a hard link shared with another path: a migration keeps "
                         "the old library beside this one, and the original is that library's file too")
    ap.add_argument("--no-pending", action="store_true",
                    help="a package whose checksums are pending is a problem, not a note: every one is filled")
    ap.add_argument("--shard", action="append", metavar="AA",
                    help="only the items and people of this shard (the first two characters of an id; may be "
                         "given more than once); the root's own entries are checked with the shard 00. A large "
                         "library is validated a few shards at a time, side by side")
    args = ap.parse_args()
    if hasattr(sys.stdout, "reconfigure"):
        sys.stdout.reconfigure(errors="backslashreplace")  # a name no output encoding holds stops nothing
    for s in args.shard or []:
        if not re.fullmatch(r"[0-9a-f]{2}", s):
            ap.error(f"--shard {s!r}: a shard is two hex characters, e.g. 0f")
    c = Checker(load_schemas(args.schemas), args.check_media, args.check_checksums,
                shared_originals=args.shared_originals, no_pending=args.no_pending)
    c.only_shards = set(args.shard) if args.shard else None
    for r in args.roots:
        c.root(r)
    print("checked:", c.counts)
    if c.pending:
        c.notes.insert(0, f"{c.pending} package(s) with their checksums pending: adopted before their files were "
                          f"hashed; library-v2-fill-checksums.py closes their chains")
    if c.shared:
        c.notes.insert(0, f"{c.shared} original(s) shared with another path (--shared-originals): the old library's "
                          f"files too, until that library is gone")
    for n in c.notes[:50]:
        print("  note " + n)
    if len(c.notes) > 50:
        print(f"  ... and {len(c.notes) - 50} more notes")
    if c.errors:
        for e in c.errors[:200]:
            print("  " + e)
        if len(c.errors) > 200:
            print(f"  ... and {len(c.errors) - 200} more")
        print(f"FAILED: {len(c.errors)} problem(s)")
        sys.exit(1)
    print("OK")


if __name__ == "__main__":
    main()
