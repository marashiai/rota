package core

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// The organizer keeps the app up to date: once a day it asks GitHub for rota's latest release,
// and when that is newer than the one it runs, it downloads the release's disk image, checks it
// against the release's checksum, and puts the app in it in the installed one's place. Taking it
// is then what installing one by hand starts (update.go): the organizer restarts with it between
// shifts, or stops the running shift between its steps and resumes it in the new one, and the
// menu bar reopens as it. Only the app on an Apple Silicon Mac updates itself, as the releases
// hold only that; a rota built from source does not.

// Version is the release this rota is, such as v0.1.41, as main has it; "dev" for one built from
// source, which never updates itself.
var Version = "dev"

// releasesURL is where rota's releases are; tests replace it.
var releasesURL = "https://github.com/marashiai/rota/releases"

// releaseAsset is the app's disk image, the same name in every release (release.sh), and
// releaseSums its checksums.
const releaseAsset, releaseSums = "rota-macos-arm64.dmg", "SHA256SUMS"

// updateFirst is how long after it starts the organizer first looks for a new release, and
// updateEvery how often after that; updateRetry, after a look or an update that failed.
var updateFirst, updateEvery, updateRetry = 2 * time.Minute, 24 * time.Hour, time.Hour

// updatesHere says whether this machine can run the releases' app.
var updatesHere = runtime.GOOS == "darwin" && runtime.GOARCH == "arm64"

// updateClient fetches the releases: no cookies, no credentials, nothing of the user's.
var updateClient = &http.Client{Timeout: 10 * time.Minute}

// extractApp copies rota.app out of the disk image dmg to dest; tests replace it.
var extractApp = func(ctx context.Context, dmg, dest string) error {
	mnt := dest + ".mnt"
	if err := os.MkdirAll(mnt, 0o755); err != nil {
		return err
	}
	defer os.Remove(mnt)
	if out, err := exec.CommandContext(ctx, "hdiutil", "attach", "-nobrowse", "-readonly", "-noautoopen", "-quiet", "-mountpoint", mnt, dmg).CombinedOutput(); err != nil {
		return fmt.Errorf("opening the disk image: %v %s", err, strings.TrimSpace(string(out)))
	}
	defer exec.Command("hdiutil", "detach", "-quiet", "-force", mnt).Run() // not ctx's: it detaches also when the organizer stops
	if out, err := exec.CommandContext(ctx, "ditto", filepath.Join(mnt, "rota.app"), dest).CombinedOutput(); err != nil {
		return fmt.Errorf("copying rota.app out of the disk image: %v %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// appBundle is the rota.app that exe, a rota, is in, with symlinks resolved; "" when it is in none.
func appBundle(exe string) string {
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	dir := filepath.Dir(exe) // …/rota.app/Contents/MacOS
	if filepath.Base(dir) != "MacOS" || filepath.Base(filepath.Dir(dir)) != "Contents" {
		return ""
	}
	bundle := filepath.Dir(filepath.Dir(dir))
	if !strings.HasSuffix(bundle, ".app") {
		return ""
	}
	return bundle
}

var semver = regexp.MustCompile(`^v(\d+)\.(\d+)\.(\d+)$`)

// newer says whether release a is newer than release b, both like v0.1.41; false when either
// is not a release's version, such as dev.
func newer(a, b string) bool {
	x, y := semver.FindStringSubmatch(a), semver.FindStringSubmatch(b)
	if x == nil || y == nil {
		return false
	}
	for i := 1; i <= 3; i++ {
		m, _ := strconv.Atoi(x[i])
		n, _ := strconv.Atoi(y[i])
		if m != n {
			return m > n
		}
	}
	return false
}

// latestRelease is the version of rota's latest release, from where GitHub sends …/releases/latest.
func latestRelease(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, releasesURL+"/latest", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "rota/"+Version)
	client := *updateClient
	client.Timeout = time.Minute
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	resp.Body.Close()
	tag := path.Base(resp.Header.Get("Location")) // …/releases/tag/v0.1.41
	if resp.StatusCode/100 != 3 || !semver.MatchString(tag) {
		return "", fmt.Errorf("GitHub did not say which release is the latest (%s)", resp.Status)
	}
	return tag, nil
}

// download writes the release asset name of tag to file, and returns its SHA-256.
func download(ctx context.Context, tag, name, file string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, releasesURL+"/download/"+tag+"/"+name, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "rota/"+Version)
	resp, err := updateClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s of %s: %s", name, tag, resp.Status)
	}
	f, err := os.Create(file)
	if err != nil {
		return "", err
	}
	sum := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, sum), resp.Body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return hex.EncodeToString(sum.Sum(nil)), err
}

// Updatable is the rota.app this rota can update in its place; "" and why not when it cannot:
// one built from source, or on a Mac that is not the releases' kind.
func Updatable() (bundle, whyNot string) {
	exe, err := os.Executable()
	switch {
	case !semver.MatchString(Version):
		return "", "built from source: update it as you built it"
	case !updatesHere:
		return "", "the releases hold only the app for Apple Silicon Macs: update it from source"
	case err != nil:
		return "", err.Error()
	}
	if bundle = appBundle(exe); bundle == "" {
		return "", "not run from rota.app: update it as you installed it"
	}
	return bundle, ""
}

// LatestRelease is the version of rota's latest release, such as v0.1.43.
func LatestRelease(ctx context.Context) (string, error) { return latestRelease(ctx) }

