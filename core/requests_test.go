package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// requestsTeam is a team of dev and triage in o/app and o/api, with what GitHub last listed.
func requestsTeam(t *testing.T, l openList) *Team {
	t.Helper()
	root := t.TempDir()
	write(t, filepath.Join(root, "rota.conf"), "usage: off\nreview_label: rota:needs-review\nhold_label: rota:needs-rollout\n")
	write(t, filepath.Join(root, "agents", "dev.md"), "---\nenabled: true\nrepos: o/app, o/api\n---\ndev\n")
	write(t, filepath.Join(root, "agents", "triage.md"), "---\nenabled: true\ntools: Read,Bash(rota merge *)\nrepos: o/app, o/api\n---\ntriage\n")
	l.Time = time.Now()
	b, _ := json.Marshal(l)
	write(t, filepath.Join(root, openFile), string(b))
	return open(t, root)
}

// drawn is the requests as text: each with how far it is, and its steps indented under it.
func drawn(rs []Request) string {
	var out []string
	for _, r := range rs {
		out = append(out, strings.TrimSpace(r.Name+" "+r.Title)+": "+r.Says)
		for i, s := range r.Steps {
			if i < r.Earlier {
				continue
			}
			out = append(out, strings.Repeat("  ", s.Depth+1)+s.Glyph+" "+s.Name+" "+s.Says)
		}
	}
	return strings.Join(out, "\n")
}

func same(t *testing.T, got, want string) {
	t.Helper()
	if got = strings.TrimSpace(got); got != strings.TrimSpace(want) {
		t.Fatalf("got\n%s\n\nwant\n%s", got, strings.TrimSpace(want))
	}
}

var asksReview = []string{"rota:needs-review"}

// The Reviews tab groups the pull requests by the issue they are for: how far each request is, the
// merged steps, then the open ones under what they wait for, one that waits for several naming them
// all. What waits for the human comes first, in the order to review it, and says its turn. A pull
// request for no issue joins the request of what it waits for, or what waits for it.
func TestTheReviewsAreGroupedByRequest(t *testing.T) {
	now := time.Now()
	team := requestsTeam(t, openList{
		Repos: map[string]map[int]openItem{
			"o/app": {
				10: {Title: "move the reports"},
				3:  {Title: "feat(auth): sign-in", PR: true, Head: "dev/3", Issues: []string{"o/app#10"}, Labels: asksReview},
				4:  {Title: "remove the old", PR: true, Head: "dev/4", Issues: []string{"o/app#10"}, Deps: []string{"o/app#3", "o/api#2"}},
				20: {Title: "tell when it breaks"},
				5:  {Title: "alarms", PR: true, Head: "dev/5", Issues: []string{"o/app#20"}, Draft: true},
				30: {Title: "nothing opened for it yet"},
				6:  {Title: "a typo", PR: true, Head: "dev/6", Labels: []string{"rota:approved"}},
				7:  {Title: "a colleague's", PR: true, Head: "lee/7", Others: true},
			},
			"o/api": {
				2: {Title: "read the new", PR: true, Head: "dev/2", Deps: []string{"o/app#1"}, Draft: true, Issues: []string{"o/app#10"}},
				8: {Title: "say how, for no issue", PR: true, Head: "dev/8", Deps: []string{"o/app#3"}, Labels: asksReview},
			},
		},
		Closed: map[string]map[int]openItem{"o/app": {
			1: {Title: "add the account", PR: true, Head: "dev/1", Issues: []string{"o/app#10"}, Merged: now},
			9: {Title: "given up", PR: true, Issues: []string{"o/app#10"}},
		}},
	})
	write(t, team.Path(queueFile), `{"by":"triage","prs":[{"ref":"o/app#3"},{"ref":"o/api#8"}]}`)
	rs := team.Requests(now)
	same(t, drawn(rs), `
app#10 move the reports: 1 of 5 done · 2 wait for you
  ✓ app#1 merged today
  👀 app#3 review it now
    👀 api#8 review it 2nd · merges after app#3
  🔧 api#2 dev is on it
  ⏸ app#4 after app#3 and api#2
app#20 tell when it breaks: 0 of 1 done
  🔧 app#5 dev is on it
No issue: 1 open
  🔧 app#6 approved, triage merges it
Outside the team: 1 open
  👤 app#7 outside the team`)
	if s := rs[0].Steps[1]; s.Title != "Sign-in" || s.State != StepYours || s.Turn != 1 || s.URL() != "https://github.com/o/app/pull/3" || rs[0].URL() != "https://github.com/o/app/issues/10" {
		t.Fatalf("a step, without the prefix of its title, and where both are: %+v %s", s, rs[0].URL())
	}
	if got := ForYouText(rs); got != "For you: app#3, then api#8" {
		t.Fatalf("what waits for the human, in order: %s", got)
	}
	// narrowed: the requests with a step it keeps, none indented, how far each is unchanged
	same(t, drawn(OnlySteps(rs, ListFilter{Repo: "o/api"})), `
app#10 move the reports: 1 of 5 done · 2 wait for you
  👀 api#8 review it 2nd · merges after app#3
  🔧 api#2 dev is on it`)
	if rs[0].Steps[2].Depth != 1 {
		t.Fatal("narrowing changed the list it was made from")
	}
	// a step for no issue stays in its request once it is merged, so what is done only grows
	l := team.openWork()
	two := l.Repos["o/api"][2]
	delete(l.Repos["o/api"], 2)
	two.Issues, two.Merged = nil, now
	l.Closed["o/api"] = map[int]openItem{2: two}
	team.writeOpen(l)
	if rs := team.Requests(now); rs[0].Says != "2 of 5 done · 2 wait for you" {
		t.Fatalf("one merged for no issue: %s", drawn(rs))
	}
	if rs := requestsTeam(t, openList{Repos: map[string]map[int]openItem{"o/app": {1: {Title: "an issue"}}}}).Requests(now); len(rs) != 0 || ForYouText(rs) != "Nothing waits for you" {
		t.Fatalf("no pull requests: %+v", rs)
	}
}

