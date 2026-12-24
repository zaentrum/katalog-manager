#!/usr/bin/env python3
"""Changes the titles of the contract's vectors, one field at a time and two at a time, and says what the record logic
(tools/libv2_records.py beside this file) answers of each: what TestThePortAnswersAsTheContract holds the port to.

usage: gate-changes.py <gate-vectors.jsonl.gz> <values> <pairs> <shard> <shards>

The titles are those the vectors let go, so that whatever a change keeps is kept for that change; and some they keep.
Every place in every record of a title is changed: left out, null, of another type, a little more and less, the edges of
a count, and each word any record of the vectors has under the same name; every object, the record itself among them,
gets a key more, one of them without a name. Of the first title every place takes every value; of the others, each place
takes <values> of them, by a seed of their own, and every object the key without a name. Then <pairs> times two changes
at once.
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


def says(asked):
    """What the record logic answers, each record its own object, as read of its file: it finds a source's probe by the
    object, and would take the last of two for one that stands twice."""
    try:
        return rec.version_gate(*json.loads(json.dumps(asked)))
    except Exception as e:
        return f"raises {type(e).__name__}: {e}"


def main():
    vectors, few, pairs, shard, shards = sys.argv[1], *map(int, sys.argv[2:6])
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
    put_line({"asked": count, "logic": rec.LIBV2_RECORDS})
    out.flush()


if __name__ == "__main__":
    main()
