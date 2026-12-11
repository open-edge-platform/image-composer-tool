# Ubuntu 26.04 templates

`target.dist: ubuntu26` — 12 templates.

| Template | Arch | Type | Purpose | CI |
| --- | --- | --- | --- | --- |
| [`ubuntu26-x86_64-edgepack-raw.yml`](./ubuntu26-x86_64-edgepack-raw.yml) <br>*EdgePack* | x86_64 | raw | Intel EdgePack (PTL/WCL) platform enablement, desktop | — |
| [`ubuntu26-x86_64-edgepack-server-raw.yml`](./ubuntu26-x86_64-edgepack-server-raw.yml) <br>*EdgePack* | x86_64 | raw | minimal Intel EdgePack (PTL/WCL) server | — |
| [`ubuntu26-x86_64-minimal-raw.yml`](./ubuntu26-x86_64-minimal-raw.yml) | x86_64 | raw | minimal | — |
| [`ubuntu26-x86_64-nvl-bkc-overlay-raw.yml`](./ubuntu26-x86_64-nvl-bkc-overlay-raw.yml) <br>*overlay mode* | x86_64 | raw | starter for the Nova Lake (NVL) BKC overlay | — |
| [`ubuntu26-x86_64-edgepack-unattended-iso.yml`](./ubuntu26-x86_64-edgepack-unattended-iso.yml) <br>*EdgePack* | x86_64 | iso | unattended installer for an Intel EdgePack (PTL/WCL) desktop with users, SSH keys, cloud-init, provisioning | — |
| [`ubuntu26-x86_64-edgepack-server-unattended-iso.yml`](./ubuntu26-x86_64-edgepack-server-unattended-iso.yml) <br>*EdgePack* | x86_64 | iso | unattended installer for a minimal Intel EdgePack (PTL/WCL) server | — |
| [`ubuntu26-x86_64-fedaero-handheld-blueprint-docker-unattended-iso.yml`](./ubuntu26-x86_64-fedaero-handheld-blueprint-docker-unattended-iso.yml) <br>*Fed Aero OEP Installer blueprint* | x86_64 | iso | Handheld blueprint with Docker | — |
| [`ubuntu26-x86_64-fedaero-handheld-blueprint-k3s-unattended-iso.yml`](./ubuntu26-x86_64-fedaero-handheld-blueprint-k3s-unattended-iso.yml) <br>*Fed Aero OEP Installer blueprint* | x86_64 | iso | Handheld blueprint with K3s | — |
| [`ubuntu26-x86_64-fedaero-uncrewed-aerial-vehicle-blueprint-docker-unattended-iso.yml`](./ubuntu26-x86_64-fedaero-uncrewed-aerial-vehicle-blueprint-docker-unattended-iso.yml) <br>*Fed Aero OEP Installer blueprint* | x86_64 | iso | Uncrewed Aerial Vehicle blueprint with Docker | — |
| [`ubuntu26-x86_64-fedaero-uncrewed-aerial-vehicle-blueprint-k3s-unattended-iso.yml`](./ubuntu26-x86_64-fedaero-uncrewed-aerial-vehicle-blueprint-k3s-unattended-iso.yml) <br>*Fed Aero OEP Installer blueprint* | x86_64 | iso | Uncrewed Aerial Vehicle blueprint with K3s | — |
| [`ubuntu26-x86_64-fedaero-mission-sensing-service-blueprint-docker-unattended-iso.yml`](./ubuntu26-x86_64-fedaero-mission-sensing-service-blueprint-docker-unattended-iso.yml) <br>*Fed Aero OEP Installer blueprint* | x86_64 | iso | Mission Sensing Service blueprint with Docker | — |
| [`ubuntu26-x86_64-fedaero-mission-sensing-service-blueprint-k3s-unattended-iso.yml`](./ubuntu26-x86_64-fedaero-mission-sensing-service-blueprint-k3s-unattended-iso.yml) <br>*Fed Aero OEP Installer blueprint* | x86_64 | iso | Mission Sensing Service blueprint with K3s | — |

## EdgePack templates

The four `ubuntu26-x86_64-edgepack*` templates are the Ubuntu 26.04 counterparts
of the Ubuntu 24.04 EdgePack templates, for Intel Panther Lake (PTL) and
Wildcat Lake (WCL): a desktop and a headless server, each as a raw image and as
an unattended ISO. They add the public, signed EdgePack repository
(`https://apt.repos.intel.com/edgepack`, `stable` component, pinned at priority
1001) and a snapshot of the Intel graphics PPA, install the EdgePack Standard
base, Media, Manageability, TSN, and IPU metapackages, and build the EdgePack
DKMS modules for the pinned `7.0.0-42-generic` kernel. The unattended ISO
templates build their installer from
`../initrd/ubuntu26-x86_64-unattended-kernel-42.yml`, with the same kernel, and
use NetworkManager as the netplan renderer. The desktop templates install Firefox as a
`.deb` from Mozilla's repository (`https://packages.mozilla.org/apt`); the
Mozilla Team PPA cannot be used on 26.04, whose apt rejects its rsa1024 key.

The unattended ISO templates need a login for their sudo `admin` user, whose
`additionalfiles/base-platform/admin.pub` ships as a placeholder with no key:
pass `--ssh-authorized-key admin=FILE`, put a real key in `admin.pub`, or add a
password hash. See [`../ubuntu24/README.md`](../ubuntu24/README.md#edgepack-templates)
for the shared details. The Web UI, which lives in its own repository, offers
the unattended ISO templates under **Platform Enablement Upstream BKC**.

## Fed Aero OEP Installer blueprints

The six `ubuntu26-x86_64-fedaero-*-blueprint-*-unattended-iso.yml` templates
are the Ubuntu 26.04 counterparts of the Ubuntu 24.04 Fed Aero OEP Installer
blueprint templates (Handheld, Uncrewed Aerial Vehicle, and Mission Sensing
Service, each with Docker or with K3s). See
[`../ubuntu24/README.md`](../ubuntu24/README.md#fed-aero-oep-installer-blueprints).
The Web UI, which lives in its own repository, offers them under **Fed Aero**, for PTL and WCL.

## Nova Lake BKC starter

`ubuntu26-x86_64-nvl-bkc-overlay-raw.yml` is an overlay-mode template: it layers
packages onto an installed Ubuntu 26.04 RAW image instead of building one from
scratch. It is only a placeholder: it adds a single package (`vim`) and uses
no internal repositories, so a template list that offers the
**Platform Enablement - BKC** / **BKC** entry for NVL (Nova Lake) has a
template to build. The Web UI's shipped template list does not offer it. The real NVL
BKC template is kept in the internal template repository, because it needs
internal package repositories, and replaces this file under the same name
where it is deployed.

Before building, point `baseline.source.path` (a placeholder,
`/path/to/ubuntu-26.04-base.raw`) at an installed Ubuntu 26.04 RAW image on your
build host.

## CI coverage

0 of 12 templates here are built on every pull request (via `scripts/build_*.sh`). The others are schema-validated only, so build them locally before opening a PR.

The `build-edgepack.yml` workflow also builds `ubuntu26-x86_64-edgepack-raw.yml`
and `ubuntu26-x86_64-edgepack-server-raw.yml` when a pull request changes an
EdgePack template or the Ubuntu build code.

## Internal templates

Platform-enablement templates requiring private repositories are maintained in
the internal template repository and are not included in this public catalog.

---

See [../README.md](../README.md) for the full catalog, [../COMPOSITION.md](../COMPOSITION.md) for `extends:` and overlay mode, and [../CONVENTIONS.md](../CONVENTIONS.md) for naming rules.