// A blocked step says what it waits for as rota merge judges it, and why when that is not simply
// that it is open: a loop, an issue, one closed without merging, one merged that carries the
// hold_label, one GitHub does not have, or one in a repository rota does not read.
func TestAStepSaysWhatItWaitsFor(t *testing.T) {
	now := time.Now()
	team := requestsTeam(t, openList{
		Repos: map[string]map[int]openItem{"o/app": {
			1:  {Title: "one half", PR: true, Deps: []string{"o/app#2"}},
			2:  {Title: "the other", PR: true, Deps: []string{"o/app#1"}},
			3:  {Title: "after many", PR: true, Deps: []string{"o/app#9", "o/app#4", "o/app#5", "o/app#6", "o/app#99", "o/app#3"}, Away: []string{"other/lib#3"}},
			7:  {Title: "after 8 and what 8 waits for", PR: true, Deps: []string{"o/app#8", "o/app#10"}, Labels: []string{"rota:approved"}},
			8:  {Title: "stacked on 10", PR: true, Base: "dev/10", Head: "dev/8"},
			10: {Title: "left alone", PR: true, Head: "dev/10", Labels: []string{"rota:leave-alone"}},
			11: {Title: "waits on a rollout itself", PR: true, Labels: []string{"rota:needs-rollout"}},
			12: {Title: "on your notes", PR: true, Head: "dev/12", Labels: asksReview, Talk: talk{Waiting: 2}},
			13: {Title: "approved with a note", PR: true, Head: "dev/13", Labels: []string{"rota:approved"}, Talk: talk{Waiting: 1}},
			9:  {Title: "an issue"},
		}},
		Closed: map[string]map[int]openItem{"o/app": {
			4: {Title: "given up", PR: true},
			5: {Title: "merged, not rolled out", PR: true, Merged: now, Labels: []string{"rota:needs-rollout"}},
			6: {Title: "merged", PR: true, Merged: now},
		}},
	})
	same(t, drawn(team.Requests(now)), `
No issue: 9 open
  ⏸ app#2 after app#1 (which waits for it too)
    ⏸ app#1 after app#2
  ⏸ app#3 after app#9 (an open issue), app#4 (closed without merging), app#5 (needs rollout), app#99 (cannot be read), itself and other/lib#3 (not in the team's repositories)
  ⏸ app#10 left alone until you take rota:leave-alone off
    ⏸ app#8 after app#10
      ⏸ app#7 after app#8 and app#10 · approved
  ⏸ app#11 needs rollout
  🔧 app#12 dev is on your 2 notes
  🔧 app#13 dev is on your 1 note · approved`)
}

