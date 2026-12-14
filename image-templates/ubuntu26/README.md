# Ubuntu 26.04 templates

`target.dist: ubuntu26` — 11 templates.

| Template | Arch | Type | Purpose | CI |
| --- | --- | --- | --- | --- |
| [`ubuntu26-x86_64-edgepack-raw.yml`](./ubuntu26-x86_64-edgepack-raw.yml) <br>*EdgePack* | x86_64 | raw | Intel EdgePack (PTL/WCL) platform enablement, desktop | — |
| [`ubuntu26-x86_64-edgepack-server-raw.yml`](./ubuntu26-x86_64-edgepack-server-raw.yml) <br>*EdgePack* | x86_64 | raw | minimal Intel EdgePack (PTL/WCL) server | — |
| [`ubuntu26-x86_64-minimal-raw.yml`](./ubuntu26-x86_64-minimal-raw.yml) | x86_64 | raw | minimal | — |
| [`ubuntu26-x86_64-nvl-bkc-overlay-raw.yml`](./ubuntu26-x86_64-nvl-bkc-overlay-raw.yml) <br>*overlay mode* | x86_64 | raw | starter for the Nova Lake (NVL) BKC overlay | — |
| [`ubuntu26-x86_64-edgepack-unattended-iso.yml`](./ubuntu26-x86_64-edgepack-unattended-iso.yml) <br>*EdgePack* | x86_64 | iso | unattended installer for an Intel EdgePack (PTL/WCL) desktop with users, SSH keys, cloud-init, provisioning | — |
| [`ubuntu26-x86_64-edgepack-server-unattended-iso.yml`](./ubuntu26-x86_64-edgepack-server-unattended-iso.yml) <br>*EdgePack* | x86_64 | iso | unattended installer for a minimal Intel EdgePack (PTL/WCL) server | — |
| [`ubuntu26-x86_64-fedaero-handheld-blueprint-docker-unattended-iso.yml`](./ubuntu26-x86_64-fedaero-handheld-blueprint-docker-unattended-iso.yml) <br>*Fed Aero blueprint* | x86_64 | iso | Fed Aero handheld, OEP Installer with Docker, unattended installer | — |
| [`ubuntu26-x86_64-fedaero-handheld-blueprint-k3s-unattended-iso.yml`](./ubuntu26-x86_64-fedaero-handheld-blueprint-k3s-unattended-iso.yml) <br>*Fed Aero blueprint* | x86_64 | iso | Fed Aero handheld, OEP Installer with K3s, unattended installer | — |
| [`ubuntu26-x86_64-fedaero-mission-sensing-service-blueprint-docker-unattended-iso.yml`](./ubuntu26-x86_64-fedaero-mission-sensing-service-blueprint-docker-unattended-iso.yml) <br>*Fed Aero blueprint* | x86_64 | iso | Fed Aero mission sensing service, OEP Installer with Docker, unattended installer | — |
| [`ubuntu26-x86_64-fedaero-mission-sensing-service-blueprint-k3s-unattended-iso.yml`](./ubuntu26-x86_64-fedaero-mission-sensing-service-blueprint-k3s-unattended-iso.yml) <br>*Fed Aero blueprint* | x86_64 | iso | Fed Aero mission sensing service, OEP Installer with K3s, unattended installer | — |
| [`ubuntu26-x86_64-fedaero-uncrewed-aerial-vehicle-blueprint-docker-unattended-iso.yml`](./ubuntu26-x86_64-fedaero-uncrewed-aerial-vehicle-blueprint-docker-unattended-iso.yml) <br>*Fed Aero blueprint* | x86_64 | iso | Fed Aero uncrewed aerial vehicle, OEP Installer with Docker, unattended installer | — |
| [`ubuntu26-x86_64-fedaero-uncrewed-aerial-vehicle-blueprint-k3s-unattended-iso.yml`](./ubuntu26-x86_64-fedaero-uncrewed-aerial-vehicle-blueprint-k3s-unattended-iso.yml) <br>*Fed Aero blueprint* | x86_64 | iso | Fed Aero uncrewed aerial vehicle, OEP Installer with K3s, unattended installer | — |

## Nova Lake BKC starter

`ubuntu26-x86_64-nvl-bkc-overlay-raw.yml` is an overlay-mode template: it layers
packages onto an installed Ubuntu 26.04 RAW image instead of building one from
scratch. It is only a placeholder: it adds a single package (`vim`) and uses
no internal repositories, so the web UI's **Platform Enablement** /
**Upstream BKC** entry for NVL (Nova Lake) has a template to build. The real NVL
BKC template is kept in the internal template repository, because it needs
internal package repositories, and replaces this file under the same name
where it is deployed.

Before building, point `baseline.source.path` (a placeholder,
`/path/to/ubuntu-26.04-base.raw`) at an installed Ubuntu 26.04 RAW image on your
build host.

## CI coverage

0 of 6 templates here are built on every pull request (via `scripts/build_*.sh`). The others are schema-validated only, so build them locally before opening a PR.

The `build-edgepack.yml` workflow also builds `ubuntu26-x86_64-edgepack-raw.yml`
and `ubuntu26-x86_64-edgepack-server-raw.yml` when a pull request changes an
EdgePack template or the Ubuntu build code.

## Internal templates

Platform-enablement templates requiring private repositories are maintained in
the internal template repository and are not included in this public catalog.

---

See [../README.md](../README.md) for the full catalog, [../COMPOSITION.md](../COMPOSITION.md) for `extends:` and overlay mode, and [../CONVENTIONS.md](../CONVENTIONS.md) for naming rules.
