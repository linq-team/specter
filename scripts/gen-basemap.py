#!/usr/bin/env python3
"""Write web/world.json: Natural Earth 1:50m country outlines, geometry only.

Source: Natural Earth (public domain), pinned commit. Coordinates rounded to 2
decimals (about 1 km), repeated points dropped, then each ring simplified with
Douglas-Peucker at TOLERANCE degrees (about one pixel at the World and US
views; slightly angular at max zoom 6). --tolerance 0.02 is near lossless at zoom 6 but ~800 KB.
Usage: python3 scripts/gen-basemap.py [--tolerance DEG]   |   python3 scripts/gen-basemap.py --selftest
"""
import json, sys, urllib.request

SRC = ("https://raw.githubusercontent.com/nvkelso/natural-earth-vector/"
       "ca96624a56bd078437bca8184e78163e5039ad19/geojson/ne_50m_admin_0_countries.geojson")
TOLERANCE = 0.02

def simplify(ring, tol):
    """Douglas-Peucker on one closed ring; tiny rings that would collapse are kept as is."""
    pts = [ring[0]]
    for p in ring[1:]:
        if p != pts[-1]:
            pts.append(p)
    if tol <= 0 or len(pts) <= 4:
        return pts
    keep = {0, len(pts) - 1}
    stack = [(0, len(pts) - 1)]
    while stack:  # iterative: rings run to thousands of points
        a, b = stack.pop()
        (ax, ay), (bx, by) = pts[a], pts[b]
        dx, dy = bx - ax, by - ay
        norm = (dx * dx + dy * dy) ** 0.5
        far, best = 0.0, -1
        for i in range(a + 1, b):
            px, py = pts[i]
            d = abs(dy * (px - ax) - dx * (py - ay)) / norm if norm else ((px - ax) ** 2 + (py - ay) ** 2) ** 0.5
            if d > far:
                far, best = d, i
        if far > tol:
            keep.add(best)
            stack += [(a, best), (best, b)]
    out = [pts[i] for i in sorted(keep)]
    return out if len(out) >= 4 else pts

def rings(c, tol):
    if isinstance(c[0][0], list):
        return [rings(x, tol) for x in c]
    return simplify([[round(x, 2), round(y, 2)] for x, y in c], tol)

def build(fc, tol=TOLERANCE):
    return {"type": "FeatureCollection", "features": [
        {"type": "Feature", "properties": {}, "geometry": {"type": f["geometry"]["type"], "coordinates": rings(f["geometry"]["coordinates"], tol)}}
        for f in fc["features"] if f.get("geometry")
    ]}

def selftest():
    fc = {"features": [
        {"properties": {"NAME": "X"}, "geometry": {"type": "Polygon", "coordinates": [[[1.234, 5.678], [2.0, 3.0], [3.0, 3.0], [1.234, 5.678]]]}},
        {"properties": {}, "geometry": None},
    ]}
    out = build(fc)
    assert len(out["features"]) == 1 and out["features"][0]["properties"] == {}, out
    assert out["features"][0]["geometry"]["coordinates"][0][0] == [1.23, 5.68], out
    # A straight edge with a near-duplicate and a 0.001-degree wiggle collapses to its corners.
    sq = [[0, 0], [0.5, 0.001], [0.501, 0.001], [1, 0], [1, 1], [0, 1], [0, 0]]
    assert simplify(sq, 0.02) == [[0, 0], [1, 0], [1, 1], [0, 1], [0, 0]], simplify(sq, 0.02)
    assert simplify(sq, 0) == sq
    tri = [[0, 0], [0.01, 0], [0, 0.01], [0, 0]]  # would collapse below 4 points: kept
    assert simplify(tri, 0.02) == tri
    mp = build({"features": [{"geometry": {"type": "MultiPolygon", "coordinates": [[sq], [tri]]}}]})
    assert mp["features"][0]["geometry"]["coordinates"] == [[simplify(sq, TOLERANCE)], [tri]], mp
    print("selftest ok")

if __name__ == "__main__":
    args = sys.argv[1:]
    if args == ["--selftest"]:
        selftest()
        sys.exit(0)
    tol = float(args[1]) if args[:1] == ["--tolerance"] else TOLERANCE
    out = build(json.load(urllib.request.urlopen(SRC)), tol)
    assert len(out["features"]) > 200, "sanity check failed"
    with open("web/world.json", "w") as f:
        json.dump(out, f, separators=(",", ":"))
    print(f"wrote {len(out['features'])} countries to web/world.json (tolerance {tol})")
