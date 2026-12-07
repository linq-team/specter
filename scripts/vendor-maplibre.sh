#!/usr/bin/env bash
# Vendors a pinned, integrity-checked MapLibre build into web/vendor/maplibre.
set -euo pipefail
VERSION="6.21.0"
INTEGRITY="sha512-mjMFzw99R1kvuWo3xj6XKcFFbVpwTPhO7g2TeyJyT5DdM1E6zKIC/uWG17WpXO6dnRFZ/3un9k44+KtDNjD2Hw=="
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
(cd "$tmp" && npm pack "maplibre-gl@${VERSION}" >/dev/null)
got="sha512-$(openssl dgst -sha512 -binary "$tmp/maplibre-gl-${VERSION}.tgz" | openssl base64 -A)"
[ "$got" = "$INTEGRITY" ] || { echo "integrity mismatch: $got" >&2; exit 1; }
tar xzf "$tmp/maplibre-gl-${VERSION}.tgz" -C "$tmp"
rm -rf web/vendor/maplibre && mkdir -p web/vendor/maplibre
cp "$tmp/package/dist/maplibre-gl.mjs" "$tmp/package/dist/maplibre-gl-worker.mjs" "$tmp/package/dist/maplibre-gl.css" "$tmp/package/LICENSE.txt" web/vendor/maplibre/
echo "$VERSION" > web/vendor/maplibre/VERSION
