//go:build darwin

// Package tray is rota in the macOS menu bar: the organizer's state at a glance, every agent
// with its settings and controls, and the team's controls. It reads the organizer's snapshot
// and acts through the core, like every other front end.
package tray

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"fyne.io/systray"
	"golang.org/x/sys/unix"

	"rota/core"
	"rota/icon"
)

// active is the running menu, for the notifications' answers.
var active *tray

type tray struct {
	mu         sync.Mutex // menu actions and refreshes, one at a time
	ctx        context.Context
	root, conf string
	exe        string
	t          *core.Team
	problem    string           // why the team folder could not be read, shown in the menu
	organizer  int              // the pid of an organizer the tray started, or the menu it replaced: stopped when it quits, if it is still the organizer
	self       *core.SelfUpdate // another rota installed in this one's place
	web        *exec.Cmd        // an rota web the tray started: stopped when it quits
	names      string           // the agents the menu was built for, in its order, each with whether it is on
	agents     map[string]*agentMenu
	status     *systray.MenuItem // what the team does now
	budget     *systray.MenuItem // how much of its budget is used
	start      *systray.MenuItem // while the organizer is off
	pause      *systray.MenuItem // while it runs, as Run next shift now does
	kick       *systray.MenuItem //
	cancel     *systray.MenuItem // only while a shift runs
	stop       *systray.MenuItem // under More, while the organizer runs
	claude     *systray.MenuItem // under More: Claude's usage
	hosts      *systray.MenuItem // under More: the hosts
	version    *systray.MenuItem // which rota this is, and how its last check for updates went
	updates    *systray.MenuItem // Check for updates, while this rota can update itself
	updating   bool              // a check for updates, or the install of one, is under way
	updateSaid string            // how the last check went, at updateAt
	updateAt   time.Time
	questions  []core.Question      // open, as last read
	qids       string               // the questions the menu was built for
	notified   map[string]bool      // questions with a notification up
	answered   map[string]time.Time // agents' answers with a notification up, by its id: answerPrefix and the review's page
	chatTold   time.Time            // the newest of what was said in the chat that the Mac heard of, or when the menu started
	chats      map[string]time.Time // chats with a notification up, by its id (chatPrefix and the chat): what it was said at
	off        bool                 // macOS has rota's notifications turned off
}

type agentMenu struct {
	item                *systray.MenuItem
	detail, share, last *systray.MenuItem // what it does or waits for, its use of the budget, its last run
	model, effort       *systray.MenuItem // titled with its value, its choices beneath
	enabled, paused     *systray.MenuItem
	models, efforts     map[string]*systray.MenuItem
	look                string // the dot it shows
}

// Run puts rota in the menu bar until it is quit or ctx ends. exe is this program, which
// the menu runs for the organizer and the pages; inBundle says it runs as rota.app.
func Run(ctx context.Context, root, conf, exe string, inBundle bool) (err error) {
	tr := &tray{ctx: ctx, root: root, conf: conf, exe: exe, notified: map[string]bool{}, answered: map[string]time.Time{},
		chatTold: time.Now(), chats: map[string]time.Time{}, self: core.WatchSelfUpdate()}
	active = tr
	if pid, err := strconv.Atoi(os.Getenv(organizerEnv)); err == nil { // the menu this one replaced started it
		os.Unsetenv(organizerEnv)
		tr.organizer = pid
	}
	if abs, err := filepath.Abs(root); err == nil {
		tr.root = abs
	}
	if tr.t, err = core.Open(root, conf); err != nil { // a new machine: the menu still runs, and says what to do
		tr.t, tr.problem = &core.Team{Config: core.DefaultConfig(tr.root)}, err.Error()
	}
	systray.Run(func() { tr.ready(inBundle) }, func() {})
	return nil
}

func (tr *tray) ready(inBundle bool) {
	glyph := icon.PNG(32, "template") // the menu bar shows it at 16 points: 32 pixels on a Retina screen
	systray.SetTemplateIcon(glyph, glyph)
	if inBundle {
		InstallCommand(tr.exe) // the app is the install: the terminal command is the app
		setupNotifications()
	}
	tr.mu.Lock()
	tr.build()
	if tr.t.TrayAutostart && tr.t.AwaitLive(3*time.Second) == nil { // one restarting with a new rota answers again within moments
		tr.toggleOrganizer()
	}
	tr.mu.Unlock()
	go func() {
		for {
			tr.mu.Lock()
			tr.update()
			tr.refresh()
			tr.mu.Unlock()
			select {
			case <-tr.ctx.Done():
				tr.mu.Lock()
				tr.quit()
				tr.mu.Unlock()
				return
			case <-time.After(2 * time.Second):
			}
		}
	}()
}

