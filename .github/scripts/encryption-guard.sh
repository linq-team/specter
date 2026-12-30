#!/usr/bin/env bash
# encryption-guard: flags a change that ADDS a plaintext or unverified
# network/storage pattern. Only lines added relative to the base are inspected,
# so existing code never blocks a merge.
#
# Usage: ENCRYPTION_GUARD_MODE=report|enforce|off .github/scripts/encryption-guard.sh [base-ref]
#   report   (default) prints findings and GitHub warning annotations, always exits 0
#   enforce  the same findings as errors, exits 1
#   off      scans nothing, exits 0 (kill switch)
# In CI the mode comes from the repository variable ENCRYPTION_GUARD_MODE.
# Exit:  0 clean or report-only, 1 findings in enforce mode, 2 usage or allowlist error.
#
# Skipped: this guard's own files, docs (markdown), lockfiles, anything matched
# by .github/encryption-guard-allow.txt, and URLs whose host is localhost,
# 127.0.0.1, [::1], *.localhost or *.test.
set -euo pipefail

BASE="${1:-origin/main}"
MODE="${ENCRYPTION_GUARD_MODE:-report}"
ALLOW=".github/encryption-guard-allow.txt"
case "$MODE" in
  off) echo "encryption-guard: mode off, nothing scanned"; exit 0 ;;
  report|enforce) ;;
  *) echo "encryption-guard: ENCRYPTION_GUARD_MODE must be report, enforce or off (got '$MODE')" >&2; exit 2 ;;
esac
cd "$(git rev-parse --show-toplevel)"
git merge-base "$BASE" HEAD >/dev/null 2>&1 || {
  echo "encryption-guard: cannot diff against '$BASE' (missing ref or shallow clone)" >&2
  exit 2
}

