// ha-headless runs on the USB stick: it opens a Wi-Fi hotspot, serves the setup
// page, checks the home Wi-Fi, and writes Home Assistant OS to the PC's drive.
package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

//go:embed web/index.html
var page []byte

const (
	medium      = "/run/live/medium"
	defaultPass = "homeassistant"
)

func run(seconds int, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(seconds)*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), "LC_ALL=C.UTF-8")
	b, err := cmd.CombinedOutput()
	return string(b), err
}

type settings struct{ Name, Password, Country string }

// parseSettings reads settings.txt, which people edit in Windows Notepad.
func parseSettings(text, suffix string) (settings, []string) {
	s := settings{Name: "HomeAssistant-Setup-" + suffix, Password: defaultPass}
	var warn []string
	for _, l := range strings.Split(strings.TrimPrefix(text, "\ufeff"), "\n") {
		l = strings.TrimSpace(l)
		k, v, ok := strings.Cut(l, "=")
		if !ok || strings.HasPrefix(l, "#") {
			continue
		}
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "hotspot_name":
			if len(v) <= 32 {
				s.Name = v
			} else {
				warn = append(warn, "hotspot_name is longer than 32 characters, so the default is used")
			}
		case "hotspot_password":
			if (Wifi{SSID: "x", Password: v, Security: "psk"}).validate() == nil {
				s.Password = v
			} else {
				warn = append(warn, "hotspot_password must be 8 to 63 plain characters, so the default is used")
			}
		case "country":
			if len(v) == 2 {
				s.Country = strings.ToUpper(v)
			}
		}
	}
	return s, warn
}

// State is what the page shows.
type State struct {
	Phase      string      `json:"phase"` // setup, testing, installing, done, failed
	Step       string      `json:"step"`
	Progress   float64     `json:"progress"`
	Error      string      `json:"error"`
	Warnings   []string    `json:"warnings"`
	Hotspot    string      `json:"hotspot"`
	HotspotUp  bool        `json:"hotspotUp"`
	WifiCard   bool        `json:"wifiCard"`
	WifiInHAOS bool        `json:"wifiInHAOS"`
	Cable      bool        `json:"cable"`
	SecureBoot bool        `json:"secureBoot"`
	Networks   []Network   `json:"networks"`
	Chosen     string      `json:"chosen"` // tested network, "" for cable
	Test       *testResult `json:"test"`
	Version    string      `json:"version"`
	Drives     []Drive     `json:"drives"`
}

type app struct {
	mu      sync.Mutex
	st      State
	cfg     settings
	wifi    *Wifi // tested and ready to install
	card    *wifiCard
	aliases []string
	image   string
	boot    string // disk we run from
	token   string
	authMu  sync.Mutex
	radio   sync.Mutex // held while the Wi-Fi card is being switched around
}

func (a *app) set(f func(*State)) { a.mu.Lock(); f(&a.st); a.mu.Unlock() }

func cablePluggedIn() bool {
	dirs, _ := filepath.Glob("/sys/class/net/*/device")
	for _, d := range dirs {
		n := filepath.Dir(d)
		if _, err := os.Stat(n + "/phy80211"); err == nil {
			continue
		}
		if readTrim(n, "carrier") == "1" {
			return true
		}
	}
	return false
}

func ethernetIP() string {
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		if _, err := os.Stat("/sys/class/net/" + i.Name + "/device"); err != nil {
			continue
		}
		if _, err := os.Stat("/sys/class/net/" + i.Name + "/phy80211"); err == nil {
			continue
		}
		addrs, _ := i.Addrs()
		for _, ad := range addrs {
			if n, ok := ad.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLinkLocalUnicast() {
				return n.IP.String()
			}
		}
	}
	return ""
}

func (a *app) hotspotUp() error {
	if err := saveCon(hotspotCon, hotspotKeyfile(a.card.Iface, a.cfg.Name, a.cfg.Password)); err != nil {
		return err
	}
	out, err := run(45, "nmcli", "-w", "40", "con", "up", hotspotCon)
	if err != nil {
		return fmt.Errorf("%s", strings.TrimSpace(out))
	}
	return nil
}

