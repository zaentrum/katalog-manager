#!/usr/bin/env python3
"""Changes the titles of the contract's vectors, one field at a time and two at a time, and says what the record logic
(tools/libv2_records.py beside this file) answers of each: what TestThePortAnswersAsTheContract holds the port to.

usage: gate-changes.py <gate-vectors.jsonl.gz> <values> <pairs> <made> <shard> <shards>

The titles are those the vectors let go, so that whatever a change keeps is kept for that change; and some they keep.
Every place in every record of a title is changed: left out, null, of another type, a little more and less, the edges of
a count, and each word any record of the vectors has under the same name; every object, the record itself among them,
gets a key more, one of them without a name. Of the first title every place takes every value; of the others, each place
takes <values> of them, by a seed of their own, and every object the key without a name. Then <pairs> times two changes
at once. Then <made> titles made of these (Made): their numbers - where the picture and each sound start, how many pictures
and lines there are, the rates - set to values at the edges of what the check allows and to ones no writer gives, with one
to three scans of the file more, of this form or another, and more renditions of the picture, its sounds and its subtitles.
One line is {"doc": <a record>}, numbered from 0, or
{"is": <what was changed>, "gate": [version, [sources], package, standing, [packages], [probes], [[reads]]], "says": ...}
where a record is its number or {"is": <the changed one>}, and says is {key: why}, or text where the record logic raised.
"""
import copy, gzip, json, math, os, random, sys

HERE = os.path.dirname(os.path.abspath(__file__))
sys.dont_write_bytecode = True
sys.path.insert(0, os.path.join(HERE, "tools"))
import libv2_records as rec  # noqa: E402

GONE = object()
PLAIN = [None, True, False, 0, 1, 2, -1, 1.0, 0.5, "", " ", "1", "0", "unknown", "none", "N/A", [], [None], {}, {"x": 1}]
# words a record has under a name that no title of the vectors may have
PURPOSES = ["commentary", "description", "sdh", "forced", "signs-songs"]
WORDS = {("streams", "purpose"): PURPOSES, ("audio", "purpose"): PURPOSES, ("subtitles", "purpose"): PURPOSES,
         ("streams", "objectAudio"): ["atmos", "dts-x"], ("streams", "lossless"): [True], ("streams", "language"): ["de", "deu"],
         ("audio", "language"): ["de"], ("subtitles", "language"): ["de"]}


