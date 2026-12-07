#!/usr/bin/env bash
# Empties a worker's workspace before a build, including anything an earlier
# build left behind as root.
#
# Run by the CLEAN stage of pipelines/worker/Jenkinsfile, from inside the
# workspace. Environment:
#   WORKSPACE      directory to empty (set by Jenkins; defaults to $PWD). The
#                  directory itself is kept: Jenkins pinned customWorkspace to
#                  it and fails the next step with "missing workspace" if it
#                  disappears.
#   RECLAIM_IMAGE  image for the docker strategy; anything with GNU find works.
#                  The pipeline passes the build's ICT image, BUILDER_IMAGE,
#                  which BUILD pulls anyway.
#
# Strategies, each tried only while something is left over:
#   1. plain   delete as the agent user. Enough unless something is root-owned.
#   2. docker  delete as UID 0 in a throwaway container. Needs no sudo, so it
#              covers agents without a sudoers drop-in (pgludkrbsp004/007).
#   3. sudo    delete with passwordless sudo, after lazily unmounting anything
#              still mounted under the workspace (docker cannot do that).
# No delete leaves the workspace's filesystem (-xdev), so a leftover bind mount
# of /dev or /proc is never descended into.
#
# Stale numeric siblings (<ws>@2, <ws>@3, ...), which Jenkins creates when a
# customWorkspace is claimed concurrently, are removed too. <ws>@tmp never is:
# the durable-task plugin tracks this very sh step there, and deleting it fails
# the step with "process apparently never started".
#
# Exits 1 with a diagnosis if the workspace is still not empty. A sibling that
# survives is only a warning; it does not affect this build.

set -uo pipefail

log() { printf '[clean] %s\n' "$*"; }

# Which root-capable strategies actually ran, for the final diagnosis.
ran_docker=false
ran_sudo=false

# Runs a command and prints the first 20 lines of its output, tagged. Output is
# captured first: piping into `head` would SIGPIPE the command after 20 lines,
# and kill a delete half-way.
run_logged() {
    local tag="$1" out rc
    shift
    out="$("$@" 2>&1)"
    rc=$?
    if [ -n "$out" ]; then
        printf '%s\n' "$out" | head -20 | sed "s/^/[clean][$tag] /"
    fi
    return "$rc"
}

ws="${WORKSPACE:-$PWD}"
ws="${ws%/}"
case "$ws" in
    /?*) ;;
    *) log "ERROR: refusing to clean '$ws': not an absolute path below /"; exit 2 ;;
esac
parent="${ws%/*}"
key="${ws##*/}"

siblings=()
if [ "$key" = "${key%@[0-9]*}" ]; then
    shopt -s nullglob
    for sib in "$parent/$key"@*; do
        if [[ "${sib##*@}" =~ ^[0-9]+$ ]] && [ -d "$sib" ]; then
            siblings+=("$sib")
        fi
    done
    shopt -u nullglob
else
    # We were handed <ws>@N because another build holds <ws>; it and its other
    # siblings may be in use, so leave them alone.
    log "running in concurrent-claim sibling $key; not touching ${key%@[0-9]*} or its siblings"
fi

workspace_dirty() {
    [ -n "$(find "$ws" -mindepth 1 -print -quit 2>/dev/null)" ]
}

leftovers() {
    workspace_dirty && return 0
    local s
    for s in "${siblings[@]}"; do
        [ -e "$s" ] && return 0
    done
    return 1
}

delete_plain() {
    log "plain: deleting as $(id -un)"
    find "$ws" -xdev -mindepth 1 -delete 2>/dev/null
    local s
    for s in "${siblings[@]}"; do
        rm -rf --one-file-system "$s" 2>/dev/null
    done
}

delete_docker() {
    if [ -z "${RECLAIM_IMAGE:-}" ]; then
        log "docker: RECLAIM_IMAGE not set; skipping"
        return
    fi
    if ! command -v docker >/dev/null 2>&1; then
        log "docker: not on PATH; skipping"
        return
    fi
    # Mount each target on its own rather than their common parent, so the
    # container can reach nothing but what it is meant to empty.
    local mounts=() starts=() i=0 t
    for t in "$ws" "${siblings[@]}"; do
        [ -d "$t" ] || continue
        mounts+=(-v "$t:/reclaim/$i")
        starts+=("/reclaim/$i")
        i=$((i + 1))
    done
    log "docker: deleting as root in $RECLAIM_IMAGE"
    ran_docker=true
    run_logged docker docker run --rm --user 0:0 --network none "${mounts[@]}" \
        --entrypoint find "$RECLAIM_IMAGE" "${starts[@]}" -xdev -mindepth 1 -delete
    log "docker: rc=$?"
    # The siblings are empty now; their directories go as the agent user, who
    # owns the parent.
    local s
    for s in "${siblings[@]}"; do
        rmdir "$s" 2>/dev/null
    done
}

delete_sudo() {
    if ! command -v sudo >/dev/null 2>&1 || ! sudo -n true 2>/dev/null; then
        log "sudo: no passwordless sudo on $(hostname); skipping"
        return
    fi
    ran_sudo=true
    local t m
    for t in "$ws" "${siblings[@]}"; do
        [ -d "$t" ] || continue
        # Deepest first, so nested mounts come off before their parents.
        while IFS= read -r m; do
            log "sudo: umount -l $m"
            run_logged sudo sudo -n umount -l "$m"
        done < <(awk -v t="$t/" 'index($2, t) == 1 { print $2 }' /proc/self/mounts | sort -r)
        # Immutable and append-only bits stop even root from deleting.
        sudo -n find "$t" -xdev -mindepth 1 \( -type f -o -type d \) \
            -exec chattr -ia {} + >/dev/null 2>&1
        run_logged sudo sudo -n find "$t" -xdev -mindepth 1 -delete
        log "sudo: rc=$? for $t"
    done
    local s
    for s in "${siblings[@]}"; do
        sudo -n rmdir "$s" 2>/dev/null
    done
}

log "workspace: $ws (emptying; the directory itself stays)"
if [ "${#siblings[@]}" -gt 0 ]; then
    log "stale siblings: ${siblings[*]}"
fi

for strategy in plain docker sudo; do
    leftovers || break
    "delete_$strategy"
done

for s in "${siblings[@]}"; do
    if [ -e "$s" ]; then
        log "WARN: could not remove stale sibling $s"
    fi
done

if ! workspace_dirty; then
    log "workspace is empty"
    exit 0
fi

log "ERROR: $ws is still not empty. First leftovers (owner path):"
find "$ws" -mindepth 1 -printf '%u %p\n' 2>/dev/null | head -20 | sed 's/^/[clean]   /'
mounted="$(awk -v t="$ws/" 'index($2, t) == 1 { print $2 }' /proc/self/mounts)"
if [ -n "$mounted" ]; then
    log "ERROR: still mounted under the workspace:"
    printf '%s\n' "$mounted" | sed 's/^/[clean]   /'
fi
if [ "$ran_docker" = false ] && [ "$ran_sudo" = false ]; then
    log "ERROR: cause: this agent offers neither docker nor passwordless sudo, so"
    log "ERROR: root-owned files cannot be removed. Give $(id -un) one of them."
else
    log "ERROR: cause: even root could not delete these; see the errors above"
    log "ERROR: (a mount that would not come off, or a file that is busy)."
fi
log "ERROR: every build in this workspace fails here until they are removed."
exit 1