// Newer says whether release a is newer than release b.
func Newer(a, b string) bool { return newer(a, b) }

// InstallRelease puts release tag's rota.app in the place of this rota's, as the organizer does
// once a day; the organizer and the menu bar then restart with it.
func InstallRelease(ctx context.Context, tag string) error {
	bundle, whyNot := Updatable()
	if bundle == "" {
		return fmt.Errorf("this rota cannot update itself: %s", whyNot)
	}
	return updateTo(ctx, tag, bundle)
}

// updateLock is held while an update is installed, by the organizer or the menu bar.
var updateLock = filepath.Join(filepath.Dir(organizerLock), "update.lock")

// updateTo puts release tag's rota.app in bundle's place, the rota.app installed: it downloads
// the release's disk image to a folder beside bundle, checks it against the release's checksum,
// copies the app out of it, checks that it runs and is tag, and then swaps the two. Whatever
// fails leaves bundle as it was. One update at a time: another under way is an error.
func updateTo(ctx context.Context, tag, bundle string) error {
	os.MkdirAll(filepath.Dir(updateLock), 0o755)
	lock, err := os.OpenFile(updateLock, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer lock.Close() // lets the lock go
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return errors.New("another update of rota is being installed")
	}
	stage := filepath.Join(filepath.Dir(bundle), ".rota-update")
	os.RemoveAll(stage) // what an update that was cut short left
	if err := os.MkdirAll(stage, 0o755); err != nil {
		return fmt.Errorf("%s cannot be written to, so rota cannot update itself there: %w", filepath.Dir(bundle), err)
	}
	defer os.RemoveAll(stage)
	if _, err := download(ctx, tag, releaseSums, filepath.Join(stage, releaseSums)); err != nil {
		return err
	}
	want := ""
	if f, err := os.Open(filepath.Join(stage, releaseSums)); err == nil {
		for sc := bufio.NewScanner(f); sc.Scan(); {
			if fields := strings.Fields(sc.Text()); len(fields) == 2 && strings.TrimPrefix(fields[1], "*") == releaseAsset {
				want = strings.ToLower(fields[0])
			}
		}
		f.Close()
	}
	if want == "" {
		return fmt.Errorf("%s of %s has no checksum for %s", releaseSums, tag, releaseAsset)
	}
	dmg := filepath.Join(stage, releaseAsset)
	got, err := download(ctx, tag, releaseAsset, dmg)
	if err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("%s of %s is not the one its checksum names: it was not installed", releaseAsset, tag)
	}
	app := filepath.Join(stage, "rota.app")
	if err := extractApp(ctx, dmg, app); err != nil {
		return err
	}
	out, err := exec.CommandContext(ctx, filepath.Join(app, "Contents", "MacOS", "rota"), "version").Output()
	if fields := strings.Fields(string(out)); err != nil || len(fields) < 2 || fields[0] != "rota" || fields[1] != tag {
		return fmt.Errorf("the rota.app of %s does not run here as %s: %v %s", tag, tag, err, strings.TrimSpace(string(out)))
	}
	old := filepath.Join(stage, "old.app")
	if err := os.Rename(bundle, old); err != nil {
		return fmt.Errorf("%s cannot be replaced, so rota cannot update itself there: %w", bundle, err)
	}
	if err := os.Rename(app, bundle); err != nil {
		if back := os.Rename(old, bundle); back != nil {
			return fmt.Errorf("installing %s: %v, and putting the old rota.app back: %v; it is in %s", tag, err, back, old)
		}
		return fmt.Errorf("installing %s: %w", tag, err)
	}
	return nil
}

// autoUpdate looks for a new release of rota now and then, for as long as the organizer runs,
// and installs one it finds in the app's place, while the team's auto_update setting lets it.
// A failure is logged once until it changes, and tried again after updateRetry.
func (o *organizer) autoUpdate(ctx context.Context, root, conf string) {
	bundle, _ := Updatable()
	if bundle == "" {
		return // built from source, or not the releases' kind of Mac: nothing to update from
	}
	warned := ""
	for wait := updateFirst; ; {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = updateEvery
		msg, err := o.updateOnce(ctx, root, conf, bundle)
		if err != nil {
			wait = updateRetry
			if err.Error() != warned {
				logf("warn: updating rota: %v", err)
			}
			warned = err.Error()
			continue
		}
		warned = ""
		if msg != "" {
			logf("%s", msg)
		}
	}
}

// updateOnce looks for a new release and installs it; it says what it installed, "" for nothing.
func (o *organizer) updateOnce(ctx context.Context, root, conf, bundle string) (string, error) {
	if t, err := Open(root, conf); err != nil || !t.AutoUpdate {
		return "", nil // off, or the settings are being fixed: the organizer says so itself
	}
	if pending, _ := o.self.check(time.Now()); pending {
		return "", nil // another rota is already installed, by hand: that one goes first
	}
	tag, err := latestRelease(ctx)
	if err != nil {
		return "", fmt.Errorf("looking for a new release: %w", err)
	}
	if !newer(tag, Version) {
		return "", nil
	}
	logf("rota %s is out: installing it in %s", tag, bundle)
	if err := updateTo(ctx, tag, bundle); err != nil {
		if ctx.Err() != nil {
			return "", nil
		}
		return "", err
	}
	return fmt.Sprintf("installed rota %s in the place of %s", tag, Version), nil
}