// One pull request for several issues shows once, in the one that has others too, which the other
// says; one that is not the team's shows in the team's request it is for, and its own issue, which
// is no one's in the team, is no request.
func TestAPullRequestShowsInOneRequest(t *testing.T) {
	now := time.Now()
	team := requestsTeam(t, openList{Repos: map[string]map[int]openItem{"o/app": {
		1:  {Title: "for both", PR: true, Issues: []string{"o/app#20", "o/app#21"}},
		2:  {Title: "for one", PR: true, Issues: []string{"o/app#21"}},
		3:  {Title: "a colleague's, for the team's", PR: true, Others: true, Issues: []string{"o/app#21"}},
		4:  {Title: "a colleague's, for their own", PR: true, Others: true, Issues: []string{"o/app#22"}},
		5:  {Title: "a colleague's the team waits for", PR: true, Others: true},
		6:  {Title: "waits for it", PR: true, Deps: []string{"o/app#5"}},
		20: {Title: "dark"}, 21: {Title: "contrast"}, 22: {Title: "theirs", Others: true},
	}}})
	same(t, drawn(team.Requests(now)), `
app#21 contrast: 0 of 3 done
  🔧 app#1 ready: the team checks it · also for app#20
  🔧 app#2 ready: the team checks it
  👤 app#3 outside the team
No issue: 2 open
  👤 app#5 outside the team
    ⏸ app#6 after app#5
Outside the team: 1 open
  👤 app#4 outside the team · for app#22`)
}

// A request with nothing open now stays while its issue is open, one whose issue is closed while a
// pull request for it is open, and one with many merged steps shows the last ones, the rest as one
// line.
func TestARequestKeepsWhatIsDone(t *testing.T) {
	now := at("2026-11-12T12:00:00Z")
	merged := map[int]openItem{30: {Title: "closed by hand"}}
	for i := 1; i <= 6; i++ {
		merged[i] = openItem{Title: "step", PR: true, Issues: []string{"o/app#20"}, Merged: now.AddDate(0, 0, 3*(i-6)), Others: i == 6}
	}
	merged[7] = openItem{Title: "long ago", PR: true, Labels: []string{"rota:needs-rollout"}, Issues: []string{"o/app#30"}, Merged: now.AddDate(-1, 0, 0)}
	team := requestsTeam(t, openList{
		Repos: map[string]map[int]openItem{"o/app": {
			20: {Title: "many steps"},
			8:  {Title: "the rest", PR: true, Issues: []string{"o/app#30"}},
		}},
		Closed: map[string]map[int]openItem{"o/app": merged},
	})
	rs := team.Requests(now)
	same(t, drawn(rs), `
app#30 closed by hand: 1 of 2 done · the issue is closed
  ✓ app#7 merged 12 Nov 2025 · needs rollout
  🔧 app#8 ready: the team checks it
app#20 many steps: 6 done, nothing open now
  ✓ app#4 merged 6 Nov
  ✓ app#5 merged Mon
  ✓ app#6 merged today, outside the team`)
	if rs[1].Earlier != 3 || len(rs[1].Steps) != 6 {
		t.Fatalf("the earlier ones are there, for whoever asks: %d of %d", rs[1].Earlier, len(rs[1].Steps))
	}
}