# One rule per line: <name> <regex>. Lines are lowercased before matching, so
# every regex is lowercase. KV stands for the gap between a setting name and its
# value (optional quotes, ':' or '=', optional quote). HOST is the first
# character of a host, including templated and IPv6 hosts. "local-url" is not a
# rule: it is the pattern removed from a line before the rules run. Its last
# group is the character after the URL, so localhost.example.com is not local.
read -r -d '' RULES <<'EOF' || true
plain-http        (^|[^a-z])(http|ws)://HOST
plain-redis       (^|[^a-z])redis://HOST
plain-nats        (^|[^a-z])nats://HOST
pg-sslmode        sslmodeKV(disable|allow|prefer|require)|sslacceptKVaccept_invalid
tls-off           (^|[^a-z])(ssl|tls)(_?enabled)?KV(false|off|disabled?)([^a-z]|$)
tls-verify-off    (rejectunauthorized|(ssl|tls)_?verify|(^|[^a-z_])verify(_ssl|_tls|_peer|_certs?)?)KVfalse|(insecureskipverify|insecure_skip_verify|(^|[^a-z])insecure)KVtrue|node_tls_reject_unauthorizedKV0|(curl|wget) (.* )?(-k|--insecure|--no-check-certificate)( |$)
grpc-insecure     createinsecure|insecure\.newcredentials|withinsecure\(|insecure_channel
lb-http-listener  applicationprotocol\.http([^s]|$)|(^|[^a-z])protocolKVhttp([^a-z]|$)
storage-plain     (encrypted|encryption_?enabled|server_?side_?encryption|enforce_?ssl)KVfalse|encryption\.unencrypted
local-url         [a-z][a-z0-9+.-]*://([^/@ "']*@)?(localhost|127\.0\.0\.1|\[::1\]|[a-z0-9.-]+\.(localhost|test))(:[0-9]+)?([/?#][^ "'<>)]*)?($|[^a-z0-9.-])
EOF

git -c core.quotePath=false diff --no-color --no-ext-diff --no-textconv --unified=0 \
  --src-prefix=a/ --dst-prefix=b/ "$BASE...HEAD" |
  RULES="$RULES" awk -v allow="$ALLOW" -v base="$BASE" -v gha="${GITHUB_ACTIONS:-}" -v mode="$MODE" '
function glob2re(g,    i, c, re) { # path glob with * and ? only
  re = "^"
  for (i = 1; i <= length(g); i++) {
    c = substr(g, i, 1)
    if (c == "*") re = re ".*"
    else if (c == "?") re = re "."
    else if (index(".+()[]{}^$|\\", c)) re = re "\\" c
    else re = re c
  }
  return re "$"
}
function skipped(f) { # guard files, docs, lockfiles
  return f ~ /^\.github\/(scripts\/encryption-guard\.sh|workflows\/encryption-guard\.yml|encryption-guard-allow\.txt)$/ ||
    f ~ /\.(md|mdx|rst)$/ || f ~ /(^|\/)docs\// || f ~ /(package-lock\.json|pnpm-lock\.yaml|\.lock)$/
}
function allowed(f, l,    i) {
  for (i = 1; i <= allows; i++)
    if (f ~ aglob[i] && (apat[i] == "" || l ~ apat[i])) return 1
  return 0
}
BEGIN {
  kv = "[\"\047 ]*[:=] *[\"\047]?"
  host = "[a-z0-9[${<%]"
  count = split(ENVIRON["RULES"], rows, "\n")
  for (i = 1; i <= count; i++) {
    cut = index(rows[i], " ")
    if (cut == 0) continue
    re = substr(rows[i], cut); sub(/^ +/, "", re); gsub(/KV/, kv, re); gsub(/HOST/, host, re)
    if (substr(rows[i], 1, cut - 1) == "local-url") localurl = re
    else { name[++rules] = substr(rows[i], 1, cut - 1); regex[rules] = re }
  }
  # Allowlist: "<path glob>  # reason" or "<path glob>:<regex>  # reason".
  while ((getline raw < allow) > 0) {
    entry = raw; sub(/#.*/, "", entry); gsub(/^[ \t]+|[ \t]+$/, "", entry)
    if (entry == "") continue
    reason = index(raw, "#") ? substr(raw, index(raw, "#") + 1) : ""; gsub(/[ \t]/, "", reason)
    if (reason == "") {
      print "encryption-guard: " allow " entry \"" entry "\" needs a reason: <entry>  # why" > "/dev/stderr"
      bad = 1
    }
    cut = index(entry, ":")
    aglob[++allows] = glob2re(cut ? substr(entry, 1, cut - 1) : entry)
    apat[allows] = cut ? tolower(substr(entry, cut + 1)) : ""
  }
}
/^diff --git /       { header = 1; next }
header && /^\+\+\+ / { file = ($2 == "/dev/null") ? "" : substr($0, 7); skip = skipped(file); next }
/^@@ /               { header = 0; split($3, part, ","); n = substr(part[1], 2) + 0; next }
header || !/^\+/     { next }
{
  lineno = n++
  text = substr($0, 2); line = text
  gsub(/(^|[ \t])-K/, " --config", line) # curl -K reads a config file; lowercased it would look like -k
  line = tolower(line)
  if (file == "" || skip || allowed(file, line)) next
  gsub(localurl, " ", line)
  for (i = 1; i <= rules; i++) {
    if (line !~ regex[i]) continue
    hits++
    print file ":" lineno ": [" name[i] "] " substr(text, 1, 200)
    if (gha != "") print "::" (mode == "enforce" ? "error" : "warning") " file=" file ",line=" lineno ",title=encryption-guard::" name[i] ": added line is plaintext or unverified"
    break
  }
}
END {
  if (bad) exit 2
  if (hits) {
    print "encryption-guard: " hits " added line(s) match a plaintext or unverified pattern."
    print "Fix the line, or add a justified entry (with a reason) to " allow "."
    if (mode == "enforce") exit 1
    print "encryption-guard: report-only mode, not failing the check (set the repository variable ENCRYPTION_GUARD_MODE=enforce to block)."
    exit 0
  }
  print "encryption-guard: no plaintext or unverified patterns in added lines (base " base ")"
}'
