# ADR: Move the Web UI and Its Backend Out of This Repository

**Status**: Accepted
**Date**: 2026-12-03
**Authors**: ICT Team
**Technical Area**: Repository scope, Web UI, REST API, Container image
**Supersedes**: [Web UI and API Tech Stack](./adr-web-ui-tech-stack.md),
[Build-Time Credential from the Web UI](./adr-web-ui-build-credentials.md),
[Advanced Mode Disk Step](./adr-web-ui-disk-step.md),
[Advanced Mode Builds via a Generated `extends` Delta](./adr-web-ui-advanced-mode-extends.md),
[Package Picker UX](./adr-package-picker-ux.md),
[Natural-Language Package Selection](./adr-nl-package-selection.md)

---

## Summary

This repository stops carrying a web application. The React web UI (`web/`),
the REST API behind it (`internal/api/`, `api/v1/openapi-template-builder.yaml`),
the embedded UI bundle (`internal/webui/`), the `serve` command that ran them,
and the Docker Compose setup that started them are removed. The hosted Image
Composer service maintains its own web UI and backend, in its own repository.

What stays is what every build needs, whoever starts it: the
`image-composer-tool` CLI, the template format and the templates, and the ICT
container image, whose `scripts/container-build.sh` turns a template into an OS
image in a directory you choose. That image is the one interface between this
repository and anything that builds at scale: a CI job, a build farm, or a
hosted service.

### Reading guide

