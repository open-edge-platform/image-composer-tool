# ADR: Package Classification for the Web UI

**Status**: Proposed
**Date**: 2026-12-15
**Authors**: ICT Team
**Technical Area**: Web UI, API, package selection
**Related**: [ADR: Package Picker UX](adr-package-picker-ux.md), [ADR: Web UI and API Tech Stack](adr-web-ui-tech-stack.md), [ADR: Integrate EdgePack](adr-edgepack-integration.md)

---

## Summary

ICT will classify package names with a versioned, embedded YAML manifest and a
small classifier owned by the ICT Web UI service. Classification will be
orthogonal to repository indexes, image templates, dependency resolution, and
package installation.

The classifier will support four maintained classes:

- `platform-enablement`
- `standard-os`
- `integration-support`
- `developer-debug`

Every other package will be returned as `unclassified`. The classification will
be attached to package-search and package-lookup responses, included in Edge
Pack responses, and available through a batch-only REST operation for arbitrary
package lists. The search API will accept a classification filter and apply it
before pagination so a user can request only platform-enablement packages in a
single page request.

The first implementation will classify package names, not package versions.
Matching will be generic to DEB and RPM names and independent of which
repository supplied a package. Optional OS scope will permit a name to be
classified differently for targets that genuinely use the same name for
different purposes. Repository, template, and build semantics will remain
unchanged.

## Context

### Current package flow

The Advanced template builder presents packages from several surfaces:

- repository browse and search through `GET /api/v1/packages/search`
- cross-repository streaming search through
  `GET /api/v1/packages/search/stream`
- batched lookup of a known name list through the same search endpoint's
  `names` query parameter
- Edge Pack capability groups through `GET /api/v1/edge-pack`
- packages already present in a matched template, returned as part of template
  composition

Repository package data is loaded from DEB `Packages` indexes and RPM repository
metadata by `internal/api/service/pkgindex`. Those indexes expose a small
package-search model containing the name, version, description, architecture,
and repository identity. The Web UI receives deduplicated
`PackageSearchResult` values through the mapping layer; the service does not
currently preserve native APT or DNF package-group metadata in this model.

A package can therefore originate from a template, an OSV repository, an
internal PPA, an Edge Pack repository, Kobuk, or another configured DEB or RPM
repository. Template annotation is not a reliable source of classification
because transitive packages and packages discovered later in repository
indexes never pass through the template annotation. Native DEB or RPM metadata
is also not a complete common vocabulary: fields and section names differ by
ecosystem, and they do not express ICT's product-level distinction between
platform enablement, integration support, and developer tooling.

Without classification, the Packages step exposes a repository catalog that
may contain thousands of entries. A user interested only in platform packages
must infer that intent from package names and descriptions, then repeatedly
scroll or search. This creates cognitive overload and makes platform layers
harder to isolate.

### Requirements

1. The classification is usable by both the core ICT API and the Web UI without
   coupling the classifier to React components or repository parsers.
2. One package search or page request contains enough classification data for
   the UI to render and filter that page. Filtering must occur before backend
   pagination.
3. A caller can classify an arbitrary package-name list in one REST request,
   including names that are not currently returned by a package index.
4. DEB and RPM packages use the same classification contract and classes.
5. Unknown names receive an explicit `unclassified` result and are not hidden by
   default.
6. Existing package resolution, version ordering, repository enablement,
   template composition, and installation behavior remain unchanged.
7. The manifest can be reviewed and updated without changing Go or TypeScript
   code for routine additions.
8. Classification does not claim support, compatibility, security approval, or
   repository trust. It is presentation and navigation metadata only.

## Decision

### 1. Add a package-name classifier as a small independent service component

ICT will add a classifier beside the Web UI service, with no dependency on
repository network access, package-manager clients, templates, or the package
index cache. Its inputs are package names plus optional target context. Its
output is a stable classification identifier and the corresponding display
metadata.

The initial internal contract will be equivalent to:

```go
func (c *Classifier) Classify(name string, target PackageTarget) Classification
func (c *Classifier) ClassifyAll(names []string, target PackageTarget) []PackageClassification
```

`PackageTarget` initially contains an optional OS identifier. Package version,
repository, and architecture are deliberately absent from the matching key in
the first version. This keeps one logical package in one class across DEB and
RPM mirrors and avoids a manifest explosion for package releases. Classification
is attached after repository results have been parsed and deduplicated, so the
classifier does not change package indexing or native version comparison.

The service will load and validate the classifier once at startup. The compiled
rules will be immutable and safe for concurrent request handling. No rule
resolution will perform file or network I/O per request.

