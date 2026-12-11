# Ubuntu 26.04 templates

`target.dist: ubuntu26` — 11 templates.

| Template | Arch | Type | Purpose | CI |
| --- | --- | --- | --- | --- |
| [`ubuntu26-x86_64-edgepack-raw.yml`](./ubuntu26-x86_64-edgepack-raw.yml) | x86_64 | raw | Intel EdgePack (PTL/WCL) platform enablement | — |
| [`ubuntu26-x86_64-edgepack-server-raw.yml`](./ubuntu26-x86_64-edgepack-server-raw.yml) | x86_64 | raw | minimal Intel EdgePack (PTL/WCL) server | — |
| [`ubuntu26-x86_64-minimal-raw.yml`](./ubuntu26-x86_64-minimal-raw.yml) | x86_64 | raw | minimal | — |
| [`ubuntu26-x86_64-edgepack-unattended-iso.yml`](./ubuntu26-x86_64-edgepack-unattended-iso.yml) | x86_64 | iso | unattended installer for Intel EdgePack (PTL/WCL) with users, SSH keys, cloud-init, provisioning | — |
| [`ubuntu26-x86_64-edgepack-server-unattended-iso.yml`](./ubuntu26-x86_64-edgepack-server-unattended-iso.yml) | x86_64 | iso | unattended installer for a minimal Intel EdgePack (PTL/WCL) server | — |
| [`ubuntu26-x86_64-fedaero-handheld-blueprint-docker-unattended-iso.yml`](./ubuntu26-x86_64-fedaero-handheld-blueprint-docker-unattended-iso.yml) <br>*Fed Aero blueprint* | x86_64 | iso | Fed Aero handheld, OEP Installer with Docker, unattended installer | — |
| [`ubuntu26-x86_64-fedaero-handheld-blueprint-k3s-unattended-iso.yml`](./ubuntu26-x86_64-fedaero-handheld-blueprint-k3s-unattended-iso.yml) <br>*Fed Aero blueprint* | x86_64 | iso | Fed Aero handheld, OEP Installer with K3s, unattended installer | — |
| [`ubuntu26-x86_64-fedaero-mission-sensing-service-blueprint-docker-unattended-iso.yml`](./ubuntu26-x86_64-fedaero-mission-sensing-service-blueprint-docker-unattended-iso.yml) <br>*Fed Aero blueprint* | x86_64 | iso | Fed Aero mission sensing service, OEP Installer with Docker, unattended installer | — |
| [`ubuntu26-x86_64-fedaero-mission-sensing-service-blueprint-k3s-unattended-iso.yml`](./ubuntu26-x86_64-fedaero-mission-sensing-service-blueprint-k3s-unattended-iso.yml) <br>*Fed Aero blueprint* | x86_64 | iso | Fed Aero mission sensing service, OEP Installer with K3s, unattended installer | — |
| [`ubuntu26-x86_64-fedaero-uncrewed-aerial-vehicle-blueprint-docker-unattended-iso.yml`](./ubuntu26-x86_64-fedaero-uncrewed-aerial-vehicle-blueprint-docker-unattended-iso.yml) <br>*Fed Aero blueprint* | x86_64 | iso | Fed Aero uncrewed aerial vehicle, OEP Installer with Docker, unattended installer | — |
| [`ubuntu26-x86_64-fedaero-uncrewed-aerial-vehicle-blueprint-k3s-unattended-iso.yml`](./ubuntu26-x86_64-fedaero-uncrewed-aerial-vehicle-blueprint-k3s-unattended-iso.yml) <br>*Fed Aero blueprint* | x86_64 | iso | Fed Aero uncrewed aerial vehicle, OEP Installer with K3s, unattended installer | — |

## CI coverage

0 of 5 templates here are built on every pull request (via `scripts/build_*.sh`). The others are schema-validated only, so build them locally before opening a PR.

## Internal templates

Platform-enablement templates requiring private repositories are maintained in
the internal template repository and are not included in this public catalog.

---

See [../README.md](../README.md) for the full catalog, [../COMPOSITION.md](../COMPOSITION.md) for `extends:` and overlay mode, and [../CONVENTIONS.md](../CONVENTIONS.md) for naming rules.
