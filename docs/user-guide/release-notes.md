# Release Notes: Image Composer Tool

## Version 2026.3

**Release Date**: TBD

**New**:

- **Added**: `stage: kernel-modules` builds kernel modules for an ISO overlay, once for each
  kernel, in a throwaway copy of the root; the files left in `/lib/modules/$KERNEL_VERSION/extra` join the layer.
- **Added**: when `overlayPolicy.replaceKernel` is set, overlay preflight fails when
  `overlayPolicy.grubDefault` is a menu entry
  title that carries a kernel release but mentions none of the kernels the build installs,
  instead of building an image whose GRUB silently ignores it. Numeric values, `saved`
  and titles without a release (such as `Ubuntu`) are not checked, nor are builds whose
  installed kernel packages have no readable release in their names, nor rpm-based
  images.
- **Added**: overlay mode can start from an **Ubuntu installer ISO** and write an
  ISO. Set `baseline.source.format: iso` (with `target.imageType: iso`) and give the
  ISO as `path` or `url`; `sha256` is required for a `url` and optional for a `path`,
  and is always verified when given. The
  ISO's root filesystem layers are mounted read-only, the usual overlay steps run on
  them, and what they change becomes one more squashfs layer. The requested packages
  and their dependencies are added to the ISO's package pool, which the build signs
  with a one-time key, and `install-sources.yaml`, `autoinstall.yaml` and
  `md5sum.txt` are updated so the installer installs the kernel and packages offline
  from the media. The output ISO keeps the original's hybrid boot setup (CD and USB)
  and is written to `<image.name>-<version>.iso`, with the SBOM sidecars beside it.
  `overlayPolicy.iso.layerName` names the added layer (default `ict`);
  `overlayPolicy.iso.source` picks the installer source to build on (default: the
  ISO's default source); the output ISO's installer offers only the overlay's own
  source, since the ISO's other sources carry none of the overlay;
  `overlayPolicy.replaceKernel` removes the stock kernel from the installed system.
  Ubuntu only, validated on 24.04.5, 26.04 and 26.04.1 desktop and live-server (a baseline that has no `/autoinstall.yaml`
  gets an interactive server installer with the overlay's source preselected; a baseline
  that has one, such as an unattended ISO, keeps all its settings and stays unattended,
  with the overlay's source, kernel and packages set in it). `disk.maxSize` and
  `replaceKernel.enableExtraModules` are rejected for an ISO, and so is
  `systemConfig.dkms.enabled` (DKMS modules are not built in the ISO flow;
  `validate` fails with a message). A `url` ISO baseline requires
  `baseline.source.sha256`, because the build runs the ISO's own programs as root
  and a downloaded ISO must be authenticated first. `allowDowngrade` is
  supported: the downgraded packages are installed in the overlay layer, because
  the installer cannot downgrade. The downgraded packages are not held, so a later
  `apt upgrade` on an installed system with a network repository can undo the
  downgrade; hold them yourself (`apt-mark hold`) if that matters. Before the ISO is written, a **Verify Package Pool**
  stage simulates the installer's offline install of the pins in a scratch root, so a
  package set that cannot be installed fails the build and names the packages. The
  stage also compares the packages and versions apt would install with the approved
  plan, and fails the build if apt would install an unplanned package or another
  version, or remove a package. When the ISO keeps its own `autoinstall.yaml`, the
  check installs that file's packages first, in its order, and allows what they pull
  in even when the plan does not name it; a planned package must still come at its
  planned version. The ISO and its SBOM sidecars are published only after the build's
  mounts are released: a build that fails at the end leaves an earlier ISO of the same
  name and version in the build directory as it was. A layer file name the baseline
  ISO already has is refused; set another `overlayPolicy.iso.layerName`.
  `--inspect` is ignored with a warning. The build needs root and
  `xorriso`, `mksquashfs`, `gpg` and `dpkg-deb`. See the
  [ISO baselines](architecture/image-composer-tool-templates.md#iso-baselines) and
  the [ADR](../architecture-decision-record/adr-overlay-iso.md).
- **Added**: `packageRepositories[].downloads` supplies developmental packages that
  are in no apt repository. Each entry is an https `.deb` (or an archive of `.deb`
  files) with a required `sha256`, and optionally `tokenEnv` (a bearer token read from
  the environment; run `sudo -E`), `headers` and `caCert` (one extra trusted CA for
  that download). The files form a local repository, so dependency resolution, the
  SBOM and, for an ISO overlay, the pool treat them like any other package. Deb
  repositories only. See [`packageRepositories[].downloads`](architecture/image-composer-tool-templates.md#packagerepositoriesdownloads).
- **Added**: overlay builds accept `systemConfig.additionalFiles[].download`, which
  fetches a file at build time with the same `url`, `sha256`, `tokenEnv`, `headers`
  and `caCert` fields. `unpack` (`path`, `stripComponents`) extracts a `.tar`,
  `.tar.gz` or `.tgz` download into the directory `final`; names that leave the
  destination, hard links, device nodes and links that point outside it fail the
  build. The destination follows the image's own symlinks (`/lib` on Ubuntu) without
  leaving the image root; local overlay `additionalFiles` entries now resolve their
  destination the same way, so a template that writes to `/lib/...` works in overlay
  mode as it does in raw mode. Create-mode builds reject `download`. A download is cut off at 8 GiB, an archive
  may expand to 8 GiB in all, and Ctrl-C stops it. Header values and URL queries are
  hidden in `resolve` output and are not written into the template of an ISO.
  `--replace-additional-file` for such an entry uses the host file instead of the
  download.
- **Removed**: the Web UI and its `serve` command are no longer part of this repository. The UI now lives in its own repository, which builds against this one. Build images with the CLI (`image-composer-tool build`), or in a container with `scripts/build-in-container.sh` (see the [CLI Quick Start (Docker)](./get-started/cli-docker-quick-start.md)).
- **Changed**: the unattended ISO templates under `image-templates/` (Ubuntu 24.04 and 26.04 EdgePack, EdgePack Server, EdgePack standard-only and minimal) now set `disk.selectionPolicy.requireEmpty: false`. The installer also considers disks that already have partitions, so a machine that already has an OS can be reinstalled without wiping the disk first. It still picks the largest non-removable disk, and **everything on the selected disk is erased without confirmation**. Set `requireEmpty: true` in your template to install only onto blank disks. The `image.version` of each of these templates is bumped.
- **Changed**: the Ubuntu 24.04 and 26.04 Edge Pack ISO templates (`*-edgepack-unattended-iso.yml`, `*-edgepack-server-unattended-iso.yml`) now install the Intel Edge Pack 2026.3 packages from the public repository `https://apt.repos.intel.com/edgepack` (`stable` component, pinned at priority 1001, signed with the Intel Software Development Products key `E9BF0AFC46D6E8B7DA5882F1BAC6F0C353D04109`), add the Intel graphics PPA snapshot, pin the kernel to 7.0.0-42, and install the live installer from new `initrd/` templates with the same kernel. They also add `libc6-dev`, `intel-edge-tsn`, `intel-edge-ipu`, `thermald` and `upower`, and force NetworkManager as the netplan renderer. The four Edge Pack raw templates (`*-edgepack-raw.yml`, `*-edgepack-server-raw.yml`) get the same repository pin, PPA snapshot, kernel and packages. The Ubuntu 24.04 standard-only ISO template moves to the same PPA snapshot. The unused `intel-edge-base-realtime` comments are removed from every Edge Pack template.
- **Added**: Ubuntu 26.04 is now a supported build host, alongside Ubuntu 24.04. The `Ubuntu 26.04 Host` workflow runs on every pull request and merge, plus weekly, on a 26.04 runner: it runs the host-sensitive unit tests and builds the minimal raw image of Ubuntu 26.04, Ubuntu 24.04, Debian 13 and eLxr 12. It was previously experimental and did not run on pull requests. `scripts/install-ict.sh` and the Debian package install test already cover 26.04.
- **Added**: `scripts/install-ict.sh` installs the ICT Debian package and the host tools a build uses on Ubuntu and Debian. `--tag TAG` downloads the package and `SHA256SUMS` from the GitHub release of the tag and verifies the checksum before installing; `--deb FILE` installs a package you already have. `--tag` also accepts a package named `image-composer-tool_<version>_amd64.deb`, and `ICT_GITHUB_REPOSITORY=OWNER/REPO` downloads from another repository's release.
- **Added**: `build --replace-additional-file FINAL=FILE` replaces the host file of the `systemConfig.additionalFiles` entry installed at `FINAL` for one build, so an input that changes per build (for example a vendor tarball) can be supplied on the command line without editing the template. It does not add files: it fails if no entry has that `final` path or `FILE` is not an existing regular file. Repeatable.
- **Added**: Fed Aero blueprint templates that compose the OEP Installer blueprints into the Edge Pack ISO images: Handheld, Uncrewed Aerial Vehicle and Mission Sensing Service, each with Docker and with K3s, on Ubuntu 24.04 and 26.04 (`*-fedaero-*-blueprint-{docker,k3s}-unattended-iso.yml`). Each extends the matching Edge Pack ISO template and takes its package list from the OEP Installer's public `edge-ai-libraries` repository, pinned to a commit and checked with `sbomSha256`, so no GitHub token is needed. A first-boot script trusts Intel's root certificates when the build's proxy is under `intel.com`.
- **Added**: pinned downloads in the template. `packageRepositories[].downloads` lists `.deb` files (or archives of them) and, in overlay builds, `systemConfig.additionalFiles[].download` lists files that are fetched at build time from an `https://` URL and must match a `sha256`; an optional `tokenEnv`, `headers` and `caCert` cover private servers, and `unpack` extracts a tar archive into the destination directory. The settings are merged across `extends` layers in the order the layer lists them. Builds fetch both kinds of download, as described below.
- **Added**: `overlayPolicy.allowDowngrade` permits baseline package downgrades
  selected by explicit APT `name_version` requests with
  `packageOperation: additive-and-upgrade`. It defaults to false and does not
  bypass dependency integrity, protected boot packages, or removal policy.
  Unpinned packages and dependencies are not automatically selected for
  downgrade; RPM overlay builds are not supported end-to-end.
- Overlay builds now print a planned package-change report after dependency
  resolution and preflight, before the build begins. It lists resolver-selected
  dependency upgrades along with additions and approved removals; install-time
  cascade removals may differ from the plan and appear in the final statistics.
- **Fixed**: the disk image SBOM reader (`inspect --sbom`, `build --inspect`) now reads only a regular `.json` file directly in `/usr/share/sbom`, with the same rule for every filesystem it supports. A symbolic link, or a file in a subdirectory, can no longer be chosen ahead of the regular manifest, and a name with a space or another unsafe character is not taken. The overlay build applies the same name rule to the manifest it replaces in place, so the SBOM it writes is the one the reader finds.
- **Fixed**: an ISO overlay build now fails when the plan approves packages that `autoinstall.yaml` asks the installer for none of, instead of passing the pool check without simulating anything. Such packages were in the SBOM and missing from the installed system.
- **Fixed**: an ISO overlay with `overlayPolicy.replaceKernel` no longer fails preflight because the ISO's squashfs stack has no GRUB directory. The ISO builder does not regenerate the baseline's GRUB configuration, so the GRUB2 requirement now applies to disk overlays only; the package checks still run for both.
- **Fixed**: an ISO overlay build now stops when a downloaded `.deb` is not the package the plan asks for: its control file names another package, version or architecture. The package index is written from the archive's control file, but the installer is asked for the planned name and version, so a mismatch would leave it unable to find the package or installing another one.
- **Fixed**: an ISO overlay build now stops when the plan installs a package of an architecture other than the ISO's own (and not `all`), such as an `i386` library the resolver pulled in for an `amd64` installer, or one requested as `name:i386`. The installed system is not set up for another architecture, so the installer could not use the package.
- **Fixed**: an ISO overlay build now refuses an output directory (`<workDir>/<provider>/imagebuild/<systemConfig name>`) that, through a link on its way, leads outside the work directory, instead of publishing and replacing files there as root. To keep the output on another disk, set the work directory itself there.
- **Fixed**: overlay builds (disk image and ISO) no longer read or write a special file in the baseline's SBOM directory. A named pipe, socket or device there is not taken as the inherited SBOM, so it cannot block the build or hide a regular SBOM, and the build stops with an error when the place the embedded SBOM is written to exists and is not a regular file or has more than one hard link. An inherited SBOM over 256 MiB, or one whose size changes while it is read, is no longer used as inventory: a warning is logged, the new inventory still replaces it under its own name, and the complete SBOM is built on `baseline.source.sbomPath` when it is valid, otherwise only the delta is embedded in the image and no `.complete.spdx.json` sidecar is published.
- **Fixed**: the Debian package resolver no longer pulls in a lower-priority package when an unversioned dependency is already provided by a selected package from a higher-priority repository. Previously an exact-name match won over `Provides`, so a dependency such as `mesa-va-drivers` pulled in Ubuntu's own `mesa-va-drivers`, whose exact `mesa-libgallium` version then replaced the higher-priority repository's build and made the Ubuntu 26.04 EdgePack images fail to install. Versioned dependencies and providers of equal or lower priority resolve as before.
- **Fixed**: the Debian package resolver now checks every selected package that may supply an alternative of an OR dependency (`a | b`), so the result no longer depends on map order. An OR dependency that is skipped because another alternative is already selected is checked again against the final selection, and resolution fails if that alternative was replaced by a build without it. A package that is replaced while still queued is no longer selected afterwards.
- **Fixed**: raw image builds no longer fail when a package's post-install script builds for `uname -r`, as the Edge Pack 2026.3 `edge-*-dkms` packages do. Inside the build chroot `uname -r` reports the build host's kernel, so those scripts built for the wrong kernel, exited 1, and aborted the install before ICT's own `dkms autoinstall -k <target kernel>` step. While Debian packages are installed, ICT now swaps the image's `/usr/bin/uname` (with `dpkg-divert`) for a temporary wrapper that reports the newest installed kernel (under `/boot`, or `/lib/modules` when `/boot` is still empty) for `uname -r`, and restores the real `uname` when installation finishes. Every other `uname` call is unchanged, and before a kernel is installed `uname -r` still reports the host's. This is a stop-gap; the packages should stop assuming `uname -r` is the target kernel.
- **Fixed**: the ROS 2 Jazzy robotics templates (`ubuntu24-x86_64-robotics-jazzy-iso`, `ubuntu24-x86_64-robotics-jazzy-raw` and `ubuntu24-x86_64-robotics-jazzy-overlay-extends`) no longer stop at dependency resolution with `no candidates found for dependency "libopenvino-2026.5.0"`. The AMR repository now publishes `ros-jazzy-openvino-node` and `ros-jazzy-openvino-wrapper-lib` builds for OpenVINO 2026, whose libraries are in a repository these templates do not configure. Both packages are now pinned to the ECI build for OpenVINO 2025.3.0, the version the templates install.
- Compose OEP Installer blueprints into Ubuntu images with the new `systemConfig.oepInstaller` template section. ICT imports the package list the OEP Installer publishes for a blueprint, installs its Debian packages and apt repositories at build time (checking them against the template's kernel and kernel parameters), and runs `openedge-cli install` for the blueprint on first boot as the template's user. Set `ICT_OEP_INSTALLER_TOKEN` to download from a private GitHub repository.
- Follow an OEP Installer development branch from a template. In `systemConfig.oepInstaller`, only `sbomUrl` and `user` are now required: without `url`, ICT installs the CLI the package list names in its `cli-url` header, verified against its `cli-sha256` header when present; without `modules` or `args`, it uses the list's own; without `sbomSha256`, the list is not verified. A template can point `sbomUrl` at a branch and pick up OEP Installer fixes without changing. The template the image carries records the CLI and digests that were used.
- **Fixed**: Debian overlay planning preserves baseline `Depends`/`Pre-Depends`
  constraints and alternatives. With `packageOperation: additive-and-upgrade`,
  library upgrades that break previously satisfied requirements automatically
  seed affected retained native-architecture baseline packages as internal
  upgrade targets, using the existing `Breaks` repair loop (at most four extra
  resolves). `Requested` is unchanged; `CompatibilityUpgrades` tracks actual
  forced installs. Preflight blocks unresolved newly unsatisfied retained
  dependencies, including unavailable or unchanged candidates and blocking pins.
  Explicit pins are not relaxed; no blanket upgrades, removals or downgrades are
  authorized. RPM baseline reverse-dependency auto-repair is not implemented.
  Upgraded versioned `Provides` and `Multi-Arch` metadata are preserved, and the
  parsed metadata cache version is bumped to re-parse older entries.
  Retained-dependency checks treat `Architecture: all` as the native architecture
  before applying qualifiers and `Multi-Arch` rules, so an unannotated `all`
  replacement cannot hide newly broken foreign-architecture dependencies.
- **Fixed**: Debian overlay dependency audits now ignore apt's changing installed-
  version explanation when comparing a broken dependency across package transactions.
  The comparison still distinguishes different requirements and multiarch package
  instances, avoiding false build failures when an unrelated package upgrade changes
  the version named in `apt-get check` output.
- **Fixed**: Ubuntu `linux-main-modules-*` packages are classified as kernel
  companions, not extra bootable kernel images. Old companions are removable
  only under a valid explicit kernel replacement, preserving the replacement
  dependency-closure keep-set.
- **Changed**: the overlay installer dependency audit compares failure
  descriptors before and after every nonempty install or removal transaction,
  including upgrade-only transactions, ignoring pre-existing failures. Newly
  introduced upgrade-only failures fail closed without cascade removal, even
  with `allowPackageRemoval: true`. Existing explicitly authorized removal
  cascades retain their bounds and protected-package guards.
- **Fixed**: overlay kernel replacement now treats a Debian `name_version`
  request as the canonical package name when its name and version match resolved
  or dependency-closure metadata, avoiding false extra-kernel-image ambiguity.
- **Fixed**: under `packageOperation: additive-and-upgrade`, an exact APT
  `name_version` pin differing from the baseline now enters the install set even
  when older. Preflight rejects it unless `allowDowngrade` is explicitly enabled,
  instead of silently ignoring the pin and later reporting unsatisfied dependencies.
  Matching follows the Debian resolver for omitted epochs and artifact-style
  requests, so these downgrade pins also reach preflight instead of being skipped.
  Pins that compare equal under Debian version rules (for example, `2.12-1` and
  `0:2.12-1`) remain no-ops, preventing an unclassified bootloader reinstall.
- Overlay templates now support `systemConfig.proxy`, reusing the create-mode
  writer for login, APT and systemd settings after build-time configuration
  commands. Add site-specific settings in a local or internal template. Build
  downloads still use the host proxy environment.
- **Fixed**: a `systemConfig.proxy` with only `noProxy` now removes a stale
  ICT-managed APT proxy file from the base image. Other APT files are unchanged.
- **Changed**: platform-enablement templates requiring private repositories are
  maintained in the internal template repository, not the public template catalog.
  The workspace `cbkc-to-overlay-template` skill covers repeatable script migration.
- Provide the GitHub token for OEP Installer files in private repositories from a file. Besides `ICT_OEP_INSTALLER_TOKEN`, ICT now reads the token from the file that `ICT_OEP_INSTALLER_TOKEN_FILE` or the new `oep_installer.token_file` setting in `image-composer-tool.yml` names. A token file also works for builds run under `sudo`, which does not pass the token variable through. Keep the file owned by root with mode 0600; ICT warns when other users can read it.
- Pass the GitHub token for OEP Installer files for a single build with `build --oep-installer-token-file FILE`. It takes precedence over `ICT_OEP_INSTALLER_TOKEN`, `ICT_OEP_INSTALLER_TOKEN_FILE` and `oep_installer.token_file`, so a build can use its own token even when the environment it runs in has another.
- **Fixed**: when a provisioning script fails, the console login prompt and the
  message after login (including SSH) now name the script and the
  `sudo journalctl -u` command that shows its log, until the script succeeds
  (on an image whose `/etc` is not persistent, such as `imageType: img`, only until the next reboot).
- **Added**: the script field `stopOnFailure` (first-boot scripts) keeps a failed
  script from running again at every boot. The notice then tells an administrator
  to fix the problem and run `sudo /usr/libexec/ict-provision-report retry <name>`.
- **Fixed**: the OEP Installer is no longer run again at every boot after it
  fails. The login notice tells an administrator to fix the problem and run
  `sudo /usr/libexec/ict-provision-report retry oep-installer`, or to resume by
  hand and then run `sudo /usr/libexec/ict-provision-report done oep-installer`.
  Templates can show their own hint with the new `recoveryHint` script field.
- **Fixed**: on Ubuntu 26.04, every `sudo` command printed `cannot open sudoers file /run/ict-oep-installer.d` on boots where the OEP Installer's first-boot script had not run yet, such as before it started and after it had succeeded. The image's sudoers file includes a directory in `/run`, which is empty after each boot, and sudo-rs reports a missing included directory as an error, although users with a rule elsewhere can still run `sudo`. A `tmpfiles.d` entry now creates the directory at every boot.
- Build an OS image from the command line in a Docker container, with nothing but Docker installed on the host. Build the ICT container image, then `scripts/build-in-container.sh TEMPLATE OUTPUT_DIR` builds a template you write on the host inside it and copies the OS image and its SBOM into `OUTPUT_DIR/<system-config-name>/`, owned by you. `--mount-point` sets where `OUTPUT_DIR` is mounted inside the container, `--context` mounts a wider directory when the template references files outside its own, and two named volumes keep downloaded packages and the build's work tree for later builds. The container runs privileged with the host's `/dev` mounted, so it is root-equivalent on the host. See the [CLI Quick Start (Docker)](./get-started/cli-docker-quick-start.md).
- **Changed**: a new ICT container image, defined by `build/ict/Dockerfile`, replaces the builder image (`build/builder/Dockerfile`), which only its own CI check used. The new image holds everything needed to build OS images with nothing but Docker on the host: the `image-composer-tool` binary, `live-installer`, `config/`, `image-templates/`, and every program a build runs, all under `/opt/ict` in the same layout as a checkout. The builder image could not complete a build: it had no CA certificates, so HTTPS downloads failed, and it lacked `arch-test`, `qemu-user-static`, and `debian-archive-keyring`, which Ubuntu, eLxr, and Debian builds install when missing and cannot install inside the image. Build the new image with `earthly +ict-image` (named `ict` unless you set `ICT_IMAGE_NAME`), and check that it contains every program ICT may run with `earthly +ict-image-preflight`. The `+builder-image`, `+builder-image-push`, and `+builder-image-preflight` Earthly targets are removed.
- New `systemConfig.bootloader.timeoutSec` template field sets how long GRUB shows its menu before booting the default entry (`GRUB_TIMEOUT`), so a template no longer needs an `/etc/default/grub.d` drop-in for it. It applies to create-mode builds with the `grub` provider; with `systemd-boot` the template is rejected.
- **Fixed**: package downloads no longer time out behind a TLS-inspecting proxy. Such a proxy holds a response's headers until it has fetched and scanned the file, which took 27–36 s for 26–39 MB packages fetched one at a time and longer with the 8 download workers sharing it, so large packages ran out of the 30 s header timeout on every attempt and failed the build. Package downloads now wait up to 5 minutes for the response headers; other HTTP requests keep the 30 s limit. A server that accepts a package request and then never answers now takes up to 15 minutes (3 attempts) to fail instead of about 90 s; one that cannot be reached still fails on the 30 s connection timeout.
- **Fixed**: a package download that a mirror answers with 429, 502, 503 or 504 now gets a longer retry budget instead of failing the build after about 10 s of retries. Such a status means the server, or a gateway in front of it, is shedding load: Launchpad's PPA snapshot host answered 503 for under a minute and failed a 1650-package build on two packages that downloaded fine minutes later. While the latest failure is one of those statuses, a download gets up to 6 attempts, waiting 15 s and doubling up to 2 minutes, plus one second per download worker so parallel retries do not land together (at most about 6½ minutes of waiting with the default 8 workers). A `Retry-After` header is honoured up to that 2-minute limit; a server that asks for longer fails the download at once with the delay it asked for. Every other failure, a 500 or a header timeout included, keeps the previous 3 attempts.

- A new template, `image-templates/ubuntu24/ubuntu24-x86_64-edgepack-standard-only-unattended-iso.yml`, builds an Ubuntu 24.04 unattended ISO that installs only the `intel-edge-base-standard` metapackage, with no Media (FFmpeg/GStreamer) or Manageability add-ons.
- **Fixed**: the Ubuntu 24.04 `ubuntu24-x86_64-edgepack-*` templates now install `xxd`. Without it, `pollinate.service` exited 127 on first boot and `systemctl is-system-running` reported `degraded`.

- A Nova Lake BKC (Best Known Configuration) starter template, `image-templates/ubuntu26/ubuntu26-x86_64-nvl-bkc-overlay-raw.yml`. It is an overlay build: it layers the BKC stack onto an installed Ubuntu 26.04 RAW image rather than building the OS from scratch. The starter adds a single package; the full BKC template replaces it under the same name where it is deployed.

- **Fixed**: `image-composer-tool validate --merged` now fails when a sudo (or passwordless-root) user resolves to no password and no SSH authorized key, instead of validating cleanly and only surfacing the gap deep inside a full build. The four EdgePack unattended-ISO templates (`ubuntu24`/`ubuntu26`, desktop and server) ship `admin.pub` as an intentional placeholder with no real key, so a build against them without `--ssh-authorized-key admin=FILE` now fails at validate time rather than producing an ISO with no way to log in. Both EdgePack server unattended-ISO templates also now pin `systemctl set-default multi-user.target` and drop leftover desktop packages (`firefox`, `language-pack-gnome-en`, `language-pack-gnome-en-base`), so a headless server install stays on a console boot rather than defaulting to `graphical.target` with no display manager to serve it.
- **Fixed**: the Ubuntu 24.04 and 26.04 EdgePack desktop unattended-ISO templates (`ubuntu24-x86_64-edgepack-unattended-iso.yml`, `ubuntu26-x86_64-edgepack-unattended-iso.yml`) built images with no terminal emulator. `ubuntu-desktop-minimal` only *recommends* its terminal (`gnome-terminal` on 24.04, `ptyxis` on 26.04), and ICT does not install recommended packages, so the desktop session had no way to open a shell. The 24.04 template now lists `gnome-terminal` and the 26.04 template lists `ptyxis` explicitly. The server templates are headless and unchanged.
- **Fixed**: the Ubuntu 24.04 and 26.04 EdgePack desktop templates (`edgepack-raw`, `edgepack-unattended-iso`, and on 24.04 also `edgepack-standard-only-unattended-iso`) built images with no working Firefox. Ubuntu's own `firefox` package is only a thin wrapper whose install script runs `snap install firefox`, and it skips that step without an error when snapd is not running, which is always the case in the build chroot. The image therefore had `/usr/bin/firefox` but no browser, no `firefox.desktop` launcher entry, and no snap, and nothing installed Firefox on first boot. The templates now add the Mozilla Team PPA (`ppa.launchpadcontent.net/mozillateam/ppa`, series `noble` or `resolute`), pinned at priority 1001 for the `firefox` package only, so a real `firefox` `.deb` is installed. Other packages still come from the Ubuntu archive. To keep it that way on the running system, ICT now narrows the apt pin it writes into the image for any repository that sets `allowPackages`: only the listed packages (and the names the build-time filter accepts for them, which includes names that start with a listed entry) get the repository's priority, where before the pin covered every package the repository publishes. The repository's other packages stay at apt's default priority. This also applies to other templates that set `allowPackages`, for example the Intel overlay and Debian backports entries, whose other packages no longer get that repository's priority. Images that cannot upgrade from a repository (immutable images and `aptPolicy`) keep the whole-repository pin as before. Repositories whose pin file name would collide (same suite and host, no IDs) now each keep their own file. `image.version` is bumped to `24.04.1` (24.04 raw), `24.04.4` (24.04 desktop ISO), `24.04.1` (24.04 standard-only ISO), `26.04.2` (26.04 raw) and `26.04.5` (26.04 desktop ISO) to mark the changed behavior. The server templates are headless and unchanged.
- **Fixed**: the Ubuntu 26.04 EdgePack desktop templates (`ubuntu26-x86_64-edgepack-raw.yml`, `ubuntu26-x86_64-edgepack-unattended-iso.yml`) left the Mozilla Team PPA configured on the image, and that PPA broke `apt-get update` on the running system. The PPA's `InRelease` is signed with an rsa1024 key, which Ubuntu 26.04's apt rejects (`untrusted public key algorithm: rsa1024`), so any later `apt-get update` exited with status 100. On first boot this stopped the OEP Installer at its first apt step (`intel_lpmd`), so provisioning did not finish and `openedge-cli resume` failed at the same step. Both templates now install Firefox from Mozilla's official repository (`https://packages.mozilla.org/apt`, suite `mozilla`), whose signing key is RSA 2048 and is accepted. It is still pinned at priority 1001 for the `firefox` package only. `image.version` is bumped to `26.04.3` (raw) and `26.04.6` (desktop ISO).
- **Fixed**: the Ubuntu 24.04 templates that took Firefox from the Mozilla Team PPA now take it from Mozilla's official repository (`https://packages.mozilla.org/apt`, suite `mozilla`), as the 26.04 EdgePack desktop templates now do. The PPA's `InRelease` is signed with an rsa1024 key. Ubuntu 24.04's apt (2.8) still accepts that, but it already defines `rsa2048` as its next minimum key size (`APT::Key::Assert-Pubkey-Algo::Next`), so a later apt update would make `apt-get update` fail on every image that keeps the PPA. Changed templates: `ubuntu24-x86_64-edgepack-raw.yml`, `ubuntu24-x86_64-edgepack-unattended-iso.yml`, `ubuntu24-x86_64-edgepack-standard-only-unattended-iso.yml`, `ubuntu24-x86_64-generic-handheld-os-desktop-raw.yml`, `generic-handheld-os-template.yml` and `generic-companion-os-server-template.yml`. The repository is still pinned at priority 1001 for the `firefox` package only; the server template, which installs no Firefox, now also limits it to `firefox` where it used to pin the whole PPA. `image.version` is bumped to `24.04.2` (EdgePack raw), `24.04.5` (EdgePack desktop ISO) and `24.04.2` (EdgePack standard-only ISO).
- **Fixed**: the Ubuntu 24.04 and 26.04 EdgePack server unattended-ISO templates now request DHCP with the NIC's MAC address instead of a machine-id-derived DUID. The installed system's `/etc/machine-id` is generated anew on every install, so netplan/systemd-networkd presented a different DHCP client identifier after each re-flash and a lab DHCP server holding a static reservation for the board gave it a pool address instead of its reserved one. Both templates now seed cloud-init with `additionalfiles/base-platform/network-config` (DHCP on `en*` interfaces with `dhcp-identifier: mac`) via `systemConfig.cloudInit.networkConfigFile`, and install `netplan.io` explicitly. `image.version` is bumped to `24.04.1` and `26.04.1` to mark the changed behavior. The desktop unattended-ISO templates are unchanged.
- **Changed**: the `admin` user in the four EdgePack unattended-ISO templates (`ubuntu24`/`ubuntu26`, desktop and server) is now also a member of the `video`, `render` and `audio` groups, in addition to `sudo`, so the account can use GPU render nodes, display/video devices and audio devices without further setup. Any of these groups missing from the image is created during user setup. `image.version` is bumped to `24.04.1` (24.04 desktop), `24.04.2` (24.04 server) and `26.04.2` (both 26.04 templates) to mark the changed behavior.
- **Changed**: the four EdgePack unattended-ISO templates (`ubuntu24`/`ubuntu26`, desktop and server) now install `acpica-tools` and pin their kernel to `linux-image-7.0.0-38-generic`/`linux-headers-7.0.0-38-generic` instead of `7.0.0-34`. `edge-gfx-dkms` 7.0 detects the kernel's `intel_vsec` API form from the installed headers, so it builds against the `7.0.0-38` kernel. The raw EdgePack templates keep their `7.0.0-34` pin. `image.version` is bumped to `24.04.2` (24.04 desktop), `24.04.3` (24.04 server) and `26.04.3` (both 26.04 templates) to mark the changed behavior.
- **Fixed**: the four EdgePack unattended-ISO templates now set `systemConfig.network.backend: netplan` explicitly. Leaving it unset made ICT also enable `systemd-networkd`, whose unit ships with the base `systemd` package, and it then competed with NetworkManager and cloud-init's netplan output for control of the NIC. DHCP still succeeded and `nmcli` still reported "connected", but routing became inconsistent and outbound connectivity failed. ICT now enables `systemd-networkd` only when a template selects `backend: systemd-networkd`.
- **Fixed**: the four EdgePack unattended-ISO templates now install `iptables`. First-boot provisioning installs Docker as static binaries with no apt dependency resolution of its own, so `dockerd` failed to start (`failed to register "bridge" driver: failed to create NAT chain DOCKER: iptables not found`) on a device provisioned from these templates. `image.version` is bumped to `24.04.3` (24.04 desktop), `24.04.4` (24.04 server) and `26.04.4` (both 26.04 templates) to mark the changed behavior.

- **Fixed**: disk partition offsets in image templates are now validated before a build starts or an installation disk is wiped. Positive offsets are measured from disk start; negative offsets such as `-20GiB` are resolved back from the selected disk's end. This supports layouts such as rootfs ending at `-20GiB`, `/data` spanning `-20GiB` to `-4GiB`, and swap spanning `-4GiB` to `0`. Only the final partition may use `end: "0"`; overlapping, reversed, zero-start, and end-relative offsets beyond the selected disk are rejected. Mixed positive/negative overlap checks occur after disk selection, when its size is known, but before wiping. Policy-based disk selection includes the largest absolute and end-relative offsets plus a 1 MiB margin in its minimum-size check. The same resolver serves raw builds and the ISO live installer; an explicit disk path bypasses selection policy but not the pre-wipe layout check.

4. **Unattended ISO provisioning**

- **Fixed**: the CLI's "Generated Artifacts" summary listed every file in the image build directory. It now lists only the images and SBOMs, using one set of naming rules (`internal/utils/artifact`) that covers every image format the builder emits (`raw`, `img`, `iso`, `qcow2`, `vhd`, `vhdx`, `vmdk`, `vdi`, `tar`, with optional `gz`/`xz`/`zstd` compression) and both SBOM naming conventions (the create-mode manifest and the overlay `.delta.spdx.json` / `.complete.spdx.json` sidecars).

- **Fixed**: `template-dump.yaml` — the resolved template an installer ISO carries, and the copy left in the image build directory — was thousands of lines long because the per-package SBOM metadata (supplier, checksum, licence, URL for every installed package) was folded into it as a `sbomPackageMetadata` block. It is now a plain template. The metadata moved to a `sbom-metadata.yaml` sidecar written beside it, both in the build directory and in the ISO, so the live-installer still emits a full SPDX document for the system it installs. `sbomPackageMetadata` remains a template field, so a build whose input already carries the block inline — a rebuild from a dump written by an earlier release, say — has it moved to the sidecar rather than written back out, and its dump is short too. **An ISO built by an earlier release is unaffected**: the installer reads the sidecar when present and falls back to the template's inline block when it is not.

- **Fixed**: a template's `metadata` block was dropped from its resolved output. The AI-searchable discovery text (`description`, `use_cases`, `keywords`) that most curated templates open with — it is optional, and a number of shipped templates declare none — never reached `resolve --full`, because the template struct had no field for it. It now round-trips through load, merge and marshal. **It still does not inherit**: a child that declares no `metadata` resolves to none rather than adopting its parent's, since the block is read per file for discovery and a child is a different image than its parent describes; a child that declares its own replaces the parent's whole block rather than merging it field by field. Top-level keys are also emitted in the order the curated templates are authored in (`metadata` → `image` → `target` → … → `systemConfig`), where previously `systemConfig` was followed by `packageRepositories` and `metadata` was absent entirely, so a resolved template now reads like a hand-written one.

8. **Overlay builds**

   - `overlayPolicy.allowDowngrade` permits baseline package downgrades
     selected by explicit APT `name_version` requests with
     `packageOperation: additive-and-upgrade`. It defaults to false and does
     not bypass dependency integrity, protected boot packages or removal
     policy. Unpinned packages and dependencies are not selected for
     downgrade automatically.
   - Overlay builds print a planned package-change report after dependency
     resolution and preflight, before the build begins. It lists
     resolver-selected dependency upgrades along with additions and approved
     removals; install-time cascade removals may differ from the plan and
     appear in the final statistics.
   - Overlay templates support `systemConfig.proxy`, written the same way as
     in create mode, after the build-time configuration commands. Add
     site-specific settings in a local or internal template. Build downloads
     still use the host's proxy environment.

9. **New template field**

   - `systemConfig.bootloader.timeoutSec` sets how long GRUB shows its menu
     before booting the default entry (`GRUB_TIMEOUT`), so a template no
     longer needs an `/etc/default/grub.d` drop-in for it. It applies to
     create-mode builds with the `grub` provider; with `systemd-boot` the
     template is rejected.

**Changed**:

*Build, templates and validation*

- Building ICT now requires Go 1.26 or newer.
- Ubuntu 26.04 is now a supported build host, alongside Ubuntu 24.04. CI
  runs the host-sensitive unit tests and builds minimal raw images on an
  Ubuntu 26.04 host for every pull request and merge.
- Every user in a template needs a credential. `systemConfig.users[]` with
  neither a `password` nor an SSH key now fails the build, and
  `image-composer-tool validate --merged` reports it, instead of being created
  with an empty password. The only exception is a user with a
  `startupScript`. A key file that holds only comments does not count as a
  key. Four shipped templates define such a user:
  `ubuntu24-x86_64-minimal-unattended-iso.yml`,
  `generic-handheld-os-template.yml`,
  `generic-companion-os-server-template.yml`, and
  `ubuntu24-x86_64-generic-handheld-os-desktop-raw.yml`, as do the EdgePack
  unattended-ISO templates. For any of them, set `password`, or build with
  `--ssh-authorized-key USER=FILE`.
- `systemConfig.users[].shell`, `home`, and `passwordMaxAge` are now applied;
  previously every account got `/bin/bash` and the default home. `home`
  applies only to accounts the build creates: an account already in the
  image, such as `root`, keeps its home. A `password` that is a crypt(3) hash
  is always set as a hash, even without `hash_algo`. A user with SSH keys but
  no `password` has its password locked, so it can log in only with those
  keys; if it also has sudo access (`sudo: true` or a `sudo` or `wheel`
  group), it gets passwordless sudo, since a locked password cannot answer
  the sudo prompt. `systemConfig.hostname` must be an RFC 1123 host name.
- Disk partition offsets are validated before a build starts or an
  installation disk is wiped. Positive offsets are measured from the start of
  the disk; negative ones, such as `-20GiB`, from the end of the selected
  disk. Only the final partition may use `end: "0"`; overlapping, reversed,
  zero-start, and end-relative offsets beyond the selected disk are rejected.
  Overlaps between positive and negative offsets are checked once the disk
  is selected and its size is known, but before it is wiped. Policy-based
  disk selection counts the largest absolute and end-relative offsets plus a
  1 MiB margin in its minimum-size check. Raw builds and the ISO live
  installer use the same checks; an explicit disk path bypasses the
  selection policy but not the layout check.
- A template's `metadata` block (`description`, `use_cases`, `keywords`) is
  kept in its resolved output, so it reaches `resolve --full`, the Web UI, and
  `template-dump.yaml`. It is still not inherited: a child without
  `metadata` resolves to none, and a child with its own replaces the
  parent's whole block. Resolved templates list their top-level keys in the
  order the shipped templates use (`metadata`, `image`, `target`, …,
  `systemConfig`).
- `template-dump.yaml`, the resolved template an installer ISO carries and
  the copy left in the image build directory, no longer includes the
  per-package SBOM metadata, which made it thousands of lines long. The
  metadata is written to a `sbom-metadata.yaml` file beside it, in the build
  directory and in the ISO, so the live installer still produces a full
  SPDX document. A template that already carries a `sbomPackageMetadata`
  block, such as a dump from an earlier release, has it moved to that file.
  An ISO built by an earlier release is unaffected: the installer falls back
  to the inline block when `sbom-metadata.yaml` is missing.
- The apt pin ICT writes into an image for a repository that sets
  `allowPackages` now covers only the listed packages (and the names the
  build-time filter accepts for them, which includes names that start with a
  listed entry); the repository's other packages stay at apt's default
  priority. Before, the pin covered every package the repository publishes.
  This affects templates such as those using the Intel overlay and Debian
  backports. Images that cannot upgrade from a repository (immutable images
  and `aptPolicy`) keep the whole-repository pin. Repositories whose pin file
  names would collide (same suite and host, no IDs) now each keep their own
  file.
- Immutable Ubuntu and Debian images include apt pins that stop package
  upgrades.
- Build commands get the host's `http_proxy`, `https_proxy`, `ftp_proxy`, and
  `no_proxy` in both lowercase and uppercase when the host sets only one
  spelling, so tools such as `wget` in `systemConfig.configurations`, which
  read only the lowercase form, use the proxy. The build log names the proxy
  variables that are forwarded, never their values.
- The output of a configuration command is logged at DEBUG when it succeeds,
  and logged and appended to the error when it fails.
- The CLI's **Generated Artifacts** summary lists only the images and SBOMs,
  not every file in the image build directory.
- ISO builds pass `-iso-level 3` to xorriso, so additional files larger than
  4 GiB fit on the ISO. Additional files are stored on the ISO in a directory
  per in-image destination, under their source file name, so two files with
  the same name no longer overwrite each other, and a destination that is an
  existing directory (such as `/etc`) receives `/etc/<file name>` as in a
  raw build. ISO prerequisite checks now also cover the ISO template's own
  `additionalFiles`, resolving relative paths as the build does.
- The live installer removes only firmware boot entries labelled exactly
  `ICT` (previously any label containing `ICT`), resolves `/dev/disk/by-*`
  target paths to the kernel device, and uses the architecture's removable
  EFI loader path (`BOOTAA64.EFI` on aarch64).
- The ICT container image (item 2) replaces the builder image
  (`build/builder/Dockerfile`), which could not complete a build. The
  `+builder-image`, `+builder-image-push`, and `+builder-image-preflight`
  Earthly targets are removed.

*Overlay*

- The overlay installer's dependency audit compares failures before and
  after every non-empty install or removal transaction, including
  upgrade-only transactions, ignoring failures that were already there. A
  failure that an upgrade-only transaction introduces fails the build without
  cascade removal, even with `allowPackageRemoval: true`. Explicitly
  authorized removal cascades keep their bounds and protected-package guards.
- Platform-enablement templates that need private repositories are kept in
  the internal template repository, not the public template catalog.

*Templates*

- The shipped unattended ISO templates (the Ubuntu 24.04 and 26.04 EdgePack,
  EdgePack Server, and EdgePack standard-only templates, and
  `ubuntu24-x86_64-minimal-unattended-iso.yml`) now set
  `disk.selectionPolicy.requireEmpty: false`, so a machine that already has
  an OS can be reinstalled without wiping its disk first. The installer still
  picks the largest non-removable disk, and **everything on that disk is
  erased without confirmation**. Set `requireEmpty: true` to install only
  onto blank disks.
- Firefox now comes from Mozilla's repository (`packages.mozilla.org`,
  suite `mozilla`) instead of the Mozilla Team PPA in
  `generic-handheld-os-template.yml`,
  `generic-companion-os-server-template.yml`, and
  `ubuntu24-x86_64-generic-handheld-os-desktop-raw.yml`. The PPA's
  `InRelease` is signed with an rsa1024 key, which Ubuntu 26.04's apt
  rejects and which Ubuntu 24.04's apt already marks as below its next
  minimum key size, so `apt-get update` would fail on images that keep it.
  The repository is pinned at priority 1001 for the `firefox` package only;
  the companion server template, which installs no Firefox, no longer pins
  the whole repository either.
- `generic-handheld-os-template.yml` and
  `generic-companion-os-server-template.yml` are vendored from
  [`edge-node-infrastructure-blueprint`](https://github.com/open-edge-platform/edge-node-infrastructure-blueprint/tree/release-2026.2.0/infrastructure/host-os/ict)
  `release-2026.2.0`. `generic-handheld-os-template.yml` was updated in
  place to that revision: its swap partition grows from 3073MiB to 5121MiB,
  and it installs the 6.18 Intel kernel and media stack from a pinned
  snapshot of the Intel edge overlay (`download.01.org/edge-linux-overlay`)
  instead of the rolling `intel-linux-overlay` suite, so images built from it
  differ from earlier releases. Their `user` account has an empty password:
  set a password, or build with `--ssh-authorized-key user=FILE`.
- The `Edge Node Infrastructure Blueprint BKC` template,
  `ubuntu24-x86_64-minimal-ptl-pv-raw.yml`, is not offered in the Web UI; it
  can still be built from the CLI.

*Security*

- Fed Aero host-OS blueprints. The two generic host-OS templates from [`edge-node-infrastructure-blueprint`](https://github.com/open-edge-platform/edge-node-infrastructure-blueprint/tree/release-2026.2.0/infrastructure/host-os/ict) `release-2026.2.0` are now vendored into `image-templates/ubuntu24/`: `generic-handheld-os-template.yml` (handheld/desktop) and `generic-companion-os-server-template.yml` (companion OS server). Both target Panther Lake on Ubuntu 24.04 and build a `raw` image. Note that `generic-handheld-os-template.yml` was **updated in place** to the `release-2026.2.0` revision — its swap partition grows from 3073MiB to 5121MiB, and it now installs the 6.18 Intel kernel and media stack from a pinned snapshot of the Intel edge overlay (`download.01.org/edge-linux-overlay`) instead of the rolling `intel-linux-overlay` suite, so images built from it differ from earlier releases. Upstream ships `<USERNAME>`/`<PASSWORD>` placeholders in both templates' `users:` block; these are filled with this repo's convention (`user`, empty password, set at deploy time) so the templates validate and build as shipped — set real credentials before deploying.

**Fixed**:

*Security*

- RPM file names from repositories are validated and quoted before they
  reach `rpm`, and `inspect` ignores SBOM files with unsafe names or paths,
  so a crafted file name can no longer inject commands.
- A `packageRepositories` `pkey` URL that returned a truncated file or an
  HTML error page was cached and installed in every later image, which then
  failed `apt-get update` with `NO_PUBKEY` on the device. Key data is now
  checked to be an OpenPGP public key before it is used or cached, and a bad
  cached key is downloaded again. Keyserver `pks/lookup` URLs are cached per
  key ID.

- **Fixed**: a Debian-family build that reused a package cache could install an older version of a package than a build with an empty cache, for example `ca-certificates ...04.1` instead of `...04.2`, so two builds of the same template differed in their SBOMs. After dependency resolution, the cache check compared package names only, so a cached `.deb` for an older version counted as up to date and the resolved version was never downloaded. The check now matches the exact `.deb` file name, which includes the version, and the build uses only the files it resolved. For raw images, the packages installed while bootstrapping the image and the image's local APT repository are now also built from only those resolved files, so a different version of the same package left in the shared cache can no longer be installed.
- **Changed**: when a template that `extends` another, or a user template merged with the OS defaults, lists a package the other already lists, only one entry now survives the merge. An entry pinning a version (`curl_8.5.0-2`) replaces the inherited entry for that package, pinned or not; a bare entry (`curl`) leaves the inherited one in place. Before, both entries survived, and the build silently installed one of them or failed at the package-install step, so pinning a version for a package that a parent template already lists did not reliably take effect. A shipped template is not affected: none lists a package its parent or OS defaults list in another form.

## Version 2026.2

**Release Date**: September 9, 2026

**New**:

- Kernel wildcard now installs a single kernel: a `systemConfig.kernel.packages` entry that uses a glob (for example `linux-image-generic*`) previously matched every `linux-image-generic*` metapackage in the Ubuntu 24 repositories and silently installed several kernels (6.8 GA plus 6.11/6.14/6.17/7.0 HWE tracks) in the same image. The build now installs only the **newest** matched kernel and logs a warning listing every match, so a template using a broad glob still boots with a single, up-to-date kernel; pin an exact metapackage in `systemConfig.kernel.packages` to install a different one. Explicitly listing multiple exact kernel packages is unchanged — the selection only applies to a single glob pattern that resolves to multiple kernels. The behavior applies to the Debian-family providers (Ubuntu, eLxr, Debian 13).

1. **Overlay kernel replacement** (`overlayPolicy.replaceKernel`)

   Overlay builds on a GRUB2 baseline can now **swap the kernel** rather than
   only adding one alongside the baseline's. The functionality depends on the
   following settings:

   - `overlayPolicy.replaceKernel.package: <kernel-package>` installs the named
     kernel (resolved from the configured repositories, and the value may use
     the same glob wildcards — `*`, `?`, `[...]` — as an ordinary `systemConfig`
     package, e.g. `linux-image-*-oem`) and removes the baseline kernel
     **family** — the bootable image plus its meta-package, modules, and headers
     (`linux-image-*`, `linux-image-generic`, `linux-modules-*`,
     `linux-headers-*`; rpm `kernel`/`kernel-core`/`kernel-modules`) — so the
     emitted image ships **only** the new kernel.

   - `replaceKernel.additionalPackages` (a list, same rules as `package`)
     installs further kernel-family packages alongside it — typically the
     matching `linux-headers-*` — following the same resolve/removal path.
   -`replaceKernel.enableExtraModules` (space-separated module names, mirroring
     `systemConfig.kernel.enableExtraModules`) forces driver modules into the
     replacement kernel's regenerated initramfs (`dracut --add-drivers`, or an
     `initramfs-tools` modules-file entry).
   - `replaceKernel.version` is descriptive only, surfaced in the compose API
     summary.

   The removal set is auto-detected from the baseline inventory
   (userspace packages such as `linux-libc-dev`, `linux-tools-common`, and
   rpm `kernel-headers`/`kernel-devel` are kept) and removed as one batch so
   no kernel package is left orphaned.

   The GRUB config is then regenerated so the removed kernel's menu entry is
   dropped and `GRUB_DEFAULT` points at the new kernel (auto-pinned to `"0"`
   unless `overlayPolicy.grubDefault` is set). Only the GRUB **config** on the
   writable root changes — the ESP and the bootloader binary are never touched
   (`grub-install` is never run), preserving the overlay read-only-ESP
   contract; on a Secure Boot baseline the new kernel may be unsigned
   (sign it out of band). `replaceKernel` requires
   `packageOperation: additive-and-upgrade` and, being self-authorizing for its
   kernel-family removals, does **not** require `allowPackageRemoval`; it is a
   hard error — raised at preflight, before any package is installed or
   removed — on a non-GRUB2 baseline (including a UKI baseline).

   See [`image-templates/ubuntu24/ubuntu24-x86_64-overlay-replace-kernel-raw.yml`](https://github.com/open-edge-platform/image-composer-tool/blob/ICT_Release_2026.2/image-templates/ubuntu24/ubuntu24-x86_64-overlay-replace-kernel-raw.yml)
   for an example. This supersedes the previous restriction (see 2026.1)
   that in-place kernel-image replacement was always blocked.

2. **Overlay feature**

   The overlay feature enables composition of a final system image by installing
   additional packages on top of an existing RAW or QCOW2 base image, rather
   than building an image entirely from scratch. It is supported for
   Ubuntu 24.04 and Debian 13 images.

   - **Key benefits**:

     - **Significantly reduced build time:** Composing a full image from scratch
       by listing all packages can take approximately 1.5 hours. Using an existing
       base image and applying only the delta packages reduces composition time
       to approximately 8 minutes.
     - **Upgrade and additive operations only:** Package additions and upgrades
       are supported. Removing packages from the base image is not supported
       in this release.
     - **Root filesystem resize:** The root filesystem is resized to accommodate
       newly installed packages based on user inputs for the maximum allowed root
       filesystem size and maximum disk size.

   - **Base Image Access for Overlay Composition**

     Base images can be accessed through the following methods:

     - **URL:** The base image is fetched directly from a remote location.
     - **Local file path:** The base image is referenced from a directory on
       the host system.

   - **Supported Base Image Types**

     | Base image type | Format |
     | --- | --- |
     | Canonical cloud images | QCOW2 |
     | Existing BKC (Best Known Configuration) images | RAW |
     | ICT-composed images | RAW |

   - **Additional benefits include**:

     - Significantly reduced overall image composition time by eliminating the
       need to resolve and install a full package list from scratch.
     - Simplified template creation by requiring only delta packages instead of a
       comprehensive list of all packages.

   ICT continues to fully support composing minimal images from scratch for all
   POR (Plan of Record) OS distributions.

3. **Post-boot root filesystem (rootfs) resize**

   Support has been added to grow the root filesystem after the first boot on
   the target device. This allows the image to remain at a minimal size during
   distribution and storage, with the filesystem expanding as needed upon boot.

4. **Template extensions: multi-level support**

   ICT now supports multi-level template extensions, enabling modular and
   layered composition of system images.

   **Benefits include**:

   - Cleaner separation of concerns through layered templates.
   - Easier collaboration across teams.
   - Reduced maintenance overhead.
   - Simplified debugging of template configurations.

5. **Debian 13 with custom initrd and graphical desktop environment**

   Debian 13 images can now use a customized initrd, providing greater
   flexibility in early boot configuration. The images can also boot into a
   graphical desktop environment with GDM over X11.

6. **Full Disk Encryption (FDE) for RAW images**

   This release supports selectively encrypting disk partitions in RAW images
   with user-specified passphrases in the user template for encryption and
   decryption. Sealing encryption keys in a TPM is not supported.

7. **Image composition for WSL environments**

   The tool can now compose Ubuntu images compatible with WSL environments.

**Validated hardware**:

- **Target platform**: Panther Lake (PTL)

- **Reference Templates**:

  | Feature | Reference template |
  | --- | --- |
  | Overlay and root filesystem resize | `ubuntu24-x86_64-overlay-raw.yml` in `image-templates/ubuntu24/` |
  | Post-boot root filesystem resize | `ubuntu24-x86_64-minimal-raw-expand-partition.yml` in `image-templates/ubuntu24/` |
  | Template extensions | `ubuntu24-x86_64-extends-example-raw.yml` and `ubuntu24-x86_64-minimal-raw.yml` in `image-templates/ubuntu24/` |
  | Debian 13 custom initrd with overlay | `debian13-x86_64-bb-graphics-raw.yml` and `debian13-x86_64-bb-overlay-initrd-raw.yml` in `image-templates/debian13/` |
  | Debian 13 monolithic robotics | `debian13-x86_64-bb-dracut-raw.yml` in `image-templates/debian13/` |
  | Ubuntu 24 robotics templates | `ubuntu24-x86_64-robotics-hw-overlay-qcow2.yml`, `ubuntu24-x86_64-robotics-jazzy-overlay-extends.yml`, and `ubuntu24-x86_64-robotics-jazzy-iso.yml` in `image-templates/ubuntu24/` |

**Known Issues**:

- **Custom partition layouts with the overlay feature are not supported**:

  The tool does not support user-specified disk partition layouts in the output
  image. The base image partitions are passed through to the RAW or QCOW2 output image.

- **SBOM generation for base images without an embedded SBOM**:

  If the base image does not contain an embedded Software Bill of Materials (SBOM),
  the resulting image generates an SBOM only for the additionally installed
  packages. Packages from the base image are not included in the SBOM output.

## Version 2026.1

**Release Date**: June 17, 2026

**New**:

- Overlay cascade removal of orphaned reverse-dependencies: When `overlayPolicy.allowPackageRemoval` is enabled, a conflict-driven removal that orphans an unrelated baseline package (one that only `Depends:` on the removed package — for example the Debian cloud image's `cloud-initramfs-growroot` depending on `initramfs-tools`) is now resolved automatically instead of failing the build. The post-install dependency audit becomes a bounded cascade: each baseline package that is broken *after* a removal but was whole *before* it is itself removed, transitively, until the package manager's own check (`apt-get check` / `dnf check`) reports the dependency tree is whole again. The package manager's audit is the ground truth, so a dependency that an alternative still satisfies is never mistaken for breakage and nothing is over-removed. The cascade still fails **closed**: if resolving the breakage would require removing a bootloader/kernel-image package or a package the overlay is installing, the build fails. Cascade removals are folded into the preflight report's approved removals, surfaced on `InstallResult.CascadeRemoved`, and reflected in the OVERLAY PACKAGE STATISTICS summary and the complete SBOM. The behavior is entirely gated by the existing `allowPackageRemoval` flag — there is no new schema field, and with the flag off a removal that would orphan another package still fails the build.

- Overlay user provisioning with a baseline-conflict guard: Overlay builds now honor `systemConfig.users`, provisioning each account onto the baseline using the same implementation as create mode (useradd, password/hashing, groups, sudo, startup script). A requested user that **already exists in the baseline image fails the build up front** — before any resize or package install mutates the baseline — because an overlay cannot redefine a baseline account. A user's `startupScript` must reference a path present when users are created (shipped by the baseline or installed by an overlay `packages` entry), not one delivered via `additionalFiles`, which are copied later in the overlay pipeline. `systemConfig.users` is therefore no longer rejected as an unsupported overlay section.

- Robotics image composed from Canonical's cloud image via overlay + extends: the hardware base layers Intel oneAPI, Level Zero, NPU, RealSense DKMS, patched systemd/udev, and the ROS 2 Jazzy child layers OpenVINO, Gazebo Harmonic, and collaborative SLAM. The child inherits the base's baseline, policy, repositories, and disk settings. The overlay is build-verified with a 64 GiB target disk; Debian installation uses size-bounded dependency-ordered batches and retries only failed batches, while repository metadata caches are isolated per concrete package-list URL. The final Jazzy overlay emits a valid QCOW2 artifact. The resize path needs util-linux >= 2.38 because it reads partition start sectors via `lsblk -o PATH,START,TYPE`, with a `parted` fallback.

- Graceful cancellation on Ctrl+C / SIGTERM: interrupting a build (SIGINT or SIGTERM) now triggers cooperative cleanup before the tool exits. Chroot bind mounts (`/proc`, `/sys`, `/dev/{pts,shm}`, `/run`, and the cache-repo bind) are torn down in reverse order, loop devices attached to files under the work directory are detached, and every spawned child process (bash, sudo, mmdebstrap, apt, mksquashfs, losetup, mkfs.*, xorriso, dracut, ukify, sbsign, qemu-img, …) runs in its own process group so a single kill reaches the whole subtree. In-flight HTTPS downloads of DEB/RPM packages and repository metadata (Go-level `net/http` requests) also observe the same cancellation context, so a signal during the download stage aborts within one retry-backoff quantum instead of running to completion. The tool exits with the conventional exit code `130` after user-initiated cancellation. A second signal during cleanup is a hard exit (also `130`) so a wedged umount cannot pin the process forever. Internal deadlines (such as the 2-minute PostProcess cleanup budget) that exceed their limit surface as exit `1` — distinguishable from a user-initiated signal — so operators can tell "aborted by me" from "cleanup timed out". Any residual mount/loop that could not be reaped is logged with detail so the operator knows exactly what to clean up manually. No user-visible flag changes; the behavior is on by default.

- Overlay `additionalFiles` support: Overlay builds now honor `systemConfig.additionalFiles`, copying each host file into the baseline root at its `final` path (mirroring create-mode behavior for the Ubuntu and Debian overlay providers). The copy runs as the **last** build step — after both initramfs and GRUB regeneration — so a prebuilt boot artifact such as a custom `/boot/initrd.img-*` lands after regeneration instead of being overwritten by `update-initramfs`. Files that must instead be *consumed by* regeneration (for example initramfs-tools hooks under `/etc/initramfs-tools/`) still belong in a `systemConfig.configurations` command that runs the generator, which executes earlier in the pipeline. Unlike create mode, overlay does not auto-inject apt source/preferences/GPG files into `additionalFiles` (overlay installs from prepared artifacts, not live apt repositories), so only user-authored entries are copied.

- Overlay kernel command line & GRUB2 regeneration: Overlay builds on a GRUB2 baseline now apply `overlayPolicy.kernelCmdline` (a full-line replacement of `GRUB_CMDLINE_LINUX` in `/etc/default/grub`) and the optional `overlayPolicy.grubDefault` (a full-line replacement of `GRUB_DEFAULT`, to pin the default boot menu entry — e.g. an Ubuntu submenu path for an overlay-added flavored kernel), then regenerate the GRUB configuration with the baseline's native tool (`update-grub` / `grub-mkconfig`) after the initramfs is rebuilt. A kernel added by the overlay gets a boot menu entry automatically. The bootloader binary and the read-only ESP are never modified (`grub-install` is never run); regeneration failures fail the build so no image is emitted; a best-effort warning is logged when a Secure Boot baseline has no signing material. Bootloader- and kernel-image *replacement* remain blocked by overlay preflight.

- Overlay package removal & SBOM sidecars: Overlay builds gain two hardening features. `overlayPolicy.allowPackageRemoval` (default off, and only valid with `packageOperation: additive-and-upgrade`) permits removing a baseline package that an added package conflicts with (for example removing `initramfs-tools` so `dracut` can install); bootloader and bootable-kernel packages are never removed, removals are shown in the OVERLAY PACKAGE STATISTICS summary, and a removal that leaves an unrelated baseline package with an unmet dependency fails the build (later relaxed into a bounded cascade — see the cascade-removal note above). Overlay builds also emit SPDX SBOM sidecars next to the image: a **delta** SBOM (`<image>-<version>.delta.spdx.json`, always written) listing the overlay-contributed packages, and — when a base SBOM is available (an inherited `/usr/share/sbom` inventory or an external `baseline.source.sbomPath`) — a **complete** SBOM (`<image>-<version>.complete.spdx.json`) with the full baseline+overlay inventory. The initramfs generator is selected by what the baseline actually ships (dracut vs update-initramfs) rather than by package-manager family. Unsupported `systemConfig` sections in an overlay template (`hostname`, `network`, `initramfs`, `kernel`, `immutability`, `fde`, `bootloader`) now fail the build up front instead of being silently ignored, and overlay builds no longer inherit the create-mode OS default configuration (disk size/partitions, bootloader, kernel, and base packages come from the baseline image).

- Overlay `additionalFiles.stage` marker & inspection CLI change: A new per-file `additionalFiles.stage` field controls WHEN an overlay copies a file relative to boot/initramfs regeneration. The default (`stage: ""`, or omitted) keeps the historical behavior — the file is copied at the end of the build, after regeneration. Set `stage: pre-initramfs` to copy the file BEFORE initramfs/boot regeneration so the generator can consume it (e.g. a dracut module or an initramfs-tools hook that must be baked into the initramfs). The marker is overlay-only; create-mode builds ignore it. Separately, the overlay `--inspect` flag now defaults **off** (it previously defaulted on): when set, the post-build inspection report is written to a `<image>-<version>.inspect.txt` sidecar in the build artifacts directory instead of the console, and when unset nothing is written. The now-redundant `--no-inspect` flag has been removed — inspection is off by default, so scripts that passed `--no-inspect` to disable it should simply drop the flag.

- Overlay emits every build-mode output format: Overlay builds now honor `disk.artifacts` the same way create-mode builds do, so requesting `qcow2`, `vhd`, `vhdx`, `vmdk`, `vdi`, or `tar` (with optional compression) produces those formats instead of silently emitting only a `.raw` file. The overlay always assembles a RAW image internally, then converts it to the requested formats after the post-build RAW inspection; a template whose `disk.artifacts` omits `raw` deletes the intermediate RAW during conversion, and a build with `disk.artifacts` empty or listing only `raw` is unchanged (plain RAW, no conversion step).

- Build from scratch with `--no-cache`: The `build` command now accepts a `--no-cache` flag that runs the build in fresh, unique cache and workspace directories (ignoring any existing caches) and removes them once the build finishes. The final image is copied into the configured `work_dir` beforehand. `--no-cache` cannot be combined with `--cache-dir` or `--work-dir`.

- Template `extends` inheritance: User templates now accept an optional `extends:` field pointing at a parent template. The parent is resolved relative to the child's directory, and the chain (root → intermediate levels → leaf, up to 4 recommended levels) is folded together before OS defaults are applied — using the same per-section merge rules the two-layer user↔default merge already uses (packages additive+deduped, users merged by `name`, `additionalFiles` merged by `final` path, `disk` replaced wholesale, `kernel`/`bootloader`/`network` per-field, and so on). Cycle detection, target-match enforcement, path-containment guards, and symlink rejection all apply, and the resolved chain is logged at info level during builds. Use `image-composer-tool resolve TEMPLATE.yml` to inspect the chain-merged result before building. See [Template Extends (Inheritance)](./architecture/image-composer-tool-templates.md#template-extends-inheritance) for the full reference.

- `resolve` subcommand for template debugging: A new `image-composer-tool resolve <template.yml>` command prints the merged image template as YAML to stdout, so contributors can see exactly what the tool sees before running a build. By default the extends chain is folded without OS defaults; passing `--full` additionally merges the OS defaults, producing the exact template that would be built. Sensitive fields (user passwords, hash algorithms, and secure boot key/cert/cer paths) are always redacted in the output, and the merged view is computed on demand and never cached.

- ARM64/aarch64 cross-architecture image builds: Ubuntu 24, eLxR 12, and AZL3 images can now be composed on an x86_64 host targeting ARM64. The builder validates host-side prerequisites (arch-test, qemu-user-static), normalizes architectures for `mmdebstrap` and `dpkg`, and forces a host-side ukify execution when the host and target architectures differ.

- Ubuntu 24 ARM64 bootable server image: Added a user template and supporting configuration to produce a bootable Ubuntu 24 `aarch64` server image.

- Ubuntu 26.04 LTS (Resolute Raccoon) support: New OS target and associated configuration for Ubuntu 26.04.

- eLxR Edge 26.04 / eLxR 13 support: New OS provider, image configuration, and user templates for eLxR 13 (elxr-edge-26.04) raw image builds.

- Debian 13 user templates: New raw image template and Desktop Virtualization (IDV) ISO installer template for Debian 13.

- ROS 2 Jazzy robotics templates: New AMR raw image template and a companion ISO installer template for ROS 2 Jazzy edge robotics platforms.

- PTL PV attended and unattended ISO templates: New attended and unattended ISO installer templates for PTL (Platform Validation Toolkit) PV (Para-Virtual) configurations including cloud-init example configuration files.

- Unattended ISO installer with policy-based target disk selection: `live-installer` now supports fully automatic installation using a `selectionPolicy` block in the disk template section. Supported strategies: first, largest, fastest (prefers NVMe over SSD over HDD), and largest-free (selects the disk with the most unallocated span). Removable and externally attached disks are excluded by default and can be included explicitly with `excludeRemovable: false`.

- Declarative network configuration in image templates: A new `systemConfig.network` section defines network interfaces at image composition time. It supports `systemd-networkd` and `netplan` backends, configures DHCP, static IP/CIDR addresses, default gateways (via routes), and DNS nameservers per interface.

- Network configuration view in attended ISO installer: The attended (interactive) ISO installer now includes a "Configure Network" step that allows selecting an interface and entering DHCP or static IP/gateway/DNS settings before installation.

- Local package repository population via `packageRepositories` section: The `packageRepositories` schema now accepts a package list whose entries are HTTPS URLs (downloaded at build time) or local file/directory paths (copied). Archives (.tar, .tar.gz, .tgz, .zip) are extracted for their .deb/.rpm payloads. The `path` field is optional when `packages` is set. A temporary directory is auto-created and cleaned up. An optional `insecureSkipVerify` flag allows skipping TLS certificate verification for downloads from environments with self-signed certificates.

- Repository metadata caching for DEB and RPM repositories: DEB Packages.gz metadata is now cached by SHA-256 checksum (`packages.parsed.json`) under `cache_dir/` and reused on rebuilds. RPM `primary.xml` metadata and `primary.location.json` are cached under `cache_dir/rpm-metadata/`. Debian repository GPG keys are cached in `cache_dir/gpg-keys/`. Repository file-existence check results and package-list URLs are cached in-process per run to eliminate redundant HEAD requests.

- DKMS module installation: Package resolution now uses a target-name-aware candidate filter (`filterCandidatesByPriorityWithTarget`) that prefers exact-name matches over Provides virtual package matches, preventing kernel packages that provide a DKMS module name from being selected instead of the actual DKMS package.

**Improved**:

- RPM package cache: `DownloadPackagesComplete` now checks for a valid local cache before contacting the repository. Packages already present are reused and only the missing packages are re-fetched, preserving existing cached files.

- DEB package cache: `DownloadPackages` performs a staleness check against the local `.deb` cache (by name) before downloading. Version-pinned requirements and epoch-prefixed package names are matched correctly.

- Chroot environment package isolation: The chroot-build tool package cache and the initrd package cache are now stored in dedicated subdirectories (`chrootenv/` and `initrd/` respectively) to prevent the stale-cache check from evicting image packages when the two sets do not overlap.

- Chroot cleanup error handling: `CleanupChrootEnv` and `UmountChrootSysfs` now accumulate all cleanup errors rather than short-circuiting on the first failure. All partial errors are surfaced in the returned error.

- Mount rollback on failure: `mountDiskToChroot` and `MountSysfs` now roll back previously mounted paths when a later mount step fails, preventing orphaned bind mounts.

- Loop device cleanup: `LoopSetupDelete` now detects and disables any SWAP partitions on the loop device before calling `losetup -d`, preventing detach failures caused by active swap.

- Loop device error cleanup on creation failure: If loop device creation fails but a partial loop device path is returned, `BuildRawImage` now detaches it immediately rather than leaking the resource.

- Disk partition creation reliability: `createPartitionTable` now retries wipe (`wipefs`) and `sfdisk` commands in separate loops with a 30-second timeout each, verifying via `lsblk/sfdisk` that the expected state is actually reached before proceeding.

- Grub command detection in install root: `getGrubVersion` and `updateGrubConfig` now resolve grub binaries by checking known absolute paths in the install root (`/usr/sbin/`, `/usr/bin/`) before falling back to shell `command -v`. `update-grub` is now also accepted as a valid fallback.

- `apt-get` install with `--no-install-recommends`: DEB package installation in the chroot environment now passes `--no-install-recommends`, reducing unnecessary package pulls.

- sudo suppressed when already root: `GetFullCmdStr` detects when the process is already running as root (`euid == 0`) and omits the redundant inner `sudo` prefix from both chroot and host commands. ICT is launched as root (`sudo -E image-composer-tool build ...`, or the server's `sudo -n ...`), so an inner `sudo` is a root-to-root no-op that only forks an extra process per command; dropping it also avoids permission-escalation errors in CI environments that run as root. When the process is not root the prefix is kept so the per-command sudo model still elevates.

- Partition mount-point path resolution: `resolveInstallRootMountPoint` is now the single canonical function for joining the install root and partition mount points. It handles empty, /-absolute, and relative mount-point strings uniformly.

- Default installer partitioning mode: The attended ISO installer now starts in manual partitioning mode by default; partition template state is cleared when entering manual mode to avoid stale configuration.

- Installer startup scripts hardened: `attendedinstaller` and `unattendedinstaller` shell scripts replaced with `set -euo pipefail`, standardized quote handling, and `[[...]]` conditionals for more robust error propagation.

- Dual GPG key per repo for RPM EMT distro: RPM-based EMT repositories now support a second GPG public key (`pkeys` list), enabling repositories that require two signing keys.

- Boot partition label in EMT-EMF template: Explicit partition labels added to the boot partition.

- `systemd-resolved` enabled at startup for RCD: RCD image builds now enable and start `systemd-resolved` as part of post-install configuration.

- `intel-dlstreamer / OpenVINO` version alignment for RCD: Fixed version mismatch between `intel-dlstreamer` and `openvino` in RCD templates. `intel-dlstreamer` is pinned to 2025.2.0.

- `ukify` lookup paths: `shell.go` now searches additional known installation prefixes for `ukify` so builds on distributions that install it in non-standard locations do not fall back to host-side execution unnecessarily.

- Progress bar terminal output: A trailing newline is now emitted after progress bars finish (`VerifyDEBs`, `VerifyAll`, `FetchPackages`) to prevent the next log line from overwriting the progress bar.

- `CopyDir` empty-source handling: Fixed glob pattern from `/*` to `/.` so that copying an empty source directory does not produce a shell error.

- RPM dependency graph (`PkgName`): `GenerateDot` now uses the `PkgName` field for node names in dependency graphs, producing clean package names instead of raw filenames.

- Network schema validation: IPv4/IPv6 CIDR addresses, gateway addresses, and nameservers in `systemConfig.network` are now validated against typed formats in the JSON schema; DHCP and static addresses cannot be combined on the same interface.

- Debian 13 graphics template ships a desktop terminal and GUI installer: The `debian13-x86_64-bb-graphics-raw.yml` template now adds `gnome-terminal` and `gnome-software` on top of its GNOME desktop stack (`gdm3` + `gnome-session` + `gnome-shell`). Previously the composed desktop had no terminal application in the Activities overview and no graphical way to browse or install packages, because `gnome-shell`/`gnome-session` do not pull those in (only the larger `gnome-core`/`gnome` metapackages do). Both packages merge additively under the template's inherited `additive-and-upgrade` overlay policy; the CLI `apt` is unchanged and already present.

- Image templates grouped by distribution: `image-templates/` is now organized into one subdirectory per `target.dist` (`azl3/`, `debian13/`, `el10/`, `elxr12/`, `elxr13/`, `emt3/`, `ubuntu24/`, `ubuntu26/`) instead of a single flat listing of 60 files. Filenames are unchanged, so `image-templates/ubuntu24-x86_64-minimal-raw.yml` becomes `image-templates/ubuntu24/ubuntu24-x86_64-minimal-raw.yml`. **If you reference a template by path in a script or automation, add the distribution directory.** Templates packaged into the `.deb` under `/usr/share/ict/examples/` gain the same subdirectories. Distribution is the grouping used because an `extends:` chain must be siblings in one directory and must share `os`/`dist`/`arch`/`imageType`, so a distribution directory can never split a valid chain. New guides ship alongside the templates: `image-templates/README.md` (catalog), `COMPOSITION.md` (`extends:` and overlay mode) and `CONVENTIONS.md` (naming), plus a `README.md` per distribution.

- Templates composed with `extends` instead of duplication: Several templates now inherit a base template rather than restating it. `emt3-x86_64-emf-raw.yml` and `emt3-x86_64-dlstreamer.yml` extend `emt3-x86_64-edge-raw.yml`, and `emt3-x86_64-emf-rt-raw.yml` extends `emt3-x86_64-emf-raw.yml`. This removes a 41-package block that had been copied verbatim into four EMT3 templates. Each derived template was verified with `resolve --full` to produce the same functional fields as before. Note that because package lists are a union with no removal syntax, a derived template also installs its parent's packages. And because the three EMT3 templates now inherit `emt3-x86_64-edge-raw.yml`, they also inherit its three sample repositories (`company-internal`, `dev-tools`, `intel-openvino`), so `emf-raw` and `emf-rt-raw` resolve to three repositories where they previously declared none and `dlstreamer` resolves to six rather than three. Those entries are inert — their URLs are the literal placeholder `<URL>`, which `rpmutils` skips before fetching, and EMT3 is RPM-based so apt-source generation never runs for it — so the built image is unchanged. Each of the three templates notes this in its header.

**Fixed**:

- `fix(debian13)`: drop stale kernel version pins from Debian 13 OS defaults: Debian 13 repositories no longer provide kernel version `6.12.74`, so inherited ISO, initrd, and raw configurations (x86_64 and aarch64) failed during package resolution. Removing the pin lets each architecture's kernel metapackage — `linux-image-amd64` on x86_64 and `linux-image-arm64` on aarch64 — select the current repository kernel.

- Templates in subdirectories are now discovered: template scanning walked only the top level of the templates directory and skipped subdirectories, which would have hidden every template from the AI/RAG index and the web UI template list once templates were grouped into per-distribution directories. The scan is now recursive, as are the `image-composer-*` Copilot skill scripts.

- `elxr-cloud-amd64.yml` additional files were silently dropped: the template referenced `files/etc/...` while the files ship in `elxr-cloud-amd64/files/etc/...`, so all four `additionalFiles` entries failed to resolve and were skipped with a warning rather than being copied into the image.

- Drifted RealSense apt pin in the robotics raw template: `ubuntu24-x86_64-robotics-jazzy-raw.yml` pinned `librealsense2` where its ISO counterpart pinned `librealsense2*`, leaving the RealSense sub-packages unpinned in raw images. Both templates now use the glob.

- `fix(config)`: drop stale `kernel.version` pin from the ubuntu24 OS defaults: ubuntu24 builds failed in pre-processing with `kernel version mismatch: requires kernel version "6.17", but available versions are: [6.8.0-31.31 7.0.0-28.28~24.04.1]`. Four default configs under `config/osv/ubuntu/ubuntu24/imageconfigs/defaultconfigs/` pinned `kernel.version: "6.17"` alongside the rolling metapackage `linux-image-generic-hwe-24.04`, and Ubuntu noble no longer ships 6.17. Any template without its own `kernel.version` inherited the stale pin, so `ubuntu24-x86_64-minimal-initrd.yml` and `ubuntu24-x86_64-dkms-demo.yml` failed even though the templates themselves were already clean. #765 removed this antipattern from the 12 affected user templates but did not cover the OS defaults, which is why the failure recurred; `image-templates/robotics-demo-ubuntu24-x86_64.yml` was also missed there and is fixed here. Dropping the pin lets `apt` resolve whatever the metapackage currently points to — no pin, nothing to go stale. Templates that pin a concrete kernel package (for example `linux-image-6.11.0-17-generic`, `linux-image-6.12-intel`) are unaffected.

- `fix(ubuntu)`: `AllowPackages` not propagated to debutils.Repository (#480): The `allowPackages` list in user-provided package repository configuration was silently dropped instead of being passed through to the DEB package resolver.

- `fix(inspect)`: ext4 filesystem misdetection in image inspect (#484): The image inspect command was incorrectly classifying some ext4 partitions as a different filesystem type.

- Fixes for error logs when building UKI (#485): Spurious or incorrect error log entries emitted during UKI image construction were corrected.

- `fix(templates)`: pin intel-dlstreamer to 2025.2.0 (#492): `intel-dlstreamer` in `eLxR/RCD` templates was not version-pinned, causing uncontrolled version updates.

- `fix(templates)`: kernel version metadata 6.14 → 6.17 (#494): Template metadata version field for Ubuntu 24 kernels corrected to match the actual installed kernel series.

- `fix(templates)`: pin ubuntu24 edge kernel to noble GA (6.8) (#761): The `ubuntu24-x86_64-edge-raw` and `ubuntu24-aarch64-edge-raw` templates pinned `kernel.version: 6.17` with `linux-image-generic-hwe-24.04`, a combination Ubuntu noble no longer ships — only `6.8.0-31.31` (GA) and `7.0.0-28.28~24.04.1` (HWE-edge) are available. Pin the kernel to the noble GA combination (`6.8` + `linux-image-generic`) so the `build-ubuntu24-immutable` CI job can complete.

- `fix(templates)`: drop stale `kernel.version` pin across ubuntu24 metapackage templates (#765): Every ubuntu24 template that combined a `kernel.version` string with a rolling metapackage (`linux-image-generic-hwe-24.04`, `linux-image-generic`, `linux-image-generic*`) was one HWE roll away from the same class of CI break that #494, #669, and #761 fixed. Drop the `kernel.version` line from those templates so `apt` resolves whatever the metapackage currently points to — no pin, nothing to go stale. Templates with an intentionally-pinned concrete kernel package (e.g. `linux-image-6.11.0-17-generic` in `ubuntu24-server-cloud-amd64.yml`) are unaffected.

- RPM DOT file naming bug (#538): `GenerateDot` used the raw filename (e.g., `glibc-2.38-16.azl3.x86_64.rpm`) as a node label instead of the canonical package name (`glibc`), producing incorrect dependency graphs.

- Swap partition cleanup before loop device detach (#568): Building images that include a swap partition would fail at teardown because the loop device was busy. The swap partition is now detected and disabled with `swapoff` before `losetup -d`.

- Ubuntu 24 ARM64 minimal raw template boot partition type: The `xbootldr` partition in `ubuntu24-aarch64-minimal-raw.yml` had an incorrect `fsType: vfat`. It is now corrected to `ext4`.

- Local DEB repo path in chroot: `initDebLocalRepoWithinInstallRoot` used an incorrect path separator for the `/cdrom/cache-repo` mount point inside the chroot, causing package installation failures.

- Deferred cleanup of local DEB repo: De-initialization of the local Debian repository inside the install root is now performed via a defer statement, ensuring cleanup happens even when package installation fails midway.

- `fix(scripts)`: remove Intel-internal proxy from repository configuration (#561): An Intel-internal proxy URL was hardcoded in repository configuration, causing failures in external environments.

**Known Issues**:

- Unattended ISO installer is a first-pass implementation: The unattended installer (`ubuntu24-x86_64-minimal-unattended-iso.yml`) does not yet support all advanced partition layouts (e.g., `LVM`, `LUKS`). Complex partition schemes must use the attended installer or a custom startup script.

- ARM64 cross-architecture builds require host tools: Builds targeting aarch64 from an `x86_64` host require arch-test and qemu-user-static installed on the build host. The builder will detect and report missing dependencies but does not install them automatically.

- Loop devices not destroyed when image building is terminated abruptly: When the image build process is terminated abruptly using `ctrl-C`, loop devices created just prior to `ctrl-C` are not removed automatically. The loop devices must be manually removed by the user.

## Version 1.0

**Release Date**: December 12, 2025

**Features**:

- Support for building OS images with Intel® specific OOT Kernel packages.
- Support for building Wind River eLxr 12 images.
- Support for adding multiple Debian package repositories, e.g., Intel® and OSV.
- Ability to set priority for repositories to manage conflicts.
- Ability to prioritize specific packages to manage conflicts.
- Caching for consistent and faster composition.
- Debian repository GPG keys are now cached in `cache_dir/gpg-keys` and reused on rebuilds to avoid re-downloading.
- RPM repository metadata is now cached in `cache_dir/rpm-metadata` and reused on rebuilds to avoid network fetches.
- Native support for Debian and RPM based distributions.
- Support for building immutable OS images with DM-Verity and read-only file
  system support.
- Generation of signed OS images using provided keys for Secure Boot.
- Support for Unified Kernel Image (UKI) with systemd over UEFI BIOS or
  Legacy BIOS.
- Verbose and filtered logging based on severity to provide easy troubleshooting.
- User-defined OS image configuration.
- Seamless support for AI software stacks -
  [Edge AI Libraries](https://docs.openedgeplatform.intel.com/2025.2/ai-libraries.html)
  in user space of the OS distribution.
- Support for composing the OS images to include ECG Sample Apps.

**Known Issues/Opens**:

- Installation from ISO images on NVMe SSD and via USB is not functional on
  RPL platforms.
- Face Detection and Recognition application output video is not
  displayed locally.
- Support for building Ubuntu OS images is being considered.
