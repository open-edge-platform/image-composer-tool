# Check the OEP Installer on a Deployed System

An image whose template sets
[`systemConfig.oepInstaller`](../architecture/image-composer-tool-templates.md#systemconfigoepinstaller),
such as the Fed Aero blueprint templates
(`*-fedaero-*-blueprint-{docker,k3s}-unattended-iso.yml`), runs the OEP
Installer (`openedge-cli`) on the device's first boot. This guide shows how to
tell whether that run has finished, where its logs are, how to run it again
after a failure, and how to verify the result.

The device needs a network connection with internet access at its first boot.
How to install an unattended ISO on a device, including the firmware settings
(UEFI mode, Secure Boot off), is in
[Install an ICT-Built ISO on a Device](./install-iso-on-device.md).

Run the commands on the deployed system. `admin` stands for the template's
`systemConfig.oepInstaller.user`, which is `admin` in the shipped templates.

## How the first-boot run works

ICT installs the packages the OEP Installer's package list names when it
builds the image. On first boot, a provisioning unit named
`ict-provision-<NNN>-oep-installer.service` runs as `admin`:

1. `openedge-cli setup`, which saves the CLI as `~/.local/bin/openedge-cli`.
2. `openedge-cli install <modules> <arguments>`, which installs and configures
   the rest of the blueprint. This needs network access.

The unit starts at first boot, after systemd's `network-online.target` and
after the template's other provisioning scripts (in the Fed Aero templates,
`intel-root-ca` and `platform-bootstrap`). `network-online.target` does not
guarantee that the device can reach the internet: if the device has no working
connection (for example it is not connected to Wi-Fi), a script that needs the
network, such as the OEP Installer, which downloads its modules, fails (the
journal shows errors such as `Could not resolve host`).
Connect the device to the network before the first boot, or fix the connection
and run the failed script again (see below).

You can log in while the unit runs. While it runs, `admin` has passwordless
`sudo` through a file in `/run/ict-oep-installer.d/`, which is removed when the
run ends and at every boot.

`openedge-cli` can reboot the system to finish a step: it runs
`shutdown -r +2`, which reboots two minutes later, and waits. That is not a
failure. The unit runs again after the reboot and continues the installation,
so a first boot can take more than one reboot. The installer's
`RERUN 'openedge-cli resume' AFTER SYSTEM IS BACK` message does not apply here:
the unit does that for you.

