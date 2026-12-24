package core

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The Reviews tab shows the work by request, so that several under way side by side stay apart: a
// request is an issue, and its steps are the pull requests for it (forIssues), those merged first,
// then the open ones as a tree, each under the one it waits for. Each step says where it stands:
// done, waiting for the human and in which order, in the agents' hands, or blocked and by what. A
// pull request that is for no issue joins the request of one it waits for or that waits for it.
// One that is not the team's (owner.go) is marked so, and comes last when no request has it. The
// pages and the console draw what Requests gives; GitHub is the record of all of it.

// Request is an issue with the pull requests for it; or, with no Ref, the team's for no issue, or
// those outside the team that belong to no request.
type Request struct {
	Ref     string `json:"ref,omitempty"`  // the issue, owner/name#n
	Name    string `json:"name,omitempty"` // as agents name it: <name>#<n>
	Title   string `json:"title"`
	Says    string `json:"says"`              // how far it is, in a few words
	Steps   []Step `json:"steps"`             // the merged ones, oldest first, then the open ones as a tree
	Earlier int    `json:"earlier,omitempty"` // how many of the first steps, all merged, a list shows as one line
}

// Step is a pull request in a request.
type Step struct {
	Ref    string   `json:"ref"`  // owner/name#n
	Name   string   `json:"name"` // as agents name it: <name>#<n>
	Repo   string   `json:"repo"`
	Title  string   `json:"title"`
	State  string   `json:"state"` // StepDone, StepYours, StepDoing, StepBlocked or StepOthers
	Glyph  string   `json:"glyph"` // the state's sign
	Says   string   `json:"says"`  // where it stands, in a few words
	Turn   int      `json:"turn,omitempty"`
	Depth  int      `json:"depth,omitempty"` // how far it is indented: under the one it waits for, that one's depth + 1, to deepest
	Labels []string `json:"labels,omitempty"`
	Marks  []Mark   `json:"marks,omitempty"`
}

// Where a step stands.
const (
	StepDone    = "done"    // merged
	StepYours   = "yours"   // it waits for the human, to review (ReviewQueue.ForYou) or to merge; Turn is its place among those
	StepDoing   = "doing"   // the agents' turn
	StepBlocked = "blocked" // it waits for something else first
	StepOthers  = "others"  // open, and not the team's
)

var stepGlyphs = map[string]string{StepDone: "✓", StepYours: "👀", StepDoing: "🔧", StepBlocked: "⏸", StepOthers: "👤"}

func (s Step) listed() (string, string, []Mark, []string) { return s.Repo, s.Name, s.Marks, s.Labels }

// URL is the step's pull request on GitHub.
func (s Step) URL() string { return refURL(s.Ref, "pull") }

// URL is the request's issue on GitHub; "" when it has none.
func (r Request) URL() string {
	if r.Ref == "" {
		return ""
	}
	return refURL(r.Ref, "issues")
}

func refURL(ref, what string) string {
	repo, n, _ := strings.Cut(ref, "#")
	return "https://github.com/" + repo + "/" + what + "/" + n
}

// doneShown is how many merged steps a request lists when it has more than one above that: the
// latest, the ones before them as one line, so that what is still to do stays in view.
const doneShown = 3

// deepest is the most a step is indented, so that a long chain keeps its titles in view: the steps
// further down it follow each other there, each saying what it waits for.
const deepest = 5

// OnlySteps are the requests narrowed to the steps that f keeps (matches), without those left with
// none. Narrowed, no step is indented: what it waits for may be left out, and it still names it.
func OnlySteps(rs []Request, f ListFilter) []Request {
	if f.Repo == "" && f.Mark == "" && len(f.Labels) == 0 {
		return rs
	}
	var out []Request
	for _, r := range rs {
		var kept []Step
		earlier := 0
		for i, s := range r.Steps {
			if matches(s, f.Repo, f.Mark, f.Labels) {
				s.Depth = 0
				kept = append(kept, s)
				if i < r.Earlier {
					earlier++
				}
			}
		}
		if r.Steps, r.Earlier = kept, earlier; len(kept) > 0 {
			out = append(out, r)
		}
	}
	return out
}

// The two lists of what is for no issue.
const (
	noRequest  = "No issue"
	notTheTeam = "Outside the team"
)

