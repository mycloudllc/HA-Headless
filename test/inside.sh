#!/bin/bash
# Runs inside the virtual PC: radio 0 is the PC's card, 1 a home router, 2 a phone.
exec > /dev/ttyS0 2>&1
T=/run/hatest; mkdir -p $T; mount LABEL=HATEST $T
modprobe mac80211_hwsim radios=3
sleep 2
mv_radio() { ip netns add "$1"; iw phy "$(cat /sys/class/net/$2/phy80211/name)" set netns name "$1"; ip netns exec "$1" ip link set lo up; ip netns exec "$1" ip link set "$2" up; }
mapfile -t W < <(ls -d /sys/class/net/*/phy80211 | xargs -n1 dirname | xargs -n1 basename | sort)
echo "radios: ${W[*]}"
systemctl stop NetworkManager 2>/dev/null
mv_radio home "${W[1]}"; mv_radio phone "${W[2]}"
H="ip netns exec home"; P="ip netns exec phone"
cat > /run/hostapd.conf <<C
interface=${W[1]}
driver=nl80211
ssid=Home Net 2.4
hw_mode=g
channel=11
wpa=2
wpa_key_mgmt=WPA-PSK
rsn_pairwise=CCMP
wpa_passphrase=pa ss\word;1
C
LD_LIBRARY_PATH=$T/lib $H $T/hostapd -B /run/hostapd.conf
$H ip addr add 192.168.50.1/24 dev "${W[1]}"
$H dnsmasq --conf-file=/dev/null --interface="${W[1]}" --bind-interfaces --dhcp-range=192.168.50.10,192.168.50.50 --address=/#/192.168.50.1 --dhcp-leasefile=/run/home.leases --pid-file=/run/home.pid --user=root
$H $T/busybox httpd -p 192.168.50.1:80 -h $T/www
systemctl start --no-block multi-user.target
cat > /run/phone.conf <<C
network={
 ssid="HomeAssistant-Setup-TEST"
 psk="homeassistant"
}
C
touch /etc/resolv.conf
$P wpa_supplicant -B -i "${W[2]}" -c /run/phone.conf
cat > /opt/dhcp.sh <<'C'
#!/bin/bash
[ "$1" = bound ] || [ "$1" = renew ] || exit 0
ip addr flush dev $interface; ip addr add $ip/24 dev $interface; ip route replace default via $router
mkdir -p /etc/netns/phone; echo "nameserver $dns" > /etc/netns/phone/resolv.conf; echo "phone got $ip dns $dns"
C
chmod +x /opt/dhcp.sh; mkdir -p /etc/netns/phone; echo nameserver 10.42.0.1 > /etc/netns/phone/resolv.conf
$P $T/busybox udhcpc -i "${W[2]}" -s /opt/dhcp.sh -t 100 -T 3 -n -q || {
  journalctl -u ha-headless -u NetworkManager -u wpa_supplicant -o cat --no-pager | tail -60
  nmcli dev; iw dev; $P iw dev "${W[2]}" scan | grep -E "SSID|freq:"; $P wpa_cli -i "${W[2]}" status; iw reg get | head -12; echo "phone exit nohotspot"; }
$P $T/phone; echo "phone exit $?"
journalctl -u ha-headless -o cat --no-pager | tail -30
journalctl -u NetworkManager -o cat --no-pager | grep -iE "warn|error" | tail -8
echo "READY-TO-UNPLUG"
