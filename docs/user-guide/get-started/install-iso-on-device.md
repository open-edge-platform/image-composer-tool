# Install an ICT-Built ISO on a Device

This guide puts an installer ISO built by Image Composer Tool (ICT) on a
device: what the device needs first, how to write the ISO to a USB drive, how
to boot it, and what to do about network boot. It applies to every ISO that ICT
builds (`imageType: iso`), for example the
[unattended ISO templates](./unattended-iso-provisioning.md) and the plain ISO
templates. For installing without a physical drive, see
[Network boot](#network-boot).

## Before you start

- **UEFI firmware.** The installer ISO boots in UEFI mode.
- **Secure Boot off.** The ISO's EFI boot loader (`EFI/BOOT/BOOTX64.EFI`) is a
  GRUB image that ICT builds and does not sign, so firmware with Secure Boot
  enabled refuses to start it. Disable Secure Boot in the firmware setup before
  you boot the installer. For Secure Boot on the installed system, see
  [Configure Secure Boot](../configuration/configure-secure-boot.md).
- **The target disk is erased.** Everything on the disk that the installer
  installs onto is lost. An
  [unattended ISO](./unattended-iso-provisioning.md#target-disk) selects the
  disk by `disk.selectionPolicy` and erases it without confirmation; with
  `excludeRemovable: true`, as in the shipped unattended templates, the USB
  drive that holds the installer is not chosen. Disconnect other disks that hold
  data you need.
- **Network for the first boot.** The install itself needs no network access
  to package repositories, but the installed system can require it on its first
  boot: for example, a
  [boot-time provisioning script](./unattended-iso-provisioning.md#boot-time-provisioning-scripts)
  such as the OEP Installer downloads its modules. If the template defines such
  scripts, connect the device to a network with internet access (for example a
  wired Ethernet connection) before that first boot. If a script fails because
  the network was not available, fix the connection and run the script again
  (see [Check the OEP Installer on a Deployed System](./oep-installer.md#run-the-installer-again-after-a-failure)).

## Write the ISO to a USB drive

The ISO is a hybrid image: it boots from optical media and, as a raw copy, from
a USB drive. Write it to the whole device, not to a partition and not as a file
on an existing filesystem. This replaces everything on the USB drive.

```bash
lsblk -o NAME,SIZE,MODEL,TRAN,RM          # find the USB drive, for example /dev/sdX
sudo umount /dev/sdX?* 2>/dev/null        # unmount its partitions if they are mounted
sudo dd if=<built.iso> of=/dev/sdX bs=4M conv=fsync status=progress
sync
sudo cmp -n "$(stat -c %s <built.iso>)" <built.iso> /dev/sdX && echo "write verified"
```

Check the device name twice: `dd` overwrites whatever `of=` points to. The
drive must be at least as large as the ISO. On Windows, a tool such as Rufus
writes the same image when you select its DD Image mode.

## Boot the installer

1. Plug the USB drive into the target device and power it on.
2. Open the firmware's one-time boot menu (the key depends on the vendor, often
   `F12`, `F10` or `Esc`) and select the USB drive's UEFI entry. Alternatively,
   enter the firmware setup and move the USB drive to the top of the boot order.
3. What happens next depends on the ISO:
   - An **unattended ISO** installs the system without input, creates the `ICT`
     firmware boot entry as the first boot entry (see
     [Boot entry](./unattended-iso-provisioning.md#boot-entry)), and reboots.
     If it fails, it stops at a shell instead of rebooting; see
     [Troubleshooting](./unattended-iso-provisioning.md#troubleshooting).
   - A **plain ISO**, built from a template that does not use the unattended
     installer, starts the installer's interactive text interface, which asks
     for the installation choices.
4. Remove the USB drive when the installer reboots the device, so that it starts
   the installed system.

You can follow the installer on the screen or on a serial console.

## Network boot

ICT builds the ISO only; it does not create PXE, HTTP-boot or iPXE files or a
boot server, and this guide does not cover them. Network boot works only if your
own infrastructure can boot an ISO in UEFI mode with Secure Boot disabled. To
install without a USB drive, you can attach the ISO as virtual media through
the device's BMC or remote-management interface, which the firmware then boots
like a CD or USB drive.

## Related documentation

- [Unattended ISO Installer Tutorial](./unattended-iso-provisioning.md): build
  an unattended ISO and configure what it installs.
- [Check the OEP Installer on a Deployed System](./oep-installer.md): what to
  check after the first boot of an image with the OEP Installer.
