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
- **How safe they are to run.** A build needs root: it creates loop devices,
  mounts filesystems and chroots into them. The web application's public entry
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

```mermaid
flowchart LR
    subgraph before["Before"]
        direction TB
        R1["this repository"] --> CLI1["image-composer-tool CLI"]
        R1 --> WEB1["web/ + internal/api/<br/>serve command"]
        CLI1 --> IMG1[("ICT image<br/>CLI, serve, web UI, toolchain")]
        WEB1 --> IMG1
        IMG1 --> DC1["docker compose up<br/>privileged web server, no sign-in"]
        WEB1 -. copied and patched .-> SVC1["hosted service<br/>(its own fork)"]
    end
    subgraph after["After"]
        direction TB
        R2["this repository"] --> CLI2["image-composer-tool CLI"]
        CLI2 --> IMG2[("ICT image<br/>CLI and toolchain")]
        IMG2 --> WS["workstation<br/>scripts/build-in-container.sh"]
        IMG2 --> CI["CI jobs"]
        IMG2 --> FARM["build farms<br/>container-build.sh per build"]
        FARM --> SVC2["hosted service<br/>its own UI and backend"]
    end
```

## The ICT image as the build interface

The image's contract, which `scripts/build-in-container.sh` (a workstation),
a CI job and a build farm all use in the same way:

```mermaid
classDiagram
    direction LR
    class ICTImage {
        <<container image>>
        build/ict/Dockerfile, target ict
        +image-composer-tool(args) exit code
        +container-build.sh(template, output, owner, flags) exit code
    }
    class Template {
        <<input>>
        YAML file inside the container
        files it references, relative to it
    }
    class Output {
        <<mount, read-write>>
        systemConfig.name/image files
        SBOM, owned by --owner
    }
    class Caches {
        <<volumes, optional>>
        /opt/ict/workspace
        /opt/ict/cache
    }
    class Host {
        <<requirements>>
        --privileged
        /dev mounted from the host
        proxy variables when behind a proxy
    }
    ICTImage ..> Template : reads
    ICTImage ..> Output : writes
    ICTImage ..> Caches : reuses
    ICTImage ..> Host : runs with
```

A build farm runs it once per build:

```mermaid
sequenceDiagram
    autonumber
    participant J as farm job
    participant D as Docker on the build host
    participant C as ICT container
    J->>D: docker pull ict image
    J->>D: docker run --privileged -v /dev:/dev<br/>-v template:/opt/ict/image-templates/…:ro -v out:/upload
    D->>C: container-build.sh --template … --output /upload --owner uid:gid -- flags
    C->>C: image-composer-tool build (loop devices, chroot)
    C-->>D: image, SBOM and log under /upload, owned by uid:gid
    D-->>J: exit code
    J->>J: publish /upload
```

## What is removed, and what replaces it

| Removed | For a user of this repository |
|---|---|
| `image-composer-tool serve` and the web UI | Build with the CLI (`image-composer-tool build`), or in the ICT container with `scripts/build-in-container.sh` |
| `docker-compose.yml` | `scripts/build-in-container.sh`, which runs the same image |
| The REST API and `api/v1/openapi-template-builder.yaml` | None; the API served only the web UI |
| `scripts/install-sudoers.sh`, `serve --print-sudoers` | None; they existed only for `serve --sudo` |
| The web UI's catalogs (`internal/api/service/data/`) | The templates in `image-templates/` are unchanged |

Nothing the CLI does changes, and no CLI flag, template field or configuration
setting is removed.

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
| 1 | ADR | This document; marks the web UI ADRs superseded |
| 2 | ICT image | Drops the web UI stage from `build/ict/Dockerfile`; removes `docker-compose.yml` |
| 3 | `serve` and the API | Removes `serve`, `internal/api/`, `internal/webui/`, the OpenAPI spec and generator, and `serve`'s scripts |
| 4 | Web UI | Removes `web/` and its tooling and instructions |
| 5 | Documentation | Removes the web UI guides; updates the CLI reference, the getting-started guides and the release notes |