// grouping is what Requests goes by: the pull requests that may be steps, each by its ref
// (owner/name#n), and the request each is in.
type grouping struct {
	t      *Team
	repos  []string
	open   openList
	queue  map[string]OpenPR   // the open ones
	refs   []string            // the open ones, in the review queue's order
	merged []string            // the merged ones, oldest first
	of     map[string][]string // by issue: the pull requests for it, merged and open
	in     map[string]string   // by pull request: its issue, noRequest or notTheTeam
}

// find is what ref names, and whether it is open; known is false when GitHub's lists have it
// neither open nor closed.
func (g *grouping) find(ref string) (it openItem, isOpen, known bool) {
	repo, num, _ := strings.Cut(ref, "#")
	n, _ := strconv.Atoi(num)
	if it, isOpen = g.open.Repos[repo][n]; isOpen {
		return it, true, true
	}
	it, known = g.open.Closed[repo][n]
	return it, false, known
}

func (g *grouping) name(ref string) string {
	repo, n, _ := strings.Cut(ref, "#")
	return shortRef(g.repos, repo) + "#" + n
}

// Requests are the requests under way, as GitHub last listed them: first those that wait for the
// human, in the order to review their steps, then the others as the review queue goes, then those
// with nothing open now, and last what is outside the team. An issue nothing was opened for yet is
// none.
func (t *Team) Requests(now time.Time) []Request {
	open := t.openWork()
	q := t.reviewQueue(open)
	g := &grouping{t: t, repos: t.teamRepos(), open: open, queue: map[string]OpenPR{}, of: map[string][]string{}, in: map[string]string{}}
	for _, p := range q.PRs {
		g.queue[p.Ref()], g.refs = p, append(g.refs, p.Ref())
	}
	for repo, items := range g.open.Closed {
		for n, it := range items {
			if it.PR && !it.Merged.IsZero() {
				g.merged = append(g.merged, repo+"#"+strconv.Itoa(n))
			}
		}
	}
	slices.SortFunc(g.merged, func(a, b string) int {
		x, _, _ := g.find(a)
		y, _, _ := g.find(b)
		return cmp.Or(x.Merged.Compare(y.Merged), compareRefs(a, b))
	})
	g.group()

	var order []string
	add := func(ref string) {
		if r := g.in[ref]; r != "" && r != notTheTeam && !slices.Contains(order, r) {
			order = append(order, r)
		}
	}
	turn := map[string]int{}
	for i, p := range q.ForYou(t.ReviewLabel) {
		turn[p.Ref()] = i + 1
		add(p.Ref())
	}
	for _, ref := range g.refs { // after those to review
		if g.yoursToMerge(ref) && turn[ref] == 0 {
			turn[ref] = len(turn) + 1
			add(ref)
		}
	}
	for _, p := range q.PRs {
		if !p.Others {
			add(p.Ref())
		}
	}
	for _, ref := range slices.Concat(g.refs, g.merged) { // those with only others' open, then with nothing open
		add(ref)
	}
	var out []Request
	for _, id := range append(order, notTheTeam) {
		if r := g.request(id, turn, now); len(r.Steps) > 0 {
			out = append(out, r)
		}
	}
	return out
}

