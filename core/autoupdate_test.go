package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// fakeApp writes a rota.app at dir whose rota says it is version.
func fakeApp(t *testing.T, dir, version string) {
	t.Helper()
	exe := filepath.Join(dir, "Contents", "MacOS", "rota")
	write(t, exe, fmt.Sprintf("#!/bin/sh\necho 'rota %s abc1234, built today'\necho %s\n", version, exe))
	os.Chmod(exe, 0o755)
}

// versionOf is what the rota of the rota.app at bundle says it is.
func versionOf(t *testing.T, bundle string) string {
	t.Helper()
	out, err := exec.Command(filepath.Join(bundle, "Contents", "MacOS", "rota"), "version").Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.Fields(string(out))[1]
}

// fakeReleases serves rota's releases with latest as the latest, whose disk image is dmg and
// whose checksums are sums ("" for dmg's own); the disk image "holds" a rota.app that says it is
// inside, which extractApp writes.
func fakeReleases(t *testing.T, latest, dmg, sums, inside string) *[]string {
	t.Helper()
	if sums == "" {
		h := sha256.Sum256([]byte(dmg))
		sums = hex.EncodeToString(h[:]) + "  " + releaseAsset + "\n"
	}
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.Method+" "+r.URL.Path+" "+r.Header.Get("User-Agent"))
		switch r.URL.Path {
		case "/releases/latest":
			http.Redirect(w, r, "/releases/tag/"+latest, http.StatusFound)
		case "/releases/download/" + latest + "/" + releaseSums:
			fmt.Fprint(w, sums)
		case "/releases/download/" + latest + "/" + releaseAsset:
			fmt.Fprint(w, dmg)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	wasURL, wasExtract, wasVersion := releasesURL, extractApp, Version
	t.Cleanup(func() { releasesURL, extractApp, Version = wasURL, wasExtract, wasVersion })
	releasesURL = srv.URL + "/releases"
	extractApp = func(_ context.Context, file, dest string) error {
		if b, _ := os.ReadFile(file); string(b) != dmg {
			return fmt.Errorf("not the disk image: %q", b)
		}
		fakeApp(t, dest, inside)
		return nil
	}
	return &asked
}

// Once a day the organizer asks GitHub for rota's latest release; a newer one than it runs is
// downloaded, checked against the release's checksum and put in the installed app's place, which
// the organizer then restarts with, as with one installed by hand.
func TestRotaInstallsItsNewReleaseItself(t *testing.T) {
	team := doorTeam(t)
	asked := fakeReleases(t, "v0.1.41", "the disk image", "", "v0.1.41")
	Version = "v0.1.40"
	bundle := filepath.Join(t.TempDir(), "Applications", "rota.app")
	fakeApp(t, bundle, "v0.1.40")
	o := &organizer{Config: team.Config}

	said, err := o.updateOnce(context.Background(), team.Root, team.File, bundle)
	if err != nil || said != "installed rota v0.1.41 in the place of v0.1.40" {
		t.Fatalf("a newer release is installed: %q %v", said, err)
	}
	if got := versionOf(t, bundle); got != "v0.1.41" {
		t.Fatalf("the app is the new release's: %s", got)
	}
	if entries, _ := os.ReadDir(filepath.Dir(bundle)); len(entries) != 1 {
		t.Fatalf("nothing but the app is left beside it: %v", entries)
	}
	for _, a := range *asked {
		if !strings.HasSuffix(a, " rota/v0.1.40") {
			t.Fatalf("rota says only that it is rota, and which: %q", a)
		}
	}

	Version = "v0.1.41" // the organizer restarted with it
	*asked = nil
	if said, err := o.updateOnce(context.Background(), team.Root, team.File, bundle); said != "" || err != nil || len(*asked) != 1 {
		t.Fatalf("the latest release, running, is not downloaded again: %q %v %q", said, err, *asked)
	}
	Version = "v0.2.0" // one newer than the latest, such as a build of the next release
	if said, err := o.updateOnce(context.Background(), team.Root, team.File, bundle); said != "" || err != nil {
		t.Fatalf("an older release does not replace a newer rota: %q %v", said, err)
	}
	if got := versionOf(t, bundle); got != "v0.1.41" {
		t.Fatalf("the app stays: %s", got)
	}
}