The warning about the reboot is the standard `shutdown` broadcast to the
terminals of users who are logged in, and new logins are refused until the
reboot. The login prompt and the message after login do not say that the
installer is running or that a reboot is coming, so a user who is not logged
in sees only the reboot itself. Do not power the device off while the unit is `activating`; follow the
run with `journalctl -fu` (see
[Check the logs](#check-the-logs)).

## Check whether the installation has completed

The unit records the result in `/var/lib/image-composer-tool/`:

```bash
s=/var/lib/image-composer-tool
if   [ -e "$s/provisioned/oep-installer" ];         then echo "OEP Installer: completed"
elif [ -e "$s/provisioning-failed/oep-installer" ]; then echo "OEP Installer: failed"
else echo "OEP Installer: not finished yet"
fi
```

> **`imageType: img` images:** `/var/lib/image-composer-tool/` is lost at every
> reboot on these images, so this check says "not finished yet" after a
> reboot even when the installation worked. On these images the installer also
> runs again at every boot. Read the unit's journal instead
> (see [Check the logs](#check-the-logs)).

| State | What you see |
|-------|--------------|
| Completed | `provisioned/oep-installer` exists |
| Failed | `provisioning-failed/oep-installer` exists, and the console login prompt and the message after login (including over SSH) show `Provisioning script "oep-installer" failed` |
| Still running | Neither file exists, and the unit is `activating` |
| Not started | Neither file exists, and the unit is `inactive`: it is waiting for the network or an earlier provisioning script, or an earlier script failed (its own failure notice names it) |

The failure notice is written when the unit fails and is not pushed to open
sessions. The console login prompt shows it the next time the prompt is
displayed (for example after a logout), and the message after login shows it
at each new login, including over SSH. A prompt that is already on screen or a
session that is already logged in, as is likely on a first boot, does not show
it until the user logs out and in again. While the installer runs, check the
state with the commands in this guide instead of waiting for the notice.

To see the unit's state:

```bash
unit=$(basename /etc/systemd/system/ict-provision-*-oep-installer.service)
systemctl status "$unit"
systemctl list-units --all 'ict-provision-*'   # every provisioning script, in run order
```

After a successful run the unit is `active (exited)` until the next reboot. On
later boots it is `inactive`, because it does not start again once it has
completed, so check the `provisioned/oep-installer` file rather than the unit
state.

## Check the logs

The unit's journal has the whole run, including the output of
`openedge-cli`:

```bash
unit=$(basename /etc/systemd/system/ict-provision-*-oep-installer.service)
sudo journalctl -u "$unit"            # every run, across boots
sudo journalctl -u "$unit" -b         # this boot only
sudo journalctl -fu "$unit"           # follow a run in progress
```

`openedge-cli` also keeps its own log, one file per day, in the home directory
of `admin`:

```bash
ls ~admin/.local/open-edge-platform/openedge-cli/*.logs
```

Each run in it starts with a `@@COMMAND` line, and each module the run
installs has a `@@COMP <module>` line followed by `@@OK <module>` or
`@@FAIL <module>`. To find what failed:

```bash
grep -h -E '@@(COMMAND|OK|FAIL)' ~admin/.local/open-edge-platform/openedge-cli/*.logs | tail -n 40
```

The modules and arguments the unit passes to `openedge-cli install` are on its
`ExecStart` line:

```bash
grep '^ExecStart=' /etc/systemd/system/ict-provision-*-oep-installer.service
```

## Run the installer again after a failure

A failed run is not retried at boot, because it can leave a half-finished
installation. Find the cause in the logs and fix it (for example network or
proxy access), then use one of these:

- **Run the unit again** (recommended). It repeats `setup` and `install` with
  the same modules and arguments, as `admin`, with the temporary sudo grant:

  ```bash
  sudo /usr/libexec/ict-provision-report retry oep-installer
  ```

  The command prints the `journalctl` command to follow the run. If the
  installer reboots the system, the unit continues after the reboot.

- **Resume by hand, then record it as done** (only if `admin` has sudo rights
  of its own). Log in as `admin` and resume the last `openedge-cli` command. `sudo -v` first, because `openedge-cli` runs its
  privileged steps with `sudo -n`, which cannot ask for a password:

  ```bash
  sudo -v
  ~/.local/bin/openedge-cli resume
  sudo /usr/libexec/ict-provision-report done oep-installer
  ```

  `done` writes the completion record and removes the failure notice. Run it
  only after the installation has succeeded.

If an earlier provisioning script failed instead, retry that script (its name
is in its notice), for example
`sudo /usr/libexec/ict-provision-report retry platform-bootstrap`. The
OEP Installer unit runs after it once it succeeds, at the next boot.

On an `imageType: img` image, which keeps no state across reboots, a failed
run is simply retried at the next boot.

## Verify a successful installation

1. The completion check above prints `OEP Installer: completed`, and no
   failure notice is shown at login.
2. The last run in the `openedge-cli` log has `@@OK` for every module and no
   `@@FAIL`:

   ```bash
   log=$(ls -t ~admin/.local/open-edge-platform/openedge-cli/*.logs | head -n 1)
   awk '/^@@COMMAND/{run=""} {run=run $0 "\n"} END{printf "%s", run}' "$log" | grep -E '@@(COMMAND|OK|FAIL)'
   ```

3. The temporary sudo grant is gone: `ls /run/ict-oep-installer.d/` lists
   nothing.
4. Optionally, as `admin`, run the installer's own checks with the modules from
   the unit's `ExecStart` line. Modules that are already installed are not
   installed again, and `--validate` checks the installed features:

   ```bash
   sudo -v
   ~/.local/bin/openedge-cli install <modules> <arguments> --validate
   ```

5. Check what the blueprint provides, for example its containers with
   `docker ps` (Docker blueprints) or its pods with
   `sudo k3s kubectl get pods -A` (K3s blueprints).

## Related documentation

- [Unattended ISO Installer Tutorial](./unattended-iso-provisioning.md):
  build and install the ISO, and boot-time provisioning scripts in general.
- [`systemConfig.oepInstaller`](../architecture/image-composer-tool-templates.md#systemconfigoepinstaller):
  template fields, GitHub tokens for private repositories, and how ICT imports
  the package list.
- [`systemConfig.provisioning`](../architecture/image-composer-tool-templates.md#systemconfigprovisioning):
  `stopOnFailure`, `recoveryHint`, and the `ict-provision-report` commands.
