# Intel Reference Linux 3 SPR installer

The SPR ISO template is based on the parent checkout's IRLx image
configuration and uses the `kernel-irlx-spr` package. It builds an attended
installer; the installed system has a locked root password. The installer asks

The installed system enables `rasdaemon` at boot.

The live ISO automatically logs in as root on the local screen and serial
console. Press Enter on the console where you want to run the installer; only
one installer can run at a time. Anyone with access to either console can use
the live environment as root. The installed system does not use this login.

The ISO's network, tdnf and boot setup files are included in the IRLx provider
configuration, as are the package repository settings. Build the composer and
live installer with Go 1.26 or newer:

```sh
mkdir -p ../build/image-composer
go build -buildmode=pie -o ../build/image-composer/image-composer-tool ./cmd/image-composer-tool
go build -buildmode=pie -o ../build/image-composer/live-installer ./cmd/live-installer
sudo -A -E ../build/image-composer/image-composer-tool build image-templates/irlx3/irlx3-x86_64-spr-iso.yml
```

**Security warning:** This integration marks IRLx repositories and local RPMs
as trusted. RPM signatures are not verified for those sources. Only use
repositories and local RPMs you trust. Other explicitly configured repositories
retain their own trust policy.
Disabling signature checks does not resolve missing RPMs or HTTP 404 responses.

The build requires host RPM, `createrepo_c`, `mkfs.fat`, mtools, xorriso, and
`grub-mkimage` or `grub2-mkimage`, plus privileges for chroots and mounts.
The installed system's first boot and hardware compatibility must be tested
separately; building the ISO does not establish either.

## Aarch64 disk image

The aarch64 template produces raw and VHDX disks with an 8 GiB GPT layout,
a 64 MiB FAT32 EFI partition and the `kernel-irlx` package. Root is locked;
supply cloud-init user data for an
administrator and SSH key through a datasource supported by your platform.
Test provisioning on the target before relying on the image.
Unlike the legacy definition, the composer does not currently disable RPM
documentation, and its GRUB defaults add `net.ifnames=0`.

On an x86_64 host, install and register `qemu-aarch64` with binfmt's `F` flag
before building. The build also needs host `rpm`, `createrepo_c`, `mkfs.fat`,
`qemu-img`, loop devices, and privileges for mounts and chroots. The aarch64
RPM repository and local RPMs use the same trust policy described above.

```sh
go build -buildmode=pie -o ../build/image-composer/image-composer-tool ./cmd/image-composer-tool
sudo -A -E ../build/image-composer/image-composer-tool build \
  image-templates/irlx3/irlx3-aarch64-virtual-machine-raw.yml
```

Artifacts are written under `workspace/intel-linux-irlx3-aarch64/imagebuild/`.
