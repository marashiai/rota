package core

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeGitHub is a gh that answers from JSON files in a folder, by its arguments joined with _
// (flags and all, / as _), and logs each call; "help-<cmd>-<verb>" files answer --help.
func fakeGitHub(t *testing.T) (dir, gh string) {
	t.Helper()
	dir = t.TempDir()
	gh = filepath.Join(dir, "gh")
	script := `#!/usr/bin/env python3
import os, sys
d = os.path.dirname(os.path.abspath(sys.argv[0]))
a = sys.argv[1:]
open(os.path.join(d, "log"), "a").write(" ".join(a) + "\n")
if "--help" in a:
    p = os.path.join(d, "help-" + "-".join(a[:2]))
    print(open(p).read() if os.path.exists(p) else "")
    sys.exit(0)
key = "_".join(x for x in a if not x.startswith("query=")).replace("/", "_")
for name in sorted(os.listdir(d), key=len, reverse=True):
    if name.endswith(".json") and key.startswith(name[:-5]):
        print(open(os.path.join(d, name)).read()); sys.exit(0)
sys.stderr.write("no answer for: " + key + "\n"); sys.exit(1)
`
	if err := os.WriteFile(gh, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("ROTA_REAL_GH", gh)
	return dir, gh
}

func answer(t *testing.T, dir, key, json string) {
	t.Helper()
	write(t, filepath.Join(dir, strings.ReplaceAll(key, "/", "_")+".json"), json)
}

func ghLog(dir string) string {
	b, _ := os.ReadFile(filepath.Join(dir, "log"))
	return string(b)
}

// Each person's team works on what is assigned to them: the team's lists leave out what is
// assigned to no one or to a colleague, and keep it as open all the same.
func TestATeamWorksOnlyOnWhatIsAssignedToItsOwner(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "rota.conf"), "usage: off\nlisten: off\nowner: Amin\n")
	write(t, filepath.Join(root, "agents", "dev.md"), "---\nenabled: true\nrepos: o/app\n---\ndev\n")
	dir, _ := fakeGitHub(t)
	answer(t, dir, "pr_list_-R_o/app", `[{"number":1,"title":"mine","headRefName":"amin/dev/1","assignees":[{"login":"amin"}]},
		{"number":2,"title":"bob's","headRefName":"bob/dev/2","assignees":[{"login":"bob"}]},
		{"number":3,"title":"no one's","headRefName":"x","assignees":[]}]`)
	answer(t, dir, "issue_list_-R_o/app", `[{"number":4,"title":"mine","assignees":[{"login":"bob"},{"login":"amin"}]},{"number":5,"title":"no one's"}]`)
	team := open(t, root)
	items, err := team.listOpen("o/app")
	if err != nil || len(items) != 5 || items[1].Others || !items[2].Others || !items[3].Others || items[4].Others || !items[5].Others {
		t.Fatalf("all are open; only those assigned to the owner, whatever the case of the login, are the team's: %+v %v", items, err)
	}
	team.writeOpen(openList{Time: time.Now(), Tried: time.Now(), Repos: map[string]map[int]openItem{"o/app": items}})
	var issues []int
	for _, i := range team.Issues(OrderNewest) {
		issues = append(issues, i.Number)
	}
	var prs []int
	for _, p := range team.ReviewQueue().PRs {
		prs = append(prs, p.Number)
	}
	if !slices.Equal(issues, []int{4}) || !slices.Equal(prs, []int{1}) {
		t.Fatalf("the team's issues and pull requests are the owner's: %v %v", issues, prs)
	}
	if unknown, err := team.SetWorkOrder("planner", []string{"o/app#4 first", "o/app#5 a colleague's"}, nil); err != nil || !slices.Equal(unknown, []string{"o/app#5"}) {
		t.Fatalf("an order leaves out what is not the owner's: %v %v", unknown, err)
	}
	if p := team.Plan(); len(p.Issues) != 1 || p.Issues[0].Number != 4 {
		t.Fatalf("the plan holds the owner's issues: %+v", p)
	}
	if a := team.PRAgent("o/app", 1); a != "dev" {
		t.Fatalf("a branch <owner>/<agent>/… is that agent's: %q", a)
	}
	// notes about what was taken from the owner wait, unread; the human's own words do not
	for _, n := range []Note{{ID: "a", From: "maint", About: "o/app#2", Text: "rebase it"}, {ID: "b", From: "human", About: "o/app#2", Text: "why?"}, {ID: "c", From: "maint", About: "o/app#1", Text: "ok"}} {
		if err := team.addNote("dev", n.About, n.From, n.Text, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	job, _, read, err := team.brief(team.Agent("dev"), team.schedule(time.Now(), nil, nil))
	if err != nil || len(read) != 2 || slices.ContainsFunc(read, func(n Note) bool { return n.Text == "rebase it" }) ||
		!strings.Contains(job.Prompt, "1 note(s) about o/app#2, which are no longer assigned to Amin") || job.Owner != "Amin" || job.AnyWork ||
		!strings.Contains(job.Prompt, "Work only on those: list them with --assignee Amin") || strings.Contains(job.Prompt, "{ownwork}") {
		t.Fatalf("a teammate's note about what is no longer the owner's waits until it is again: %v %+v\n%s", err, read, job.Prompt)
	}
	dev := *team.Agent("dev")
	dev.AssignedOnly = false
	job, _, read, err = team.brief(&dev, team.schedule(time.Now(), nil, nil))
	if err != nil || len(read) != 3 || strings.Contains(job.Prompt, "no longer assigned") || job.Owner != "Amin" || !job.AnyWork ||
		!strings.Contains(job.Prompt, "You are not held to those: you may work on any issue, pull request and branch in your repositories") || strings.Contains(job.Prompt, "Work only on those") {
		t.Fatalf("an agent whose assigned_only is off reads every note, and is told it may work on anyone's: %v %+v\n%s", err, read, job.Prompt)
	}
}

// The team merges only what is assigned to its owner; the human merges what they like.
func TestMergeRefusesWhatIsNotTheOwners(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "rota.conf"), "usage: off\nlisten: off\nowner: amin\n")
	write(t, filepath.Join(root, "agents", "tri.md"), "---\nenabled: true\nrepos: o/app\n---\ntri\n")
	dir, _ := fakeGitHub(t)
	answer(t, dir, "pr_view_7_-R_o/app", `{"number":7,"state":"OPEN","baseRefName":"main","headRefName":"bob/dev/7","headRefOid":"abc1234","assignees":[{"login":"bob"}]}`)
	team := open(t, root)
	if _, err := team.Merge(context.Background(), "", "o/app#7", "abc1234"); err == nil || !strings.Contains(err.Error(), "o/app#7 is assigned to bob, not to amin") {
		t.Fatalf("a colleague's pull request is theirs to merge: %v", err)
	}
	if strings.Contains(ghLog(dir), "pr merge") {
		t.Fatalf("nothing merged:\n%s", ghLog(dir))
	}
	write(t, filepath.Join(root, "agents", "tri.md"), "---\nenabled: true\nrepos: o/app\nassigned_only: false\n---\ntri\n")
	team = open(t, root)
	if _, err := team.Merge(context.Background(), "", "o/app#7", "abc1234"); err == nil || !strings.Contains(err.Error(), "assigned to bob") {
		t.Fatalf("one that is not an agent of the team is held to the owner's: %v", err)
	}
	if _, err := team.Merge(context.Background(), "tri", "o/app#7", "abc1234"); err == nil || strings.Contains(err.Error(), "assigned to bob") || !strings.Contains(err.Error(), "no answer for: pr_list_-R_o_app_--state_open_--head_main") {
		t.Fatalf("an agent whose assigned_only is off merges a colleague's pull request: %v", err)
	}
}

