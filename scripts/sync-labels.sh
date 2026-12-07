#!/usr/bin/env bash
# Create or update the repo labels from .github/labels.yml. Safe to rerun.
# Usage: scripts/sync-labels.sh [owner/repo]   (DRY_RUN=1 prints the commands instead)
# Needs gh, logged in with admin or maintain access. Labels not in the file are left alone.
set -euo pipefail

repo=${1:-linq-team/specter}
file="$(dirname "$0")/../.github/labels.yml"

# shortcut: reads only the flat "- name / color / description" layout of labels.yml, use yq if it grows nesting
sync() {
  [ -n "${name:-}" ] || return 0
  if [ "${DRY_RUN:-}" = 1 ]; then
    printf 'gh label create %q --repo %q --color %q --description %q --force\n' "$name" "$repo" "$color" "$desc"
  else
    gh label create "$name" --repo "$repo" --color "$color" --description "$desc" --force
  fi
  name=""
}

name="" color="" desc=""
while IFS= read -r line || [ -n "$line" ]; do
  case "$line" in
    "- name: "*) sync; name=${line#- name: } ;;
    "  color: "*) color=${line#  color: } ;;
    "  description: "*) desc=${line#  description: } ;;
  esac
done < "$file"
sync