func options(key string) []string {
	for _, f := range core.AgentFields {
		if f.Key == key {
			return append([]string{""}, f.Options()...)
		}
	}
	return nil
}

// menuOrder is the team's agents as the menu lists them: those that are on, in the team's
// order, then those that are off; key says that order, and changes when it does.
func menuOrder(agents []*core.Agent) (out []*core.Agent, key string) {
	for _, on := range []bool{true, false} {
		for _, a := range agents {
			if a.Enabled == on {
				out, key = append(out, a), key+a.Name+map[bool]string{true: "+", false: "-"}[on]
			}
		}
	}
	return out, key
}

// build lays the menu out: what the team does, the questions that wait for you, one line per
// agent with its details and controls beneath it, the pages, the team's controls, and the rest
// under More.
func (tr *tray) build() {
	systray.ResetMenu()
	tr.status = systray.AddMenuItem("rota", "")
	tr.status.Disable()
	tr.budget = systray.AddMenuItem("", "")
	tr.budget.Disable()
	systray.AddSeparator()
	if len(tr.questions) > 0 {
		for _, q := range tr.questions {
			q := q
			item := systray.AddMenuItem(q.Agent+": "+core.FirstLine(q.Text, 60), q.Text)
			item.SetIcon(dot("needs"))
			tr.handle(item, func() { tr.answer(q) })
		}
		if tr.off {
			off := systray.AddMenuItem("Notifications are off: allow rota in System Settings, Notifications", "")
			off.Disable()
		}
		systray.AddSeparator()
	}
	var agents []*core.Agent
	agents, tr.names = menuOrder(tr.t.Agents)
	tr.agents = map[string]*agentMenu{}
	for _, ag := range agents {
		name := ag.Name
		m := &agentMenu{item: systray.AddMenuItem(name, ""), models: map[string]*systray.MenuItem{}, efforts: map[string]*systray.MenuItem{}}
		m.detail = m.item.AddSubMenuItem("", "")
		m.share = m.item.AddSubMenuItem("", "")
		m.last = m.item.AddSubMenuItem("", "")
		for _, info := range []*systray.MenuItem{m.detail, m.share, m.last} {
			info.Disable()
		}
		m.item.AddSeparator()
		tr.handle(m.item.AddSubMenuItem("Run now", "ahead of every agent you did not ask for: its interval and hours skipped; the team pool still applies"), func() { tr.runNow(name) })
		tr.handle(m.item.AddSubMenuItem("Latest run", "its report and transcript"), func() {
			if trs := tr.t.Transcripts(name); len(trs) > 0 {
				tr.openPage("/#run:" + filepath.Base(filepath.Dir(trs[0].Path)) + "/" + strings.TrimSuffix(filepath.Base(trs[0].Path), ".jsonl"))
			} else {
				tr.openPage("/#agent:" + name)
			}
		})
		tr.handle(m.item.AddSubMenuItem("Leave a note…", "to it, or about a pull request or issue it works on; its running shift gets it after its current step"), func() { tr.note(name) })
		m.item.AddSeparator()
		m.model, m.effort = m.item.AddSubMenuItem("Model", ""), m.item.AddSubMenuItem("Effort", "")
		for _, kind := range []struct {
			key   string
			sub   *systray.MenuItem
			items map[string]*systray.MenuItem
		}{{"model", m.model, m.models}, {"effort", m.effort, m.efforts}} {
			for _, v := range options(kind.key) {
				if kind.items[v] != nil {
					continue
				}
				key, v := kind.key, v
				kind.items[v] = kind.sub.AddSubMenuItemCheckbox(or(v, "default"), "", false)
				tr.handle(kind.items[v], func() { tr.set(name, key, v) })
			}
		}
		m.paused = m.item.AddSubMenuItemCheckbox("Paused", "its running shift finishes, no new one starts", tr.t.PausedAgents()[name])
		tr.handle(m.paused, func() {
			if tr.t.PausedAgents()[name] {
				tr.t.ResumeAgent(name)
			} else {
				tr.t.PauseAgent(name)
			}
		})
		m.enabled = m.item.AddSubMenuItemCheckbox("Enabled", "", ag.Enabled)
		tr.handle(m.enabled, func() {
			if a := tr.t.Agent(name); a != nil { // it may have been removed since the menu was built
				tr.set(name, "enabled", fmt.Sprint(!a.Enabled))
			}
		})
		m.item.AddSeparator()
		tr.handle(m.item.AddSubMenuItem("Open work folder", ""), func() { open(tr.t.Path(ag.WorkDir)) })
		tr.agents[name] = m
	}
	systray.AddSeparator()
	tr.handle(systray.AddMenuItem("Inbox", "what waits for you, and what the team did"), func() { tr.openPage("/") })
	tr.handle(systray.AddMenuItem("Team", "the organizer, the agents and their runs"), func() { tr.openPage("/#team") })
	tr.handle(systray.AddMenuItem("Today's report", ""), func() { tr.openPage("/reports/") })
	systray.AddSeparator()
	tr.start = systray.AddMenuItem("Start organizer", "it runs the shifts and serves the pages")
	tr.handle(tr.start, tr.toggleOrganizer)
	tr.pause = systray.AddMenuItem("Pause team", "the running shift finishes; no new shift starts")
	tr.handle(tr.pause, func() {
		if tr.t.Paused() {
			tr.t.Unpause()
		} else {
			tr.t.Pause()
		}
	})
	tr.kick = systray.AddMenuItem("Run next shift now", "")
	tr.handle(tr.kick, func() { tr.runNow("") })
	tr.cancel = systray.AddMenuItem("Stop current shift", "")
	tr.handle(tr.cancel, func() {
		if err := tr.t.CancelShift(""); err != nil {
			notify("rota-cancel", "Stop current shift", err.Error(), false)
		}
	})
	systray.AddSeparator()
	more := systray.AddMenuItem("More", "")
	tr.stop = more.AddSubMenuItem("Stop organizer", "no shift runs until it starts again")
	tr.handle(tr.stop, tr.toggleOrganizer)
	tr.handle(more.AddSubMenuItem("Open team folder", ""), func() { open(tr.root) })
	tr.handle(more.AddSubMenuItem("Install terminal command", "links rota and gloss in ~/.local/bin to this app"), func() {
		if link, err := InstallCommand(tr.exe); err == nil {
			tr.status.SetTitle("Terminal command installed: " + link)
		} else {
			tr.status.SetTitle(upperFirst(err.Error()))
		}
	})
	tr.handle(more.AddSubMenuItem("Reset password…", "of the pages, when it is forgotten: whoever opens them next chooses a new one"), tr.resetPassword)
	more.AddSeparator()
	tr.claude, tr.hosts = more.AddSubMenuItem("", ""), more.AddSubMenuItem("", "")
	tr.claude.Disable()
	tr.hosts.Disable()
	systray.AddSeparator()
	tr.version = systray.AddMenuItem("rota "+core.Version, "")
	tr.version.Disable()
	tr.updates = systray.AddMenuItem("Check for updates", "installs rota's latest release if it is newer; the menu and the organizer restart with it, a running shift resumes in it")
	tr.handle(tr.updates, tr.checkForUpdates)
	tr.handle(systray.AddMenuItem("Quit rota", "also stops an organizer the menu started"), tr.quit)
}