// group says which request each pull request is in. One for several issues is in the first that
// another is for too, else in the first of all, so it shows once; one for none is where what it
// waits for is, or what waits for it. The issues are those the team's open pull requests are for,
// and the owner's open ones.
func (g *grouping) group() {
	for _, ref := range slices.Concat(g.merged, g.refs) {
		it, _, _ := g.find(ref)
		for _, i := range it.Issues {
			if is, _, known := g.find(i); known && !is.PR {
				g.of[i] = append(g.of[i], ref)
			}
		}
	}
	shown := map[string]bool{}
	place := func(ref string, all bool) {
		it, _, _ := g.find(ref)
		for _, i := range it.Issues {
			if n := len(g.of[i]); n > 0 && (all || shown[i]) && (g.in[ref] == "" || n > 1 && len(g.of[g.in[ref]]) == 1) {
				g.in[ref] = i
			}
		}
	}
	for _, ref := range g.refs {
		if !g.queue[ref].Others {
			place(ref, true)
			shown[g.in[ref]] = true
		}
	}
	for i := range g.of {
		if it, isOpen, _ := g.find(i); isOpen && !it.Others {
			shown[i] = true
		}
	}
	delete(shown, "")
	for _, ref := range slices.Concat(g.merged, g.refs) {
		if g.in[ref] == "" {
			place(ref, false)
		}
	}
	join := func(refs []string) { // each of refs with those it waits for, or did
		for more := true; more; {
			more = false
			for _, ref := range refs {
				it, _, _ := g.find(ref)
				for _, on := range slices.Concat(g.queue[ref].on, it.Deps) {
					if !slices.Contains(refs, on) {
						continue
					}
					switch a, b := g.in[ref], g.in[on]; {
					case a == "" && b != "":
						g.in[ref], more = b, true
					case a != "" && b == "":
						g.in[on], more = a, true
					}
				}
			}
		}
	}
	var refs []string // the merged ones for no issue too: a request keeps those that joined it
	for _, ref := range g.merged {
		it, _, _ := g.find(ref)
		if g.in[ref] != "" || !slices.ContainsFunc(it.Issues, func(i string) bool { is, _, _ := g.find(i); return !is.PR }) {
			refs = append(refs, ref)
		}
	}
	join(slices.Concat(refs, g.refs))
	for _, ref := range g.refs {
		if g.in[ref] == "" && !g.queue[ref].Others {
			g.in[ref] = noRequest
		}
	}
	join(g.refs) // what is not the team's, but the team's for no issue wait for
	for _, ref := range g.refs {
		if g.in[ref] == "" {
			g.in[ref] = notTheTeam
		}
	}
}

// request is the request id, an issue, noRequest or notTheTeam, with its steps; turn is the place
// of each pull request that waits for the human.
func (g *grouping) request(id string, turn map[string]int, now time.Time) Request {
	r := Request{Title: id}
	issue, isOpen, known := g.find(id)
	if known {
		r.Ref, r.Name, r.Title = id, g.name(id), issue.Title
	}
	var says []string
	for _, ref := range g.merged {
		if g.in[ref] == id {
			r.Steps = append(r.Steps, g.done(ref, now))
		}
	}
	if len(r.Steps) > doneShown+1 {
		r.Earlier = len(r.Steps) - doneShown
	}
	under, yours := map[string][]string{}, 0 // by the one it waits for; "" for none
	for _, ref := range g.refs {
		if g.in[ref] == id {
			on := g.under(ref)
			under[on] = append(under[on], ref)
			if turn[ref] > 0 {
				yours++
			}
		}
	}
	var emit func(on string, depth int)
	emit = func(on string, depth int) {
		for _, ref := range under[on] {
			r.Steps = append(r.Steps, g.step(ref, turn[ref], depth))
			emit(ref, min(depth+1, deepest))
		}
	}
	emit("", 0)
	if !known {
		says = append(says, fmt.Sprintf("%d open", len(r.Steps)))
	} else { // of all that are for the issue, or joined it
		all, done := len(r.Steps), 0
		for _, ref := range g.of[id] {
			if g.in[ref] != id {
				all++
			}
		}
		for _, ref := range g.merged {
			if g.in[ref] == id || slices.Contains(g.of[id], ref) {
				done++
			}
		}
		if says = append(says, fmt.Sprintf("%d of %d done", done, all)); done == all {
			says[0] = fmt.Sprintf("%d done, nothing open now", done)
		}
	}
	if yours == 1 {
		says = append(says, "1 waits for you")
	} else if yours > 1 {
		says = append(says, fmt.Sprintf("%d wait for you", yours))
	}
	if known && !isOpen {
		says = append(says, "the issue is closed")
	}
	for _, ref := range g.of[id] {
		if g.in[ref] != id {
			says = append(says, g.name(ref)+" is under "+g.name(g.in[ref]))
		}
	}
	r.Says = strings.Join(says, " · ")
	return r
}

// under is the one open pull request ref is listed under: the only one of its request it waits for,
// leaving out those another it waits for waits for itself; "" when there is none, or are several.
func (g *grouping) under(ref string) string {
	on := g.queue[ref].on
	var found []string
	for _, w := range on {
		if g.in[w] == g.in[ref] && !slices.ContainsFunc(on, func(o string) bool { return o != w && g.waits(o, w) }) {
			found = append(found, w)
		}
	}
	if len(found) == 1 {
		return found[0]
	}
	return ""
}