// An agent deletes only its own branches, <owner>/<agent>/…, and of those named as before only
// one whose pull request is the owner's; never one whose pull request was handed to a colleague.
func TestAnAgentDeletesOnlyTheTeamsBranches(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "rota.conf"), "usage: off\nlisten: off\nowner: amin\n")
	write(t, filepath.Join(root, "agents", "dev.md"), "---\nenabled: true\nrepos: o/app\n---\ndev\n")
	dir, _ := fakeGitHub(t)
	answer(t, dir, "pr_list_-R_o/app_--head", `[]`)
	answer(t, dir, "pr_list_-R_o/app_--base", `[]`)
	answer(t, dir, "api_repos_o_app_git_refs_heads", `{"object":{"sha":"ccc"}}`)
	answer(t, dir, "api_-X_DELETE", ``)
	team := open(t, root)
	del := func(branch string) error {
		_, err := team.DeleteBranch(context.Background(), "dev", "app", branch)
		return err
	}
	if err := del("amin/dev/1-fix"); err != nil {
		t.Fatalf("the agent's own branch, named for the owner: %v", err)
	}
	if err := del("bob/dev/1-fix"); err == nil || !strings.Contains(err.Error(), "you delete only branches named amin/dev/<topic>") {
		t.Fatalf("a colleague's team's branch is not this agent's: %v", err)
	}
	if err := del("dev/2-old"); err == nil || !strings.Contains(err.Error(), "dev/2-old is not this team's") {
		t.Fatalf("one named as before, with no pull request, could be anyone's: %v", err)
	}
	answer(t, dir, "pr_list_-R_o/app_--head_dev/2-old_--state_all", `[{"number":2,"assignees":[{"login":"amin"}]}]`)
	if err := del("dev/2-old"); err != nil {
		t.Fatalf("one named as before whose pull request is the owner's is the team's: %v", err)
	}
	answer(t, dir, "pr_list_-R_o/app_--head_amin/dev/3_--state_all", `[{"number":3,"assignees":[{"login":"bob"}]},{"number":1,"assignees":[{"login":"amin"}]}]`)
	if err := del("amin/dev/3"); err == nil || !strings.Contains(err.Error(), "the branch of o/app#3, is assigned to bob") {
		t.Fatalf("its latest pull request was handed to a colleague: it is theirs now: %v", err)
	}
	write(t, filepath.Join(root, "agents", "dev.md"), "---\nenabled: true\nrepos: o/app\nassigned_only: false\n---\ndev\n")
	team = open(t, root)
	if err := del("amin/dev/3"); err != nil {
		t.Fatalf("an agent whose assigned_only is off deletes its own branch, whoever its pull request is assigned to: %v", err)
	}
	if err := del("bob/dev/1-fix"); err == nil || !strings.Contains(err.Error(), "you delete only branches named amin/dev/<topic>") {
		t.Fatalf("and only its own: %v", err)
	}
}