func (tr *tray) handle(item *systray.MenuItem, f func()) {
	go func() {
		for range item.ClickedCh {
			tr.mu.Lock()
			f()
			tr.refresh()
			tr.mu.Unlock()
		}
	}()
}

// refresh repaints from the team folder and the organizer's snapshot; a changed set of
// agents rebuilds the menu.
func (tr *tray) refresh() {
	if t, err := core.Open(tr.root, tr.conf); err == nil {
		tr.t, tr.problem = t, ""
	} else {
		tr.problem = err.Error()
	}
	_, names := menuOrder(tr.t.Agents)
	tr.questions = tr.t.Questions()
	ids, open := "", map[string]bool{}
	for _, q := range tr.questions {
		ids, open[q.ID] = ids+q.ID+",", true
		if !tr.notified[q.ID] { // as the human chose to hear of their mail: what they do not, is not shown later either
			tr.notified[q.ID] = !tr.t.Notifies(q.Importance) || notifyQuestion(q)
		}
	}
	for id := range tr.notified {
		if !open[id] { // answered, here or elsewhere
			withdraw(id)
			delete(tr.notified, id)
		}
	}
	unseen, answers := map[string]bool{}, tr.t.Answers()
	for _, a := range answers { // a newer answer on the same pull request takes the last one's place
		id := answerPrefix + a.Page()
		unseen[id] = true
		if !tr.answered[id].Equal(a.At) && (!tr.t.Notifies("") || notifyAnswer(id, a)) {
			tr.answered[id] = a.At
		}
	}
	for id := range tr.answered {
		if !unseen[id] { // its review was opened
			withdraw(id)
			delete(tr.answered, id)
		}
	}
	tr.tellChat()
	off := len(tr.questions)+len(answers) > 0 && notificationsOff() // also checks again whether they are allowed
	if names != tr.names || ids != tr.qids || off != tr.off {
		tr.qids, tr.off = ids, off
		tr.build()
	}
	live, now := tr.t.Live(), time.Now()
	if live != nil && !live.Stale {
		tr.stopWeb() // the organizer serves the pages itself
	}
	systray.SetTitle(barTitle(len(tr.questions), live))
	tr.status.SetTitle(status(live, tr.problem, now))
	show(tr.budget, budget(live))
	show(tr.start, map[bool]string{true: "Start organizer"}[live == nil])
	show(tr.stop, map[bool]string{true: "Stop organizer"}[live != nil])
	show(tr.kick, map[bool]string{true: "Run next shift now"}[live != nil])
	show(tr.cancel, map[bool]string{true: "Stop current shift"}[live != nil && live.Running != nil])
	tr.showUpdates(now)
	tr.claude.SetTitle("Claude: not read while the organizer is off")
	tr.hosts.SetTitle("Hosts: none")
	why := map[string]string{}
	if live != nil {
		show(tr.pause, map[bool]string{true: "Resume team", false: "Pause team"}[live.Paused])
		switch {
		case live.Usage != nil:
			tr.claude.SetTitle("Claude: " + live.Usage.String())
		case live.UsageError != "":
			tr.claude.SetTitle("Claude: its usage cannot be read: " + core.FirstLine(live.UsageError, 60))
		default:
			tr.claude.SetTitle("Claude: usage data off")
		}
		var hosts []string
		for _, h := range live.Hosts {
			hosts = append(hosts, h.String())
		}
		tr.hosts.SetTitle("Hosts: " + or(strings.Join(hosts, " · "), "none"))
		why = tr.t.WhyWaits(*live)
	} else {
		tr.pause.Hide()
	}
	members, states := map[string]core.Member{}, map[string]core.AgentStatus{}
	for _, m := range tr.t.Members(now) {
		members[m.Name] = m
	}
	for _, as := range liveAgents(live) {
		states[as.Name] = as
	}
	for _, ag := range tr.t.Agents {
		m := tr.agents[ag.Name]
		if m == nil {
			continue
		}
		paused := tr.t.PausedAgents()[ag.Name]
		check(m.enabled, ag.Enabled)
		check(m.paused, paused)
		for v, item := range m.models {
			check(item, v == ag.Model)
		}
		for v, item := range m.efforts {
			check(item, v == ag.Effort)
		}
		m.model.SetTitle("Model: " + or(ag.Model, "default"))
		m.effort.SetTitle("Effort: " + or(ag.Effort, "default"))
		mem, as := members[ag.Name], states[ag.Name]
		if l := look(mem, ag.Enabled, paused, live); l != m.look {
			m.item.SetIcon(dot(l))
			m.look = l
		}
		m.item.SetTitle(agentTitle(ag.Name, doing(mem, as, ag.Enabled, paused, live, now)))
		detail := why[ag.Name] // its line says the rest
		if r := live; r != nil && r.Running != nil && r.Running.Agent == ag.Name {
			detail = "Now: " + core.FirstLine(r.Running.Live, 60)
		}
		show(m.detail, core.FirstLine(detail, 90))
		show(m.share, share(as, live))
		show(m.last, lastRun(as, now))
	}
}