### 2. Keep the source of truth in a versioned YAML manifest

The embedded default manifest will be named
`internal/api/service/data/package-classifications.yaml`, following the
existing embedded Web UI catalog pattern used for repository and Edge Pack
data. A future service configuration override may be added for testing or
controlled deployment, but it is not required for the first implementation.
The embedded copy remains the default and ensures that classifications always
ship with the ICT binary.

The manifest will use this structure:

```yaml
schemaVersion: 1
classifications:
  - id: platform-enablement
    displayName: Platform enablement
    description: Drivers, firmware, runtimes, and platform-specific support packages
  - id: standard-os
    displayName: Standard OS
    description: Base distribution and generally applicable operating-system packages
  - id: integration-support
    displayName: Integration support
    description: Packages that connect ICT, applications, hardware services, or external stacks
  - id: developer-debug
    displayName: Developer and debug
    description: Compilers, SDKs, symbols, diagnostics, tracing, and debugging tools
  - id: unclassified
    displayName: Unclassified
    description: No maintained classification rule matched this package
rules:
  - classification: platform-enablement
    exact:
      - intel-edge-base-standard
      - intel-edge-graphics-core
    patterns:
      - edge-*-dkms
    os: [ubuntu24, ubuntu26]
  - classification: integration-support
    exact:
      - intel-edge-media-gst
    patterns:
      - ros-*
  - classification: developer-debug
    exact:
      - build-essential
      - cmake
      - gdb
    patterns:
      - "*-dev"
      - "*-devel"
      - "*-dbg"
      - "*-debug"
  - classification: standard-os
    exact:
      - curl
      - openssl
      - systemd
```

Names shown above are examples, not a proposed complete inventory. The manifest
is deliberately not an inventory of every package in a repository. It is a
reviewable set of exact names and narrow glob patterns for packages whose
product-layer role is understood.

Manifest rules are resolved in this order:

1. Matching exact-name rules whose `os` scope includes the requested target.
2. Matching exact-name rules with no `os` scope.
3. Matching pattern rules whose `os` scope includes the requested target.
4. Matching pattern rules with no `os` scope.
5. `unclassified` when no rule matches.

Within an equivalently scoped rule level, manifest order is the documented
precedence. Startup validation rejects duplicate classification identifiers,
unknown classification references, malformed globs, duplicate exact names at the
same scope, and empty rules. CI fixtures will test important overlaps, such as a
platform package that would also match a general developer suffix. Exact names
must be used for intentional exceptions to broad patterns.

Patterns use shell-style `*`, `?`, and character classes rather than regular
expressions. They are case-sensitive. Package names are matched exactly as
reported by the native repository index, without stripping epochs, revisions,
architectures, or package versions because those are not part of the search
name. If the repository parsers later need a canonical name normalization, it
must be represented once in the classifier input contract and covered by tests
for both DEB and RPM.

The five identifiers above, including `unclassified`, are the v1 wire contract.
A manifest rule may not invent a new classification identifier: adding one is
an OpenAPI-compatible but product-visible contract change that requires an API
and UI update. Routine package additions only change manifest data.

### 3. Enrich package results at one shared response boundary

`PackageSearchHit` will carry the classifier result. Search, browse, lookup, and
SSE stream responses will be enriched through the common package mapping path,
not by each repository parser. The OpenAPI `PackageSearchResult` will gain a
required `classification` field:

```yaml
classification:
  type: string
  enum:
    - platform-enablement
    - standard-os
    - integration-support
    - developer-debug
    - unclassified
```

The field is required from a new ICT backend. Older backends or older saved
client payloads remain a compatibility concern for the Web UI and may be treated
as `unclassified` until the two components are deployed together.

Edge Pack packages will use the same field and the same classifier. Packages
already included by a template will be classified by the batch operation or a
future enriched compose response; the template schema itself will not gain
classification annotations. The latter is intentional: derived UI metadata
must not become build semantics.

The classifier result will also include a manifest version in the top-level
classification API response, but not on every package row. This allows clients
to validate cache age without multiplying the package payload.

### 4. Filter before pagination

`GET /api/v1/packages/search` and
`GET /api/v1/packages/search/stream` will accept an optional repeatable
`classification` query parameter. Values are classification identifiers.
Omitting the parameter preserves current behavior. Supplying one or more values
returns only matching packages and, for the non-streaming endpoint, calculates
`total` after classification filtering but before `limit`/`offset`.

