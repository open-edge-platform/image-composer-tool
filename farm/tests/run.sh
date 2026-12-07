#!/usr/bin/env bash
# Tests for scripts/*.sh:  tests/run.sh
#
# docker, curl and sudo are replaced by stubs that record how they were
# called. The reclaim tests that need genuinely root-owned files create them
# with the real docker and are skipped when it is unavailable; they use
# $TEST_IMAGE (default ubuntu:24.04), which needs GNU find.

# The checks are single-quoted strings that eval expands later, on purpose.
# shellcheck disable=SC2016

set -uo pipefail

repo="$(cd "$(dirname "$0")/.." && pwd)"
scripts="$repo/scripts"
TEST_IMAGE="${TEST_IMAGE:-ubuntu:24.04}"
BASH_BIN="$(command -v bash)"

tmp="$(mktemp -d)"
real_docker="$(command -v docker || true)"
have_docker=false
if [ -n "$real_docker" ] && "$real_docker" image inspect "$TEST_IMAGE" >/dev/null 2>&1; then
    have_docker=true
fi
cleanup() {
    # Root-owned test files can only be removed as root.
    if $have_docker; then
        "$real_docker" run --rm -v "$tmp:/t" --entrypoint rm "$TEST_IMAGE" -rf /t/root >/dev/null 2>&1
    fi
    rm -rf "$tmp"
}
trap cleanup EXIT

passed=0
failed=0
ok()   { passed=$((passed + 1)); printf '  ok    %s\n' "$1"; }
nok()  { failed=$((failed + 1)); printf '  FAIL  %s\n' "$1"; [ -n "${2:-}" ] && printf '%s\n' "$2" | sed 's/^/        /'; }
skip() { printf '  skip  %s\n' "$1"; }
check() {  # check <description> <command...>
    local desc="$1"; shift
    if "$@"; then ok "$desc"; else nok "$desc" "${out:-}"; fi
}

# A PATH holding only the tools the scripts need, plus the stubs in $stubs.
stubs="$tmp/stubs"
toolbin="$tmp/toolbin"
mkdir -p "$stubs" "$toolbin"
for tool in awk base64 basename bash cat chattr chmod cp cut date dirname env find grep head hostname id \
            ls mkdir mktemp mv openssl printf rm rmdir sed sha256sum sort stat tee timeout tr wc; do
    if command -v "$tool" >/dev/null 2>&1; then ln -s "$(command -v "$tool")" "$toolbin/$tool"; fi
done
STUB_PATH="$stubs:$toolbin"

# Stub: records its argv, one per line, to $STUB_LOG/<name>.<n>, then exits $STUB_RC.
make_recording_stub() {
    cat > "$stubs/$1" <<'EOF'
#!/usr/bin/env bash
n=$(ls "$STUB_LOG" 2>/dev/null | grep -c "^${0##*/}\.")
printf '%s\n' "$@" > "$STUB_LOG/${0##*/}.$n"
exit "${STUB_RC:-0}"
EOF
    chmod +x "$stubs/$1"
}

# --- run-ict-builder.sh --------------------------------------------------------

echo "run-ict-builder.sh"
# docker stub: records each call like make_recording_stub, and answers the
# four kinds of call run-ict-builder.sh makes: `pull` ($STUB_PULL_RC), the
# probe for container-build.sh ($STUB_PROBE_RC: 0 = an ICT image),
# `image inspect`, and the build, which delivers a file into the /upload mount
# the way container-build.sh does. The build exits $STUB_RC.
cat > "$stubs/docker" <<'STUB'
#!/usr/bin/env bash
n=$(ls "$STUB_LOG" 2>/dev/null | grep -c '^docker\.')
printf '%s\n' "$@" > "$STUB_LOG/docker.$n"
[ "$1" = pull ] && exit "${STUB_PULL_RC:-0}"
case " $* " in
    *" --entrypoint test "*) exit "${STUB_PROBE_RC:-0}" ;;
    *" image inspect "*) echo "v9.9 (abc123)"; exit 0 ;;
    *container-build.sh*)
        prev=""
        for arg in "$@"; do
            [ "$prev" = -v ] && [[ "$arg" == *:/upload ]] && upload="${arg%:/upload}"
            prev="$arg"
        done
        mkdir -p "$upload/minimal" && echo image > "$upload/minimal/demo.raw.gz"
        echo "container-build: copied 1 artifact" ;;
