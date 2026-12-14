// Types mirroring api/v1/openapi-template-builder.yaml. Hand-written and kept
// wire-compatible with the spec (which the Go server types are generated from).
//
// Follow-up: these could be generated with openapi-typescript. Not adopted yet
// because its output uses a nested `components['schemas'][...]` shape that isn't
// a drop-in for the named interfaces this module exports, so switching would
// mean reshaping every consumer. The `kernel?` fields below are forward-looking
// UI state the backend currently ignores (not in the spec).

export interface Option {
  id: string
  displayName: string
}

// What the current user may do. The UI shows a feature only when its
// capability is true.
export interface Capabilities {
  // The Advanced tab may offer Author mode, which edits a whole template.
  authoring: boolean
}

export interface Session {
  capabilities: Capabilities
}

// A use case. skuLabel renames the SKU dropdown for a use case whose second
// choice is something else, such as a kernel version.
export interface Vertical extends Option {
  skuLabel?: string
  // Ask for the platform before the SKU, for a use case whose SKU choices
  // depend on the platform (such as kernel versions).
  platformFirst?: boolean
}

export interface Target {
  id: string
  displayName: string
  os: string
  arch: string
}

export interface Combination {
  vertical: string
  sku?: string
  platform: string
  os: string
  // Optional kernel choice: a variant ("standard" | "rt") or a version (a BKC
  // type's kernel versions). Present only where the selection offers one; the
  // UI shows the kernel selector only then.
  kernel?: string
  imageType: string
  template: string
}

// A SKU. kernelLabel names the kernel dropdown its combinations offer, such
// as "Upstream Kernel Version".
export interface Sku extends Option {
  kernelLabel?: string
}

export interface Manifest {
  combinations: Combination[]
  verticals: Vertical[]
  skus: Sku[]
  platforms: Option[]
  targets: Target[]
  // Display names for the kernel ids combinations use.
  kernels?: Option[]
}

export interface ComposeRequest {
  vertical: string
  sku?: string
  platform: string
  os: string
  kernel?: string
  imageType: string
  // A template opened in Author mode, used in place of the matched template's
  // own file. Omitted means use the matched file.
  templateYaml?: string
  // Overrides an overlay template's base image (baseline.source.path), as an
  // absolute path on the server. Omitted means "not overridden".
  baseImage?: string
  // Advanced-mode override for the matched template's image.name. Omitted (not
  // just empty) means "not overridden" — the backend resolves the curated
  // template directly rather than generating an override delta for it.
  imageName?: string
  // Packages picked in the Packages step, already encoded (see encodePackage in
  // store.ts): a bare name floats to whatever the repo publishes, `name_version`
  // pins that exact version. Emitted into the delta's systemConfig.packages.
  packages?: string[]
  // Repository ids the user enabled. Each becomes a packageRepositories entry in
  // the delta, so a package from a repo the curated template doesn't configure
  // can still resolve. Base repos (enabledByDefault) need not be sent.
  repos?: string[]
  // The Disk step's edited disk block, emitted into the delta's `disk`.
  // Omitted (not just empty) means "not overridden".
  //
  // Must be the COMPLETE block, not a diff: the extends merge replaces `disk`
  // wholesale (internal/config/merge.go) rather than merging field by field the
  // way it unions package lists, so a partial block would drop whatever it
  // omits — the parent's whole partition table included. toDiskConfig() emits a
  // complete block because the model is seeded from the resolved template.
  disk?: Record<string, unknown>
  // Logins for template users the template itself leaves without one. Emitted
  // into the delta's systemConfig.users. Omitted means "none supplied".
  credentials?: CredentialInput[]
  // Accounts to create that the template does not declare. Unlike credentials,
  // these carry the account's full configuration (groups, sudo, shell, …).
  users?: NewUserInput[]
  // The template's own commands in the order the CMD Config step left them.
  // Must name exactly the template's commands, reordered. Omitted means "not
  // reordered". Not part of the delta: the server builds a reordered copy of
  // the template instead, since a delta's commands are appended to its
  // parent's.
  commands?: string[]
}

// One run of a template's own commands and the comment that describes it (see
// api/v1/openapi-template-builder.yaml).
export interface CommandSection {
  // The comment above the run's first command, '#' markers stripped. Absent
  // when no comment describes it, which makes the command a section of its own.
  comment?: string
  commands: string[]
}

// A login supplied for one user the curated template already declares. Either
// field satisfies the account on its own; sending neither is rejected.
export interface CredentialInput {
  // Must name a user the template declares — this never creates an account.
  user: string
  // Plain text. The backend hashes it (SHA-512 crypt) before it reaches disk
  // and redacts it from the compose response, so it is never echoed back.
  password?: string
  // One authorized_keys line, checked server-side with the OpenSSH parser.
  sshAuthorizedKey?: string
}