// keepHotspot starts the hotspot and brings it back if it ever drops. Cards
// can show up late, when their firmware loads slowly or a USB one is plugged in.
func (a *app) keepHotspot() {
	for ; ; time.Sleep(4 * time.Second) {
		if !a.radio.TryLock() {
			continue
		}
		card := findCard(a.aliases)
		if a.card == nil || card == nil || card.Iface != a.card.Iface {
			a.card = card
		}
		a.set(func(s *State) {
			s.WifiCard = card != nil
			s.WifiInHAOS = card != nil && card.InHAOS
		})
		if card != nil && card.AP {
			out, _ := run(10, "nmcli", "-t", "-g", "GENERAL.STATE", "con", "show", "--active", hotspotCon)
			if !strings.Contains(out, "activated") {
				a.set(func(s *State) { s.HotspotUp = false })
				a.mu.Lock()
				first := len(a.st.Networks) == 0
				a.mu.Unlock()
				if first { // many cards can't scan once they run a hotspot
					nets := scan(card.Iface, a.cfg.Name)
					a.set(func(s *State) { s.Networks = nets })
				}
				if err := a.hotspotUp(); err != nil {
					log.Print("hotspot: ", err)
				} else {
					log.Print("hotspot is up: ", a.cfg.Name)
					a.set(func(s *State) { s.HotspotUp = true })
				}
			}
		} else {
			a.set(func(s *State) { s.HotspotUp = false })
			if card != nil {
				a.mu.Lock()
				first := len(a.st.Networks) == 0
				a.mu.Unlock()
				if first {
					nets := scan(card.Iface, a.cfg.Name)
					a.set(func(s *State) { s.Networks = nets })
				}
			}
		}
		a.radio.Unlock()
		a.console()
	}
}

var lastConsole string

// console shows the same information on a screen, if there is one.
func (a *app) console() {
	a.mu.Lock()
	st := a.st
	a.mu.Unlock()
	var b strings.Builder
	b.WriteString("\n  Home Assistant headless setup\n  -----------------------------\n\n")
	if st.HotspotUp {
		fmt.Fprintf(&b, "  1. On your phone, join the Wi-Fi network:  %s\n     Password:  %s\n  2. The setup page opens by itself. If not, go to http://%s\n\n", a.cfg.Name, a.cfg.Password, hotspotIP)
	} else if st.WifiCard {
		b.WriteString("  Starting the Wi-Fi hotspot...\n\n")
	} else {
		b.WriteString("  No Wi-Fi card found. Plug in a network cable instead.\n\n")
	}
	if ip := ethernetIP(); ip != "" {
		fmt.Fprintf(&b, "  On your home network:  http://%s  or  http://ha-setup.local\n  Password:  %s\n\n", ip, a.cfg.Password)
	}
	switch st.Phase {
	case "installing":
		fmt.Fprintf(&b, "  Installing. Don't turn off this PC.\n")
	case "done":
		b.WriteString("  Installed. Unplug the USB stick and this PC restarts by itself.\n")
	case "failed":
		fmt.Fprintf(&b, "  Something went wrong: %s\n", st.Error)
	}
	if s := b.String(); s != lastConsole {
		lastConsole = s
		if f, err := os.OpenFile("/dev/tty1", os.O_WRONLY, 0); err == nil {
			f.WriteString("\033[2J\033[H" + s)
			f.Close()
		}
	}
}

func (a *app) begin(phase string, from ...string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, p := range from {
		if a.st.Phase == p {
			a.st.Phase, a.st.Error, a.st.Progress, a.st.Step = phase, "", 0, ""
			return true
		}
	}
	return false
}

func (a *app) runTest(w Wifi) {
	time.Sleep(1500 * time.Millisecond) // let the page show what is about to happen
	a.radio.Lock()
	defer a.radio.Unlock()
	a.set(func(s *State) { s.HotspotUp = false })
	run(20, "nmcli", "con", "down", hotspotCon)
	res := testResult{Message: "This PC has no usable Wi-Fi card."}
	if a.card != nil {
		res = testWifi(a.card.Iface, w)
		if a.card.AP {
			var err error
			for i := 0; i < 3; i++ {
				if err = a.hotspotUp(); err == nil {
					break
				}
				time.Sleep(2 * time.Second)
			}
			a.set(func(s *State) { s.HotspotUp = err == nil })
		}
	}
	log.Printf("wifi test: ok=%v internet=%v %s", res.OK, res.Internet, res.Message)
	a.set(func(s *State) {
		s.Phase, s.Test, s.Chosen = "setup", &res, w.SSID
		a.wifi = nil
		if res.OK {
			a.wifi = &w
		}
	})
}

func (a *app) runRescan() {
	time.Sleep(1500 * time.Millisecond)
	a.radio.Lock()
	defer a.radio.Unlock()
	if a.card != nil {
		a.set(func(s *State) { s.HotspotUp = false })
		run(20, "nmcli", "con", "down", hotspotCon)
		time.Sleep(time.Second)
		nets := scan(a.card.Iface, a.cfg.Name)
		up := a.card.AP && a.hotspotUp() == nil
		a.set(func(s *State) {
			s.HotspotUp = up
			if len(nets) > 0 {
				s.Networks = nets
			}
		})
	}
	a.set(func(s *State) { s.Phase = "setup" })
}