esac
exit "${STUB_RC:-0}"
STUB
chmod +x "$stubs/docker"

new_build_ws() {
    ws="$tmp/build.$RANDOM"
    mkdir -p "$ws/params"
    printf 'image:\n  name: demo\n' > "$ws/params/template.yaml"
    STUB_LOG="$ws.log"
    mkdir -p "$STUB_LOG"
    export STUB_LOG
}
run_build() {  # env assignments for the script as arguments
    out="$(cd "$ws" && env -i PATH="$STUB_PATH" HOME="$tmp" WORKSPACE="$ws" STUB_LOG="$STUB_LOG" \
        ICT_BUILDER_IMAGE=registry.example/ict:1 \
        HTTP_PROXY=http://proxy:911 HTTPS_PROXY=http://proxy:912 \
        "ICT_BUILD_CMD=image-composer-tool build --log-level debug image-templates/_ict_qa_active.yml" \
        BUILD_TAG='jenkins-ict farm-workers-worker-01-7' \
        "$@" "$BASH_BIN" "$scripts/run-ict-builder.sh" 2>&1)"
    rc=$?
}
# The last docker call: the build itself.
docker_args() {
    local calls=("$STUB_LOG"/docker.*)
    cat "$STUB_LOG/docker.$(( ${#calls[@]} - 1 ))" 2>/dev/null
}
has_arg() { docker_args | grep -qxF -- "$1"; }
no_build() { ! grep -qx -- --template "$STUB_LOG"/docker.* 2>/dev/null; }
# The arguments after the image in the build call: the CA wrapper, then the
# container-build.sh command it execs.
container_command() { docker_args | sed -n '/^registry.example\/ict:1$/,$p' | tail -n +2; }
build_command() { container_command | sed -n '/^trust-farm-cas$/,$p' | tail -n +2; }
# What this host trusts decides how many CAs are harvested; whatever is must
# match ICT_CA_SUBJECTS (a proxy CA by default), and nothing else.
harvested_subjects() {
    local f
    for f in "$ws"/ca-certificates/*.crt; do
        [ -e "$f" ] && openssl x509 -in "$f" -noout -subject
    done
}

new_build_ws
mkdir -p "$ws/upload" && touch "$ws/upload/stale.raw"
run_build
check "happy path exits 0" [ "$rc" -eq 0 ]
check "pulls the image before anything else" \
    eval '[ "$(tr "\n" " " < "$STUB_LOG/docker.0")" = "pull registry.example/ict:1 " ]'
check "then checks the image ships container-build.sh" \
    grep -qxF /opt/ict/scripts/container-build.sh "$STUB_LOG/docker.2"
check "logs the pulled image's digest in the console and the manifest" \
    eval 'grep -q "^\[build\] digest: *v9.9 (abc123)$" <<< "$out" &&
          grep -qx "# digest:    v9.9 (abc123)" "$ws/upload/UPLOAD-MANIFEST.txt"'
check "runs container-build.sh with the flags from ICT_BUILD_CMD" \
    eval '[ "$(build_command | tr "\n" " ")" = "/opt/ict/scripts/container-build.sh --template image-templates/_ict_qa_active.yml --output /upload --owner $(id -u):$(id -g) -- --log-level debug " ]'
check "container name is sanitised BUILD_TAG" has_arg ict-builder-jenkins-ict-farm-workers-worker-01-7
check "adds the agent's CAs to the trust store before building" \
    eval '[ "$(container_command | head -n2 | tr "\n" " ")" = "bash -c " ] &&
          container_command | sed -n 3p | grep -q "^update-ca-certificates && exec " &&
          has_arg "$ws/ca-certificates:/usr/local/share/ca-certificates/farm:ro" && [ -d "$ws/ca-certificates" ]'
check "harvests only proxy CAs from this host's trust store by default" \
    eval 'grep -q "CAs: *[0-9]* root(s) matching .\[Pp\]roxy. from this agent" <<< "$out" &&
          ! harvested_subjects | grep -qvE "[Pp]roxy"'
check "mounts the template into the image's ICT tree, read-only" \
    has_arg "$ws/params/template.yaml:/opt/ict/image-templates/_ict_qa_active.yml:ro"
check "work and cache dirs are throwaway volumes; upload is mounted" \
    eval 'has_arg /opt/ict/workspace && has_arg /opt/ict/cache && has_arg "$ws/upload:/upload" && has_arg --init'
check "passes both proxy spellings and a loopback-only NO_PROXY" \
    eval 'has_arg http_proxy=http://proxy:911 && has_arg HTTP_PROXY=http://proxy:911 &&
          has_arg https_proxy=http://proxy:912 && has_arg HTTPS_PROXY=http://proxy:912 &&
          has_arg NO_PROXY=localhost,127.0.0.1,::1 &&
          has_arg no_proxy=localhost,127.0.0.1,::1'
check "passes no ICT source, docker socket or lab credentials" \
    eval '! docker_args | grep -qE "^(ICT_REPO|ICT_BRANCH|ICT_COMMIT|TEMPLATE_YAML_B64)=|docker.sock|\.ssh|\.git-credentials|\.netrc" &&
          ! grep -q "WARN" <<< "$out"'
check "reports the ICT compiled into the image" \
    grep -q "ICT: *v9.9 (abc123), compiled into the image" <<< "$out"
check "clears stale upload/ before the run" eval '[ ! -e "$ws/upload/stale.raw" ]'
check "tees the container output into upload/image-composer-tool.log" \
    grep -q "container-build: copied 1 artifact" "$ws/upload/image-composer-tool.log"
check "UPLOAD-MANIFEST.txt lists every file with its sha256" \
    eval 'grep -qxF "$(sha256sum "$ws/upload/minimal/demo.raw.gz" | cut -d" " -f1)  6  minimal/demo.raw.gz" "$ws/upload/UPLOAD-MANIFEST.txt" &&
          grep -q "  image-composer-tool.log$" "$ws/upload/UPLOAD-MANIFEST.txt" &&
          grep -qx "# build_rc:  0" "$ws/upload/UPLOAD-MANIFEST.txt"'

new_build_ws
run_build HTTP_PROXY= HTTPS_PROXY= http_proxy=http://lower:911 https_proxy=http://lower:912
check "lowercase-only proxies are forwarded in both spellings" \
    eval 'has_arg HTTP_PROXY=http://lower:911 && has_arg HTTPS_PROXY=http://lower:912'

new_build_ws
run_build ICT_NO_PROXY=localhost,repo.lan
check "ICT_NO_PROXY replaces the loopback-only NO_PROXY" \
    eval 'has_arg NO_PROXY=localhost,repo.lan && has_arg no_proxy=localhost,repo.lan'

new_build_ws
run_build HTTP_PROXY= HTTPS_PROXY=
check "builds without a proxy, connecting directly" \
    eval '[ "$rc" -eq 0 ] && grep -q "proxy: *none" <<< "$out" &&
          ! docker_args | grep -qiE "^(https?|no)_proxy="'

new_build_ws
run_build ICT_CA_SUBJECTS='^$'
check "ICT_CA_SUBJECTS selects which agent CAs are passed on" \
    eval '[ "$rc" -eq 0 ] && [ -z "$(ls -A "$ws/ca-certificates")" ]'

new_build_ws
run_build HTTPS_PROXY=
check "fails fast with an HTTP proxy but no HTTPS proxy" \
    eval '[ "$rc" -ne 0 ] && grep -q "HTTPS_PROXY is not" <<< "$out" && [ ! -e "$STUB_LOG/docker.0" ]'

new_build_ws
run_build HTTP_PROXY=
check "fails fast with an HTTPS proxy but no HTTP proxy" \
    eval '[ "$rc" -ne 0 ] && grep -q "HTTP_PROXY is not" <<< "$out" && [ ! -e "$STUB_LOG/docker.0" ]'

new_build_ws
printf '  \n\n' > "$ws/params/template.yaml"
run_build
check "rejects a blank TEMPLATE_YAML" \
    eval '[ "$rc" -ne 0 ] && grep -q "TEMPLATE_YAML is empty" <<< "$out" && [ ! -e "$STUB_LOG/docker.0" ]'

new_build_ws
run_build STUB_PULL_RC=1
check "fails when the image cannot be pulled, rather than build with a cached copy" \
    eval '[ "$rc" -ne 0 ] && grep -q "cannot pull registry.example/ict:1" <<< "$out" && [ ! -e "$STUB_LOG/docker.1" ]'

new_build_ws
run_build STUB_PROBE_RC=125
check "fails when the image cannot be run at all" \
    eval '[ "$rc" -ne 0 ] && grep -q "cannot run registry.example/ict:1 (docker exit 125)" <<< "$out" && no_build'

new_build_ws
run_build STUB_PROBE_RC=1
check "refuses an image that is not an ICT image" \
    eval '[ "$rc" -ne 0 ] && grep -q "is not an ICT image" <<< "$out" && no_build'

# An agent without openssl still builds, without passing its CAs on.
toolbin_no_openssl="$tmp/toolbin-no-openssl"
cp -a "$toolbin" "$toolbin_no_openssl" && rm "$toolbin_no_openssl/openssl"
new_build_ws
STUB_PATH="$stubs:$toolbin_no_openssl" run_build
check "without openssl on the agent, warns and builds without its CAs" \
    eval '[ "$rc" -eq 0 ] && grep -q "WARN: no openssl on this agent" <<< "$out" &&
          [ -z "$(ls -A "$ws/ca-certificates")" ]'

new_build_ws
run_build STUB_RC=3
check "a failed build exits with its status and still writes the manifest" \
    eval '[ "$rc" -eq 3 ] && grep -qx "# build_rc:  3" "$ws/upload/UPLOAD-MANIFEST.txt"'

# None of these can be passed through container-build.sh, so they fail before
# any docker call. (They are only parsed by the script under test, never run.)
for cmd in "./image-composer-tool build --label 'a b' image-templates/_ict_qa_active.yml" \
           "./image-composer-tool build image-templates/_ict_qa_active.yml; echo injected" \
           "./image-composer-tool build image-templates/other.yml" \
           "./image-composer-tool validate image-templates/_ict_qa_active.yml"; do
    new_build_ws
    run_build "ICT_BUILD_CMD=$cmd"
    check "rejects ICT_BUILD_CMD: $cmd" \
        eval '[ "$rc" -ne 0 ] && grep -q "must be a plain" <<< "$out" && [ ! -e "$STUB_LOG/docker.0" ]'
done

# BUILDER_IMAGE is typed in by hand. docker would take these for options or
# extra words, so they fail before any docker call.
for image in "--help" "-v/:/host" "registry.example/ict:1 --privileged"; do
    new_build_ws
    run_build "ICT_BUILDER_IMAGE=$image"
    check "rejects BUILDER_IMAGE: $image" \
        eval '[ "$rc" -ne 0 ] && grep -q "BUILDER_IMAGE must be one image reference" <<< "$out" && [ ! -e "$STUB_LOG/docker.0" ]'
done

for image in "registry.example:5000/proj/ict:20261110-abc" "registry.example/ict@sha256:$(printf '%064d' 0)"; do
    new_build_ws
    run_build "ICT_BUILDER_IMAGE=$image"
    check "accepts BUILDER_IMAGE: ${image:0:48}" \
        eval '[ "$rc" -eq 0 ] && [ "$(tr "\n" " " < "$STUB_LOG/docker.0")" = "pull $image " ]'
done

for cmd in "image-composer-tool build image-templates/_ict_qa_active.yml" \
           "sudo -E ./image-composer-tool build image-templates/_ict_qa_active.yml"; do
    new_build_ws
    run_build "ICT_BUILD_CMD=$cmd"
    check "accepts ICT_BUILD_CMD without flags: $cmd" \
        eval '[ "$rc" -eq 0 ] && [ "$(container_command | tail -n1)" = -- ]'
done

# A dispatcher's OEP Installer token reaches the build as a private file, never
# as text: not on the docker command line, not in the console, gone afterwards.
new_build_ws
printf 'ghp_secret_for_test\n' > "$ws/params/oep-installer-token"
run_build
check "mounts the OEP Installer token read-only and names it to ICT" \
    eval '[ "$rc" -eq 0 ] && has_arg "$ws/params/oep-installer-token:/run/secrets/oep-installer-token:ro" &&
          has_arg ICT_OEP_INSTALLER_TOKEN_FILE=/run/secrets/oep-installer-token'
check "never prints the token and removes its file after the build" \
    eval '! grep -q ghp_secret_for_test <<< "$out" && ! docker_args | grep -q ghp_secret_for_test &&
          [ ! -e "$ws/params/oep-installer-token" ] && grep -q "token: *OEP Installer token supplied" <<< "$out"'

new_build_ws
printf '\n' > "$ws/params/oep-installer-token"
run_build
check "an empty token file passes no token" \
    eval '[ "$rc" -eq 0 ] && ! docker_args | grep -q ICT_OEP_INSTALLER_TOKEN_FILE && ! grep -q "token:" <<< "$out"'

# --- artifactory-upload.sh -----------------------------------------------------

echo "artifactory-upload.sh"
make_recording_stub curl
run_publish() {
    out="$(env -i PATH="$STUB_PATH" WORKSPACE="$ws" STUB_LOG="$STUB_LOG" ART_USER=u ART_PASS=p \
        ARTIFACTORY_SERVER=art.example DEPLOY_PATH=repo/worker-01/20260101-0000 \
        "$BASH_BIN" "$scripts/artifactory-upload.sh" 2>&1)"
    rc=$?
}
new_build_ws
mkdir -p "$ws/upload" && printf 'img' > "$ws/upload/a.raw" && printf 'm' > "$ws/upload/UPLOAD-MANIFEST.txt"
run_publish
check "uploads every file" eval '[ "$rc" -eq 0 ] && [ "$(ls "$STUB_LOG" | grep -c "^curl\.")" -eq 2 ]'
check "PUTs to <server>/artifactory/<DEPLOY_PATH>/<file> with a sha256 header" \
    eval 'cat "$STUB_LOG"/curl.* | grep -qxF https://art.example/artifactory/repo/worker-01/20260101-0000/a.raw &&
          cat "$STUB_LOG"/curl.* | grep -qxF "X-Checksum-Sha256: $(sha256sum "$ws/upload/a.raw" | cut -d" " -f1)"'
new_build_ws
mkdir -p "$ws/upload/minimal" && printf 'img' > "$ws/upload/minimal/b.raw.gz"
run_publish
check "uploads files in subdirectories under their relative path" \
    eval '[ "$rc" -eq 0 ] &&
          cat "$STUB_LOG"/curl.* | grep -qxF https://art.example/artifactory/repo/worker-01/20260101-0000/minimal/b.raw.gz'
new_build_ws
mkdir -p "$ws/upload/leftover" && printf 'img' > "$ws/upload/a.raw" && touch "$ws/upload/leftover/x"
chmod 000 "$ws/upload/leftover"
run_publish
chmod 755 "$ws/upload/leftover"
check "skips an unreadable directory with a warning and publishes the rest" \
    eval '[ "$rc" -eq 0 ] && grep -q "WARN: cannot read leftover/" <<< "$out" &&
          [ "$(ls "$STUB_LOG" | grep -c "^curl\.")" -eq 1 ]'
new_build_ws
mkdir -p "$ws/upload"
run_publish
check "empty upload/ publishes nothing and succeeds" eval '[ "$rc" -eq 0 ] && [ ! -e "$STUB_LOG/curl.0" ]'
new_build_ws
run_publish
check "missing upload/ fails" [ "$rc" -ne 0 ]

# --- reclaim-workspace.sh ------------------------------------------------------

echo "reclaim-workspace.sh"
# sudo is always the failing stub: the sudo strategy is never exercised here.
printf '#!/bin/sh\nexit 1\n' > "$stubs/sudo" && chmod +x "$stubs/sudo"
rm -f "$stubs/docker"

parent="$tmp/root"   # cleanup() removes it as root
new_reclaim_ws() {
    mkdir -p "$parent"
    ws="$parent/ICT_farm_worker_$RANDOM"
    mkdir -p "$ws/sub/deeper" "$ws@tmp/durable-1" "$ws@2/x" "$ws@feature"
    touch "$ws/a" "$ws/.hidden" "$ws/sub/deeper/b" "$ws@tmp/durable-1/jenkins-log.txt" "$ws@2/x/c"
}
run_reclaim() {  # PATH, then env assignments
    local path="$1"; shift
    out="$(cd "$ws" && env -i PATH="$path" WORKSPACE="$ws/" "$@" "$BASH_BIN" "$scripts/reclaim-workspace.sh" 2>&1)"
    rc=$?
}
as_root() { "$real_docker" run --rm -v "$parent:$parent" --entrypoint "$1" "$TEST_IMAGE" "${@:2}"; }

new_reclaim_ws
run_reclaim "$STUB_PATH"
check "user-owned leftovers: exits 0" [ "$rc" -eq 0 ]
check "empties the workspace but keeps the directory" eval '[ -d "$ws" ] && [ -z "$(ls -A "$ws")" ]'
check "removes numeric siblings" eval '[ ! -e "$ws@2" ]'
check "never touches @tmp or non-numeric siblings" eval '[ -f "$ws@tmp/durable-1/jenkins-log.txt" ] && [ -d "$ws@feature" ]'
check "does not reach for docker when plain delete suffices" eval '! grep -q "docker:" <<< "$out"'

new_reclaim_ws
mkdir -p "$ws@3"
(cd "$ws@3" && out="$(env -i PATH="$STUB_PATH" WORKSPACE="$ws@3" "$BASH_BIN" "$scripts/reclaim-workspace.sh" 2>&1)")
check "in a concurrent-claim sibling, leaves the base and other siblings alone" \
    eval '[ -f "$ws/a" ] && [ -d "$ws@2/x" ]'

out="$(cd "$tmp" && env -i PATH="$STUB_PATH" WORKSPACE=relative/path "$BASH_BIN" "$scripts/reclaim-workspace.sh" 2>&1)"
rc=$?
check "refuses a relative workspace" eval '[ "$rc" -eq 2 ] && grep -q "not an absolute path" <<< "$out"'

if $have_docker; then
    mkdir -p "$tmp/withdocker" && ln -sf "$real_docker" "$tmp/withdocker/docker"

    new_reclaim_ws
    as_root sh -c "mkdir -p '$ws/rootdir/nested' && touch '$ws/rootdir/nested/f' '$ws/rootfile' '$ws@2/x/rootfile' '$ws@tmp/rootfile' && chmod 700 '$ws/rootdir'"
    run_reclaim "$tmp/withdocker:$STUB_PATH" RECLAIM_IMAGE="$TEST_IMAGE"
    check "root-owned leftovers: docker strategy empties the workspace" \
        eval '[ "$rc" -eq 0 ] && grep -q "docker: deleting as root" <<< "$out" && [ -d "$ws" ] && [ -z "$(ls -A "$ws")" ]'
    check "root-owned sibling removed" eval '[ ! -e "$ws@2" ]'
    check "root-owned @tmp untouched" eval '[ -f "$ws@tmp/rootfile" ]'

    # A root-owned file in a user-owned directory is still the user's to
    # unlink; it takes a root-owned directory to defeat the plain strategy.
    new_reclaim_ws
    as_root sh -c "mkdir '$ws/rootdir' && touch '$ws/rootdir/rootfile'"
    run_reclaim "$STUB_PATH" RECLAIM_IMAGE="$TEST_IMAGE"
    check "no docker, no sudo: exits 1 and says why" \
        eval '[ "$rc" -eq 1 ] && grep -q "neither docker nor passwordless sudo" <<< "$out" && grep -q "root .*rootfile" <<< "$out"'
else
    skip "root-owned leftovers (needs docker and $TEST_IMAGE)"
fi

echo
echo "$passed passed, $failed failed"
[ "$failed" -eq 0 ]