// The watcher tells the team only what happens to the owner's work. One given to the owner comes
// as its labels and its readiness; one taken from the owner reaches the agent at work.
func TestTheWatcherSeesOnlyTheOwnersWork(t *testing.T) {
	item := func(n int, pr bool, labels []string, who ...string) watchedItem {
		it := watchedItem{Number: n, Title: "t", UpdatedAt: time.Now()}
		for _, l := range labels {
			it.Labels.Nodes = append(it.Labels.Nodes, struct{ Name string }{l})
		}
		for _, w := range who {
			it.Assignees.Nodes = append(it.Assignees.Nodes, ghLogin{w})
		}
		return it
	}
	t0 := time.Now()
	first := watchedRepo{}
	first.Issues.Nodes = []watchedItem{item(1, false, []string{"rota"}, "amin"), item(2, false, nil, "bob"), item(3, false, []string{"rota"})}
	first.PullRequests.Nodes = []watchedItem{item(4, true, nil)}
	_, seen := watchDiff("o/app", "amin", nil, first, t0)
	next := watchedRepo{}
	next.Issues.Nodes = []watchedItem{item(1, false, []string{"rota"}, "bob"), item(2, false, []string{"rota"}, "bob"), item(3, false, []string{"rota"}, "amin")}
	next.PullRequests.Nodes = []watchedItem{item(4, true, []string{"rota:needs-review"}, "Amin")}
	merged := item(5, true, nil, "bob")
	merged.MergedAt = t0
	next.Merged.Nodes = []watchedItem{merged}
	evs, _ := watchDiff("o/app", "amin", &seen, next, t0.Add(watchEvery))
	reached := func(a *Agent) []string {
		var got []string
		for _, e := range evs {
			if e.reaches(a) {
				got = append(got, e.Kind+labelPart(e)+" "+e.Ref())
			}
		}
		slices.Sort(got)
		return got
	}
	want := []string{"issue-labeled:rota o/app#3", "pr-labeled:rota:needs-review o/app#4", "pr-ready o/app#4", "unassigned o/app#1"}
	if got := reached(&Agent{AssignedOnly: true}); !slices.Equal(got, want) {
		t.Fatalf("only the owner's work happens for the team:\n got %q\nwant %q", got, want)
	}
	// one whose assigned_only is off hears of what happens to anyone's as it happens, and of nothing
	// as given; that one was taken from the owner tells it nothing (tellUnassigned)
	want = []string{"issue-labeled:rota o/app#2", "pr-labeled:rota:needs-review o/app#4", "pr-merged o/app#5", "unassigned o/app#1"}
	if got := reached(&Agent{}); !slices.Equal(got, want) {
		t.Fatalf("anyone's work happens for an agent that works on anyone's:\n got %q\nwant %q", got, want)
	}
	seen.Owner = "" // as the watcher saw it before teams had owners
	evs, _ = watchDiff("o/app", "amin", &seen, next, t0.Add(watchEvery))
	for _, e := range evs {
		if e.Kind == unassignedKind || e.Number == 3 {
			t.Fatalf("whose each one was before is not known: nothing was given or taken: %+v", e)
		}
	}
}

