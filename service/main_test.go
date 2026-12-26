package main

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSettings(t *testing.T) {
	s, w := parseSettings("\ufeff# hi\r\nhotspot_name = My PC\r\nhotspot_password=short\r\ncountry=us\r\n", "AB12")
	if s.Name != "My PC" || s.Password != defaultPass || s.Country != "US" || len(w) != 1 {
		t.Fatal(s, w)
	}
	if s, _ = parseSettings("", "AB12"); s.Name != "HomeAssistant-Setup-AB12" {
		t.Fatal(s)
	}
}

func TestScan(t *testing.T) {
	n := parseScan("Home\\:5G:80:WPA2\nHome\\:5G:40:WPA2\nCafe:60:\nNew:55:WPA3\nMixed:50:WPA2 WPA3\nWork:70:WPA2 802.1X\nme:99:WPA2\n:20:WPA2\n", "me")
	got := ""
	for _, x := range n {
		got += x.SSID + "=" + x.Security + " "
	}
	if got != "Home:5G=psk Work=unsupported Cafe=open New=sae Mixed=psk " {
		t.Fatal(got)
	}
}

func TestKeyfile(t *testing.T) {
	w := Wifi{SSID: "Caf\u00e9", Password: ` pa\ss word`, Security: "psk"}
	if err := w.validate(); err != nil {
		t.Fatal(err)
	}
	k := w.keyfile(w.SSID, "")
	if !strings.Contains(k, "ssid=67;97;102;195;169;\n") || !strings.Contains(k, `psk=\spa\\ss\sword`+"\n") {
		t.Fatal(k)
	}
	for _, b := range []Wifi{{SSID: "", Security: "open"}, {SSID: "a\n[x]", Security: "open"}, {SSID: "a", Password: "1234567", Security: "psk"},
		{SSID: "a", Password: "12345678\n", Security: "psk"}, {SSID: "a", Security: "x"}} {
		if b.validate() == nil {
			t.Fatalf("%+v accepted", b)
		}
	}
}

func TestDriver(t *testing.T) {
	al := []string{"pci:v00008086d00002725sv*sd*bc*sc*i*"}
	if k, ok := haosHasDriver("pci:v00008086d00002725sv00008086sd00000024bc02sc80i00", al); !k || !ok {
		t.Fatal("Intel AX210 should match")
	}
	if k, ok := haosHasDriver("pci:v000014E4d00004331sv0sd0bc02sc80i00", al); !k || ok {
		t.Fatal("should not match")
	}
}

func TestDrives(t *testing.T) {
	root := t.TempDir()
	sys := filepath.Join(root, "block")
	os.MkdirAll(sys, 0o755)
	add := func(name, bus, sectors, lbs string, extra map[string]string) {
		d := filepath.Join(root, bus, name)
		os.MkdirAll(d+"/queue", 0o755)
		os.MkdirAll(d+"/device", 0o755)
		os.WriteFile(d+"/size", []byte(sectors), 0o644)
		os.WriteFile(d+"/queue/logical_block_size", []byte(lbs), 0o644)
		for k, v := range extra {
			os.WriteFile(d+"/"+k, []byte(v), 0o644)
		}
		os.Symlink(d, filepath.Join(sys, name))
	}
	add("sda", "pci/ata1", "250069680", "512", map[string]string{"device/model": "SSD", "device/vendor": "ATA"})
	add("sdb", "pci/usb1", "250069680", "512", nil)
	add("sdc", "pci/ata2", "250069680", "512", nil) // boot disk
	add("nvme0n1", "pci/nvme", "30000000", "512", nil)
	add("nvme1n1", "pci/nvme", "250069680", "4096", nil)
	add("mmcblk0", "mmc", "250069680", "512", map[string]string{"device/type": "SD"})
	add("mmcblk1", "mmc", "125069680", "512", map[string]string{"device/type": "MMC", "device/name": "DF4064"})
	add("mmcblk1boot0", "mmc", "8192", "512", nil)
	add("loop0", "virtual", "250069680", "512", nil)
	got := ""
	for _, d := range listDrives(sys, "sdc", nil) {
		got += d.Name
		if d.Problem != "" {
			got += "!"
		}
		got += " "
	}
	if got != "mmcblk1 nvme0n1! nvme1n1! sda " {
		t.Fatal(got)
	}
	if partPath("nvme0n1", 1) != "nvme0n1p1" || partPath("sda", 1) != "sda1" {
		t.Fatal("partition names")
	}
}

func TestAccess(t *testing.T) {
	a := &app{token: "tok", cfg: settings{Password: "secretpass"}, st: State{Phase: "setup"}}
	h := a.handler()
	do := func(method, path, body string, hdr map[string]string) int {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		for k, v := range hdr {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	x := map[string]string{"X-Setup": "1"}
	if do("GET", "/api/state", "", nil) != 401 || do("POST", "/api/install", `{"Erase":true}`, x) != 401 {
		t.Fatal("home network must need the password")
	}
	if do("POST", "/api/login", `{"password":"nope"}`, x) != 401 || do("POST", "/api/login", `{"password":"secretpass"}`, x) != 200 {
		t.Fatal("login")
	}
	c := map[string]string{"Cookie": "setup=tok"}
	if do("GET", "/api/state", "", c) != 200 || do("POST", "/api/restart", "", c) != 400 {
		t.Fatal("cookie or header check")
	}
	c["X-Setup"] = "1"
	if do("POST", "/api/restart", "", c) != 409 || do("POST", "/api/install", `{"Drive":"x","Erase":true}`, c) != 400 {
		t.Fatal("phase checks")
	}
}
