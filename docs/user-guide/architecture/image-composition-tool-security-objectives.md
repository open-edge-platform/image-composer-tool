# ICT Tool Security Objectives

The ICT tool enables you to build minimal, verifiable, and secure
operating system images so you can reduce the attack surface of images and
simplify the adoption of modern boot mechanisms. The tool lets you encrypt
partitions, use dm-verity for root protection, and support Secure Boot.

## 1. Reduced Attack Surface

The ICT tool allows customization, enabling the inclusion of only
necessary kernel features and executables, reducing the overall attack surface
as defined by the user.

## 2. Secure Image Generation

To generate secure images, the tool optionally supports the following:

* Cryptographic signing of the boot chain (kernel, initial RAM disk, kernel
  command line) for Secure Boot, ensuring integrity and authenticity.
* Protect the root filesystem with dm-verity, making offline attacks
  more difficult.
* Generate a Software Bill of Materials (SBOM) for each image, providing
  transparency for its components in SPDX format which can be used with tools
  like `gradle` and `Maven`

## 3. Support for Modern Boot Mechanisms

The tool simplifies the adoption of Unified Kernel Image (UKI), a modern boot
mechanism, potentially improving edge node security by supporting secure boot.

## 4. Partition Customization

The ICT tool allows you to customize the partition layout,
including optionally encrypting root partitions, customizing partition sizes,
and adding partitions for security.

## 5. Running ICT in a Container

The ICT container image runs builds privileged, with the host's `/dev` mounted,
because building an OS image creates loop devices, mounts filesystems, and
chroots into them. The container is therefore root-equivalent on the host. The
image does not store the proxy settings of the host that built it; the proxy
comes from the environment each time the container starts.

`scripts/build-in-container.sh` runs command-line builds in the same
privileged container. It mounts the template's directory read-only and copies
only the build's outputs back to the host, owned by the invoking user.

## 6. Deployed-System Provisioning

The provisioning settings applied during installation
(`systemConfig.users[].sshAuthorizedKeys`, `proxy`, `provisioning`,
`cloudInit`, `aptPolicy`) are designed so template input cannot escape the
image or corrupt generated configuration:

* Files the provisioning step generates (proxy settings, SSH keys, systemd
  units, cloud-init datasource, APT policy) are written into the image through
  an `os.Root` handle, so a symlink in the image (for example a home directory
  pointing at a host path) cannot redirect a write outside the image root.
  SSH key destinations (home, `.ssh`, `authorized_keys`) must not be symlinks
  at all. Script and cloud-init host files are placed by the general
  `additionalFiles` copy, which is not confined this way; like every other
  additional file, they trust the destination path inside the image.
* Script destinations that collide with generated files, or with each other,
  are rejected so a script's payload is never silently replaced.
* Host files referenced by these sections (scripts, cloud-init seed files, SSH
  key files) must be regular files, and symlinks are rejected when the template
  is loaded. This does not extend to the general `additionalFiles` entries,
  whose source files are checked with `os.Stat` and so follow symlinks.
* Proxy URLs, `noProxy`, script names and paths, and user `shell`/`home` are
  validated before they reach generated files or commands. Quotes, whitespace,
  line breaks, `..` traversal, and other values that could break out of a line
  or path are rejected. SSH key entries must each be a single line.
* SSH keys are installed with the ownership and modes sshd's `StrictModes`
  requires (`~/.ssh` `0700`, `authorized_keys` `0600`). Only public keys are
  accepted: each line must be an OpenSSH public key, so a private key file
  passed by mistake is rejected, and validation errors never echo key content.
* Proxy URLs with embedded credentials, query strings, or fragments are rejected, because the proxy is
  written to world-readable files and to the template carried on the ISO.
  Repository and package URLs in the composition manifest have credentials,
  query strings, and fragments removed.
* A user with sudo access (`sudo: true`, or membership of the `sudo` or `wheel`
  group) and no password is never left with an empty one. With
  SSH keys, the password is locked and the user gets passwordless sudo, limited
  to that user and written to `/etc/sudoers.d/90-ict-key-only-admins` (mode
  0440); without keys, the build stops before the account is created.
* The APT upgrade policy limits which repositories can replace installed
  packages. The distribution's security updates stay enabled unless the image
  is immutable.
* A `password` value that is already a crypt(3) hash is always set as a hash,
  so a pre-hashed password can never become the literal login password.
* OEP Installer files are verified against a SHA-256 digest when one is
  given: `sbomSha256` for the output, and `sha256` or the output's `cli-sha256`
  header for the CLI. A template may leave them out to follow a development
  branch; ICT then downloads the files unverified over HTTPS, warns in the
  build log, and records the digests of what it downloaded in the template the
  image carries. Release templates should pin `sbomUrl` with `sbomSha256`.
* The GitHub token for OEP Installer files in private repositories is read at
  build time from `ICT_OEP_INSTALLER_TOKEN`, or from a file that
  `build --oep-installer-token-file`, `ICT_OEP_INSTALLER_TOKEN_FILE` or the
  global configuration's `oep_installer.token_file` names. The file form keeps the token off command
  lines (a wrapper that starts builds can pass only a path) and out of
  `docker inspect`; ICT warns when other users can read the file. The token is
  sent only to GitHub hosts, is never logged, and is not written to the image
  or to the template carried on the ISO.
* The template carried on the ISO references provisioning inputs through
  their on-ISO copies; build-host paths of scripts, cloud-init files, and SSH
  key files are not included.
* No command was added to the shell allowlist for these features.

## 7. Overlay Package Downgrade Policy

