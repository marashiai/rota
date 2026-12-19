package web

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"

	"rota/core"
)

// Every other test opens the pages without their password.
func TestMain(m *testing.M) {
	askPassword = false
	os.Exit(m.Run())
}

// The pages ask for their password before anything of the team's. Until they have one, whoever
// opens them first chooses it; a device that gave it gets a key, which opens them from then on,
// until the password is changed or reset.
func TestThePagesAskForTheirPassword(t *testing.T) {
	root, srv := team(t)
	askPassword = true
	t.Cleanup(func() { askPassword = false })
	do := func(method, path, cookie string, form url.Values, header ...string) (*http.Response, string) {
		t.Helper()
		var body io.Reader
		if form != nil {
			body = strings.NewReader(form.Encode())
		}
		req, _ := http.NewRequest(method, srv.URL+path, body)
		if form != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if cookie != "" {
			req.AddCookie(&http.Cookie{Name: loginCookie, Value: cookie})
		}
		for i := 0; i+1 < len(header); i += 2 {
			req.Header.Set(header[i], header[i+1])
		}
		resp, err := http.DefaultTransport.RoundTrip(req) // no redirect followed
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, string(b)
	}
	keyOf := func(body string) string {
		var j map[string]string
		json.Unmarshal([]byte(body), &j)
		return j["key"]
	}

	resp, body := do("GET", "/", "", nil, "Sec-Fetch-Mode", "navigate")
	if resp.StatusCode != 401 || !strings.Contains(body, `data-first="true"`) || !strings.Contains(body, "Choose a password") || strings.Contains(body, "data-token") {
		t.Fatalf("with no password yet, the first to open the pages chooses it, and sees nothing else: %d\n%s", resp.StatusCode, body)
	}
	if resp, body := do("GET", "/api/mail", "", nil); resp.StatusCode != 401 || resp.Header.Get("X-Rota-Login") == "" || strings.Contains(body, "alpha") {
		t.Fatalf("what a page asks for is refused, and says so: %d %s", resp.StatusCode, body)
	}
	for _, open := range []string{"/login.js", "/mark.png", "/manifest.webmanifest", "/sw.js"} {
		if resp, _ := do("GET", open, "", nil); resp.StatusCode != 200 {
			t.Fatalf("%s holds nothing of the team's: %d", open, resp.StatusCode)
		}
	}
	if resp, _ := do("POST", "/login", "", url.Values{"new": {"s3cret"}}, "Origin", "https://elsewhere.example"); resp.StatusCode != 403 {
		t.Fatalf("another site cannot choose it: %d", resp.StatusCode)
	}
	resp, body = do("POST", "/login", "", url.Values{"new": {"s3cret"}, "keep": {"1"}})
	key := keyOf(body)
	if resp.StatusCode != 200 || key == "" || !strings.Contains(resp.Header.Get("Set-Cookie"), loginCookie+"="+key) || !strings.Contains(resp.Header.Get("Set-Cookie"), "HttpOnly") || !strings.Contains(resp.Header.Get("Set-Cookie"), "Max-Age=") {
		t.Fatalf("choosing it logs this device in, for good when it remembers: %d %s %q", resp.StatusCode, body, resp.Header.Get("Set-Cookie"))
	}
	if b, _ := os.ReadFile(root + "/secrets/pages.password"); strings.Contains(string(b), "s3cret") {
		t.Fatal("the password is kept only as a hash")
	}
	if resp, body := do("POST", "/login", "", url.Values{"new": {"mine"}}); resp.StatusCode != 401 || !strings.Contains(body, "chosen meanwhile") {
		t.Fatalf("once chosen, no one else chooses it: %d %s", resp.StatusCode, body)
	}
	resp, body = do("GET", "/", key, nil, "Sec-Fetch-Mode", "navigate")
	if resp.StatusCode != 200 || !strings.Contains(body, "data-token") || !strings.Contains(body, `<script src="/auth.js?v=`) {
		t.Fatalf("the key opens the pages: %d", resp.StatusCode)
	}
	token := regexp.MustCompile(`data-token="([0-9a-f]+)"`).FindStringSubmatch(body)[1]
	if resp, body := do("GET", "/", "", nil, "Sec-Fetch-Mode", "navigate"); resp.StatusCode != 401 || !strings.Contains(body, `data-first="false"`) || !strings.Contains(body, `autocomplete="current-password"`) {
		t.Fatalf("another device is asked for the password: %d\n%s", resp.StatusCode, body)
	}
	if resp, body := do("POST", "/login", "", url.Values{"password": {"guess"}}); resp.StatusCode != 401 || !strings.Contains(body, "not the password") {
		t.Fatalf("a wrong password opens nothing: %d %s", resp.StatusCode, body)
	}
	resp, body = do("POST", "/login", "", url.Values{"password": {"s3cret"}})
	if resp.StatusCode != 200 || keyOf(body) != key || strings.Contains(resp.Header.Get("Set-Cookie"), "Max-Age=") {
		t.Fatalf("the password gives the key; until the browser closes when not remembered: %d %s %q", resp.StatusCode, body, resp.Header.Get("Set-Cookie"))
	}
	if resp, _ := do("POST", "/login", "", url.Values{"key": {key}, "keep": {"1"}}); resp.StatusCode != 200 {
		t.Fatalf("a key the device kept logs it in again: %d", resp.StatusCode)
	}
	if resp, _ := do("GET", "/login", key, nil); resp.StatusCode != 302 {
		t.Fatalf("a device logged in goes on to the pages: %d", resp.StatusCode)
	}

	// changed in Settings: this device has the new key, every other asks again
	resp, body = do("POST", "/api/act", key, url.Values{"action": {"password"}, "text": {"n3w"}, "token": {token}})
	nkey := keyOf(body)
	if resp.StatusCode != 200 || nkey == "" || nkey == key || !strings.Contains(resp.Header.Get("Set-Cookie"), loginCookie+"="+nkey) {
		t.Fatalf("a changed password gives this device the new key: %d %s", resp.StatusCode, body)
	}
	if resp, _ := do("GET", "/api/team", key, nil); resp.StatusCode != 401 {
		t.Fatalf("the old key opens nothing: %d", resp.StatusCode)
	}
	if resp, _ := do("GET", "/api/team", nkey, nil); resp.StatusCode != 200 {
		t.Fatalf("the new one does: %d", resp.StatusCode)
	}
	if resp, _ := do("POST", "/api/act", nkey, url.Values{"action": {"password"}, "text": {""}, "token": {token}}); resp.StatusCode != 400 {
		t.Fatalf("Settings changes the password, and never removes it: %d", resp.StatusCode)
	}

	// reset from the menu bar: whoever opens the pages next chooses it
	if _, err := core.SetPagesPassword(root, ""); err != nil {
		t.Fatal(err)
	}
	if resp, body := do("GET", "/", nkey, nil, "Accept", "text/html"); resp.StatusCode != 401 || !strings.Contains(body, `data-first="true"`) {
		t.Fatalf("after a reset, the next to open the pages chooses the password: %d", resp.StatusCode)
	}
}