This ordering is required. Filtering only the current page in React would produce
sparse or empty pages and would make a platform-only view unreliable across a
large repository. The Web UI will send the selected filter with the normal
search or browse request, so it does not add a REST transaction per visible row
or per selected package.

The Web UI keeps `unclassified` visible in the default "All" view. When the
user selects a specific class, that class is passed to the backend and only
matching rows are rendered. A separate `Unclassified` filter is available for
manifest-maintenance and discovery scenarios; it is not silently treated as
missing or filtered out.

The existing SSE route will classify each repository batch before emission. The
UI still merges repository batches as it does today. This preserves the
low-latency streaming behavior because matching is in-memory and does not wait
for repository or network lookups beyond those already required by the search.

### 5. Add one batch classification REST operation for non-index package lists

ICT will add `POST /api/v1/package-classifications` for callers that already
have package names but not a `PackageSearchResult` to classify. The request is
manifest-only: it never queries a repository and never resolves a package
version.

```json
{
  "os": "ubuntu24",
  "packages": [
    "intel-edge-base-standard",
    "curl",
    "gdb",
    "not-yet-known"
  ]
}
```

The response is one entry per unique input name, preserving request order, and
always includes unknown names:

```json
{
  "manifestVersion": 1,
  "packages": [
    {
      "name": "intel-edge-base-standard",
      "classification": "platform-enablement"
    },
    {
      "name": "curl",
      "classification": "standard-os"
    },
    {
      "name": "gdb",
      "classification": "developer-debug"
    },
    {
      "name": "not-yet-known",
      "classification": "unclassified"
    }
  ]
}
```

The endpoint will have a bounded batch size, consistent with the existing
package lookup limit, and validate duplicate or blank names according to the
existing API error format. The Web UI can use it once for packages that come
from a source other than the already-enriched search response, such as a
matched template's package list. It must not issue one classification request
per row.

A read-only companion such as `GET /api/v1/package-classifications` may expose
the available identifiers, labels, descriptions, and manifest version for
filter controls. That response is highly cacheable. Whether labels are fetched
or bundled with the client is an implementation detail; the identifiers emitted
on packages remain server-owned and stable.

### 6. Keep the Web UI's filter state and package-selection state separate

Classification is a view concern. Selecting a filter must not enable or disable
a repository and must not add, remove, pin, or unpin a package. Hiding a
selected package in a filtered view does not remove it from the selection.

The package-selection store remains keyed by package name, version, and
repository as it is today. The classification controls only the requested
search filter and the presentation of returned metadata. Review and selected
package views continue to show selected packages even when they are excluded by
the active browse filter.

## Current Extension Points

This decision extends the following existing boundaries without changing their
fundamental ownership:

| Existing component | Extension |
| --- | --- |
| `PackageSearchHit` in the API service | Carry a classification identifier alongside deduplicated package index data |
| Common OpenAPI mapping for search results | Populate wire classification for normal and SSE responses |
| `PackageSearchResult` OpenAPI schema and Web UI type | Add the classification field |
| Search handler/service | Accept classification filters and apply them before pagination |
| Edge Pack package mapping | Apply the same classifier to Edge Pack package names |
| Web UI Packages step | Add a classification filter and consume classifications already present in each response |
| Embedded service data catalogs | Add the versioned package-classification manifest |

No change is required in the DEB or RPM index parsers, native version comparators,
repository catalog format, package installer, image template schema, or ICT
build pipeline.

## Proposed API Evolution

The first implementation should make the following small, additive contract
changes:

1. Add the `classification` enum field to `PackageSearchResult`.
2. Add `classification` to the Edge Pack package and included-package forms
   that are displayed as selectable or inspectable packages.
3. Add an optional repeatable `classification` query parameter to package
   search and streaming-search operations.
4. Add the batch POST operation for arbitrary name lists.
5. Regenerate the Go OpenAPI types and update the hand-maintained Web UI types.

Search results, rather than repository definitions, own the classification
field because the same repository can contain packages from several product
layers. Attaching a classification to the repository would be coarse and would
incorrectly classify OS, platform, integration, and debugging packages from a
single repository together.

## Consequences

### Positive

- A platform-only browse is one backend search/page request, so UX latency is
  determined by the existing repository indexes rather than by per-package
  calls.
- The classifier works for package names from templates, DEB indexes, RPM
  indexes, internal repositories, PPAs, and curated capability lists.
- Native repository parsing and ICT's installation path remain unchanged.
- Classification can initially be sparse and improve incrementally; unmatched
  packages remain visible as `unclassified`.
