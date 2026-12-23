# Usage Guide

A practical guide for common ICT workflows. For the complete
command reference, see the
[CLI Specification](../architecture/image-composer-tool-cli-specification.md).

## Table of Contents

  - [Debian Package CI](#debian-package-ci)
  - [Binary Location](#binary-location)
  - [Commands Overview](#commands-overview)
  - [Building an Image](#building-an-image)
    - [Build Output](#build-output)
  - [Building an Image in a Docker Container](#building-an-image-in-a-docker-container)
  - [Overlaying an Ubuntu Installer ISO](#overlaying-an-ubuntu-installer-iso)
    - [Adding packages that are not in an apt repository](#adding-packages-that-are-not-in-an-apt-repository)
    - [Testing the ISO](#testing-the-iso)
  - [Comparing Overlay Outputs](#comparing-overlay-outputs)
    - [Baseline RAW vs Overlay RAW](#baseline-raw-vs-overlay-raw)
    - [SBOM Comparison (Complete SBOM)](#sbom-comparison-complete-sbom)
    - [Delta SBOM: Optional Quick-Change View](#delta-sbom-optional-quick-change-view)
  - [Validating a Template](#validating-a-template)
  - [Resolving a Template](#resolving-a-template)
    - [Debugging an Extends Chain](#debugging-an-extends-chain)
  - [Configuration](#configuration)
  - [Operations Requiring Sudo](#operations-requiring-sudo)
  - [Shell Completion](#shell-completion)
  - [Template Examples](#template-examples)
    - [Minimal Edge Device](#minimal-edge-device)
    - [Development Environment](#development-environment)
    - [Edge Microvisor Toolkit](#edge-microvisor-toolkit)
  - [Related Documentation](#related-documentation)

---

## Debian Package CI

The [Debian Package workflow](https://github.com/open-edge-platform/image-composer-tool/blob/main/.github/workflows/ci-debian.yml) runs
on `ict-*` tag pushes, manual dispatch, and pull requests targeting `main`.
It reuses the existing pre-merge security, Go lint, and unit-test/coverage
workflows before building natively with Go and `dpkg-deb`. Docker and Earthly
are not required for package creation. Coverage ratcheting is disabled
for package runs; existing standalone test workflows retain their behavior.
Fuzz and OS-image workflows remain separate.

The `ict` amd64 package includes the ICT CLI, live-installer, OS configurations
under `/etc/image-composer-tool`, and upstream example templates. Configuration
files are conffiles: removal retains local edits and purge deletes them.
CI verifies installation, CLI version, configuration, removal, and purge in
Ubuntu 24.04 and Debian 12 containers. It does not compose an OS image.

Scans include the shared workflow's Gitleaks, Trivy, Zizmor and Bandit checks,
plus govulncheck and CodeQL's extended Go security queries. CodeQL analysis
and report generation must succeed before packaging; its SARIF report is
published as an artifact. The repository's existing default CodeQL setup
continues to populate GitHub code scanning. Existing scan/coverage reports and the package/SBOM artifact
are linked individually in the Publish summary. GitHub Actions downloads are
ZIP archives; no external publishing is configured.

Tags such as `ict-2026.3` produce version `2026.3`; `ict-2026.3-rc1` produces
`2026.3~rc1` and a GitHub prerelease. The workflow must exist at the tagged
commit. After all gates pass, a tag run uploads the `.deb`, SPDX SBOM and
checksums to GitHub Releases. Release notes include package metadata, the
source commit, an installation command, validation details, and a workflow
report link. Release filenames replace `~` with `.`, while
the version inside the package retains `~`. Reruns replace assets on the same
release, refresh its notes, and do not mark it as latest. PR and branch-based manual runs publish
Actions artifacts only. Manual dispatch requires the workflow on the default
branch.

To build locally with Go 1.26.1 or newer and `dpkg-deb`:

```bash
bash scripts/build-deb.sh --version 2026.3
sudo apt install ./dist/ict_2026.3_amd64.deb
```

Without `--version`, the script creates a snapshot version. Use `--output`
to select an output directory. It produces one amd64 `.deb`, `SHA256SUMS`,
and `image-composer-tool.version`. Both binaries are built directly from Go
sources; no UI container or OS image is built. Clean-container install tests
in CI still use Docker, and the reused coverage workflow still uses Earthly.
The existing Earthfile targets are unchanged.

## Binary Location

The path to the `image-composer-tool` binary depends on how you built or
installed it:

| Build method | Binary path |
|-------------|-------------|
| `go build ./cmd/image-composer-tool` | `./image-composer-tool` |
| `earthly +build` | `./build/image-composer-tool` |
| Debian package | `image-composer-tool` (installed to `/usr/local/bin/`) |

The examples below use `./image-composer-tool` (the `go build` location).
Substitute the path that matches your setup.

## Commands Overview

```bash
image-composer-tool build         # Build an image from a template
image-composer-tool validate      # Validate a template without building
image-composer-tool resolve       # Print the merged template YAML for debugging
image-composer-tool inspect       # Inspect a raw image's structure
image-composer-tool compare       # Compare two images
image-composer-tool ai            # AI-powered template generation (RAG)
image-composer-tool cache clean   # Manage cached artifacts
image-composer-tool config        # Manage configuration (init, show)
image-composer-tool version       # Display version info
image-composer-tool --help        # Show all commands and options
```

For the full details on every command — including `inspect`, `compare`, and
`cache` — see the
[CLI Specification](../architecture/image-composer-tool-cli-specification.md#commands).

## Building an Image

> [!NOTE]
> **ISO images require the `live-installer` binary.** Build it before starting
> an ISO build:
>
> ```bash
> go build -buildmode=pie -o ./build/live-installer ./cmd/live-installer
> ```
>
> If you use `earthly +build`, both binaries are built automatically. See the
> [Installation Guide](./installation.md) for details.

```bash
# go build — binary is in the repo root
sudo -E ./image-composer-tool build image-templates/azl3/azl3-x86_64-edge-raw.yml

# earthly +build — binary is in ./build/
sudo -E ./build/image-composer-tool build image-templates/azl3/azl3-x86_64-edge-raw.yml

# Debian package — binary is on PATH
sudo image-composer-tool build /usr/share/image-composer-tool/examples/azl3/azl3-x86_64-edge-raw.yml

# Override config settings with flags
sudo -E ./image-composer-tool build --workers 16 --cache-dir /tmp/cache image-templates/azl3/azl3-x86_64-edge-raw.yml

# Build from scratch in throwaway cache/workspace dirs (removed after the build)
sudo -E ./image-composer-tool build --no-cache image-templates/azl3/azl3-x86_64-edge-raw.yml

# Override composition settings for one build (disk strategy, hostname, proxy, SSH keys)
sudo -E ./image-composer-tool build --disk-strategy largest --hostname edge-01 \
  --http-proxy http://proxy.example.com:3128 --ssh-authorized-key admin=$HOME/.ssh/id_ed25519.pub \
  image-templates/ubuntu24/ubuntu24-x86_64-edgepack-unattended-iso.yml
```

Common flags: `--workers`, `--cache-dir`, `--work-dir`, `--no-cache`, `--verbose`,
`--dotfile`, `--config`, `--log-level`. Composition overrides: `--disk-strategy`,
`--hostname`, `--http-proxy`, `--https-proxy`, `--ftp-proxy`,
`--no-proxy`, `--ssh-authorized-key`. For `systemConfig.oepInstaller` files in a
private repository, `--oep-installer-token-file FILE` reads the GitHub token
for that build from `FILE`.
See the full
[build flag reference](../architecture/image-composer-tool-cli-specification.md#build-command)
for descriptions and additional flags like `--system-packages-only`.

### Build Output

After the image finishes building, the output is placed under the configured
`work_dir`. The full path follows this pattern:

```
<work_dir>/<os>-<dist>-<arch>/imagebuild/<system-config-name>/
```

The default `work_dir` depends on how you installed the tool:

| Install method | Default `work_dir` | Example output path |
|----------------|-------------------|---------------------|
| Cloned repo | `./workspace` (relative to repo root) | `./workspace/azure-linux-azl3-x86_64/imagebuild/edge/` |
| Debian package | `/tmp/image-composer-tool` | `/tmp/image-composer-tool/azure-linux-azl3-x86_64/imagebuild/edge/` |

You can override it with `--work-dir` or by setting `work_dir` in your
configuration file.

An ISO build also leaves the SPDX SBOM of the installed system
(`spdx_manifest_*.json`), a composition manifest
(`<image-name>-<version>.composition.json`), and the merged template
(`template-dump.yaml`) in this directory, with the per-package SBOM metadata
the ISO's installer uses in `sbom-metadata.yaml` beside it. See the
[Unattended ISO Installer Tutorial](./unattended-iso-provisioning.md).

## Building an Image in a Docker Container

Instead of installing the tool and running builds with `sudo`, you can build
inside the ICT container image, which carries `image-composer-tool` and every
program a build runs:

```bash
docker build -f build/ict/Dockerfile --target ict -t ict .
scripts/build-in-container.sh my-template.yml ./out
```

`earthly +ict-image` builds the same image and also records the version and git
commit in it (`--VERSION=<tag>` sets the version and the image tag,
`--ICT_IMAGE_NAME=<name>` the image name). `earthly +ict-image-preflight` also
checks that every program ICT may run is present in the image.

The OS image and its SBOM land in `./out/<system-config-name>/`, owned by you.
The container runs privileged with the host's `/dev` mounted, so it is
root-equivalent on the host. The
[CLI Quick Start (Docker)](./cli-docker-quick-start.md) covers writing a
template, the mounts, and every option of the script.

The script wraps one `docker run`, which runs
`/opt/ict/scripts/container-build.sh` inside the container. To run that
yourself, mount the template's directory and your output directory, and pass
the output's mount point as `--output`; it must be a mounted volume, or the
files would disappear with the container. Create the output directory first,
so it is not owned by root:

```bash
mkdir -p out
docker run --rm --init --privileged -v /dev:/dev \
  -v "$PWD:/input:ro" -v "$PWD/out:/artifacts" \
  ict /opt/ict/scripts/container-build.sh \
    --template /input/my-template.yml --output /artifacts --owner "$(id -u):$(id -g)"
```

## Overlaying an Ubuntu Installer ISO

Overlay mode can start from an Ubuntu installer ISO and write an ISO. This is for
teams that ship an installer with extra packages, a different kernel and some
files already in it, without rebuilding the ISO from scratch. The installer runs
offline: everything it needs is on the media.

**You need**

- Ubuntu 24.04 or 26.04 as the build host, root (`sudo`), and the tools
  `xorriso`, `mksquashfs` (package `squashfs-tools`), `gpg` and `dpkg-deb`. A template
  that uses pinned `.deb` downloads (see below) also needs `dpkg-scanpackages`
  (package `dpkg-dev`).
- An Ubuntu installer ISO of release 24.04 or later. The layout it needs is the
  installer's layered one (`/casper/install-sources.yaml`). 26.04.1 desktop is the
  validated one.
- About 15 GB of free space in the work directory for the ISO, the layers and the
  output.

**Write the template.** Start from the example in
[ISO baselines](../architecture/image-composer-tool-templates.md#iso-baselines):
set `baseline.source.format: iso`, give the ISO as a local `path`, or as a `url`
(which requires its `sha256`), and set `target.imageType: iso`. List packages in `systemConfig.packages`
as for any overlay. To replace the stock kernel, use `overlayPolicy.replaceKernel`.

```bash
./image-composer-tool validate my-iso-overlay.yml
sudo -E ./image-composer-tool build my-iso-overlay.yml
```

The build prints the same package plan as other overlay builds, then its own stage
table: mounting the ISO, resolving packages, removing the stock kernel, staging the
pool, building the layer, and writing the ISO. A kernel swap and a handful of
packages takes a few minutes. The result is in the build directory:

```
ubuntu26-iso-overlay-26.04.1.iso
ubuntu26-iso-overlay-26.04.1.delta.spdx.json
```

Use `--baseline-image /path/to/other.iso` to build the same template against a
different ISO; a `sha256` in the template is checked against that file. A template
that downloads its ISO (`baseline.source.url`) must carry that `sha256`, so another
ISO needs its own `sha256` in the template (or a template with a `path`).

### Adding packages that are not in an apt repository

Packages normally come from apt repositories, which the template lists under
`packageRepositories`. For developmental builds that are not published there, a
repository entry can carry pinned downloads, and `additionalFiles` entries can
download files:

```yaml
packageRepositories:
  - codename: dev
    pkey: "[trusted=yes]"
    priority: 1001
    downloads:
      - url: https://example.com/builds/my-driver_1.2.3_amd64.deb
        sha256: <sha256 of the file>
        tokenEnv: BUILD_TOKEN      # optional, read from the environment
systemConfig:
  packages:
    - my-driver
```

Every download needs a `sha256`; the build fails if the file differs. A token is
read from the environment variable `tokenEnv` names, so start the build with
`sudo -E` and export the variable first. See
[`packageRepositories[].downloads`](../architecture/image-composer-tool-templates.md#packagerepositoriesdownloads)
and [`systemConfig.additionalFiles[]`](../architecture/image-composer-tool-templates.md#systemconfigadditionalfiles).

### Testing the ISO

Test the ISO as a USB stick, not only as a CD: the ISO keeps the original's hybrid
boot setup, and a USB stick is how it is normally used. In QEMU:

```bash
qemu-img create -f qcow2 target.qcow2 40G   # an empty disk to install to
qemu-system-x86_64 -enable-kvm -cpu host -m 6G -smp 4 \
  -bios /usr/share/ovmf/OVMF.fd \
  -device qemu-xhci -drive if=none,id=usb0,file=my.iso,format=raw,readonly=on \
  -device usb-storage,drive=usb0,bootindex=0 \
  -drive file=target.qcow2,if=virtio,format=qcow2 -nic none
```

The installer's "Ready to install" page lists the overlay's source, kernel and
packages. The overlay does not set the user, language or disk, so the installer
asks for them. After the install, the packages you listed are installed. If the
template sets `overlayPolicy.replaceKernel`, the installed system also has only the
replacement kernel; without it, the stock kernel stays.

**Limits to know about.** Ubuntu only; with `replaceKernel`, the stock kernel's files stay on the media
(they are removed from the installed system); the installer's live session still
boots the stock kernel; `systemConfig.configurations` run before the packages are
installed by the installer, so they cannot use them. The full list is in the
[ADR](../../architecture-decision-record/adr-overlay-iso.md#consequences-and-limitations).

## Comparing Overlay Outputs

An [overlay build](../architecture/image-composer-tool-templates.md#baseline)
layers packages onto an existing baseline RAW image and emits, alongside the
result, SPDX SBOM sidecars (see
[SBOM generation (overlay mode)](../architecture/image-composer-tool-templates.md#sbom-generation-overlay-mode)):

| Artifact | Name |
|----------|------|
| Overlay RAW image | `<name>-<version>.raw` |
| Delta SBOM (overlay changes only) | `<name>-<version>.delta.spdx.json` |
| Complete SBOM (full final inventory) | `<name>-<version>.complete.spdx.json` (only when a base SBOM is available; otherwise skipped) |

The existing `compare` command works directly against these outputs — no
overlay-specific flags are needed. The examples below assume the baseline is at
`baseline.raw` and the overlay build produced `myimage-1.0.*` under the build
output directory.

### Baseline RAW vs Overlay RAW

Compare the structural/binary differences between the baseline and the overlay
result. Add `--hash-images` to compute SHA256 and get a binary-identity verdict:

```bash
# Human-readable structural diff (partition table, filesystems, bootloader, SBOM metadata)
./image-composer-tool compare baseline.raw myimage-1.0.raw

# High-level counts as JSON, suitable for CI
./image-composer-tool compare --format=json --mode=summary baseline.raw myimage-1.0.raw

# Binary-identity check (slower — hashes both images)
./image-composer-tool compare --hash-images baseline.raw myimage-1.0.raw
```

Expected output pattern (text): a top `Equality:` verdict followed by the changed
sections. Because the overlay grows the disk and rewrites the embedded SBOM, the
verdict is `different`, and the summary reports `sbomChanged` and a size change:

```
Equality: different (meaningful diffs: ...)
Image:
  Size: 4.0 GiB -> 6.0 GiB
SBOM:
  PackageCount: 120 -> 123
```

The equality classes are `binary_identical` (only with `--hash-images`, when the
SHA256s match), `semantically_identical` / `semantically_identical_unverified`
(no meaningful diffs), or `different`.

> [!NOTE]
> In the default image modes the compare tool reports SBOM *metadata*
> (package count, canonical hash) only. For a package-by-package breakdown, use
> the SBOM comparison below.

### SBOM Comparison (Complete SBOM)

Use `--mode=spdx` for an accurate package-level diff. The complete SBOM
represents the full final image inventory, so comparing the baseline's SBOM
against the overlay complete SBOM reports exactly which packages were added or
upgraded:

```bash
# Compare the baseline SBOM against the overlay complete SBOM
./image-composer-tool compare --mode=spdx baseline.spdx.json myimage-1.0.complete.spdx.json

# Either argument may also be an image — its embedded SBOM (/usr/share/sbom) is
# extracted automatically, so you can compare the baseline RAW directly:
./image-composer-tool compare --mode=spdx baseline.raw myimage-1.0.complete.spdx.json

# JSON for tooling
./image-composer-tool compare --format=json --mode=spdx baseline.spdx.json myimage-1.0.complete.spdx.json
```

Expected output pattern (text): added, removed, and upgraded package lists. A
same-name version bump is reported as a single upgrade (`~`), not a remove + add:

```
SPDX Compare
============
Equal:    false
Packages: 120 -> 123

Added packages:
  + tree|2.1.1|...

Upgraded packages:
  ~ curl: 8.5.0 -> 8.6.0
```

Overlay builds are additive by default, so you will typically see additions and
upgrades. Removals appear only when
[`overlayPolicy.allowPackageRemoval`](../architecture/image-composer-tool-templates.md#overlaypolicy)
is enabled (a conflict-driven baseline package removal).

### Delta SBOM: Optional Quick-Change View

The delta SBOM lists only the overlay-contributed packages (what changed). It is
an **optional** convenience for a quick "what did this overlay add?" view without
diffing against the baseline — you can inspect it directly or diff it against an
empty document:

```bash
# The delta SBOM is a plain SPDX JSON file — read it directly
jq '.packages[].name' myimage-1.0.delta.spdx.json

# Or diff it against an empty SBOM to render the same added-package list via compare
echo '{"packages":[]}' > empty.spdx.json
./image-composer-tool compare --mode=spdx empty.spdx.json myimage-1.0.delta.spdx.json
```

For an authoritative before/after picture of the image, prefer the **complete**
SBOM comparison above; the delta is a shortcut, not a replacement.

## Validating a Template

Check a template for errors before starting a build:

```bash
./image-composer-tool validate image-templates/azl3/azl3-x86_64-edge-raw.yml

# Validate the template as build merges it: its extends chain and, in create
# mode, the OS defaults
./image-composer-tool validate --merged image-templates/azl3/azl3-x86_64-edge-raw.yml
```

`--merged` also fails when a user in `systemConfig.users` ends up with no
usable credential: any user, other than one with a `startupScript`, that has
neither a password nor an SSH authorized key.

## Resolving a Template

Print the merged template YAML to stdout — useful for debugging templates that
use `extends:` or for previewing exactly what the tool will build. Sensitive
fields (user passwords, `systemConfig.users[*].hash_algo`, the secure boot
signing paths `systemConfig.immutability.secureBootDBKey`,
`systemConfig.immutability.secureBootDBCrt`, and
`systemConfig.immutability.secureBootDBCer`, and the DKMS secure boot signing
paths `systemConfig.dkms.secureBoot.signingKeyPath`,
`systemConfig.dkms.secureBoot.signingCertPath`,
`systemConfig.dkms.secureBoot.targetKeyPath`, and
`systemConfig.dkms.secureBoot.targetCertPath`) are always redacted in the output,
as are the header values and URL query strings of `downloads` and `download`
entries and the query string of `baseline.source.url`:

```bash
# Chain-merge only, without OS defaults
./image-composer-tool resolve image-templates/ubuntu24/ubuntu24-x86_64-extends-example-raw.yml

# Full build-time view: extends chain + OS defaults
./image-composer-tool resolve image-templates/azl3/azl3-x86_64-edge-raw.yml --full
```

### Debugging an Extends Chain

When a template uses `extends:` to inherit from a parent, `resolve` folds
the chain and prints the effective template so you can verify what the
leaf actually inherits before running a build:

```bash
# Show what an extends child inherits from its parent
./image-composer-tool resolve image-templates/ubuntu24/ubuntu24-x86_64-extends-example-raw.yml
```

The output includes the union of the parent's and child's
`systemConfig.packages`, plus every other field folded through the
chain's per-section merge rules. OS defaults are not applied unless you
pass `--full`, so the output reflects only what the templates in the
chain declared — useful for spotting an accidentally-overridden field.
For the complete inheritance semantics (single-parent chains, cycle
detection, target-match rules, and the depth-warning threshold), see
[Template Extends (Inheritance)](../architecture/image-composer-tool-templates.md#template-extends-inheritance).

## Configuration

The tool uses a layered configuration: config file values are overridden by
command-line flags. A config file is auto-discovered from several standard
locations (current directory, home directory, `/etc/`), or you can specify one
explicitly with `--config`.

```bash
# Create a default configuration file
./image-composer-tool config init

# Show the active configuration
./image-composer-tool config show

# Use a specific configuration file
./image-composer-tool --config /path/to/config.yaml build template.yml
```

Key settings:

| Setting | Default (cloned repo) | Default (Debian pkg) |
|---------|----------------------|----------------------|
| `workers` | 8 | 8 |
| `cache_dir` | `./cache` | `/var/cache/image-composer-tool` |
| `work_dir` | `./workspace` | `/tmp/image-composer-tool` |

For the complete search order and all configuration fields, see
[Configuration Files](../architecture/image-composer-tool-cli-specification.md#configuration-files)
in the CLI Specification.

## Operations Requiring Sudo

The `build` command requires `sudo` because it performs system-level
operations: creating loop devices, mounting filesystems, setting up chroot
environments, installing packages, and configuring bootloaders.

Always run builds with `sudo -E` to preserve your environment variables
(such as `$PATH` and proxy settings).

## Shell Completion

```bash
# Auto-detect shell and install completion
./image-composer-tool completion install

# Or specify a shell: bash, zsh, fish, powershell
./image-composer-tool completion install --shell bash
```

After installing, reload your shell configuration (e.g., `source ~/.bashrc`).
For per-shell activation steps and manual completion script generation, see the
[Install-Completion Command](../architecture/image-composer-tool-cli-specification.md#install-completion-command)
reference.

## Template Examples

Templates are YAML files that define the requirements for an image build.
For the full template system documentation, see
[Creating and Reusing Image Templates](../architecture/image-composer-tool-templates.md).

The `image-templates/` directory contains ready-to-use examples for all
supported distributions and image types.

### Minimal Edge Device

```yaml
image:
  name: minimal-edge
  version: "1.0.0"

target:
  os: azure-linux
  dist: azl3
  arch: x86_64
  imageType: raw

systemConfig:
  name: minimal
  description: Minimal edge device configuration
  packages:
    - openssh-server
    - ca-certificates
  kernel:
    version: "6.12"
    cmdline: "quiet"
```

### Development Environment

```yaml
image:
  name: dev-environment
  version: "1.0.0"

target:
  os: azure-linux
  dist: azl3
  arch: x86_64
  imageType: raw

systemConfig:
  name: development
  description: Development environment with tools
  packages:
    - openssh-server
    - git
    - docker-ce
    - vim
    - curl
    - wget
    - python3
  kernel:
    version: "6.12"
    cmdline: "quiet splash"
```

### Edge Microvisor Toolkit

```yaml
image:
  name: emt-edge-device
  version: "1.0.0"

target:
  os: edge-microvisor-toolkit
  dist: emt3
  arch: x86_64
  imageType: raw

systemConfig:
  name: edge
  description: Edge Microvisor Toolkit configuration
  packages:
    - cloud-init
    - rsyslog
  kernel:
    version: "6.12"
    cmdline: "console=ttyS0,115200 console=tty0 loglevel=7"
```

---

## Related Documentation

- [AI-Powered Template Generation](./ai-template-generation.md)
- [CLI Specification and Reference](../architecture/image-composer-tool-cli-specification.md)
- [Image Templates](../architecture/image-composer-tool-templates.md)
- [Build Process](../architecture/image-composer-tool-build-process.md)
- [Installation Guide](./installation.md)
- [Edge Microvisor Toolkit](https://docs.openedgeplatform.intel.com/dev/edge-microvisor-toolkit/index.html)
