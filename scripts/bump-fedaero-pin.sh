#!/usr/bin/env bash
# Re-pin the Fed Aero OEP Installer package lists to an edge-ai-libraries
# commit: rewrites the commit and the SHA-256 of every list in
# image-templates/oep-installer.pin. The templates name their list there
# and need no edit.
#
# Usage:
#   scripts/bump-fedaero-pin.sh [--branch NAME] [--dry-run] [COMMIT]
#
#   COMMIT      full 40-char edge-ai-libraries commit to pin to. When omitted,
#               the tip of the upstream release branch is used.
#   --branch    upstream branch to read the tip from (default: release-2026.3.0)
#   --dry-run   print the old and new values without editing the pin file
#
# Behind a proxy, export HTTPS_PROXY first.
set -euo pipefail

REPO_URL="https://github.com/open-edge-platform/edge-ai-libraries"
PIN_FILE="image-templates/oep-installer.pin"
BRANCH="release-2026.3.0"
DRY_RUN=0
COMMIT=""

while [ $# -gt 0 ]; do
  case "$1" in
    --branch)  BRANCH="${2:?--branch needs a value}"; shift 2 ;;
    --dry-run) DRY_RUN=1; shift ;;
    -h|--help) sed -n '2,15p' "$0"; exit 0 ;;
    -*)        echo "unknown option: $1" >&2; exit 2 ;;
    *)         COMMIT="$1"; shift ;;
  esac
done

cd "$(git rev-parse --show-toplevel)"
[ -f "$PIN_FILE" ] || { echo "$PIN_FILE not found" >&2; exit 1; }

if [ -z "$COMMIT" ]; then
  COMMIT=$(git ls-remote "$REPO_URL" "refs/heads/$BRANCH" | cut -f1)
  [ -n "$COMMIT" ] || { echo "branch $BRANCH not found upstream" >&2; exit 1; }
  echo "Using the tip of $BRANCH: $COMMIT"
fi
[[ "$COMMIT" =~ ^[0-9a-f]{40}$ ]] || { echo "COMMIT must be a full 40-char lowercase hex SHA" >&2; exit 2; }

field() { sed -n "s/^$1: //p" "$PIN_FILE"; }
REPOSITORY=$(field repository)
DIRECTORY=$(field directory)
OLD_COMMIT=$(field commit)
[ -n "$REPOSITORY" ] && [ -n "$DIRECTORY" ] && [ -n "$OLD_COMMIT" ] ||
  { echo "$PIN_FILE must set repository, commit and directory" >&2; exit 1; }

# Every line under "lists:" must be a plain "  name: sha256" entry. Anything else
# (a quoted or commented digest, a short digest) is rejected before the pin file
# changes, so a list is never left with its old digest while the commit moves.
mapfile -t ENTRIES < <(awk '/^lists:[[:space:]]*$/ {in_lists=1; next}
  in_lists && /^[^[:space:]#]/ {in_lists=0}
  in_lists && /^[[:space:]]+[^[:space:]#]/ {print}' "$PIN_FILE")
NAMES=()
for entry in "${ENTRIES[@]}"; do
  [[ "$entry" =~ ^\ \ ([A-Za-z0-9][A-Za-z0-9_.-]*):\ [0-9a-fA-F]{64}$ ]] ||
    { echo "$PIN_FILE: unsupported lists entry (expected '  name: <64 hex digits>'): $entry" >&2; exit 1; }
  NAMES+=("${BASH_REMATCH[1]}")
done
[ "${#NAMES[@]}" -gt 0 ] || { echo "no lists found in $PIN_FILE" >&2; exit 1; }

WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT

# Download and hash everything first, so a failure leaves the pin file untouched.
declare -A NEW_SUM
printf 'commit: %s -> %s\n\n' "${OLD_COMMIT:0:8}" "${COMMIT:0:8}"
printf '%-58s %s\n' LIST "OLD-SHA256 -> NEW-SHA256"
for name in "${NAMES[@]}"; do
  url="$REPOSITORY/$COMMIT/$DIRECTORY/sbom-$name.yaml"
  curl -fsSL --retry 3 -o "$WORK/list" "$url" || { echo "download failed: $url" >&2; exit 1; }
  NEW_SUM[$name]=$(sha256sum "$WORK/list" | cut -d' ' -f1)
  old_sum=$(sed -n "s/^  ${name//./\\.}: //p" "$PIN_FILE")
  printf '%-58s %s -> %s\n' "$name" "${old_sum:0:8}" "${NEW_SUM[$name]:0:8}"
done

if [ "$DRY_RUN" -eq 1 ]; then
  echo "Dry run: $PIN_FILE not changed."
  exit 0
fi

sed -i "s/^commit: .*/commit: $COMMIT/" "$PIN_FILE"
for name in "${NAMES[@]}"; do
  sed -i "s/^  ${name//./\\.}: .*/  $name: ${NEW_SUM[$name]}/" "$PIN_FILE"
done
echo "Updated $PIN_FILE to $COMMIT (${#NAMES[@]} lists)."
echo "Next: run 'image-composer-tool validate --merged <template>' on a Fed Aero template."