// The guard reads which issue or pull request a gh command changes as gh does, flags and all.
func TestTheGuardFindsWhatAGhCommandChanges(t *testing.T) {
	valued := map[string]bool{"-R": true, "--repo": true, "-b": true, "--body": true, "-c": true, "--comment": true}
	for _, c := range []struct {
		args      []string
		sel, repo string
	}{
		{[]string{"5", "--body", "hi"}, "5", ""},
		{[]string{"--body", "12", "5"}, "5", ""},
		{[]string{"-b", "x", "-R", "o/app", "https://github.com/o/app/pull/5"}, "https://github.com/o/app/pull/5", "o/app"},
		{[]string{"-Ro/app", "--comment=done", "7", "--delete-branch"}, "7", "o/app"},
		{[]string{"--repo=o/app"}, "", "o/app"},
		{[]string{"--", "9"}, "9", ""},
	} {
		if sel, repo := ghSelector(c.args, valued); sel != c.sel || repo != c.repo {
			t.Fatalf("%q: %q %q, not %q %q", c.args, sel, repo, c.sel, c.repo)
		}
	}
	if got := withAssignee([]string{"issue", "create", "--title", "x"}, "amin"); !slices.Equal(got[len(got)-2:], []string{"--assignee", "amin"}) {
		t.Fatalf("what an agent opens is assigned to the owner: %q", got)
	}
	if got := withAssignee([]string{"pr", "create", "-a", "bob,Amin"}, "amin"); len(got) != 4 {
		t.Fatalf("once: %q", got)
	}
	to, branches := pushedBranches("To git@github-xafron:o/app.git\n*\trefs/heads/amin/dev/1:refs/heads/amin/dev/1\t[new branch]\n=\trefs/heads/x:refs/heads/x\t[up to date]\n!\trefs/heads/y:refs/heads/y\t[rejected] (fetch first)\n-\t:refs/heads/old\t[deleted]\n \trefs/tags/v1:refs/tags/v1\t[new tag]\nDone\n")
	if to != "git@github-xafron:o/app.git" || !slices.Equal(branches, []string{"amin/dev/1", "old"}) {
		t.Fatalf("a push changes the branches it creates, updates or deletes, not tags: %q %q", to, branches)
	}
}