// waits says whether the open pull request ref waits for on, itself or through others.
func (g *grouping) waits(ref, on string) bool {
	seen := map[string]bool{}
	var from func(ref string) bool
	from = func(ref string) bool {
		if seen[ref] {
			return false
		}
		seen[ref] = true
		return slices.ContainsFunc(g.queue[ref].on, func(w string) bool { return w == on || from(w) })
	}
	return from(ref)
}

func (g *grouping) done(ref string, now time.Time) Step {
	it, _, _ := g.find(ref)
	repo, _, _ := strings.Cut(ref, "#")
	s := Step{Ref: ref, Name: g.name(ref), Repo: repo, Title: prSubject(it.Title), State: StepDone, Glyph: stepGlyphs[StepDone],
		Says: "merged " + dayOf(it.Merged, now), Labels: prLabels(it, g.open)}
	if it.Others && g.t.branchAgent(it.Head) == "" { // one of the team's agents' from before it was assigned is the team's
		s.Says += ", outside the team"
	}
	if hold := g.t.HoldLabel; hold != "" && hasLabel(it.Labels, hold) { // what depends on it still waits
		s.Says += " · " + g.t.labelSays(hold)
	}
	return s
}

// step is an open pull request as a step, turn its place among those that wait for the human, 0
// when it does not.
func (g *grouping) step(ref string, turn, depth int) Step {
	t, p := g.t, g.queue[ref]
	it, _, _ := g.find(ref)
	s := Step{Ref: ref, Name: p.Name, Repo: p.Repo, Title: prSubject(p.Title), Turn: turn, Depth: depth, Labels: p.Labels, Marks: p.Marks}
	author := t.branchAgent(it.Head)
	after := afterAll(g.after(ref))
	held, approved := t.HoldLabel != "" && hasLabel(it.Labels, t.HoldLabel), hasLabel(it.Labels, ApprovedLabel)
	var says []string
	say := func(what string) { says = append(says, what) }
	onNotes := or(author, "an agent") + " is on your " + plural(it.Talk.Waiting, "note")
	switch {
	case p.Others:
		s.State = StepOthers
		say("outside the team")
	case turn > 0:
		s.State = StepYours
		merge := g.yoursToMerge(ref)
		if turn == 1 && (!merge || p.answered) {
			say("review it now")
		} else if !merge || p.answered {
			say("review it " + ordinal(turn))
		}
		if p.answered {
			say(or(or(it.Talk.By, author), "an agent") + " answered you")
		}
		if merge {
			say("approved, no agent merges it: merge it yourself")
		} else if approved {
			say("approved")
		}
		if p.waits {
			say(onNotes)
		}
	case p.waits:
		s.State = StepDoing
		say(onNotes)
		if approved { // it merges meanwhile
			say("approved")
		}
	case hasLabel(it.Labels, LeaveLabel):
		s.State = StepBlocked
		say("left alone until you take " + LeaveLabel + " off")
	case after != "" || held:
		s.State = StepBlocked
	default:
		s.State = StepDoing
	}
	if after != "" {
		if s.State == StepYours || s.State == StepDoing {
			after = "merges " + after
		}
		say(after)
	}
	switch {
	case p.Others || turn > 0 || p.waits:
	case approved && it.Draft:
		say("approved, " + or(author, "an agent") + " is on it again")
	case approved && s.State == StepDoing:
		say("approved, " + strings.Join(t.mergers(p.Repo), " or ") + " merges it")
	case approved:
		say("approved")
	case it.Draft && s.State == StepBlocked:
		say("a draft")
	case it.Draft && author != "":
		say(author + " is on it")
	case it.Draft:
		say("a draft: being worked on")
	}
	if !p.Others {
		for _, name := range it.Labels { // what else its labels say of it
			l := findLabel(t.Labels(), name)
			said := strings.EqualFold(name, ApprovedLabel) || strings.EqualFold(name, t.ReviewLabel) || strings.EqualFold(name, LeaveLabel) && turn == 0 && !p.waits
			if !said && (l != nil && l.Emoji != "" || strings.EqualFold(name, t.HoldLabel)) {
				say(t.labelSays(name))
			}
		}
	}
	if len(says) == 0 {
		say("ready: the team checks it")
	}
	for _, i := range it.Issues {
		if i != g.in[ref] && slices.Contains(g.of[i], ref) {
			say(map[bool]string{true: "also ", false: ""}[g.in[ref] != notTheTeam] + "for " + g.name(i))
		}
	}
	s.Glyph, s.Says = stepGlyphs[s.State], strings.Join(says, " · ")
	return s
}

