package core

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Triggers are what an agent starts a shift on besides its interval: on in its file. Most happen
// on GitHub, to an issue or a pull request, or a tag, in the repositories the agent works on, where
// the organizer looks every few minutes (watch.go); note is a teammate's note to it. Each event
// that matches reaches the agent as a note from github, which its brief lists under the pull
// request or issue (a tag's in general), and asks for its shift as a request does: it skips the
// interval, and keeps to the agent's hours, its days and its share of the pool. An event that
// happens while the agent's own shift runs starts no shift of it: it may be that shift's own doing.
// It reaches that shift at its next step, if the shift still runs, or else waits for its next shift.
type Triggers []string

// triggerKinds are the triggers there are, and what each means. The labeled and unlabeled ones take
// a label after a colon, * matching any text, as issue-labeled:priority:*; without one, any label.
var triggerKinds = []struct{ Name, What string }{
	{"issue-opened", "an issue is opened"},
	{"issue-labeled", "an issue gets a label"},
	{"issue-unlabeled", "an issue loses a label"},
	{"issue-commented", "an issue gets a comment"},
	{"issue-closed", "an issue is closed, as done or not planned"},
	{"issue-reopened", "a closed issue is opened again"},
	{"pr-opened", "a pull request is opened"},
	{"pr-ready", "a pull request is ready for review: opened as one, or no longer a draft"},
	{"pr-labeled", "a pull request gets a label"},
	{"pr-unlabeled", "a pull request loses a label"},
	{"pr-commented", "a pull request gets a comment or a review"},
	{"pr-approved", "a pull request is approved, on GitHub or by the human in rota"},
	{"pr-merged", "a pull request is merged"},
	{"pr-closed", "a pull request is closed without being merged"},
	{"pr-conflict", "a pull request no longer merges cleanly into its base"},
	{"pr-checks-failed", "a pull request's checks fail"},
	{"base-moved", "the branch an open pull request merges into gets new commits"},
	{"tag-created", "a tag is pushed, such as the one a QA or a release marks a commit with"},
	{"note", "a teammate leaves it a note (not one that reacts to notes itself: the two would take turns forever)"},
}

// noteTrigger is the trigger for a teammate's note; githubFrom, who an event's note is from.
const (
	noteTrigger = "note"
	githubFrom  = "github"
)

func (ts *Triggers) UnmarshalText(b []byte) error {
	*ts = nil
	for _, p := range strings.Split(string(b), ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		kind, label, labeled := strings.Cut(p, ":")
		kind = strings.ToLower(kind)
		if !slices.ContainsFunc(triggerKinds, func(k struct{ Name, What string }) bool { return k.Name == kind }) {
			*ts = nil
			return fmt.Errorf("no trigger %q: use %s", p, triggerNames())
		}
		if labeled {
			if !takesLabel(kind) {
				*ts = nil
				return fmt.Errorf("%s takes no label: only issue-labeled, issue-unlabeled, pr-labeled and pr-unlabeled do", kind)
			}
			if strings.TrimSpace(label) == "" {
				*ts = nil
				return fmt.Errorf("%q: name a label after the colon, * matching any text, as issue-labeled:priority:*", p)
			}
			p = kind + ":" + strings.TrimSpace(label)
		} else {
			p = kind
		}
		if !slices.Contains(*ts, p) {
			*ts = append(*ts, p)
		}
	}
	return nil
}

// takesLabel says whether a trigger of kind narrows by a label: those that tell a label's coming or going.
func takesLabel(kind string) bool {
	return strings.HasSuffix(kind, "-labeled") || strings.HasSuffix(kind, "-unlabeled")
}

func (ts Triggers) MarshalText() ([]byte, error) { return []byte(strings.Join(ts, ", ")), nil }

func triggerNames() string {
	names := make([]string, len(triggerKinds))
	for i, k := range triggerKinds {
		names[i] = k.Name
	}
	return strings.Join(names, ", ")
}

// has says whether the agent starts on kind, as for note.
func (ts Triggers) has(kind string) bool { return slices.Contains(ts, kind) }

