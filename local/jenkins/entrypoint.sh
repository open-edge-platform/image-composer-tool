#!/bin/bash
# Prepares the local farm, then starts Jenkins:
#   1. the artifact store's certificate, made once and trusted here so the
#      worker's upload accepts it, and its upload password, made once;
#   2. a git repository of this checkout's farm/, as it is on disk, with the
#      local values merged into its config/farm.yaml. The seed and the worker
#      jobs load their pipelines and scripts from it;
#   3. the workspace root, which the host's Docker daemon must find at the
#      same path;
#   4. a forward from localhost:$ARTIFACTS_PORT to the artifact store.
set -euo pipefail

lib=/usr/local/lib/local-farm
src=/farm
repo="$JENKINS_HOME/farm-repo"

: "${ICT_BUILDER_IMAGE:?}" "${LOCAL_FARM_WORKSPACE:?}" "${LOCAL_FARM_WORKERS:?}" "${ARTIFACTS_PORT:?}"
# Checked here: a failing init script only logs, and Jenkins would start without it.
if [[ ! "${JENKINS_TOKEN:-}" =~ ^11[0-9a-f]{32}$ ]]; then
    echo "local farm: JENKINS_TOKEN must be \"11\" followed by 32 lowercase hex digits," \
         "for example: echo 11\$(openssl rand -hex 16)" >&2
    exit 1
fi

"$lib/make-certs.sh" /certs
install -D -m 0644 /certs/ca.crt /usr/local/share/ca-certificates/ict-local/ca.crt
update-ca-certificates >/dev/null
# Only the farm's upload step may write to the artifact store. casc.yaml gives
# this password to the step's credential, and the store checks it.
if [ ! -s /certs/upload.password ]; then
    (umask 077 && openssl rand -hex 24 | tr -d '\n' > /certs/upload.password)
fi

if [ ! -f "$src/pipelines/worker/Jenkinsfile" ] || [ ! -f "$src/config/farm.yaml" ]; then
    echo "local farm: $src has no pipelines/worker/Jenkinsfile or config/farm.yaml;" \
         "docker-compose.yml mounts this checkout's farm/ there. See docs/user-guide/get-started/web-ui-quick-start.md." >&2
    exit 1
fi
rm -rf "$repo"
mkdir -p "$repo/farm"
# The working tree, uncommitted changes included, so what is on disk is what
# runs. It goes under farm/, as in this repository: the pipelines read
# their files by paths from the repository root.
# --no-same-owner: the files belong to the host user, and git refuses to work in
# a repository whose owner is not the user running it (here root).
tar -C "$src" -cf - . | tar -C "$repo/farm" --no-same-owner -xf -
git -C "$repo" init -q -b local
git -C "$repo" add -A
# farm/ as it is on disk. With no changes to farm/, this is the id
# `git rev-parse HEAD:farm` prints in the checkout.
farm_tree="$(git -C "$repo" write-tree --prefix=farm/)"
python3 "$lib/apply-farm-overrides.py" "$repo/farm/config/farm.yaml" "$lib/farm.local.yaml"
printf '%s\n' "$ICT_BUILDER_IMAGE" > "$repo/farm/config/ict-builder-image.txt"
git -C "$repo" add -A
git -C "$repo" -c user.name="local farm" -c user.email=local-farm@localhost \
    commit -q -m "farm/ tree $farm_tree with the local stack's values"
echo "local farm: pipelines from farm/ tree ${farm_tree:0:12}; builder image $ICT_BUILDER_IMAGE"

mkdir -p "$LOCAL_FARM_WORKSPACE"

# The upload step sends to https://localhost:$ARTIFACTS_PORT, the address a
# browser on the host uses too; pass that on to the artifact store. The
# store's name is looked up per connection, so it can be recreated on its own.
socat "TCP-LISTEN:$ARTIFACTS_PORT,bind=127.0.0.1,reuseaddr,fork" "TCP:artifacts:$ARTIFACTS_PORT" &

exec /usr/local/bin/jenkins.sh "$@"
