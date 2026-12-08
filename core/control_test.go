package core

import (
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// atWork has the agent's shift run and take notes, as the process that runs a shift does, until
// the test ends or its steer file is removed.
func atWork(t *testing.T, team *Team, agent string) {
	t.Helper()
	t.Cleanup(team.holdSteer(agent))
}

// organizerAnswers has this process answer as the team's organizer until the test ends.
func organizerAnswers(t *testing.T, c *Config) {
	t.Helper()
	stop, err := c.StandIn()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
}

func doorTeam(t *testing.T) *Team {
	t.Helper()
	root := t.TempDir()
	write(t, filepath.Join(root, "rota.conf"), "usage: off\nlisten: off\n")
	write(t, filepath.Join(root, "agents", "release.md"), "---\nenabled: true\nmanual: true\n---\nrelease\n")
	write(t, filepath.Join(root, "agents", "idle.md"), "---\nenabled: false\n---\nidle\n")
	return open(t, root)
}

// The Mac rebooted while the organizer ran: its snapshot stayed, with its pid, and another process
// took the pid. No organizer answers, so none runs: Run now, a cancel and a stop are refused, and
// no request is left in the team folder for an organizer that may never come.
func TestAnOrganizerRunsOnlyWhileItAnswers(t *testing.T) {
	team := doorTeam(t)
	b, _ := json.Marshal(Status{Time: time.Now(), Pid: os.Getpid(), StartedAt: time.Now().Add(-96 * time.Hour)}) // a live pid, not an organizer's
	write(t, team.Path(stateFile), string(b))
	if live := team.Live(); live != nil {
		t.Fatalf("a snapshot whose pid another process has is an organizer: %+v", live)
	}
	if st := team.Status(time.Now()); st.Organizer() != "not running" {
		t.Fatalf("the status: %q", st.Organizer())
	}
	if _, err := team.AskToRun("release", team.Status(time.Now())); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("Run now with no organizer: %v", err)
	}
	if err := team.RequestRun(""); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("the next shift with no organizer: %v", err)
	}
	for _, left := range []string{filepath.Join(team.askedDir(), "release"), team.kickFile()} {
		if _, err := os.Stat(left); err == nil {
			t.Fatalf("a request was left for an organizer that may never come: %s", left)
		}
	}
	if err := team.CancelShift(""); err == nil || !strings.Contains(err.Error(), "no shift is running") {
		t.Fatalf("a cancel with no organizer: %v", err)
	}
	if err := team.StopOrganizer(); err == nil || !strings.Contains(err.Error(), "no organizer is running") {
		t.Fatalf("a stop with no organizer: %v", err)
	}
}

// A socket an organizer left behind (a crash, a reboot) answers nothing, and the next organizer
// takes its place.
func TestASocketLeftBehindIsNoOrganizer(t *testing.T) {
	team := doorTeam(t)
	ln, err := net.Listen("unix", team.sockPath())
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	ln.Close() // gone, as a process that died is, its socket file left
	if _, err := os.Stat(team.sockPath()); err != nil {
		t.Fatalf("the socket file is left: %v", err)
	}
	if team.Live() != nil {
		t.Fatal("a socket left behind is an organizer")
	}
	organizerAnswers(t, team.Config)
	live := team.Live()
	if live == nil || live.Pid != os.Getpid() || live.Stale {
		t.Fatalf("the organizer that took the socket over runs: %+v", live)
	}
}

// One that answers runs, and takes Run now itself: the agent is asked for; an unknown agent and a
// disabled one are refused. A snapshot an earlier organizer wrote is not this one's.
func TestTheOrganizerTakesRunNowAtItsDoor(t *testing.T) {
	team := doorTeam(t)
	b, _ := json.Marshal(Status{Time: time.Now().Add(-time.Hour), Pid: 1, Next: "someone"}) // an earlier organizer's
	write(t, team.Path(stateFile), string(b))
	organizerAnswers(t, team.Config)
	live := team.Live()
	if live == nil || live.Pid != os.Getpid() || live.Stale || live.Next != "" {
		t.Fatalf("this organizer, without the earlier one's snapshot: %+v", live)
	}
	said, err := team.AskToRun("release", team.Status(time.Now()))
	if err != nil || !strings.Contains(said, "release") {
		t.Fatalf("Run now: %q %v", said, err)
	}
	if !team.Asked()["release"] || !team.askedByHand()["release"] {
		t.Fatalf("release is asked for, by the human: %v", team.Asked())
	}
	if _, err := os.Stat(team.kickFile()); err != nil {
		t.Fatalf("the organizer looks at once: %v", err)
	}
	if err := team.RequestRun("nobody"); err == nil || errors.Is(err, ErrNotRunning) {
		t.Fatalf("an unknown agent is refused by the organizer: %v", err)
	}
	if err := team.RequestRun("idle"); err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("a disabled agent: %v", err)
	}
	if err := team.CancelShift(""); err == nil || !strings.Contains(err.Error(), "no shift is running") {
		t.Fatalf("a cancel with no shift: %v", err)
	}
}

