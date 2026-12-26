#!/bin/bash
# Full Wi-Fi flow in a virtual PC with simulated radios. Needs qemu-system-x86, hostapd, busybox-static.
set -eu; cd "$(dirname "$0")/.."; V=$PWD/build/vm; mkdir -p "$V/t/lib" "$V/t/www"
OFF=$((65*1048576))
cp --sparse=always build/ha-headless.img "$V/stick.img"
printf 'hotspot_name=HomeAssistant-Setup-TEST\r\nhotspot_password=\r\ncountry=US\r\n' > "$V/settings.txt"
mcopy -o -i "$V/stick.img@@$OFF" "$V/settings.txt" ::/settings.txt
mcopy -o -i "$V/stick.img@@$OFF" ::/live/vmlinuz ::/live/initrd "$V/"
cp /usr/sbin/hostapd /bin/busybox build/phone "$V/t/"; cp test/inside.sh "$V/t/"; echo ok > "$V/t/www/online.txt"; echo ok > "$V/t/www/index.html"
ldd /usr/sbin/hostapd | awk '/=> \//{print $3}' | grep -vE 'libc\.so|ld-linux' | xargs -I{} cp -L {} "$V/t/lib/"
mcopy -o -i "$V/stick.img@@$OFF" test/inside.sh ::/test.sh
truncate -s 64M "$V/test.img"; mkfs.ext4 -q -F -L HATEST -d "$V/t" "$V/test.img"
truncate -s 0 "$V/target.img"; truncate -s 40G "$V/target.img"; truncate -s 8G "$V/small.img"
cp /usr/share/OVMF/OVMF_VARS_4M.fd "$V/vars.fd"
exec qemu-system-x86_64 -machine q35 -accel tcg,thread=single -cpu max -smp 1 -m 3G -display none -no-reboot \
  -drive if=pflash,format=raw,readonly=on,file=/usr/share/OVMF/OVMF_CODE_4M.fd -drive if=pflash,format=raw,file="$V/vars.fd" \
  -kernel "$V/vmlinuz" -initrd "$V/initrd" \
  -append 'boot=live console=ttyS0 loglevel=4 systemd.show_status=0 systemd.mask=serial-getty@ttyS0.service systemd.run_success_action=none systemd.run_failure_action=none systemd.run="/bin/bash /run/live/medium/test.sh"' \
  -device qemu-xhci -drive if=none,id=stick,format=raw,file="$V/stick.img" -device usb-storage,drive=stick,id=usbstick,removable=on \
  -device ahci,id=a -drive if=none,id=t,format=raw,file="$V/target.img" -device ide-hd,bus=a.0,drive=t,model=TESTSSD,serial=T1 \
  -drive if=none,id=s,format=raw,file="$V/small.img" -device ide-hd,bus=a.1,drive=s,model=SMALLDISK,serial=S1 \
  -drive if=virtio,format=raw,file="$V/test.img" -nic none \
  -qmp unix:"$V/qmp",server,nowait -serial file:"$V/serial.log"
