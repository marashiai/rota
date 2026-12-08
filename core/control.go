package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The organizer's door. While it runs, the organizer answers on a Unix socket of the team's
// (sockPath). That an organizer runs means that it answers there: never that a pid it once had
// still exists, which after a reboot may be any other process's. What the human asks of it for
// now (Run now, cancel the shift, stop) goes to it there and is answered at once, or refused when
// no organizer answers, never left in the team folder for one that may never come.

const (
	sockName = ".rota.sock"
	sockMax  = 100 // a socket's address holds 104 bytes on macOS, 108 on Linux
)

// pingTimeout is how long an organizer has to say it runs, controlTimeout to answer a request;
// tests shorten them.
var pingTimeout, controlTimeout = 2 * time.Second, 10 * time.Second

// stopWait is how long StopOrganizer waits for the organizer to end: its running shift is stopped
// and recorded first. Tests shorten it.
var stopWait = 30 * time.Second

// ErrNotRunning is what a request to the organizer gets when none answers.
var ErrNotRunning = errors.New("the organizer is not running; start it first")

// errSilent is what it gets from an organizer that holds its socket and does not answer.
var errSilent = errors.New("the organizer does not answer")

// sockPath is where the team's organizer answers: in the team folder, or where that path is too
// long for a socket's address, in a folder of the user's own, under a name made from the team
// folder. Every process of the team computes the same.
func (c *Config) sockPath() string {
	root := c.Root
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	p := filepath.Join(root, sockName)
	if len(p) <= sockMax {
		return p
	}
	h := fnv.New64a()
	h.Write([]byte(root))
	name := fmt.Sprintf("rota-%x.sock", h.Sum64())
	var dirs []string
	if dir, err := os.UserCacheDir(); err == nil {
		dirs = append(dirs, filepath.Join(dir, "rota"))
	}
	dirs = append(dirs, os.TempDir(), "/tmp")
	for _, dir := range dirs {
		if p := filepath.Join(dir, name); len(p) <= sockMax {
			return p
		}
	}
	return filepath.Join("/tmp", name)
}

// ping is the organizer's answer to whether it runs.
type ping struct {
	Pid       int       `json:"pid"`
	StartedAt time.Time `json:"started_at"`
}

// door is what an organizer does at the human's request, beside answering that it runs.
type door struct {
	started time.Time
	cancel  func(agent string) error // stops the agent's running shift, any running shift for ""
	stop    func()                   // ends the organizer
}

// listenDoor takes the team's socket. One left by an organizer that ended without taking it away
// (a reboot, a crash) is removed first: the caller holds the machine's organizer lock, so no
// organizer answers on it.
func listenDoor(c *Config) (net.Listener, error) {
	p := c.sockPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return nil, err
	}
	os.Remove(p)
	ln, err := net.Listen("unix", p)
	if err != nil {
		return nil, err
	}
	os.Chmod(p, 0o600) // this user's processes only, as the team folder's files are
	return ln, nil
}

// serveDoor answers on ln until the server is closed, which takes the socket away.
func (c *Config) serveDoor(ln net.Listener, d door) *http.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ping", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(ping{Pid: os.Getpid(), StartedAt: d.started})
	})
	mux.HandleFunc("POST /run", func(w http.ResponseWriter, r *http.Request) {
		t, err := Open(c.Root, c.File) // the agents as they are now
		if err == nil {
			err = t.RunNow(r.FormValue("agent"))
		}
		answerDoor(w, err)
	})
	mux.HandleFunc("POST /cancel", func(w http.ResponseWriter, r *http.Request) {
		answerDoor(w, d.cancel(r.FormValue("agent")))
	})
	mux.HandleFunc("POST /stop", func(w http.ResponseWriter, r *http.Request) {
		answerDoor(w, nil) // first: the organizer may close its door before this request ends
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		logf("stopped at the operator's request")
		d.stop()
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go srv.Serve(ln)
	return srv
}

func answerDoor(w http.ResponseWriter, err error) {
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	io.WriteString(w, "ok\n")
}

// StandIn has this process answer as the team's organizer, until close: Live sees an organizer,
// Run now is taken (the request waits on disk, as the organizer's own does), and a cancel finds no
// shift. It schedules nothing: it stands in for an organizer, for a test.
func (c *Config) StandIn() (close func(), err error) {
	ln, err := listenDoor(c)
	if err != nil {
		return nil, err
	}
	var srv *http.Server
	srv = c.serveDoor(ln, door{
		started: time.Now(),
		cancel:  func(string) error { return errors.New("no shift is running") },
		stop:    func() { go srv.Close() },
	})
	return func() { srv.Close() }, nil
}

// dialError is a request that never reached an organizer: nothing listens on the socket.
type dialError struct{ error }

func (e dialError) Unwrap() error { return e.error }

// call asks the team's organizer, over its socket: a GET without form, else a POST. It returns
// the answer, ErrNotRunning when no organizer answers there, errSilent when one holds the socket
// and does not answer within timeout, or the organizer's refusal.
func (c *Config) call(path string, form url.Values, timeout time.Duration) ([]byte, error) {
	client := &http.Client{Timeout: timeout, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			conn, err := d.DialContext(ctx, "unix", c.sockPath())
			if err != nil {
				return nil, dialError{err}
			}
			return conn, nil
		},
		DisableKeepAlives: true,
	}}
	var resp *http.Response
	var err error
	if form == nil {
		resp, err = client.Get("http://organizer" + path)
	} else {
		resp, err = client.PostForm("http://organizer"+path, form)
	}
	if err != nil {
		var de dialError
		if errors.As(err, &de) {
			return nil, ErrNotRunning
		}
		return nil, errSilent
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New(strings.TrimSpace(string(b)))
	}
	return b, nil
}

// Live is the running organizer's last snapshot, or nil when none runs: when none answers on the
// team's socket. One that answers and has not written its snapshot for over two minutes, or holds
// its socket and does not answer, is marked Stale.
func (c *Config) Live() *Status {
	b, err := c.call("/ping", nil, pingTimeout)
	var p ping
	if errors.Is(err, ErrNotRunning) || err == nil && (json.Unmarshal(b, &p) != nil || p.Pid == 0) {
		return nil
	}
	var st Status
	snap, rerr := os.ReadFile(c.Path(stateFile))
	known := rerr == nil && json.Unmarshal(snap, &st) == nil && st.Pid != 0
	switch {
	case err != nil: // it holds the socket, and does not answer
		if !known {
			return nil
		}
		st.Stale = true
	case !known || st.Pid != p.Pid: // the snapshot is an earlier organizer's: this one has not written its first
		st = Status{Time: time.Now(), Pid: p.Pid, StartedAt: p.StartedAt}
	default:
		st.Stale = time.Since(st.Time) > 2*time.Minute
	}
	if c.Usage == "off" {
		st.UsageError = "" // set off since the organizer's last look: nothing waits for it now
	}
	return &st
}

// AwaitLive is Live, asked again for up to d while no organizer answers: one that restarts with a
// newly installed rota answers again within moments.
func (c *Config) AwaitLive(d time.Duration) *Status {
	for end := time.Now().Add(d); ; time.Sleep(250 * time.Millisecond) {
		if st := c.Live(); st != nil || !time.Now().Before(end) {
			return st
		}
	}
}
