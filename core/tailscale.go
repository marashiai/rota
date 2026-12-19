package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Tailscale: the pages are served at this machine's Tailscale address, and over HTTPS at its
// tailnet name with Tailscale's certificate.

// ErrTailscaleUnreachable is Tailscale not answering: while it does not, it serves nothing, but
// what it was set to serve may come back with it.
var ErrTailscaleUnreachable = errors.New("Tailscale does not answer")

// StopTailscaleHTTPS has Tailscale stop serving the pages at this machine's tailnet name, when it
// serves them from port: they are this machine's only, or not served at all. Whatever else
// Tailscale serves is left as it is.
//
// It reads Tailscale afresh, not from the minute-old reading: what it turns off must be the pages.
// nil means Tailscale does not serve them: it is not installed, or it answered that it serves
// something else or nothing, also after turning them off. Otherwise it says why, and the caller
// tries again.
func StopTailscaleHTTPS(port int) error {
	if tailscaleCLI() == "" {
		return nil // no Tailscale on this machine
	}
	target := "http://127.0.0.1:" + strconv.Itoa(port)
	for try := 0; ; try++ {
		tailnet.Lock()
		tailnet.at = time.Time{} // afresh
		tailnet.Unlock()
		st := tailnetState()
		switch {
		case st.why != "": // its status unread: Tailscale is off, and serves nothing
			return fmt.Errorf("%w: %s", ErrTailscaleUnreachable, st.why)
		case st.name == "": // no HTTPS name on the tailnet: nothing served there
			return nil
		case st.unknown: // it answers, but not what it serves: that may be the pages
			return fmt.Errorf("Tailscale's serve setup cannot be read, so the pages may still be on https://%s", st.name)
		case st.serve != target:
			return nil
		case st.others:
			return fmt.Errorf("Tailscale serves more than the pages on https://%s; turn the pages off there by hand: tailscale serve --https=443 off", st.name)
		case try > 0:
			return fmt.Errorf("Tailscale still serves the pages at https://%s after it was told to stop", st.name)
		}
		ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
		out, err := tailscaleCmd(ctx, tailscaleCLI(), "serve", "--https=443", "off").CombinedOutput()
		cancel()
		if err != nil {
			return fmt.Errorf("tailscale serve off: %v: %s", err, strings.TrimSpace(string(out)))
		}
	}
}

// TailscaleIP is this machine's address in Tailscale's 100.64.0.0/10 range, on Tailscale's
// own interface (utun on macOS, tailscale0 on Linux): a carrier or a hotspot hands out
// addresses in that range too.
func TailscaleIP() string {
	_, cgnat, _ := net.ParseCIDR("100.64.0.0/10")
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		if !strings.HasPrefix(i.Name, "utun") && !strings.HasPrefix(i.Name, "tailscale") {
			continue
		}
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil && cgnat.Contains(ipn.IP) {
				return ipn.IP.String()
			}
		}
	}
	return ""
}

// tailscaleCLI is Tailscale's command line: on PATH, or inside the macOS app.
func tailscaleCLI() string {
	if p, err := exec.LookPath("tailscale"); err == nil {
		return p
	}
	if p := "/Applications/Tailscale.app/Contents/MacOS/Tailscale"; fileExists(p) {
		return p
	}
	return ""
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

// tailscaleCmd runs Tailscale's command line. On macOS it is the app's own binary: unless its
// environment looks like a terminal's (TERM, SHLVL) or sets TAILSCALE_BE_CLI, it takes itself for
// the app, tries to start a second one, prints that it could not, and exits 0. An rota opened
// from Spotlight or Finder, and what it starts, has no terminal's variables.
func tailscaleCmd(ctx context.Context, cli string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, cli, args...)
	cmd.Env = append(os.Environ(), "TAILSCALE_BE_CLI=1")
	return cmd
}

// tailnet is what Tailscale says about this machine, read at most once a minute: its name on
// the tailnet when it may have an HTTPS certificate, and port 443: what Tailscale proxies there,
// whether anything else holds it, whether Funnel opens it to the internet, and whether Tailscale
// could be asked at all; why is what Tailscale said instead of this machine's name.
var tailnet struct {
	sync.Mutex
	at                     time.Time
	name, serve, why       string
	taken, funnel, unknown bool
	others                 bool // Tailscale serves more on 443 than a proxy at its root
}

type tailnetPort struct {
	name, serve, why       string
	taken, funnel, unknown bool
	others                 bool
}

