#!/usr/bin/env python3
"""Write web/colos.json: IATA code -> [lon, lat] for large and medium airports.

Cloudflare's EdgeColoCode is an IATA code. Source: OurAirports (public domain), pinned commit.
Usage: python3 scripts/gen-colos.py   |   python3 scripts/gen-colos.py --selftest
"""
import csv, io, json, sys, urllib.request

SRC = "https://raw.githubusercontent.com/davidmegginson/ourairports-data/132fc8c3471c96cfffe3ece8a89f9f252f670243/airports.csv"

def build(rows):
    out = {}
    for r in rows:
        code = (r.get("iata_code") or "").strip().upper()
        if len(code) == 3 and r.get("type") in ("large_airport", "medium_airport") and code not in out:
            out[code] = [round(float(r["longitude_deg"]), 3), round(float(r["latitude_deg"]), 3)]
    return out

def selftest():
    rows = [
        {"iata_code": "atl", "type": "large_airport", "longitude_deg": "-84.4277", "latitude_deg": "33.6367"},
        {"iata_code": "", "type": "large_airport", "longitude_deg": "1", "latitude_deg": "1"},
        {"iata_code": "XXX", "type": "heliport", "longitude_deg": "1", "latitude_deg": "1"},
    ]
    assert build(rows) == {"ATL": [-84.428, 33.637]}, build(rows)
    print("selftest ok")

if __name__ == "__main__":
    if sys.argv[1:] == ["--selftest"]:
        selftest()
        sys.exit(0)
    rows = csv.DictReader(io.StringIO(urllib.request.urlopen(SRC).read().decode()))
    colos = build(rows)
    assert abs(colos["ATL"][1] - 33.6) < 0.2 and "LHR" in colos and "GRU" in colos, "sanity check failed"
    with open("web/colos.json", "w") as f:
        json.dump(colos, f, separators=(",", ":"), sort_keys=True)
    print(f"wrote {len(colos)} codes to web/colos.json")