- The manifest is reviewable data, can have small pull requests, and does not
  require frontend logic changes for routine package additions.
- A common REST operation allows future non-Web-UI consumers to use the same
  definitions without importing Go internals or frontend constants.

### Trade-offs

- Maintainers must update the manifest when product package names change or a
  new high-value package family is added.
- Broad patterns can misclassify packages. Exact overrides, focused patterns,
  startup validation, and classification tests are required safeguards.
- Name-only classification cannot distinguish two products that deliberately
  reuse the same name for meaningfully different content. If that becomes
  common, the contract must add explicit target or repository scope rather than
  embedding a heuristic in the UI.
- `unclassified` does not mean unimportant or unsupported. UI labels and
  documentation must avoid implying trust or correctness from a classification.
- A classification-only filter is not dependency-aware. Filtering to platform
  packages does not hide their standard-OS or developer dependencies during
  installation; it only controls what is displayed for browsing.

## Alternatives Considered

### Annotate image templates

Rejected as the primary source of truth. Template annotations cover only
explicit template entries, become duplicated across templates, and omit
transitive packages or packages discovered in additional repositories. They
also mix presentation data into the build input and would encourage annotation
drift when templates inherit or override one another.

### Derive classification from DEB sections or RPM groups

Rejected as the only mechanism. Native metadata differs across package managers,
repositories, and releases. It can supplement descriptions in the future, but
it does not reliably encode ICT-specific platform, integration, and developer
layers. A user-facing classification must be stable across package ecosystems.

### Classify packages with a browser-local hard-coded map

Rejected. It creates a second copy of ICT policy in TypeScript, cannot serve
other API consumers, and forces a frontend release for every manifest update.
It can still cache the server-provided classification catalog for display
labels, but the matching decision remains in core ICT.

### Make one request per package classification

Rejected for UX and efficiency reasons. Search responses can carry the result at
no meaningful additional I/O cost, and the arbitrary-list endpoint supports
hundreds of names in a bounded batch. Per-package calls would amplify request
count for repositories containing thousands of packages.

### Use the selected repository as the classification

Rejected. A repository is package provenance, while a classification is product
layer. A platform repository can contain runtime, integration, and debugging
artifacts, and a standard OS repository can carry packages that provide platform
support or development tools.

### Add classification directly to package repository indexes

Rejected for the first version because it would couple search-index caching to a
policy manifest and cause unnecessary index-cache invalidation. Classification
is applied to parsed results and remains independently reloadable or replaceable
in a later deployment model.

## Implementation and Validation Notes

The implementation can be delivered incrementally without changing the build
pipeline:

1. Add the manifest loader, validation, and table-driven classifier unit tests.
   Cover exact matches, scoped matches, pattern matches, precedence, duplicate
   names, malformed globs, DEB names, RPM names, and the `unclassified` fallback.
2. Add the internal package-classification API and the batch REST operation.
3. Enrich package search, lookup, and Edge Pack responses in their shared
   mapping or service assembly path.
4. Add classification filtering before pagination and to each SSE repository
   batch; test filtered totals and offsets.
5. Add the Web UI filter control and badges/labels. Keep selected packages
   visible in the review and selection surfaces regardless of the active browse
   filter.
6. Verify browse, search, lookup, and stream behavior against at least one DEB
   and one RPM target with mixed classified and unclassified packages.

A manifest change should fail CI if its schema is invalid or if a maintained
classification fixture changes unexpectedly. The initial manifest should be
small and curated. It is better to return `unclassified` than to promise broad
coverage through patterns that encode guesses.

## Future Extensions

The v1 design intentionally leaves these options open:

- optional repository scope when the same package name is used differently by
  incompatible sources
- optional architecture or package-manager scope for genuinely target-specific
  classifications
- a generated classification report for repository inventories and manifest
  maintenance
- confidence or provenance on a classification result, if rules begin to be
  generated rather than maintained by people
- a second-level taxonomy beneath `platform-enablement` or
  `integration-support`, without replacing the stable top-level filter classes
- live reload of an operator-supplied manifest after atomic validation, if an
  embedded-only update cycle proves too slow

These extensions must not require package annotations in templates and must not
move classification into the dependency resolver or installer.

## Decision Outcome

Proceed with a sparse, versioned YAML classification manifest, an in-memory ICT
classifier, enrichment of existing package responses, backend filtering before
pagination, and a bounded batch REST classification operation. This satisfies
the Web UI's low-transaction filtering goal while keeping classification
presentation metadata independent from core package resolution and image build
semantics.