// onGitHub says whether any trigger is an event on GitHub.
func (ts Triggers) onGitHub() bool {
	return slices.ContainsFunc(ts, func(t string) bool { return t != noteTrigger })
}

// match is the trigger e matches, if any.
func (ts Triggers) match(e RepoEvent) (string, bool) {
	for _, t := range ts {
		kind, label, labeled := strings.Cut(t, ":")
		if kind != e.Kind {
			continue
		}
		if !labeled {
			return t, true
		}
		if labelGlob(label).MatchString(e.Label) {
			return t, true
		}
	}
	return "", false
}

// labelGlob is a labeled trigger's label as a pattern: * matches any text, a slash too, and case
// does not matter.
func labelGlob(label string) *regexp.Regexp {
	return regexp.MustCompile("(?i)^" + strings.ReplaceAll(regexp.QuoteMeta(label), `\*`, ".*") + "$")
}

// RepoEvent is one thing that happened on GitHub to an issue, a pull request or a tag, as a
// trigger names it.
type RepoEvent struct {
	Kind   string    `json:"kind"`
	Repo   string    `json:"repo"`             // owner/name
	Number int       `json:"number,omitempty"` // of the issue or pull request; 0 for a tag
	Title  string    `json:"title,omitempty"`
	Label  string    `json:"label,omitempty"` // the labeled and unlabeled ones: the label it got or lost
	Tag    string    `json:"tag,omitempty"`   // tag-created: the tag
	At     time.Time `json:"at"`              // when it happened, as GitHub says; else when the organizer saw it
	Reach  string    `json:"reach,omitempty"` // "": for every agent; reachAny or reachOwners: only for those
}

// An event's reach, when not every agent's: what happened to what is not the owner's reaches only
// the agents that work on anyone's (assigned_only off); one given to the owner comes, as new, only
// to those that work only on the owner's, as the others heard of it as it happened.
const (
	reachAny    = "any"
	reachOwners = "owners"
)

// reaches says whether e is for a.
func (e RepoEvent) reaches(a *Agent) bool {
	switch e.Reach {
	case reachAny:
		return !a.AssignedOnly
	case reachOwners:
		return a.AssignedOnly
	}
	return true
}

// Ref is the issue or pull request, as owner/name#n; "" for what happened to none, a tag.
func (e RepoEvent) Ref() string {
	if e.Number == 0 {
		return ""
	}
	return e.Repo + "#" + strconv.Itoa(e.Number)
}

// where is what it happened to: the issue or pull request, or the repository and its tag.
func (e RepoEvent) where() string {
	if e.Number == 0 {
		return e.Repo + " " + e.Tag
	}
	return e.Ref()
}

// what says what happened, as the agent's note says it.
func (e RepoEvent) what() string {
	switch e.Kind {
	case "issue-opened":
		return "the issue was opened"
	case "issue-labeled":
		return "the issue got the label " + e.Label
	case "issue-unlabeled":
		return "the issue lost the label " + e.Label
	case "issue-commented":
		return "the issue got a comment"
	case "issue-closed":
		return "the issue was closed"
	case "issue-reopened":
		return "the issue was opened again"
	case "pr-opened":
		return "the pull request was opened"
	case "pr-ready":
		return "the pull request is ready for review"
	case "pr-labeled":
		return "the pull request got the label " + e.Label
	case "pr-unlabeled":
		return "the pull request lost the label " + e.Label
	case "pr-commented":
		return "the pull request got a comment or a review"
	case "pr-approved":
		return "the pull request was approved"
	case "pr-merged":
		return "the pull request was merged"
	case "pr-closed":
		return "the pull request was closed without being merged"
	case "pr-conflict":
		return "the pull request no longer merges cleanly into its base"
	case "pr-checks-failed":
		return "the pull request's checks failed"
	case "base-moved":
		return "the branch the pull request merges into got new commits"
	case "tag-created":
		return e.Repo + " got the tag " + e.Tag
	}
	return e.Kind
}

