// phone plays the user in the simulated test: it checks the captive portal,
// picks a Wi-Fi network, sends a wrong then a right password, and installs.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"os"
	"time"
)

type M = map[string]any

var base = "http://10.42.0.1"
var jar, _ = cookiejar.New(nil)
var c = http.Client{Timeout: 8 * time.Second, Jar: jar}

func post(p string, v any) (int, M) {
	b, _ := json.Marshal(v)
	r, _ := http.NewRequest("POST", base+"/api/"+p, bytes.NewReader(b))
	r.Header.Set("X-Setup", "1")
	resp, err := c.Do(r)
	if err != nil {
		return 0, M{"error": err.Error()}
	}
	defer resp.Body.Close()
	var m M
	json.NewDecoder(resp.Body).Decode(&m)
	return resp.StatusCode, m
}
func state() M {
	resp, err := c.Get(base + "/api/state")
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	var m M
	json.NewDecoder(resp.Body).Decode(&m)
	return m
}
func wait(what string, limit time.Duration, ok func(M) bool) M {
	t, last := time.Now(), ""
	for time.Since(t) < limit {
		s := state()
		if s != nil {
			if l := fmt.Sprint(s["phase"], " ", s["step"]); l != last {
				last = l
				fmt.Println("   state:", l, "after", time.Since(t).Round(time.Second))
			}
			if ok(s) {
				return s
			}
		}
		time.Sleep(time.Second)
	}
	fmt.Println("FAIL timeout waiting for", what, state())
	os.Exit(1)
	return nil
}
func must(ok bool, what string, info ...any) {
	if !ok {
		fmt.Println("FAIL", what, info)
		os.Exit(1)
	}
	fmt.Println("PASS", what)
}
func phase(p string) func(M) bool { return func(s M) bool { return s["phase"] == p } }

func main() {
	cable := len(os.Args) > 1
	if cable {
		base = os.Args[1]
		var code int
		for i := 0; i < 400; i++ {
			if r, err := c.Get(base + "/api/state"); err == nil {
				code = r.StatusCode
				break
			}
			time.Sleep(time.Second)
		}
		must(code == 401, "home network needs the password", code)
		code, _ = post("login", M{"password": "wrong"})
		must(code == 401, "wrong password refused")
		code, _ = post("login", M{"password": "homeassistant"})
		must(code == 200, "right password accepted")
	} else {
		r, err := c.Get("http://captive.apple.com/hotspot-detect.html")
		must(err == nil && r.Request.URL.Host == "10.42.0.1", "phone's portal check leads to the setup page", err)
		b, _ := io.ReadAll(r.Body)
		must(bytes.Contains(b, []byte("Set up Home Assistant")), "setup page loads")
	}
	s := wait("setup", time.Minute, phase("setup"))
	js, _ := json.Marshal(s)
	fmt.Println("  ", string(js))
	if !cable {
		found := false
		for _, n := range s["networks"].([]any) {
			found = found || n.(M)["ssid"] == "Home Net 2.4" && n.(M)["security"] == "psk"
		}
		must(found, "home network is listed")
		code, m := post("install", M{"drive": "x", "erase": true})
		must(code == 400, "install of unknown drive refused", m)
		tested := func(s M) bool { return s["phase"] == "setup" && s["test"] != nil }
		code, m = post("wifi", M{"ssid": "Home Net 2.4", "password": "wrong-password", "security": "psk"})
		must(code == 200, "wrong Wi-Fi password sent", m)
		s = wait("wrong password result", 4*time.Minute, tested)
		must(s["test"].(M)["ok"] == false, "wrong password reported, hotspot back", s["test"])
		fmt.Println("   message:", s["test"].(M)["message"])
		code, m = post("wifi", M{"ssid": "Home Net 2.4", "password": `pa ss\word;1`, "security": "psk"})
		must(code == 200, "right Wi-Fi password sent", m)
		s = wait("test result", 4*time.Minute, tested)
		must(s["test"].(M)["ok"] == true && s["test"].(M)["internet"] == true, "home Wi-Fi works, hotspot back", s["test"])
	}
	var drive M
	for _, d := range s["drives"].([]any) {
		if d.(M)["problem"] == nil {
			drive = d.(M)
		}
	}
	must(drive != nil, "one usable drive, the small one flagged, the USB stick hidden", s["drives"])
	code, m := post("install", M{"drive": drive["id"], "wifi": !cable})
	must(code == 400, "install without the erase tick refused", m)
	code, m = post("install", M{"drive": drive["id"], "wifi": !cable, "erase": true})
	must(code == 200, "install started", m)
	s = wait("install", 25*time.Minute, func(s M) bool { return s["phase"] == "done" || s["phase"] == "failed" })
	must(s["phase"] == "done", "installed", s["error"])
	fmt.Println("   warnings:", s["warnings"])
	fmt.Println("ALLDONE")
}
