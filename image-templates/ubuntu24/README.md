# Ubuntu 24.04 templates

`target.dist: ubuntu24` — 40 templates.

| Template | Arch | Type | Purpose | CI |
|---|---|---|---|---|
| [`ubuntu24-x86_64-minimal-initrd.yml`](./ubuntu24-x86_64-minimal-initrd.yml) | x86_64 | img | minimal | — |
| [`ubuntu24-x86_64-minimal-iso.yml`](./ubuntu24-x86_64-minimal-iso.yml) | x86_64 | iso | minimal | yes |
| [`ubuntu24-x86_64-minimal-unattended-iso.yml`](./ubuntu24-x86_64-minimal-unattended-iso.yml) | x86_64 | iso | unattended installer | yes |
| [`ubuntu24-x86_64-edgepack-unattended-iso.yml`](./ubuntu24-x86_64-edgepack-unattended-iso.yml) <br>*EdgePack* | x86_64 | iso | unattended installer for an Intel EdgePack (PTL/WCL) desktop with users, SSH keys, cloud-init, provisioning | — |
| [`ubuntu24-x86_64-edgepack-server-unattended-iso.yml`](./ubuntu24-x86_64-edgepack-server-unattended-iso.yml) <br>*EdgePack* | x86_64 | iso | unattended installer for a minimal Intel EdgePack (PTL/WCL) server | — |
| [`ubuntu24-x86_64-edgepack-standard-only-unattended-iso.yml`](./ubuntu24-x86_64-edgepack-standard-only-unattended-iso.yml) <br>*EdgePack* | x86_64 | iso | demo: Intel EdgePack (PTL/WCL) Standard base runtime only, no domain add-ons | — |
| [`ubuntu24-x86_64-fedaero-handheld-blueprint-docker-unattended-iso.yml`](./ubuntu24-x86_64-fedaero-handheld-blueprint-docker-unattended-iso.yml) <br>*Fed Aero blueprint* | x86_64 | iso | Fed Aero handheld, OEP Installer with Docker, unattended installer | — |
| [`ubuntu24-x86_64-fedaero-handheld-blueprint-k3s-unattended-iso.yml`](./ubuntu24-x86_64-fedaero-handheld-blueprint-k3s-unattended-iso.yml) <br>*Fed Aero blueprint* | x86_64 | iso | Fed Aero handheld, OEP Installer with K3s, unattended installer | — |
| [`ubuntu24-x86_64-fedaero-mission-sensing-service-blueprint-docker-unattended-iso.yml`](./ubuntu24-x86_64-fedaero-mission-sensing-service-blueprint-docker-unattended-iso.yml) <br>*Fed Aero blueprint* | x86_64 | iso | Fed Aero mission sensing service, OEP Installer with Docker, unattended installer | — |
| [`ubuntu24-x86_64-fedaero-mission-sensing-service-blueprint-k3s-unattended-iso.yml`](./ubuntu24-x86_64-fedaero-mission-sensing-service-blueprint-k3s-unattended-iso.yml) <br>*Fed Aero blueprint* | x86_64 | iso | Fed Aero mission sensing service, OEP Installer with K3s, unattended installer | — |
| [`ubuntu24-x86_64-fedaero-uncrewed-aerial-vehicle-blueprint-docker-unattended-iso.yml`](./ubuntu24-x86_64-fedaero-uncrewed-aerial-vehicle-blueprint-docker-unattended-iso.yml) <br>*Fed Aero blueprint* | x86_64 | iso | Fed Aero uncrewed aerial vehicle, OEP Installer with Docker, unattended installer | — |
| [`ubuntu24-x86_64-fedaero-uncrewed-aerial-vehicle-blueprint-k3s-unattended-iso.yml`](./ubuntu24-x86_64-fedaero-uncrewed-aerial-vehicle-blueprint-k3s-unattended-iso.yml) <br>*Fed Aero blueprint* | x86_64 | iso | Fed Aero uncrewed aerial vehicle, OEP Installer with K3s, unattended installer | — |
| [`ubuntu24-aarch64-edge-raw.yml`](./ubuntu24-aarch64-edge-raw.yml) | aarch64 | raw | edge | — |
| [`ubuntu24-aarch64-minimal-raw.yml`](./ubuntu24-aarch64-minimal-raw.yml) | aarch64 | raw | minimal | yes |
| [`ubuntu24-aarch64-minimal-uki.yml`](./ubuntu24-aarch64-minimal-uki.yml) | aarch64 | raw | unified kernel image | — |
| [`ubuntu24-aarch64-server-cloud.yml`](./ubuntu24-aarch64-server-cloud.yml) | aarch64 | raw | cloud server | — |
| [`generic-handheld-os-template.yml`](./generic-handheld-os-template.yml) <br>*Fed Aero blueprint* | x86_64 | raw | handheld / desktop | — |
| [`generic-companion-os-server-template.yml`](./generic-companion-os-server-template.yml) <br>*Fed Aero blueprint* | x86_64 | raw | companion OS server | — |
| [`robotics-demo-ubuntu24-x86_64.yml`](./robotics-demo-ubuntu24-x86_64.yml) | x86_64 | raw | robotics / ROS 2 | — |
| [`ubuntu-minimal-cloud-amd64.yml`](./ubuntu-minimal-cloud-amd64.yml) | x86_64 | raw | cloud | — |
| [`ubuntu24-server-cloud-amd64.yml`](./ubuntu24-server-cloud-amd64.yml) | x86_64 | raw | cloud server | — |
| [`ubuntu24-x86_64-dkms-demo.yml`](./ubuntu24-x86_64-dkms-demo.yml) | x86_64 | raw | DKMS driver demo | — |
| [`ubuntu24-x86_64-dlstreamer.yml`](./ubuntu24-x86_64-dlstreamer.yml) | x86_64 | raw | AI media / DL Streamer | yes |
| [`ubuntu24-x86_64-edge-raw.yml`](./ubuntu24-x86_64-edge-raw.yml) | x86_64 | raw | edge | yes |
| [`ubuntu24-x86_64-edgepack-raw.yml`](./ubuntu24-x86_64-edgepack-raw.yml) <br>*EdgePack* | x86_64 | raw | Intel EdgePack (PTL/WCL) platform enablement, desktop | — |
| [`ubuntu24-x86_64-edgepack-server-raw.yml`](./ubuntu24-x86_64-edgepack-server-raw.yml) <br>*EdgePack* | x86_64 | raw | minimal Intel EdgePack (PTL/WCL) server | — |
| [`ubuntu24-x86_64-extends-example-raw.yml`](./ubuntu24-x86_64-extends-example-raw.yml) <br>*extends `ubuntu24-x86_64-minimal-raw.yml`* | x86_64 | raw | extends demo | — |
| [`ubuntu24-x86_64-fde-raw.yml`](./ubuntu24-x86_64-fde-raw.yml) | x86_64 | raw | full-disk encryption | — |
| [`ubuntu24-x86_64-generic-handheld-os-desktop-raw.yml`](./ubuntu24-x86_64-generic-handheld-os-desktop-raw.yml) <br>*extends `ubuntu24-x86_64-minimal-ptl-pv-desktop-base-raw.yml`* | x86_64 | raw | handheld desktop | — |
| [`ubuntu24-x86_64-minimal-desktop-raw.yml`](./ubuntu24-x86_64-minimal-desktop-raw.yml) | x86_64 | raw | desktop | — |
| [`ubuntu24-x86_64-minimal-ptl-pv-desktop-base-raw.yml`](./ubuntu24-x86_64-minimal-ptl-pv-desktop-base-raw.yml) | x86_64 | raw | PTL PV desktop base / extends parent | — |
| [`ubuntu24-x86_64-minimal-raw-expand-partition.yml`](./ubuntu24-x86_64-minimal-raw-expand-partition.yml) | x86_64 | raw | partition expansion | — |
| [`ubuntu24-x86_64-minimal-raw.yml`](./ubuntu24-x86_64-minimal-raw.yml) | x86_64 | raw | minimal | yes |
| [`ubuntu24-x86_64-mozilla-apt-raw.yml`](./ubuntu24-x86_64-mozilla-apt-raw.yml) | x86_64 | raw | Mozilla APT regression | — |
| [`ubuntu24-x86_64-overlay-raw.yml`](./ubuntu24-x86_64-overlay-raw.yml) <br>*overlay mode* | x86_64 | raw | overlay-mode demo | — |
| [`ubuntu24-x86_64-overlay-replace-kernel-raw.yml`](./ubuntu24-x86_64-overlay-replace-kernel-raw.yml) <br>*overlay mode* | x86_64 | raw | overlay kernel replacement (full swap) | — |
| [`ubuntu24-x86_64-robotics-hw-overlay-qcow2.yml`](./ubuntu24-x86_64-robotics-hw-overlay-qcow2.yml) <br>*overlay mode* | x86_64 | raw | robotics HW enablement (overlay base) | — |
| [`ubuntu24-x86_64-robotics-jazzy-overlay-extends.yml`](./ubuntu24-x86_64-robotics-jazzy-overlay-extends.yml) <br>*extends `ubuntu24-x86_64-robotics-hw-overlay-qcow2.yml`* | x86_64 | raw | robotics / ROS 2 (overlay+extends) | — |
| [`ubuntu24-x86_64-ros2.yml`](./ubuntu24-x86_64-ros2.yml) | x86_64 | raw | robotics / ROS 2 | — |
| [`ubuntu24-x86_64-agentic-wsl2.yml`](./ubuntu24-x86_64-agentic-wsl2.yml) | x86_64 | wsl2 | WSL2 agentic | — |

