package main

// Wi-Fi: the setup hotspot, scanning, and testing the home network before
// anything is erased. Home Assistant OS uses NetworkManager too, so the profile
// that is tested here is the same one that gets installed.

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	hotspotIP   = "10.42.0.1"
	conDir      = "/etc/NetworkManager/system-connections/"
	hotspotCon  = "ha-setup-hotspot"
	testCon     = "ha-setup-test"
	onlineCheck = "http://checkonline.home-assistant.io/online.txt"
)

type Wifi struct {
	SSID     string `json:"ssid"`
	Password string `json:"password"`
	Security string `json:"security"` // "psk", "sae" or "open"
	Hidden   bool   `json:"hidden"`
}

type Network struct {
	SSID     string `json:"ssid"`
	Signal   int    `json:"signal"`
	Security string `json:"security"` // as above, or "unsupported"
}

func (w Wifi) validate() error {
	if w.SSID == "" || len(w.SSID) > 32 || strings.ContainsFunc(w.SSID, func(r rune) bool { return r < 32 || r == 127 }) {
		return errors.New("The Wi-Fi name must be 1 to 32 characters long.")
	}
	switch w.Security {
	case "open":
		return nil
	case "psk", "sae":
	default:
		return errors.New("This type of Wi-Fi network isn't supported.")
	}
	p := w.Password
	if len(p) == 64 && strings.Trim(strings.ToLower(p), "0123456789abcdef") == "" {
		return nil
	}
	if len(p) < 8 || len(p) > 63 {
		return errors.New("The Wi-Fi password must be 8 to 63 characters long.")
	}
	for _, c := range []byte(p) {
		if c < ' ' || c > '~' {
			return errors.New("The Wi-Fi password can only use plain letters, numbers and symbols.")
		}
	}
	return nil
}

func keyEscape(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), " ", `\s`)
}

func ssidBytes(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		fmt.Fprintf(&b, "%d;", c)
	}
	return b.String()
}

// keyfile is the NetworkManager profile, in the format the official installer
// writes. extra goes in [connection].
func (w Wifi) keyfile(id, extra string) string {
	s := fmt.Sprintf("[connection]\nid=%s\ntype=wifi\n%s\n[wifi]\nmode=infrastructure\nssid=%s\n",
		keyEscape(id), extra, ssidBytes(w.SSID))
	if w.Hidden {
		s += "hidden=true\n"
	}
	switch w.Security {
	case "psk":
		s += "\n[wifi-security]\nkey-mgmt=wpa-psk\npsk=" + keyEscape(w.Password) + "\n"
	case "sae":
		s += "\n[wifi-security]\nkey-mgmt=sae\npsk=" + keyEscape(w.Password) + "\n"
	}
	return s + "\n[ipv4]\nmethod=auto\n\n[ipv6]\nmethod=auto\n"
}

func hotspotKeyfile(iface, ssid, password string) string {
	return fmt.Sprintf(`[connection]
id=%s
type=wifi
interface-name=%s
autoconnect=false

[wifi]
mode=ap
band=bg
ssid=%s
powersave=2

[wifi-security]
key-mgmt=wpa-psk
proto=rsn
pairwise=ccmp
group=ccmp
pmf=1
psk=%s

[ipv4]
method=shared
address1=%s/24

[ipv6]
method=disabled
`, hotspotCon, iface, ssidBytes(ssid), keyEscape(password), hotspotIP)
}

func saveCon(name, body string) error {
	if err := os.WriteFile(conDir+name+".nmconnection", []byte(body), 0o600); err != nil {
		return err
	}
	_, err := run(10, "nmcli", "con", "reload")
	return err
}

func dropCon(name string) {
	run(15, "nmcli", "con", "down", name)
	os.Remove(conDir + name + ".nmconnection")
	run(10, "nmcli", "con", "reload")
}

// splitTerse splits one line of `nmcli -t`, where ':' and '\' are escaped.
func splitTerse(line string) []string {
	var out []string
	var cur strings.Builder
	for i := 0; i < len(line); i++ {
		switch {
		case line[i] == '\\' && i+1 < len(line):
			i++
			cur.WriteByte(line[i])
		case line[i] == ':':
			out = append(out, cur.String())
			cur.Reset()
		default:
			cur.WriteByte(line[i])
		}
	}
	return append(out, cur.String())
}