// updateSaidFor is how long the menu says how its last check for updates went.
const updateSaidFor = 10 * time.Minute

// showUpdates says which rota this is and how the last check for updates went, and offers to
// check while this rota can update itself and no check is under way.
func (tr *tray) showUpdates(now time.Time) {
	title := "rota " + core.Version
	if tr.updateSaid != "" && (tr.updating || now.Sub(tr.updateAt) < updateSaidFor) {
		title += ": " + core.FirstLine(tr.updateSaid, 70)
	}
	tr.version.SetTitle(title)
	if _, whyNot := core.Updatable(); whyNot != "" {
		tr.updates.Hide()
		return
	}
	tr.updates.Show()
	if tr.updating {
		tr.updates.Disable()
	} else {
		tr.updates.Enable()
	}
}

// checkForUpdates looks for a newer release of rota and installs it, in the background, as the
// organizer does once a day: the version line says how it goes, and once the new rota is in place
// the menu and the organizer restart with it.
func (tr *tray) checkForUpdates() {
	if tr.updating {
		return
	}
	tr.updating, tr.updateSaid, tr.updateAt = true, "checking for updates…", time.Now()
	go func() {
		ctx, cancel := context.WithTimeout(tr.ctx, 15*time.Minute)
		defer cancel()
		said := func(s string) {
			tr.mu.Lock()
			tr.updateSaid, tr.updateAt = s, time.Now()
			tr.refresh()
			tr.mu.Unlock()
		}
		tag, err := core.LatestRelease(ctx)
		switch {
		case err != nil:
			err = fmt.Errorf("could not look for updates: %w", err)
		case !core.Newer(tag, core.Version):
			said("up to date")
		default:
			said("installing " + tag + "…")
			if err = core.InstallRelease(ctx, tag); err != nil {
				err = fmt.Errorf("could not install %s: %w", tag, err)
			} else {
				said(tag + " is installed: restarting with it")
			}
		}
		if err != nil {
			said(err.Error())
			notify("rota-update", "Updating rota", upperFirst(err.Error()), false)
		}
		tr.mu.Lock()
		tr.updating = false
		tr.refresh()
		tr.mu.Unlock()
	}()
}