// What closed is kept as long as the open work is read by it: the merged pull requests for its
// issues, and what it depends on, with those for no issue that hang together with it, however long
// ago they closed. GitHub is asked by itself for what its list of the latest merged ones leaves out.
func TestTheOpenListKeepsWhatItsWorkIsReadBy(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "rota.conf"), "usage: off\nhold_label: rota:needs-rollout\n")
	write(t, filepath.Join(root, "agents", "dev.md"), "---\nenabled: true\nrepos: o/app\n---\ndev\n")
	log := filepath.Join(t.TempDir(), "asked")
	gh := func(open, merged string, one ...string) { // one: what GitHub says of an item asked for by itself, <n> <JSON>, …
		ask := ""
		for i := 0; i < len(one); i += 2 {
			ask += "*issues/" + one[i] + ") echo '" + one[i+1] + "' ;;\n"
		}
		write(t, log, "")
		fakeGh(t, `case "$*" in
*"pr list"*"--state open"*) echo '`+open+`' ;;
*"pr list"*"--state merged"*) `+merged+` ;;
*"issue list"*) echo '[{"number":8,"title":"eight"}]' ;;
*api*) echo "${2##*/}" >> `+log+`; case "$*" in
`+ask+`*) echo "not found" >&2; exit 1 ;; esac ;;
esac`)
	}
	kept := func(ask func(*Team)) string {
		t.Helper()
		ask(open(t, root))
		var l openList
		b, _ := os.ReadFile(filepath.Join(root, openFile))
		if err := json.Unmarshal(b, &l); err != nil {
			t.Fatal(err)
		}
		var out []string
		for n, it := range l.Closed["o/app"] {
			s := strconv.Itoa(n)
			if !it.PR {
				s += " issue"
			} else if it.Merged.IsZero() {
				s += " not merged"
			}
			out = append(out, s)
		}
		slices.Sort(out)
		asked, _ := os.ReadFile(log)
		ns := strings.Fields(string(asked))
		slices.Sort(ns)
		return strings.Join(out, ", ") + "; asked " + strings.Join(ns, " ")
	}
	all := func(team *Team) { // every repository, though the last list is new
		os.Rename(team.Path(openFile), team.Path("last"))
		b, _ := os.ReadFile(team.Path("last"))
		var l openList
		json.Unmarshal(b, &l)
		l.Time, l.Tried = time.Time{}, time.Time{}
		team.writeOpen(l)
		team.refreshOpen()
	}
	one := func(team *Team) {
		if err := team.relistOpen("o/app"); err != nil {
			t.Fatal(err)
		}
	}
	const two = `{"number":2,"title":"two","headRefName":"main","isCrossRepository":true,"body":"Part of #7\n\nDepends on #1, #11, #12 and other/lib#3"}`
	merged := `echo '[{"number":1,"title":"it depends on","body":"Depends on #6","mergedAt":"2026-11-01T10:00:00Z"},` +
		`{"number":3,"title":"for an open issue","body":"Part of #8","mergedAt":"2026-11-02T10:00:00Z"},{"number":4,"title":"for another","body":"Part of #9","mergedAt":"2026-11-02T10:00:00Z"},` +
		`{"number":5,"title":"for none, after 3","body":"Depends on #3","mergedAt":"2026-11-02T10:00:00Z"},{"number":6,"title":"for none, before 1","mergedAt":"2026-11-01T09:00:00Z"},` +
		`{"number":10,"title":"for none","mergedAt":"2026-11-01T09:00:00Z"}]'`
	seven, eleven := `{"title":"seven","state":"closed"}`, `{"title":"given up","state":"closed","pull_request":{"merged_at":null}}`
	gh("["+two+"]", merged, "7", seven, "11", eleven)
	if got, want := kept(all), "1, 11 not merged, 3, 5, 6, 7 issue; asked 11 12 7"; got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	gh("["+two+"]", `echo '[]'`)
	if got, want := kept(all), "1, 11 not merged, 3, 5, 6, 7 issue; asked 12"; got != want {
		t.Fatalf("older than what GitHub lists now\ngot  %s\nwant %s", got, want)
	}
	gh("["+two+`,{"number":13,"title":"thirteen","body":"Part of #8"}]`, `exit 1`)
	if got, want := kept(all), "1, 11 not merged, 3, 5, 6, 7 issue; asked 12"; got != want {
		t.Fatalf("GitHub does not list the merged ones\ngot  %s\nwant %s", got, want)
	}
	gh("["+two+"]", `exit 1`, "13", `{"title":"thirteen","state":"closed","pull_request":{"merged_at":"2026-11-03T10:00:00Z"},"labels":[{"name":"rota:needs-rollout"}]}`)
	if got, want := kept(one), "1, 11 not merged, 13, 3, 5, 6, 7 issue; asked 13"; got != want {
		t.Fatalf("one that was just merged, and nothing the human need not wait for\ngot  %s\nwant %s", got, want)
	}
	l := open(t, root).openWork()
	if it := l.Repos["o/app"][2]; it.Head != "" || !slices.Equal(it.Away, []string{"other/lib#3"}) {
		t.Fatalf("a fork's branch is none of the repository's, and what it waits for elsewhere is kept: %+v", it)
	}
	if it := l.Closed["o/app"][13]; !slices.Equal(it.Issues, []string{"o/app#8"}) || !hasLabel(it.Labels, "rota:needs-rollout") {
		t.Fatalf("what it was for, with its labels now: %+v", it)
	}
	// one that another depends on, merged just now, stays with its own issue
	gh(`[{"number":14,"title":"fourteen","body":"Part of #8"},{"number":15,"title":"fifteen","body":"Part of #7\n\nDepends on #14"}]`, merged, "7", seven)
	kept(all)
	gh(`[{"number":15,"title":"fifteen","body":"Part of #7\n\nDepends on #14"}]`, `exit 1`, "14", `{"title":"fourteen","state":"closed","pull_request":{"merged_at":"2026-11-03T10:00:00Z"}}`)
	kept(one)
	names := func(id string) string {
		for _, r := range open(t, root).Requests(time.Now()) {
			if r.Name == id {
				return drawn([]Request{r})
			}
		}
		return ""
	}
	if got := names("app#7"); !strings.Contains(got, "0 of 1 done") || strings.Contains(got, "app#14") {
		t.Fatalf("a step went to the request of what waits for it: %s", got)
	}
	if got := names("app#8"); !strings.Contains(got, "✓ app#14") {
		t.Fatalf("it left its own request: %s", got)
	}
}

