# Image Composer Tool (ICT)

[![License](https://img.shields.io/badge/License-MIT-blue.svg)](./LICENSE)
[![Go Lint Check](https://github.com/open-edge-platform/image-composer-tool/actions/workflows/go-lint.yml/badge.svg)](https://github.com/open-edge-platform/image-composer-tool/actions/workflows/go-lint.yml) [![Unit and Coverage](https://github.com/open-edge-platform/image-composer-tool/actions/workflows/unit-test-and-coverage-gate.yml/badge.svg)](https://github.com/open-edge-platform/image-composer-tool/actions/workflows/unit-test-and-coverage-gate.yml) [![Security scans (zizmor 🌈 + Trivy)](https://github.com/open-edge-platform/image-composer-tool/actions/workflows/pre-merge.yml/badge.svg)](https://github.com/open-edge-platform/image-composer-tool/actions/workflows/pre-merge.yml) [![Fuzz test](https://github.com/open-edge-platform/image-composer-tool/actions/workflows/fuzz-test.yml/badge.svg)](https://github.com/open-edge-platform/image-composer-tool/actions/workflows/fuzz-test.yml)

A command-line tool for building custom Linux images from pre-built packages. Define what you need in a YAML template, run one command, and get a bootable RAW or ISO image.

## How It Works

![ICT Build Flow](./docs/user-guide/_assets/image-composer-tool-build-flow.svg)

The diagram above illustrates the overall build flow and may show representative or planned provider/architecture
combinations. The table below lists the OS and architecture combinations that are currently supported.
## Supported Distributions

| OS | Distribution | Architecture |
|----|-------------|--------------|
| Azure Linux | azl3 | x86_64 |
| Edge Microvisor Toolkit | emt3 | x86_64 |
| Red Hat Compatible Distro | el10 | x86_64 |
| Wind River eLxr | elxr12 | x86_64 |
| Wind River eLxr | elxr13 | x86_64 |
| Debian | debian13 | x86_64 |
| Ubuntu | ubuntu24 | x86_64 |
| Ubuntu | ubuntu26 | x86_64 |

## Quick Start

> **Only have Docker?** Run ICT in a container instead of building it:
>
> - **Web UI:** run `docker compose up --build` from a checkout and open
>   <http://127.0.0.1:8080>. See the
>   [Web UI Quick Start](./docs/user-guide/get-started/web-ui-quick-start.md).
> - **CLI:** build the container image, then build your template into a host
>   directory with `scripts/build-in-container.sh my-template.yml ./out`. See
>   the [CLI Quick Start (Docker)](./docs/user-guide/get-started/cli-docker-quick-start.md).
>
> The container runs privileged, which makes it root-equivalent on the host.

### 1. Build the Tool

Requires Go 1.26+.
Supported build hosts: Ubuntu 24.04 and Ubuntu 26.04

```bash
git clone https://github.com/open-edge-platform/image-composer-tool.git
cd image-composer-tool
go build -buildmode=pie -ldflags "-s -w" ./cmd/image-composer-tool
```

This produces `./image-composer-tool` in the repo root.

Alternatively, use [Earthly](https://earthly.dev/) for reproducible production
builds (output: `./build/image-composer-tool`):

```bash
earthly +build
```

See the [Installation Guide](./docs/user-guide/get-started/installation.md) for Debian
package installation, prerequisite setup, and other options.

### 2. Install Prerequisites

```bash
# Required for image composition
sudo apt install systemd-ukify mmdebstrap
```

> Specific versions and alternative installation methods are documented in the
> [Installation Guide](./docs/user-guide/get-started/installation.md#image-composition-prerequisites).

### 3. Compose an Image

> **ISO images require the `live-installer` binary.** Build it before starting
> an ISO build:
>
> ```bash
> go build -buildmode=pie -o ./build/live-installer ./cmd/live-installer
> ```
>
> If you use `earthly +build`, both binaries are built automatically.

```bash
# If built with go build:
sudo -E ./image-composer-tool build image-templates/azl3/azl3-x86_64-edge-raw.yml

# If built with earthly:
sudo -E ./build/image-composer-tool build image-templates/azl3/azl3-x86_64-edge-raw.yml
```

That's it. The output image will be under
`./workspace/<os>-<dist>-<arch>/imagebuild/<config-name>/`
(or `/tmp/image-composer-tool/...` if installed via the Debian package).

### 4. Validate a Template (Optional)

Check a template for errors before starting a build:

```bash
./image-composer-tool validate image-templates/azl3/azl3-x86_64-edge-raw.yml
```

### 5. Check the OEP Installer on the Device (OEP Installer Templates)

An image built from a template with `systemConfig.oepInstaller`, such as the Fed
Aero blueprint templates, runs the OEP Installer (`openedge-cli`) on first boot.
On the deployed system:

```bash
# Completed? (a failure also shows a notice at the next login; on an
# `imageType: img` image these files do not survive a reboot, use the journal)
ls /var/lib/image-composer-tool/provisioned/oep-installer        # exists when it completed
ls /var/lib/image-composer-tool/provisioning-failed/oep-installer # exists when it failed

# Logs
sudo journalctl -u 'ict-provision-*-oep-installer.service'
ls ~admin/.local/open-edge-platform/openedge-cli/*.logs

# Run it again after fixing a failure
sudo /usr/libexec/ict-provision-report retry oep-installer
```

See [Check the OEP Installer on a Deployed System](./docs/user-guide/get-started/oep-installer.md)
for the states, the logs, recovery, and how to verify the installation.

## Image Templates

Templates are YAML files that define what goes into your image — OS, packages,
kernel, partitioning, and more. Ready-to-use examples are in
[`image-templates/`](./image-templates/), grouped into one subdirectory per
distribution and catalogued in
[`image-templates/README.md`](./image-templates/README.md).

To build a variant of an image that already works, inherit it with `extends:`
rather than copying it — see
[`image-templates/COMPOSITION.md`](./image-templates/COMPOSITION.md).

A minimal template looks like this:

```yaml
image:
  name: my-edge-device
  version: "1.0.0"

target:
  os: azure-linux
  dist: azl3
  arch: x86_64
  imageType: raw

systemConfig:
  name: edge
  packages:
    - openssh-server
    - ca-certificates
  kernel:
      version: "6.12"
      cmdline: "quiet"
```

To learn about template structure, variable substitution, and best practices,
see [Creating and Reusing Image Templates](./docs/user-guide/architecture/image-composer-tool-templates.md).

## Documentation

| Guide | Description |
|-------|-------------|
| [Installation Guide](./docs/user-guide/get-started/installation.md) | Build options, Debian packaging, prerequisites |
| [Usage Guide](./docs/user-guide/get-started/usage-guide.md) | CLI commands, configuration, shell completion |
| [Check the OEP Installer](./docs/user-guide/get-started/oep-installer.md) | Check, troubleshoot, rerun, and verify the OEP Installer on a deployed system |
| [CLI Reference](./docs/user-guide/architecture/image-composer-tool-cli-specification.md) | Complete command-line specification |
| [Image Templates](./docs/user-guide/architecture/image-composer-tool-templates.md) | Template system and customization |
| [Build Process](./docs/user-guide/architecture/image-composer-tool-build-process.md) | How image composition works, troubleshooting |
| [Secure Boot](./docs/user-guide/configuration/configure-secure-boot.md) | Configuring secure boot for images |
| [Multiple Repos](./docs/user-guide/architecture/image-composer-tool-multi-repo-support.md) | Using multiple package repositories |

## Get Help

- Run `./image-composer-tool --help`
- [Browse the documentation](https://docs.openedgeplatform.intel.com/2026.3/platform-software/image-composer-tool/index.html)
- [Start a discussion](https://github.com/open-edge-platform/image-composer-tool/discussions)
- [Troubleshoot build issues](./docs/user-guide/architecture/image-composer-tool-build-process.md#troubleshooting-build-issues)

## Contribute

- [Open an issue](https://github.com/open-edge-platform/image-composer-tool/issues)
- [Report a security vulnerability](./SECURITY.md)
- [Submit a pull request](https://github.com/open-edge-platform/image-composer-tool/pulls)

## License

[MIT](./LICENSE)