// show titles item and shows it, or hides it when there is no title.
func show(item *systray.MenuItem, title string) {
	if title == "" {
		item.Hide()
		return
	}
	item.SetTitle(title)
	item.Show()
}

// answer asks for the answer to q in a dialog and sends it to the agent that asked, or
// dismisses q without an answer.
func (tr *tray) answer(q core.Question) {
	go func() {
		out, err := exec.Command("osascript", "-e", "on run argv", "-e", "activate", "-e",
			`set r to display dialog (item 1 of argv) with title (item 2 of argv) default answer "" buttons {"Cancel", "Dismiss", "Answer"} default button "Answer" cancel button "Cancel"`,
			"-e", "return (button returned of r) & linefeed & (text returned of r)", "-e", "end run", q.Text, q.Agent+" asks you").Output()
		if err != nil {
			return // cancelled
		}
		pressed, text, _ := strings.Cut(string(out), "\n")
		tr.mu.Lock()
		defer tr.mu.Unlock()
		if pressed == "Dismiss" {
			tr.t.Dismiss(q.ID)
		} else {
			tr.t.Answer(q.ID, text)
		}
		tr.refresh()
	}()
}

// note asks where a note to the agent goes, when it works on pull requests or issues, each as
// agents address it, then for the note, in dialogs, and leaves it.
// resetPassword resets the pages' password, once the human confirms, and opens the pages here,
// so that they choose the new one before anyone else can.
func (tr *tray) resetPassword() {
	go func() {
		if err := exec.Command("osascript", "-e", "on run argv", "-e", "activate", "-e",
			`display dialog (item 1 of argv) with title (item 2 of argv) buttons {"Cancel", "Reset"} default button "Reset" cancel button "Cancel" with icon caution`,
			"-e", "end run", "Every device then asks for the password again, and whoever opens the pages next chooses the new one: the pages open here now, so you can choose it first.", "Reset the pages' password?").Run(); err != nil {
			return // cancelled
		}
		tr.mu.Lock()
		defer tr.mu.Unlock()
		if _, err := core.SetPagesPassword(tr.root, ""); err != nil {
			tr.status.SetTitle("The password could not be reset: " + err.Error())
			return
		}
		tr.openPage("/")
	}()
}

