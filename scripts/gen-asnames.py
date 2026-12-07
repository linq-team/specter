#!/usr/bin/env python3
"""Write internal/summary/asnames.csv.gz: "asn,name" lines (name = the AS handle, e.g. CLOUDFLARENET).

Source: ipverse/asn-info (CC0-1.0, public domain), pinned commit. Output is byte-reproducible (gzip mtime 0).
Usage: python3 scripts/gen-asnames.py   |   python3 scripts/gen-asnames.py --selftest
"""
import csv, gzip, io, os, sys, urllib.request

SRC = "https://raw.githubusercontent.com/ipverse/asn-info/89c61a9a4a4ff6402ab8d6c27a395ede0a3e8689/as.csv"
OUT = os.path.join(os.path.dirname(__file__), "..", "internal", "summary", "asnames.csv.gz")

def build(rows):
    out = {}
    for r in rows:
        asn, name = (r.get("asn") or "").strip(), (r.get("handle") or "").strip()
        if asn.isdigit() and name and "," not in name:
            out[int(asn)] = name
    return "".join(f"{a},{n}\n" for a, n in sorted(out.items()))

def selftest():
    rows = [{"asn": "13335", "handle": "CLOUDFLARENET"}, {"asn": "x", "handle": "BAD"},
            {"asn": "2", "handle": ""}, {"asn": "1", "handle": "LVLT-1"}]
    assert build(rows) == "1,LVLT-1\n13335,CLOUDFLARENET\n", build(rows)
    print("selftest ok")

if __name__ == "__main__":
    if sys.argv[1:] == ["--selftest"]:
        selftest()
        sys.exit()
    with urllib.request.urlopen(SRC) as f:
        data = build(csv.DictReader(io.TextIOWrapper(f, encoding="utf-8"))).encode()
    with open(OUT, "wb") as f:
        f.write(gzip.compress(data, compresslevel=9, mtime=0))
    print(f"wrote {OUT}: {len(data)} bytes raw")
