#!/usr/bin/env python3
"""Writes the test vectors of the contract's deletion check (gate-vectors.jsonl.gz): every question the schemas' own tests
ask of version_gate and of package_standing, and what the record logic answers, keys and reasons.
TestThePortAnswersTheContractsOwnVectors holds the port to them. And whole-title.json: the records of a title whose original
the check lets go, as the record logic writes them (whole_title of the schemas' tests): its source record, its probe, the
package that carries all of it, its version, and the read of a deletion that names the file and holds its scan.

And disk-vectors.jsonl.gz: every question they ask of deletion_problems, the check right before a deletion, with the files it
was asked of (TestThePortAnswersTheContractsDiskVectors makes them again). One line is one of
  {"blob": base64}                                          the bytes of a file, numbered from 0 in their order
  {"disk": {"original", "sha256", "folder", "package", "tree": [[path, "file", blob] | [path, "link", target] |
            [path, "same", path] | [path, "folder", null]]}, "says": [problems of the original, problems of the package]}
where every path is relative to one folder, @ in a link's target.

usage: gate-vectors.py <a checkout of zaentrum/schemas> <the folder to write them to>  (vendor.py beside it runs it)

It runs the schemas' tools/test-library-v2-tools.py as it is, its sections about the check, in this process, and notes
each call of the two functions, whichever of the three readers it is asked of. One line is one of
  {"logic": n, "form": n}                                   the record logic's, first
  {"doc": <a record, a probe, a read>}                      numbered from 0 in their order
  {"gate": [version, [sources], package, standing, [packages], [probes], [[reads]]], "says": {key: why}}
  {"standing": [package, marker, record_sha, sums_sha], "says": why}
where a record stands as its number. Left out, and counted: a question with a value no record can hold (NaN, a number
past a double, half a surrogate pair, a key that is no text): the loaders refuse such a record before the check is asked.
"""
import base64, gzip, importlib.util, json, os, stat, sys

# what the whole title says of its file; the catalog's tests put their own file's in its place
SIZE, QH1, SHA = 4 << 30, "sha256:" + "5a" * 32, "sha256:" + "5c" * 32

SECTIONS = ("closed captions and fields", "the caption plan and the shared gate", "a read that says nothing clearly",
            "closed captions said anywhere", "windows of the file they name", "every frame of the file", "the values of a read-through",
            "a signature beside a scan", "a probe of another file", "the essence is computed", "what a package has less of",
            "what a probe tells of an original", "a variable rate and colour detail", "where a sound starts, the pictures and the lines",
            "a copy, HDR10+, two files", "ordinary files", "the gate's film, numbers and counts",
            "records no writer gives")


def whole(tests, rec):
    """The records of whole-title.json."""
    if (tests.READ_OF, tests.WHOLE) != ({"sizeBytes": SIZE, "qh1": QH1}, SHA):
        sys.exit("the schemas' tests name another file: bring SIZE, QH1 and SHA here, and what replaces them in Go, to it")
    source, probe, package = tests.whole_title(rec)
    version = tests.version_of((source, probe))
    if rec.version_gate(version, [source], package, None, [package], [probe], [[]]):
        sys.exit("the check keeps the original of a whole title")
    picture = rec.picture_of(source["streams"])
    read = {"captionWindows": picture["captionWindows"], "span": {"start": 0.0, "end": 1000.0}, "gop": 1.0, "duration": 1000.0,
            **tests.READ_OF, "scan": picture["captionScan"],
            "scanOf": {"container": probe["format"]["format_name"], "stream": 0, "streams": len(probe["streams"])}}
    return {"source": source, "probe": probe, "package": package, "version": version, "read": read}


class Disk:
    """Notes what deletion_problems is asked of, the files with it."""

    def __init__(self):
        self.blobs, self.lines, self.asked, self.left = {}, [], 0, 0

    def tree(self, top, wanted):
        """The entries wanted of the folder top, and those their links lead to."""
        out, seen, todo = [], {}, sorted(set(wanted))
        done = set()

        def one(path):
            rel, st = os.path.relpath(path, top), os.lstat(path)
            if stat.S_ISLNK(st.st_mode):
                to = os.readlink(path)
                if to == top or to.startswith(top + os.sep):
                    if to != top:
                        todo.append(os.path.relpath(to, top).split(os.sep)[0])
                    to = "@" + to[len(top):]
                out.append([rel, "link", to])
            elif stat.S_ISDIR(st.st_mode):
                out.append([rel, "folder", None])
                with os.scandir(path) as entries:
                    names = sorted(e.name for e in entries)
                for n in names:
                    one(os.path.join(path, n))
            elif (st.st_dev, st.st_ino) in seen:
                out.append([rel, "same", seen[st.st_dev, st.st_ino]])
            else:
                seen[st.st_dev, st.st_ino] = rel
                with open(path, "rb") as f:
                    b = base64.b64encode(f.read()).decode()
                if b not in self.blobs:
                    self.blobs[b] = len(self.blobs)
                    self.lines.append(json.dumps({"blob": b}, separators=(",", ":")))
                out.append([rel, "file", self.blobs[b]])
        while todo:
            n = todo.pop(0)
            if n not in done and os.path.lexists(os.path.join(top, n)):
                one(os.path.join(top, n))
            done.add(n)
        return out

    def note(self, original, sha256, folder, package, says):
        self.asked += 1
        top = os.path.dirname(folder.rstrip(os.sep))
        if os.path.islink(top):
            top = os.path.dirname(top)
        try:
            paths = [os.path.relpath(p, top) + (os.sep if p.endswith(os.sep) else "") for p in (original, folder)]
            # and where they lie, reached through a link above them
            real = [os.path.relpath(os.path.realpath(p), os.path.realpath(top)) for p in (original, folder)]
            tree = [] if paths[0] == "." else self.tree(top, [p.split(os.sep)[0] for p in paths + real if not p.startswith("..")])
            line = json.dumps({"disk": {"original": paths[0], "sha256": sha256, "folder": paths[1], "package": package, "tree": tree},
                               "says": [sum(x.startswith("the original ") for x in says), sum(not x.startswith("the original ") for x in says)]},
                              ensure_ascii=False, separators=(",", ":"))
        except (OSError, ValueError, TypeError):  # a folder the test shut
            self.left += 1
            return
        if line not in self.lines:
            self.lines.append(line)


