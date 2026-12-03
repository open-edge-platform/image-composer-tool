# ADR: Decouple the Web UI from the CLI: Builds Run on a Farm

**Status**: Accepted
**Date**: 2026-12-07
**Authors**: ICT Team
**Technical Area**: Web UI, REST API, Build execution, Container image
**Amends**: [Web UI and API Tech Stack](./adr-web-ui-tech-stack.md): the UI is
embedded into `ict-server`, not into `image-composer-tool`, and served by it
instead of `image-composer-tool serve`.

---

## Summary

The web UI stays in this repository, but no longer runs inside the CLI. Its
backend becomes a program of its own, `ict-server` (`cmd/ict-server`), and it
does not build images itself: it hands every build to a Jenkins build farm,
whose workers run the ICT container image, one build per container. The
`serve` command, which ran the UI's API inside the CLI process and started
every build there as root, is removed.

The CLI and the web UI now share exactly two things: the template format, and
the ICT container image, whose `scripts/container-build.sh` turns a template
into an OS image. A workstation, a CI job and a build farm all run builds
through that image in the same way.

`docker compose up` runs the whole service on one machine: the UI,
`ict-server`, its build-history database, and a Jenkins farm that runs this
repository's own farm pipelines (`farm/`). See the
[Web UI Quick Start](../user-guide/get-started/web-ui-quick-start.md).

### Reading guide

