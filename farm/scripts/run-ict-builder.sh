#!/usr/bin/env bash
# Builds one OS image from TEMPLATE_YAML in an ephemeral container of the ICT
# image: build/ict/Dockerfile in open-edge-platform/image-composer-tool. ICT is
# compiled into the image, and the image is pulled afresh for every build, so
# whatever its tag points to when the build starts decides which ICT builds;
# /opt/ict/scripts/container-build.sh in it builds a template and copies the
# outputs into a mounted directory.
#
# Run by the BUILD stage of pipelines/worker/Jenkinsfile, from inside the
# workspace, after the pipeline has written the TEMPLATE_YAML parameter to
# params/template.yaml. Environment:
#   ICT_BUILDER_IMAGE    the job's BUILDER_IMAGE: the seed's, unless set for
#                        this build; config/ict-builder-image.txt's if empty.
#                        Pulled before every build
#   ICT_BUILD_CMD        the job parameter: the plain `image-composer-tool
#                        build [FLAGS] image-templates/_ict_qa_active.yml`
#   HTTP_PROXY / http_proxy, HTTPS_PROXY / https_proxy
#                        the agent's proxy, in either spelling; both or neither
#   ICT_NO_PROXY         hosts the container reaches directly when there is a
#                        proxy (default: loopback only)
#   ICT_CA_SUBJECTS      extended regex: agent CAs whose subject matches it are
#                        passed into the container (default: [Pp]roxy)
#   BUILD_TAG            set by Jenkins; names the container
#
# Contract with container-build.sh:
#   command  container-build.sh --template FILE --output /upload
#            --owner UID:GID -- FLAGS, the FLAGS taken from ICT_BUILD_CMD
#   template mounted at /opt/ict/image-templates/_ict_qa_active.yml, so
#            relative paths in it (additionalfiles/...) resolve against the
#            image's image-templates/
#   /upload  rw  receives <systemConfig name>/<file>, owned by UID:GID
#   /opt/ict/workspace, /opt/ict/cache
#            anonymous volumes: a real filesystem for the chroots and loop
#            files, discarded with the container
#   /usr/local/share/ca-certificates/farm  ro
#            the agent's CAs that ICT_CA_SUBJECTS selects, which
#            update-ca-certificates adds to the image's trust store before
#            container-build.sh runs
# Whatever ICT writes as root stays in the container and goes with it. On
# SIGTERM container-build.sh lets ICT unmount and detach its loop devices
# before exiting.

set -euo pipefail

# Hosts the container reaches directly when it has a proxy. Not the agent's
# NO_PROXY: that can list hosts only the agent reaches directly, or exempt a
# CDN-fronted repository that answers only through the proxy.
NO_PROXY_HOSTS="${ICT_NO_PROXY:-localhost,127.0.0.1,::1}"

# Agent CAs whose subject matches this are passed into the container.
CA_SUBJECTS="${ICT_CA_SUBJECTS:-[Pp]roxy}"

# Where the template sits in the image's ICT tree.
TEMPLATE_IN_TREE=image-templates/_ict_qa_active.yml

# Wall-clock cap on a build, in seconds.
ICT_BUILD_TIMEOUT="${ICT_BUILD_TIMEOUT:-5400}"

die() {
    echo "[build] ERROR: $*" >&2
    exit 1
}

# Sets build_flags to the flags in ICT_BUILD_CMD, or fails if it is not the
# plain `[sudo -E] [./]image-composer-tool build [FLAGS] <template>`. Anything
# else (another template, a second command, quotes, $(...)) cannot be passed
# through container-build.sh, and half-honouring it would build the wrong thing.
build_flags=()
parse_build_cmd() {
    local words=() word
    read -r -d '' -a words <<< "$ICT_BUILD_CMD" || true
    for word in "${words[@]}"; do
        [[ "$word" =~ ^[A-Za-z0-9_./:=,+@%-]+$ ]] || return 1
    done
    if [ "${words[0]:-}" = sudo ] && [ "${words[1]:-}" = -E ]; then
        words=("${words[@]:2}")    # the container runs as root already
    fi
    local n=${#words[@]}
    [ "$n" -ge 3 ] || return 1
    case "${words[0]}" in image-composer-tool|./image-composer-tool) ;; *) return 1 ;; esac
    [ "${words[1]}" = build ] && [ "${words[n-1]}" = "$TEMPLATE_IN_TREE" ] || return 1
    build_flags=("${words[@]:2:n-3}")
}