// An account to create that the template does not declare. The backend rejects
// a name the template already has — a login for one of those is a
// CredentialInput instead, so an existing account's privileges are never
// changed by accident. Mirrors the template's own user fields, minus the ones
// a browser cannot supply (host key-file paths, hash algorithm).
export interface NewUserInput {
  user: string
  password?: string
  sshAuthorizedKey?: string
  sudo?: boolean
  groups?: string[]
  shell?: string
  home?: string
  startupScript?: string
  passwordMaxAge?: number
}

// One account in the resolved template, and whether it has a login. Every
// account is listed, not only privileged ones — a CredentialInput is accepted
// for any of them. An entry with required: true and satisfied: false blocks a
// build until a matching CredentialInput is supplied — the backend rejects
// the build up front. A required: false entry may still optionally be given
// one.
export interface CredentialRequirement {
  user: string
  sudo: boolean
  required: boolean
  satisfied: boolean
}

export interface ComposeSummary {
  // Selection echo
  vertical: string
  sku: string
  platform: string
  os: string
  imageType: string
  // The selection's kernel, when it offers one.
  kernel?: string
  // Template-derived
  imageName: string
  imageVersion: string
  description: string
  architecture: string
  kernelVersion: string
  packageCount: number
  diskSize: string
  partitionCount: number
  partitionTable: string
  hostname: string
  baseImage?: string
  // True when baseImage is a local path that isn't a file on the server.
  baseImageMissing?: boolean
  // What the Advanced tab changed relative to the matched template. Absent
  // when nothing was overridden.
  advanced?: AdvancedChanges
}

export interface AdvancedChanges {
  imageName?: string
  baseImage?: string
  // Added packages; a `name_version` entry is a pinned version.
  packages?: string[]
  repos?: string[]
  disk?: DiskChangeSummary
  // Accounts created that the template does not declare.
  newUsers?: string[]
  // Template accounts a login was supplied for (names only, never secrets).
  credentialsFor?: string[]
  // The template's own commands run in a changed order.
  commandsReordered?: boolean
}

export interface DiskChangeSummary {
  size?: string
  partitionTable?: string
  partitions?: DiskPartitionSummary[]
}

export interface DiskPartitionSummary {
  id?: string
  fsType?: string
  mountPoint?: string
  start?: string
  end?: string
}

export interface ComposeResponse {
  template: string
  yaml: string
  summary: ComposeSummary
  // The generated extends delta, verbatim — only what this request overrode.
  // Absent when nothing was overridden, since no delta is generated then.
  deltaYaml?: string
  // The curated template resolved *without* this request's overrides, so the
  // baseline can be shown beside the delta that modifies it. Absent when there
  // are no overrides, because `yaml` already is the base.
  baseYaml?: string
  // The matched template file exactly as written, comments included, for
  // Author mode to edit. Sent only when the session grants authoring.
  templateYaml?: string
  // The matched template's own package list, before this request's overrides
  // are applied. Present even when the request carries no overrides, so the
  // Packages step can show "already included" packages alongside whatever
  // the user is adding.
  basePackages?: string[]
  // The privileged accounts in the resolved template and whether each has a
  // login. Any entry with satisfied: false must be covered by a credentials
  // entry on the request before a build will start.
  credentials?: CredentialRequirement[]
  // Ids of the catalog repositories the matched template itself installs from
  // (its packageRepositories through extends and the default config), before
  // this request's overrides. The Packages step shows them as in use.
  templateRepos?: string[]
  // Entries for those of templateRepos GET /package-repos doesn't list, such
  // as a vendor snapshot only this template uses. Their ids work in package
  // searches like a catalog id.
  templateOnlyRepos?: PackageRepo[]
  // The template's own commands grouped by their comments, always in the
  // template's order (never the request's), so the CMD Config step has the
  // original to show a reorder against. Absent when it runs none.
  commandSections?: CommandSection[]
  // Present when the resolved template downloads OEP Installer files, which
  // may need a GitHub token for a private repository.
  oepInstaller?: OEPInstallerInfo
}

// Whether a template downloads OEP Installer files, and whether the server
// already gives builds a GitHub token for them.
export interface OEPInstallerInfo {
  uses: boolean
  serverToken: boolean
}

// One issue from POST /templates/validate: a schema/semantic problem tied to a
// field path. severity distinguishes a blocking error from an advisory warning.
export interface ValidationIssue {
  path: string
  message: string
  severity: 'error' | 'warning'
}