func (a *app) runInstall(d Drive, w *Wifi) {
	fail := func(err error) {
		log.Print("install failed: ", err)
		a.set(func(s *State) { s.Phase, s.Error = "failed", err.Error() })
	}
	step := func(name string, from, to float64) func(float64) {
		a.set(func(s *State) { s.Step, s.Progress = name, from })
		return func(f float64) { a.set(func(s *State) { s.Progress = from + f*(to-from) }) }
	}
	dev := "/dev/" + d.Name
	log.Printf("installing to %s (%s)", dev, d.Model)
	if err := checkImage(a.image, step("Checking the image on the USB stick", 0, .1)); err != nil {
		fail(err)
		return
	}
	// The drive must still be the one that was confirmed.
	same := false
	for _, now := range listDrives("/sys/block", a.boot, nil) {
		same = same || now.ID == d.ID && now.Problem == ""
	}
	if !same {
		fail(fmt.Errorf("The drive changed since you picked it, so nothing was erased."))
		return
	}
	write := step("Writing Home Assistant OS", .1, .85)
	verify := func(f float64) {
		a.set(func(s *State) { s.Step, s.Progress = "Checking what was written", .85+f*.12 })
	}
	if err := writeImage(a.image, dev, int64(d.Bytes), write, verify); err != nil {
		fail(err)
		return
	}
	step("Finishing up", .97, 1)
	if w != nil {
		if err := addWifi(d.Name, *w); err != nil {
			fail(fmt.Errorf("Home Assistant OS was written, but the Wi-Fi settings couldn't be saved: %w", err))
			return
		}
	}
	var warn []string
	if err := setBootEntry(d.Name); err != nil {
		log.Print("boot entry: ", err)
		warn = append(warn, "The PC's start-up order couldn't be changed. Unplug the USB stick before it restarts.")
	}
	run(60, "sync")
	log.Print("installed")
	a.set(func(s *State) { s.Phase, s.Progress, s.Warnings = "done", 1, append(s.Warnings, warn...) })
	a.console()
	go a.restartWhenUnplugged()
}

func reboot() {
	// Works even when the stick, and every program on it, is gone.
	time.Sleep(time.Second)
	for _, c := range "sub" {
		os.WriteFile("/proc/sysrq-trigger", []byte(string(c)), 0o200)
		time.Sleep(time.Second)
	}
}

func (a *app) restartWhenUnplugged() {
	if a.boot == "" {
		return
	}
	for ; ; time.Sleep(time.Second) {
		if _, err := os.Stat("/sys/block/" + a.boot); os.IsNotExist(err) {
			reboot()
		}
	}
}

// ---- web ----

func fromHotspot(r *http.Request) bool {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	local, _ := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if local == nil {
		return false
	}
	lh, _, _ := net.SplitHostPort(local.String())
	return strings.HasPrefix(strings.TrimPrefix(host, "::ffff:"), "10.42.0.") && strings.TrimPrefix(lh, "::ffff:") == hotspotIP
}

// allowed: joining the hotspot already took the password. From the home
// network, the page asks for it.
func (a *app) allowed(r *http.Request) bool {
	if fromHotspot(r) {
		return true
	}
	c, err := r.Cookie("setup")
	return err == nil && subtle.ConstantTimeCompare([]byte(c.Value), []byte(a.token)) == 1
}