// The guard refuses an agent's change to what is not its owner's, by gh, gh api, GraphQL and
// gloss, and lets it read anything.
func TestTheGuardRefusesChangesToOthersWork(t *testing.T) {
	dir, gh := fakeGitHub(t)
	write(t, filepath.Join(dir, "help-pr-comment"), "FLAGS\n  -b, --body text        The comment body text\n  -e, --editor           Skip prompts\n\nINHERITED FLAGS\n  -R, --repo [HOST/]OWNER/REPO   Select another repository\n")
	answer(t, dir, "pr_view_5_-R_o/app", `{"url":"https://github.com/o/app/pull/5","assignees":[{"login":"bob"}]}`)
	answer(t, dir, "pr_view_6", `{"url":"https://github.com/o/app/pull/6","assignees":[{"login":"amin"}]}`)
	answer(t, dir, "api_repos_o/app_issues_5", `{"html_url":"https://github.com/o/app/issues/5","assignees":[{"login":"bob"}]}`)
	answer(t, dir, "api_repos_o/app_issues_6", `{"html_url":"https://github.com/o/app/pull/6","assignees":[{"login":"amin"}]}`)
	answer(t, dir, "api_repos_o/app_issues_comments_77", `{"issue_url":"https://api.github.com/repos/o/app/issues/5"}`)
	answer(t, dir, "api_graphql_-f_-f_id=PR_kwDObob00001", `{"data":{"node":{"url":"https://github.com/o/app/pull/5","assignees":{"nodes":[{"login":"bob"}]}}}}`)
	answer(t, dir, "api_graphql_-f_-f_id=IC_kwDOmine0001", `{"data":{"node":{"pullRequest":{"url":"https://github.com/o/app/pull/6","assignees":{"nodes":[{"login":"amin"}]}}}}}`)
	g := guard{owner: "amin", run: ghAt(gh)}
	ctx := context.Background()
	refused := func(what string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "assigned to bob, not to amin") {
			t.Fatalf("%s is refused: %v", what, err)
		}
	}
	_, err := g.gh(ctx, []string{"pr", "comment", "--body", "6", "-R", "o/app", "5"})
	refused("a comment on a colleague's pull request", err)
	if _, err := g.gh(ctx, []string{"pr", "comment", "-b", "x", "6"}); err != nil {
		t.Fatalf("one on the owner's goes: %v", err)
	}
	if args, err := g.gh(ctx, []string{"pr", "view", "5", "-R", "o/app"}); err != nil || len(args) != 5 {
		t.Fatalf("reading is never refused: %v", err)
	}
	refused("a REST comment", g.api(ctx, []string{"repos/o/app/issues/5/comments", "-f", "body=x"}))
	refused("editing a comment on it", g.api(ctx, []string{"-X", "PATCH", "repos/o/app/issues/comments/77", "-f", "body=x"}))
	if err := g.api(ctx, []string{"repos/o/app/issues/6/labels", "-X", "POST", "-f", "labels[]=x"}); err != nil {
		t.Fatalf("a label on the owner's goes: %v", err)
	}
	if err := g.api(ctx, []string{"repos/o/app/issues/5"}); err != nil {
		t.Fatalf("a GET reads: %v", err)
	}
	refused("a GraphQL mutation", g.api(ctx, []string{"graphql", "-f", "query=mutation($id:ID!){markPullRequestReadyForReview(input:{pullRequestId:$id}){clientMutationId}}", "-f", "id=PR_kwDObob00001"}))
	if err := g.api(ctx, []string{"graphql", "-f", "query=mutation($id:ID!){minimizeComment(input:{subjectId:$id,classifier:OUTDATED}){clientMutationId}}", "-f", "id=IC_kwDOmine0001"}); err != nil {
		t.Fatalf("one on a comment on the owner's goes: %v", err)
	}
	if err := g.api(ctx, []string{"graphql", "-f", "query=mutation{createLabel(input:{name:\"x\"}){clientMutationId}}"}); err == nil || !strings.Contains(err.Error(), "could not tell") {
		t.Fatalf("a mutation the guard cannot place is refused: %v", err)
	}
	in := filepath.Join(t.TempDir(), "q.json")
	write(t, in, `{"query":"mutation($id:ID!){closePullRequest(input:{pullRequestId:$id}){clientMutationId}}","variables":{"id":"PR_kwDObob00001"}}`)
	answer(t, dir, "api_graphql_-f_-f_id=PR_kwDObob00001", `{"data":{"node":{"url":"https://github.com/o/app/pull/5","assignees":{"nodes":[{"login":"bob"}]}}}}`)
	refused("a mutation from a file", g.api(ctx, []string{"graphql", "--input", in}))
	refused("a full URL", g.api(ctx, []string{"-X", "POST", "https://api.github.com/repos/o/app/issues/5/comments", "-f", "body=x"}))
	if err := g.api(ctx, []string{"graphql", "-f", "query={viewer{login}}"}); err != nil {
		t.Fatalf("a query reads: %v", err)
	}
	if err := g.api(ctx, []string{"-X", "PATCH", "repos/o/app/labels/bug", "-f", "color=000000"}); err == nil || !strings.Contains(err.Error(), "shared") {
		t.Fatalf("a label is everyone's: %v", err)
	}
	if _, err := g.gh(ctx, []string{"label", "edit", "bug", "--color", "000000"}); err == nil {
		t.Fatal("by gh label too")
	}
	refused("a gloss reply", g.gloss(ctx, []string{"reply", "o/app#5", "n1", "--as", "dev", "--text", "done"}))
	refused("resolving a note", g.gloss(ctx, []string{"resolve", "o/app#5", "n1", "--as", "dev"}))
	if err := g.gloss(ctx, []string{"notes", "o/app#5"}); err != nil {
		t.Fatalf("gloss reads: %v", err)
	}

	// an agent whose assigned_only is off changes anyone's; a label is still a person's, and what it
	// opens is still the owner's
	g.anyone = true
	if _, err := g.gh(ctx, []string{"pr", "comment", "--body", "6", "-R", "o/app", "5"}); err != nil {
		t.Fatalf("a comment on a colleague's pull request goes: %v", err)
	}
	for _, args := range [][]string{{"repos/o/app/issues/5/comments", "-f", "body=x"}, {"-X", "PATCH", "repos/o/app/issues/comments/77", "-f", "body=x"},
		{"graphql", "-f", "query=mutation($id:ID!){markPullRequestReadyForReview(input:{pullRequestId:$id}){clientMutationId}}", "-f", "id=PR_kwDObob00001"}} {
		if err := g.api(ctx, args); err != nil {
			t.Fatalf("gh api %q goes: %v", args, err)
		}
	}
	if err := g.gloss(ctx, []string{"reply", "o/app#5", "n1", "--as", "dev", "--text", "done"}); err != nil {
		t.Fatalf("a gloss reply goes: %v", err)
	}
	if err := g.api(ctx, []string{"-X", "PATCH", "repos/o/app/labels/bug", "-f", "color=000000"}); err == nil || !strings.Contains(err.Error(), "shared") {
		t.Fatalf("a label is everyone's still: %v", err)
	}
	if args, err := g.gh(ctx, []string{"issue", "create", "--title", "x"}); err != nil || !slices.Equal(args[len(args)-2:], []string{"--assignee", "amin"}) {
		t.Fatalf("what it opens is assigned to the owner still: %q %v", args, err)
	}
}