// noteText is the event as the agent's note says it, with the trigger it matched.
func (e RepoEvent) noteText(trigger string) string {
	s := e.what()
	if e.Title != "" {
		s = "«" + e.Title + "»: " + s
	}
	return s + " (" + trigger + ", one of your triggers)"
}

// eventSlack is how long before an agent's shift began and after it ended an event on GitHub still
// counts as happening during it: GitHub's clock and this machine's differ a little, a shift's
// record leaves out the minutes rota spends before and after Claude, and what changed shows on
// GitHub only once GitHub has worked it out.
const eventSlack = 5 * time.Minute

// during says whether at falls in one of the agent's shifts: the one running now, or one in its
// record. The eventSlack around a shift stops at a teammate's shift: what happens once a teammate
// is at work is the teammate's doing, such as the triage merging a pull request a minute after
// the developer's shift ended, and it must reach the agent.
func (t *Team) during(a *Agent, at time.Time, live *Status) bool {
	type shift struct {
		agent    string
		from, to time.Time // to is zero while it runs
	}
	var shifts []shift
	if live != nil && live.Running != nil {
		shifts = append(shifts, shift{live.Running.Agent, live.Running.Since, time.Time{}})
	}
	for _, r := range t.Runs {
		shifts = append(shifts, shift{r.Agent, r.Time, r.Time.Add(time.Duration(r.Seconds) * time.Second)})
	}
	teammate := func(lo, hi time.Time) bool { // a teammate's shift was on between lo and hi
		return slices.ContainsFunc(shifts, func(s shift) bool {
			return s.agent != a.Name && s.from.Before(hi) && (s.to.IsZero() || s.to.After(lo))
		})
	}
	for _, s := range shifts {
		switch {
		case s.agent != a.Name || at.Before(s.from.Add(-eventSlack)) || !s.to.IsZero() && at.After(s.to.Add(eventSlack)):
		case at.Before(s.from):
			if !teammate(at, s.from) {
				return true
			}
		case !s.to.IsZero() && at.After(s.to):
			if !teammate(s.to, at) {
				return true
			}
		default:
			return true
		}
	}
	return false
}

// onEvents brings the events to the enabled agents whose triggers they match, in the repositories
// each works on: a note from github per event, and a request for the agent's shift, unless the
// agent is at work or each event happened during its own shift. It says what reached whom, a line
// each.
func (t *Team) onEvents(events []RepoEvent, now time.Time) (said []string, err error) {
	if len(events) == 0 {
		return nil, nil
	}
	live, asked := t.Live(), false
	for _, a := range t.Agents {
		if !a.Enabled || !a.On.onGitHub() {
			continue
		}
		running := live != nil && live.Running != nil && live.Running.Agent == a.Name
		ask := false
		for _, e := range events {
			if !slices.Contains(a.Repos, e.Repo) || !e.reaches(a) {
				continue
			}
			trigger, ok := a.On.match(e)
			if !ok {
				continue
			}
			if nerr := t.addNote(a.Name, e.Ref(), githubFrom, e.noteText(trigger), now); nerr != nil {
				err = errors.Join(err, nerr)
				continue
			}
			own := t.during(a, e.At, live)
			ask = ask || !running && !own
			how := "asked for"
			switch {
			case running:
				how = "at work: it reaches its shift"
			case own:
				how = "during its own shift: no new shift"
			}
			said = append(said, fmt.Sprintf("%s %s → %s (%s)", e.Kind+labelPart(e), e.where(), a.Name, how))
		}
		if ask {
			if aerr := t.askFor(a.Name); aerr != nil {
				err = errors.Join(err, aerr)
			} else {
				asked = true
			}
		}
	}
	if asked && !t.Paused() { // paused, a wake-up is the human's Run now: the request waits for the team to go on
		err = errors.Join(err, t.kick())
	}
	return said, err
}

func labelPart(e RepoEvent) string {
	if e.Label == "" {
		return ""
	}
	return ":" + e.Label
}
