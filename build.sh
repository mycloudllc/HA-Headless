#!/bin/bash
# Builds ha-headless.img, a bootable USB image that installs Home Assistant OS
# from a phone. Run as root on Ubuntu 24.04. Usage: sudo ./build.sh [haos-version]
set -euo pipefail
cd "$(dirname "$0")"
MIRROR=${MIRROR:-http://archive.ubuntu.com/ubuntu}
OUT=$PWD/build
CACHE=$OUT/cache
WORK=$(mktemp -d "$PWD/build-work.XXXXXX")   # fresh every time, never reused
trap 'rm -rf -- "${WORK:?}"' EXIT
ROOT=$WORK/root STICK=$WORK/stick ESP=$WORK/esp
EXTRA=${EXTRA_PACKAGES:-}
mkdir -p "$CACHE"

if [ "${SKIP_DEPS:-}" != 1 ]; then
  apt-get update -q
  DEBIAN_FRONTEND=noninteractive apt-get install -yq mmdebstrap squashfs-tools mtools dosfstools gdisk \
    erofs-utils xz-utils curl python3 golang-go
fi

echo "== Setup service"
(cd service && go vet ./... && go test ./... && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o "$WORK/ha-headless" .)

echo "== Home Assistant OS"
VERSION=${1:-$(curl -fsSL https://raw.githubusercontent.com/home-assistant/version/master/stable.json |
  python3 -c 'import json,sys; print(json.load(sys.stdin)["hassos"]["generic-x86-64"])')}
IMG=haos_generic-x86-64-$VERSION.img.xz
URL=https://github.com/home-assistant/operating-system/releases/download/$VERSION
curl -fsSL "$URL/SHA256SUMS" | grep " $IMG\$" > "$CACHE/$IMG.sha256"
[ -f "$CACHE/$IMG" ] || { curl -fL --retry 3 -o "$CACHE/$IMG.part" "$URL/$IMG"; mv "$CACHE/$IMG.part" "$CACHE/$IMG"; }
(cd "$CACHE" && sha256sum -c "$IMG.sha256")

# The drivers in this release, so setup can warn about a Wi-Fi card that works
# here but not in Home Assistant OS.
ALIASES=$CACHE/modules.alias-$VERSION
if [ ! -s "$ALIASES" ]; then
  T=$WORK/haos; mkdir "$T"
  xz -dc -T0 "$CACHE/$IMG" > "$T/disk"
  read -r START COUNT < <(sgdisk -i 3 "$T/disk" | awk '/First sector/{s=$3} /Partition size/{print s, $3}')
  dd if="$T/disk" of="$T/system" bs=512 skip="$START" count="$COUNT" status=none
  fsck.erofs --extract="$T/root" "$T/system" >/dev/null
  cat "$T"/root/lib/modules/*/modules.alias | grep -E '^alias (pci|usb|sdio):' > "$ALIASES"
fi
[ "$(wc -l < "$ALIASES")" -gt 1000 ]

echo "== Live system"
KERNEL=$(apt-cache depends linux-image-generic-hwe-24.04 | awk '/Depends: linux-image-[0-9]/{print $2; exit}')
KVER=${KERNEL#linux-image-}
mmdebstrap --mode=root --variant=minbase --components=main,restricted,universe \
  --aptopt='Apt::Install-Recommends "false"' \
  --dpkgopt='path-exclude=/usr/share/man/*' --dpkgopt='path-exclude=/usr/share/doc/*' \
  --dpkgopt='path-include=/usr/share/doc/*/copyright' --dpkgopt='path-exclude=/usr/share/locale/*' \
  --include="systemd-sysv,udev,dbus,kmod,initramfs-tools,live-boot,live-boot-initramfs-tools,zstd,$KERNEL,linux-modules-$KVER,linux-firmware-intel-wireless,linux-firmware-realtek,linux-firmware-mediatek,linux-firmware-broadcom-wireless,linux-firmware-marvell-wireless,linux-firmware-qualcomm-wireless,linux-firmware-misc,wireless-regdb,network-manager,wpasupplicant,dnsmasq-base,nftables,iptables,iw,rfkill,usb-modeswitch,avahi-daemon,xz-utils,efibootmgr,shim-signed,grub-efi-amd64-signed${EXTRA:+,$EXTRA}" \
  noble "$ROOT" \
  "deb $MIRROR noble main restricted universe" \
  "deb $MIRROR noble-updates main restricted universe" \
  "deb ${SECURITY_MIRROR:-http://security.ubuntu.com/ubuntu} noble-security main restricted universe"

cp -r rootfs/. "$ROOT/"
install -m755 "$WORK/ha-headless" "$ROOT/usr/local/bin/ha-headless"
echo ha-setup > "$ROOT/etc/hostname"
printf '127.0.0.1 localhost\n127.0.1.1 ha-setup\n' > "$ROOT/etc/hosts"
: > "$ROOT/etc/fstab"
: > "$ROOT/etc/machine-id"
rm -f "$WORK/root/etc/resolv.conf"   # NetworkManager writes its own
# Ubuntu leaves cable connections to netplan unless this file overrides it.
: > "$ROOT/etc/NetworkManager/conf.d/10-globally-managed-devices.conf"
chroot "$ROOT" systemctl enable ha-headless NetworkManager avahi-daemon
chroot "$ROOT" systemctl mask getty@tty1.service systemd-networkd.service systemd-networkd-wait-online.service \
  NetworkManager-wait-online.service apt-daily.timer apt-daily-upgrade.timer sleep.target suspend.target
chroot "$ROOT" passwd -l root
chroot "$ROOT" update-initramfs -c -k "$KVER"

mkdir -p "$STICK"/{live,haos} "$ESP"/{EFI/BOOT,EFI/ubuntu,boot/grub}
cp "$ROOT/boot/vmlinuz-$KVER" "$STICK/live/vmlinuz"
cp "$ROOT/boot/initrd.img-$KVER" "$STICK/live/initrd"
# Signed start-up files, so the stick also starts with Secure Boot on and the
# page can explain that Home Assistant OS needs it off.
SHIM=("$ROOT"/usr/lib/shim/shimx64.efi.signed*)   # the exact name varies between versions
for f in "${SHIM[@]}"; do [ -L "$f" ] || cp "$f" "$ESP/EFI/BOOT/BOOTX64.EFI"; done
[ -s "$ESP/EFI/BOOT/BOOTX64.EFI" ]
cp "$ROOT/usr/lib/shim/mmx64.efi" "$ESP/EFI/BOOT/mmx64.efi"
cp "$ROOT/usr/lib/grub/x86_64-efi-signed/gcdx64.efi.signed" "$ESP/EFI/BOOT/grubx64.efi"
cat > "$ESP/boot/grub/grub.cfg" <<G
set timeout=0
set default=0
search --no-floppy --set=root --label HA-SETUP
menuentry "Home Assistant headless setup" {
  linux /live/vmlinuz boot=live quiet loglevel=3 panic=20 ${CMDLINE_EXTRA:-}
  initrd /live/initrd
}
G
cp "$ESP/boot/grub/grub.cfg" "$ESP/EFI/ubuntu/grub.cfg"

# Sound, graphics and media drivers aren't needed here, so they are left out.
D=lib/modules/$KVER/kernel
mksquashfs "$ROOT" "$STICK/live/filesystem.squashfs" -comp zstd -Xcompression-level 19 -noappend -quiet -no-progress \
  -wildcards -e 'boot/*' 'var/cache/apt/*' 'var/lib/apt/lists/*' 'usr/share/info/*' 'usr/share/lintian/*' \
  "usr/$D/sound" "usr/$D/drivers/media" "usr/$D/drivers/infiniband" "usr/$D/drivers/iio" "usr/$D/drivers/isdn" \
  "usr/$D/drivers/comedi" "usr/$D/drivers/gpu/drm/amd" "usr/$D/drivers/gpu/drm/nouveau" \
  "usr/$D/drivers/gpu/drm/radeon" "usr/$D/drivers/gpu/drm/xe"
cp "$CACHE/$IMG" "$CACHE/$IMG.sha256" "$STICK/haos/"
cp "$ALIASES" "$STICK/haos/modules.alias"
sed 's/$/\r/' settings.txt > "$STICK/settings.txt"

echo "== USB image"
DISK=$WORK/disk.img
DATA_MB=$(( $(du -sm "$STICK" | cut -f1) + 60 )) ESP_MB=64
truncate -s $(( ESP_MB + DATA_MB + 3 ))M "$DISK"
sgdisk -n1:1M:+${ESP_MB}M -t1:EF00 -c1:EFI -n2:0:+${DATA_MB}M -t2:0700 -c2:HA-SETUP "$DISK" >/dev/null
truncate -s ${ESP_MB}M "$WORK/p1"; mkfs.vfat -F 32 -n HA-BOOT "$WORK/p1" >/dev/null
truncate -s ${DATA_MB}M "$WORK/p2"; mkfs.vfat -F 32 -n HA-SETUP "$WORK/p2" >/dev/null
mcopy -s -i "$WORK/p1" "$ESP"/* ::/
mcopy -s -i "$WORK/p2" "$STICK"/* ::/
dd if="$WORK/p1" of="$DISK" bs=1M seek=1 conv=notrunc,sparse status=none
dd if="$WORK/p2" of="$DISK" bs=1M seek=$(( 1 + ESP_MB )) conv=notrunc,sparse status=none
mv "$DISK" "$OUT/${NAME:-ha-headless}.img"
du -sh "$ROOT" "$STICK"/*/*
ls -lh "$OUT/${NAME:-ha-headless}.img"