// Approved where no agent merges, a pull request waits for the human to merge it, after those to
// review, once nothing holds it.
func TestAnApprovedStepWaitsForWhoeverMergesIt(t *testing.T) {
	now := time.Now()
	approved := []string{"rota:approved"}
	team := requestsTeam(t, openList{Repos: map[string]map[int]openItem{"o/app": {
		1: {Title: "approved", PR: true, Labels: approved},
		2: {Title: "approved, after 1", PR: true, Labels: approved, Deps: []string{"o/app#1"}},
		3: {Title: "to review", PR: true, Labels: asksReview},
		4: {Title: "approved with a note", PR: true, Head: "dev/4", Labels: approved, Talk: talk{Waiting: 1}},
	}}})
	same(t, drawn(team.Requests(now)), `
No issue: 4 open · 1 waits for you
  🔧 app#1 approved, triage merges it
    ⏸ app#2 after app#1 · approved
  👀 app#3 review it now
  🔧 app#4 dev is on your 1 note · approved`)
	write(t, team.Path("agents/triage.md"), "---\nenabled: false\n---\ntriage\n")
	rs := open(t, team.Root).Requests(now)
	same(t, drawn(rs), `
No issue: 4 open · 3 wait for you
  👀 app#1 approved, no agent merges it: merge it yourself
    ⏸ app#2 after app#1 · approved
  👀 app#3 review it now
  👀 app#4 approved, no agent merges it: merge it yourself · dev is on your 1 note`)
	if got := ForYouText(rs); got != "For you: app#3, then app#1, then app#4" {
		t.Fatalf("those to review first: %s", got)
	}
}

// Many pull requests that each depend on several do not slow the tab down.
func TestAWebOfDependenciesIsReadAtOnce(t *testing.T) {
	items := map[int]openItem{}
	for n := 1; n <= 60; n++ {
		it := openItem{Title: "step", PR: true}
		for d := max(1, n-3); d < n; d++ {
			it.Deps = append(it.Deps, "o/app#"+strconv.Itoa(d))
		}
		items[n] = it
	}
	team := requestsTeam(t, openList{Repos: map[string]map[int]openItem{"o/app": items}})
	done := make(chan []Request, 1)
	go func() { done <- team.Requests(time.Now()) }()
	select {
	case rs := <-done:
		if s := rs[0].Steps[59]; s.Depth != deepest || s.Says != "after app#57, app#58 and app#59" {
			t.Fatalf("each under the last one it waits for, no deeper than fits: %+v", s)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("not read in 10 s")
	}
}