func (tr *tray) note(agent string) {
	go func() {
		tr.mu.Lock()
		addrs := tr.t.Addresses(agent)
		tr.mu.Unlock()
		if len(addrs) == 0 {
			return
		}
		to := addrs[0]
		if len(addrs) > 1 {
			labels := make([]string, len(addrs))
			for i, a := range addrs {
				labels[i] = a.Label()
			}
			out, err := exec.Command("osascript", append([]string{"-e", "on run argv", "-e", "activate", "-e",
				`set picked to choose from list (items 2 thru -1 of argv) with title "Leave a note" with prompt (item 1 of argv) default items {item 2 of argv}`,
				"-e", `if picked is false then error number -128`, "-e", "return item 1 of picked", "-e", "end run", "A note to"}, labels...)...).Output()
			if err != nil {
				return // cancelled
			}
			picked := strings.TrimSpace(string(out))
			for _, a := range addrs {
				if a.Label() == picked {
					to = a
				}
			}
		}
		when := "read at its next shift"
		if tr.t.Steerable(agent) {
			when = "its running shift reads it after its current step"
		}
		out, err := exec.Command("osascript", "-e", "on run argv", "-e", "activate", "-e",
			`text returned of (display dialog (item 1 of argv) with title (item 2 of argv) default answer "" buttons {"Cancel", "Leave note"} default button "Leave note")`,
			"-e", "end run", "A note for "+to.String()+", "+when+".", "Leave a note").Output()
		if err != nil {
			return
		}
		tr.mu.Lock()
		defer tr.mu.Unlock()
		tr.t.LeaveNote(agent, to.Ref, "human", string(out))
		tr.refresh()
	}()
}

// answerID is answer for the question with that id, if it is still open.
// tellChat shows what agents and the Team said the human in the chat that they did not see within
// a few seconds, the newest of each chat, as they chose to hear of the chat; and takes away a
// notification whose chat they saw since, here or on another device.
func (tr *tray) tellChat() {
	if !tr.t.ChatQuiet(time.Minute) {
		newest := map[string]core.ChatMsg{}
		for _, m := range tr.t.ChatToTell(tr.chatTold, time.Now()) {
			newest[m.With()], tr.chatTold = m, m.At
		}
		for with, m := range newest {
			if notifyChat(m) {
				tr.chats[chatPrefix+with] = m.At
			}
		}
	}
	for id, at := range tr.chats {
		if !tr.t.ChatSeenAt(strings.TrimPrefix(id, chatPrefix)).Before(at.Truncate(time.Millisecond)) {
			withdraw(id)
			delete(tr.chats, id)
		}
	}
}

func (tr *tray) answerID(id string) {
	tr.mu.Lock()
	qs := tr.t.Questions()
	tr.mu.Unlock()
	for _, q := range qs {
		if q.ID == id {
			tr.answer(q)
		}
	}
}

func liveAgents(live *core.Status) []core.AgentStatus {
	if live == nil {
		return nil
	}
	return live.Agents
}

func check(item *systray.MenuItem, on bool) {
	if on {
		item.Check()
	} else {
		item.Uncheck()
	}
}

// runNow asks the organizer for the agent's shift, or the next for "", and says why when it cannot.
func (tr *tray) runNow(name string) {
	if err := tr.t.RequestRun(name); err != nil {
		notify("rota-run-now", "Run now", err.Error(), false)
	}
}

func (tr *tray) set(name, key, value string) { tr.t.SetAgent(name, map[string]string{key: value}) }

func (tr *tray) toggleOrganizer() {
	if tr.t.Live() != nil {
		tr.t.StopOrganizer()
		return
	}
	tr.stopWeb() // the organizer serves the pages itself
	if cmd, err := tr.t.StartOrganizer(tr.exe, false); err == nil {
		tr.organizer = cmd.Process.Pid // stopped when the menu quits
	}
}

func (tr *tray) quit() {
	if tr.ownsOrganizer(tr.t.Live()) {
		tr.t.StopOrganizer() // waits until it has ended
	}
	tr.stopWeb()
	systray.Quit()
}

