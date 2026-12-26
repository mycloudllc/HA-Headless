#!/bin/bash
# Boots a drive that the installer wrote, to check Home Assistant OS starts and imports the Wi-Fi profile.
cd "$(dirname "$0")/.."; V=build/vm; mkdir -p $V; cp /usr/share/OVMF/OVMF_VARS_4M.fd $V/vars2.fd
exec qemu-system-x86_64 -machine q35 -accel tcg,thread=single -cpu max -smp 1 -m 3G -display none \
  -drive if=pflash,format=raw,readonly=on,file=/usr/share/OVMF/OVMF_CODE_4M.fd -drive if=pflash,format=raw,file=$V/vars2.fd \
  -device ahci,id=a -drive if=none,id=t,format=raw,file="${1:-build/installed-wifi.img}" -device ide-hd,bus=a.0,drive=t \
  -nic none -qmp unix:$V/qmp2,server,nowait -serial file:$V/haos.log