# A TLS-intercepting egress proxy terminates every TLS connection and re-signs
# it under its own root, which a stock ICT image does not trust: ICT's first
# HTTPS fetch fails with "x509: certificate signed by unknown authority". Such
# a root is often published nowhere to fetch, but the agent trusts it, or its
# own tooling could not reach the internet. So copy the agent's roots that
# ICT_CA_SUBJECTS selects into DIR for the container; doing it per build also
# follows a rotated root.
harvest_agent_cas() {
    local out="$1" tmp dir bundle file subject cn
    rm -rf "$out"
    mkdir -p "$out"
    if ! command -v openssl >/dev/null 2>&1; then
        echo "[build] WARN: no openssl on this agent; its CAs are not passed on." >&2
        return 0
    fi
    tmp="$(mktemp -d)"
    for dir in /usr/local/share/ca-certificates /etc/pki/trust/anchors \
               /etc/pki/ca-trust/source/anchors /usr/share/pki/trust/anchors; do
        if [ -d "$dir" ]; then
            find "$dir" -maxdepth 1 \( -name '*.crt' -o -name '*.pem' \) \
                -exec cp -fL {} "$tmp/" \; 2>/dev/null || true
        fi
    done
    # Some agents keep corporate roots only in the merged bundle.
    for bundle in /etc/ssl/certs/ca-certificates.crt /etc/ssl/ca-bundle.pem \
                  /var/lib/ca-certificates/ca-bundle.pem; do
        [ -f "$bundle" ] || continue
        awk -v out="$tmp" '/-----BEGIN CERTIFICATE-----/ { if (f) close(f); f = out "/bundle-" ++n ".pem" }
                           f { print > f }' "$bundle"
        break
    done
    for file in "$tmp"/*; do
        subject="$(openssl x509 -in "$file" -noout -subject 2>/dev/null)" || continue
        if grep -qE -- "$CA_SUBJECTS" <<< "$subject"; then
            cn="$(printf '%s' "$subject" | sed 's/.*CN *= *//; s/,.*//' | tr -c 'A-Za-z0-9._-' '_')"
            cp -f "$file" "$out/agent-$cn.crt"
        fi
    done
    rm -rf "$tmp"
    echo "[build] CAs:       $(find "$out" -name '*.crt' | wc -l) root(s) matching '$CA_SUBJECTS' from this agent's trust store"
}

write_manifest() {
    local build_rc="$1" ict_version="$2" file manifest
    manifest="$(mktemp)"
    {
        echo "# UPLOAD-MANIFEST.txt  (produced by run-ict-builder.sh)"
        echo "# generated: $(date -u +'%Y-%m-%dT%H:%M:%SZ')"
        echo "# build_rc:  $build_rc"
        echo "# image:     $ICT_BUILDER_IMAGE"
        echo "# digest:    $image_digest"
        echo "# ict:       $ict_version"
        echo "#"
        echo "# <sha256>  <size-bytes>  <path>"
        while IFS= read -r file; do
            printf '%s  %s  %s\n' "$(sha256sum -- "upload/$file" | cut -d' ' -f1)" \
                "$(stat -c '%s' -- "upload/$file")" "$file"
        done < <(find upload -type f -printf '%P\n' | LC_ALL=C sort)
    } > "$manifest"
    chmod 0644 "$manifest"    # mktemp's 0600 would hide it from other users
    mv "$manifest" upload/UPLOAD-MANIFEST.txt
}

: "${ICT_BUILDER_IMAGE:?}" "${ICT_BUILD_CMD:?}"
cd "${WORKSPACE:-$PWD}"

grep -q '[^[:space:]]' params/template.yaml 2>/dev/null \
    || die "TEMPLATE_YAML is empty: paste the ICT template to build into the TEMPLATE_YAML parameter."
parse_build_cmd || die "ICT_BUILD_CMD must be a plain" \
    "'image-composer-tool build [FLAGS] $TEMPLATE_IN_TREE', got: $ICT_BUILD_CMD"
# BUILDER_IMAGE is typed in by hand, and docker reads a leading - as an option:
# `--help` would "pull", pass the probe and "build", with nothing built.
case "$ICT_BUILDER_IMAGE" in
    -*|*[[:space:]]*) die "BUILDER_IMAGE must be one image reference, such as" \
        "registry/project/ict:tag, got: '$ICT_BUILDER_IMAGE'" ;;
esac

# Resolve each proxy from whichever spelling the agent exports, then pass both
# spellings with explicit values. A bare `-e VAR` forwards nothing when the
# agent lacks VAR, and GNU wget reads only the lowercase spelling. Without a
# proxy the container connects directly.
http_proxy_value="${HTTP_PROXY:-${http_proxy:-}}"
https_proxy_value="${HTTPS_PROXY:-${https_proxy:-}}"
proxy_env=()
if [ -n "$http_proxy_value$https_proxy_value" ]; then
    # With only one of them, every download of the other scheme would stall
    # trying to connect directly instead of failing.
    [ -n "$https_proxy_value" ] || die "HTTP_PROXY is set but HTTPS_PROXY is not; set both, or neither."
    [ -n "$http_proxy_value" ] || die "HTTPS_PROXY is set but HTTP_PROXY is not; set both, or neither."
    proxy_env=(
        -e "HTTP_PROXY=$http_proxy_value" -e "http_proxy=$http_proxy_value"
        -e "HTTPS_PROXY=$https_proxy_value" -e "https_proxy=$https_proxy_value"
        -e "NO_PROXY=$NO_PROXY_HOSTS" -e "no_proxy=$NO_PROXY_HOSTS"
    )
