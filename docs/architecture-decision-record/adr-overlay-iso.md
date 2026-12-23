# ADR: Overlay Mode for Ubuntu Installer ISOs

**Status**: Proposed
**Date**: 2026-11-27
**Updated**: 2026-12-14 — adds the licensing and delivery model, how the installer
formats were established, and how ICT qualifies and sustains the supported Ubuntu
releases. 2026-12-10 — adds the preflight kernel rules (a declared second kernel,
and a check on `grubDefault`), the same destination rule for local and downloaded
files, the Ubuntu 24.04 and 26.04 test results, the RAW-payload installer in
the alternatives, and that DKMS is not supported.
**Authors**: Image Composer Tool Team
**Technical Area**: Image Composition / Overlay
**Parent ADR**: [Baseline Image Overlay and ISO Composition Boundaries](adr-image-extension.md)

---

## Summary

Overlay mode takes an existing image and adds packages to it. Until now the
baseline had to be a RAW disk image (or one convertible to RAW) and the output was
always RAW. Teams that ship an **installer ISO** could not use overlay mode: an
installer ISO is not an installed system, so there is no disk image to mount and no
way to turn a RAW result back into the vendor's ISO.

This ADR adds an **ISO in, ISO out** path for **Ubuntu** installer ISOs (24.04 and
later layout, validated on 26.04.1 desktop). The baseline is the unmodified Ubuntu
ISO. The output is the same ISO with one small extra layer on top of the installed
system image (the layer holds only the files the overlay adds and, when the template
replaces the kernel, the deletion of the stock kernel), an extended package pool,
and an `autoinstall.yaml` that makes the installer use them. Kernel replacement is
optional (`overlayPolicy.replaceKernel`); it is the common case in early platform
enablement, where the platform needs a newer kernel than the stock one. The
overlay runs offline on the target: everything the installer needs is on the media.

The same change adds two ways to bring in content that is not in an apt repository
(developmental builds), because BKC and platform images need it: pinned downloads
in `packageRepositories`, and pinned downloads in `systemConfig.additionalFiles`.

## Context

- Ubuntu installer ISOs are hybrid images (El Torito for BIOS and UEFI, plus a GPT
  with an appended EFI partition so they boot from a USB stick).
- The system image the installer copies to the disk (its root filesystem: the whole
  `/` tree with `/usr`, `/etc`, `/boot` and so on) is a stack of read-only squashfs
  layers in `/casper`, described by `/casper/install-sources.yaml`. The layer stack
  is read from the dotted prefixes of the layer file name:
  `minimal.standard.en.squashfs` is the layers `minimal`, `minimal.standard` and
  `minimal.standard.en`.
- The ISO carries an apt repository (`/pool`, `/dists`) that the installer uses to
  install the kernel and any requested packages without a network. The installed
  system trusts it through `/etc/apt/sources.list.d/cdrom.sources`. Its `Signed-By`
  field holds the public key inline (on the 26.04.1 live-server ISO it is named
  "Ubuntu ISO One-Time Signing Key") instead of pointing at a keyring file.
- The installer reads an optional `/autoinstall.yaml` at the ISO root. `source.id`,
  `kernel.package` and `packages` are honoured. This file is Ubuntu's way of telling
  the installer **which** source, kernel and packages to install; it does not add a
  layer. The overlay adds its layer through the layered installer catalog
  (`/casper/install-sources.yaml` and the layer file names, described above), which
  is how Ubuntu builds its own ISOs, and uses `autoinstall.yaml` to select it. We
  know of no documented extension API for adding a layer, so the overlay depends on
  these formats (see the consequences).
