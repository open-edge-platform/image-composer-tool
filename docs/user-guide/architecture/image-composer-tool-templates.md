# Image Template Reference

<!-- markdownlint-configure-file {"MD051": false, "MD060": false} -->

Templates are YAML files that define what goes into a custom OS image, the
target platform, packages, disk layout, users, and build-time customizations.
This document is the authoritative field-by-field reference for the template
format.

For a conceptual overview of how templates fit into the build pipeline, see
[Understanding the Build Process](./image-composer-tool-build-process.md).

## Table of Contents

- [Image Template Reference](#image-template-reference)
  - [Table of Contents](#table-of-contents)
  - [How Templates Work](#how-templates-work)
  - [Quick Start Example](#quick-start-example)
  - [Top-Level Structure](#top-level-structure)
  - [Field Reference](#field-reference)
    - [`metadata`](#metadata)
    - [`image` (required)](#image-required)
    - [`target` (required)](#target-required)
    - [WSL-Compatible Images](#wsl-compatible-images)
    - [`baseline`](#baseline)
      - [`baseline.source`](#baselinesource)
        - [SBOM generation (overlay mode)](#sbom-generation-overlay-mode)
    - [`overlayPolicy`](#overlaypolicy)
    - [`disk`](#disk)
      - [`disk.artifacts[]`](#diskartifacts)
      - [`disk.partitions[]`](#diskpartitions)
    - [`packageRepositories`](#packagerepositories)
    - [`systemConfig`](#systemconfig)
      - [`systemConfig.kernel`](#systemconfigkernel)
      - [`systemConfig.bootloader`](#systemconfigbootloader)
      - [`systemConfig.network`](#systemconfignetwork)
      - [`systemConfig.immutability`](#systemconfigimmutability)
      - [`systemConfig.fde`](#systemconfigfde)
      - [`systemConfig.dkms`](#systemconfigdkms)
      - [`systemConfig.users[]`](#systemconfigusers)
      - [`systemConfig.initramfs`](#systemconfiginitramfs)
      - [`systemConfig.additionalFiles[]`](#systemconfigadditionalfiles)
      - [`systemConfig.configurations[]`](#systemconfigconfigurations)
      - [`systemConfig.proxy`](#systemconfigproxy)
      - [`systemConfig.provisioning`](#systemconfigprovisioning)
      - [`systemConfig.cloudInit`](#systemconfigcloudinit)
      - [`systemConfig.aptPolicy`](#systemconfigaptpolicy)
      - [`systemConfig.oepInstaller`](#systemconfigoepinstaller)
  - [Template Merge Behavior](#template-merge-behavior)
  - [Template Extends (Inheritance)](#template-extends-inheritance)
    - [Syntax](#syntax)
    - [Merge Behavior in a Chain](#merge-behavior-in-a-chain)
    - [Chain Resolution](#chain-resolution)
    - [Limitations and Validation Rules](#limitations-and-validation-rules)
    - [Debugging an Extends Chain](#debugging-an-extends-chain)
    - [See Also](#see-also)
  - [Variable Substitution](#variable-substitution)
- [WSL Required Fields](#wsl-required-fields)
- [Package Repositories](#package-repositories)
  - [Repository Fields](#repository-fields)
  - [Priority Behavior](#priority-behavior)
  - [AllowPackages White List](#allowpackages-white-list)
- [Best Practices](#best-practices)
- [Related Documentation](#related-documentation)

## What Are Templates and How Do They Work?

Templates are predefined build specifications that serve as a foundation for
building operating system images. Here's what templates empower you to do:

- Create standardized baseline configurations.
- Impose consistency across multiple images.
- Reduce duplication of effort.
- Share and reuse common configurations with your team.

The ICT provides default image templates on a per-distribution
basis and image type (RAW vs. ISO) that can be used directly to build an
operating system from those defaults. You can override these default templates
by providing your own template and configure or override the settings and
values you want. The tool will internally merge the two to create the final
template used for image composition.

![image-templates](../_assets/template.drawio.svg)

## How Templates Work

ICT ships **default templates** for each distribution and image
type (raw, ISO, initrd). When you provide a user template, the tool merges it
with the matching default; your values override or extend the defaults. The
merged result is validated against a JSON schema before the build begins.

![image-templates](../_assets/template.drawio.svg)

Default templates live at:

```text
config/osv/<target.os>/<target.dist>/imageconfigs/defaultconfigs/default-<imageType>-<arch>.yml
```

> **Note:** `imageType: img` maps to `default-initrd-<arch>.yml` (there is no
> `default-img-` filename).

You do not need to edit the defaults. You can start from one of the examples in
`image-templates/` and override only what you need.

## Quick Start Example

A minimal user template only needs `image`, `target`, and optionally
`systemConfig` with extra packages:

```yaml
image:
  name: my-edge-device
  version: "1.0.0"

target:
  os: edge-microvisor-toolkit
  dist: emt3
  arch: x86_64
  imageType: raw

systemConfig:
  name: edge
  packages:
    - cloud-init
    - rsyslog
```

Everything else (disk layout, bootloader, kernel, default packages) comes from
the default template for `emt3 / raw / x86_64`.

## Top-Level Structure

A template file has up to five top-level sections plus an optional `metadata`
block:

```yaml
metadata:       # Optional - AI-searchable discovery metadata
  ...
image:          # Required - image name and version
  ...
target:         # Required - OS, distribution, architecture, image type
  ...
baseline:       # Optional - "create" (default) or "overlay" an existing image
  ...
overlayPolicy:  # Optional - overlay-mode policy (only with baseline.mode: overlay)
  ...
disk:           # Optional - disk layout, partitions, output artifacts
  ...
packageRepositories:  # Optional - additional package repositories
  - ...
systemConfig:   # Required in merged template - packages, kernel, users, etc.
  ...
```

> **Note:** **User templates** require only `image` and `target`. The remaining sections
> are merged from the default template if omitted.

---

## Field Reference

### `metadata`

Optional block for AI-powered template discovery. Ignored by the build engine.

| Field | Type | Description |
|-------|------|-------------|
| `description` | string | Human-readable description of the template |
| `use_cases` | string[] | Use cases this template targets |
| `keywords` | string[] | Keywords for search and discovery |

```yaml
metadata:
  description: "Edge device image with container runtime"
  use_cases: ["edge computing", "IoT gateway"]
  keywords: [edge, docker, emt3]
```

---

### `image` (required)

Image identification. Both fields are required.

| Field | Type | Required | Validation | Description |
|-------|------|----------|------------|-------------|
| `name` | string | **Yes** | `^[a-zA-Z0-9]([a-zA-Z0-9\-_]*[a-zA-Z0-9])?$` | Image name (alphanumeric, hyphens, underscores) |
| `version` | string | **Yes** | Semver-like: `1.0.0`, `24.04`, `1.0.0+build1` | Version string |

```yaml
image:
  name: my-edge-device
  version: "1.0.0"
```

---

### `target` (required)

Target platform. All four fields are required.

| Field | Type | Required | Valid Values | Description |
|-------|------|----------|--------------|-------------|
| `os` | string | **Yes** | `azure-linux`, `edge-microvisor-toolkit`, `wind-river-elxr`, `ubuntu`, `redhat-compatible-distro` | Target operating system |
| `dist` | string | **Yes** | See OS constraints below | Distribution identifier |
| `arch` | string | **Yes** | `x86_64`, `aarch64`, `armv7hl` | Target CPU architecture |
| `imageType` | string | **Yes** | `raw`, `iso`, `img`, `wsl2` | Output image format |

**OS → dist constraints:**

| OS | Valid `dist` |
|----|-------------|
| `azure-linux` | `azl3` |
| `edge-microvisor-toolkit` | `emt3` |
| `wind-river-elxr` | `elxr12` |
| `ubuntu` | `ubuntu24`, `ubuntu26` |
| `redhat-compatible-distro` | Any (e.g., `el10`) |

```yaml
target:
  os: ubuntu
  dist: ubuntu24
  arch: x86_64
  imageType: raw
```

### WSL-Compatible Images

Set `target.imageType: wsl2` to compose a WSL-compatible root filesystem.

```yaml
target:
  os: ubuntu
  dist: ubuntu24
  arch: x86_64
  imageType: wsl2
```

For a complete Ubuntu 24 WSL example, see
[`image-templates/ubuntu24/ubuntu24-x86_64-agentic-wsl2.yml`](../../image-templates/ubuntu24/ubuntu24-x86_64-agentic-wsl2.yml).

---

### `baseline`

Selects how the image is assembled. If omitted, the build defaults to **create**
mode (build the image from scratch, the behavior described everywhere else in
this reference). Set `mode: overlay` to instead layer packages onto an existing
baseline disk image without rebuilding it. The baseline may be a RAW image or a
qcow2/vhd/vhdx image, which is converted to RAW before the overlay runs.

| Field | Type | Required | Valid Values | Description |
|-------|------|----------|--------------|-------------|
| `mode` | string | No | `create` (default), `overlay` | Assembly mode |
| `source` | object | **Yes** when `mode: overlay` (must be **absent** for `create`) | — | The baseline image to overlay |

#### `baseline.source`

Identifies the baseline image. Exactly one of `path` or `url` must be set.
The source is copied into the build workspace first and is **never modified in
place**.

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `path` | string | one of `path`/`url` | Local filesystem path to the baseline image (no URI scheme) |
| `url` | string | one of `path`/`url` | `https://` URL of the baseline image; downloaded over TLS before the overlay runs (plain `http` is rejected) |
| `format` | string | No | Baseline image format: `raw`, `qcow2`, `vhd` or `vhdx` (default `raw`). Non-raw formats are converted to RAW before the overlay runs |
| `sbomPath` | string | No | Local filesystem path (no URI scheme) to an externally-supplied SPDX SBOM (JSON) describing the baseline image. Defaults to unset. See [SBOM generation](#sbom-generation-overlay-mode) below |

```yaml
baseline:
  mode: overlay
  source:
    path: /path/to/ubuntu-24.04-base.img
    format: raw
    # Optional: combine this base-image SBOM with the overlay delta to emit a
    # full SBOM. Omit it to use the SBOM embedded in the baseline image, if any.
    sbomPath: /path/to/ubuntu-24.04-base.spdx.json
```

##### SBOM generation (overlay mode)

An overlay build emits SPDX SBOM sidecar files into the build output directory,
alongside the emitted image (`<image-name>-<version>.raw`):

| Artifact | Name | Contents |
|----------|------|----------|
| **Delta SBOM** | `<image-name>-<version>.delta.spdx.json` | Always emitted. Only the overlay-induced package changes — the packages the overlay added and, in `additive-and-upgrade` mode, upgraded. |
| **Complete SBOM** | `<image-name>-<version>.complete.spdx.json` | Emitted only when a base SBOM is available (see below). The full final image inventory — the baseline packages plus the overlay result. When no base SBOM exists the complete document would be identical to the delta, so this sidecar is skipped. |

Both are SPDX 2.3 JSON, the same format the standalone SBOM/inspect tooling uses.
The **complete** SBOM is also embedded inside the image at `/usr/share/sbom`
(replacing the SBOM the image inherited from the baseline, so the in-image
manifest reflects the full final inventory).

The complete SBOM is the union of a **base** SBOM and the overlay delta. Which
base is used follows this order:

1. **`baseline.source.sbomPath` set and valid** — that externally-supplied base
   SBOM is combined with the delta.
2. **`sbomPath` unset** — the SBOM the baseline image itself carries at
   `/usr/share/sbom` is used as the base and combined with the delta.
3. **No base SBOM available** — `sbomPath` is unset or the file is
   absent/unreadable/malformed **and** the baseline image embeds no SBOM — then
   there is no full inventory to build, so the **complete** sidecar is skipped
   (it would be identical to the delta) while the in-image `/usr/share/sbom`
   manifest and the **delta** sidecar are still written. This is never an error:
   the build succeeds.

A missing or malformed `sbomPath` falls back to the baseline-embedded SBOM (then
to delta-only); it does not fail the build. Omitting `sbomPath` entirely
preserves the pre-existing base-resolution behavior. This applies to every
overlay-capable provider (Ubuntu and Debian).

To diff these artifacts against the baseline — the overlay RAW vs the baseline
RAW, or the complete SBOM vs the baseline SBOM — see
[Comparing Overlay Outputs](../get-started/usage-guide.md#comparing-overlay-outputs).

> **Note:** Overlay mode is currently wired end-to-end for the **Ubuntu** and
> **Debian** providers. Targeting a provider without overlay support fails the
> build immediately with a clear message rather than silently falling back to a
> create-mode build. The overlay build is **additive by default**: packages (and their
> transitive dependencies not already present in the baseline) are installed
> into the baseline root, the initramfs is regenerated for the added packages,
> the template's [`systemConfig.configurations`](#systemconfigconfigurations)
> commands and [`systemConfig.additionalFiles`](#systemconfigadditionalfiles) are
> applied, and a grow-only resize — unconditionally expanding to `disk.size`
> first, then auto-sizing further from the resolved packages' installed-size
> metadata, capped at `disk.maxSize` when set — can enlarge the image to fit
> them. Existing baseline packages are not removed unless
> [`overlayPolicy.allowPackageRemoval`](#overlaypolicy) is enabled, which permits a
> conflict-driven removal of a baseline package a to-install package conflicts
> with. The installed bootloader binary and the ESP are never modified regardless
> of policy. The bootable kernel is likewise immutable unless
> [`overlayPolicy.replaceKernel`](#overlaypolicy) is set, which swaps the kernel by
> installing a new one and removing the baseline kernel family (the GRUB **config**
> on the writable root is regenerated to boot it; the bootloader binary and ESP
> still stay untouched).
>
> **OS defaults do not apply.** Unlike a create-mode build, an overlay template is
> **not** merged with the target's create-mode OS default configuration
> (`default-raw-*.yml`). Those defaults describe how to build an image from
> scratch — disk size and partition table, bootloader, kernel, and the base OS
> package set — all of which the baseline image already provides. The overlay
> pipeline reads disk/bootloader/kernel geometry from the detected baseline, not
> from the template, so the effective overlay template is exactly what you declare
> (folded through any `extends:` chain) with nothing inherited from the OS default.
> In particular, an overlay template that omits `disk.size` does not pick up the
> default's `disk.size`. Resize always expands to `disk.size` first (when it is
> set and larger than the baseline) with no separate opt-in, then auto-sizes
> further from the resolved packages' installed-size needs — but only when
> `disk.maxSize` is also set; without it, growth does not extend beyond
> `disk.size` (or the raw baseline, if `disk.size` is also unset); see the
> **Sizing** note below.
>
> **Unsupported systemConfig sections.** Because overlay mode does not re-run the
> boot/system-provisioning stages, the following `systemConfig` sections cannot be
> applied to an overlay build: `hostname`, `network`, `initramfs`, `kernel`,
> `immutability`, `fde`, and `bootloader`. Previously these were silently ignored;
> now setting any of them in an overlay template **fails the build up front** with
> a message naming every offending section. Configure them in the baseline image
> (a `create`-mode build) instead. The overlay-supported `systemConfig` inputs are
> `packages`, `users`, `proxy`, `configurations`, and `additionalFiles`.
>
> **Users in overlay.** `systemConfig.users` is provisioned onto the baseline. A
> requested user that **already exists in the baseline image fails the build up
> front** (an overlay cannot redefine a baseline account); the check is re-run
> immediately before creation, so a name that a package's maintainer script adds
> during install also fails rather than being silently modified. A user's
> `startupScript` must reference a path already present when users are created —
> i.e. shipped by the baseline or installed by an overlay `packages` entry — not a
> file delivered via `additionalFiles`, which are copied later in the overlay
> pipeline.
>
> `home`, `shell`, `passwordMaxAge`, and `sshAuthorizedKeys` are applied in
> overlay builds exactly as in create mode (see
> [`systemConfig.users[]`](#systemconfigusers)), so a service account can be
> pinned to `/usr/sbin/nologin`.
>
> **Sizing:** Growing the image needs no opt-in — `disk.size`/`disk.maxSize`
> are themselves the explicit consent. When `disk.size` is set and larger than
> the baseline, the resize unconditionally expands to it first (a `disk.size`
> at or below the baseline is already satisfied and is a no-op, never an
> error). Package-driven growth **beyond** that floor requires `disk.maxSize`
> to be set: without it, growth does not extend past `disk.size` (or the raw
> baseline, if `disk.size` is also unset), regardless of how much room the
> packages being installed need. When `disk.maxSize` **is** set, the tool
> **auto-sizes** the further growth: it estimates the space the packages need —
> summing each package's reported installed size (Debian `Installed-Size`, RPM
> `<size installed=…>`) with a conservative overhead factor and margin —
> measures the baseline's real free space (crediting the headroom the
> `disk.size` expand itself adds), and grows the image only by the shortfall
> (rounded up), capped at `disk.maxSize`. `disk.maxSize` must always be greater
> than `disk.size`, and requires `disk.size` to also be set — both are rejected
> up front as an invalid configuration otherwise. A configured `disk.maxSize`
> smaller than the resulting `disk.size` floor is likewise rejected up front as
> an impossible constraint. If the computed need exceeds `disk.maxSize`, the
> tool caps at it and logs a warning (the install may then hit "no space left
> on device") — the same outcome as when `disk.maxSize` is unset entirely and
> the packages need more than the floor provides.
>
> If no package reports a size (missing metadata), the tool falls back to
> `disk.maxSize` (or, with no ceiling, stops at the `disk.size` floor). Resize is
> grow-only and never shrinks the image.
>
> **Partial metadata is not treated as complete.** When some (but not all)
> resolved packages report a size, summing only the known ones would understate
> the real need. The tool does not auto-size from that partial estimate: with
> `disk.maxSize` set, it grows straight to that ceiling instead (skipping the
> free-space measurement) and logs a warning that the estimate was incomplete;
> with `disk.maxSize` unset, the build fails up front with an actionable error
> asking you to set one. The measured-shortfall auto-sizing described above,
> capped at `disk.maxSize`, only applies when every resolved package reports a
> size (or none does) — and, as always, only when `disk.maxSize` is set at all.
>
> **Resize constraints.** The grow-only resize extends the **last** partition on
> the disk and its filesystem in place. It is rejected (before any disk mutation,
> with an actionable error) when the root is **not** the last partition, when the
> root sits on **LVM**, and when the root is **LUKS-encrypted** or **dm-verity**
> protected. `ext4`/`ext3`/`ext2` roots are the supported and CI-covered target;
> `xfs` roots use the same code path (`xfs_growfs`) but are **best-effort**: the
> grow sequence has unit-test coverage, but no shipping baseline exercises it
> against a real xfs filesystem in CI/e2e, so treat xfs resize as unverified
> end-to-end. The resize shells out to `growpart` (cloud-guest-utils), `sgdisk`
> (gdisk, GPT only), `resize2fs` (e2fsprogs) or `xfs_growfs` (xfsprogs), and
> `losetup`/`partx` (util-linux); these must be present on the build host, and
> the build fails early with a clear message if any is missing. Resize also
> reads partition start sectors via `lsblk -o PATH,START,TYPE`, which requires
> **util-linux >= 2.38**; Ubuntu 22.04's stock `lsblk`/`resize2fs` are too old
> and not upgradable via `apt` — see the
> [util-linux/e2fsprogs build-from-source instructions](../get-started/prerequisites.md#util-linux-lsblk-and-e2fsprogs-resize2fs).
>
> **Output formats.** Overlay honors [`disk.artifacts`](#diskartifacts) exactly as
> a create-mode build does: every supported output format (`raw`, `qcow2`, `vhd`,
> `vhdx`, `vmdk`, `vdi`, `tar`) and compression build mode is available. The
> overlay always produces a RAW image internally and then converts it to the
> requested formats after the post-build inspection; a template whose
> `disk.artifacts` omits `raw` deletes the intermediate RAW during conversion.
> When `disk.artifacts` is empty or lists only `raw`, a plain RAW image is emitted
> and no conversion runs.

---

### `overlayPolicy`

Optional policy controls for overlay-mode preflight and install. It is a
top-level peer of `baseline` and may **only** be set when `baseline.mode` is
`overlay`. If omitted, the defaults below apply.

| Field | Type | Required | Valid Values | Description |
|-------|------|----------|--------------|-------------|
| `packageOperation` | string | No | `additive-only` (default), `additive-and-upgrade` | Permitted package operations. `additive-only`: packages may only be added. `additive-and-upgrade`: also permits upgrading baseline packages. Downgrades and removals require separate opt-ins below |
| `allowDowngrade` | boolean | No | `false` (default), `true` | Permit downgrades selected by explicit APT `name_version` requests. Requires `packageOperation: additive-and-upgrade`. Does not bypass dependency checks, bootloader/kernel protection, or authorize removals |
| `conflictPolicy` | string | No | `fail` (default), `allow-explicit` | How a package conflict detected during preflight is handled. `fail` aborts the build; `allow-explicit` permits a conflict only when the conflicting package was explicitly requested |
| `kernelCmdline` | string | No | — | Optional kernel command-line override applied to the overlaid image (full-line replacement of `GRUB_CMDLINE_LINUX` on a GRUB2 baseline). Must not contain a double quote, dollar sign, backtick, backslash, or newline |
| `grubDefault` | string | No | — | Optional `GRUB_DEFAULT` override (pins the default boot menu entry, e.g. the Ubuntu submenu path `Advanced options for Ubuntu>Ubuntu, with Linux <ver>`). Only applied on a GRUB2 baseline. Same character restrictions as `kernelCmdline` |
| `allowPackageRemoval` | boolean | No | `false` (default), `true` | Permit removing a baseline package that a to-install package conflicts with (e.g. installing `dracut`, which conflicts with `initramfs-tools`). When `false` (the default) such a conflict fails the build; when `true`, the conflicting baseline package is removed before install. **Only valid with `packageOperation: additive-and-upgrade`** — removal is more invasive than an in-place upgrade, so it is rejected under the default `additive-only`. Bootloader and bootable-kernel packages are never removed regardless of this flag (to swap the kernel, use `replaceKernel`) |
| `replaceKernel` | object | No | `{ package: <name>, additionalPackages: [...], enableExtraModules: <string>, version: <string> }` | Replace the baseline kernel: install the named kernel package (plus any `additionalPackages`, e.g. the matching headers) and remove the baseline kernel family (image + meta + modules + headers) so the image ships **only** the new kernel, then regenerate the GRUB menu to default to it. The ESP and bootloader binary are never touched (no `grub-install`, no Secure Boot re-signing). **Only valid with `packageOperation: additive-and-upgrade`**; does **not** require `allowPackageRemoval` (it self-authorizes its own kernel-family removals). See the note below |

> **`additive-and-upgrade` scope.** Upgrades apply only to the package set: a
> package already installed in the baseline may be replaced by a newer version
> when the resolved overlay closure requires it. An exact APT `name_version` pin
> that resolves to a version different from the baseline enters the install set
> even when older, so the preflight downgrade gate checks it rather
> than silently ignoring the pin and later reporting unsatisfied dependencies.
> Pin matching follows the Debian resolver, including omitted epochs (for example,
> `qemu-system_9.0` resolving to `4:9.0`) and artifact basenames such as
> `qemu-system_9.0_amd64`.
> Pins use Debian version comparison rather than literal spelling: equivalent
> versions such as `2.12-1` and `0:2.12-1` leave the baseline package untouched.
> Downgrades remain blocked unless `allowDowngrade: true` is explicitly set.
> The bootloader binary remains immutable in all cases, and the kernel
> is immutable **unless** you explicitly opt into a swap with `replaceKernel` (see
> below) — an overlay never upgrades a kernel image in place or reinstalls the
> bootloader, regardless of `packageOperation`. Choose `additive-only` (the
> default) to fail the build on any version bump to a baseline package.
>
> **Downgrades (`allowDowngrade`).** Opt-in and valid only with
> `packageOperation: additive-and-upgrade`. The planner selects downgrades for
> explicitly requested APT `name_version` pins; it does not automatically select
> older unpinned packages or dependencies. RPM overlay builds are not supported
> end-to-end. Review the preflight downgrade actions and resulting SBOM: older
> vendor packages can revert distribution security fixes. Debian uses `dpkg -i`.
> Retained Debian dependency checks, the post-install dependency audit, and
> bootloader/kernel protections remain enforced. No removal is authorized by
> this flag; unresolved dependencies still fail the build.
>
> **Retained baseline dependencies (Debian).** Baseline `Depends` and
> `Pre-Depends` retain their version constraints and alternatives. Under
> `additive-and-upgrade`, if a library upgrade breaks a previously satisfied
> requirement, the planner automatically adds affected retained native-architecture
> baseline packages as internal upgrade targets. This reuses the bounded
> `Breaks`-driven repair loop, with at most four additional resolution passes.
> Internal targets do not change `Requested`; `CompatibilityUpgrades` records
> only the resulting forced installs. Preflight blocks newly unsatisfied retained
> dependencies that remain unresolved, including unavailable or unchanged repair
> candidates and blocking pins. Explicit pins are not relaxed; this is not a
> blanket upgrade, removal, or downgrade authorization. RPM baseline
> reverse-dependency auto-repair is not implemented.
>
> Upgraded packages retain versioned `Provides` and `Multi-Arch` metadata for
> dependency checks. An `Architecture: all` candidate is treated as the baseline's
> native architecture, not implicitly as `Multi-Arch: foreign`; architecture
> qualifiers and `Multi-Arch` rules still apply to direct and virtual dependencies.
> The parsed metadata cache version is bumped so older entries
> are re-parsed rather than reused without that metadata.
>
> **Package removal (`allowPackageRemoval`).** Opt-in, and permitted **only under
> `packageOperation: additive-and-upgrade`** — removal is more invasive than an
> in-place upgrade, so pairing it with the default `additive-only` is rejected at
> validation. By default an overlay never removes a baseline package: a to-install
> package that `Conflicts:`/`Breaks:` a present baseline package fails the build.
> Set `allowPackageRemoval: true` (with `additive-and-upgrade`) to let the overlay
> remove the conflicting baseline package before installing its replacement — the
> case that makes `dracut` (which conflicts with `initramfs-tools`) installable on
> a stock baseline. Bootloader and bootable-kernel packages are still never
> removed, so the flag cannot break the boot path.
>
> **Dependency audit.** The installer compares package-manager dependency failure
> descriptors before and after any nonempty install or removal transaction,
> including upgrade-only and downgrade-only transactions. Pre-existing failures are ignored when
> identifying newly introduced failures. New upgrade-only failures fail closed
> without cascade removal, even with `allowPackageRemoval: true`.
>
> **Cascade removal of orphaned reverse-dependencies.** A conflict-driven removal
> can leave an unrelated baseline package that only `Depends:` on the removed one
> with an unmet dependency (for example, the Debian cloud image's
> `cloud-initramfs-growroot` depends on `initramfs-tools`). When
> `allowPackageRemoval` is enabled and an explicitly authorized removal occurred,
> the post-install dependency audit permits a bounded cascade: each baseline
> package that is broken *after* a removal but was
> whole *before* it is itself removed, transitively, until the package manager's
> own check (`apt-get check` / `rpm -Va`) reports no newly introduced failures.
> A dependency that an alternative still satisfies is never treated as broken, so
> nothing is over-removed. The cascade still fails **closed**: if resolving the
> breakage would require removing a bootloader/kernel-image package or a package
> the overlay is installing, the build fails instead. Cascade removals are folded
> into the package statistics and the complete SBOM so the final inventory is
> accurate. This behavior is entirely gated by `allowPackageRemoval`; when it is
> `false`, a removal that would orphan another package fails the build as before.

```yaml
baseline:
  mode: overlay
  source:
    path: /path/to/ubuntu-24.04-base.img

overlayPolicy:
  # Removal requires additive-and-upgrade (not the default additive-only).
  packageOperation: additive-and-upgrade
  conflictPolicy: fail

  # Opt in to removing a baseline package a new package conflicts with
  # (e.g. remove initramfs-tools so dracut can install). Default: false.
  allowPackageRemoval: true
```

A complete **additive-only** starter template (the default policy, without package
removal) lives at
[`image-templates/ubuntu24/ubuntu24-x86_64-overlay-raw.yml`](https://github.com/open-edge-platform/image-composer-tool/blob/main/image-templates/ubuntu24/ubuntu24-x86_64-overlay-raw.yml);
to enable removal, add the `overlayPolicy` block shown above (`additive-and-upgrade`
plus `allowPackageRemoval: true`) to it.

> **Kernel replacement (`replaceKernel`).** By default the baseline kernel is
> immutable: an overlay may *add* a new kernel alongside the existing one (a
> version-qualified `linux-image-*` package is an addition, and GRUB gains a menu
> entry for it), but it never upgrades or removes an installed kernel image. Set
> `overlayPolicy.replaceKernel.package: <kernel-package>` to perform a **full
> swap** instead:
>
> 1. the named replacement kernel is resolved from the configured repositories and
>    installed (like any other overlay package). The `package` value accepts the same
>    glob wildcards as an ordinary `systemConfig` package (`*`, `?`, `[...]`), so you
>    can write `linux-image-*-oem` instead of pinning an exact version. The pattern must
>    resolve to **exactly one** bootable kernel image: a value that matches no kernel
>    (a typo, or a userspace-only package) or several kernels (an over-broad glob)
>    fails preflight, which lists what it matched so you can narrow it. A Debian
>    `name_version` request whose name and version match resolved or
>    dependency-closure metadata is treated as the canonical package name for
>    kernel-image checks, not as an extra kernel image;
> 2. any `additionalPackages` (e.g. the matching `linux-headers-*` package) are
>    resolved and installed alongside `package`, following the same rules as
>    `package` itself;
> 3. the baseline kernel **family** — the bootable image plus its meta-package,
>    modules, and headers (e.g. `linux-image-6.8.0-40-generic`,
>    `linux-image-generic`, `linux-modules-*`, `linux-main-modules-*`,
>    `linux-headers-*`) — is auto-detected and removed, except for packages in the
>    replacement dependency-closure keep-set. Ubuntu `linux-main-modules-*` packages
>    are kernel companions, not additional bootable images; their removal is
>    authorized only by a valid explicit kernel replacement;
> 4. the GRUB config is regenerated so the removed kernel's menu entry is dropped
>    and `GRUB_DEFAULT` points at the new kernel (auto-pinned to `"0"` when you do
>    not set `grubDefault` explicitly).
>
> `enableExtraModules` (space-separated driver modules, e.g. `"intel_vpu uas"`)
> mirrors `systemConfig.kernel.enableExtraModules` but is scoped to the
> replacement kernel: the named modules are forced into its regenerated
> initramfs (`dracut --add-drivers`, or an `/etc/initramfs-tools/modules` entry
> on an `initramfs-tools` baseline). `version` is descriptive only — it is never
> used to resolve or install packages, only surfaced for reporting (e.g. the
> compose summary).
>
> Only the GRUB **config** on the writable root is updated — the ESP and the
> bootloader binary are never touched (no `grub-install`), matching the overlay
> read-only-ESP contract. On a Secure Boot baseline the newly installed kernel may
> be **unsigned**; overlay does not re-sign it, so sign it out of band if the image
> must boot under Secure Boot. `replaceKernel` requires
> `packageOperation: additive-and-upgrade` but does **not** require
> `allowPackageRemoval` — the two are orthogonal (`allowPackageRemoval` governs
> conflict-driven removal of *non-kernel* baseline packages). Because the swap
> self-authorizes **only** its own kernel-family removals, if it orphans an
> unrelated non-kernel baseline package (for example a DKMS module bound to the
> removed kernel's modules/headers) the build fails **closed** unless you *also*
> enable `allowPackageRemoval`. A `replaceKernel` set on a non-GRUB2 baseline
> (including a UKI baseline) is a hard error, raised at preflight before any
> package is installed or removed. Userspace kernel-adjacent packages
> (`linux-libc-dev`, `linux-tools-common`, rpm `kernel-headers`/`kernel-devel`) are
> **not** removed.

```yaml
baseline:
  mode: overlay
  source:
    path: /path/to/ubuntu-24.04-base.img

overlayPolicy:
  # A kernel swap requires additive-and-upgrade (not the default additive-only).
  packageOperation: additive-and-upgrade
  conflictPolicy: fail

  # Install this kernel and remove the baseline kernel family. GRUB_DEFAULT is
  # auto-pinned to the new kernel unless grubDefault is set below.
  replaceKernel:
    package: linux-image-6.11.0-1004-oem
    # Optional: further kernel-family packages to install alongside package.
    additionalPackages:
      - linux-headers-6.11.0-1004-oem
    # Optional: driver modules forced into the replacement kernel's initramfs.
    enableExtraModules: "intel_vpu uas"
    # Optional: descriptive only, never used to resolve/install packages.
    version: "6.11.0-1004-oem"

  # Optional: the exact command line the new kernel boots with.
  # kernelCmdline: "quiet splash"
  # Optional: pin a specific GRUB entry instead of the auto "0" default.
  # grubDefault: "Advanced options for Ubuntu>Ubuntu, with Linux 6.11.0-1004-oem"
```

A complete kernel-replacement example lives at
[`image-templates/ubuntu24/ubuntu24-x86_64-overlay-replace-kernel-raw.yml`](https://github.com/open-edge-platform/image-composer-tool/blob/main/image-templates/ubuntu24/ubuntu24-x86_64-overlay-replace-kernel-raw.yml).

---

### `disk`

Disk layout, partition scheme, and output artifact formats. If omitted, the
default template provides sensible values (typically 4–6 GiB GPT disk with EFI
boot and ext4 root partitions).

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `name` | string | **Yes** (schema) | Disk configuration name (e.g., `"Default_Raw"`) |
| `path` | string | No | Disk device path used by the live installer (e.g., `/dev/sda`, `/dev/disk/by-id/<id>`); must be a clean `/dev/...` path |
| `size` | string | No | Disk size. Accepts: `"4GiB"`, `"8GB"`. In create mode this is the exact disk size; in overlay mode the resize unconditionally expands the baseline to this size first (see the overlay **Sizing** note) |
| `maxSize` | string | No | Overlay-mode-only ceiling on further, package-driven growth beyond `disk.size` (e.g., `"16GiB"`). Must be greater than `disk.size`, and requires `disk.size` to also be set (see the overlay **Sizing** note) |
| `partitionTableType` | string | No | `gpt` or `mbr` |
| `artifacts` | artifact[] | No | Output formats and optional compression |
| `partitions` | partition[] | No | Partition layout definitions |

#### `disk.artifacts[]`

Each entry defines one output format:

| Field | Type | Required | Valid Values | Description |
|-------|------|----------|--------------|-------------|
| `type` | string | **Yes** | `raw`, `qcow2`, `vhd`, `vhdx`, `vmdk`, `vdi`, `tar` | Output image format |
| `compression` | string | No | `gz`, `gzip`, `xz`, `zstd`, `bz2` | Compression to apply |

#### `disk.partitions[]`

Each entry defines one partition:

| Field | Type | Description |
|-------|------|-------------|
| `id` | string | Partition identifier (e.g., `boot`, `rootfs`, `roothashmap`, `userdata`) |
| `name` | string | Partition label |
| `type` | string | Partition type (e.g., `esp`, `linux-root-amd64`, `linux`) |
| `typeUUID` | string | GPT type GUID (e.g., `8300`) |
| `fsType` | string | Filesystem type: `ext4`, `fat32`, `xfs`, etc. |
| `fsLabel` | string | Filesystem label |
| `start` | string | Non-zero offset from disk start, or a negative offset measured back from disk end |
| `end` | string | Offset using the same convention, or `0` for the rest of the disk on the last partition |
| `mountPoint` | string | Mount point (e.g., `/boot/efi`, `/`, `none`) |
| `mountOptions` | string | Mount options (e.g., `defaults`, `umask=0077`) |
| `flags` | string[] | Partition flags (e.g., `boot`, `esp`, `hidden`) |

Offsets are non-zero whole numbers with one of these suffixes: `KiB`, `MiB`, `GiB`, `K`, `M`, `G`, `KB`, `MB`, or `GB`.
Partitions may contain gaps, but they must be listed in disk order and must not overlap. Only the final partition may use
`end: "0"`, so a layout cannot contain more than one rest-of-disk partition.

**Sizing partitions for disks of unknown size.** An unattended ISO installs
onto whatever disk the selection policy picks, so absolute offsets cannot make
root fill the disk when a fixed-size partition follows it. Use offsets measured
from the end of the disk instead: the partition before the fixed-size one ends
at `-<size>`, and the fixed-size one starts at the same `-<size>`. Both are
aligned down to 1 MiB. The installer's disk-size check reserves the largest
negative offset, plus 1 MiB, in addition to the largest absolute offset, and the
installer checks the selected disk against that minimum before it wipes or
partitions anything, and that every partition, resolved against the selected
disk, starts before it ends and does not overlap the one before it.

```yaml
  partitions:
    - id: rootfs            # fills the disk except the last 20 GiB
      type: linux-root-amd64
      start: 513MiB
      end: "-20GiB"
      fsType: ext4
      mountPoint: /
    - id: data              # fixed 16 GiB
      type: linux
      start: "-20GiB"
      end: "-4GiB"
      fsType: ext4
      mountPoint: /data
    - id: swap              # fixed 4 GiB at the end of the disk
      type: linux-swap
      start: "-4GiB"
      end: "0"
      fsType: linux-swap
```

Negative offsets are resolved after the target disk is selected. Mixed positive/negative overlap checks therefore occur
when its size is known, but before the disk is wiped. An explicit `disk.path` bypasses policy-based selection but not this
pre-wipe layout check. The same partitioning path serves raw builds and the ISO live installer. Offset resolution is
position-based and does not depend on partition IDs or roles.

Every partition with a `mountPoint` (and every swap partition) gets an
`/etc/fstab` entry keyed by `PARTUUID`, in template order. A non-swap partition
without a `mountPoint` (or with `none`) is created and formatted but not added
to fstab.

**Example - raw disk with two partitions and two output formats:**

```yaml
disk:
  name: Edge_Raw
  size: 4GiB
  partitionTableType: gpt
  artifacts:
    - type: raw
      compression: gz
    - type: vhdx
  partitions:
    - id: boot
      type: esp
      flags: [esp, boot]
      start: 1MiB
      end: 513MiB
      fsType: fat32
      mountPoint: /boot/efi
      mountOptions: umask=0077
    - id: rootfs
      type: linux-root-amd64
      start: 513MiB
      end: "0"
      fsType: ext4
      mountPoint: /
      mountOptions: defaults
```

---

### `packageRepositories`

Optional list of additional package repositories beyond the OS base repos.

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `codename` | string | **Yes** | Repository identifier (e.g., `company-internal`) |
| `url` | string | **Yes** | Repository base URL (must be a valid URI) |
| `pkey` | string | **Yes** | GPG key URL, absolute file path, or `[trusted=yes]` to skip verification |
| `component` | string | No | Repository component (e.g., `main`, `restricted`) |
| `priority` | int | No | Priority from `-9999` to `9999` (default: `0`, higher = preferred) |
| `AllowPackages` | string[] | No | Specific packages to include from this repo (package pinning) |

```yaml
packageRepositories:
  - codename: "company-internal"
    url: "https://packages.example.com/repo"
    pkey: "https://packages.example.com/gpg.key"
    component: "main"
    priority: 100
  - codename: "dev-tools"
    url: "https://dev.example.com/repo"
    pkey: "[trusted=yes]"
```

For Debian-based (APT) repositories, the tool auto-detects whether the repo
publishes a classic split `Release` + detached `Release.gpg` pair or a
combined `InRelease` file (Release content with the signature embedded, as
published by `aptly`-based repositories that don't also serve a separate
`Release.gpg`). No extra template configuration is needed for either case.

See [Multiple Package Repository Support](./image-composer-tool-multi-repo-support.md)
for detailed configuration guidance.

#### Opt-in source provenance

For Debian-based overlay and create RAW builds, add `sourceProvenance` to an
explicitly configured template repository to request exact source-package
locations and checksums without downloading source artifacts:

```yaml
packageRepositories:
  - codename: resolute
    url: https://packages.example.org/ubuntu/snapshot/
    pkey: https://packages.example.org/key.gpg
    component: main
    sourceProvenance:
      enabled: true
      url: https://sources.example.org/ubuntu/snapshot/
      codename: resolute
      component: main
      pkey: https://sources.example.org/key.gpg

sourceProvenancePolicy:
  mode: advisory # advisory | strict-all | strict-critical
  criticalPackages:
    - linux-image-*
    - mesa-*
```

Omitting `sourceProvenance` or setting `enabled: false` makes no source-index
requests. Source repository URL, suite/codename, component, and signing keys can
be independently overridden. ICT looks up the exact source name and version
only in the source repository associated with the selected binary repository.
For a multi-component repository, discovery uses the selected binary component
unless the source override names a single different component. It does not try
another repository when the source is missing.

Explicitly configured template repositories keep their `id`, or default to
`user-<codename>`. Source provenance does not change the normal guest APT source
lists or signing trust, and does not infer a source endpoint, signing key, or
HTTPS availability from a binary repository. Built-in provider repository
enablement remains a separate follow-on; packages originating only from a
built-in provider repository retain a coverage gap under the source provenance
policy.

A mapping is resolved only when ICT verifies the signed Release and the
matching Sources index and records the exact source entry's artifact checksums.
An unexpired cache reverified offline can satisfy this check; expired or
unverifiable metadata cannot. The manifest records the artifact URLs, sizes,
and SHA-256 checksums without claiming the source files were downloaded.

Advisory mode reports gaps; strict-all fails unresolved final installed packages;
strict-critical fails unresolved packages matching the critical selector list.
A selector with no installed match is reported as absent, not as a failure.
Retained baseline and script-installed packages are not attributed to a
repository from their dpkg `Source` fields alone. A create build reconciles the
final dpkg inventory after configuration work against the exact resolved package
closure, including bootstrap packages, by name, version, and architecture.

Source provenance is currently supported only for DEB overlay and create RAW
builds. Enabling it, or declaring an explicit policy, for RPM targets or other
create image formats is rejected during template validation. Local repositories
remain unsupported as provenance sources.

When at least one source repository was successfully verified, ICT adds an
isolated source-retrieval setup without downloading source indexes or archives:

```text
/usr/share/sbom/source-provenance/
├── apt.conf
├── sources.list.d/
│   └── <source-repository-id>.sources
└── keyrings/                         # only for source-specific keys

/var/lib/ict/source-provenance/lists/  # initially empty
```

The generated DEB822 entries use `Types: deb-src` exclusively and preserve the
verified URL, suite, component, and repository-specific signing trust. ICT reuses
a target keyring when the binary and source repository use the same configured
key; it otherwise stages only public key material already read during source
verification. The normal `/etc/apt` configuration and indexes are not changed.

To retrieve a source package, initialize only the dedicated source indexes:

```bash
CONF=/usr/share/sbom/source-provenance/apt.conf
sudo env APT_CONFIG="$CONF" apt-get update
APT_CONFIG="$CONF" apt-cache --only-source showsrc mesa
```

Use the exact source package name and version from
`/usr/share/sbom/ict.provenance.json`. Multiple versions may be listed, so do not
assume the latest one. Download that exact source version into the current
working directory with:

```bash
APT_CONFIG="$CONF" apt-get source --download-only \
  mesa=26.0.8-1ppa1~resolute1
```

APT authenticates the download against repository metadata available at retrieval
time. To verify it against composition-time evidence, compare the downloaded
files with the SHA-256 values in the provenance manifest. For a known installed
binary package, obtain its current source identity from `dpkg-query`:

```bash
SOURCE=$(dpkg-query -W -f='${source:Package}=${source:Version}' libgbm-dev)
APT_CONFIG="$CONF" apt-get source --only-source --download-only "$SOURCE"
```

Omit `--download-only` to unpack the source; this requires the normal Debian
source-development tooling in the development environment. ICT does not add
`dpkg-dev`, `jq`, or similar packages to the image. For multiarch packages, use
the architecture-qualified binary package name when necessary.

If the same source package and version occurs in multiple repositories, or
repositories with the same URI and suite have incompatible signing trust, select
the `.sources` file named by the canonical `repositoryId` in the manifest. Refresh
the applicable indexes after switching configurations:

```bash
REPO=/usr/share/sbom/source-provenance/sources.list.d/${REPOSITORY_ID}.sources
sudo env APT_CONFIG="$CONF" apt-get \
  -o Dir::Etc::sourcelist="$REPO" \
  -o Dir::Etc::sourceparts=- update
APT_CONFIG="$CONF" apt-cache \
  -o Dir::Etc::sourcelist="$REPO" \
  -o Dir::Etc::sourceparts=- --only-source showsrc mesa
APT_CONFIG="$CONF" apt-get \
  -o Dir::Etc::sourcelist="$REPO" \
  -o Dir::Etc::sourceparts=- source --download-only \
  mesa=26.0.8-1ppa1~resolute1
```

Retrieval requires runtime network access, applicable proxy and repository
authentication settings, CA trust, writable storage, and continued availability
of the exact source version. ICT never copies build-host proxy or authentication
configuration into these files. A package upgraded after image composition may
require newer repository configuration, and retrieved artifacts for that package
are not covered by the composition-time manifest.

The embedded `/usr/share/sbom/ict.provenance.json` has no image digest. Each
published disk artifact receives an exact-byte sidecar named
`<artifact-filename>.provenance.json`; for example, both `image.raw.gz` and
`image.vhdx` receive separate sidecars after conversion. A sidecar's `imageSha256`
hashes the complete bytes of the adjacent artifact. Source bundle artifacts remain
`not-requested` because verified index metadata is not evidence that ICT downloaded
or verified the source files themselves.

---

### `systemConfig`

System configuration - packages, kernel, users, bootloader, build-time
commands, and more. Required in the final merged template, but optional in
user templates (as defaults already provide a complete base).

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `name` | string | No | Configuration name |
| `description` | string | No | Human-readable description |
| `hostname` | string | No | System hostname (RFC 1123: letters, digits, inner hyphens, dot-separated) |
| `packages` | string[] | No | Packages to install (additive with defaults) |
| `kernel` | object | No | Kernel configuration |
| `bootloader` | object | No | Bootloader configuration |
| `immutability` | object | No | dm-verity / Secure Boot configuration |
| `users` | user[] | No | User account definitions |
| `initramfs` | object | No | Initramfs config (ISO/initrd builds) |
| `additionalFiles` | file[] | No | Extra files to copy into the image |
| `configurations` | cmd[] | No | Shell commands to run during build |
| `proxy` | object | No | Proxy settings persisted into the deployed system |
| `provisioning` | object | No | Boot-time provisioning scripts |
| `cloudInit` | object | No | Install and seed cloud-init |
| `aptPolicy` | object | No | Restrict which repositories may upgrade packages |
| `oepInstaller` | object | No | Compose OEP Installer profiles or modules into the image |

Package names must match: `^[A-Za-z0-9](?:[A-Za-z0-9+_.:~-]*[A-Za-z0-9+])?$`
and must be unique within the list.

#### `systemConfig.kernel`

| Field | Type | Description |
|-------|------|-------------|
| `version` | string | Kernel version (e.g., `"6.12"`, `"6.14"`) |
| `cmdline` | string | Kernel boot command line |
| `packages` | string[] | Kernel packages (e.g., `["linux-image-generic-hwe-24.04"]`) |
| `enableExtraModules` | string | Additional kernel modules to load |
| `uki` | bool | Enable Unified Kernel Image (typically set by defaults) |

```yaml
systemConfig:
  kernel:
    version: "6.14"
    cmdline: "console=ttyS0,115200 console=tty0 loglevel=7"
    packages:
      - linux-image-generic-hwe-24.04

# Optional additional repositories
packageRepositories:
  - codename: emtNext
    url: https://example.com/rpms/next/base
    pkey: https://example.com/RPM-GPG-KEY
    priority: 1001
    allowPackages:
      - kernel-6.17.11
      - kernel-drivers-gpu-6.17.11
      - libva*

  - codename: edgeai
    url: https://example2.com/edgeai/
    pkey: https://example2.com/edgeai/GPG-PUB-KEY.gpg
    priority: 500
```

#### `systemConfig.bootloader`

| Field | Type | Valid Values | Description |
|-------|------|--------------|-------------|
| `bootType` | string | `efi`, `legacy` | Boot firmware type |
| `provider` | string | `grub`, `grub2`, `systemd-boot` | Bootloader software |
| `bootEntryPolicy` | string | `preserve` (default), `exclusive` | Live installer only: `preserve` puts the installed OS first and keeps the existing `BootOrder` after it; `exclusive` lists only the installed OS. Existing boot entries are kept, except entries labelled exactly `ICT` from an earlier install, which are replaced |
| `timeoutSec` | integer | `0` or greater | Seconds GRUB shows its menu before booting the default entry (`GRUB_TIMEOUT` in `/etc/default/grub`). `0` boots at once. Omit to keep ICT's default of `5`. Applies to create-mode builds with the `grub` provider; a template that sets it with `systemd-boot` is rejected, and overlay mode leaves the baseline's GRUB settings alone |

Typical defaults: raw images use `efi` / `systemd-boot`; ISO images use
`efi` / `grub`.

```yaml
systemConfig:
  bootloader:
    bootType: efi
    provider: grub
    timeoutSec: 1   # show the GRUB menu for 1 second
```

After an EFI install, the live installer creates a firmware boot entry labelled
`ICT` for the installed disk and sets `BootOrder` explicitly so the installed
disk boots first. With `preserve`, the existing `BootOrder` (other operating
systems, network boot, vendor tools) follows it unchanged; entries that were not
in `BootOrder` stay out of it. With `exclusive`, `BootOrder` contains only the
installed OS. No other boot entry is deleted, so every existing entry stays
selectable from the firmware menu; only entries labelled exactly `ICT` (left by
a previous install) are removed.

#### `systemConfig.network`

Declarative network configuration for the installed OS. This is a minimal
explicit-interface implementation.

| Field | Type | Required | Valid Values | Description |
|-------|------|----------|--------------|-------------|
| `backend` | string | **Yes** (when section present) | `systemd-networkd`, `netplan` | Network configuration backend |
| `interfaces` | object[] | No | See below | List of interface configurations |

`interfaces[]` fields:

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `name` | string | **Yes** | Interface name (for example, `enp1s0`, `ens3`) |
| `dhcp4` | bool | No | Enable DHCPv4 |
| `dhcp6` | bool | No | Enable DHCPv6 |
| `addresses` | string[] | No | Static addresses in CIDR format |
| `routes` | object[] | No | Static routes (see below) |
| `nameservers` | string[] | No | DNS server addresses |

`routes[]` fields:

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `to` | string | **Yes** | Destination (`default` for default gateway, or CIDR) |
| `via` | string | **Yes** | Gateway address |

> **Note:** Interface names are explicit and user-provided. The current
> implementation does not auto-discover or auto-select NICs at install time.
>
> When `backend` is `systemd-networkd`, the builder enables the
> `systemd-networkd` service in the image. When `backend` is `netplan`,
> `systemd-networkd` is **not** forcibly enabled — netplan manages its own
> renderer.

```yaml
systemConfig:
  network:
    backend: systemd-networkd
    interfaces:
      - name: enp1s0
        dhcp4: true
      - name: enp2s0
        addresses:
          - "10.0.0.100/24"
        routes:
          - to: default
            via: "10.0.0.1"
        nameservers:
          - "8.8.8.8"
          - "8.8.4.4"
```

```yaml
systemConfig:
  network:
    backend: netplan
    interfaces:
      - name: enp1s0
        dhcp4: true
      - name: enp2s0
        addresses:
          - "192.168.1.10/24"
        routes:
          - to: default
            via: "192.168.1.1"
        nameservers:
          - "1.1.1.1"
```

#### `systemConfig.immutability`

Configures dm-verity immutable root filesystem and optional UEFI Secure Boot
signing.

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `enabled` | bool | **Yes** (when section present) | Enable dm-verity immutable root |
| `secureBootDBKey` | string | Conditional | Private key file (`.key` or `.pem`) |
| `secureBootDBCrt` | string | Conditional | Certificate in PEM format (`.crt` or `.pem`) |
| `secureBootDBCer` | string | Conditional | Certificate in DER format (`.cer`) |

> **Note:** If **any** Secure Boot field is provided, **all three** must be provided and
> `enabled` must be `true`.

```yaml
systemConfig:
  immutability:
    enabled: true
    secureBootDBKey: /path/to/db.key
    secureBootDBCrt: /path/to/db.crt
    secureBootDBCer: /path/to/db.cer
```

#### `systemConfig.fde`

Configures LUKS2 full-disk encryption for selected partitions.

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `enabled` | bool | **Yes** | Enable full-disk encryption |
| `passphraseFile` | string | **Yes** (when `enabled: true`) | Absolute or template-relative local file path containing passphrase material |
| `partitions` | string[] | No | Disk partition IDs to encrypt (defaults to the root partition) |
| `unlock` | string | No | Boot unlock mode: `auto` (default) or `manual` |

```yaml
systemConfig:
  fde:
    enabled: true
    passphraseFile: "/run/secrets/fde-passphrase.txt"
    unlock: auto
    partitions:
      - rootfs
```

See [Configure Full-Disk Encryption](../configuration/configure-fde.md) for a
complete guide, including usage with dm-verity immutability.

#### `systemConfig.dkms`

Builds and verifies vendor DKMS kernel modules against the image's installed
target kernel during composition — always with an explicit `-k <kernel-version>`,
since a package's own postinst/dkms.conf trigger would otherwise key off
`uname -r`, which inside the build chroot reports the build host's kernel, not
the one just installed. ICT verifies both that every requested module reports
`installed` in `dkms status`, and that every module the source's own `dkms.conf`
declares (`BUILT_MODULE_NAME`) actually compiled — a source can report installed
while one of its modules silently failed to build.

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `enabled` | bool | **Yes** | Whether ICT builds/verifies DKMS modules during composition |
| `modules` | string[] | No | Optional `"name/version"` assertion list (e.g. `edge-gfx-dkms/7.0` — the actual dkms.conf `PACKAGE_NAME`/`PACKAGE_VERSION`, not a guessed/stripped name). If empty, every module DKMS has registered is built via `dkms autoinstall` and verified |
| `secureBoot` | object | No | Sign built modules for UEFI Secure Boot; see below |

**`systemConfig.dkms.secureBoot`**

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `enabled` | bool | **Yes** (when section present) | Sign built modules for UEFI Secure Boot. Requires `systemConfig.dkms.enabled: true` |
| `signingKeyPath` | string | Conditional | Private key (`.key` or `.pem`) used to sign built modules. Required when `enabled: true` |
| `signingCertPath` | string | Conditional | Certificate (`.crt` or `.pem`) matching the signing key. Required when `enabled: true` |
| `retainSigningIdentity` | bool | No | Copy the signing key/cert into the image so a future on-target DKMS rebuild (e.g. after an HWE kernel update) can still produce Secure-Boot-trusted modules. Requires `secureBoot.enabled: true` |
| `targetKeyPath` | string | Conditional | In-image path the signing key is copied to. Required when `retainSigningIdentity: true` |
| `targetCertPath` | string | Conditional | In-image path the signing certificate is copied to. Required when `retainSigningIdentity: true` |

> **Note:** `secureBoot.enabled` requires `dkms.enabled: true`, and
> `retainSigningIdentity: true` requires `secureBoot.enabled: true` — both are
> rejected by schema and semantic validation otherwise. When retained, ICT also
> writes `mok_signing_key`/`mok_certificate` into the image's
> `/etc/dkms/framework.conf`, the standard mechanism `dkms` itself consults to
> auto-sign future builds — not just inert key material.
>
> Per the EdgePack ADR, ICT does not attempt per-device key uniqueness: a shared
> signing key's fleet-wide blast radius is treated as an OS-level file
> permission/authorization concern, not something this schema solves.

```yaml
systemConfig:
  dkms:
    enabled: true
    secureBoot:
      enabled: true
      signingKeyPath: /path/to/signing.key
      signingCertPath: /path/to/signing.crt
      retainSigningIdentity: true
      targetKeyPath: /etc/dkms/keys/signing.key
      targetCertPath: /etc/dkms/keys/signing.crt
```

**Merge semantics:** `enabled` and `secureBoot.enabled`/`retainSigningIdentity`
are full overwrites (the user value always wins, even to turn a default `true`
back to `false`); `modules` is a full replace when non-empty (mirrors
`systemConfig.kernel.packages`), not an append; the other `secureBoot` string
fields (`signingKeyPath`, `signingCertPath`, `targetKeyPath`, `targetCertPath`)
are only overwritten when the user supplies a non-empty value, otherwise the
default is kept.

#### `systemConfig.users[]`

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `name` | string | **Yes** | Username |
| `password` | string | No | Password (plain text or pre-hashed with `$` prefix). Without one, the password is locked when the user has SSH keys (key login only) and deleted otherwise. A user with sudo access (`sudo: true`, or membership of the `sudo` or `wheel` group) and SSH keys but no password also gets passwordless sudo (`NOPASSWD`) in `/etc/sudoers.d/90-ict-key-only-admins`, because a locked password could never satisfy the default sudo prompt. Such a user, or the `root` account, with neither a password nor an SSH key is rejected at build time, so it cannot be left with an empty password; a `root` account with a `startupScript` (the installer environment's console account) is exempt |
| `hash_algo` | string | No | Hash algorithm: `bcrypt`, `sha512`, `sha256`, `md5` (md5 is insecure — avoid in production) |
| `passwordMaxAge` | int | No | Max password age in days. `0` means no limit and overrides a value inherited through `extends`; omit it to inherit |
| `startupScript` | string | No | Script to run on login |
| `groups` | string[] | No | Additional groups |
| `sudo` | bool | No | Grant sudo permissions |
| `home` | string | No | Custom home directory for a new account (absolute path). Not applied to an account that already exists in the image, such as `root`: its home is left unchanged and a warning is logged |
| `shell` | string | No | Login shell (absolute path, default `/bin/bash`); also applied to accounts that already exist, such as `root` |
| `sshAuthorizedKeys` | string[] | No | Public key lines (`[options] <type> <base64> [comment]`) written to `~/.ssh/authorized_keys`. Each line is parsed as sshd would parse it, so a malformed or truncated key, an unknown option, or a private key is rejected |
| `sshAuthorizedKeysFiles` | string[] | No | Host files (absolute or template-relative) whose key lines are read at build time and added to `sshAuthorizedKeys`; blank lines and `#` comments are skipped |

A value in `password` that is already a crypt(3) hash (`$6$…`, `$y$…`, …) is
always set as-is, even without `hash_algo`. SSH keys are installed with the
modes sshd requires: `~/.ssh` is `0700` and `authorized_keys` is `0600`, both
owned by the user. Key-based login also needs `openssh-server` in
`systemConfig.packages`; validation warns when it is missing.

```yaml
systemConfig:
  users:
    - name: admin
      password: "$6$<salt>$<hash>"   # from: openssl passwd -6
      sudo: true
      groups: [docker, wheel]
      shell: /bin/bash
      sshAuthorizedKeys:
        - ssh-ed25519 AAAAC3Nza... admin@laptop
      sshAuthorizedKeysFiles:
        - keys/admin.pub
    - name: service-account
      shell: /usr/sbin/nologin
```

#### `systemConfig.initramfs`

Used for ISO and initrd builds. Points to the initramfs configuration template.

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `template` | string | **Yes** (when section present) | Path to the initramfs config template file |

#### `systemConfig.additionalFiles[]`

Copy host files into the image at build time.

| Field | Type | Description |
|-------|------|-------------|
| `local` | string | Source path on the host (absolute, or relative to template directory) |
| `final` | string | Destination path inside the image |
| `stage` | string | Overlay-only. When to copy the file relative to initramfs/boot regeneration: `""` (default) copies at the end of the build, after regeneration; `pre-initramfs` copies **before** boot/initramfs regeneration so the generator can consume it. Ignored by create-mode builds |

```yaml
systemConfig:
  additionalFiles:
    - local: files/dhcp.network
      final: /etc/systemd/network/dhcp.network
    - local: files/motd
      final: /etc/motd
    # A dracut module must be in place BEFORE the initramfs is (re)built, or the
    # already-built initramfs would ignore it — mark it pre-initramfs.
    - local: files/90-custom.conf
      final: /usr/lib/dracut/dracut.conf.d/90-custom.conf
      stage: pre-initramfs
```

> **Generated files (create mode):** a build fails if an entry installs to a file
> that an enabled provisioning setting writes after the files are copied, since
> the payload would be silently replaced: the proxy's apt and systemd files, the
> immutable-image apt policy files, the cloud-init datasource file, the key-only
> sudoers file, and the provisioning unit files and stamp directory.
> `/etc/environment` is exempt because the proxy settings are merged into it.

> **Overlay mode:** `additionalFiles` are honored in overlay builds, and each
> entry's copy timing is controlled by its `stage` marker:
>
> - **`stage: ""` (default)** — copied as the **last** build step, after both
>   initramfs and GRUB regeneration. This is the historical behavior, so existing
>   templates are unaffected. It is deliberate: a prebuilt boot artifact (for
>   example a custom `/boot/initrd.img-*`) dropped here survives, whereas a file
>   placed before regeneration would be overwritten by `update-initramfs`.
> - **`stage: pre-initramfs`** — copied **before** boot/initramfs regeneration, so
>   content the generator consumes (a dracut module under `/usr/lib/dracut`, an
>   initramfs-tools hook under `/etc/initramfs-tools/`) is in place when the
>   initramfs is rebuilt. Without this, such a file dropped at the end would be
>   ignored by the already-built initramfs.
>
> A file only needs `pre-initramfs` when the initramfs build must see it; a file
> that must instead run a generator itself still belongs in a
> [`systemConfig.configurations`](#systemconfigconfigurations) command.

#### `systemConfig.configurations[]`

Shell commands executed inside the chroot during the configuration stage.

| Field | Type | Description |
|-------|------|-------------|
| `cmd` | string | Shell command to execute |

```yaml
systemConfig:
  configurations:
    - cmd: systemctl enable docker
    - cmd: echo "BuildDate=$(date)" >> /etc/image-info
```

`configurations` run after the `provisioning`, `cloudInit`, and `aptPolicy`
sections are applied, so a command can still adjust their result. The `proxy`
section is written after `configurations`, so build-time commands such as
`apt-get install` use the build host's network, not the deployment-site proxy.

#### `systemConfig.proxy`

Proxy settings persisted into the **deployed** system. The build itself uses
the build host's `http_proxy`, `https_proxy`, `ftp_proxy`, and `no_proxy`
environment; the unattended ISO installs offline from the package repository
bundled on the ISO, so this section only affects the running system.

| Field | Type | Description |
|-------|------|-------------|
| `httpProxy` | string | `HTTP_PROXY` URL (`http`, `https`, `socks5`, or `socks5h` scheme), without credentials |
| `httpsProxy` | string | `HTTPS_PROXY` URL |
| `ftpProxy` | string | `FTP_PROXY` URL |
| `noProxy` | string | `NO_PROXY`: comma-separated hosts, domains, or CIDRs, no spaces |

A layer that `extends` another replaces an inherited `proxy` section as a whole. An empty `proxy: {}` clears the inherited proxy.

Supported in both create and overlay templates. Overlay uses the same proxy
writer after `configurations`, preserving unrelated `/etc/environment` entries.
An absent or empty proxy block leaves the baseline's proxy files untouched;
it does not clear proxy settings already present in the baseline. Overlay builds
must run with permission to write the mounted baseline (normally via `sudo -E`).
For overlay templates, set these values in YAML; proxy CLI overrides remain
create-mode only. Build-host proxy environment variables are not changed.

The values are written to:

- `/etc/environment` — upper- and lower-case variables for login sessions;
  existing proxy lines are replaced, other lines (such as `PATH`) are kept
- `/etc/apt/apt.conf.d/95ict-proxy` — `Acquire::{http,https,ftp}::Proxy`;
  plain host names in `noProxy` become `DIRECT` entries for http, https, and
  (when `ftpProxy` is set) ftp; apt cannot express domain suffixes or CIDRs.
  A `noProxy`-only configuration removes an existing ICT proxy file; other apt
  configuration files are unchanged and can still configure a proxy.
- `/etc/systemd/system.conf.d/90-ict-proxy.conf` — `DefaultEnvironment=` for
  every systemd service, including cloud-init and the provisioning units

Proxy URLs must not contain credentials (`http://user:password@proxy:3128` is
rejected) or a query string or fragment (`http://proxy/?token=x`): the values land in world-readable files such as `/etc/environment`
and in the template carried on the ISO. Use a proxy that authenticates the
host, or supply credentials at deployment time (for example from a
provisioning script or cloud-init).

```yaml
systemConfig:
  proxy:
    httpProxy: http://proxy.example.com:3128
    httpsProxy: http://proxy.example.com:3128
    noProxy: localhost,127.0.0.1,.example.com
```

The CLI flags `--http-proxy`, `--https-proxy`, `--ftp-proxy`, and `--no-proxy`
override these fields.

#### `systemConfig.provisioning`

User scripts copied into the image and run by generated systemd units at boot.

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `beforeLogin` | bool | No | Run the scripts before the login prompt: console and SSH logins are unavailable until they finish, except for root. Default `false` (the prompt appears while the scripts run). See below |
| `scripts[].name` | string | **Yes** | Identifier (`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`), unique |
| `scripts[].local` | string | **Yes** | Script on the host (absolute, or relative to the template) |
| `scripts[].final` | string | **Yes** | Absolute in-image file path of letters, digits, and `._@%+-` (so it is safe in a systemd `ExecStart=`); the script is made executable. It may not equal, contain, or sit inside another script's `final` or a path image-composer-tool generates (for example `/etc/environment`, the apt sources file, or the cloud-init seed directory) |
| `scripts[].stage` | string | No | `first-boot` (default) runs once; `every-boot` runs on each boot |
| `scripts[].order` | int | No | Execution order, lower first; ties keep template order |
| `scripts[].args` | list of string | No | Command-line arguments passed to the script. Each is 1-256 characters of letters, digits, and `._@%+:/=,-` (no spaces, quotes, `$`, or `;`, which systemd would interpret) |
| `scripts[].env` | map of string | No | Environment variables set for the script. Names match `^[A-Za-z_][A-Za-z0-9_]{0,63}$`; values use the same allowed characters as `args` but may be empty (0-256 characters). `SERVICE_RESULT`, `EXIT_CODE` and `EXIT_STATUS` are set by systemd for the failure report and cannot be used |
| `scripts[].timeoutSec` | int | No | Fail the script's unit if it runs longer than this many seconds (systemd `TimeoutStartSec=`); 0 or unset means no limit, except with `beforeLogin: true`, where it means 3600 s |
| `scripts[].rebootAfter` | bool | No | Reboot once the script has succeeded and its stamp is written (`systemctl reboot`). `first-boot` scripts only, and only on the last script to run, since the reboot would cut later scripts off until the next boot |
| `scripts[].stopOnFailure` | bool | No | Do not run a failed script again on later boots (default: retry at the next boot). `first-boot` scripts only, and not with `imageType: img`, whose root file system is recreated at every boot. The unit fails to start on later boots, so the scripts after it stay blocked, until an administrator runs `sudo /usr/libexec/ict-provision-report retry <name>`, which runs it again, or `... done <name>`, which records it as complete. The notice is in `/etc`, so where `/etc` is not persistent it disappears at the next reboot while the script stays blocked |
| `scripts[].recoveryHint` | string | No | Sentence shown in the failure notice that says how to finish the script's work by hand. Needs `stopOnFailure`. 1-200 printable ASCII characters, no backslash |

Each script gets `ict-provision-<NNN>-<name>.service` (NNN is its position in
execution order), started at boot by `ict-provision-start.service`. Units run after
`network-online.target` and, when cloud-init is installed, after
`cloud-final.service`, so a script can rely on the packages, users, and files
cloud-init applies. Each unit is also after and requires the previous one, so a
failed script stops the scripts after it. Output goes to the journal and console. A `first-boot` unit records success in
`/var/lib/image-composer-tool/provisioned/<name>`; a failed script leaves no
stamp and is retried on the next boot.

When a script fails or times out, the console login prompt and the message of
the day (so SSH logins as well) show `Provisioning script "<name>" failed` with
the command to read its log, `sudo journalctl -u ict-provision-<NNN>-<name>.service`.
The notice stays until the script succeeds on a later boot (on an image whose `/etc` is not
persistent, such as `imageType: img` or an immutable image with a tmpfs overlay, only until the next
reboot). A script with `stopOnFailure` is not run again at boot (its unit shows as failed and the
scripts after it do not start); its notice shows the `retry` command, and the `done` command when it has a `recoveryHint`, instead. A termination by a reboot or shutdown is
not a failure: a script that reboots the machine to finish a step, as `openedge-cli` does, is not
reported and runs again after the boot. A unit that fails after its script finished, for example
when the `rebootAfter` reboot command fails, loses its completion stamp so the script runs again.
A prompt that is already on screen when the script fails does not change; the message of the day
shows the notice after login. `/etc/issue.d` and `/etc/motd.d` are created in the image, and
`additionalFiles` may not make either one a file or write the `ict-provision-*` notice files.

```yaml
systemConfig:
  provisioning:
    scripts:
      - name: platform-bootstrap
        local: files/bootstrap.sh
        final: /usr/local/sbin/bootstrap.sh
        order: 10
      - name: health-report
        local: files/health.sh
        final: /usr/local/sbin/health.sh
        stage: every-boot
        order: 20
        env:
          REPORT_LEVEL: summary
```

Do not put secrets in `args` or `env`. They are written into the generated unit
file, which is world-readable inside the image, and `args` are also visible in
the process list. The composition manifest records `args` as written and only
the names of the `env` variables, never their values.

With `beforeLogin: true` the units are ordered before `systemd-user-sessions.service`
instead of after `cloud-final.service`, so a script cannot rely on what cloud-init
applies in its final stage (packages, `runcmd`); `cloud-config.service` still runs
first. systemd shows "A start job is running for ICT provisioning script ..." on the
console. A script whose `timeoutSec` is unset or 0 is limited to 3600 s so a hung
script cannot lock the system out (a script cannot opt out of the limit in this mode); a failed or timed-out script releases the login and, if
`first-boot`, is retried on the next boot. A layer that sets `beforeLogin` replaces
the inherited value, so `beforeLogin: false` turns an inherited `true` off.

The login block is `/run/nologin`, which `pam_nologin` and sshd do not apply to root,
so root can still log in on the console, or over SSH where root login is permitted,
while the scripts run. With `rebootAfter` such a session is cut off by the reboot.

Scripts from every layer of an `extends` chain accumulate, and a script that
reuses an inherited `name` replaces it as a whole, including its `args` and `env`,
so a child layer that overrides a script restates them. The other sections are replaced by the
most specific layer that sets them.

#### `systemConfig.cloudInit`

Installs cloud-init and seeds it through the NoCloud datasource, which reads
`/var/lib/cloud/seed/nocloud/` — no network metadata service or attached
media is needed.

| Field | Type | Description |
|-------|------|-------------|
| `enabled` | bool | Install and configure cloud-init (adds the `cloud-init` package). A layer that `extends` another can set `enabled: false` to turn off an inherited section |
| `userDataFile` | string | Host path of the user-data; must start with `#cloud-config`, `#!`, or another cloud-init header |
| `metaDataFile` | string | Host path of the meta-data. When omitted, a first-boot unit generates meta-data with a unique `instance-id` (and `local-hostname` from `systemConfig.hostname`) on each deployed system, so cloned raw images do not share an ID. An empty `#cloud-config` user-data is generated when `userDataFile` is omitted, because NoCloud needs both files |
| `networkConfigFile` | string | Host path of a network-config file |
| `configFiles` | string[] | Host paths copied into `/etc/cloud/cloud.cfg.d/` |

The datasource is pinned with `/etc/cloud/cloud.cfg.d/90_ict_datasource.cfg`
(`datasource_list: [ NoCloud, None ]`), so first boot does not wait for cloud
metadata services. Setting both `networkConfigFile` and `systemConfig.network`
produces a validation warning, because the two may conflict.

```yaml
systemConfig:
  cloudInit:
    enabled: true
    userDataFile: files/user-data
```

#### `systemConfig.aptPolicy`

Restricts which of the template's `packageRepositories` may upgrade installed
packages on the deployed system (`ubuntu` and `debian` targets).

| Field | Type | Description |
|-------|------|-------------|
| `upgradeAllowedRepos` | string[] | `packageRepositories` entries (by `id` or `codename`) that may upgrade packages. Every other configured repository is pinned below the installed version's priority, so its packages can still be installed but never upgrade an installed package. An explicit empty list (`[]`) means all repositories may upgrade, and resets a list inherited through `extends` |

The distribution archives (`noble`, `noble-updates`, `noble-security`, …) are
**not** restricted by this section, so the deployed system keeps receiving OS
and security updates. They stop upgrading only when
[`systemConfig.immutability`](#systemconfigimmutability) is enabled: then every
archive and repository is pinned so nothing upgrades, and unattended-upgrades is
given no origins.

APT pins repositories by origin (host), so an allowed and a not-allowed
repository on the same host (for example two PPAs on
`ppa.launchpadcontent.net`) cannot be told apart; such a policy is rejected at
validation. List both repositories, or neither.

The policy is applied through the per-repository files ICT already writes to
`/etc/apt/preferences.d/` (see [Priority Behavior](#priority-behavior)): a
repository that may not upgrade gets `Pin-Priority: 50` there instead of its
`priority`, unless its `priority` is already lower (a negative priority keeps
the repository blocked). The `priority` still governs package selection at build time. On an
immutable image, `/etc/apt/preferences.d/00-ict-apt-policy` pins the
distribution archive and `/etc/apt/apt.conf.d/52ict-unattended-upgrades` clears
the unattended-upgrades origins.

```yaml
packageRepositories:
  - codename: platform-stack
    url: https://ppa.example.com/platform/ubuntu
    pkey: https://ppa.example.com/platform/key.gpg

systemConfig:
  aptPolicy:
    upgradeAllowedRepos:
      - platform-stack
```

Check the result on a deployed system with `apt-cache policy <package>` and
`apt-get -s upgrade`.

#### `systemConfig.oepInstaller`

Composes OEP Installer (`openedge-cli`) profiles or modules into the image
(`ubuntu` targets). The OEP Installer publishes, next to the CLI, the
`openedge-cli list --sbom` output for each supported configuration, generated
on a host running the target OS and kernel. At build time ICT installs the
Debian packages and apt repositories that output lists; on first boot
`openedge-cli install` completes the remaining installation. The interface is
described in the
[OEP Installer interface specification](../../architecture-decision-record/oep-installer-sbom-interface.md).

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `sbomUrl` | string | Yes | `https://` URL of the published `list --sbom` output, pinned to a commit or tag, or on a branch (see below). For a file on GitHub, use its `raw.githubusercontent.com` URL; a `github.com/.../blob/...` or `.../tree/...` page URL is rejected |
| `sbomSha256` | string | No | Hex SHA-256 digest of the file at `sbomUrl`; the build fails if the download does not match. When omitted, the file is not verified, and the build log records the digest of what was downloaded |
| `user` | string | Yes | A `systemConfig.users` entry (not `root`) that runs `openedge-cli` on first boot |
| `url` | string | No | `https://` URL of the rendered `openedge-cli` file, pinned to a commit or tag. The same GitHub rule as for `sbomUrl` applies. When omitted, ICT installs the CLI the output was generated with, named by its `cli-url` header |
| `sha256` | string | With `url` | Hex SHA-256 digest of the file at `url`; the build fails if the download does not match |
| `modules` | string[] | No | Profiles or modules to install, as accepted by `openedge-cli install`. When omitted, the output's `module-list`; when set, it must equal it |
| `args` | string[] | No | Extra arguments (for example `--edgepack`) passed to the first-boot `openedge-cli install` (no spaces, quotes, `$` or `;`). When omitted, the arguments in the output's `install-cmdline`; when set, including `[]` for none, they must equal them, since some profiles choose modules based on them |

At build time ICT downloads the file at `sbomUrl`, checks it against
`sbomSha256` when set, and then:

- Adds the packages it lists to `systemConfig.packages`. Versions written as
  `name=version` or `name=version*` (the newest version starting with
  `version`) are installed at exactly the version selected. Artifacts listed
  by URL are left to `openedge-cli` on first boot.
- Adds the apt repositories it lists, writing their sources list, keyring, and
  preferences files at the paths `openedge-cli` uses. A `packageRepositories`
  entry with the same URL and suite is replaced by the one from the file.
- Downloads the CLI: the one at `url`, checked against `sha256`, or, without
  `url`, the one at the file's `cli-url`, checked against its `cli-sha256`
  header when present. A `cli-url`, `module-list`, or `install-cmdline` it
  takes in place of an omitted field must pass the same checks as that field.
  The build fails when `url` names a different version of the CLI than
  `cli-url`, or when a digest does not match. ICT then completes
  the section with the CLI it installed, the digests of both files, and the
  modules and arguments, so the template the image carries records exactly
  what was installed.
- Fails the build when the file's `module-list` differs from `modules`, a
  listed package conflicts with the template's version of it, a package the
  file requires not to be installed is in `systemConfig.packages`, or a
  kernel parameter it lists is missing from `systemConfig.kernel.cmdline`.
- Fails the build when a kernel package it lists does not match the
  template's kernel: a kernel image must be one of the template's kernel
  packages, a meta-package such as `linux-image-generic-7.0` must name the
  template kernel's series, and headers, modules, or tools must be for the
  template kernel's release.

On first boot, a generated provisioning script
(`/usr/local/sbin/ict-oep-installer.sh`, ordered after the template's own
`provisioning.scripts`) runs as `user`: the CLI's `setup` command, which saves
it as `~/.local/bin/openedge-cli`, and then `openedge-cli install` with
`modules` and `args`. The user has passwordless sudo only while the script
runs; the grant is kept in `/run`, so it is removed when the script exits and is gone after any reboot, even on an immutable image. The sudoers file that includes the grant directory stays in the image, so a `tmpfiles.d` entry (`/etc/tmpfiles.d/ict-oep-installer.conf`) has systemd create the empty directory at every boot; on Ubuntu 26.04, whose `sudo` is sudo-rs, a missing directory would otherwise stop `sudo` for every user. The script runs again at the next boot only when
`openedge-cli` reboots the system to finish an installation step. If
`openedge-cli` fails, the script is not run again at boot (it has
`stopOnFailure`): the login prompt and the message of the day tell an
administrator to read the journal and, after fixing the problem, run
`sudo /usr/libexec/ict-provision-report retry oep-installer`. That runs the
script again as the configured user with the temporary sudo grant, so it also
recovers a failure before `openedge-cli setup` completed, and it works for a user
without sudo rights of their own. A user who has sudo can instead run
`~/.local/bin/openedge-cli resume` and then
`sudo /usr/libexec/ict-provision-report done oep-installer` to clear the
notice. An `imageType: img` image keeps no state across boots, so there the
script has neither `stopOnFailure` nor a hint and runs again at every boot until
it succeeds. ICT
copies the CLI to `/usr/local/share/oep-installer/` and adds `sudo` to the
image's packages. Samples that run on top of a blueprint are not part of the
image; install them afterwards with `openedge-cli install <sample>`.

To download from a private GitHub repository, provide a GitHub token with
read access, for example the one the GitHub CLI stores
(`gh config get -h github.com oauth_token`, or `gh auth token` on newer
versions). ICT uses the first of these that is set:

1. `build --oep-installer-token-file FILE`: a file holding the token for that
   build only. The Web UI uses this for a token entered for one build.
2. `ICT_OEP_INSTALLER_TOKEN`: the token itself, for a build run from a shell.
3. `ICT_OEP_INSTALLER_TOKEN_FILE`: the path of a file holding the token, such
   as a mounted Docker or Kubernetes secret.
4. `oep_installer.token_file` in the global configuration file: the path of a
   file holding the token. Use this for the Web UI with `serve --sudo`, which
   does not pass the variables above through `sudo`.

Keep a token file owned by root with mode `0600`; ICT warns when other users
can read it. ICT sends the token only to GitHub hosts and never logs it.
Behind a proxy that
inspects TLS traffic, the build host must trust the proxy's root certificate
(for example in `/usr/local/share/ca-certificates/`, followed by
`update-ca-certificates`), or the download fails with a certificate error.

A child template's `oepInstaller` section replaces an inherited one as a
whole. The section is rejected in overlay mode.

```yaml
systemConfig:
  users:
    - name: edge
  oepInstaller:
    url: https://raw.githubusercontent.com/<org>/oep-installer-cli/<commit>/rendered/openedge-cli-federal-aerospace
    sha256: <sha256 of the CLI>
    sbomUrl: https://raw.githubusercontent.com/<org>/oep-installer-cli/<commit>/rendered/sbom-handheld-blueprint-ubuntu-24.04.5.yaml
    sbomSha256: <sha256 of the output file>
    modules:
      - handheld_blueprint
    user: edge
    args: ["--edgepack"]
```

The output file pins the kernel of the host it was generated on (for example
`linux-headers-7.0.0-38-generic`), so the template must install that exact
kernel.

**Following a branch.** While the OEP Installer is in development, a template
can name only the output, on a branch, and the user:

```yaml
systemConfig:
  oepInstaller:
    sbomUrl: https://raw.githubusercontent.com/<org>/oep-installer-cli/release-2026.3.0/rendered/sbom-handheld-blueprint-docker-ubuntu-24.04.5.yaml
    user: edge
```

Each build then uses the output at the tip of the branch, with the CLI, modules,
and arguments it names, so fixes on the branch need no template change. Builds
of the same template are not reproducible, and the output is not verified; the
CLI is verified only when the output gives its `cli-sha256`. A change of
kernel or kernel parameters on the branch still needs the template to change
with it. For a release, pin `sbomUrl` to a commit or tag and set `sbomSha256`:
the output then pins the CLI by commit and, with `cli-sha256`, by digest.

## Package Repositories

Use `packageRepositories` to add extra Debian or RPM repositories to a build.
Each entry defines where to fetch package metadata and how candidates are
selected when the same package exists in multiple repositories.

### Repository Fields

- `codename`: repository identifier.
- `url`: repository base URL.
- `component`: optional Debian component (for example, `main`, `universe`) for multi-component repositories.
- `pkey`: GPG key reference; supports `http://`/`https://` URLs, `file://` URLs, absolute local paths, or `[trusted=yes]` for supported Debian flows.
- `priority`: numeric repository preference used in conflict resolution.
- `allowPackages`: optional package white list for metadata filtering.

### Priority Behavior

`priority` is evaluated during package candidate selection across repositories.

- Higher numeric values are preferred.
- Debian resolver also supports APT-like behavior:
  - `< 0`: block packages from that repository
  - `990`: prefer over default repositories
  - `1000`: install even if lower version
  - `> 1000`: force preference

When candidates have equivalent priority, version constraints and dependency
context determine the final package choice.

### AllowPackages White List

`allowPackages` limits which package names are indexed from a specific
repository.

- If omitted or empty, all repository packages are eligible.
- If present, only matching package names are indexed.
- Supported matching modes:
  - exact name (for example `spice-server`)
  - prefix/version pin (for example `kernel-6.17.11`)
  - glob patterns (for example `libva*`, `wayland*`)

Filtering happens at metadata-parse time, before dependency resolution.

---

## Template Merge Behavior

When your user template is merged with the default template, different sections
follow different strategies:

| Section | Strategy |
|---------|----------|
| `image.name`, `image.version` | User overrides default if non-empty |
| `target` | User value used entirely |
| `disk` | User replaces entire default if non-empty |
| `systemConfig.packages` | **Additive** - user packages appended to defaults (deduplicated). A user entry pinning a version (`curl_8.5.0-2`) replaces the default's entry for the same package; a bare one (`curl`) leaves the default's entry in place |
| `systemConfig.kernel` | User overrides `version`, `cmdline`, `packages` individually if non-empty |
| `systemConfig.bootloader` | User overrides individual fields if non-empty |
| `systemConfig.network` | User overrides `backend` if non-empty; `interfaces` replaced when provided |
| `systemConfig.users` | Merged by `name` - same-name users merged field-by-field; new users appended |
| `systemConfig.additionalFiles` | Merged by `final` path - same destination overrides; new files appended |
| `systemConfig.configurations` | **Additive** - user commands appended after defaults |
| `systemConfig.immutability` | Merged only if user explicitly provides the section |
| `systemConfig.fde` | Merged only if user explicitly provides the section |
| `packageRepositories` | Merged by `codename` - same codename overrides; new repos appended |

## Template Extends (Inheritance)

User templates can inherit from another template with the optional
`extends:` field. This lets you keep minimal *delta* templates that pick up
updates from their parent automatically, while still overriding anything
you need to change. Each template inherits from **at most one** parent
(single inheritance), so a chain is always a simple linear sequence
`root → ... → leaf` — no diamond problem.

### Syntax

`extends:` is a top-level string field. Its value is a path to a parent
template file, resolved **relative to the child template's directory**.
`.yml` and `.yaml` are both accepted; symbolic links are not.

The canonical two-level example ships in the repo at
`image-templates/ubuntu24/ubuntu24-x86_64-extends-example-raw.yml`:

```yaml
# Inherit everything (disk layout, systemConfig, immutability, ...) from the
# parent template, resolved relative to this file's directory. The parent's
# target must match this template's target. Values below override or extend the
# parent using the standard merge strategies (packages are additive).
extends: "ubuntu24-x86_64-minimal-raw.yml"

image:
  name: ubuntu24-x86_64-extends-example
  version: "24.04"

target:
  os: ubuntu # Must match the parent template's target
  dist: ubuntu24
  arch: x86_64
  imageType: raw

systemConfig:
  name: Extends_Example
  # These packages are merged additively on top of the parent's package list.
  packages:
    - htop
    - curl
```

### Merge Behavior in a Chain

The same per-section rules that govern the [user↔default merge
above](#template-merge-behavior) apply at every level of an `extends`
chain. Because `MergeConfigurations(child, parent)` is a pure function of
two inputs, applying it iteratively as a fold produces the same set of
merged fields at any depth: if the merge is deterministic for two
layers, it is deterministic for N. Note that the ordering of slice
entries merged by key (`systemConfig.users` by name, and
`systemConfig.additionalFiles` by destination path) is not guaranteed to
be stable across runs — the merge implementation uses a map to
deduplicate keys, so the emitted slice order for those two fields may
vary. Every other field's ordering is stable. The table below lists the
full behavior across a chain:

| Section | Rule (chain semantics) |
|---------|------------------------|
| `image.name`, `image.version` | Non-empty child value overrides; last non-empty level in the chain wins |
| `target` | Replaced wholesale by the child's value (all four sub-fields together) |
| `baseline` / `overlayPolicy` | Non-nil child pointer replaces the parent value |
| `disk` | Wholesale replacement when the child provides a non-empty disk config |
| `systemConfig.name` / `.description` / `.hostname` / `.initramfs.template` | Non-empty child overrides |
| `systemConfig.packages` | **Additive union, deduplicated**; each level's packages are appended in chain order and de-duplicated, so a child cannot remove a parent's package. Where a child lists a package the parent also lists, one entry survives: a child pinning a version (`pkg_1.2`) replaces the parent's entry, pinned or not, in place, and a child's bare `pkg` leaves the parent's entry to decide. Glob entries (`libva*`) are deduplicated by exact string only |
| `systemConfig.users` | Merged by `name`: same-name entries are field-level merged; new users included (slice order not guaranteed to be stable across runs) |
| `systemConfig.additionalFiles` | Merged by `final` destination path: same target overrides; new files included (slice order not guaranteed to be stable across runs) |
| `systemConfig.configurations` | **Additive concat**: appended in chain order (root first, leaf last), no deduplication |
| `systemConfig.kernel` | Per-field override: `version`, `cmdline`, `packages`, `enableExtraModules` |
| `systemConfig.bootloader` | Per-field override: `bootType`, `provider` |
| `systemConfig.network` | Per-field: `backend` overrides if non-empty; `interfaces` replaced when the child provides them |
| `systemConfig.immutability` | Merged only when the child provides some immutability configuration |
| `packageRepositories` | Merged by `codename`: same codename overrides; new codenames appended |
| `extends` | **Stripped from the final merged output** — it is a build-time directive, not part of the built template |

The rules quoted above are the exact per-field strategies enforced by
`MergeConfigurations` in `internal/config/merge.go`.

> **Overlay mode caveat**: when the leaf template uses `baseline.mode:
> overlay`, the additive-packages rule is deliberately overridden. The
> merged package list becomes exactly the user's declared packages — the
> baseline already ships the create-mode toolchain, and unioning it back
> in would drag in bootloader packages whose strict version pins the
> frozen baseline cannot satisfy.

### Chain Resolution

At load time, the resolver walks the chain from leaf to root and then
folds it back in **root-to-leaf order** so leaf values have the highest
precedence. Once the chain is folded, the OS defaults for the target
distribution are applied underneath, producing the effective layering:

```
OS defaults → root template → intermediate levels → leaf template
```

Each successive level takes precedence over everything below it. The
merge is applied pairwise: `fold(MergeConfigurations, defaults, [root,
level1, ..., leaf])`.

The build command logs the resolved chain at info level so you can see
the inheritance hierarchy directly in build output:

```
Extends chain: root.yml -> child.yml -> leaf.yml
```

**Worked example.** Consider three templates where the leaf declares
`packages: [my-custom-app]`, the middle level declares `packages:
[prometheus-node-exporter, grafana-agent]`, the root declares `packages:
[docker-cli, containerd]`, and the OS defaults declare
`packages: [openssh-server]`. The final merged template's package list
is the union: `openssh-server, docker-cli, containerd,
prometheus-node-exporter, grafana-agent, my-custom-app` (deduplicated,
default order preserved). If any two levels also set `kernel.version`,
the last non-empty value in the chain wins.

### Limitations and Validation Rules

- **Single inheritance.** Each template may reference at most one parent
  via `extends:`. Multiple inheritance and diamond-shaped graphs are not
  supported.
- **Cycle detection.** The resolver walks the chain with a visited-set
  keyed on the symlink-resolved canonical absolute path of each
  template. Any repeat is rejected with
  `circular extends detected: A -> B -> A`. Canonicalizing the path
  ensures a directory symlink cannot alias two textual paths to the same
  file and evade the check.
- **Target match.** Every template in the chain must share the same
  `target.os`, `target.dist`, `target.arch`, and `target.imageType`. A
  mismatch at any level is rejected with
  `extends target mismatch at level N: child targets os/dist/arch/imageType but parent targets ...`.
- **Depth warning.** Chains that exceed 4 levels emit
  `extends chain depth N exceeds recommended maximum of 4` as a
  warning. This is a soft cap intended to keep hierarchies maintainable
  — the build still succeeds.
- **Path containment.** The parent path is resolved relative to the
  child template's directory. Both a lexical guard and a
  symlink-resolved guard reject any path that escapes that directory
  (`extends path escapes child template's directory: ...`), so a parent
  cannot pull a template in from an unrelated location on disk.
- **Symlink rejection.** Parent templates that are themselves symbolic
  links are rejected at load time, matching the same policy the CLI uses
  for the leaf template.
- **File extension.** Only `.yml` and `.yaml` extensions are accepted;
  other extensions are rejected.
- **Schema.** `extends:` is defined as a plain optional string in
  `os-image-template.schema.json` with no `pattern` or `format`
  constraint — all validation happens in Go at load time so the errors
  above carry more context than a schema violation would.
- **Output stripping.** The `extends:` field is stripped from the final
  merged template because it is a build-time directive, not part of the
  built image's declarative state.

### Debugging an Extends Chain

The `resolve` subcommand renders a template exactly as the build system
sees it after the chain is folded:

```bash
# Chain-only merge, without OS defaults (useful for verifying inheritance)
image-composer-tool resolve image-templates/ubuntu24/ubuntu24-x86_64-extends-example-raw.yml

# Full build-time view: OS defaults as base, extends chain folded on top (leaf wins)
image-composer-tool resolve image-templates/ubuntu24/ubuntu24-x86_64-extends-example-raw.yml --full
```

The output includes the merged `systemConfig.packages` union and every
other field as it would be used at build time. Sensitive fields (user
passwords, `hash_algo` values, and secure-boot key/cert paths) are
redacted so the output is safe to paste into an issue or a code review.
See [Resolve Command](./image-composer-tool-cli-specification.md#resolve-command)
for the full CLI reference.

### Advanced Mode's Use of Extends

The web UI's Advanced tab applies its overrides — the Image Name, the selected
packages, and the enabled package repositories — by generating a small
`extends` delta over the matched curated template, rather than rewriting the
curated file or inventing a separate override mechanism. For a selection
with an override, `POST /templates/compose` and `POST /builds` both:

1. Look up the matched curated template via the manifest, exactly as Basic
   mode does.
2. Generate a delta (`extends: <curated template>`, restating `image`/`target`
   with the override applied, plus `systemConfig.packages` and
   `packageRepositories` for whatever the Packages step selected) and write it
   into the templates directory under a server-generated name
   (`.ict-adv-<uuid>.yml`, gitignored).
3. Resolve or build that delta instead of the curated file.
4. Remove the generated delta once it is no longer needed — immediately after
   a compose response, or once the build's real child process has actually
   exited. A self-contained, merged copy of the resolved template is archived
   to the build's directory *before the build is even started* — not just at
   the end — so the per-build template download always serves the full
   template from the moment the build is accepted, through every stage of
   composing, and for every outcome (success, failure, cancellation, or a
   cancel that misses its hard deadline). The delta itself is left on disk
   until the real process is later confirmed to have exited, since a
   still-running process may still have it open; only the archived copy, not
   the live delta, backs the download in the meantime.

The delta must live in the templates directory (or an ancestor of it) because
of the path containment rule above — a parent must resolve at or below the
child's own directory, so a generated child cannot reference a curated parent
from anywhere else, such as a per-build work directory.

Consequently, `POST /templates/compose`'s `yaml` field is **not** the curated
template's bytes verbatim (as it is for Basic mode's own preview) — it is the
fully resolved template, equivalent to running `resolve --full` against
whichever file (curated or delta) was actually resolved. This guarantees the
template shown in the Review step and the template a build runs are always the
same file, merged the same way.

#### What the Packages Step Contributes

A package the Packages step selects is emitted as a `systemConfig.packages`
entry. A pinned version uses the `name_version` form the package resolvers
match (`curl_8.5.0-2ubuntu10.13`, epoch included where the repository publishes
one); an unpinned pick is the bare name and floats to whatever the repository
publishes at build time. Entries are emitted sorted, so the same set of picks
always renders the same delta regardless of the order they were clicked in.

Each **enabled** repository is emitted as a `packageRepositories` entry, so a
package picked from a repository the curated template does not already
configure can still be resolved. The entry's `codename`, `url` and `component`
come from the catalog's index metadata and its `pkey` from the catalog's
`pkey` field, which holds the same signing-key URL the authored templates use
for that repository. Repositories the catalog marks `enabledByDefault` are
**not** emitted: they are each target's base repository, already supplied by
the per-OS `providerconfigs/`, so re-declaring them would duplicate
configuration the build already has.

> **Pinning a package the curated template already lists.** Per the merge table
> above, a pinned entry replaces the curated template's entry for the same
> package, whether that entry is unpinned (`curl`) or pinned to another version,
> so the resolved template requests the package once, at your version. To let
> the curated template's entry decide, choose "Latest" for that package.

Because the delta is a template in its own right, the Review step can show it
directly: `POST /templates/compose` returns `deltaYaml` (the generated delta
verbatim), `baseYaml` (the curated template resolved *without* the overrides)
and `yaml` (the two merged — what the build runs), which the Review step
presents as "Your changes", "Base template" and "Resolved". A selection with no
overrides generates no delta, so only `yaml` is returned.

See [ADR: Advanced mode template modification via
extends](../../architecture-decision-record/adr-web-ui-advanced-mode-extends.md)
for the full design rationale, including why an image-type override is not
supported the same way.

### Advanced Mode's Repository Catalog

The Advanced tab's repository picker is driven by a catalog at
`internal/api/service/data/package-repos.yaml`, not by the selected template.
The catalog mirrors the two places repositories are really declared — each
template's own `packageRepositories:` block, and the per-OS
`config/osv/<os>/<dist>/providerconfigs/*_repo.yml` — so the picker only offers
repositories that a build of that target could actually install from.

Alongside the picker's presentation fields, each entry carries an `index:` list
naming the package indexes a search reads. One catalog entry can need several
indexes: a Debian-style base repository spans a release, `-security` and
`-updates` suite, and Ubuntu serves those from two different hosts plus a third
for `aarch64`. Each index entry may therefore override the repository's base
`url` and restrict itself to particular `arch` values. Where a template omits
`component`, the catalog records `main`, matching the default that
`generateAptSourcesContent` applies when writing a build's apt sources — so a
search reads the same component a build installs from.

Each optional entry also carries a `pkey`: the signing-key URL written into the
`packageRepositories` entry a generated delta emits when the user enables that
repository (see [What the Packages Step
Contributes](#what-the-packages-step-contributes)). The value is the same key
URL the authored templates already use for that repository, so an
Advanced-mode build verifies against exactly what a hand-written one would. It
is distinct from `gpgKeyPath`, which is a *local* keyring file a package
*search* reads. `GET /package-repos` publishes only a `hasSigningKey` flag, not
the URL; a repository with no key is still selectable, but the picker states
that its packages are fetched without verifying the repository's signature.

Because the catalog duplicates information, unit tests assert the mirroring
holds in both directions: every repository a manifest-reachable template or
providerconfig declares must be covered by a catalog index. Adding a repository
to a template therefore fails the build until it is catalogued too, rather than
silently producing a package picker that cannot find that repository's packages.
A further test requires every optional entry to carry a `pkey`, so a new
repository cannot quietly start producing unverified builds.

Repositories for target OSes the manifest does not offer are deliberately
absent; the picker can never query them. They should be added alongside the
manifest combination that makes them reachable.

#### Repositories Only a Template Declares

A template served from outside this repository, through `serve --manifest` and
`--templates-dir`, can declare a repository the catalog does not carry, such as
a vendor snapshot or a PPA only that template uses. `POST /templates/compose`
reports each one too: its id, prefixed `template-`, is in `templateRepos`, and
`templateOnlyRepos` carries a catalog-shaped entry for it, built from the
template's own `url`, `codename`, `component`, `priority` and `pkey` and labelled
by host and the end of its path (for example
`ppa.launchpadcontent.net …/lp2168017/ubuntu (resolute)`). The id is derived
from the target and the repository's URL, suite and components, so it is the
same on every compose.

The Packages step lists such a repository under **Already included** with the
template's other repositories, and browses and searches it like a catalogued
one: `GET /packages/search` and `/packages/search/stream` accept its id once a
compose has returned it. `GET /package-repos` never lists it, so it is not
offered as optional for other templates, and an unfiltered search does not
read it. Only repositories named by templates the server itself serves are ever
fetched this way; a client can name an id a compose returned, never a URL. The
server must be able to reach the repository for its packages to show; when it
cannot, the step reports it as unreadable, as for a catalogued repository.

### See Also

- [ADR: template `extends`](../../architecture-decision-record/adr-template-extends.md) — design rationale and full validation matrix
- [ADR: package picker UX](../../architecture-decision-record/adr-package-picker-ux.md) — the Advanced tab's repository and package selection design
- [ADR: Advanced mode template modification via extends](../../architecture-decision-record/adr-web-ui-advanced-mode-extends.md) — how the web UI applies overrides through a generated delta
- [Resolve Command](./image-composer-tool-cli-specification.md#resolve-command) — CLI reference for `image-composer-tool resolve`
- [Template Merge Behavior](#template-merge-behavior) — the two-layer user↔default merge rules an extends chain reuses at every level

## Variable Substitution

Templates support variable substitution using `${variable_name}` syntax. You
can provide variable values via a separate YAML file or command-line flags at
build time.

To learn how variables interact with each build stage, see
[Build Stages in Detail](./image-composer-tool-build-process.md#build-stages-in-detail).

## WSL Required Fields

To compose a WSL-compatible image, set `target.imageType: wsl2` and include a
WSL-compatible `disk` artifact definition.

| Field | Required for WSL | Requirement |
|-------|------------------|-------------|
| `image.name` | **Yes** | Standard image identifier |
| `image.version` | **Yes** | Standard image version |
| `target.os` | **Yes** | Any supported OS/distribution with a WSL2 default template |
| `target.dist` | **Yes** | Distribution for the selected OS (for example, `ubuntu24`) |
| `target.arch` | **Yes** | Use `x86_64` for current WSL2 templates |
| `target.imageType` | **Yes** | Must be `wsl2` |
| `disk.name` | **Yes** | Required when `imageType: wsl2` |
| `disk.artifacts[].type` | **Yes** | Must be `tar` |
| `disk.artifacts[].compression` | **Yes** | Must be `gz` |

Additional notes for WSL builds:

- The default Ubuntu WSL template seeds the standard Ubuntu apt sources via
  `systemConfig.additionalFiles` (for example, `ubuntu-noble.list`), which is
  the same mechanism used by the raw and initrd defaults.
- `disk.partitionTableType` and `disk.partitions` are not used for `wsl2` templates.
- `systemConfig.kernel` is not allowed for `wsl2` templates.

Example `disk` block for WSL:

```yaml
disk:
  name: ubuntu24-x86_64-agentic
  artifacts:
    - type: tar
      compression: gz
```

See the full end-to-end example at
[`image-templates/ubuntu24/ubuntu24-x86_64-agentic-wsl2.yml`](../../image-templates/ubuntu24/ubuntu24-x86_64-agentic-wsl2.yml).

## Best Practices

1. **Start from examples** - copy a template from `image-templates/` and modify
   only the fields you need. Let defaults handle the rest.
2. **Keep templates minimal** - override only what differs from the default.
   Smaller templates are easier to maintain and review.
3. **Use descriptive names** - name images and configs after their purpose
   (e.g., `factory-floor-edge`, not `test-image-3`).
4. **Version control your templates** - store them in Git alongside your
   deployment code.
5. **Validate before building** - run `image-composer-tool validate template.yml`
   to catch errors early.
6. **Prefer `additionalFiles` over `configurations`** - copying config files is
   more reproducible than running arbitrary shell commands.

## Related Documentation

- [Understanding the Build Process](./image-composer-tool-build-process.md)
- [Multiple Package Repository Support](./image-composer-tool-multi-repo-support.md)
- [ICT CLI Reference](./image-composer-tool-cli-specification.md)
- [Common Build Patterns](./image-composer-tool-build-process.md#common-build-patterns)

<!--hide_directive
:::{toctree}
:hidden:

image-composer-tool-multi-repo-support
:::
hide_directive-->
