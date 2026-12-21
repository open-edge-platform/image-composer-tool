#!/usr/bin/env bash
# Re-pin the Fed Aero OEP Installer blueprint templates to an edge-ai-libraries
# commit: rewrites the commit in each template's sbomUrl and refreshes its
# sbomSha256 from the file downloaded at that commit.
#
# Usage:
#   scripts/bump-fedaero-pin.sh [--ref NAME] [--dry-run] [COMMIT]
#
#   COMMIT      full 40-char edge-ai-libraries commit to pin to. When omitted,
#               the commit that --ref names upstream is used.
#   --ref       upstream tag or branch to resolve to a commit (default:
#               ICT_LATEST, the tag the Fed Aero team moves on each release).
#               A tag wins over a branch of the same name.
#   --dry-run   print the old and new values without editing any template
#
# Behind a proxy, export HTTPS_PROXY first.
set -euo pipefail

REPO_URL="https://github.com/open-edge-platform/edge-ai-libraries"
RAW_PREFIX="https://raw.githubusercontent.com/open-edge-platform/edge-ai-libraries"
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
[[ "$COMMIT" =~ ^[0-9a-f]{40}$ ]] || { echo "COMMIT must be a full 40-char hex SHA" >&2; exit 2; }

# grep exits 1 when nothing matches and 2 on an error (such as an unreadable
# directory) even when it printed some matches, so a failure must stop the run
# before it updates only part of the set.
rc=0
FOUND=$(grep -rl --include='*.yml' "^    sbomUrl: ${RAW_PREFIX}/" image-templates) || rc=$?
[ "$rc" -le 1 ] || { echo "listing the templates under image-templates failed (grep exit $rc)" >&2; exit 1; }
[ -n "$FOUND" ] || { echo "no templates pinned to edge-ai-libraries found" >&2; exit 1; }
mapfile -t TEMPLATES < <(sort <<<"$FOUND")

WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT

# Download and hash everything first, so a failure leaves every template untouched.
declare -A NEW_URL NEW_SUM
printf '%-95s %-10s %s\n' TEMPLATE OLD-COMMIT "OLD-SHA256 -> NEW-SHA256"
for t in "${TEMPLATES[@]}"; do
  old_url=$(sed -n 's/^    sbomUrl: //p' "$t")
  old_sum=$(sed -n 's/^    sbomSha256: //p' "$t")
  path="${old_url#"$RAW_PREFIX"/*/}"
  [ "$path" != "$old_url" ] || { echo "$t: unexpected sbomUrl: $old_url" >&2; exit 1; }
  url="$RAW_PREFIX/$COMMIT/$path"
  curl -fsSL --retry 3 -o "$WORK/list" "$url" || { echo "$t: download failed: $url" >&2; exit 1; }
  NEW_URL[$t]="$url"
  NEW_SUM[$t]=$(sha256sum "$WORK/list" | cut -d' ' -f1)
  old_commit=$(echo "$old_url" | cut -d/ -f6)
  printf '%-95s %-10s %s -> %s\n' "$t" "${old_commit:0:8}" "${old_sum:0:8}" "${NEW_SUM[$t]:0:8}"
done

if [ "$DRY_RUN" -eq 1 ]; then
  echo "Dry run: no templates changed."
  exit 0
fi

for t in "${TEMPLATES[@]}"; do
  sed -i -e "s|^    sbomUrl: .*|    sbomUrl: ${NEW_URL[$t]}|" \
         -e "s|^    sbomSha256: .*|    sbomSha256: ${NEW_SUM[$t]}|" "$t"
done
echo "Updated ${#TEMPLATES[@]} templates to $COMMIT."
echo "Next: build and run 'image-composer-tool validate --merged <template>' on them."