func tailnetState() tailnetPort {
	tailnet.Lock()
	defer tailnet.Unlock()
	now := func() tailnetPort {
		return tailnetPort{tailnet.name, tailnet.serve, tailnet.why, tailnet.taken, tailnet.funnel, tailnet.unknown, tailnet.others}
	}
	if time.Since(tailnet.at) < time.Minute {
		return now()
	}
	tailnet.at, tailnet.name, tailnet.serve, tailnet.why, tailnet.taken, tailnet.funnel, tailnet.unknown, tailnet.others = time.Now(), "", "", "", false, false, true, false
	cli := tailscaleCLI()
	if cli == "" {
		return now()
	}
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	var st struct {
		Self        struct{ DNSName string }
		CertDomains []string
	}
	out, err := tailscaleCmd(ctx, cli, "status", "--json").Output()
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit) && len(bytes.TrimSpace(exit.Stderr)) > 0:
		tailnet.why = err.Error() + ": " + firstLine(exit.Stderr)
	case err != nil && len(bytes.TrimSpace(out)) > 0:
		tailnet.why = err.Error() + ": " + firstLine(out)
	case err != nil:
		tailnet.why = err.Error()
	case json.Unmarshal(out, &st) != nil:
		tailnet.why = firstLine(out)
	default:
		if n := strings.TrimSuffix(st.Self.DNSName, "."); n != "" && slices.Contains(st.CertDomains, n) {
			tailnet.name = n
		}
	}
	var sv struct {
		TCP map[string]struct { // {"HTTPS": true} for any web handler, the pages' too; a forward is someone's
			TCPForward, TerminateTLS string
		}
		Web map[string]struct {
			Handlers map[string]json.RawMessage
		}
		AllowFunnel map[string]bool
	}
	out, err = tailscaleCmd(ctx, cli, "serve", "status", "--json").Output()
	if text := strings.TrimSpace(string(out)); err == nil && (text == "" || text == "{}" || json.Unmarshal(out, &sv) == nil) {
		web := sv.Web[tailnet.name+":443"]
		var root struct{ Proxy string }
		json.Unmarshal(web.Handlers["/"], &root)
		tailnet.serve = root.Proxy
		forward := sv.TCP["443"].TCPForward != "" || sv.TCP["443"].TerminateTLS != ""
		tailnet.taken = forward || len(web.Handlers) > 0                                                // a forward, a file, any handler: someone's
		tailnet.others = forward || len(web.Handlers) > 1 || len(web.Handlers) == 1 && root.Proxy == "" // besides the root's proxy
		tailnet.funnel = sv.AllowFunnel[tailnet.name+":443"]
		tailnet.unknown = false
	}
	return now()
}

// firstLine is the first line of a command's output, for a message.
func firstLine(out []byte) string {
	line, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	return strings.TrimSpace(line)
}

// TailscaleName is this machine's name on the tailnet when Tailscale can give it an HTTPS
// certificate, or "".
func TailscaleName() string { return tailnetState().name }

// TailscaleHTTPS is where the pages are on the tailnet over HTTPS, https://<name>, when
// Tailscale serves them there (tailscale serve, with its certificate) and only on the tailnet,
// or "".
func TailscaleHTTPS(port int) string {
	if st := tailnetState(); st.name != "" && st.serve == "http://127.0.0.1:"+strconv.Itoa(port) && !st.funnel {
		return "https://" + st.name
	}
	return ""
}

// ServeTailscaleHTTPS has Tailscale serve the pages over HTTPS at this machine's tailnet name,
// with its certificate: phones only allow notifications from a secure page. Something else
// Tailscale already serves on port 443 is left as it is.
func ServeTailscaleHTTPS(ctx context.Context, port int) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	st := tailnetState()
	target := "http://127.0.0.1:" + strconv.Itoa(port)
	switch {
	case st.name == "" && st.why != "":
		return fmt.Errorf("Tailscale did not say this machine's name: %s", st.why)
	case st.name == "":
		return fmt.Errorf("no HTTPS on the tailnet: turn on MagicDNS and HTTPS certificates in Tailscale's admin console")
	case st.unknown:
		return fmt.Errorf("Tailscale's serve setup cannot be read; nothing is changed")
	case st.funnel:
		return fmt.Errorf("Tailscale Funnel opens https://%s to the internet; the pages have no login, so they are not served there", st.name)
	case st.serve == target:
		return nil
	case st.taken:
		return fmt.Errorf("Tailscale already serves something on https://%s; it is left as it is", st.name)
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout) // the pages stopping stop it too
	defer cancel()
	if out, err := tailscaleCmd(ctx, tailscaleCLI(), "serve", "--bg", "--https=443", target).CombinedOutput(); err != nil {
		return fmt.Errorf("tailscale serve: %v: %s", err, strings.TrimSpace(string(out)))
	}
	tailnet.Lock()
	tailnet.at = time.Time{} // read it again
	tailnet.Unlock()
	return nil
}
