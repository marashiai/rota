package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

// The organizer watches the repositories the agents' triggers name (triggers.go). Every few
// minutes it asks GitHub, in one query per repository through gh, for its open issues and pull
// requests, those merged or closed lately, the issues closed lately and its latest tags, and tells
// what happened since it last looked by what changed: a new issue or pull request, a label put on or
// taken off, a comment or a review, a draft made ready, an approval, a merge, an issue or pull
// request closed, an issue opened again, a conflict, failing checks, a base branch that moved, a
// new tag.
// It keeps what it saw in watchFile. Its first look at a repository, or at its tags, only takes
// note of it: what was there before is nothing new. Only what is assigned to the team's owner
// happens for the agents that work only on the owner's (owner.go): one assigned to the owner since
// the last look comes to them as if its labels were put on it then, and a ready pull request as
// made ready; one taken from the owner tells such an agent at work, so that it stops working on it.
// An agent whose assigned_only is off hears of what happens to anyone's, as it happens.

// watchEvery is how often the organizer looks.
var watchEvery = 2 * time.Minute

// watchFile keeps what the organizer last saw of each repository it watches.
const watchFile = ".watch.json"

// watchNew is how far before the last look an issue or pull request it had not seen yet may have
// been opened and still count as new: GitHub may list one a little late.
const watchNew = 10 * time.Minute

// watchForget is how long an issue or pull request is kept that the organizer has not seen since:
// closed, or open and unchanged, as most of a backlog is, whose labels a later change is told by.
const watchForget = 3 * 365 * 24 * time.Hour

// watchItem is an open issue or pull request as the organizer last saw it.
type watchItem struct {
	PR       bool      `json:"pr,omitempty"`
	Title    string    `json:"title"`
	Labels   []string  `json:"labels,omitempty"`
	Comments int       `json:"comments,omitempty"` // its comments, and a pull request's reviews
	Draft    bool      `json:"draft,omitempty"`
	Approved bool      `json:"approved,omitempty"`
	Conflict bool      `json:"conflict,omitempty"`
	Failed   bool      `json:"failed,omitempty"` // its checks fail
	Base     string    `json:"base,omitempty"`   // the commit the branch it merges into is at
	Others   bool      `json:"others,omitempty"` // assigned to no one or only to others, not to the owner
	Updated  time.Time `json:"updated"`          // as GitHub says
	Seen     time.Time `json:"seen"`             // when the organizer last saw it open
}

// watchRepo is what the organizer saw of one repository.
type watchRepo struct {
	Owner  string            `json:"owner,omitempty"` // the team's owner it was seen for: with another, or none from before, whose each item is is only taken note of
	Since  time.Time         `json:"since"`           // the latest time GitHub gave, of anything it listed
	Items  map[int]watchItem `json:"items"`
	Merged []int             `json:"merged,omitempty"` // the pull requests whose merge it told
	Closed []int             `json:"closed,omitempty"` // the issues and pull requests closed, unmerged, that it saw closed
	Tags   []string          `json:"tags"`             // the tags it saw; nil until it first looked at them
}

// watchQuery asks GitHub for what the triggers look at in one repository: its open issues that
// changed since the last look (all of them, up to 100, at the first), its open pull requests and the
// pull requests merged or closed lately, the issues closed lately, and the tags on the latest
// commits. It costs a few points of
// GitHub's hourly 5000, which the agents' gh shares.
const watchQuery = `query($owner: String!, $name: String!, $since: DateTime) {
  repository(owner: $owner, name: $name) {
    issues(states: OPEN, first: 100, filterBy: {since: $since}, orderBy: {field: UPDATED_AT, direction: DESC}) {
      nodes { number title createdAt updatedAt labels(first: 20) { nodes { name } } comments { totalCount } assignees(first: 20) { nodes { login } } }
    }
    pullRequests(states: OPEN, first: 50, orderBy: {field: UPDATED_AT, direction: DESC}) {
      nodes { number title createdAt updatedAt isDraft mergeable reviewDecision
        labels(first: 20) { nodes { name } } comments { totalCount } reviews { totalCount } assignees(first: 20) { nodes { login } }
        baseRef { target { oid } } commits(last: 1) { nodes { commit { statusCheckRollup { state } } } } }
    }
    merged: pullRequests(states: MERGED, first: 30, orderBy: {field: UPDATED_AT, direction: DESC}) {
      nodes { number title mergedAt assignees(first: 20) { nodes { login } } }
    }
    closedPRs: pullRequests(states: CLOSED, first: 30, orderBy: {field: UPDATED_AT, direction: DESC}) {
      nodes { number title closedAt assignees(first: 20) { nodes { login } } }
    }
    closedIssues: issues(states: CLOSED, first: 30, orderBy: {field: UPDATED_AT, direction: DESC}) {
      nodes { number title closedAt assignees(first: 20) { nodes { login } } }
    }
    tags: refs(refPrefix: "refs/tags/", first: 20, orderBy: {field: TAG_COMMIT_DATE, direction: DESC}) {
      nodes { name }
    }
  }
}`

