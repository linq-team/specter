#!/usr/bin/env python3
"""Render the README's OpenSSF Scorecard and latest release badges as SVG files in OUT_DIR.

The Badges workflow pushes them to the badges branch and the README loads them from there, so a page view
never waits on a badge service: GitHub's image proxy shows a badge that answers slowly as a broken image.
The markup, text widths and colors follow the shields.io flat style.
Usage: GITHUB_REPOSITORY=owner/repo python3 scripts/gen-badges.py OUT_DIR   |   python3 scripts/gen-badges.py --selftest
"""
import html, json, math, os, re, sys, urllib.request

# Verdana 11px advance widths, from the table shields.io measures text with (the anafanafo package).
WIDTH = {c: w for chars, w in [
    ("0123456789", 6.99), ("bdgpq", 6.85), ("hnu", 6.96), ("kvxy", 6.51), ("cs", 5.73), ("f ", 3.87),
    ("il", 3.02), ("a", 6.61), ("e", 6.55), ("j", 3.79), ("m", 10.7), ("o", 6.68), ("r", 4.69), ("t", 4.33),
    ("w", 9.0), ("z", 5.78), (".", 4.0), ("-", 5.0)] for c in chars}

def get(url):
    req = urllib.request.Request(url)
    if url.startswith("https://api.github.com/") and os.environ.get("GITHUB_TOKEN"):
        req.add_header("Authorization", "Bearer " + os.environ["GITHUB_TOKEN"])
    with urllib.request.urlopen(req, timeout=30) as r:
        return json.load(r)

def text_width(s):
    # shortcut: characters outside WIDTH (capitals, symbols) count as 7px; extend it if a label needs them.
    w = math.floor(sum(WIDTH.get(c, 7.0) for c in s))
    return w if w % 2 else w + 1  # odd, as shields.io does, to keep the text on the pixel grid

def svg(label, message, color):
    lw, mw = text_width(label), text_width(message)
    width, title = lw + mw + 20, html.escape(f"{label}: {message}")

    def text(x, w, s):
        s, n = html.escape(s), w * 10
        return (f'<g transform="scale(.1)"><g aria-hidden="true" fill="#010101">'
                f'<text x="{x}" y="150" fill-opacity=".8" filter="url(#blur)" textLength="{n}">{s}</text>'
                f'<text x="{x}" y="150" fill-opacity=".3" textLength="{n}">{s}</text></g>'
                f'<text x="{x}" y="140" textLength="{n}">{s}</text></g>')

    return (f'<svg xmlns="http://www.w3.org/2000/svg" width="{width}" height="20" role="img" aria-label="{title}">'
            f'<title>{title}</title><filter id="blur"><feGaussianBlur stdDeviation="16"/></filter>'
            f'<linearGradient id="s" x2="0" y2="100%"><stop offset="0" stop-color="#bbb" stop-opacity=".1"/>'
            f'<stop offset="1" stop-opacity=".1"/></linearGradient><clipPath id="r">'
            f'<rect width="{width}" height="20" rx="3"/></clipPath><g clip-path="url(#r)">'
            f'<rect width="{lw + 10}" height="20" fill="#555"/><rect x="{lw + 10}" width="{mw + 10}" height="20" '
            f'fill="{color}"/><rect width="{width}" height="20" fill="url(#s)"/></g><g fill="#fff" '
            f'text-anchor="middle" font-family="Verdana,Geneva,DejaVu Sans,sans-serif" '
            f'text-rendering="geometricPrecision" font-size="110">'
            f'{text(60 + lw * 5, lw, label)}{text((lw + 14) * 10 + mw * 5, mw, message)}</g></svg>')

def score_color(score):  # the shields.io ossf-scorecard scale
    for below, color in [(2, "#dd4343"), (5, "#d8b800"), (8, "#95991a"), (10, "#67ac09")]:
        if score < below:
            return color
    return "#4b0"

def version_color(tag):  # shields.io: 0.x and pre-releases orange, the rest blue
    unstable = tag.removeprefix("v").startswith("0") or re.search("alpha|beta|snapshot|dev|pre|rc|scm|cvs", tag, re.I)
    return "#ea7233" if unstable else "#007ec6"

def selftest():
    # What img.shields.io rendered on 2026-12-07 for the same text.
    for s, w in [("openssf scorecard", 99), ("release", 39), ("7.4", 17), ("10", 13), ("v0.1.3", 35), ("v12.34.56", 57)]:
        assert text_width(s) == w, (s, text_width(s), w)
    b = svg("release", "v0.1.3", "#ea7233")
    for part in ['width="94"', '<rect width="49"', '<rect x="49" width="45"', 'x="255" y="140" textLength="390"',
                 'x="705" y="140" textLength="350"', 'aria-label="release: v0.1.3"']:
        assert part in b, (part, b)
    assert "a&lt;b&amp;c" in svg("x", "a<b&c", "#555")
    assert [score_color(s) for s in (0, 1.9, 2, 7.4, 8, 9.9, 10)] == \
        ["#dd4343", "#dd4343", "#d8b800", "#95991a", "#67ac09", "#67ac09", "#4b0"]
    assert [version_color(t) for t in ("v0.1.3", "0.2.0", "v1.2.0", "v1.0.0-rc.1", "v10.0.0")] == \
        ["#ea7233", "#ea7233", "#007ec6", "#ea7233", "#007ec6"]
    print("selftest ok")

if __name__ == "__main__":
    if sys.argv[1:] == ["--selftest"]:
        selftest()
        sys.exit(0)
    if len(sys.argv) != 2:
        sys.exit(__doc__)
    repo = os.environ["GITHUB_REPOSITORY"]
    score = get(f"https://api.scorecard.dev/projects/github.com/{repo}")["score"]
    if not isinstance(score, (int, float)) or not 0 <= score <= 10:
        sys.exit(f"unexpected Scorecard score {score!r}")
    tag = get(f"https://api.github.com/repos/{repo}/releases/latest")["tag_name"]
    os.makedirs(sys.argv[1], exist_ok=True)
    for name, label, message, color in [("scorecard", "openssf scorecard", f"{score:g}", score_color(score)),
                                        ("release", "release", tag, version_color(tag))]:
        with open(os.path.join(sys.argv[1], name + ".svg"), "w") as f:
            f.write(svg(label, message, color))
        print(f"{name}.svg  {label}: {message}")