// Result of validating an edited template. A failed validation is still a
// successful 200 call — `valid` reports the outcome; `errors`/`warnings` carry
// the per-field issues. Backs PR 2 onward; the endpoint returns 501 until then.
export interface ValidationResponse {
  valid: boolean
  errors?: ValidationIssue[]
  warnings?: ValidationIssue[]
}

// One repository the Advanced tab can enable/disable (from GET /package-repos).
// enabledByDefault seeds the toggle; priority breaks ties when a package exists
// in multiple repos (higher wins).
export interface PackageRepo {
  id: string
  displayName: string
  url: string
  description?: string
  enabledByDefault: boolean
  priority?: number
  // Whether the repo defines any "frequently used" packages, i.e. whether a
  // curated search can return anything for it. The list itself stays
  // server-side; this only says whether the toggle is worth offering.
  hasCuratedPackages?: boolean
  // Whether the catalog knows a GPG signing-key URL for this repo. When false,
  // enabling it emits a packageRepositories entry with no key, so a build
  // fetches its packages without verifying the repo's signature. The key URL
  // itself stays server-side; this only says whether to warn.
  hasSigningKey?: boolean
}

export interface PackageRepoList {
  repos: PackageRepo[]
}

// One package search hit (from GET /packages/search): name + latest version +
// description, plus the repository it came from.
// One available version of a package and the repository providing it. Pinning
// a version therefore also picks a repository.
export interface PackageVersion {
  version: string
  repository: string
}

export interface PackageSearchResult {
  name: string
  version: string
  description?: string
  repository: string
  // Every version found, newest first (server-ordered by the target's own
  // version rules, not string order). `version`/`repository` mirror
  // `versions[0]`. Optional because a repository can be searched by an older
  // backend that predates the field.
  versions?: PackageVersion[]
}

export interface PackageSearchResults {
  query: string
  total: number
  packages: PackageSearchResult[]
  // Repos with an index the server couldn't load, so their packages may be
  // missing from `packages`. Absent when every index loaded (and from an
  // older backend that doesn't report it).
  unavailableRepos?: string[]
}

// The Edge Pack grouping for one target (from GET /edge-pack): the same
// packages the repository browser offers, arranged by what they let an image do
// rather than by where they come from. Both surfaces write into one selection.
export interface EdgePack {
  id: string
  displayName: string
  description?: string
  // The PackageRepo id every package in the pack resolves from. Selecting a
  // package must enable this repo, exactly as picking a search hit enables the
  // repo it came from — otherwise the package cannot resolve at build time.
  repo: string
  // False when `repo` isn't offered for this target at all, i.e. the pack can't
  // be used here. The UI says so rather than rendering an empty domain grid.
  repoAvailable: boolean
  // The runtime flavours a domain's packages sit on top of. Common to every
  // domain rather than owned by one, which is why they're listed here and not
  // per-domain. No domain is selectable until one is chosen.
  baseRuntimes: EdgePackBaseRuntime[]
  domains: EdgePackDomain[]
  // True when the server answered before the repository index arrived; ask again for the versions.
  versionsPending?: boolean
}

export interface EdgePackBaseRuntime {
  id: string
  displayName: string
  package: EdgePackPackage
  // False means shown but unselectable; unavailableReason always says why.
  available: boolean
  unavailableReason?: string
  // Repository ids to enable alongside the pack's own when this runtime is
  // selected — the runtime metapackage pulls in profiles whose dependencies the
  // pack repository does not carry. Same contract as EdgePackDomain's.
  requiresRepos?: string[]
  // What the runtime's metapackage installs, read from its Depends in the pack
  // repository's index. Display-only — the runtime installs these regardless,
  // so none of them is selectable. Absent while the index is unreachable or
  // still loading.
  includes?: EdgePackIncludedPackage[]
}

// One package a base runtime installs by dependency. A dependency that is
// itself an Edge Pack metapackage carries its own `includes`; one already
// expanded elsewhere in the tree is listed without them.
export interface EdgePackIncludedPackage {
  name: string
  description?: string
  // Absent for a package the pack repository doesn't publish, e.g. one from
  // the base distribution.
  version?: string
  includes?: EdgePackIncludedPackage[]
}

export interface EdgePackDomain {
  id: string
  displayName: string
  description?: string
  // False when this target can't select the domain — it doesn't publish it, or
  // a repository in requiresRepos isn't offered here. It is still sent, so the
  // UI shows it locked with the reason rather than hiding a capability that
  // exists on other targets.
  available: boolean
  unavailableReason?: string
  // Repository ids to enable alongside the pack's own when this domain is
  // picked. A metapackage can depend on packages published somewhere the pack
  // repository doesn't carry, and selecting it without that repository yields a
  // template that can't resolve at build time.
  requiresRepos?: string[]
  // A package can belong to more than one domain, so per-domain counts can sum
  // to more than the pack's distinct total — count unique names, never the sum.
  packages: EdgePackPackage[]
}