// An organizer that holds its socket and does not answer runs, silent; with no snapshot of its own
// nothing is known of it.
func TestASilentOrganizerIsStale(t *testing.T) {
	ping, control := pingTimeout, controlTimeout
	pingTimeout, controlTimeout = 200*time.Millisecond, 300*time.Millisecond
	defer func() { pingTimeout, controlTimeout = ping, control }()
	team := doorTeam(t)
	ln, err := listenDoor(team.Config) // listens, and never answers
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if team.Live() != nil {
		t.Fatal("a silent organizer without a snapshot is known")
	}
	b, _ := json.Marshal(Status{Time: time.Now(), Pid: 4242})
	write(t, team.Path(stateFile), string(b))
	if live := team.Live(); live == nil || !live.Stale || live.Pid != 4242 {
		t.Fatalf("a silent organizer is stale: %+v", live)
	}
	if err := team.RequestRun("release"); err == nil || errors.Is(err, ErrNotRunning) {
		t.Fatalf("Run now to a silent organizer says it does not answer: %v", err)
	}
}

// A team folder deep in the file system still has a socket: elsewhere, the same for every process.
func TestALongTeamFolderHasItsSocketElsewhere(t *testing.T) {
	root := filepath.Join(t.TempDir(), strings.Repeat("a-team-folder-far-down-", 6))
	write(t, filepath.Join(root, "rota.conf"), "usage: off\nlisten: off\n")
	team := open(t, root)
	p := team.sockPath()
	if len(p) > sockMax || strings.HasPrefix(p, root) {
		t.Fatalf("a socket path a socket cannot have: %s", p)
	}
	if other := open(t, root); other.sockPath() != p {
		t.Fatalf("two processes, two sockets: %s %s", p, other.sockPath())
	}
	short, err := os.MkdirTemp("", "rota")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(short) })
	if p := (&Config{Root: short}).sockPath(); p != filepath.Join(short, sockName) {
		t.Fatalf("a team folder's own socket: %s", p)
	}
	organizerAnswers(t, team.Config)
	if team.Live() == nil {
		t.Fatal("the organizer of a long team folder does not answer")
	}
}

// The organizer answers while it runs, and a stop at its door ends it, as Ctrl-C does: it answers
// until it has ended, and its socket goes with it.
func TestStoppingTheOrganizerAtItsDoor(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "rota.conf"), "usage: off\nlisten: off\ncommit: false\nweb: off\n")
	write(t, filepath.Join(root, "agents", "alpha.md"), "---\nenabled: false\n---\nalpha\n")
	team := open(t, root)
	ctxDone := make(chan error, 1)
	go func() { ctxDone <- Organize(t.Context(), root, "rota.conf") }()
	waitFor(t, "the organizer to answer", func() bool { return team.Live() != nil })
	if live := team.Live(); live.Pid != os.Getpid() || live.StartedAt.IsZero() {
		t.Fatalf("the organizer's own answer: %+v", live)
	}
	if err := team.StopOrganizer(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-ctxDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the organizer did not end")
	}
	if team.Live() != nil {
		t.Fatal("a stopped organizer answers")
	}
	if _, err := os.Stat(team.sockPath()); !os.IsNotExist(err) {
		t.Fatalf("its socket is left: %v", err)
	}
}

// A shift takes notes while the process that runs it holds its steer file: not when the file was
// left by a shift that died, even with a pid in it that a live process has, nor once it is gone.
func TestAShiftTakesNotesWhileItsProcessHoldsIt(t *testing.T) {
	team := doorTeam(t)
	if team.Steerable("release") {
		t.Fatal("no shift, steerable")
	}
	os.MkdirAll(team.Path(steerDir), 0o755)
	os.WriteFile(team.steerFile("release"), []byte(strconv.Itoa(os.Getpid())), 0o644) // left by a shift that died
	if team.Steerable("release") {
		t.Fatal("a steer file a dead shift left, with a live pid in it, takes notes")
	}
	release := team.holdSteer("release")
	if !team.Steerable("release") || !team.Steerable("release") {
		t.Fatal("a running shift takes no notes")
	}
	if b, _ := os.ReadFile(team.steerFile("release")); string(b) != strconv.Itoa(os.Getpid()) {
		t.Fatalf("the steer file names its process: %q", b)
	}
	if fi, err := os.Stat(team.steerFile("release")); err != nil || time.Since(fi.ModTime()) > time.Minute {
		t.Fatalf("the steer file's time is when the shift began: %v", err)
	}
	release()
	if team.Steerable("release") {
		t.Fatal("an ended shift takes notes")
	}
	if _, err := os.Stat(team.steerFile("release")); !os.IsNotExist(err) {
		t.Fatalf("an ended shift leaves its steer file: %v", err)
	}
}