- Many vendors ship their own ISO format, and Ubuntu is the large majority of
  our images. The decision is to do Ubuntu first and add other operating systems
  later behind the same builder interface (see [Follow-ups](#follow-ups)).

## Decision

### Selecting the mode

`baseline.source.format: iso` selects the ISO path. It requires
`target.imageType: iso` and `target.os: ubuntu`, and the other direction is also
enforced: an ISO output needs an ISO baseline, because a disk image cannot be
turned into an installer. `baseline.source` accepts a local `path` or a
`url`. A `url` **requires** `sha256`: template validation (`validate` and `build`)
fails without it, so a downloaded ISO is never overlaid unverified. For a local
`path` the checksum is optional, and the image owner is responsible for where the
file came from; it is still verified whenever it is set.

The providers get their builder through `overlay.NewImageBuilder`, which returns the
existing disk-image `Builder` or the new `ISOBuilder` behind one three-phase
interface (`Preprocess`, `Build`, `Postprocess`). The disk-image path is unchanged.

### Working on an ISO without extracting it

`Preprocess` mounts the ISO read-only, reads `install-sources.yaml`, picks the
installer's default source and mounts each squashfs layer of its stack read-only.
An overlayfs on top of the stack gives the existing overlay stages (baseline
detection, user validation, dependency resolution, preflight, users,
configurations, proxy, additional files) an ordinary writable root. Everything they
write lands in the overlay's upper directory.

### Packages go in the ISO's pool, except approved downgrades

In **pool mode** (the only mode) the requested packages are not installed into the
overlay root; the installer installs them from the pool. The one exception is an
approved downgrade (see "Downgrades are installed in the layer" below), which has to
be installed in the root. `Build` does three things with packages:

1. Packages the preflight approved for removal (the replaced kernel family) are
   removed from the root. That removal is recorded in the upper directory as
   overlayfs whiteouts, so the installed system does not get the stock kernel.
2. Every package of the resolution plan (the requested packages and their
   dependencies) is copied into `/pool` in a staging tree, and their entries are
   appended to the suite's `Packages` index. `Packages.gz` and the checksums in
   `Release` are refreshed.
3. With `overlayPolicy.allowDowngrade`, the approved downgrades (and the new
   packages they need) are installed in the overlay root with `dpkg -i`, because the
   installer will not replace a package with an older version. They are also in the
   pool. Without approved downgrades nothing is installed in the root.

The changed `Release` is signed with a **per-build ed25519 key** that lives in a
private GPG home and is deleted when the build ends. This mirrors how Canonical
signs the pool (a one-time key). The signature is a detached `Release.gpg` next to
`Release`, written ASCII-armored (`gpg --armor --detach-sign`), the same form the
ISO ships. We did not use a clearsigned `InRelease`, although apt accepts that too.
The armor matters: in a test with apt 2.8.4 a binary detached `Release.gpg` was
rejected ("not signed"), while the armored one and `InRelease` were accepted. The
public key goes into the overlay layer by replacing the inline `Signed-By` key of
`cdrom.sources`, so the installed system trusts the new pool. No signing secret is
stored or managed.

Ubuntu 24.04 media has a different layout, and the design covers both:

| | 26.04 (ships `cdrom.sources`) | 24.04 (ships none) |
|---|---|---|
| Apt source of the pool | the ISO's `cdrom.sources` | written by the installer itself, with no `Signed-By` |
| Where the trust comes from | the inline `Signed-By` key, which the overlay replaces | the keys in `/etc/apt/trusted.gpg.d`; the overlay layer adds the pool's key as `ict-overlay-iso.asc` |
| Suite of the pool | the `Suites` field of `cdrom.sources` | the one suite with a `Release` under `/dists` (the build fails if there are none or several) |

The overlay layer therefore carries either a changed `cdrom.sources` or the key file,
never both.

### The layer, the catalog and the autoinstall file

`Postprocess` releases the overlay mounts, then builds:

- **The delta layer**: `mksquashfs` of the upper directory, named
  `<stack base>.<layerName>.squashfs` (default `layerName` is `ict`). It is stacked
  on top of the layers the installer already uses, so the language layer stays
  below it.
- **`install-sources.yaml`** that lists **only** a new source `<id>-<layerName>`,
  pointing at the layer, with `kernel.default` set to the replacement kernel. This
  applies only when the template replaces the kernel, and only when the catalog has
  such a field (Ubuntu 24.04's is a plain list of sources and has none; the kernel
  then comes from `autoinstall.yaml`). Without kernel replacement the catalog keeps
  the stock kernel setting. The ISO's other sources are removed
  from the catalog: they have no overlay layer, so choosing one would install a
  system the build never checked (its stock kernel, none of the template's files,
  and a package set the pool check did not simulate). The source the overlay is
  built on is the ISO's default one, or the one named by `overlayPolicy.iso.source`
  (for example `ubuntu-desktop` for the full desktop instead of the minimized
  default). It must be of type `fsimage-layered`; an unknown id fails the build and
  the error lists the sources the ISO offers. The layer files of the removed
  sources stay on the media.
- **`/autoinstall.yaml`** with `source.id`, `kernel.package` (only when the template
  replaces the kernel) and `packages` as exact `name=version` pins of the requested
  packages. Dependencies are left to apt, which finds them in the pool and chooses
  their versions by its usual rule (the highest candidate). If the ISO's original
  pool holds a version of a dependency that apt prefers over the one the preflight
  resolved, the installed system gets that version. The pool check below tests that
  the pins install and compares what apt would install with the approved plan, and
  fails the build where they differ.
- **`md5sum.txt`** updated for every file the overlay adds or changes.

The overlay's `kernelCmdline` and `grubDefault` are written as
`/etc/default/grub.d/99-ict-overlay.cfg` inside the layer, which the installed
system's `grub-mkconfig` reads.

### Checking that the pool installs

The installer installs the `autoinstall.yaml` pins offline, from the pool. A pin
set that apt cannot satisfy (a dependency that is in no repository, two packages
that conflict, a downgrade that leaves a package without its partner) fails only
there, on the target machine, after a long build. So the build checks it first, in
the stage **Verify Package Pool**, which runs between the layer and the ISO write.

The stage mounts the new layer on top of the ISO's layers under a scratch
overlayfs, which is the root the installer sees, and binds the merged ISO and
staged tree at `/cdrom`. Inside that root, with only the pool as an apt source (the
layer's `cdrom.sources`, or on 24.04 the source line
`deb [check-date=no] file:///cdrom <suite> main restricted`, which relies on the key
in `trusted.gpg.d`), apt works in its own empty scratch lists directory
(`Dir::State::Lists`), so no cached package list of the ISO is used. It first runs
`apt-get update`, which reads the staged pool's indexes and checks the new `Release`
signature and the index checksums; an error there stops the build with a message
that the pool's index or signature is wrong. Only then does it run `apt-get -s
install` (a simulation; nothing is installed) for the kernel and the pins. If the
combined run fails, each pin is tried alone, so the error names the pins that cannot
be installed and the reasons apt gives, or says that every pin installs alone but not
together. The scratch root
is discarded and the image is not changed. A failure stops the build before the ISO
is written.

The check has one known limit. Subiquity installs the pins one at a time, in the
order of the staged `autoinstall.yaml` (the replacement kernel first, then the baseline
ISO's own packages in the file's order, then the overlay's packages as `poolInstallSet`
gives them, sorted by name), and each run of apt sees what the earlier ones installed.
The check follows that order as an approximation: after the whole list passes as one
transaction, it simulates the first i pins for each i, and each step must select only
what the approved plan has. The exception is the baseline ISO's own packages: what they
pull in is allowed even when the plan does not name it, but a package the plan names, or
the layer installed, must still come at its planned version and architecture. A
dependency that an earlier package would pull in at a newer version than a later pin
needs is therefore found, and the build stops with the step named. Each step is still
one apt transaction and not a real install, and the order is the file's, not a
dependency order, so a version pin in the template does not on its own make an order
that fails work. Replaying the installs for real would mean running the packages'
maintainer scripts in the scratch root, which is not done. When a step fails, request
the dependency with an exact version, or drop the package that needs the other one.
Each step is also solved against the scratch root as it is, not against what the earlier
steps would have installed. When a package depends on alternatives (`foo | bar`) and
a later pin conflicts with the alternative apt chose first, the real install removes the
earlier choice, but the check does not see that; such a template fails on the target
and not at build time. Carrying the simulated installed state from step to step would
close this and is not done.

A second limit concerns the packages the build removes (the replaced kernel family,
and what `allowPackageRemoval` permits). They are removed in the overlay layer, where
the packages that replace them are not installed yet: those arrive from the pool at
install time. The dependency audit after the removal therefore runs without the
replacement, so a package that needs a capability that only the removed and the new
kernel provide stops the build, and with `allowPackageRemoval` such a package is
removed with it. The build fails or removes visibly, never silently; a template that
hits it sets `allowPackageRemoval: true` or pins a different replacement. The
setting is a boolean, not a list: it permits collateral removals in general, not only
that package, so review the removals the build reports before using the image.

### Kernel rules in the preflight

The overlay replaces the stock kernel, so the preflight decides which kernels the
installed system may end up with. Two rules matter for an ISO.

- **One new kernel, unless the template declares more.** A resolved plan that
  installs a second kernel image next to the chosen replacement is rejected,
  because GRUB would boot the first entry and the wrong kernel could be the
  default. The exception is a kernel that is listed in
  `replaceKernel.additionalPackages` when `overlayPolicy.grubDefault` is also set:
  the template then says which entry boots, so a second kernel (for
  example a real-time kernel) is a deliberate choice. A kernel that only arrives as
  a dependency or through `systemConfig.packages` is still rejected. Every
  declared kernel is installed and `grub-mkconfig` lists it in the menu; only
  `grubDefault` decides which one boots without a choice. Booting a second (real-time)
  kernel has not been tested yet.
- **`grubDefault` must name a kernel the build installs.** When `grubDefault` is a
  menu entry title, it must mention the release of at least one installed kernel;
  otherwise the build fails, because GRUB would ignore a title it cannot find and
  boot its own default. The check is a text match on the title, not proof that
  the entry exists. It is skipped when it cannot judge: `grubDefault` unset, a
  number or `saved`, a package family other than apt, or no readable kernel
  release in the package names.

### The server installer

The live-server installer reads `/autoinstall.yaml` on the media as a complete,
unattended configuration. A file that only names the source, kernel and packages
made it stop with "neither identity nor user-data provided", where the desktop
installer takes what it finds and asks for the rest. For a source whose `variant` is
`server`, the generated file therefore also sets `interactive-sections: ["*"]`: the
installer asks for language, keyboard, network, storage and the user as it would for
a stock ISO, with the overlay's source preselected, and installs the kernel and
pins named in the file. This applies when the baseline has no `/autoinstall.yaml`.
When it has one, the overlay merges into it instead of replacing it: the baseline's
settings (including its `interactive-sections`) stay, `source.id` becomes the overlay's
source, a replacement kernel replaces the baseline's `kernel` choice, and the overlay's
packages are added to its `packages` list. So an unattended baseline stays unattended.
A template cannot supply the unattended sections for a baseline that has none.

### Writing the ISO

The new ISO is written by `xorriso -as mkisofs`, from a read-only overlay of the
original ISO's files with the staged files on top. The boot setup is replayed from
what xorriso reports for the original (`-report_el_torito as_mkisofs`): El Torito
entries, the hybrid MBR and GPT, and the appended EFI partition. The result boots
as a CD and as a USB stick. The modification date is not carried over.

### Content that is not in an apt repository

Two template additions, both for **developmental packages and files**; apt
repositories remain the normal path.

- `packageRepositories[].downloads` fetches `.deb` files (or archives of `.deb`
  files) over https into a local repository. The existing local-repository
  machinery (`packages:` entries) already feeds the resolver for overlay builds, so
  these packages get dependency resolution, version selection, preflight, the
  pool, the `autoinstall.yaml` pins and the SBOM like any other package. What was
  missing is the supply-chain controls, which `downloads` adds.
- `systemConfig.additionalFiles[].download` fetches any file, or extracts a
  `.tar`/`.tar.gz`/`.tgz`, into the image (overlay builds only).

A file taken from the build host (`additionalFiles[].local`) uses the same
destination rule as a download: the path is resolved inside the image root, so an
image link such as `/lib -> usr/lib` is followed, a path that would leave the root
is refused, and a link at the final component is replaced, not written through.
Before this change local files were refused whenever any component of the path was
a link, which made Ubuntu paths under `/lib` unusable.

Both take the same fields: `url`, a required `sha256`, `tokenEnv` (the name of an
environment variable holding a bearer token), `headers`, and `caCert` (one extra
trusted CA for that download only).

A download is bounded and can be stopped. The body is cut off at 8 GiB (a baseline ISO
at 64 GiB), an archive may expand to at most 8 GiB in all, and Ctrl-C stops a transfer
in progress. Header values and the query of a URL can be credentials, so
`resolve` shows the header values as `[REDACTED]` and drops the query, errors name
only the scheme, host and path, and the template written into an ISO keeps neither
the headers, the token variable, the CA path nor the query. `--replace-additional-file`
for an entry that downloads replaces the download with the host file.

## Alternatives considered

- **Convert the ISO to a RAW image, overlay it, convert back.** Not possible: an
  installer ISO holds installer media, not an installed disk, and the vendor's boot
  setup is lost on the way back.
- **Install the packages into the layer instead of the pool.** Works, but the
  kernel then has to be built and installed in a chroot of the live root, and every
  package is installed in the live layer rather than by the installer. The pool route
  keeps installation with the installer and keeps the layer small (a 4 MB layer in
  the validation build).
- **xorriso modify mode** (`-indev` and `-outdev` on the same ISO). With the default
  settings, and with `-boot_image any keep`, it drops the appended EFI partition, so
  the ISO would not boot from USB. It can keep that partition when the boot options
  are set explicitly (the GRUB MBR, the partition offset, the appended GPT partition
  and the EFI image path), and an ISO built that way booted from USB in QEMU. We did
  not choose it because ICT would have to extract the boot code and EFI image from
  each ISO and pass every setting itself, and one wrong setting gives an ISO that
  boots as a CD but not from USB. `xorriso -as mkisofs` replays the boot setup that
  xorriso reports for the original, so there is nothing to extract or set by hand.
- **Extract the ISO into a directory tree and repack it.** Needs about 6 GB of extra
  disk and time for every build. The read-only overlay of the original with the
  staged files on top needs neither.
- **Add loose `.deb` files to the plan after resolution.** Would bypass the
  resolver, so their dependencies and the kernel name would have to be guessed. The
  local repository gives the same result through the existing resolver.
- **A new `downloads` mechanism separate from `packages:`.** Rejected in favour of
  extending `packageRepositories`, which the resolver already understands.
- **Wrap a finished RAW image in an ICT installer ISO** (a RAW payload that the live
  installer writes to the disk; proposed in PR #915, closed without merging). It
  gives the exact image that was tested and does not need the target to resolve
  packages. It is a different product: the user gets ICT's installer, not the
  vendor's, so Ubuntu's own installer, its catalog and its autoinstall flow are
  not used, and the ISO holds the whole image instead of a 4 MB layer plus
  packages. It remains a valid choice when a vendor installer is not needed (for
  example for a remote mount of one ISO on an edge device); this ADR does not
  decide against it.

## Consequences and limitations

- **Ubuntu only.** The ISO must have the layered `install-sources.yaml` layout, and
  its default source must be of type `fsimage-layered` (the build refuses any other
  type, since the overlay layer would become the whole root filesystem). Validated
  on 24.04.5, 26.04 and 26.04.1 desktop and live-server ISOs (see
  [Validation](#validation)). The official Ubuntu flavours are not tested; Kubuntu,
  Lubuntu and Ubuntu Unity have no layered installer catalog and are not supported.
- **Pool mode only.** `disk.maxSize` and
  `overlayPolicy.replaceKernel.enableExtraModules` are rejected for an ISO: there
  is no disk to grow, and the installer builds the initramfs of the installed
  system.
- **Downgrades are installed in the layer.** The installer will not replace a
  package with an older version, so with `overlayPolicy.allowDowngrade` the
  approved downgrades (selected by exact `name_version` pins, as for any overlay)
  are installed in the overlay layer with the existing `dpkg -i` step and its
  dependency audit. The new packages a downgrade needs go in with it. The layer
  grows by the size of those packages, which stay in the pool as well, and the
  installer finds them already installed at the pinned version. **The overlay does
  not hold the downgraded packages** (decided: a hold would also stop their
  security updates, and that should be the image owner's choice). Once the installed
  system has a network repository, `apt upgrade` sees the distribution's newer
  version as an upgrade and replaces the downgraded package. An image that must
  keep the older version needs `apt-mark hold <package>` (or an apt pin) in its own
  first-boot or post-install step.
- **One layer, one language.** The overlay source is a single variation on the
  English layer (or `no-languages`). Other language layers and the enhanced
  secure-boot variations of the original are not offered by the overlay's source.
- **The stock kernel stays on the media.** It is removed from the installed system
  by whiteouts, but its bytes remain in the base layers. Dropping them needs a
  flattened layer and is not done.
- **Secure Boot needs a signed kernel.** With Secure Boot enforcing, Ubuntu's shim
  and GRUB reject a kernel that is not signed by a key the firmware trusts. The
  per-build key signs only the apt pool, which gives the installed system apt trust
  and no boot trust. An overlay that replaces the stock kernel (signed by Canonical)
  with an unsigned one therefore produces an installed system that does not boot
  under Secure Boot, unless Secure Boot is disabled on the target or the kernel is
  signed with a key the target trusts (enrolled in the firmware database or as a
  MOK). The overlay does not sign kernels or enrol keys. The installer session
  itself boots the stock signed kernel and is not affected.
- **The overlay depends on Ubuntu's installer formats.** `install-sources.yaml`, the
  layer naming and the `autoinstall.yaml` keys are read by Ubuntu's installers and
  can change between releases. Each new Ubuntu release needs a test run, for desktop
  and server.
- **The live session is unchanged.** The installer's live session still boots the
  stock kernel from `/casper`. Whether it boots on new hardware is a separate
  question that the overlay does not address.
- **`configurations` run in the live layer.** A command that needs a package that
  the overlay adds through the pool cannot see it, because the installer installs
  that package later.
- **The autoinstall file is partial when the baseline has none.** It then sets the
  source, kernel and packages; the installer still asks for the rest (language, user,
  disk) and waits on its "Ready to install" page. A baseline that already has an
  `/autoinstall.yaml` (an unattended ISO) keeps all of its settings and stays
  unattended: the overlay only sets its source, kernel and packages in that file.
- **SBOMs.** The delta SBOM lists the overlay's packages. A complete SBOM is
  written only when a base SBOM is available (`baseline.source.sbomPath`, or one in
  the ISO), which the stock Ubuntu ISO does not carry. The delta does not list the
  packages that the replaced kernel removed. The SBOM follows the approved plan; the
  pool check (see "Checking that the pool installs") fails the build where apt would
  install a package or version that is not in it. The check also runs the other way:
  every planned package must be among the ones apt would install, so a build fails
  when apt meets a dependency another way (an alternative) and leaves a planned
  package out, instead of listing it in the SBOM. Packages that the overlay layer
  installs itself are not part of this comparison, because the installer does not
  select them.
- **No DKMS support (Ubuntu 24.04.5 and later).** The overlay ISO flow does not build
  DKMS kernel modules. `systemConfig.dkms` is applied only to RAW builds, so the ISO
  build **rejects** `systemConfig.dkms.enabled: true` (in template validation, so
  `validate` fails too) instead of ignoring it. A DKMS source package left in
  `packages` would be built by the installer on the target, in a chroot where
  `uname -r` reports the live session's kernel and not the new one (RAW builds use a
  temporary `uname` wrapper for this), with no build-time check and no Secure Boot
  signing. Until DKMS is supported, a platform that needs an out-of-tree module
  supplies it as a prebuilt kernel module package for the exact overlay kernel
  (through `packageRepositories[].downloads`), which goes through the pool like any
  package. See the follow-ups for the design of real support.
- **Do not vendor copies of Ubuntu packages.** A downloaded copy of an Ubuntu package
  (for example `libc6` or `libx11-6`, taken from a vendor drop) is pinned to one
  version, while the Ubuntu archive moves on. Its exact-version dependencies then
  conflict with the archive's updated packages and the resolution fails. Packages
  that Ubuntu ships should come from the archive by name; only the vendor's own
  builds belong in `downloads`. The NVL-S template follows this rule.
- **Root is required**, as for other overlay builds: mounts, overlayfs, `chroot`.
  `xorriso`, `mksquashfs`, `gpg` and `dpkg-deb` must be installed on the host.

## Security considerations

- The pool is signed with a per-build key that never leaves the build; the public
  half is the only trust the installed system gets from the overlay.
- Downloads are pinned: a download fails, and its file is deleted, when the SHA-256
  differs. `insecureSkipVerify` is not offered; a private CA is added per download
  with `caCert`.
- A token is read from the environment, sent only as an `Authorization: Bearer`
  header, and never appears in templates, logs or error messages (query strings are
  dropped from messages too). The token and the custom headers go only to the host
  the download started at: a redirect to another host drops them, and a redirect to a
  URL that is not https is refused (net/http alone would keep the token across an
  https-to-http redirect on the same host). A missing token variable fails the build
  with a hint to use `sudo -E`.
- Archives are unpacked with every name confined under the destination. Absolute
  paths, `..`, hard links, device nodes, and links that leave the unpacked directory
  are refused; entry count and file size are capped. No entry is written through a
  link the archive created, and every link is resolved on disk after extraction, so a
  chain of links (`a -> .`, `b -> a/..`) cannot lead out of the directory. Files are
  copied into the image with `cp --remove-destination`, so a file already in the
  image that is a link is replaced, not written through.
- Everything the overlay writes into the ISO's root (the apt source that carries the
  new key, the GRUB drop-in) is resolved inside the image the same way, and a link
  there is replaced, so a crafted name or link in the ISO cannot redirect a write.
  This confinement is not a sandbox; see the next item.
- **The baseline ISO must be trusted.** The build runs the ISO's own programs as
  root: the template's `configurations` and the `dpkg -i` step for downgrades run in
  a chroot of the ISO's root, and the pool check runs the ISO's `apt-get` there. The
  executor's chroot (`internal/utils/shell`) separates paths only; it does not
  isolate the kernel, devices or network, so a malicious ISO could attack the build
  host. The overlay therefore accepts only baseline media the image owner trusts. A
  downloaded ISO must be authenticated before any of its code runs: `sha256` is
  required for a `url` baseline (value from Canonical's `SHA256SUMS`) and the build
  does not start without it. For a local `path` the image owner is responsible for
  the file's origin, and should set `sha256` too. Use the official Ubuntu ISO, and
  run the build in a disposable VM or CI runner, not on a shared host. Running an untrusted ISO would need real isolation (for example
  a throwaway VM per build), which this ADR does not provide.
- Everything the overlay reads from the ISO is read through the same confined walk:
  the layer files named in the catalog (a plain file name, a regular file on the ISO),
  the catalog, the checksum list, the package indexes, `Release` and the package files
  the pool already has. A package the pool already lists is skipped only after the file
  on the media is checked to be the downloaded, verified one. The suite from
  `cdrom.sources` must be a plain name, and the staging writer refuses a path outside
  the staging tree. A file written into the layer's root replaces whatever the layer
  holds at that name (a link, a FIFO, a device node) through a temporary file and a
  rename, instead of opening it. The `/cdrom` bind of the pool check replaces a link at
  that name rather than mounting through it.
- The build checks what it can before it touches the ISO: the host tools `xorriso` and
  `mksquashfs` (the overlay does not install host dependencies, so a missing one is
  named with its package). `gpg` and `dpkg-deb` are needed only when packages are
  added, and they are checked later, when the pool is staged and signed, so a missing
  one stops the build after the ISO has been downloaded and mounted. Before that, for every
  `additionalFiles` download, it checks that the `tokenEnv` variable is set (the usual mistake
  is `sudo` without `-E`) and the `caCert` file is readable. An `additionalFiles`
  entry that overlaps a download of the same stage (the same `final`, or a path inside
  an unpacked directory) is refused, because downloads are applied after the local
  files of the stage. Two downloads of the same stage that name the same `final` are
  allowed: they are applied in the order the template lists them, and the later one
  replaces the earlier.
- An ISO whose suite carries an `InRelease` file is refused when the overlay changes
  the pool index: apt prefers it to `Release` and `Release.gpg`, so one left on the
  media would describe the old index. When the pool stays as it is (every planned
  archive is already on the media identically, or the overlay only adds files), the
  `InRelease` is accepted. Stock Ubuntu 26.04.1 media have none.
- Two builds of the same target and system configuration name share one work
  directory. A build takes an exclusive lock on a file kept beside the work directory's parent
  (`<parent of the work directory>.locks/<work directory name>.lock`; `<work directory>.lock`
  can be another build's own work directory) before it clears anything, and holds it until the mounts are gone, so a second build
  stops with a message instead of unmounting the first one's mounts as stale ones. The
  kernel drops the lock when the process ends, so a killed build leaves nothing to clear.
- A build that was killed leaves its mounts behind. Before the work directory is
  deleted, the mounts under it are unmounted, and the build stops without deleting
  anything if one cannot be. The session's mounts are also registered with the
  build's cancel handler, so Ctrl-C unmounts them even while the ISO is being written.
- A downloaded file's destination in the image is resolved with the existing
  root-confined resolver. It follows the image's own symlinks (`/lib` is a link to
  `usr/lib` on Ubuntu) but cannot leave the image root. A symlink at the final
  component (Ubuntu ships some firmware files that way) is replaced by the new file,
  as `install` does, and never written through, because an absolute link target would
  name a path on the host. The link is removed only after the checksum has been
  verified, and an archive is refused when its destination is a link.
- The shell allowlist gains `dpkg-deb` and `mksquashfs`. `gpg`,
  `gpgconf`, `xorriso`, `mount` and `umount` were already allowed.
- The ISO's mount points and the overlayfs options are validated against a strict
  character set before use.

## Licensing and delivery model

Canonical's [intellectual property policy](https://canonical.com/legal/intellectual-property-policy)
allows changing Ubuntu "for your own personal use or for your organisation's own
internal use". It allows redistributing Ubuntu "only where there has been no
modification to it". A modified version that is redistributed with the Ubuntu
trademarks needs Canonical's approval; without approval the trademarks have to be
removed and the binaries rebuilt from source.

The overlay is delivered to fit that policy:

- Intel provides ICT and the platform templates. It does not provide, and does not
  distribute, any Ubuntu file or any modified Ubuntu ISO.
- The user gets Canonical's unmodified ISO from Canonical's own download site. A
  `url` baseline requires a SHA-256 (from Canonical's `SHA256SUMS`), so the build
  starts only from the ISO Canonical published.
- The user builds the overlay in their own environment, for their own
  organisation. The intended use is platform evaluation, functional validation and
  performance characterisation, not distributing a production operating system.

This has two consequences:

- A built ISO is not handed to another organisation. Building it for a customer, an
  ODM or a partner is distribution of a modified Ubuntu.
- Anyone who passes a built ISO on needs Canonical's approval, or has to remove the
  Ubuntu trademarks and rebuild from source. This is the same rule for them as for
  any Ubuntu remix.

This section records the intended delivery model and the policy text it relies on.
It is not a legal opinion. The policy does not define "internal use" and does not
address distributing a tool that modifies Ubuntu; the model relies on Intel handing
over no Ubuntu content.

## Qualification and sustaining

### How the formats were established

Canonical does not publish a specification of the installer ISO layout. The formats
are defined by Canonical's open-source code, and the overlay was built from these
sources:

- The installer's source code, [canonical/subiquity](https://github.com/canonical/subiquity):
  the catalog model (`subiquity/models/source.py`), the code that reads
  `/cdrom/casper/install-sources.yaml`
  (`subiquity/server/controllers/source.py`), and example catalogs with
  `type: fsimage-layered` (`examples/sources`).
- Canonical's [autoinstall reference](https://canonical-subiquity.readthedocs-hosted.com/en/latest/reference/autoinstall-reference.html),
  which documents `source.id`, `kernel`, `packages` and `interactive-sections`, and
  [Providing autoinstall configuration](https://canonical-subiquity.readthedocs-hosted.com/en/latest/tutorial/providing-autoinstall.html),
  which lists the root of the installation medium as a location for
  `autoinstall.yaml`.
- Canonical's ISO tool [livefs-editor](https://github.com/ubuntu/livefs-editor),
  which Canonical's [Image Cookbook](https://ubuntu.com/hardware/docs/image-cookbook/howto/images/customize_installer_image/)
  recommends for customising installer ISOs. The overlay writes the ISO the same
  way (`xorriso` with the original boot options replayed) and signs the pool the
  same way (a one-time ed25519 key and an armored `Release.gpg`). livefs-editor is
  documented as not a Canonical product.
- The 24.04 and 26.04.1 ISOs themselves (layer names, catalog, pool, and the
  `cdrom.sources` file that only 26.04 has), and the QEMU runs under Validation.

The overlay differs from livefs-editor in two ways. It leaves Canonical's layers
unchanged and adds one layer next to them, registered as a new catalog source;
livefs-editor edits layers in place and never changes the catalog. It also simulates
the install of the pinned packages from the pool and compares what apt would install
with the approved plan, and it supports approved downgrades. The comparison is on a
simulation, so it does not prove what the real install produces (see
[Checking that the pool installs](#checking-that-the-pool-installs) for the limits).
The catalog source and the layer name the overlay adds are its own design, not a
method Canonical documents. The layer stacking itself is curtin's, and was not
audited line by line.

### Supporting new Ubuntu versions

Because the layout is code-defined and not versioned, ICT qualifies each Ubuntu ISO
version it supports and does not assume a later one behaves the same:

- Release-specific logic stays in the ISO builder (the `iso*.go` files of the
  overlay package). The builder reads what the ISO declares at build time: the
  catalog and its default source, the layer stack, whether the ISO has
  `cdrom.sources`, and the suite of its pool. An ISO whose layout it does not
  understand fails the build with a message and is not guessed at.
- The additive layer keeps Canonical's layers byte for byte and avoids maintaining
  a downstream installer fork. This limits the exposure to the catalog format and
  the autoinstall keys; it does not remove it, because the overlay still edits
  `install-sources.yaml`.
- A new Ubuntu release or point release is added to the supported list only after
  the checks below pass on it.

Today those checks are the manual QEMU runs listed under Validation, plus the unit
tests. An automated regression suite is a follow-up. For each supported ISO it has
to check that:

- the ISO boots as a CD and as a USB stick;
- the installer installs offline from the media;
- the pool and its signature are valid and the pins install (the pool check passes);
- the packages the install added, removed or changed on the installed system match
  the approved plan, after leaving out the packages the baseline ISO already installs
  (the build compares a simulation with the plan, but the real sequential install can
  differ, so this needs a check of the installed system);
- the installed system has the intended kernel and GRUB default;
- the installed system boots.

## Validation

Built and tested on the Ubuntu 26.04.1 desktop ISO:

- An overlay with the Intel 7.3 kernel (replacing the stock kernel) and `hello`.
  The kernel is the package `linux-image-7.3-intel` and its `linux-headers-7.3-intel`,
  from the `kernels` component of Intel's edge apt repository; GRUB's default entry
  is "Advanced options for Ubuntu>Ubuntu, with Linux 7.3-intel". To reproduce a run
  exactly, pin the version in `replaceKernel.package`
  (`linux-image-7.3-intel_<version>`). The overlay
  built in about 2m20s. The installer showed the overlay's source, kernel and
  packages on its summary page and installed offline in about 11 minutes. The
  installed disk's `/boot` held only the Intel kernel, GRUB had the template's
  command line and default entry, and the system booted to first-run setup.
- A package that is in no apt repository, supplied through `packageRepositories`,
  reached the pool, the `autoinstall.yaml` pins and the SBOM.
- Token, header, private CA and hash-pinned downloads worked against a local
  https server; a missing token variable failed with a clear message.
- A downloaded file and an unpacked archive landed in the overlay layer.
- The 26.04.1 live-server ISO with the Intel 7.3 kernel and `hello`: the build
  passed every stage, and the installer offered the overlay's source as the default
  ("Ubuntu Server (ict)"). It installed offline from the media; the installed disk had
  only the Intel kernel in `/boot`, `hello` and the kernel headers installed and
  configured, and the template's GRUB command line and default entry. See "The server
  installer" below for the one change the server needed.
- Downgrades (`allowDowngrade`) on the 26.04.1 desktop ISO: the edge GStreamer
  build replaced the ISO's newer Ubuntu one in the layer (dpkg log: `upgrade
  1.28.2-1ubuntu1.1 1.28.2-1ppa1~resolute13`), and the offline install finished with
  every package configured.

Later runs, in QEMU with OVMF, each installed offline from the media and checked on
the installed disk:

- 26.04 (GA) desktop and live-server, and 26.04.1 desktop with the full-desktop
  source (`overlayPolicy.iso.source: ubuntu-desktop`) as well as the default one.
- 24.04.5 live-server (both boot entries, the GA kernel and the HWE kernel) and
  24.04.5.1 desktop.
- The NVL-S combined ISO (26.04.1 desktop, Intel 7.3.4 kernels, non-RT and RT, client
  graphics, media, NPU and NVL-S firmware): the build passed every stage and the
  installer installed both kernels offline. The installed system booted the default
  7.3.4 kernel to the login screen. In that 26.04.1 desktop build the measured stage
  times were dependency resolution 31 s, package removal 14 s, pool 0.3 s, layer 6 s,
  pool check 9 s and ISO write 10 s.

Not yet validated: booting a signed replacement kernel under Secure Boot (an
unsigned one is expected to be rejected, see the consequences), boot order on real
hardware (the validation boots started the installed bootloader from the UEFI shell),
booting the RT kernel, the live session on new hardware, official flavours, arm64, and a
remote mount of the ISO through vPro.

## Follow-ups

- DKMS for the overlay ISO, if a platform needs it. The proposed design is to build at
  ICT build time, not on the target: a new stage builds the modules against the
  replacement kernel in a scratch root where the headers and toolchain are really
  installed (today the overlay installs only approved downgrades), signs them with the
  existing
  `systemConfig.dkms.secureBoot` settings, packages the `.ko` files as a `.deb` for
  that exact kernel version, and adds it to the pool and the `autoinstall.yaml` pins.
  The DKMS source package stays installed so that later kernels rebuild on the target.
  The existing `-k <version>` build, the module checks and the signing code in
  `internal/image/imageos` can be reused; modules needed to boot also have to reach
  the initramfs. Until then the build rejects `systemConfig.dkms`.
- Sign the replacement kernel for Secure Boot (or document the key enrolment flow
  for the image owner), and test the installed system with Secure Boot enforcing.
- Fetch each download once per build: the resolver prepares local repositories
  twice, so the same files are fetched twice.
- A provider-style adapter per operating system, so that other vendors' ISO formats
  can sit behind the same `ImageBuilder` interface.
- Flattened layers, to drop a replaced kernel's bytes from the media.
- An automated regression suite per supported Ubuntu ISO that boots the overlay ISO
  as a CD and as a USB stick, installs it, and checks the pool, the package list,
  the kernel and the first boot of the installed system (see
  [Qualification and sustaining](#qualification-and-sustaining)).