// labelSays is a label as a step says it: its emoji, if it has one, and its name as words.
func (t *Team) labelSays(name string) string {
	if l := findLabel(t.Labels(), name); l != nil && l.Emoji != "" {
		return l.Emoji + " " + labelWords(name)
	}
	return labelWords(name)
}

// yoursToMerge says whether the open pull request ref waits for the human to merge it: they
// approved it, which holds while an agent answers their notes, nothing holds it, and no agent
// merges in its repository.
func (g *grouping) yoursToMerge(ref string) bool {
	p := g.queue[ref]
	it, _, _ := g.find(ref)
	return hasLabel(it.Labels, ApprovedLabel) && !p.Others && !it.Draft && !hasLabel(it.Labels, LeaveLabel) &&
		(g.t.HoldLabel == "" || !hasLabel(it.Labels, g.t.HoldLabel)) && len(g.after(ref)) == 0 && len(g.t.mergers(p.Repo)) == 0
}

// after are what the open pull request ref waits for, as rota merge does (merge.go), by name, with
// why when that is not that it is an open pull request.
func (g *grouping) after(ref string) []string {
	p := g.queue[ref]
	it, _, _ := g.find(ref)
	var out []string
	for _, on := range p.on {
		out = append(out, g.name(on))
	}
	for _, on := range p.loop {
		out = append(out, g.name(on)+" (which waits for it too)")
	}
	for _, on := range it.Deps {
		d, isOpen, known := g.find(on)
		repo, _, _ := strings.Cut(on, "#")
		switch hold := g.t.HoldLabel; {
		case on == ref:
			out = append(out, "itself")
		case isOpen && d.PR: // in p.on or p.loop
		case !known && g.open.Closed[repo] == nil: // the list is from before rota kept what closed
			out = append(out, g.name(on)+" (not read yet)")
		case !known:
			out = append(out, g.name(on)+" (cannot be read)")
		case isOpen:
			out = append(out, g.name(on)+" (an open issue)")
		case d.PR && d.Merged.IsZero():
			out = append(out, g.name(on)+" (closed without merging)")
		case hold != "" && hasLabel(d.Labels, hold):
			out = append(out, g.name(on)+" ("+labelWords(hold)+")")
		}
	}
	for _, on := range it.Away {
		out = append(out, on+" (not in the team's repositories)")
	}
	return out
}

// afterAll is "after a, b and c", or "" for none.
func afterAll(names []string) string {
	switch n := len(names); n {
	case 0:
		return ""
	case 1:
		return "after " + names[0]
	default:
		return "after " + strings.Join(names[:n-1], ", ") + " and " + names[n-1]
	}
}

// ordinal is n as 1st, 2nd, 3rd, 4th, …
func ordinal(n int) string {
	end := "th"
	if n%100 < 11 || n%100 > 13 {
		end = or(map[int]string{1: "st", 2: "nd", 3: "rd"}[n%10], end)
	}
	return strconv.Itoa(n) + end
}

// dayOf is the day of at, as short as it stays clear at now.
func dayOf(at, now time.Time) string {
	at, now = at.Local(), now.Local()
	switch {
	case at.Format(time.DateOnly) == now.Format(time.DateOnly):
		return "today"
	case now.Sub(at) < 6*24*time.Hour:
		return at.Format("Mon")
	case at.Year() == now.Year():
		return at.Format("2 Jan")
	}
	return at.Format("2 Jan 2006")
}

// ForYouText says which pull requests wait for the human, in the order to take them.
func ForYouText(rs []Request) string {
	var yours []Step
	for _, r := range rs {
		for _, s := range r.Steps {
			if s.Turn > 0 {
				yours = append(yours, s)
			}
		}
	}
	if len(yours) == 0 {
		return "Nothing waits for you"
	}
	slices.SortFunc(yours, func(a, b Step) int { return cmp.Compare(a.Turn, b.Turn) })
	var names []string
	for i, s := range yours {
		if i == forYouNamed {
			names = append(names, fmt.Sprintf("%d more", len(yours)-i))
			break
		}
		names = append(names, s.Name)
	}
	return "For you: " + strings.Join(names, ", then ")
}

// forYouNamed is how many pull requests ForYouText names.
const forYouNamed = 4