Overlay package downgrades are denied by default. A template may explicitly set
`overlayPolicy.allowDowngrade: true` only with
`packageOperation: additive-and-upgrade`. The planner selects downgrades for
explicitly requested APT `name_version` pins, not automatically for unpinned
packages or dependencies. Downgrades can revert distribution security fixes;
review preflight downgrade actions and the resulting SBOM before deploying older
vendor packages. This policy does not authorize package removal or bypass
dependency integrity checks, bootloader protection, or the explicit
kernel-replacement policy. RPM overlay builds are not supported end-to-end.

## 9. Package and Repository Verification

Packages are verified before they are installed into an image:

* Every RPM is checked against the GPG keys of the repository it was downloaded
  from, including RPMs from local (`path`) repositories, which were previously
  skipped. A repository's `[trusted=yes]` opt-out applies only to RPMs that
  repository served in the current build: a cached RPM it would serve is
  downloaded again rather than trusted.
* A Debian-family repository's `Release` file is verified against its signature
  (`Release.gpg`, or the signature inside `InRelease`) before it is cached,
  unless the repository is `[trusted=yes]`. When a refresh fails and the build falls back to cached
  metadata, that metadata is verified again first, and the build stops if it no
  longer verifies.
* On Ubuntu and Debian images, the GPG public key a `packageRepositories` entry
  downloads from its `pkey` URL is checked to be an OpenPGP public key (with
  `gpg --show-keys`, when `gpg` is installed) before it is installed in the
  image or cached under `gpg-keys/` in the cache directory. A truncated download or an HTML error page is rejected instead of
  shipping an image whose `apt` cannot verify the repository, and a cached key
  that fails the check is downloaded again.
* File names taken from repositories are not trusted as shell input. RPM file
  names are restricted to the characters RPM package names use, and are quoted
  before they reach `rpm`; `inspect` skips SBOM files whose names or paths
  contain other characters.
* The SBOM files of an overlay build's baseline (disk image or ISO) are handled as
  untrusted input. These checks are about SBOM file handling only; they do not sandbox
  the build, and the baseline's programs still run as root during it. The
  inherited SBOM is taken only from a regular file: symlinks, named pipes, sockets and
  devices in `/usr/share/sbom`, and names with non-printable characters, are skipped, so they cannot block the build or hide
  a regular SBOM. The build stops before copying the embedded SBOM when the path it
  is written to already holds a file that is not a regular file or has more than one hard link.
* Commands run in the chroot or through `sudo` log the names of the proxy
  variables they pass on, never their values, which can carry credentials. The
  output of a configuration command (`systemConfig.configurations`) is logged
  at DEBUG level when it succeeds, and is shown only when it fails.

## 10. ISO Overlay and Pinned Downloads

An ISO overlay changes the package pool of an installer ISO and signs it again, so
the installed system has to trust a key that the build made. The key is an ed25519
key generated per build in a private GPG home under the system temporary
directory. It signs the changed `Release` file once, its public half is written
into the overlay layer as the `Signed-By` of `cdrom.sources` (on Ubuntu 24.04, whose
installer writes its own source without one, as
`/etc/apt/trusted.gpg.d/ict-overlay-iso.asc`), and the private half
is deleted when the build ends. No signing secret is stored, shared or configured.
Anyone who has the ISO has the public key. The private half is removed when the build
ends, so nobody can sign for the pool afterwards, but a build that is killed (SIGKILL) or
whose cleanup fails can leave the key in its `ict-gpg-*` directory under the temporary
directory, where it can still sign for that pool. Remove such directories before a
persistent runner is used again.
The original Canonical key is replaced in the layer, not removed from the ISO.

Content that is not in an apt repository (`packageRepositories[].downloads` and
`systemConfig.additionalFiles[].download`) is pinned by a required SHA-256. A
mismatch fails the build and deletes the file. There is no option to skip
certificate checks for these downloads; a private certificate authority is added
for one download at a time with `caCert`. A bearer token is read from the
environment variable named by `tokenEnv`, sent only as an `Authorization` header,
and never appears in templates, logs or error messages, whose URLs are printed
without their query string. The token and the custom headers go only to the host
the download started at: a redirect to another host drops them, and a redirect to a
URL that is not https is refused. Header names that carry credentials or framing
(`Authorization`, `Host`, `Cookie`, `Content-Length`) cannot be set in `headers`.

Archives of `additionalFiles` downloads are unpacked with each name confined under the destination: absolute
paths, `..`, hard links, device nodes and links that leave the unpacked directory
are refused, and the number of entries and the size of a file are capped. No entry is
written through a link the archive created, and every link is resolved on disk after
extraction, so a chain of links cannot lead out of the directory. The
destination of an overlay additionalFiles entry, local or downloaded, is resolved
with the root-confined resolver, which follows the image's own symlinks but cannot
leave the image root.
These guarantees are those of the `additionalFiles` extraction. The archives of a
repository download (`packageRepositories[].downloads`) are read by a separate importer
that takes only the regular `.deb` files and skips every other member, including
links; it has no whole-tree link validation and no separate size cap per file.
When the final component is itself a symlink (Ubuntu ships some firmware files that
way), the file replaces the link and is never written through it, and
only after its checksum has been verified; an archive is not unpacked through a link.

The ISO overlay adds `dpkg-deb` and `mksquashfs` to the shell
allowlist (`gpg`, `gpgconf`, `xorriso`, `mount` and `umount` were already there).
Mount points and overlayfs options are checked against a strict character set
before they are used. The overlay authenticates the re-signed package pool with a key of its own; it does not
limit what else the installed system trusts, and repositories that are enabled there keep
their own trust settings. Review the template's `downloads` and repositories like
any other source of code that runs as root on the target.
