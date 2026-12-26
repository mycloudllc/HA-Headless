#!/bin/bash
# Boots the finished image from USB through UEFI, like a real PC. The page is at http://127.0.0.1:8088.
# SECURE=1 turns Secure Boot on.
set -eu; cd "$(dirname "$0")/.."; V=$PWD/build/vm; mkdir -p "$V"
cp --sparse=always build/ha-headless.img "$V/stick.img"
truncate -s 0 "$V/target.img"; truncate -s 40G "$V/target.img"; truncate -s 8G "$V/small.img"
C=/usr/share/OVMF/OVMF_CODE_4M.fd; cp /usr/share/OVMF/OVMF_VARS_4M.fd "$V/vars.fd"
if [ "${SECURE:-}" = 1 ]; then C=/usr/share/OVMF/OVMF_CODE_4M.secboot.fd; cp /usr/share/OVMF/OVMF_VARS_4M.ms.fd "$V/vars.fd"; fi
exec qemu-system-x86_64 -machine q35,smm=on -global driver=cfi.pflash01,property=secure,value=on -accel tcg,thread=single -cpu max -smp 1 -m 3G -display none \
  -drive if=pflash,format=raw,readonly=on,file=$C -drive if=pflash,format=raw,file="$V/vars.fd" \
  -device qemu-xhci -drive if=none,id=stick,format=raw,file="$V/stick.img" -device usb-storage,drive=stick,id=usbstick,removable=on \
  -device ahci,id=a -drive if=none,id=t,format=raw,file="$V/target.img" -device ide-hd,bus=a.0,drive=t,model=TESTSSD,serial=T1 \
  -drive if=none,id=s,format=raw,file="$V/small.img" -device ide-hd,bus=a.1,drive=s,model=SMALLDISK,serial=S1 \
  -netdev user,id=n,hostfwd=tcp:127.0.0.1:8088-:80 -device e1000e,netdev=n -qmp unix:"$V/qmp",server,nowait -serial file:"$V/serial.log"
