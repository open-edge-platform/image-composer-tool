# Image Composer Tool

<!--hide_directive
<div class="component_card_widget">
  <a class="icon_github" href="https://github.com/open-edge-platform/image-composer-tool/tree/release/ict-2026.3/">
     GitHub
  </a>
  <a class="icon_document" href="https://github.com/open-edge-platform/image-composer-tool/blob/release/ict-2026.3/README.md">
     Readme
  </a>
</div>
hide_directive-->

Image Composer Tool (ICT) is a command-line tool for building custom, bootable Linux
images from pre-built packages. Define your requirements in a YAML template,
run one command to get a RAW image ready for deployment (ISO installers require an extra step; see the Installation Guide).

**Supported distributions:** Azure Linux (azl3),
[Edge Microvisor Toolkit](https://docs.openedgeplatform.intel.com/2026.3/edge-microvisor-toolkit/index.html)
(emt3), Wind River eLxr (elxr12, elxr13), Ubuntu (ubuntu24, ubuntu26), Debian
(debian13), and Red Hat-compatible distributions (el10).

## Quick Start

See the [Quick Start guide](./get-started/quick-start.md) to build your first image in three steps.
To use the web UI in a Docker container instead, with nothing but Docker
installed, see the [Web UI Quick Start](./get-started/web-ui-quick-start.md).
To build from the command line in a Docker container, see the
[CLI Quick Start (Docker)](./get-started/cli-docker-quick-start.md).

## Guides

| Guide                                                                    | Description                                                 |
| ------------------------------------------------------------------------ | ----------------------------------------------------------- |
| [Quick Start](./get-started/quick-start.md)                                 | Build your first image in three steps                       |
| [Web UI Quick Start](./get-started/web-ui-quick-start.md)                   | Run the web UI with Docker Compose and compose an image     |
| [CLI Quick Start (Docker)](./get-started/cli-docker-quick-start.md)         | Build a template from the command line in a Docker container |
| [Installation Guide](./get-started/installation.md)                         | Build methods, Debian package, prerequisites                |
| [Usage Guide](./get-started/usage-guide.md)                                 | CLI commands, building in Docker, web UI, configuration, shell completion |
| [AI Template Generation](./get-started/ai-template-generation.md)           | Generate templates from natural language (RAG)              |
| [CLI Reference](./architecture/image-composer-tool-cli-specification.md) | Complete command-line specification                         |
| [Image Templates](./architecture/image-composer-tool-templates.md)       | Template structure, variables, best practices               |
| [Build Process](./architecture/image-composer-tool-build-process.md)     | Pipeline stages, caching, troubleshooting                   |
| [Caching](./architecture/image-composer-tool-caching.md)                 | Package and image caches and how to manage them             |
| [Multiple Package Repo Support](./architecture/image-composer-tool-multi-repo-support.md) | Repository priority, conflicts and `allowPackages`  |
| [Architecture](./architecture/architecture.md)                                        | System design and component overview                        |
| [Security Objectives](./architecture/image-composition-tool-security-objectives.md) | Security goals and how ICT meets them               |
| [Image Manifest Specification](./architecture/image-manifest-specification.md) | A/B update manifest format                               |
| [Coding Style Guide](./architecture/image-composer-tool-coding-style.md) | Go conventions for contributors                             |
| [Release Notes](./release-notes.md)                                      | Changes in each release                                     |

## Tutorials

| Tutorial                                                                     | Description                              |
| ---------------------------------------------------------------------------- | ---------------------------------------- |
| [Prerequisites](./get-started/prerequisites.md)                                  | Manual ukify and mmdebstrap installation |
| [Secure Boot](./configuration/configure-secure-boot.md)                           | Configuring secure boot for images       |
| [Full-Disk Encryption](./configuration/configure-fde.md)                          | Encrypting image partitions with LUKS    |
| [Configure Users](./configuration/configure-image-user.md)                        | Adding users to images                   |
| [Custom Build Actions](./configuration/configure-additional-actions-for-build.md) | Commands during image compose (chroot)   |
| [Custom Initrd Script](./configuration/configure-custom-initrd-script.md)       | Debian 13 GRUB initrd script (initramfs-tools or dracut) and a first-boot script |
| [Bare-Metal Networking + SSH](./configuration/configure-baremetal-network-ssh.md) | DHCP + SSH for a Debian 13 overlay on bare metal |
| [Multiple Repos](./configuration/configure-multiple-package-repositories.md)      | Using multiple package repositories      |
| [Unattended ISO Installer](./get-started/unattended-iso-provisioning.md)         | Hands-free install with users, SSH keys, proxy, cloud-init, and boot-time provisioning |
| [Install an ICT-Built ISO on a Device](./get-started/install-iso-on-device.md)    | Write an ISO to a USB drive, firmware settings (UEFI, Secure Boot), first-boot network, network boot |
| [Check the OEP Installer](./get-started/oep-installer.md)                         | Check, troubleshoot, rerun, and verify the OEP Installer's first-boot run on a deployed system |

## Get Help

- Run `image-composer-tool --help` (using the binary path from your install method)
- [Start a discussion](https://github.com/open-edge-platform/image-composer-tool/discussions)
- [Troubleshoot build issues](./architecture/image-composer-tool-build-process.md#troubleshooting-build-issues)

## Contribute

- [Open an issue](https://github.com/open-edge-platform/image-composer-tool/issues)
- [Report a security vulnerability](https://github.com/open-edge-platform/image-composer-tool/blob/release/ict-2026.3/SECURITY.md)
- [Submit a pull request](https://github.com/open-edge-platform/image-composer-tool/pulls)

## License

[MIT](https://github.com/open-edge-platform/image-composer-tool/blob/release/ict-2026.3/LICENSE)

<!--hide_directive
:::{toctree}
:hidden:
:caption: Get Started

Quick Start <./get-started/quick-start.md>
Web UI Quick Start (Docker Compose) <./get-started/web-ui-quick-start.md>
CLI Quick Start (Docker) <./get-started/cli-docker-quick-start.md>
Prerequisites <./get-started/prerequisites.md>
Installation <./get-started/installation.md>
Usage Guide <./get-started/usage-guide.md>
AI Template Generation (RAG) <./get-started/ai-template-generation.md>
Unattended ISO Installer <./get-started/unattended-iso-provisioning.md>
Install an ICT-Built ISO on a Device <./get-started/install-iso-on-device.md>
Check the OEP Installer <./get-started/oep-installer.md>

:::

:::{toctree}
:hidden:
:caption: Configuration

Secure Boot Configuration <./configuration/configure-secure-boot.md>
Configure Full-Disk Encryption <./configuration/configure-fde.md>
Configure Users <./configuration/configure-image-user.md>
Customize Image Build <./configuration/configure-additional-actions-for-build.md>
Configure Custom Initrd Script <./configuration/configure-custom-initrd-script.md>
Enable Bare-Metal Networking and SSH <./configuration/configure-baremetal-network-ssh.md>
Configure Multiple Package Repositories <./configuration/configure-multiple-package-repositories.md>

:::

:::{toctree}
:hidden:
:caption: Architecture

Architecture Overview <./architecture/architecture.md>
CLI Specification <./architecture/image-composer-tool-cli-specification.md>
Security Objectives <./architecture/image-composition-tool-security-objectives.md>
Build Process <./architecture/image-composer-tool-build-process.md>
Image Manifest Specification <./architecture/image-manifest-specification.md>
Coding Style Guide <./architecture/image-composer-tool-coding-style.md>
Caching <./architecture/image-composer-tool-caching.md>
Multiple Package Repo Support <./architecture/image-composer-tool-multi-repo-support.md>
Image Template Reference <./architecture/image-composer-tool-templates.md>

:::

:::{toctree}
:hidden:
:caption: --------------------

Release Notes <./release-notes.md>

:::
hide_directive-->
