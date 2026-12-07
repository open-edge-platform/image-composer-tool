# Intel Reference Linux 3 SPR installer

The SPR ISO template is based on the parent checkout's IRLx image
configuration and uses the `kernel-irlx-spr` package. It builds an attended
installer; the installed system has a locked root password. The installer asks
for an administrative user during installation.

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