def written(path, lines):
    """The same bytes whenever it is run."""
    with open(path, "wb") as f, gzip.GzipFile(filename="", mode="wb", fileobj=f, mtime=0, compresslevel=9) as z:
        z.write(("\n".join(lines) + "\n").encode("utf-8"))


def main():
    schemas, out = sys.argv[1:3]
    disk = Disk()
    path = os.path.join(schemas, "tools", "test-library-v2-tools.py")
    spec = importlib.util.spec_from_file_location("schemas_tests", path)
    tests = importlib.util.module_from_spec(spec)
    sys.dont_write_bytecode = True
    spec.loader.exec_module(tests)
    docs, lines, seen, left = {}, [], set(), {"asked": 0, "unwritable": 0}

    def text(v):
        t = json.dumps(v, allow_nan=False, ensure_ascii=False, separators=(",", ":"))
        t.encode("utf-8")
        if json.loads(t) != v:
            raise ValueError("no JSON")
        return t

    def number(v):
        t = text(v)
        if t not in docs:
            docs[t] = len(docs)
            lines.append('{"doc":' + t + "}")
        return docs[t]

    def note(kind, asked, says):
        left["asked"] += 1
        try:
            line = json.dumps({kind: asked(), "says": says}, ensure_ascii=False, separators=(",", ":"))
            line.encode("utf-8")
        except (ValueError, TypeError, RecursionError, UnicodeEncodeError):
            left["unwritable"] += 1
            return
        if line not in seen:
            seen.add(line)
            lines.append(line)

    def wrap(m):
        """The functions of the module m note what they are asked and what they answer."""
        gate, standing = getattr(m, "version_gate", None), getattr(m, "package_standing", None)
        if gate:
            def version_gate(version, sources, package, standing, packages=(), probes=(), reads=()):
                says = gate(version, sources, package, standing, packages, probes, reads)
                note("gate", lambda: [number(version), [number(x) for x in sources], number(package), standing, [number(x) for x in packages],
                                      [number(x) for x in probes], [[number(x) for x in r] if isinstance(r, (list, tuple)) else number(r) for r in reads]], says)
                return says
            m.version_gate = version_gate
        if standing:
            def package_standing(package, marker, record_sha, sums_sha):
                says = standing(package, marker, record_sha, sums_sha)
                note("standing", lambda: [number(package), marker, record_sha, sums_sha], says)
                return says
            m.package_standing = package_standing
        problems = getattr(m, "deletion_problems", None)
        if problems:
            def deletion_problems(original, sha256, folder, package):
                says = problems(original, sha256, folder, package)
                disk.note(original, sha256, folder, package, says)
                return says
            m.deletion_problems = deletion_problems
        return m

    load = tests.load_tool
    tests.load_tool = lambda p: wrap(load(p))
    rec = load(tests.RECORDS)
    with open(os.path.join(out, "whole-title.json"), "w", encoding="utf-8") as f:
        json.dump(whole(tests, rec), f, indent=1, ensure_ascii=False)
        f.write("\n")
    lines.append(json.dumps({"logic": rec.LIBV2_RECORDS, "form": rec.CAPTION_SCAN["form"]}))
    sys.argv = [path, *SECTIONS]
    try:
        tests.main()
    except SystemExit as e:
        if e.code:
            sys.exit("the schemas' tests fail here: no vectors of them")
    written(os.path.join(out, "gate-vectors.jsonl.gz"), lines)
    written(os.path.join(out, "disk-vectors.jsonl.gz"), disk.lines)
    print(f"{disk.asked} questions of the disk, {disk.left} left out, {len(disk.lines) - len(disk.blobs)} different", file=sys.stderr)
    print(f"{left['asked']} questions, {left['unwritable']} left out, {len(seen)} different, {len(docs)} records", file=sys.stderr)


if __name__ == "__main__":
    main()