## Inheritance

- `ubuntu24-x86_64-extends-example-raw.yml` extends `ubuntu24-x86_64-minimal-raw.yml`
- `ubuntu24-x86_64-generic-handheld-os-desktop-raw.yml` extends `ubuntu24-x86_64-minimal-ptl-pv-desktop-base-raw.yml`

**Robotics on top of a vendor cloud image** — overlay + extends composed together:

```
Canonical noble cloud image (qcow2, never modified)
  -> ubuntu24-x86_64-robotics-hw-overlay-qcow2.yml       Intel oneAPI / Level Zero / NPU / RealSense
       -> ubuntu24-x86_64-robotics-jazzy-overlay-extends.yml  + ROS 2 Jazzy, OpenVINO, Gazebo, SLAM
```

`ubuntu24-x86_64-robotics-jazzy-raw.yml` is the standalone robotics equivalent, built
entirely from scratch. `ubuntu24-x86_64-overlay-raw.yml` demonstrates overlay mode on
its own.

Run `image-composer-tool resolve <template> --full` to see the merged result.

## Fed Aero blueprints

`generic-handheld-os-template.yml` and `generic-companion-os-server-template.yml`
are vendored from [`edge-node-infrastructure-blueprint`](https://github.com/open-edge-platform/edge-node-infrastructure-blueprint/tree/release-2026.2.0/infrastructure/host-os/ict)
at tag `release-2026.2.0`. They differ from upstream in two places:

- The `users:` block. Upstream ships `<USERNAME>`/`<PASSWORD>` placeholders,
  which are filled here with `user` and an empty password so the templates
  pass schema validation. A user needs a credential to build, so pass
  `--ssh-authorized-key user=FILE` or set a password before building.
- The Firefox repository. Upstream takes Firefox from the Mozilla Team PPA,
  whose `InRelease` is signed with an rsa1024 key; here it comes from Mozilla's
  own repository (`https://packages.mozilla.org/apt`), limited to the `firefox`
  package with `allowPackages`.

Both target Panther Lake and pull the 6.18 Intel kernel from a pinned snapshot of
the Intel edge overlay. The Web UI, which lives in its own repository, offers
them under **Fed Aero**.

## CI coverage

6 of 34 templates here are built on every pull request (via `scripts/build_*.sh`). The others are schema-validated only, so build them locally before opening a PR.

The `build-edgepack.yml` workflow also builds `ubuntu24-x86_64-edgepack-raw.yml`
and `ubuntu24-x86_64-edgepack-server-raw.yml` when a pull request changes an
EdgePack template or the Ubuntu build code.

---

See [../README.md](../README.md) for the full catalog, [../COMPOSITION.md](../COMPOSITION.md) for `extends:` and overlay mode, and [../CONVENTIONS.md](../CONVENTIONS.md) for naming rules.