// A push goes to the team's branches and the default branch; never to a colleague's.
func TestTheGuardRefusesAPushToAColleaguesBranch(t *testing.T) {
	dir, gh := fakeGitHub(t)
	answer(t, dir, "api_repos_o_app", `{"default_branch":"main"}`)
	answer(t, dir, "pr_list_-R_o/app_--head", `[]`)
	answer(t, dir, "pr_list_-R_o/app_--head_dev/7_--state_all", `[{"number":7,"assignees":[{"login":"bob"}]}]`)
	base := t.TempDir()
	remote := filepath.Join(base, "o", "app.git")
	work := filepath.Join(base, "work")
	git := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	os.MkdirAll(remote, 0o755)
	git(remote, "init", "-q", "--bare", "-b", "main")
	git(base, "clone", "-q", remote, work)
	git(work, "commit", "-q", "--allow-empty", "-m", "one")
	realGit, _ := exec.LookPath("git")
	g := guard{owner: "amin", run: ghAt(gh), git: realGit}
	was := githubRemote
	defer func() { githubRemote = was }()
	githubRemote = func(u string) (string, bool) { return "o/app", u == remote } // the remote on this machine stands for GitHub
	push := func(args ...string) error {
		t.Helper()
		wd, _ := os.Getwd()
		defer os.Chdir(wd)
		os.Chdir(work)
		return g.push(context.Background(), append([]string{"push", "origin"}, args...))
	}
	if err := push("HEAD:main"); err != nil {
		t.Fatalf("the default branch is GitHub's branch protection's to guard: %v", err)
	}
	git(work, "push", "-q", "origin", "HEAD:main")
	if err := push("HEAD:refs/heads/amin/dev/1"); err != nil {
		t.Fatalf("a branch named for the owner, with no pull request, is the team's: %v", err)
	}
	if err := push("HEAD:refs/heads/bob/dev/2"); err == nil || !strings.Contains(err.Error(), "bob/dev/2 is not this team's") {
		t.Fatalf("a colleague's is refused: %v", err)
	}
	if err := push("HEAD:refs/heads/dev/7"); err == nil || !strings.Contains(err.Error(), "assigned to bob, not to amin") {
		t.Fatalf("so is a branch whose pull request is a colleague's: %v", err)
	}
	if err := g.push(context.Background(), []string{"-C", work, "status"}); err != nil {
		t.Fatalf("what is no push passes: %v", err)
	}
	g.anyone = true
	if err := push("HEAD:refs/heads/dev/7"); err != nil {
		t.Fatalf("an agent whose assigned_only is off pushes to a colleague's pull request: %v", err)
	}
	g.anyone = false
	githubRemote = func(string) (string, bool) { return "", false }
	if err := push("HEAD:refs/heads/bob/dev/2"); err != nil {
		t.Fatalf("a push elsewhere, such as to a deploy target, is no one's work on GitHub: %v", err)
	}
	githubRemote = was
	for u, want := range map[string]string{"git@github.com:o/app.git": "o/app", "https://github.com/o/app": "o/app", "ssh://git@github.com/o/app.git": "o/app",
		"https://x.ghe.com/o/app.git": "o/app", "git@gitlab.com:o/app.git": "", "dokku@deploy.example.com:app": "", remote: ""} {
		if repo, _ := githubRemote(u); repo != want {
			t.Fatalf("%s is %q on GitHub, not %q", u, want, repo)
		}
	}
}