export interface EdgePackPackage {
  name: string
  description?: string
  // Absent when the pack's repository index was unreachable or doesn't carry
  // the package. The package stays selectable at "latest", which is what an
  // unpinned pick means anyway — only the version chips are lost.
  version?: string
  versions?: PackageVersion[]
}

export interface BuildAccepted {
  buildId: string
  status: string
  logsUrl: string
}

// One build output. type is whatever the server reported (the ArtifactType enum
// in api/v1/openapi-template-builder.yaml) and is displayed verbatim — the UI
// must never infer it from the file name, or an SBOM reads as an image. 'unknown'
// is the server's own label for an output it could not classify; a server newer
// than this bundle can also send a type not in this union, which is why
// artifactTypeLabel below falls back to showing the raw string.
export interface Artifact {
  name: string
  type: 'image' | 'sbom' | 'unknown' | (string & {})
  path: string
  size?: string
}

// artifactTypeLabel renders an artifact's type for display. Unrecognised and
// missing types are surfaced rather than defaulted to IMAGE, so a new server-side
// artifact type is visibly unclassified instead of silently mislabelled.
export function artifactTypeLabel(type: string | undefined): string {
  const t = (type ?? '').trim()
  return t === '' ? 'UNKNOWN' : t.toUpperCase()
}

// artifactKindLabel names what an artifact is for the Artifact column of the
// compose view: "Image" or "Bill of Materials". It goes by the server-reported
// type only, so any other type still shows up as itself, via artifactTypeLabel.
export function artifactKindLabel(type: string | undefined): string {
  switch ((type ?? '').trim()) {
    case 'image':
      return 'Image'
    case 'sbom':
      return 'Bill of Materials'
    default:
      return artifactTypeLabel(type)
  }
}

// Teardown-residue warning surfaced when a cancelled/failed build may have left
// the machine in a state needing manual cleanup. kind distinguishes a
// cancellation-failure (the cancel signal couldn't be delivered) from a
// cleanup-failure (ICT ran but reported leftover mounts/loop devices). detail
// carries the remediation hint (the failing kill error, or ICT's mount/loop lines).
export interface ResidualIssue {
  kind: 'cancellation-failure' | 'cleanup-failure'
  detail: string
}

// The server's six build states, verbatim (the BuildStatus schema in
// api/v1/openapi-template-builder.yaml). Shared by every component that reports
// or renders a build's lifecycle so a new state can't be handled in one place
// and silently dropped in another. 'idle' is a UI-only state meaning "no build
// owns the session right now".
export type BuildStatus =
  | 'idle'
  | 'not-started'
  | 'running'
  | 'cancelling'
  | 'cancelled'
  | 'success'
  | 'failed'

// isActiveStatus reports whether a build is still in flight — the server holds
// the single-build slot in exactly these states, so this is what gates starting
// another compose and what drives history polling.
export function isActiveStatus(s: string): boolean {
  return s === 'not-started' || s === 'running' || s === 'cancelling'
}

// Reproducibility/troubleshooting metadata for a build: the exact command that
// ran, the resolved template (+ a download URL), and the per-build directories.
export interface BuildDetails {
  buildId: string
  status: string
  command: string
  template: string
  templateUrl: string
  // On-disk path of the template this build ran against — the archived resolved
  // copy for an Advanced-mode build, the curated template otherwise.
  templatePath?: string
  workDir: string
  cacheDir: string
  summary?: ComposeSummary
  hasLogFile: boolean
  errMsg?: string
  // Partial outputs left on disk after a fail/cancel (with on-disk path).
  artifacts?: Artifact[]
  // Teardown-residue warning, when cleanup left something behind.
  residual?: ResidualIssue
}

// One row in the compose history list.
export interface HistoryItem {
  id: string
  status: string
  template: string
  createdAt: string
  summary?: ComposeSummary
}

// Response to POST /builds/{id}/cancel. residual is present when the cancel was
// accepted but the signal could not be delivered — the build stays 'cancelling',
// so this is the only place that failure surfaces promptly.
export interface CancelAccepted {
  buildId: string
  status: string
  residual?: ResidualIssue
}

export interface BuildComplete {
  status: 'success' | 'failed' | 'cancelled'
  artifacts?: Artifact[]
  message?: string
  residual?: ResidualIssue
}
