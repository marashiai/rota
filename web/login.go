package web

import (
	"encoding/json"
	"html/template"
	"net/http"
	"slices"
	"strings"
	"time"

	"rota/core"
)

// The pages ask for their password (core's pages password) before they show anything of the
// team's. A device that gives it gets the login key in a cookie, which it then sends with every
// request, and keeps the key in its localStorage too when the human says to remember it there, so
// it does not ask again when the cookie is gone. Until the pages have a password, whoever opens
// them first chooses it, from any device. The login page, its script, the icons, the manifest and
// the service worker are open: they hold nothing of the team's.

// loginCookie carries the login key.
const loginCookie = "rota_login"

// askPassword is whether the pages ask for their password; tests of everything else turn it off.
var askPassword = true

// openPaths are what the pages serve to a device that has not logged in.
var openPaths = []string{"/login", "/login.js", "/mark.png", "/mark-192.png", "/mark-512.png", "/manifest.webmanifest", "/sw.js"}

// gate serves next to a device that gave the password, and the login page to any other: in
// place of a page it opens, and a 401 to what a page asks for, which reloads it (auth.js).
func (s *site) gate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/login" {
			s.login(w, r)
			return
		}
		if !askPassword || slices.Contains(openPaths, r.URL.Path) || s.loggedIn(r) {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("X-Rota-Login", "1")
		w.Header().Set("Cache-Control", "no-store")
		if r.Method == http.MethodGet && opensPage(r) {
			s.loginPage(w, http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		json.NewEncoder(w).Encode(map[string]string{"error": "rota's pages ask for their password: reload the page"})
	})
}

// opensPage says whether a request opens a page, rather than asks for something a page shows.
func opensPage(r *http.Request) bool {
	if mode := r.Header.Get("Sec-Fetch-Mode"); mode != "" {
		return mode == "navigate"
	}
	return strings.Contains(r.Header.Get("Accept"), "text/html")
}

func (s *site) loggedIn(r *http.Request) bool {
	c, err := r.Cookie(loginCookie)
	return err == nil && core.PagesKeyValid(s.root, c.Value)
}

// setLogin gives the device the login key: for as long as a browser keeps a cookie when it
// remembers, else until the browser is closed.
func setLogin(w http.ResponseWriter, key string, remember bool) {
	c := &http.Cookie{Name: loginCookie, Value: key, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode}
	if remember {
		c.MaxAge = int((400 * 24 * time.Hour).Seconds())
	}
	http.SetCookie(w, c)
}

// login is the login page, and what it sends: the password, the key the device kept, or, while
// the pages have none, the password chosen.
func (s *site) login(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		if s.loggedIn(r) || !askPassword {
			http.Redirect(w, r, "/", http.StatusFound)
			return
		}
		s.loginPage(w, http.StatusOK)
		return
	}
	reply := func(status int, out map[string]string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(out)
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	if err := r.ParseForm(); err != nil || !fromHere(r) {
		reply(http.StatusForbidden, map[string]string{"error": "refused"})
		return
	}
	var key string
	var err error
	switch {
	case r.PostForm.Has("key"):
		if key = r.PostForm.Get("key"); !core.PagesKeyValid(s.root, key) {
			reply(http.StatusUnauthorized, map[string]string{"error": "the password was changed: type the new one"})
			return
		}
	case r.PostForm.Has("new"):
		if r.PostForm.Get("new") == "" {
			reply(http.StatusBadRequest, map[string]string{"error": "type a password"})
			return
		}
		key, err = core.FirstPagesPassword(s.root, r.PostForm.Get("new"))
	default:
		key, err = core.PagesLogin(s.root, r.PostForm.Get("password"))
	}
	if err != nil {
		reply(http.StatusUnauthorized, map[string]string{"error": err.Error()})
		return
	}
	setLogin(w, key, r.PostForm.Get("keep") != "")
	reply(http.StatusOK, map[string]string{"key": key})
}

// changePassword makes the password the pages ask for another, from Settings: every other device
// asks for it again, and this one is given the new key.
func (s *site) changePassword(w http.ResponseWriter, r *http.Request, password string) {
	w.Header().Set("Content-Type", "application/json")
	if password == "" {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": "type the new password"})
		return
	}
	key, err := core.SetPagesPassword(s.root, password)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	_, err = r.Cookie(loginCookie)
	setLogin(w, key, err == nil)
	json.NewEncoder(w).Encode(map[string]string{"said": "Password changed: your other devices ask for the new one", "key": key})
}

const loginCSP = "default-src 'none'; script-src 'self'; style-src 'unsafe-inline'; img-src 'self'; connect-src 'self'; manifest-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

func (s *site) loginPage(w http.ResponseWriter, status int) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", loginCSP)
	w.WriteHeader(status)
	loginHTML.Execute(w, map[string]any{"First": !core.PagesPasswordSet(s.root), "JS": assets["login.js"].hash})
}

var loginHTML = template.Must(template.New("login").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>rota</title><link rel="icon" type="image/png" href="/mark.png">
<link rel="manifest" href="/manifest.webmanifest"><link rel="apple-touch-icon" href="/mark-192.png"><meta name="apple-mobile-web-app-capable" content="yes">
<style>
:root{--bg:#fff;--fg:#1b1b1f;--mut:#5c5c66;--line:#d6d6de;--bad:#b3261e;--btn:#0b57d0}
@media(prefers-color-scheme:dark){:root{--bg:#121216;--fg:#e8e8ec;--mut:#a3a3ae;--line:#33333d;--bad:#ef7a70;--btn:#8ab4f8}}
*{box-sizing:border-box}body{margin:0;min-height:100vh;display:flex;align-items:center;justify-content:center;background:var(--bg);color:var(--fg);font:15px/1.5 -apple-system,BlinkMacSystemFont,"Segoe UI",sans-serif}
form{width:min(340px,90vw);display:flex;flex-direction:column;gap:12px}h1{display:flex;align-items:center;gap:10px;font-size:22px;margin:0 0 4px}h1 img{border-radius:7px}
p{margin:0;color:var(--mut)}input[type=password]{font:inherit;padding:10px 12px;border:1px solid var(--line);border-radius:8px;background:var(--bg);color:var(--fg)}
label{display:flex;align-items:center;gap:8px;color:var(--mut)}button{font:inherit;font-weight:600;padding:10px;border:0;border-radius:8px;background:var(--btn);color:var(--bg);cursor:pointer}
#msg{color:var(--bad);min-height:1.5em}[hidden]{display:none}
</style></head><body>
<form id="f" data-first="{{.First}}" hidden>
<h1><img src="/mark.png" alt="" width="32" height="32">rota</h1>
{{if .First}}<p>Choose a password for the team's pages. Every device asks for it once.</p>
<input id="pw" type="password" autocomplete="new-password" placeholder="Password" aria-label="Password" required autofocus>
<input id="again" type="password" autocomplete="new-password" placeholder="The same again" aria-label="The same again" required>
{{else}}<p>The team's pages ask for their password.</p>
<input id="pw" type="password" autocomplete="current-password" placeholder="Password" aria-label="Password" required autofocus>
{{end}}<label><input id="keep" type="checkbox" checked>Remember on this device</label>
<button>{{if .First}}Set password{{else}}Open{{end}}</button>
<div id="msg" role="alert"></div>
</form>
<script src="/login.js?v={{.JS}}"></script>
</body></html>`))