// watchedItem is an issue or a pull request as watchQuery gets it.
type watchedItem struct {
	Number                         int
	Title                          string
	CreatedAt, UpdatedAt, MergedAt time.Time
	ClosedAt                       time.Time
	IsDraft                        bool
	Mergeable, ReviewDecision      string
	Labels                         struct{ Nodes []struct{ Name string } }
	Assignees                      struct{ Nodes []ghLogin }
	Comments, Reviews              struct{ TotalCount int }
	BaseRef                        *struct{ Target struct{ Oid string } }
	Commits                        struct {
		Nodes []struct {
			Commit struct{ StatusCheckRollup *struct{ State string } }
		}
	}
}

// watchedRepo is one repository as watchQuery gets it.
type watchedRepo struct {
	Issues, PullRequests, Merged struct{ Nodes []watchedItem }
	ClosedPRs, ClosedIssues      struct{ Nodes []watchedItem }
	Tags                         struct{ Nodes []struct{ Name string } }
}

// watchedRepos are the repositories of the enabled agents with a trigger on GitHub.
func (t *Team) watchedRepos() []string {
	var repos []string
	for _, a := range t.Agents {
		if a.Enabled && a.On.onGitHub() {
			for _, r := range a.Repos {
				if !slices.Contains(repos, r) {
					repos = append(repos, r)
				}
			}
		}
	}
	return repos
}

// watchOnce looks at the watched repositories once, all at once: it brings what happened since
// the last look to the agents whose triggers it matches, and keeps what it saw for the next. It
// says what reached whom, a line each; a repository GitHub did not answer for is looked at again
// next time, from where it was.
func (t *Team) watchOnce(ctx context.Context, now time.Time) (said []string, err error) {
	repos := t.watchedRepos()
	if len(repos) == 0 {
		return nil, nil
	}
	me, err := t.owner()
	if err != nil {
		return nil, err
	}
	state := map[string]watchRepo{}
	if b, rerr := os.ReadFile(t.Path(watchFile)); rerr == nil {
		if jerr := json.Unmarshal(b, &state); jerr != nil { // a first look again, rather than none ever
			state, err = map[string]watchRepo{}, fmt.Errorf("%s could not be read, so this look only takes note of what is there: %v", watchFile, jerr)
		}
	} else if !os.IsNotExist(rerr) {
		return nil, rerr
	}
	type answer struct {
		repo   string
		events []RepoEvent
		seen   watchRepo
		err    error
	}
	answers := make([]answer, len(repos))
	var wg sync.WaitGroup
	for i, repo := range repos {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a := answer{repo: repo}
			var old *watchRepo
			since := "1970-01-01T00:00:00Z"
			if o, ok := state[repo]; ok {
				old, since = &o, o.Since.Add(-watchNew).UTC().Format(time.RFC3339)
			}
			owner, name, _ := strings.Cut(repo, "/")
			var out struct {
				Data struct{ Repository *watchedRepo }
			}
			if gerr := t.gh(ctx, &out, "api", "graphql", "-f", "query="+watchQuery, "-f", "owner="+owner, "-f", "name="+name, "-f", "since="+since); gerr != nil || out.Data.Repository == nil {
				if gerr == nil {
					gerr = errors.New("GitHub has no such repository, or this machine's gh cannot read it")
				}
				a.err = fmt.Errorf("%s: %v", repo, gerr)
				if old != nil {
					a.seen = *old
				}
			} else {
				a.events, a.seen = watchDiff(repo, me, old, *out.Data.Repository, now)
			}
			answers[i] = a
		}()
	}
	wg.Wait()
	next := map[string]watchRepo{}
	var events []RepoEvent
	for _, a := range answers {
		err = errors.Join(err, a.err)
		if a.err == nil || a.seen.Items != nil {
			next[a.repo] = a.seen
		}
		events = append(events, a.events...)
	}
	if runs, rerr := loadRuns(t.Config); rerr == nil { // the shifts as they are now, after the minutes GitHub took
		t.Runs = runs
	}
	var away []RepoEvent
	events = slices.DeleteFunc(events, func(e RepoEvent) bool {
		if e.Kind == unassignedKind {
			away = append(away, e)
		}
		return e.Kind == unassignedKind
	})
	said, derr := t.onEvents(events, now)
	err = errors.Join(err, derr)
	told, terr := t.tellUnassigned(away, me, now)
	said, err = append(said, told...), errors.Join(err, terr)
	b, _ := json.MarshalIndent(next, "", "  ")
	return said, errors.Join(err, writeWhole(t.Path(watchFile), append(b, '\n')))
}

