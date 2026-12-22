# ADR: A Public Package for Callers Outside the Engine Module

**Status**: Accepted
**Date**: 2026-12-17
**Authors**: OS Image Composer Team
**Technical Area**: Go API / repository layout

---

## Summary

`pkg/ictapi` is the one package in this module meant to be imported by other
Go modules. It exposes the parts of the engine that a separate program, such
as the Web UI in its own repository, needs: template types, template loading
and merging, validation, package version ordering, artifact classification,
build information, and the logger. It adds no behavior.

## Context

Everything in this module lives under `internal/`, which Go lets only packages
under `github.com/open-edge-platform/image-composer-tool/` import. The Web UI
now lives in a separate repository and takes this repository as a git
submodule. To reuse the engine's template rules rather than copy them, it
had to name its own module under this module's path. That works, but it
claims a path in this namespace, and any move or rename of an `internal/`
package breaks the UI's build.

## Decision

1. Add `pkg/ictapi`, with:
   - **type aliases** for data types (`type ImageTemplate = config.ImageTemplate`),
     so a new template field reaches callers with no change to the package;
   - **thin wrapper functions** for behavior, so the engine can refactor
     behind them;
   - constants re-exported where callers need them (validation severities,
     artifact types, OEP Installer token variable names).
2. The engine itself keeps calling its `internal/` packages. `pkg/ictapi` is
   only for callers outside this module.
3. The package is **v0**: its surface may change between releases. Callers pin
   this repository by commit or tag.
4. A symbol is added only when an external caller needs it, in the same PR as
   the caller's need is described.

## Consequences

- External callers depend on one reviewed surface instead of the engine's
  internals, and can use a module path of their own.
- Template merging reads the OS defaults from the engine's `config/` directory,
  which defaults to `./config` in the working directory. A program run
  outside this repository calls `SetConfigDir` with the `config/` of the
  engine checkout it builds against; otherwise templates merge without OS
  defaults, with only a warning in the log.
- Changes to `pkg/ictapi` are API changes and should be reviewed as such.
  Aliased structs mean the template types' shape is part of that surface.
- `pkg/ictapi` must not import the packages that make images (`internal/chroot`,
  `internal/image`, `internal/provider`, `internal/utils/mount`), so a server
  that only validates and forwards templates doesn't compile them in. The Web
  UI repository checks this with a test.

## Alternatives Considered

- **Move the packages out of `internal/`.** This would make every exported
  symbol of `config`, `debutils` and the others public API, far more than any
  caller uses.
- **Callers keep naming their module under this module's path.** It works
  today, but couples callers to internal layout and claims part of this
  namespace.
- **Callers copy the code they need.** The Web UI did this before, and the
  copies drifted from the engine's rules.