fi

# The image never empties /upload, so artefacts of an earlier run
# (CLEANWS=false) would otherwise be published again under this build's path.
rm -rf upload 2>/dev/null \
    || die "cannot clear upload/ from an earlier run (root-owned?); build again with CLEANWS=true."
mkdir upload

# The tag moves and `docker run` would reuse a cached copy, so pull the current image every build.
docker pull "$ICT_BUILDER_IMAGE" >/dev/null \
    || die "cannot pull $ICT_BUILDER_IMAGE; see docker's error above."
image_digest="$(docker image inspect --format '{{join .RepoDigests ", "}}' "$ICT_BUILDER_IMAGE")"

# `docker run` exits 125 or above when it cannot run the image at all; `test`
# itself only returns 0 or 1.
if docker run --rm --entrypoint test "$ICT_BUILDER_IMAGE" -x /opt/ict/scripts/container-build.sh; then
    :
else
    rc=$?
    [ "$rc" -eq 1 ] || die "cannot run $ICT_BUILDER_IMAGE (docker exit $rc); see docker's error above."
    die "$ICT_BUILDER_IMAGE has no /opt/ict/scripts/container-build.sh, so it is not an ICT image" \
        "(build/ict/Dockerfile in open-edge-platform/image-composer-tool)."
fi

ict_version="$(docker image inspect --format \
    '{{index .Config.Labels "org.opencontainers.image.version"}} ({{index .Config.Labels "org.opencontainers.image.revision"}})' \
    "$ICT_BUILDER_IMAGE")"
container="ict-builder-$(printf '%s' "${BUILD_TAG:-manual-$$}" | tr -c 'A-Za-z0-9_.-' '-')"

echo "[build] image:     $ICT_BUILDER_IMAGE"
echo "[build] digest:    $image_digest"
echo "[build] ICT:       $ict_version, compiled into the image"
echo "[build] container: $container"
echo "[build] template:  $(wc -l < params/template.yaml) lines"
echo "[build] command:   container-build.sh ... -- ${build_flags[*]}"
if [ ${#proxy_env[@]} -gt 0 ]; then
    echo "[build] proxy:     http=$http_proxy_value https=$https_proxy_value no_proxy=$NO_PROXY_HOSTS"
else
    echo "[build] proxy:     none; the container connects directly"
fi
harvest_agent_cas ca-certificates

# A GitHub token for the template's systemConfig.oepInstaller downloads, when
# the dispatcher sent one: mounted read-only where ICT reads it from
# ICT_OEP_INSTALLER_TOKEN_FILE. Never echoed; removed once the build is done.
token_mount=()
if [ -s params/oep-installer-token ] && grep -q '[^[:space:]]' params/oep-installer-token; then
    chmod 0600 params/oep-installer-token
    token_mount=(-v "$PWD/params/oep-installer-token:/run/secrets/oep-installer-token:ro"
                 -e ICT_OEP_INSTALLER_TOKEN_FILE=/run/secrets/oep-installer-token)
    echo "[build] token:     OEP Installer token supplied for this build"
fi
trap 'rm -f params/oep-installer-token' EXIT

# container-build.sh writes into /upload; the log goes next to what it copies.
rc=0
timeout --kill-after=60 "$ICT_BUILD_TIMEOUT" docker run --rm --init --name "$container" \
    --privileged --network=host \
    -v /dev:/dev \
    -v "$PWD/params/template.yaml:/opt/ict/$TEMPLATE_IN_TREE:ro" \
    -v /opt/ict/workspace \
    -v /opt/ict/cache \
    -v "$PWD/upload:/upload" \
    -v "$PWD/ca-certificates:/usr/local/share/ca-certificates/farm:ro" \
    "${proxy_env[@]}" \
    "${token_mount[@]}" \
    "$ICT_BUILDER_IMAGE" \
    bash -c 'update-ca-certificates && exec "$@"' trust-farm-cas \
    /opt/ict/scripts/container-build.sh --template "$TEMPLATE_IN_TREE" \
    --output /upload --owner "$(id -u):$(id -g)" -- "${build_flags[@]}" \
    2>&1 | tee upload/image-composer-tool.log || rc="${PIPESTATUS[0]}"

write_manifest "$rc" "$ict_version"
if [ "$rc" -eq 124 ]; then
    die "the build ran past ${ICT_BUILD_TIMEOUT}s and was stopped."
fi
exit "$rc"