func (tr *tray) stopWeb() {
	if tr.web != nil && tr.web.Process != nil {
		tr.web.Process.Signal(syscall.SIGTERM)
	}
	tr.web = nil
}

// ownsOrganizer says whether the running organizer, as live has it, is the one this menu started
// or took over: the organizer that answers has its pid, never a process that took the pid later.
func (tr *tray) ownsOrganizer(live *core.Status) bool {
	return live != nil && tr.organizer != 0 && live.Pid == tr.organizer
}

// organizerEnv hands an organizer the menu started to the menu that takes its place.
const organizerEnv = "ROTA_TRAY_ORGANIZER"

// update runs a newly installed rota in the menu's place: an organizer it started goes on and is
// handed over, an rota web it started is stopped, since the new menu runs its own when a page is
// opened.
func (tr *tray) update() {
	if !tr.self.Ready() {
		return
	}
	if web := tr.web; web != nil && web.Process != nil { // stopped and reaped first: the new menu could not
		p := web.Process
		tr.stopWeb()
		for end := time.Now().Add(3 * time.Second); time.Now().Before(end) && p.Signal(syscall.Signal(0)) == nil; {
			time.Sleep(50 * time.Millisecond)
		}
	}
	var env []string
	if tr.ownsOrganizer(tr.t.AwaitLive(3 * time.Second)) { // it may be restarting with the new rota too
		env = append(env, organizerEnv+"="+strconv.Itoa(tr.organizer))
	}
	if bundle, ok := strings.CutSuffix(filepath.Dir(tr.exe), "/Contents/MacOS"); ok && strings.HasSuffix(bundle, ".app") {
		// Opened as an app, it opens the new one as an app, which takes the organizer over, and
		// leaves: replaced in its process, it would run on without its icon in the menu bar.
		if tr.self.Reopen(bundle, env...) == nil {
			os.Exit(0)
		}
		return // the new one would not open: this one goes on
	}
	tr.self.Restart(env...) // returns only when the new one would not start: this one goes on
}

// openPage opens a page; when nothing serves the pages, the menu runs rota web itself.
func (tr *tray) openPage(path string) {
	if tr.t.Web == "off" {
		return
	}
	if conn, err := net.DialTimeout("tcp", tr.t.WebAddr(), 300*time.Millisecond); err == nil {
		conn.Close()
	} else if tr.web == nil {
		tr.web = exec.Command(tr.exe, "web", "-root", tr.root, "-config", tr.conf)
		if tr.web.Start() == nil {
			go tr.web.Wait()
		}
		time.Sleep(400 * time.Millisecond)
	}
	open(tr.t.WebURL(path))
}

func open(path string) { exec.Command("open", path).Start() }

func or(s, alt string) string {
	if s == "" {
		return alt
	}
	return s
}

// InstallCommand links ~/.local/bin/rota to exe, so the terminal runs the app's rota, and
// ~/.local/bin/gloss to the gloss beside it, which the agents write review notes with. A gloss
// there that is not a rota.app's is someone's own: it stays. A copy of the app that runs from a
// read-only place, its disk image or where macOS moved it to check it, links nothing: it goes away.
func InstallCommand(exe string) (string, error) {
	var fs unix.Statfs_t
	if unix.Statfs(exe, &fs) == nil && fs.Flags&unix.MNT_RDONLY != 0 {
		return "", fmt.Errorf("rota runs from its disk image: move it to Applications first")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	if gloss := filepath.Join(filepath.Dir(exe), "gloss"); isFile(gloss) {
		link := filepath.Join(dir, "gloss")
		cur, err := os.Readlink(link)
		if _, gone := os.Lstat(link); os.IsNotExist(gone) || err == nil && strings.HasSuffix(cur, "/rota.app/Contents/MacOS/gloss") {
			relink(link, gloss)
		}
	}
	link := filepath.Join(dir, "rota")
	return link, relink(link, exe)
}

// relink points link at target, unless it already does.
func relink(link, target string) error {
	if cur, err := os.Readlink(link); err == nil && cur == target {
		return nil
	}
	os.Remove(link)
	return os.Symlink(target, link)
}

// isFile says whether path is a regular file.
func isFile(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular()
}