// unassignedKind is no trigger: an issue or a pull request was taken from the owner.
const unassignedKind = "unassigned"

// tellUnassigned tells the agent at work, when its repositories have one and it works only on the
// owner's, of each issue or pull request taken from the owner: it stops working on it.
func (t *Team) tellUnassigned(away []RepoEvent, owner string, now time.Time) (said []string, err error) {
	live := t.Live()
	if len(away) == 0 || live == nil || live.Running == nil {
		return nil, nil
	}
	a := t.Agent(live.Running.Agent)
	if a == nil || !a.AssignedOnly {
		return nil, nil
	}
	for _, e := range away {
		if !slices.Contains(a.Repos, e.Repo) {
			continue
		}
		text := fmt.Sprintf("At %s, %s «%s» was no longer assigned to %s: stop working on it, and leave it as it is, until it is assigned to %s again.", e.At.Local().Format("15:04"), e.Ref(), e.Title, owner, owner)
		if nerr := t.addNote(a.Name, "", githubFrom, text, now); nerr != nil {
			err = errors.Join(err, nerr)
			continue
		}
		said = append(said, fmt.Sprintf("%s %s → %s (at work: it stops working on it)", e.Kind, e.where(), a.Name))
	}
	return said, err
}

// watchDiff tells what happened in the repository since old, from what GitHub lists now, and is
// what to keep for the next look, for the team of owner. Without old, it is the first look:
// nothing happened.
func watchDiff(repo, owner string, old *watchRepo, cur watchedRepo, now time.Time) ([]RepoEvent, watchRepo) {
	next := watchRepo{Owner: owner, Items: map[int]watchItem{}}
	known := old != nil && strings.EqualFold(old.Owner, owner) // whose each item was, as the owner sees it
	if old != nil {
		next.Since, next.Merged, next.Closed, next.Tags = old.Since, old.Merged, slices.Clone(old.Closed), slices.Clone(old.Tags)
		for n, it := range old.Items {
			if now.Sub(it.Seen) < watchForget {
				next.Items[n] = it
			}
		}
	}
	later := func(t time.Time) {
		if t.After(next.Since) {
			next.Since = t
		}
	}
	var events []RepoEvent
	emit := func(reach, kind string, n watchedItem, label string, at time.Time) {
		events = append(events, RepoEvent{Kind: kind, Repo: repo, Number: n.Number, Title: n.Title, Label: label, At: at, Reach: reach})
	}
	add := func(kind string, n watchedItem, label string, at time.Time) {
		reach := ""
		if !assignedTo(owner, loginsOf(n.Assignees.Nodes)) { // what is not the owner's happens to someone else, but for the agents that work on anyone's
			reach = reachAny
		}
		emit(reach, kind, n, label, at)
	}
	look := func(n watchedItem, pr bool) {
		later(n.CreatedAt)
		later(n.UpdatedAt)
		var prev watchItem
		had := false
		if old != nil {
			prev, had = old.Items[n.Number]
		}
		it := watchItem{PR: pr, Title: n.Title, Comments: n.Comments.TotalCount + n.Reviews.TotalCount, Draft: n.IsDraft, Updated: n.UpdatedAt, Seen: now,
			Others: !assignedTo(owner, loginsOf(n.Assignees.Nodes))}
		for _, l := range n.Labels.Nodes {
			it.Labels = append(it.Labels, l.Name)
		}
		it.Approved = n.ReviewDecision == "APPROVED" || slices.ContainsFunc(it.Labels, func(l string) bool { return strings.EqualFold(l, ApprovedLabel) })
		switch n.Mergeable {
		case "CONFLICTING":
			it.Conflict = true
		case "MERGEABLE":
		default: // GitHub has not worked it out yet: as it was
			it.Conflict = prev.Conflict
		}
		if cs := n.Commits.Nodes; len(cs) > 0 && cs[0].Commit.StatusCheckRollup != nil {
			s := cs[0].Commit.StatusCheckRollup.State
			it.Failed = s == "FAILURE" || s == "ERROR"
		}
		if n.BaseRef != nil {
			it.Base = n.BaseRef.Target.Oid
		}
		next.Items[n.Number] = it
		kind := func(k string) string {
			if pr {
				return "pr-" + k
			}
			return "issue-" + k
		}
		reopened := false
		if k := slices.Index(next.Closed, n.Number); k >= 0 { // open again
			next.Closed, reopened = slices.Delete(next.Closed, k, k+1), true
		}
		add := add
		switch {
		case known && had && !prev.Others && it.Others: // taken from the owner
			emit("", unassignedKind, n, "", n.UpdatedAt)
		case known && had && prev.Others && !it.Others: // given to the owner: for the agents that work only on the owner's, it has its labels and readiness now
			for _, l := range it.Labels {
				emit(reachOwners, kind("labeled"), n, l, n.UpdatedAt)
			}
			if pr && !n.IsDraft {
				emit(reachOwners, "pr-ready", n, "", n.UpdatedAt)
			}
			add = func(kind string, n watchedItem, label string, at time.Time) { emit(reachAny, kind, n, label, at) } // what changed besides is news to the others only
		}
		switch {
		case old == nil:
		case reopened && !pr:
			add("issue-reopened", n, "", n.UpdatedAt)
		case !had: // new, unless it is an old one the organizer had not seen yet
			if old.Since.IsZero() || n.CreatedAt.After(old.Since.Add(-watchNew)) {
				add(kind("opened"), n, "", n.CreatedAt)
				if pr && !n.IsDraft {
					add("pr-ready", n, "", n.CreatedAt)
				}
				for _, l := range it.Labels {
					add(kind("labeled"), n, l, n.CreatedAt)
				}
			}
		default:
			for _, l := range it.Labels {
				if !slices.ContainsFunc(prev.Labels, func(p string) bool { return strings.EqualFold(p, l) }) {
					add(kind("labeled"), n, l, n.UpdatedAt)
				}
			}
			for _, l := range prev.Labels {
				if !slices.ContainsFunc(it.Labels, func(p string) bool { return strings.EqualFold(p, l) }) {
					add(kind("unlabeled"), n, l, n.UpdatedAt)
				}
			}
			if it.Comments > prev.Comments {
				add(kind("commented"), n, "", n.UpdatedAt)
			}
			if !pr {
				break
			}
			if prev.Draft && !it.Draft {
				add("pr-ready", n, "", n.UpdatedAt)
			}
			if it.Approved && !prev.Approved {
				add("pr-approved", n, "", n.UpdatedAt)
			}
			if it.Conflict && !prev.Conflict {
				add("pr-conflict", n, "", now)
			}
			if it.Failed && !prev.Failed {
				add("pr-checks-failed", n, "", now)
			}
			if it.Base != "" && prev.Base != "" && it.Base != prev.Base {
				add("base-moved", n, "", now)
			}
		}
	}
	for _, n := range cur.Issues.Nodes {
		look(n, false)
	}
	for _, n := range cur.PullRequests.Nodes {
		look(n, true)
	}
	for _, n := range cur.Merged.Nodes {
		later(n.MergedAt)
		delete(next.Items, n.Number)
		if slices.Contains(next.Merged, n.Number) {
			continue
		}
		next.Merged = append(next.Merged, n.Number)
		if old != nil && (old.Since.IsZero() || n.MergedAt.After(old.Since.Add(-watchNew))) {
			add("pr-merged", n, "", n.MergedAt)
		}
	}
	if len(next.Merged) > 100 { // GitHub lists the last 30: the rest are long told
		next.Merged = next.Merged[len(next.Merged)-100:]
	}
	isOpen := map[int]bool{} // as GitHub lists it now: open, whatever an older close says
	for _, ns := range [][]watchedItem{cur.Issues.Nodes, cur.PullRequests.Nodes} {
		for _, n := range ns {
			isOpen[n.Number] = true
		}
	}
	closed := func(n watchedItem, kind string) {
		if isOpen[n.Number] {
			return
		}
		later(n.ClosedAt)
		delete(next.Items, n.Number)
		if slices.Contains(next.Closed, n.Number) {
			return
		}
		next.Closed = append(next.Closed, n.Number)
		if old != nil && (old.Since.IsZero() || n.ClosedAt.After(old.Since.Add(-watchNew))) {
			add(kind, n, "", n.ClosedAt)
		}
	}
	for _, n := range cur.ClosedIssues.Nodes {
		closed(n, "issue-closed")
	}
	for _, n := range cur.ClosedPRs.Nodes {
		closed(n, "pr-closed")
	}
	if len(next.Closed) > 200 { // GitHub lists the last 30 of each: the rest are long told
		next.Closed = next.Closed[len(next.Closed)-200:]
	}
	tell := next.Tags != nil // the first look at its tags only takes note of them
	if !tell {
		next.Tags = []string{}
	}
	for i := len(cur.Tags.Nodes) - 1; i >= 0; i-- { // oldest first
		tag := cur.Tags.Nodes[i].Name
		if slices.Contains(next.Tags, tag) {
			continue
		}
		next.Tags = append(next.Tags, tag)
		if tell {
			events = append(events, RepoEvent{Kind: "tag-created", Repo: repo, Tag: tag, At: now})
		}
	}
	if len(next.Tags) > 100 { // GitHub lists the latest 20: the rest are long told
		next.Tags = next.Tags[len(next.Tags)-100:]
	}
	if next.Since.IsZero() {
		next.Since = now
	}
	return events, next
}
