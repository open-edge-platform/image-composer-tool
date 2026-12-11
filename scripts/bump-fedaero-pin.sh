#!/usr/bin/env bash
# Re-pin the Fed Aero OEP Installer package lists to an edge-ai-libraries
# commit: rewrites the commit and the SHA-256 of every list in
# image-templates/oep-installer.pin. The templates name their list there
# and need no edit.
#
# Usage:
#   scripts/bump-fedaero-pin.sh [--ref NAME] [--dry-run] [COMMIT]
#
#   COMMIT      full 40-char edge-ai-libraries commit to pin to. When omitted,
#               the commit that --ref names upstream is used.
#   --ref       upstream tag or branch to resolve to a commit (default:
#               ICT_LATEST, the tag the Fed Aero team moves on each release).
#               A tag wins over a branch of the same name.
#   --dry-run   print the old and new values without editing the pin file
#
# Behind a proxy, export HTTPS_PROXY first.
set -euo pipefail

REPO_URL="https://github.com/open-edge-platform/edge-ai-libraries"
PIN_FILE="image-templates/oep-installer.pin"
REF="ICT_LATEST"
DRY_RUN=0
COMMIT=""

while [ $# -gt 0 ]; do
  case "$1" in
    --ref)     REF="${2:?--ref needs a value}"; shift 2 ;;
    --dry-run) DRY_RUN=1; shift ;;
    -h|--help) sed -n '2,/^set -euo/{/^set -euo/!p}' "$0"; exit 0 ;;
    -*)        echo "unknown option: $1" >&2; exit 2 ;;
    *)         COMMIT="$1"; shift ;;
  esac
done

cd "$(git rev-parse --show-toplevel)"
[ -f "$PIN_FILE" ] || { echo "$PIN_FILE not found" >&2; exit 1; }

# resolve_ref prints "tag SHA" or "branch SHA" for the upstream ref $1. A tag wins
# over a branch of the same name, and an annotated tag gives the commit it points
# to, not the tag object. It returns 2 when the refs cannot be read and 1 when $1
# is neither a tag nor a branch.
resolve_ref() {
  local out sha
  out=$(git ls-remote "$REPO_URL" "refs/tags/$1" "refs/tags/$1^{}" "refs/heads/$1") || return 2
  sha=$(awk -v r="refs/tags/$1^{}" '$2 == r {print $1}' <<<"$out")
  [ -n "$sha" ] || sha=$(awk -v r="refs/tags/$1" '$2 == r {print $1}' <<<"$out")
  if [ -n "$sha" ]; then echo "tag $sha"; return 0; fi
  sha=$(awk -v r="refs/heads/$1" '$2 == r {print $1}' <<<"$out")
  [ -n "$sha" ] || return 1
  echo "branch $sha"
}

if [ -z "$COMMIT" ]; then
  [[ "$REF" =~ ^[A-Za-z0-9._/-]+$ ]] ||
    { echo "--ref must be a tag or branch name (letters, digits, '.', '_', '/' and '-')" >&2; exit 2; }
  rc=0
  RESOLVED=$(resolve_ref "$REF") || rc=$?
  case "$rc" in
    0) ;;
    2) echo "could not read the refs of $REPO_URL" >&2; exit 1 ;;
    *) echo "$REF is not a tag or branch of $REPO_URL (pass a COMMIT, or --ref NAME)" >&2; exit 1 ;;
  esac
  COMMIT=${RESOLVED#* }
  echo "Using $REF (${RESOLVED%% *}): $COMMIT"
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
