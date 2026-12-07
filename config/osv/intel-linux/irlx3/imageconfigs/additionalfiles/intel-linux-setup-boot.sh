#!/bin/bash
set -euo pipefail
console="${1:-ttyS0}"
timeout="${2:-5}"
case "${console}" in
    ttyS0|ttyAMA0) ;;
    *) echo "ERROR: Unsupported console: ${console}" >&2; exit 1 ;;
esac
case "${timeout}" in
    0|5) ;;
    *) echo "ERROR: Unsupported GRUB timeout: ${timeout}" >&2; exit 1 ;;
esac

shopt -s nullglob
kernels=(/boot/vmlinuz-*)
if [ "${#kernels[@]}" -eq 0 ]; then
    echo "ERROR: No kernel found in /boot" >&2
    exit 1
fi

# Avoid host-specific drivers and live-boot root discovery in the disk image.
for kernel in "${kernels[@]}"; do
    KVER="${kernel#/boot/vmlinuz-}"
    echo "Generating initramfs for $KVER..."
    dracut -f \
        --no-hostonly \
        --omit "dmsquash-live livenet nfs" \
        --add "base rootfs-block kernel-modules kernel-modules-extra" \
        "/boot/initramfs-${KVER}.img" "$KVER"
done

mkdir -p /boot/grub2
printf '\nGRUB_TIMEOUT=%s\n' "${timeout}" >> /etc/default/grub
if [ "${console}" = ttyS0 ]; then
    cat >> /etc/default/grub <<'EOF'
GRUB_TERMINAL_INPUT="console serial"
GRUB_TERMINAL_OUTPUT="console serial"
GRUB_SERIAL_COMMAND="serial --unit=0 --speed=115200 --word=8 --parity=no --stop=1"
EOF
fi

grub2-mkconfig -o /boot/grub2/grub.cfg
grep -Eq "^[[:space:]]*set timeout=${timeout}$" /boot/grub2/grub.cfg || {
    echo "ERROR: Generated GRUB configuration does not use timeout ${timeout}" >&2
    exit 1
}
if [ "${console}" = ttyS0 ]; then
    for setting in 'serial[[:space:]]+.*--speed=115200' \
                   'terminal_input[[:space:]]+.*serial' \
                   'terminal_output[[:space:]]+.*serial'; do
        grep -Eq "^[[:space:]]*${setting}([[:space:]]|$)" /boot/grub2/grub.cfg || {
            echo "ERROR: Generated GRUB configuration is missing serial setting: ${setting}" >&2
            exit 1
        }
    done
fi

printf 'LANG=C\n' > /etc/locale.conf
printf 'KEYMAP=us\n' > /etc/vconsole.conf
ln -sf /usr/share/zoneinfo/UTC /etc/localtime

root_device=""
while read -r device mountpoint rest; do
    if [[ "${device}" != \#* ]] && [ "${mountpoint}" = "/" ]; then
        if [ -n "${root_device}" ]; then
            echo "ERROR: Multiple root entries in /etc/fstab" >&2
            exit 1
        fi
        root_device="${device}"
    fi
done < /etc/fstab
if [ -z "${root_device}" ]; then
    echo "ERROR: No root entry in /etc/fstab" >&2
    exit 1
fi
case "${root_device}" in
    UUID=*|PARTUUID=*|LABEL=*|PARTLABEL=*) root_device="$(findfs "${root_device}")" ;;
esac
tune2fs -L azurelinux -m 1 "${root_device}"

systemctl --root / enable firewalld.service crond.service
if [ "${console}" = ttyAMA0 ]; then
    systemctl --root / enable waagent.service chronyd.service
fi

# The release package (99-default-disable.preset) can be installed after systemd, whose %post
# preset-all then leaves the sysupdate timers enabled; re-apply the presets now that it exists.
for unit in systemd-sysupdate.timer systemd-sysupdate-reboot.timer; do
    if [ -e "/usr/lib/systemd/system/${unit}" ]; then
        systemctl --root / preset "${unit}"
    fi
done

if [ "${console}" = ttyS0 ]; then
    fingerprint_helper=/usr/libexec/cloud-init/write-ssh-key-fingerprints
    if [ ! -e "${fingerprint_helper}" ]; then
        if [ ! -x /usr/lib/cloud-init/write-ssh-key-fingerprints ]; then
            echo "ERROR: Cloud-init SSH fingerprint helper is missing" >&2
            exit 1
        fi
        mkdir -p /usr/libexec/cloud-init
        ln -s /usr/lib/cloud-init/write-ssh-key-fingerprints "${fingerprint_helper}"
    fi
fi

echo "Boot setup complete."
echo "  initrd: /boot/initramfs-${KVER}.img"
echo "  grub.cfg: /boot/grub2/grub.cfg"

echo "Enabling getty services..."
systemctl --root / enable getty@tty1.service
systemctl --root / enable "serial-getty@${console}.service"
if [ "${console}" = ttyAMA0 ]; then
    systemctl --root / set-default multi-user.target
    systemctl --root / mask systemd-networkd-wait-online.service
fi
