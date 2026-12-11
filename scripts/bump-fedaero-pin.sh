#!/usr/bin/env bash
# Re-pin the Fed Aero OEP Installer blueprint templates to an edge-ai-libraries
# commit: rewrites the commit in each template's sbomUrl and refreshes its
# sbomSha256 from the file downloaded at that commit.
#
# Usage:
#   scripts/bump-fedaero-pin.sh [--branch NAME] [--dry-run] [COMMIT]
#
#   COMMIT      full 40-char edge-ai-libraries commit to pin to. When omitted,
#               the tip of the upstream release branch is used.
#   --branch    upstream branch to read the tip from (default: release-2026.3.0)
#   --dry-run   print the old and new values without editing any template
#
# Behind a proxy, export HTTPS_PROXY first.
set -euo pipefail

REPO_URL="https://github.com/open-edge-platform/edge-ai-libraries"
RAW_PREFIX="https://raw.githubusercontent.com/open-edge-platform/edge-ai-libraries"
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

if [ -z "$COMMIT" ]; then
  COMMIT=$(git ls-remote "$REPO_URL" "refs/heads/$BRANCH" | cut -f1)
  [ -n "$COMMIT" ] || { echo "branch $BRANCH not found upstream" >&2; exit 1; }
  echo "Using the tip of $BRANCH: $COMMIT"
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
