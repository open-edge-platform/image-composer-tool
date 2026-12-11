# Unattended ISO Installer Tutorial

This guide builds an ISO that installs a fully configured Ubuntu system with no
operator input: the installer picks the target disk, partitions it, installs
the OS from packages carried on the ISO, configures users, SSH keys, proxy,
cloud-init, boot-time provisioning, and optionally OEP Installer profiles,
makes the installed disk the first boot device, and reboots.

The worked examples are the Intel EdgePack unattended ISO templates. Each one
installs the package set of the matching EdgePack raw template plus
`acpica-tools`, in a desktop and a headless server variant for Ubuntu 24.04 and
Ubuntu 26.04. Like the raw templates, they pin kernel 7.0.0-42, and their
installer environment is built from `image-templates/initrd/` templates with
the same kernel.

| Variant | Ubuntu 24.04 | Ubuntu 26.04 |
|---------|--------------|--------------|
| Desktop | [`ubuntu24-x86_64-edgepack-unattended-iso.yml`](https://github.com/open-edge-platform/image-composer-tool/blob/release/ict-2026.3/image-templates/ubuntu24/ubuntu24-x86_64-edgepack-unattended-iso.yml) | [`ubuntu26-x86_64-edgepack-unattended-iso.yml`](https://github.com/open-edge-platform/image-composer-tool/blob/release/ict-2026.3/image-templates/ubuntu26/ubuntu26-x86_64-edgepack-unattended-iso.yml) |
| Server | [`ubuntu24-x86_64-edgepack-server-unattended-iso.yml`](https://github.com/open-edge-platform/image-composer-tool/blob/release/ict-2026.3/image-templates/ubuntu24/ubuntu24-x86_64-edgepack-server-unattended-iso.yml) | [`ubuntu26-x86_64-edgepack-server-unattended-iso.yml`](https://github.com/open-edge-platform/image-composer-tool/blob/release/ict-2026.3/image-templates/ubuntu26/ubuntu26-x86_64-edgepack-server-unattended-iso.yml) |

Field details are in the [Image Template Reference](../architecture/image-composer-tool-templates.md).

## How the installer works

An `imageType: iso` build resolves and downloads every package at compose time
and stores them on the ISO as a local package repository, together with the
merged template. On the target, the ISO boots into an installer environment
whose `systemConfig.initramfs.template` is `default-initrd-unattended-x86_64.yml`;
it runs ICT's `live-installer`, which installs the same system a raw build
would produce. The install needs no network access to package repositories.

## 1. Describe the system

Everything below is set in the ISO template.

### Target disk

```yaml
disk:
  path: ""                 # empty: choose by policy
  selectionPolicy:
    strategy: largest      # first | largest | fastest
    excludeRemovable: true
    requireEmpty: false    # true: only disks without partitions
```

The shipped templates set `requireEmpty: false`, so the installer also considers
disks that already hold partitions or an operating system. It selects among them
by `strategy`, and **everything on the selected disk is erased without
confirmation**. To install only onto blank disks, set `requireEmpty: true`; if no
blank disk matches, the install fails instead of overwriting a used one.

Set `path` to install onto a specific disk instead. The installer refuses disks too small for the partition layout.

### Partitions that adapt to the disk size

A negative offset is measured back from the end of the selected disk, so root
fills whatever space is left while the data and swap partitions keep a fixed
size:

```yaml
  partitions:
    - id: rootfs
      type: linux-root-amd64
      start: 513MiB
      end: "-20GiB"
      fsType: ext4
      mountPoint: /
    - id: data
      type: linux
      start: "-20GiB"
      end: "-4GiB"
      fsType: ext4
      mountPoint: /data
      mountOptions: defaults,nofail
    - id: swap
      type: linux-swap
      start: "-4GiB"
      end: "0"
      fsType: linux-swap
```

Each mounted partition and each swap partition gets an `/etc/fstab` entry.
Because the partitions are created on the real target disk, no resize is needed
after installation.

### Users and SSH keys

```yaml
systemConfig:
  packages:
    - openssh-server
  users:
    - name: admin
      password: "$6$<salt>$<hash>"   # openssl passwd -6
      groups: [sudo]
      sudo: true
      shell: /bin/bash
      home: /home/admin
      sshAuthorizedKeysFiles:
        - additionalfiles/base-platform/admin.pub
```

Key files are read at build time; keys can also be listed inline under
`sshAuthorizedKeys`, or added per build with
`--ssh-authorized-key admin=$HOME/.ssh/id_ed25519.pub`.

### Proxy

```yaml
  proxy:
    httpProxy: http://proxy.example.com:3128
    httpsProxy: http://proxy.example.com:3128
    noProxy: localhost,127.0.0.1,.example.com
```

The proxy is written to `/etc/environment`, apt's configuration, and the
default environment of every systemd service.

### Cloud-init

```yaml
  cloudInit:
    enabled: true
    userDataFile: additionalfiles/base-platform/user-data
```

cloud-init is installed and reads the user-data from the NoCloud seed on first
boot. Meta-data with a unique instance ID is generated for each installed
system.

### Boot-time provisioning scripts

```yaml
  provisioning:
    scripts:
      - name: platform-bootstrap
        local: additionalfiles/base-platform/10-platform-bootstrap.sh
        final: /usr/local/sbin/platform-bootstrap.sh
        stage: first-boot     # or every-boot
        order: 10
        env:                  # optional: parameters for a script shared by several templates
          DEPLOYMENT_MODE: docker
        args: ["--verbose"]   # optional: command-line arguments
```

Each script runs from its own systemd unit
(`ict-provision-<NNN>-<name>.service`) after the network is online, in `order`.
A first-boot script that fails is retried on the next boot, and the scripts
after it wait. Until it succeeds, the console login prompt and the message of
the day show `Provisioning script "<name>" failed` with the `journalctl`
command that shows its log.

For a script that must not run again unattended after a failure, for example
one that leaves a half-finished installation, set `stopOnFailure: true`
(first-boot scripts only). An administrator then fixes the problem and runs
`sudo /usr/libexec/ict-provision-report retry <name>`. Add a `recoveryHint`
sentence that says how to finish the work by hand; the notice then also offers
`sudo /usr/libexec/ict-provision-report done <name>`, which records the script
as complete.

`args` and `env` are written into that unit file, which any local user can
read, so do not use them for secrets.

By default the login prompt appears while the scripts are still running. Set
`systemConfig.provisioning.beforeLogin: true` to hold the prompt (and SSH) until they have
finished (root is exempt, see the templates reference), and `rebootAfter: true` on the last script to reboot once it succeeds
without the prompt ever appearing. Add `timeoutSec` if a script may take longer than
the one-hour limit, which also applies when `timeoutSec` is `0`.

### Developer source archives and other artifacts

Copy any file with `additionalFiles`. Files larger than 4 GiB are supported on
the ISO.

```yaml
  additionalFiles:
    - local: additionalfiles/base-platform/platform-src.tar.gz
      final: /opt/platform/src/platform-src.tar.gz
```

### APT upgrade policy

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

Only the listed repositories (plus the Ubuntu archives) may upgrade installed
packages. The Ubuntu archives, including security updates, are only blocked
when `systemConfig.immutability.enabled` is `true`, in which case nothing
upgrades.

### OEP Installer profiles

```yaml
  oepInstaller:
    sbomUrl: https://raw.githubusercontent.com/<org>/oep-installer-cli/<commit>/rendered/<output>.yaml
    sbomSha256: <sha256 of the output file>
    user: admin
```

ICT installs the Debian packages and apt repositories that the published
`openedge-cli list --sbom` output lists, so they are on the ISO, and
`openedge-cli install` runs as `user` on first boot to install the rest, which
needs network access. If it fails, it is not run again at boot: the login
notice tells an administrator to run
`sudo /usr/libexec/ict-provision-report retry oep-installer` after fixing the
problem. The output pins a kernel, which the template must install. Fields,
GitHub tokens for private repositories, and recovery are described in
[`systemConfig.oepInstaller`](../architecture/image-composer-tool-templates.md#systemconfigoepinstaller).
The Fed Aero OEP Installer blueprint templates, such as
`ubuntu24-x86_64-fedaero-handheld-blueprint-docker-unattended-iso.yml`, extend
these EdgePack templates this way with a public package list, so they need no
GitHub token. To check, troubleshoot, rerun, or verify the OEP Installer on the
installed system, see
[Check the OEP Installer on a Deployed System](./oep-installer.md).

### Boot entry

```yaml
  bootloader:
    bootEntryPolicy: preserve   # or exclusive
```

The installer adds an `ICT` firmware boot entry and puts it first in
`BootOrder`. `preserve` keeps the existing `BootOrder` after it. Existing boot
entries are kept, except entries labelled exactly `ICT` from an earlier install,
which are replaced once the new entry is in place.

## 2. Build

```bash
go build -buildmode=pie -o ./build/live-installer ./cmd/live-installer
go build -o ./build/image-composer-tool ./cmd/image-composer-tool   # or: earthly +build

./build/image-composer-tool validate --merged image-templates/ubuntu24/ubuntu24-x86_64-edgepack-unattended-iso.yml
sudo -E ./build/image-composer-tool build \
  --ssh-authorized-key "admin=$HOME/.ssh/id_ed25519.pub" \
  image-templates/ubuntu24/ubuntu24-x86_64-edgepack-unattended-iso.yml
```

The shipped templates create a sudo `admin` user with no password, and the
shipped `additionalfiles/base-platform/admin.pub` contains only comments, so a
build needs a credential: the `--ssh-authorized-key` flag, a real key in that
file, or a `password` in the template. Without one, the build stops before it
creates the ISO instead of producing an installer that cannot finish. `validate
--merged` applies the same check and has no `--ssh-authorized-key` flag, so it
reports `user admin has no password or SSH authorized key` until the template
or the key file provides one. Create a key first with `ssh-keygen -t ed25519`
if you do not have one.

The build output directory
(`<work_dir>/ubuntu-ubuntu24-x86_64/imagebuild/<system-config-name>/`)
contains:

| File | Content |
|------|---------|
| `edgepack-os-image-ubuntu-unattended-24.04.iso` | The installer ISO |
| `spdx_manifest_deb_*.json` | SPDX SBOM of the system the ISO installs |
| `edgepack-os-image-ubuntu-unattended-24.04.composition.json` | Composition manifest: base OS, base and template repositories, packages with versions and checksums, kernel, provisioning inputs, and every additional file with its SHA-256 |
| `template-dump.yaml` | The merged template the installer uses |
| `sbom-metadata.yaml` | Per-package SBOM data (supplier, checksum, license) the installer uses to write the installed system's SBOM |

The installed system also carries its own SBOM in `/usr/share/sbom/`.

## 3. Verify in QEMU

```bash
qemu-img create -f raw /tmp/target.raw 60G
cp /usr/share/OVMF/OVMF_VARS_4M.fd /tmp/vars.fd
sudo qemu-system-x86_64 -m 4096 -enable-kvm -cpu host \
  -drive if=pflash,format=raw,readonly=on,file=/usr/share/OVMF/OVMF_CODE_4M.fd \
  -drive if=pflash,format=raw,file=/tmp/vars.fd \
  -drive file=/tmp/target.raw,format=raw,if=virtio \
  -cdrom <built.iso> -nic user,model=virtio-net-pci,hostfwd=tcp::2222-:22 \
  -nographic -no-reboot
```

The installer logs `Unattended install completed successfully` and QEMU exits
on the reboot. Boot the installed disk (same command without `-cdrom` and
`-no-reboot`), then check:

```bash
ssh -p 2222 admin@localhost                       # key-based login
id admin; getent passwd admin                     # groups, shell, home
grep -i proxy /etc/environment; apt-config dump | grep -i proxy
systemctl status 'ict-provision-*'                # provisioning ran
cloud-init status --long                          # status: done
lsblk; findmnt /data; swapon --show; df -h /      # layout fills the disk
efibootmgr                                        # ICT first in BootOrder
apt-cache policy; apt-get -s upgrade              # upgrade policy
```

## 4. Install on a device

Write the ISO to a USB drive and boot the target device from it. The firmware
settings (UEFI mode, Secure Boot off), the warning that the target disk is
erased, the network the first boot needs, and network boot are in
[Install an ICT-Built ISO on a Device](./install-iso-on-device.md).

## Troubleshooting

- The installer log is `/tmp/unattended-installer.log` in the installer
  environment. On failure the installer drops to a shell instead of rebooting.
- `The unattended installer is already running on another console. This is
  normal:` is expected: the
  installer environment logs root in on every console (for example the VGA
  console and the serial console), and only the first login runs the install.
  The other consoles follow the installer log until the install finishes or
  fails, so a failure such as a disk too small for the layout shows on every
  console.
- A failed first-boot script: the journal, retry and recovery commands in
  [Check the OEP Installer on a Deployed System](./oep-installer.md#run-the-installer-again-after-a-failure)
  work for any provisioning script, with its name in place of `oep-installer`.
  To run a script that succeeded again, remove its stamp in
  `/var/lib/image-composer-tool/provisioned/` and reboot.
- cloud-init did not run: check `/var/lib/cloud/seed/nocloud/` and
  `/etc/cloud/cloud.cfg.d/90_ict_datasource.cfg` on the installed system.