// The guard stands first on a shift's PATH, in front of the real tools.
func TestTheGuardStandsInFrontOfTheTools(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "rota.conf"), "usage: off\nlisten: off\n")
	c := open(t, root).Config
	bin := t.TempDir()
	write(t, filepath.Join(bin, "gh"), "#!/bin/sh\n")
	os.Chmod(filepath.Join(bin, "gh"), 0o755)
	env, err := guardEnv(c, "amin", false, []string{"PATH=" + bin, "HOME=/h", "ROTA_ANY_WORK=1"})
	dir := c.Path(guardDir)
	if err != nil || getEnv(env, "PATH") != dir+":"+bin || getEnv(env, "ROTA_REAL_GH") != filepath.Join(bin, "gh") || getEnv(env, "ROTA_OWNER") != "amin" || getEnv(env, "CLAUDE_ENV_FILE") != filepath.Join(dir, "env.sh") {
		t.Fatalf("the guard first, the real gh for it to run: %v %q", err, env)
	}
	if getEnv(env, "ROTA_ANY_WORK") != "" {
		t.Fatalf("an agent held to the owner's work is held, whatever the environment said: %q", env)
	}
	if env, _ := guardEnv(c, "amin", true, []string{"PATH=" + bin}); getEnv(env, "ROTA_ANY_WORK") != "1" || getEnv(env, "ROTA_OWNER") != "amin" {
		t.Fatalf("an agent whose assigned_only is off may change anyone's, and opens for the owner: %q", env)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "gh")); !strings.Contains(string(b), " guard gh \"$@\"") {
		t.Fatalf("the script runs rota guard gh:\n%s", b)
	}
	if fileExists(filepath.Join(dir, "gloss")) && getEnv(env, "ROTA_REAL_GLOSS") == "" {
		t.Fatal("a tool this machine lacks gets no script")
	}
}

