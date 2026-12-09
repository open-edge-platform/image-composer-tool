#!/bin/bash
set -euo pipefail

exec 9>/run/irlx-attended-installer.lock
while true; do
    read -r -p "Press Enter to start the installer on this console: "
    if flock -n 9; then
        exec /root/attendedinstaller
    fi
    echo "The installer is already running on another console."
done