| If you want to | Read |
|---|---|
| Know what changes for you | [What is removed, and what replaces it](#what-is-removed-and-what-replaces-it) |
| See the one interface that remains | [The ICT image as the build interface](#the-ict-image-as-the-build-interface) |
| Understand why | [Context](#context) and [Alternatives considered](#alternatives-considered) |
| Review the change | [Delivery](#delivery) |

### Terms used here

| Term | Meaning |
|---|---|
| ICT | Image Composer Tool: the `image-composer-tool` CLI this repository builds |
| ICT image | The container image built from `build/ict/Dockerfile` (target `ict`): the CLI, `live-installer`, configuration, templates and every program a build runs |
| Template | The YAML file that describes an OS image; `image-composer-tool validate` checks it |
| Build farm | Machines that run builds for other people, for example Jenkins agents |
| Hosted service | The Image Composer service that offers the web UI to many users, with sign-in, build history and its own build farm |
| SBOM | Software bill of materials: the list of packages in a built image |

---

## Context

Two products shared this repository: the CLI that builds OS images, and a web
application (a template builder in the browser) with its own API. They differ
in almost everything but the template format:

- **Where they run.** The CLI runs where a user or a pipeline runs it. The web
  application's only deployment at scale is a hosted, multi-user service, which
  dispatches builds to a farm, signs users in and keeps build history in a
  database. None of that belongs in a CLI repository, so the service copied
  `internal/api/` and `web/` and patched them, and every change made here had
  to be carried over by hand or by an agent.
- **How safe they are to run.** A build needs root: it creates loop devices
  (block devices backed by an image file), mounts filesystems on them and runs
  programs inside them with `chroot`. The web application's public entry
  point, `docker compose up`, therefore ran a privileged container whose web
  server had no authentication, safe only on a machine where everyone who
  can reach port 8080 is trusted with root.
- **What they cost to build.** The ICT image compiled the web UI with Node.js
  in a separate stage, and the Go module carried an OpenAPI generator and
  its runtime only for the API.

The template format is the one thing the two have in common, and it is defined
by the CLI: `image-composer-tool validate` and `build` are its reference.

## Decision

1. **Remove the web application.** `serve`, `internal/api/`, `internal/webui/`,
   `web/`, `api/v1/openapi-template-builder.yaml`, `docker-compose.yml`,
   `scripts/build-and-serve-webui.sh` and `scripts/install-sudoers.sh` (which
   only generated `serve`'s sudo rules) are deleted, with their tests,
   generators, lint steps and documentation.
2. **The ICT image is the CLI and its toolchain.** `build/ict/Dockerfile` no
   longer builds the web UI. Everything else in the image stays as it is.
3. **The build interface is the image.** Anything that runs builds for others
   runs the ICT image's `scripts/container-build.sh`, as
   `scripts/build-in-container.sh` does on a workstation. Its contract (below)
   is kept stable; a change to it is announced in the release notes.
4. **The hosted service owns its web UI and backend.** It builds the ICT image
   from this repository (or pulls one), and its build farm runs that image. It
   takes no source code from this repository.

<!-- The diagrams are SVG files exported from Excalidraw with the scene embedded. To edit one,
     open it at https://excalidraw.com, change it, and export it as SVG again with "Embed scene" on. -->
![Before and after: what this repository ships, and who runs the ICT image](../user-guide/_assets/adr-remove-web-ui-before-after.svg)

*Before:* the web application (`web/`, `internal/api/` and `serve`) was built
into the ICT image, `docker compose up` ran it as a privileged web server with
no sign-in, and the hosted service kept a patched copy of it. *After:* the ICT
image holds the CLI and its toolchain, and a workstation, a CI job and a build
farm (the hosted service's among them) all run it the same way.

## The ICT image as the build interface

The image's contract, which `scripts/build-in-container.sh` (a workstation),
a CI job and a build farm all use in the same way:

![The ICT image's contract: it reads a template, writes the image files to an output mount, may reuse two cache volumes, and needs a privileged container with /dev](../user-guide/_assets/adr-remove-web-ui-image-contract.svg)

| Part | What the contract says |
|---|---|
| The image | Built from `build/ict/Dockerfile`, target `ict`. It runs `image-composer-tool ARGS`, or `scripts/container-build.sh --template FILE --output DIR [--owner UID:GID] [-- BUILD_FLAGS]`; both report the result as their exit code |
| Template (input) | A YAML file inside the container, and the files it references, relative to it |
| Output (a read-write mount) | Receives `<systemConfig name>/<file>`: the image files and the SBOM, owned by `--owner` |
| Caches (optional volumes) | `/opt/ict/workspace` and `/opt/ict/cache`, reused from one build to the next |
| Host requirements | A `--privileged` container with `/dev` mounted from the host, and the proxy variables when the host is behind a proxy |

A build farm runs it once per build:

![A farm job pulls the ICT image, runs it with container-build.sh, and publishes the image files and the build log](../user-guide/_assets/adr-remove-web-ui-farm-build.svg)

1. The farm job pulls the ICT image.
2. It runs the image as a privileged container, with the host's `/dev`, the
   template mounted read-only under `/opt/ict/image-templates/`, and an output
   directory mounted at `/upload`.
3. The container runs `container-build.sh --template … --output /upload --owner UID:GID -- BUILD_FLAGS`.
4. `container-build.sh` runs `image-composer-tool build`, which uses loop
   devices and `chroot`.
5. It copies the image files and the SBOM into `/upload`, owned by `UID:GID`.
6. The job gets the exit code, and keeps the container's output as the build log.
7. The job publishes `/upload` and the log.

## What is removed, and what replaces it

| Removed | For a user of this repository |
|---|---|
| `image-composer-tool serve` and the web UI | Build with the CLI (`image-composer-tool build`), or in the ICT container with `scripts/build-in-container.sh` |
| `docker-compose.yml` | `scripts/build-in-container.sh`, which runs the same image |
| The REST API and `api/v1/openapi-template-builder.yaml` | None; the API served only the web UI |
| `scripts/install-sudoers.sh`, `serve --print-sudoers` | None; they existed only for `serve --sudo` |
| The web UI's catalogs (`internal/api/service/data/`) | The templates in `image-templates/` are unchanged |

Apart from `serve` and its flags, nothing the CLI does changes: no other
command, flag, template field or configuration setting is removed.

## Alternatives considered

- **Keep the web application here and let the hosted service extend it**
  through extension points for where builds run, who the user is and where
  history is kept. Rejected: it makes this repository maintain and keep stable
  a server-side API for a service that runs elsewhere, and the single-user
  `docker compose` deployment it would keep is still a privileged web server
  without sign-in.
- **Keep the web application here, frozen.** Rejected: two web UIs would
  diverge, and the one here would keep its dependencies and its security
  caveat with no deployment that needs it.
- **Keep the REST API without the web UI.** Rejected: nothing else uses it.

## Consequences

- Users of this repository build from the CLI or the ICT container. There is
  no browser UI here any more.
- The ICT image is smaller and builds faster: no Node.js stage, no UI bundle.
  The Go module drops the OpenAPI generator and runtime.
- Nothing in this repository runs a privileged process that listens on a port.
- The template format and the container build contract become the interface
  the hosted service depends on. Changes to them are called out in the release
  notes.
- The superseded ADRs stay, marked as such, as the record of how the web UI was
  designed.

## Delivery

A stack of pull requests on the integration branch `refactor/remove-web-ui`,
each leaving the tree building and its tests passing:

| # | Pull request | What it does |
|---|---|---|
| 1 | ADR ([#1198](https://github.com/open-edge-platform/image-composer-tool/pull/1198)) | This document; marks the web UI ADRs superseded |
| 2 | ICT image ([#1199](https://github.com/open-edge-platform/image-composer-tool/pull/1199)) | Drops the web UI stage from `build/ict/Dockerfile`; removes `docker-compose.yml` |
| 3 | `serve` and the API ([#1200](https://github.com/open-edge-platform/image-composer-tool/pull/1200)) | Removes `serve`, `internal/api/`, `internal/webui/`, the OpenAPI spec and generator, and `serve`'s scripts |
| 4 | Web UI ([#1201](https://github.com/open-edge-platform/image-composer-tool/pull/1201)) | Removes `web/` and its tooling and instructions |
| 5 | Documentation ([#1202](https://github.com/open-edge-platform/image-composer-tool/pull/1202)) | Removes the web UI guides; updates the CLI reference, the getting-started guides and the release notes |