// rota's own gh acts as gh_login: its calls carry the token gh keeps for that login, a shift's own
// GH_TOKEN stays, the review client reads notes as it too, and with no owner the team is its.
func TestRotasOwnGhActsAsGhLogin(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "rota.conf"), "usage: off\nlisten: off\ngh_login: alice\n")
	log := filepath.Join(root, "gh.log")
	fakeGh(t, `if [ "$1 $2 $3" = "auth token --user" ]; then [ "$4" = alice ] && echo tok-alice && exit 0; exit 1; fi
echo "$1 $2 as ${GH_TOKEN:-none}" >> `+log+`; echo '[]'`)
	tokenSaid.login = ""
	t.Setenv("GH_TOKEN", "")
	team := open(t, root)
	ctx := context.Background()
	if err := team.gh(ctx, nil, "label", "list"); err != nil {
		t.Fatal(err)
	}
	if err := team.ghWith(ctx, append(os.Environ(), "GH_TOKEN=tok-shift"), nil, "pr", "list"); err != nil {
		t.Fatal(err)
	}
	if got, want := readFile(log), "label list as tok-alice\npr list as tok-shift\n"; got != want {
		t.Errorf("gh ran as:\n%s\nwant:\n%s", got, want)
	}
	if c, err := team.ReviewClient(); err != nil || c.Token != "tok-alice" {
		t.Errorf("the review client acts as %q, %v; want alice's token", c.Token, err)
	}
	if owner, err := team.owner(); owner != "alice" || err != nil {
		t.Errorf("with no owner, the team is %q's, %v; want gh_login's, alice", owner, err)
	}

	// a gh_login gh is not logged in with is said, and gh is not run as another account
	write(t, filepath.Join(root, "rota.conf"), "usage: off\nlisten: off\ngh_login: bob\n")
	team = open(t, root)
	if err := team.gh(ctx, nil, "label", "list"); err == nil || !strings.Contains(err.Error(), "not logged in as bob") {
		t.Errorf("gh as a login gh does not have: %v", err)
	}
	if got := readFile(log); strings.Count(got, "\n") != 2 {
		t.Errorf("gh ran without bob's login:\n%s", got)
	}
}