def near(v):
    """Values beside v, of its own type and of the next."""
    if isinstance(v, bool):
        return [not v, str(v).lower()]
    if isinstance(v, int):
        same = [float(v)] if abs(v) < 2 ** 1000 else []
        return [v + 1, v - 1, v * 2, v // 2, -v, *same, str(v), v + 1000, v - 1000, 2 ** 63 - 1, 2 ** 63, 2 ** 64, 10 ** 400]
    if isinstance(v, float):
        return [v + 0.001, v - 0.001, v + 0.54, v + 0.55, v - 0.54, v - 0.55, v + 11, v - 11, str(v), int(v), 1e300]
    if isinstance(v, str):
        more = [v.upper(), v + " ", " " + v, v + "x", v[:-1], [v]]
        try:
            n = float(v)
        except ValueError:
            n = math.nan
        if math.isfinite(n):
            more += [n, str(n + 0.54), str(n + 0.55), str(n - 0.54), str(n - 0.55), str(n + 5), str(n - 5), str(n + 1), "1_0", "١", "\x1c" + v, "\n" + v, "1e3", "1e999", "+" + v, "nan", "inf", "0x10"]
        if "/" in v:
            more += ["25/1", "24000/1001", "24/1", "0/0", "1/0", "25", "50/2", "25.0", "25.002", "25.003", "9" * 400 + "/1", "1/" + "9" * 400]
        if ":" in v:
            more += ["1:1", "4:3", "0:1", "16:9", "2:2", "64:45", "1000000000:1"]
        return more
    if isinstance(v, list):
        return [v[:-1], v + v[:1], v[::-1], v + [None], v + [{}], v + ["x"]]
    if isinstance(v, dict):
        return [{**v, "zz": 1}, *nameless(v)]
    return []


def nameless(v):
    """v with one more key, of no name, that says nothing, no, and a word: an object may have one at any level."""
    return [{**v, "": x} for x in (None, False, "x")]


def places(v, at=()):
    """Every place in the value v, as the keys and indexes to it."""
    if isinstance(v, dict):
        for k, x in v.items():
            yield (*at, k)
            yield from places(x, (*at, k))
    elif isinstance(v, list):
        for i, x in enumerate(v):
            yield (*at, i)
            yield from places(x, (*at, i))


def reach(v, at):
    for k in at:
        v = v[k]
    return v


def put(doc, at, value):
    """The record doc with value at its place at; GONE leaves it out."""
    if not at:
        return None if value is GONE else value
    doc = copy.deepcopy(doc)
    where = reach(doc, at[:-1])
    if value is GONE:
        del where[at[-1]]
    else:
        where[at[-1]] = value
    return doc


def spot(at):
    """A place's name for the words records have there: its keys, no indexes."""
    return tuple(k for k in at if not isinstance(k, int))[-2:]


def harvest(docs):
    """Of each name, the values any record has under it."""
    words = {}
    for doc in docs:
        for at in places(doc):
            v = reach(doc, at)
            t = json.dumps(v, sort_keys=True)
            if len(t) < 400:
                words.setdefault(spot(at), {})[t] = v
    # a key a record may have and this one hasn't: by the name of what holds it
    keys = {}
    for doc in docs:
        for at in [(), *places(doc)]:
            v = reach(doc, at)
            if isinstance(v, dict):
                keys.setdefault(spot(at)[-1:], set()).update(v)
    for (of, k), some in WORDS.items():
        keys.setdefault((of,), set()).add(k)
        words.setdefault((of, k), {}).update((json.dumps(v), v) for v in some)
    return {k: list(v.values()) for k, v in words.items()}, {k: sorted(v) for k, v in keys.items()}


class Title:
    """One question of the vectors, its records by role."""

    def __init__(self, gate, docs, n):
        version, sources, package, self.standing, packages, probes, reads = gate
        self.numbers = [version, *sources, package, *packages, *probes, *(x for r in reads for x in r)]
        self.shape = (len(sources), len(packages), len(probes), [len(r) for r in reads])
        self.docs, self.n = docs, n
        # the version's package stands among those of the title too: a change of it is one of both
        at = 1 + len(sources)
        self.same = {at: [at + 1 + i for i, p in enumerate(packages) if p == package]}
        self.slots = [i for i in range(len(self.numbers)) if i not in self.same[at]]

    def asked(self, changed):
        """The question with the records changed ({slot: record}), as version_gate takes it and as a line has it."""
        for i, doc in list(changed.items()):
            for j in self.same.get(i, ()):
                changed[j] = doc
        take = [changed.get(i, self.docs[n]) for i, n in enumerate(self.numbers)]
        name = [{"is": changed[i]} if i in changed else n for i, n in enumerate(self.numbers)]

        def of(items):
            it, (sources, packages, probes, reads) = iter(items), self.shape
            some = lambda n: [next(it) for _ in range(n)]  # noqa: E731
            return [next(it), some(sources), next(it), self.standing, some(packages), some(probes), [some(n) for n in reads]]
        return of(take), of(name)


class Made:
    """Titles made of the vectors': each number the check compares at an edge or off it, and more scans, renditions and
    sounds than a title of the vectors has. One value in ODD times is one no writer gives."""

    ODD = [None, GONE, True, "", "0", "900", -1, -2 ** 63, 2 ** 63 - 1, 2 ** 63, 10 ** 400, 1e300, -1e308, 1.5, [], {}]
    MS = [0, 0, 0, 1, -1, 7, 21, 23, 43, 49, 50, 51, -49, -50, -51, 80, 83, -83, 1000, -1000, 7000]
    AT = [0.0, 0.0, 0.0, 0, 0.001, -0.007, 0.021333, 0.0426667, 0.05, 0.0500004, 0.0500006, 0.0505, -0.05, -0.0505, 0.0834, 1.0, 7.0]
    PRIMING = [0.0, 0.0, 0, -0.0, 0.005, 0.0065, 0.021333, 0.0426667, 0.05, 0.0505, 0.088, 1.0, -0.001]
    LINES = [900, 900, 899, 901, 0, 1, 2, 1800, 1799]
    EMPTY = [0, 0, 1, 2, 3, 18, 19, 20, 899, 900, 901]
    RATES = ["25/1", "25/1", "50/1", "12/1", "12.5", "24/1", "24000/1001", "25.0025", "25.003", "24.9975", "24.997", "25", "0/0", "999999.9"]
    PIXELS = ["yuv420p", "yuv420p10le", "yuvj420p", "nv12", "nv21", "p010le", "p016be", "gray", "gray10le", "ya8", "yuva420p", "yuv422p", "yuv444p10le",
              "yuv411p", "gbrp", "rgb24", "pal8", "p210le", "yuv420p11le", "nv16", "yuv420p\n", " yuv420p", "x2rgb10le"]

    def __init__(self, r):
        self.r = r

    def pick(self, some):
        return self.r.choice(self.ODD if self.r.random() < 0.06 else some)

    def set(self, of, key, some):
        v = self.pick(some)
        if v is GONE:
            of.pop(key, None)
        else:
            of[key] = v

    def scan(self, scan):
        """A scan changed in what it says of the subtitles and the starts, and now and then in its form."""
        r = self.r
        if r.random() < 0.12:
            self.set(scan, "form", [0, 1, 2, 3, 4, 6, 7, 5.0])
        for key, fields in (("starts", {"at": self.AT, "priming": self.PRIMING}), ("subtitles", {"events": self.LINES + [None]})):
            entries = scan.get(key)
            if not isinstance(entries, list):
                continue
            for x in entries:
                for k, some in fields.items():
                    if isinstance(x, dict) and r.random() < 0.4:
                        self.set(x, k, some)
            what = r.random()
            if what < 0.02:
                scan.pop(key)
            elif what < 0.04:
                entries.append(copy.deepcopy(r.choice(entries)) if entries else None)
            elif what < 0.06 and entries:
                entries.pop()
            elif what < 0.08:
                entries.append({"index": r.choice([5, 6, -1, None]), **{k: r.choice(some) for k, some in fields.items()}})
            elif what < 0.09 and entries and isinstance(entries[0], dict):
                entries[0]["also"] = 1

    def package(self, package):
        r, ren = self.r, package.get("renditions")
        ren = ren if isinstance(ren, dict) else {}
        lists = [ren.get("video"), ren.get("audio"), ren.get("audioSurround"), package.get("subtitles")]
        # more qualities, more renditions of a sound and of a subtitle
        for entries in lists:
            if isinstance(entries, list) and entries and r.random() < 0.3:
                entries.insert(r.randrange(len(entries) + 1), copy.deepcopy(r.choice(entries)))
        if isinstance(ren.get("audio"), list) and ren["audio"] and r.random() < 0.15:
            ren["audioSurround"] = [copy.deepcopy(ren["audio"][0])]
            lists[2] = ren["audioSurround"]
        for v in lists[0] if isinstance(lists[0], list) else ():
            if isinstance(v, dict):
                if r.random() < 0.3:
                    self.set(v, "startMs", self.MS)
                if r.random() < 0.4:
                    n = v.get("pictures")
                    n = n if isinstance(n, int) else 25000
                    self.set(v, "pictures", [n, n - 1, n - 2, n - 3, n - 4, n - 5, n + 1, n + 2, n + 3, n + 5, n // 2, n // 2 - 2, n // 2 - 3, n * 2, n * 2 + 7, 0])
                if r.random() < 0.25:
                    self.set(v, "frameRate", self.RATES)
        for a in [a for x in lists[1:3] if isinstance(x, list) for a in x]:
            if isinstance(a, dict) and r.random() < 0.4:
                self.set(a, "startMs", self.MS)
        for s in lists[3] if isinstance(lists[3], list) else ():
            for x in (s, s.get("styled")) if isinstance(s, dict) else ():
                if isinstance(x, dict):
                    if r.random() < 0.35:
                        self.set(x, "cues", self.LINES)
                    if r.random() < 0.35:
                        self.set(x, "emptyCues", self.EMPTY)

    def probe(self, probe):
        r, streams = self.r, probe.get("streams")
        for st in streams if isinstance(streams, list) else ():
            if isinstance(st, dict) and st.get("codec_type") == "video":
                if r.random() < 0.12:
                    self.set(st, "pix_fmt", self.PIXELS)
                if r.random() < 0.2:
                    self.set(st, "r_frame_rate", ["25/1", "50/1", "24/1", "12/1", "24000/1001", "25/2", "2500/99", "90000/1", "0/0", "25"])
                if r.random() < 0.2:
                    self.set(st, "duration", ["1000.000000", "0.040000", "1.000000", "25.000000", "0", "-1", 1000, "1e3", "nan", "x"])

    def title(self, title):
        """A question made of the title title: as version_gate takes it."""
        r = self.r
        version, sources, package, standing, packages, probes, reads = copy.deepcopy(title.asked({})[0])
        at = [i for i, p in enumerate(packages) if p == package]
        for s, probe, of in zip(sources, probes, reads):
            streams = s.get("streams") if isinstance(s, dict) else None
            pictures = [x for x in streams if isinstance(x, dict) and isinstance(x.get("captionScan"), dict)] if isinstance(streams, list) else []
            for x in pictures[:1]:
                # the same read once more, or twice, with scans of their own
                for _ in range(r.choice([0, 0, 0, 1, 1, 2])):
                    of.append({"windows": copy.deepcopy(x.get("captionWindows")), "span": copy.deepcopy(x.get("captionSpan")), "gop": x.get("captionGop"),
                               "sizeBytes": x.get("captionSizeBytes"), "qh1": x.get("captionQh1"), "scan": copy.deepcopy(x["captionScan"])})
                if r.random() < 0.6:
                    self.scan(x["captionScan"])
            for x in of:
                if isinstance(x, dict) and isinstance(x.get("scan"), dict) and r.random() < 0.6:
                    self.scan(x["scan"])
            if isinstance(probe, dict):
                self.probe(probe)
        if isinstance(package, dict):
            verified = rec.gate_dict(rec.gate_dict(package.get("scan")).get("verified"))
            if r.random() < 0.15 and isinstance(verified.get("packets"), int):
                n = r.choice([1, 2, 3, 5, 16])
                self.set(verified, "leading", [0, n, n + 1, 17])
                verified["frames"] = verified["packets"] - r.choice([0, n])
            if r.random() < 0.8:
                self.package(package)
        for i in at:
            packages[i] = package
        return [version, sources, package, standing, packages, probes, reads]


def says(asked):
    """What the record logic answers, each record its own object, as read of its file: it finds a source's probe by the
    object, and would take the last of two for one that stands twice."""
    try:
        return rec.version_gate(*json.loads(json.dumps(asked)))
    except Exception as e:
        return f"raises {type(e).__name__}: {e}"


def main():
    vectors, few, pairs, made, shard, shards = sys.argv[1], *map(int, sys.argv[2:7])
    docs, gone, kept = [], [], []
    with gzip.open(vectors, "rt", encoding="utf-8") as f:
        for line in f:
            x = json.loads(line)
            if "doc" in x:
                docs.append(x["doc"])
            elif "gate" in x and all(isinstance(r, list) for r in x["gate"][6]):
                (kept if x["says"] else gone).append(x["gate"])
    words, keys = harvest(docs)
    out = open(sys.stdout.fileno(), "w", encoding="utf-8", closefd=False)
    put_line = lambda x: out.write(json.dumps(x, ensure_ascii=False, separators=(",", ":")) + "\n")  # noqa: E731
    for d in docs:
        put_line({"doc": d})
    titles = [Title(g, docs, n) for n, g in enumerate(gone)]
    held = [Title(g, docs, n) for n, g in enumerate(kept)]

    def values(doc, at):
        old = reach(doc, at)
        some = [GONE, *PLAIN, *near(old), *words.get(spot(at), ())]
        seen, out = {json.dumps(old, sort_keys=True)}, []
        for v in some:
            t = "gone" if v is GONE else json.dumps(v, sort_keys=True)
            if t not in seen:
                seen.add(t)
                out.append(v)
        return out

    def added(doc, at):
        """The places below at that a record may have and this one hasn't, each with the values records have there."""
        v = reach(doc, at)
        for k in keys.get(spot(at)[-1:], ()) if isinstance(v, dict) else ():
            if k not in v:
                yield (*at, k), words.get(spot((*at, k)), []) + [None]

    count = 0

    def ask(what, title, changed):
        nonlocal count
        count += 1
        if count % shards == shard:
            asked, name = title.asked(changed)
            put_line({"is": what, "gate": name, "says": says(asked)})

    said = lambda title, i, at, v: f"title {title.n} record {i} {'/'.join(map(str, at))} = {'left out' if v is GONE else json.dumps(v)[:80]}"  # noqa: E731

    def singles(title, every, r):
        for i in title.slots:
            doc = title.docs[title.numbers[i]]
            for v in (None, 1, [], {}, "x"):
                ask(said(title, i, (), v), title, {i: v})
            if not isinstance(doc, dict):
                continue
            # every object of every title once, whatever <values> takes of its place
            for at in [(), *places(doc)]:
                old = reach(doc, at)
                if isinstance(old, dict):
                    v = nameless(old)[0]
                    ask(said(title, i, (*at, ""), None), title, {i: put(doc, at, v)})
            for at in [(), *places(doc)]:
                if at:
                    some = values(doc, at)
                    for v in some if every else r.sample(some, min(few, len(some))):
                        ask(said(title, i, at, v), title, {i: put(doc, at, v)})
                for below, some in added(doc, at):
                    for v in some if every else r.sample(some, 1):
                        ask(said(title, i, below, v), title, {i: put(doc, below, v)})

    # the title of one original with the most in it, every place and value; then the others
    titles.sort(key=lambda t: (t.shape[0] > 1, -sum(len(json.dumps(t.docs[n])) for n in t.numbers)))
    for n, title in enumerate(titles):
        singles(title, n == 0, random.Random(f"title {title.n}"))
    r = random.Random("pairs")
    for n in range(pairs):
        title = r.choice(titles if n % 5 else held)
        changed, what = {}, []
        for _ in range(2):
            i = r.choice(title.slots)
            doc = changed.get(i, title.docs[title.numbers[i]])
            if not isinstance(doc, dict):
                continue
            at = r.choice(list(places(doc)) or [()])
            if not at:
                continue
            more = list(added(doc, at)) if r.random() < 0.25 else []
            at, some = r.choice(more) if more else (at, values(doc, at))
            v = r.choice(some)
            changed[i] = put(doc, at, v)
            what.append(said(title, i, at, v))
        if changed:
            ask("; ".join(what), title, changed)
    # the titles with numbers to compare: a package record, and a scan in the original's
    numbers = {json.dumps(d, sort_keys=True): n for n, d in enumerate(docs)}
    whole = lambda t: isinstance(docs[t.numbers[1 + t.shape[0]]], dict) and any('"starts"' in json.dumps(docs[n]) for n in t.numbers)  # noqa: E731
    gone_whole, held_whole = [t for t in titles if whole(t)], [t for t in held if whole(t)]
    several = [t for t in gone_whole + held_whole if t.shape[0] > 1]
    r = random.Random("made")
    for n in range(made):
        title = r.choice(several if several and n % 6 == 0 else held_whole if n % 6 == 1 else gone_whole)
        asked = Made(r).title(title)
        count += 1
        if count % shards != shard:
            continue
        name = lambda d: numbers.get(json.dumps(d, sort_keys=True), {"is": d})  # noqa: E731
        version, sources, package, standing, packages, probes, reads = asked
        put_line({"is": f"title {title.n} made {n}", "made": True, "says": says(asked), "gate": [
            name(version), list(map(name, sources)), name(package), standing, list(map(name, packages)), list(map(name, probes)),
            [list(map(name, of)) for of in reads]]})
    put_line({"asked": count, "logic": rec.LIBV2_RECORDS})
    out.flush()


if __name__ == "__main__":
    main()