// What fails leaves the app as it was: a disk image that is not the one the release's checksum
// names, an app in it that does not say it is the release, and a team that turned updates off.
func TestAnUpdateThatFailsLeavesTheAppAsItWas(t *testing.T) {
	team := doorTeam(t)
	bundle := filepath.Join(t.TempDir(), "Applications", "rota.app")
	fakeApp(t, bundle, "v0.1.40")
	o := &organizer{Config: team.Config}
	try := func(why, want string) {
		t.Helper()
		said, err := o.updateOnce(context.Background(), team.Root, team.File, bundle)
		if said != "" || err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: %q %v", why, said, err)
		}
		if got := versionOf(t, bundle); got != "v0.1.40" {
			t.Fatalf("%s: the app stays as it was: %s", why, got)
		}
		if entries, _ := os.ReadDir(filepath.Dir(bundle)); len(entries) != 1 {
			t.Fatalf("%s: nothing is left beside the app: %v", why, entries)
		}
	}

	fakeReleases(t, "v0.1.41", "the disk image", strings.Repeat("0", 64)+"  "+releaseAsset+"\n", "v0.1.41")
	Version = "v0.1.40"
	try("a disk image its checksum does not name", "is not the one its checksum names")

	fakeReleases(t, "v0.1.41", "the disk image", "", "v0.1.39")
	Version = "v0.1.40"
	try("an app that is another release", "does not run here as v0.1.41")

	fakeReleases(t, "v0.1.41", "the disk image", "", "v0.1.41")
	Version = "v0.1.40"
	other, _ := os.OpenFile(updateLock, os.O_CREATE|os.O_RDWR, 0o644)
	syscall.Flock(int(other.Fd()), syscall.LOCK_EX) // the menu bar installs it as the organizer looks
	try("one update at a time", "another update of rota is being installed")
	other.Close()

	write(t, filepath.Join(team.Root, "rota.conf"), "usage: off\nlisten: off\nauto_update: false\n")
	if said, err := o.updateOnce(context.Background(), team.Root, team.File, bundle); said != "" || err != nil || versionOf(t, bundle) != "v0.1.40" {
		t.Fatalf("with auto_update off, nothing is installed: %q %v", said, err)
	}
}

func TestOnlyAReleasedAppUpdatesItself(t *testing.T) {
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	fakeApp(t, filepath.Join(dir, "rota.app"), "v0.1.40")
	write(t, filepath.Join(dir, "src", "rota"), "")
	os.Symlink(filepath.Join(dir, "rota.app", "Contents", "MacOS", "rota"), filepath.Join(dir, "link"))
	for exe, want := range map[string]string{
		filepath.Join(dir, "link"):        filepath.Join(dir, "rota.app"), // ~/.local/bin/rota
		filepath.Join(dir, "src", "rota"): "",                             // built from source
	} {
		if got := appBundle(exe); got != want {
			t.Fatalf("%s is in the app %q, not %q", exe, want, got)
		}
	}
	for _, c := range []struct {
		a, b string
		want bool
	}{{"v0.1.41", "v0.1.40", true}, {"v0.2.0", "v0.1.99", true}, {"v0.1.10", "v0.1.9", true},
		{"v0.1.40", "v0.1.40", false}, {"v0.1.39", "v0.1.40", false}, {"v0.1.41", "dev", false}} {
		if newer(c.a, c.b) != c.want {
			t.Fatalf("%s is newer than %s: %v", c.a, c.b, c.want)
		}
	}
}
