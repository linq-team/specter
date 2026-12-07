#!/usr/bin/env python3
"""Fail when a version pin that Dependabot cannot update is behind the newest stable release.

Dependabot covers Go modules, images, actions, e2e npm packages and Terraform providers; PINS lists the rest.
A release younger than the 7-day Dependabot cooldown is reported but does not fail.
Usage: python3 scripts/check-pins.py   |   python3 scripts/check-pins.py --selftest
"""
import datetime, functools, json, os, re, sys, urllib.request

COOLDOWN_DAYS = 7

def get(url):
    req = urllib.request.Request(url)
    if url.startswith("https://api.github.com/") and os.environ.get("GITHUB_TOKEN"):
        req.add_header("Authorization", "Bearer " + os.environ["GITHUB_TOKEN"])
    with urllib.request.urlopen(req, timeout=30) as r:
        return json.load(r)

# Each source returns (newest stable version, release time as ISO 8601 or None for no cooldown).
@functools.cache
def goproxy(module):
    d = get(f"https://proxy.golang.org/{module}/@latest")
    return d["Version"], d["Time"]

@functools.cache
def github(repo):
    d = get(f"https://api.github.com/repos/{repo}/releases/latest")
    return d["tag_name"], d["published_at"]

def npm(pkg):
    d = get(f"https://registry.npmjs.org/{pkg}")
    v = d["dist-tags"]["latest"]
    return v, d["time"][v]

def go():
    return get("https://go.dev/dl/?mode=json")[0]["version"].removeprefix("go"), None  # security releases

def node_major():
    stable = [r for r in get("https://nodejs.org/dist/index.json") if "-" not in r["version"]]
    major = stable[0]["version"].split(".")[0]
    return major, min(r["date"] for r in stable if r["version"].startswith(major + "."))

PINS = [  # (name, file, regex whose one group is the pinned version, newest version)
    ("Go", "go.mod", r"^go (\S+)$", go),
    ("golangci-lint", "Makefile", r"^GOLANGCI_LINT_VERSION := v(\S+)$", lambda: goproxy("github.com/golangci/golangci-lint/v2")),
    ("govulncheck", "Makefile", r"^GOVULNCHECK_VERSION := v(\S+)$", lambda: goproxy("golang.org/x/vuln")),
    ("kubeconform", "Makefile", r"^KUBECONFORM_VERSION := v(\S+)$", lambda: goproxy("github.com/yannh/kubeconform")),
    ("actionlint", "Makefile", r"^ACTIONLINT_VERSION := v(\S+)$", lambda: goproxy("github.com/rhysd/actionlint")),
    ("Helm", ".github/workflows/ci.yml", r"setup-helm@.*\n\s+with: \{ version: v(\S+) \}", lambda: goproxy("helm.sh/helm/v4")),
    ("Helm", ".github/workflows/release.yml", r"setup-helm@.*\n\s+with: \{ version: v(\S+) \}", lambda: goproxy("helm.sh/helm/v4")),
    ("Node", ".github/workflows/ci.yml", r"node-version: (\d+),", node_major),
    ("zizmor", ".github/workflows/ci.yml", r"zizmor-action@.*\n\s+with: \{ version: (\S+),", lambda: github("zizmorcore/zizmor")),
    ("zizmor (local)", ".github/workflows/ci.yml", r"uvx zizmor==(\S+) ", lambda: github("zizmorcore/zizmor")),
    ("MapLibre", "scripts/vendor-maplibre.sh", r'^VERSION="(\S+)"$', lambda: npm("maplibre-gl")),
    ("tflint ruleset", "examples/terraform/cloudflare/.tflint.hcl", r'version = "(\S+)"',
     lambda: github("terraform-linters/tflint-ruleset-terraform")),
    ("Vector", "examples/vector/README.md", r"timberio/vector:(\S+)-debian", lambda: github("vectordotdev/vector")),
]

def pinned(text, pattern):
    found = set(re.findall(pattern, text, re.M))
    if len(found) != 1:
        raise ValueError(f"want one version for {pattern!r}, found {sorted(found)}")
    return found.pop()

def age_days(when, now):
    if when is None:
        return None
    t = datetime.datetime.fromisoformat(when.replace("Z", "+00:00"))
    return (now - t.replace(tzinfo=t.tzinfo or datetime.timezone.utc)).days

def selftest():
    assert pinned("a v1\nb v1", r"v(\d)") == "1"
    for text in ("a v1\nb v2", "none"):
        try:
            pinned(text, r"v(\d)")
            raise AssertionError(text)
        except ValueError:
            pass
    now = datetime.datetime(2026, 12, 8, tzinfo=datetime.timezone.utc)
    assert age_days("2026-12-01T12:00:00Z", now) == 6 and age_days("2026-12-01", now) == 7
    assert age_days(None, now) is None
    for name, path, pattern, _ in PINS:  # every pin still matches, so a reworded line fails here, not next week
        with open(path) as f:
            pinned(f.read(), pattern)
    print("selftest ok")

if __name__ == "__main__":
    if sys.argv[1:] == ["--selftest"]:
        selftest()
        sys.exit(0)
    now, behind = datetime.datetime.now(datetime.timezone.utc), 0
    for name, path, pattern, newest in PINS:
        with open(path) as f:
            have = pinned(f.read(), pattern)
        want, when = newest()
        want, age = want.removeprefix("v"), age_days(when, now)
        if have == want:
            print(f"ok        {name} {have} ({path})")
        elif age is not None and age < COOLDOWN_DAYS:
            print(f"cooldown  {name} {have} -> {want}, released {age}d ago ({path})")
        else:
            behind += 1
            print(f"BEHIND    {name} {have} -> {want} ({path})")
    sys.exit(1 if behind else 0)
