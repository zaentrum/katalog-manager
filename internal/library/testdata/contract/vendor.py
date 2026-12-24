#!/usr/bin/env python3
"""Vendors into this folder what the catalog's tests read of the contract, zaentrum/schemas, and writes its SHA256SUMS:
the library's schemas, the example library's series and people, the plan of the caption windows, the record logic, whose
deletion check internal/library ports, and the validator. Then it writes the check's test vectors (gate-vectors.py).

usage: vendor.py <a checkout of zaentrum/schemas at the version to follow> [--sums]   (--sums: SHA256SUMS alone)

What is no longer in the checkout goes. Then: contractSumsSHA256 of contract_e2e_test.go is the sha256 it prints, RecordLogic
and ScanForm of contract.go the record logic's, and the tests say what else the port has to follow.
"""
import glob, hashlib, os, subprocess, sys

DST = os.path.dirname(os.path.abspath(__file__))
OWN = ("vendor.py", "gate-vectors.py", "gate-vectors.jsonl.gz", "disk-vectors.jsonl.gz", "gate-changes.py", "whole-title.json")


def files(root, *parts):
    for d, _, names in os.walk(os.path.join(root, *parts)):
        for n in names:
            yield os.path.relpath(os.path.join(d, n), root)


def read(path):
    with open(path, "rb") as f:
        return f.read()


def vendor(src):
    want = {*(os.path.relpath(p, src) for p in glob.glob(os.path.join(src, "library", "v2", "*.json"))),
            *files(src, "library", "v2", "examples", "series"), *files(src, "library", "v2", "examples", "people"),
            "tools/validate-library-v2.py", "tools/libv2_records.py"}
    want = {w for w in want if "/." not in w or w.endswith(("/.complete", "/.keep"))}
    for gone in sorted({f for f in files(DST) if f != "SHA256SUMS" and f not in OWN and "__pycache__" not in f} - want):
        print("gone", gone)
        os.unlink(os.path.join(DST, gone))
    for w in sorted(want):
        body, p = read(os.path.join(src, w)), os.path.join(DST, w)
        old = read(p) if os.path.exists(p) else None
        if old != body:
            print("new" if old is None else "changed", w)
            os.makedirs(os.path.dirname(p), exist_ok=True)
            with open(p, "wb") as f:
                f.write(body)


def main():
    src = os.path.abspath(sys.argv[1])
    if "--sums" not in sys.argv[2:]:
        vendor(src)
        subprocess.run([sys.executable, "-B", os.path.join(DST, "gate-vectors.py"), src, DST], check=True)
    sums = "".join(f"{hashlib.sha256(read(os.path.join(DST, f))).hexdigest()}  {f}\n"
                   for f in sorted(files(DST)) if f != "SHA256SUMS" and "__pycache__" not in f)
    with open(os.path.join(DST, "SHA256SUMS"), "w", encoding="utf-8") as f:
        f.write(sums)
    print("SHA256SUMS", hashlib.sha256(sums.encode()).hexdigest())


if __name__ == "__main__":
    main()