| If you want to | Read |
|---|---|
| Know what changes for you | [What changes for users](#what-changes-for-users) |
| See the one interface between the UI and the CLI | [The ICT image as the build interface](#the-ict-image-as-the-build-interface) |
| Understand why | [Context](#context) and [Alternatives considered](#alternatives-considered) |
| Review the change | [Delivery](#delivery) |

### Terms used here

| Term | Meaning |
|---|---|
| ICT | Image Composer Tool: the `image-composer-tool` CLI this repository builds |
| ICT image | The container image built from `build/ict/Dockerfile` (target `ict`): the CLI, `live-installer`, configuration, templates and every program a build runs |
| Template | The YAML file that describes an OS image; `image-composer-tool validate` checks it |
| Build farm | Machines that run builds for other people, here Jenkins agents running the pipelines in `farm/` |
| `ict-server` | The web UI's backend: the REST API, sign-in, build history, and dispatch of builds to the farm |
| SBOM | Software bill of materials: the list of packages in a built image |

---

## Context

The web UI (a template builder in the browser) and its REST API were part of
the CLI: `image-composer-tool serve` served both, and ran each build in its own
process by invoking the CLI. That coupling had costs:

- **Safety.** A build needs root: it creates loop devices (block devices
  backed by an image file), mounts filesystems on them and runs programs inside
  them with `chroot`. `serve` therefore ran as root, or with sudo rules, and
  `docker compose up` ran it as a privileged container whose web server had no
  authentication, safe only where everyone who can reach the port is trusted
  with root.
- **Scale.** Builds ran on the machine that served the UI, one per process, so
  the UI's capacity was one machine's. A service for many users needs builds on
  a pool of machines, sign-in, and history that survives a restart and is
  shared by every replica.
- **Two copies.** The hosted Image Composer service needed exactly those, so
  it kept a copy of `internal/api/` and `web/`, extended with a farm dispatcher,
  sign-in and a database. Every change had to be carried between the two by
  hand, and they drifted.

The service's version had already solved the first two by moving every build
onto a farm, behind the ICT image. Bringing it here, in place of the coupled
version, makes the copy unnecessary.

## Decision

1. **Builds run on a farm, never in the web server.** `ict-server` hands every
   build to a Jenkins farm (`internal/api/farm`): it picks an idle worker,
   sends the template, streams the console back as the build log and reads the
   artefacts from it. It refuses to start without a farm.
2. **The farm runs the ICT image.** Its pipelines live in this repository
   (`farm/`): a seed job generates identical worker jobs, and each worker build
   pulls the ICT image and runs its `container-build.sh`. The same pipelines
   run on a production Jenkins and in the local stack.
3. **The ICT image is the build interface.** Anything that runs builds for
   others runs the ICT image's `scripts/container-build.sh`, as
   `scripts/build-in-container.sh` does on a workstation. Its contract (below)
   is kept stable; a change to it is announced in the release notes.
4. **`ict-server` owns users and history.** Sign-in is Entra ID (OIDC) on every
   request, off by default; build history is in PostgreSQL, migrated on start.
5. **`serve` is removed**, with `scripts/build-and-serve-webui.sh` and
   `scripts/install-sudoers.sh`, which existed only for it. No other command,
   flag, template field or configuration setting changes.

<!-- The diagrams are SVG files exported from Excalidraw with the scene embedded. To edit one,
     open it at https://excalidraw.com, change it, and export it as SVG again with "Embed scene" on. -->
![Before: docker compose up starts one privileged container running the CLI with serve and the web UI, which builds as root on the host, and the hosted service keeps its own patched copy. After: web/ and ict-server send builds over Jenkins REST to farm/, whose workers run the ICT image once per build; the CLI is built into that image, and a workstation or CI job runs it with build-in-container.sh](../user-guide/_assets/adr-decouple-web-ui-before-after.svg)

*Before:* the web UI was part of the CLI, and every build ran inside the
server process, as root, on the machine that served the UI. *After:* the UI
and `ict-server` are their own service, every build runs on a farm in the ICT
image, and a workstation or CI job runs that image the same way.

## The ICT image as the build interface

The image's contract, which `scripts/build-in-container.sh` (a workstation),
a CI job and a farm worker all use in the same way:

![The ICT image's contract: it reads a template, writes the image files to an output mount, may reuse two cache volumes, and needs a privileged container with /dev](../user-guide/_assets/adr-decouple-web-ui-image-contract.svg)

| Part | What the contract says |
|---|---|
| The image | Built from `build/ict/Dockerfile`, target `ict`. It runs `image-composer-tool ARGS`, or `scripts/container-build.sh --template FILE --output DIR [--owner UID:GID] [-- BUILD_FLAGS]`; both report the result as their exit code |
| Template (input) | A YAML file inside the container, and the files it references, relative to it |
| Output (a read-write mount) | Receives `<systemConfig name>/<file>`: the image files and the SBOM, owned by `--owner` |
| Caches (optional volumes) | `/opt/ict/workspace` and `/opt/ict/cache`, reused from one build to the next |
| Host requirements | A `--privileged` container with `/dev` mounted from the host, and the proxy variables when the host is behind a proxy |

A farm worker runs it once per build:

![A farm job pulls the ICT image, runs it with container-build.sh, and publishes the image files and the build log](../user-guide/_assets/adr-decouple-web-ui-farm-build.svg)

1. The farm job pulls the ICT image.
2. It runs the image as a privileged container, with the host's `/dev`, the
   template mounted read-only under `/opt/ict/image-templates/`, and an output
   directory mounted at `/upload`.
3. The container runs `container-build.sh --template … --output /upload --owner UID:GID -- BUILD_FLAGS`.
4. `container-build.sh` runs `image-composer-tool build`, which uses loop
   devices and `chroot`.
5. It copies the image files and the SBOM into `/upload`, owned by `UID:GID`.
6. The job gets the exit code, and keeps the container's output as the build log.
7. The job publishes `/upload` and the log; `ict-server` reads the published
   artefacts from that log.

## What changes for users

| Before | Now |
|---|---|
| `image-composer-tool serve` | `ict-server`, which needs a Jenkins farm (`JENKINS_URL`, `JENKINS_USER`, `JENKINS_TOKEN`) and PostgreSQL (`DATABASE_URL`) |
| `docker compose up`: one privileged `serve` container on port 8080 | `docker compose up`: the UI on port 5173, `ict-server`, PostgreSQL, a local Jenkins farm and an artifact store; see the [Web UI Quick Start](../user-guide/get-started/web-ui-quick-start.md) |
| Builds ran as root in the server process | Builds run on a farm worker, in the ICT image |
| No sign-in; one shared history on disk | Optional Entra ID sign-in; per-user history in PostgreSQL |
| `serve --sudo`, `serve --print-sudoers`, `scripts/install-sudoers.sh` | None: nothing in the web UI's path needs sudo rules |

The CLI is unchanged apart from `serve`: no other command, flag, template field
or configuration setting is removed.

## Alternatives considered

- **Keep `serve` and add extension points** for where builds run, who the user
  is and where history is kept. Rejected: the single-machine deployment it
  would keep is still a privileged web server without sign-in, and the hosted
  service would still need its own copy for everything the extension points
  left out.
- **Remove the web UI from this repository**, leaving it to the hosted
  service. Rejected: the UI is useful outside that service, and its users and
  contributors are here. Moving the service's farm-based version here gives
  everyone the safer design and removes the copy.
- **Run builds in containers started by `ict-server` itself**, without a farm.
  Rejected: it reproduces the farm's `docker run` by hand, drifts from it, and
  still makes the web server's host root-equivalent. With the local stack, the
  same farm pipelines run on one machine.

## Consequences

- The web UI is safe to expose to more people: builds never run in the web
  server, and the server can require sign-in.
- A farm change can be tested end to end on one machine before it reaches a
  real farm: the local stack runs `farm/` as it is on disk.
- The local stack is heavier than the single `serve` container it replaces: six
  services, including Jenkins. The CLI and `scripts/build-in-container.sh` stay
  the lightweight way to build.
- The template format and the container build contract are the interface the
  farm depends on. Changes to them are called out in the release notes.
- `ict-server` and the farm pipelines are maintained here, once, instead of in
  a separate copy.

## Delivery

A stack of pull requests, each leaving the tree building and its tests passing:

| # | Pull request | What it does |
|---|---|---|
| 1 | ADR | This document |
| 2 | ICT image | Drops the web UI stage from `build/ict/Dockerfile`; removes the old `docker-compose.yml` |
| 3 | `serve` | Removes `serve`, its scripts, and their documentation |
| 4 | `ict-server` | The backend: farm dispatch, sign-in, history, the merged REST API |
| 5 | Web UI | The frontend for `ict-server`: sign-in, history, farm builds |
| 6 | Farm | `farm/`: the seed and worker pipelines, scripts and tests |
| 7 | Local stack | `docker-compose.yml` and the Web UI Quick Start |