func parseScan(out, own string) []Network {
	best := map[string]Network{}
	for _, line := range strings.Split(out, "\n") {
		f := splitTerse(line)
		if len(f) != 3 || f[0] == "" || f[0] == own {
			continue
		}
		sig, _ := strconv.Atoi(f[1])
		sec := "unsupported"
		switch s := f[2]; {
		case s == "" || s == "--":
			sec = "open"
		case strings.Contains(s, "802.1X") || strings.Contains(s, "OWE"):
		case strings.Contains(s, "WPA1") || strings.Contains(s, "WPA2"):
			sec = "psk"
		case strings.Contains(s, "WPA3"):
			sec = "sae"
		}
		if n, ok := best[f[0]]; !ok || sig > n.Signal {
			best[f[0]] = Network{f[0], sig, sec}
		}
	}
	list := []Network{}
	for _, n := range best {
		list = append(list, n)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Signal != list[j].Signal {
			return list[i].Signal > list[j].Signal
		}
		return list[i].SSID < list[j].SSID
	})
	return list
}

func scan(iface, own string) []Network {
	out, _ := run(30, "nmcli", "-t", "-f", "SSID,SIGNAL,SECURITY", "dev", "wifi", "list", "ifname", iface, "--rescan", "yes")
	return parseScan(out, own)
}

// wifiCard is the adapter used for the hotspot and the test.
type wifiCard struct {
	Iface    string
	AP       bool // can run a hotspot
	InHAOS   bool // Home Assistant OS has a driver for it
	KnownFit bool // InHAOS could be determined
}

func findCard(aliases []string) *wifiCard {
	var best *wifiCard
	score := func(c *wifiCard) int {
		n := 0
		if c.AP {
			n += 2
		}
		if c.InHAOS {
			n++
		}
		return n
	}
	dirs, _ := filepath.Glob("/sys/class/net/*/phy80211")
	sort.Strings(dirs)
	for _, d := range dirs {
		iface := filepath.Base(filepath.Dir(d))
		c := &wifiCard{Iface: iface}
		out, err := run(10, "nmcli", "-t", "-g", "WIFI-PROPERTIES.AP,GENERAL.STATE", "dev", "show", iface)
		if err != nil || strings.Contains(out, "10 (unmanaged)") {
			continue
		}
		c.AP = strings.HasPrefix(out, "yes")
		c.KnownFit, c.InHAOS = haosHasDriver(readTrim("/sys/class/net", iface, "device/modalias"), aliases)
		if best == nil || score(c) > score(best) {
			best = c
		}
	}
	return best
}

// haosHasDriver matches a device against the driver list taken from the
// bundled Home Assistant OS image.
func haosHasDriver(modalias string, aliases []string) (known, ok bool) {
	if len(aliases) == 0 || !(strings.HasPrefix(modalias, "pci:") || strings.HasPrefix(modalias, "usb:") || strings.HasPrefix(modalias, "sdio:")) {
		return false, true
	}
	for _, a := range aliases {
		if m, _ := path.Match(a, modalias); m {
			return true, true
		}
	}
	return true, false
}

func loadAliases(file string) []string {
	b, _ := os.ReadFile(file)
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		if f := strings.Fields(l); len(f) == 3 && f[0] == "alias" {
			out = append(out, f[1])
		}
	}
	return out
}

type testResult struct {
	OK       bool   `json:"ok"`
	Internet bool   `json:"internet"`
	Message  string `json:"message"`
}

// testWifi joins the network once. The caller takes the hotspot down first.
func testWifi(iface string, w Wifi) testResult {
	defer dropCon(testCon)
	if err := saveCon(testCon, w.keyfile(testCon, "autoconnect=false\ninterface-name="+iface+"\n")); err != nil {
		return testResult{Message: "Couldn't save the Wi-Fi settings: " + err.Error()}
	}
	// The card just left hotspot mode, so give it a fresh view of the networks.
	run(20, "nmcli", "dev", "wifi", "rescan", "ifname", iface, "ssid", w.SSID)
	time.Sleep(4 * time.Second)
	out, err := run(60, "nmcli", "-w", "50", "con", "up", testCon)
	if err != nil {
		l := strings.ToLower(out)
		switch {
		case strings.Contains(l, "secrets were required") || strings.Contains(l, "802.1x supplicant"):
			return testResult{Message: "That password didn't work. Check it and try again."}
		case strings.Contains(l, "network could not be found") || strings.Contains(l, "not found"):
			return testResult{Message: "The PC couldn't find “" + w.SSID + "”. Move it closer to the router, or pick another network."}
		case strings.Contains(l, "ip configuration"):
			return testResult{Message: "The password works, but the router didn't give the PC an address. Restart the router and try again."}
		}
		return testResult{Message: "Couldn't connect. Check the password and try again."}
	}
	res := testResult{OK: true, Message: "Connected."}
	c := http.Client{Timeout: 5 * time.Second}
	for i := 0; i < 3 && !res.Internet; i++ {
		if r, err := c.Get(onlineCheck); err == nil {
			r.Body.Close()
			res.Internet = r.StatusCode == 200
		}
	}
	if !res.Internet {
		res.Message = "Connected, but there was no internet. Home Assistant needs it to finish its first start."
	}
	return res
}