func reply(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func bad(w http.ResponseWriter, code int, msg string) {
	reply(w, code, map[string]string{"error": msg})
}

func (a *app) post(h func(http.ResponseWriter, *http.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Other websites can't add this header, so they can't press our buttons.
		if r.Method != "POST" || r.Header.Get("X-Setup") != "1" {
			bad(w, 400, "Bad request")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		if r.URL.Path != "/api/login" && !a.allowed(r) {
			bad(w, 401, "Password needed")
			return
		}
		h(w, r)
	}
}

func (a *app) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/state", func(w http.ResponseWriter, r *http.Request) {
		if !a.allowed(r) {
			bad(w, 401, "Password needed")
			return
		}
		a.mu.Lock()
		st := a.st
		a.mu.Unlock()
		st.Cable = cablePluggedIn()
		if st.Phase == "setup" {
			st.Drives = listDrives("/sys/block", a.boot, driveContent)
		}
		reply(w, 200, st)
	})
	mux.HandleFunc("/api/login", a.post(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Password string }
		json.NewDecoder(r.Body).Decode(&in)
		a.authMu.Lock() // one guess at a time
		defer a.authMu.Unlock()
		if subtle.ConstantTimeCompare([]byte(in.Password), []byte(a.cfg.Password)) != 1 {
			time.Sleep(time.Second)
			bad(w, 401, "That password isn't right.")
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "setup", Value: a.token, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
		reply(w, 200, map[string]bool{"ok": true})
	}))
	mux.HandleFunc("/api/wifi", a.post(func(w http.ResponseWriter, r *http.Request) {
		var in Wifi
		if json.NewDecoder(r.Body).Decode(&in) != nil {
			bad(w, 400, "Bad request")
			return
		}
		if err := in.validate(); err != nil {
			bad(w, 400, err.Error())
			return
		}
		if !a.begin("testing", "setup") {
			bad(w, 409, "Something else is running. Wait for it to finish.")
			return
		}
		a.set(func(s *State) { s.Test, s.Chosen, s.Step = nil, in.SSID, "test" })
		go a.runTest(in)
		reply(w, 200, map[string]bool{"ok": true})
	}))
	mux.HandleFunc("/api/rescan", a.post(func(w http.ResponseWriter, r *http.Request) {
		if !a.begin("testing", "setup") {
			bad(w, 409, "Something else is running. Wait for it to finish.")
			return
		}
		a.set(func(s *State) { s.Step = "scan" })
		go a.runRescan()
		reply(w, 200, map[string]bool{"ok": true})
	}))
	mux.HandleFunc("/api/install", a.post(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Drive string
			Wifi  bool
			Erase bool
		}
		if json.NewDecoder(r.Body).Decode(&in) != nil || !in.Erase {
			bad(w, 400, "Confirm that the drive can be erased.")
			return
		}
		var target *Drive
		for _, d := range listDrives("/sys/block", a.boot, nil) {
			if d.ID == in.Drive && d.Problem == "" {
				d := d
				target = &d
			}
		}
		if target == nil {
			bad(w, 400, "That drive can't be used any more. Pick one again.")
			return
		}
		a.mu.Lock()
		wifi := a.wifi
		a.mu.Unlock()
		if in.Wifi && wifi == nil {
			bad(w, 400, "Check the Wi-Fi network first.")
			return
		}
		if !in.Wifi {
			wifi = nil
		}
		if !a.begin("installing", "setup", "failed") {
			bad(w, 409, "Something else is running. Wait for it to finish.")
			return
		}
		a.set(func(s *State) {
			if wifi == nil {
				s.Chosen = ""
			}
		})
		go a.runInstall(*target, wifi)
		reply(w, 200, map[string]bool{"ok": true})
	}))
	mux.HandleFunc("/api/retry", a.post(func(w http.ResponseWriter, r *http.Request) {
		a.begin("setup", "failed")
		reply(w, 200, map[string]bool{"ok": true})
	}))
	mux.HandleFunc("/api/restart", a.post(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		done := a.st.Phase == "done"
		a.mu.Unlock()
		if !done {
			bad(w, 409, "Not finished yet.")
			return
		}
		reply(w, 200, map[string]bool{"ok": true})
		go reboot()
	}))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		// Phones look up a test page after joining Wi-Fi. Sending it here makes
		// them open the setup page by themselves.
		if fromHotspot(r) && host != hotspotIP {
			w.Header().Set("Cache-Control", "no-store")
			http.Redirect(w, r, "http://"+hotspotIP+"/", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Write(page)
	})
	return mux
}

// macSuffix tells apart several PCs being set up at once.
func macSuffix() string {
	for i := 0; i < 20; i++ { // network cards can take a moment to appear
		devs, _ := filepath.Glob("/sys/class/net/*/device")
		for _, d := range devs {
			if m := strings.ReplaceAll(readTrim(filepath.Dir(d), "address"), ":", ""); len(m) == 12 {
				return strings.ToUpper(m[8:])
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
	return "0000"
}

func main() {
	suffix := macSuffix()
	a := &app{aliases: loadAliases(medium + "/haos/modules.alias")}
	text, _ := os.ReadFile(medium + "/settings.txt")
	var warn []string
	a.cfg, warn = parseSettings(string(text), suffix)
	if imgs, _ := filepath.Glob(medium + "/haos/haos_generic-x86-64-*.img.xz"); len(imgs) > 0 {
		a.image = imgs[len(imgs)-1]
	}
	version := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(a.image), "haos_generic-x86-64-"), ".img.xz")
	src, _ := run(10, "findmnt", "-nro", "SOURCE", medium)
	a.boot = parentDisk(strings.TrimSpace(src))
	b := make([]byte, 16)
	rand.Read(b)
	a.token = hex.EncodeToString(b)
	a.st = State{Phase: "setup", Hotspot: a.cfg.Name, Warnings: append([]string{}, warn...), Networks: []Network{},
		Version: version, SecureBoot: secureBootOn(), WifiInHAOS: true}
	if a.image == "" {
		a.st.Phase, a.st.Error = "failed", "There is no Home Assistant OS image on the USB stick."
	}
	if a.cfg.Country != "" {
		run(10, "iw", "reg", "set", a.cfg.Country)
	}
	log.Printf("Home Assistant OS %s, running from %s, hotspot %q", version, a.boot, a.cfg.Name)
	go a.keepHotspot()
	srv := &http.Server{Addr: ":80", Handler: a.handler(), ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(srv.ListenAndServe())
}
