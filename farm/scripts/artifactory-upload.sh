#!/bin/bash
# Uploads every file under ${WORKSPACE}/upload/ to Artifactory with one curl -T
# PUT each, keeping its path relative to upload/ (an ICT image delivers
# <systemConfig name>/<file>). Run by the PUBLISH stage of
# pipelines/worker/Jenkinsfile.
#
# Environment:
#   ART_USER            - Artifactory username
#   ART_PASS            - Artifactory password / API key / access token
#   ARTIFACTORY_SERVER  - hostname[:port] of the Artifactory server
#   DEPLOY_PATH         - remote path under /artifactory/, e.g.
#                         <repo>/<jobName>/<datetime>
#   WORKSPACE           - Jenkins workspace (upload/ is a subdir)

set -euo pipefail

: "${ART_USER:?}"; : "${ART_PASS:?}"; : "${DEPLOY_PATH:?}"; : "${ARTIFACTORY_SERVER:?}"

UPLOAD_DIR="${WORKSPACE:-$(pwd)}/upload"
if [ ! -d "${UPLOAD_DIR}" ]; then
    echo "ERROR: ${UPLOAD_DIR} does not exist -- nothing to publish."
    exit 1
fi

# Every file, by its path under upload/. A directory we cannot read (a
# root-owned leftover of a build that was killed) is skipped with a warning,
# as before files were published from subdirectories at all.
mapfile -t files < <(find "${UPLOAD_DIR}" -mindepth 1 -type d ! -readable \
        -fprintf /dev/stderr 'WARN: cannot read %P/ (root-owned?); not publishing it\n' -prune \
    -o -type f -printf '%P\n' | LC_ALL=C sort)
count=${#files[@]}

# Silently no-op if the upload dir is empty (a build that staged nothing;
# the pipeline's exit code already reflects that failure).
if [ "${count}" -eq 0 ]; then
    echo "WARN: ${UPLOAD_DIR} is empty -- publishing nothing."
    exit 0
fi

echo "==> Publishing ${count} file(s) from ${UPLOAD_DIR}"
echo "==> Target:      https://${ARTIFACTORY_SERVER}/artifactory/${DEPLOY_PATH}/"

for name in "${files[@]}"; do
    f="${UPLOAD_DIR}/${name}"
    sha=$(sha256sum "$f" | awk '{print $1}')
    size=$(stat -c%s "$f")
    url="https://${ARTIFACTORY_SERVER}/artifactory/${DEPLOY_PATH}/${name}"
    echo "  + ${name} (${size} bytes, sha256=${sha})"
    # -f  fail on http status >= 400
    # -sS silent but show errors
    # -T  PUT the local file
    # X-Checksum-Sha256 tells Artifactory to verify the content-hash matches
    curl -fsS -u "${ART_USER}:${ART_PASS}" \
        -H "X-Checksum-Sha256: ${sha}" \
        -H "X-Retention-Days: 365" \
        -T "$f" "$url"
    echo    # curl -T output doesn't add a newline
done

echo "==> Publish complete."
echo "==> Browse: https://${ARTIFACTORY_SERVER}/artifactory/${DEPLOY_PATH}/"
