package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"rota/gloss/review"
)

// The guard keeps a shift's agent off what is not its owner's (owner.go). rota puts a script for
// each of gh, git and gloss first on the shift's PATH, which runs rota guard <tool> <args>: the
// guard checks what the command would change, and runs the real tool when it is the owner's, or
// refuses, saying why. It refuses a change to an issue or a pull request that is not assigned to
// the owner (a comment, an edit, a label, a review, a close, a merge, a note), a push to or the
// deletion of a branch that is not the team's, and a change to a label, which every team in the
// repository shares; a new issue or pull request it assigns to the owner. An agent whose
// assigned_only is off may change any issue, pull request and branch; the rest holds for it too.
// Reading is never refused. It keeps an agent from a colleague's work by mistake; it is not a wall against an agent
// that means to get around it, which only GitHub's permissions could be, and GitHub has none
// for one issue at a time.

// guardDir holds the scripts, in the folder of the machine that runs the shift.
const guardDir = ".guard"

// guardTools are what the guard stands in front of.
var guardTools = []string{"gh", "git", "gloss"}

// guardEnv sets up the guard for a shift of owner's team, of an agent that may change what is not
// the owner's when anyWork: the scripts, the real tools for it to run, and the shift's PATH with
// the scripts first. Claude Code builds each command's shell from
// the person's shell profile, which may put other folders first: the script it reads before each
// command (CLAUDE_ENV_FILE) puts the guard first again.
func guardEnv(c *Config, owner string, anyWork bool, env []string) ([]string, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	dir := c.Path(guardDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	path := getEnv(env, "PATH")
	for _, tool := range guardTools {
		real := lookPathIn(tool, path, dir)
		if real == "" { // not on this machine: nothing to guard, and no script of an earlier shift's
			os.Remove(filepath.Join(dir, tool))
			continue
		}
		script := "#!/bin/sh\nexec " + shellQuote(self) + " guard " + tool + " \"$@\"\n"
		if err := writeWhole(filepath.Join(dir, tool), []byte(script)); err != nil {
			return nil, err
		}
		if err := os.Chmod(filepath.Join(dir, tool), 0o755); err != nil {
			return nil, err
		}
		env = setEnv(env, "ROTA_REAL_"+strings.ToUpper(tool), real)
	}
	profile := filepath.Join(dir, "env.sh")
	if err := writeWhole(profile, []byte("export PATH="+shellQuote(dir)+":\"$PATH\"\n")); err != nil {
		return nil, err
	}
	env = setEnv(env, "ROTA_OWNER", owner)
	env = slices.DeleteFunc(env, func(e string) bool { return strings.HasPrefix(e, "ROTA_ANY_WORK=") })
	if anyWork {
		env = append(env, "ROTA_ANY_WORK=1")
	}
	env = setEnv(env, "PATH", dir+string(os.PathListSeparator)+path)
	if getEnv(env, "CLAUDE_ENV_FILE") == "" {
		env = setEnv(env, "CLAUDE_ENV_FILE", profile)
	}
	return env, nil
}

// lookPathIn finds tool in path, leaving out the guard's own folder.
func lookPathIn(tool, path, skip string) string {
	for _, d := range filepath.SplitList(path) {
		if d == "" || filepath.Clean(d) == filepath.Clean(skip) {
			continue
		}
		p := filepath.Join(d, tool)
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return p
		}
	}
	return ""
}

func getEnv(env []string, key string) string {
	for i := len(env) - 1; i >= 0; i-- {
		if k, v, ok := strings.Cut(env[i], "="); ok && k == key {
			return v
		}
	}
	return ""
}

func setEnv(env []string, key, value string) []string {
	env = slices.DeleteFunc(env, func(e string) bool { return strings.HasPrefix(e, key+"=") })
	return append(env, key+"="+value)
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// Guard runs tool (gh, git or gloss) with args for an agent's shift, once the guard finds it
// changes nothing that is not the owner's: rota guard <tool> <args>. It does not return when it
// runs the tool.
func Guard(tool string, args []string) error {
	if !slices.Contains(guardTools, tool) {
		return fmt.Errorf("the guard stands only in front of %s", strings.Join(guardTools, ", "))
	}
	real := os.Getenv("ROTA_REAL_" + strings.ToUpper(tool))
	if real == "" { // looking it up could find the guard's own script
		return fmt.Errorf("%s is not installed on this machine", tool)
	}
	if owner := os.Getenv("ROTA_OWNER"); owner != "" {
		g := guard{owner: owner, anyone: os.Getenv("ROTA_ANY_WORK") == "1", run: ghAt(or(os.Getenv("ROTA_REAL_GH"), "gh")), git: real}
		ctx := context.Background()
		var err error
		switch tool {
		case "gh":
			args, err = g.gh(ctx, args)
		case "git":
			err = g.push(ctx, args)
		case "gloss":
			err = g.gloss(ctx, args)
		}
		if err != nil {
			return fmt.Errorf("refused: %w", err)
		}
	}
	return syscall.Exec(real, append([]string{tool}, args...), os.Environ())
}

// ghAt runs the gh at path, in this directory and environment, as Team.gh runs gh.
func ghAt(path string) ghRunner {
	return func(ctx context.Context, out any, args ...string) error {
		ctx, cancel := context.WithTimeout(ctx, ghTimeout)
		defer cancel()
		var stdout, stderr bytes.Buffer
		cmd := exec.CommandContext(ctx, path, args...)
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("gh %s: %s", strings.Join(args[:min(2, len(args))], " "), or(strings.TrimSpace(tail(stderr.String(), 300)), err.Error()))
		}
		switch out := out.(type) {
		case nil:
			return nil
		case *string:
			*out = stdout.String()
			return nil
		default:
			return json.Unmarshal(stdout.Bytes(), out)
		}
	}
}

type guard struct {
	owner    string   // whom what the shift opens is assigned to, and whose work alone it changes
	anyone   bool     // it may change anyone's work too: its agent's assigned_only is off
	run      ghRunner // the real gh
	git      string   // the real git
	glossAPI string   // GitHub's API for gloss: api.github.com unless set (tests)
}

// ghItemChanges are the gh commands that change the issue or pull request they name.
var ghItemChanges = map[string][]string{
	"pr":    {"comment", "edit", "close", "reopen", "ready", "review", "merge", "lock", "unlock", "update-branch"},
	"issue": {"comment", "edit", "close", "reopen", "lock", "unlock", "pin", "unpin", "transfer", "delete", "develop"},
}

// gh checks a gh command, and gives it as it is to run: one that opens an issue or a pull request
// assigns it to the owner too.
func (g guard) gh(ctx context.Context, args []string) ([]string, error) {
	if len(args) < 2 {
		return args, nil
	}
	cmd, verb := args[0], args[1]
	switch {
	case cmd == "api":
		return args, g.api(ctx, args[1:])
	case cmd == "label" && slices.Contains([]string{"edit", "delete", "clone"}, verb):
		return nil, errors.New("a label is shared by everyone who works in the repository: only a person changes one (rota labels creates the team's missing ones)")
	case (cmd == "issue" || cmd == "pr") && verb == "create":
		return withAssignee(args, g.owner), nil
	case !slices.Contains(ghItemChanges[cmd], verb):
		return args, nil
	}
	ready := cmd == "pr" && verb == "ready" && !slices.Contains(args, "--undo")
	if g.anyone && !ready { // anyone's is the shift's to change
		return args, nil
	}
	sel, repo := ghSelector(args[2:], ghValued(cmd, verb))
	view := []string{cmd, "view"}
	if sel != "" {
		view = append(view, sel)
	}
	if repo != "" {
		view = append(view, "-R", repo)
	}
	var it struct {
		URL       string    `json:"url"`
		Assignees []ghLogin `json:"assignees"`
	}
	if err := g.run(ctx, &it, append(view, "--json", "url,assignees")...); err != nil {
		return nil, fmt.Errorf("the guard could not tell which %s gh %s %s changes, so it changes nothing (%v): name it by its number first, as gh %s %s <number> …", map[string]string{"pr": "pull request", "issue": "issue"}[cmd], cmd, verb, err, cmd, verb)
	}
	if logins := loginsOf(it.Assignees); !assignedTo(g.only(), logins) {
		return nil, notAssigned(it.URL, g.only(), logins)
	}
	if ready {
		g.resolveSuperseded(ctx, it.URL)
	}
	return args, nil
}

// resolveSuperseded resolves, as a pull request is marked ready for review, the agents' notes on
// lines a later commit changed (review.Superseded): they speak of code that is gone, and the human
// would read them as true of the code now. It tells the agent which, so it can post again what
// still holds, and never stops the command.
func (g guard) resolveSuperseded(ctx context.Context, url string) {
	ids, err := g.superseded(ctx, url)
	switch {
	case err != nil:
		fmt.Fprintf(os.Stderr, "rota: could not resolve the notes on lines a later commit changed (%v): resolve yours that no longer hold with gloss resolve\n", err)
	case len(ids) > 0:
		fmt.Fprintf(os.Stderr, "rota: resolved %d note(s) on lines a later commit changed: %s. Post again, on the line as it is now, what still holds of yours.\n", len(ids), strings.Join(ids, ", "))
	}
}

func (g guard) superseded(ctx context.Context, url string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	var token string
	if err := g.run(ctx, &token, "auth", "token"); err != nil {
		return nil, err
	}
	ref, err := review.ParseRef(url, "")
	if err != nil {
		return nil, err
	}
	c := review.NewClient(strings.TrimSpace(token))
	if g.glossAPI != "" {
		c.API = g.glossAPI
	}
	rv, err := c.Load(ctx, ref)
	if err != nil {
		return nil, err
	}
	done, err := c.ResolveSuperseded(ctx, rv)
	ids := make([]string, len(done))
	for i, t := range done {
		ids[i] = t.ID
	}
	return ids, err
}

// withAssignee adds the owner to a gh issue create or gh pr create that does not assign it.
func withAssignee(args []string, owner string) []string {
	for i, a := range args {
		v, ok := "", false
		switch {
		case a == "-a" || a == "--assignee":
			if i+1 < len(args) {
				v, ok = args[i+1], true
			}
		case strings.HasPrefix(a, "--assignee="):
			v, ok = strings.TrimPrefix(a, "--assignee="), true
		case strings.HasPrefix(a, "-a") && len(a) > 2:
			v, ok = strings.TrimPrefix(a[2:], "="), true
		}
		if ok && slices.ContainsFunc(strings.Split(v, ","), func(l string) bool { return strings.EqualFold(strings.TrimSpace(l), owner) }) {
			return args
		}
	}
	return append(slices.Clone(args), "--assignee", owner)
}

// ghFlagLine is a flag in gh's help: its short form, its long form, and the kind of value it takes.
var ghFlagLine = regexp.MustCompile(`^\s+(?:(-[A-Za-z]), )?(--[A-Za-z0-9-]+)(?: (\S+))?\s{2,}`)

// ghValued are the flags of gh <cmd> <verb> that take a value, short and long, as this machine's
// gh's help lists them.
func ghValued(cmd, verb string) map[string]bool {
	valued := map[string]bool{"-R": true, "--repo": true}
	out, err := exec.Command(or(os.Getenv("ROTA_REAL_GH"), "gh"), cmd, verb, "--help").Output()
	if err != nil {
		return valued
	}
	for _, line := range strings.Split(string(out), "\n") {
		if m := ghFlagLine.FindStringSubmatch(line); m != nil && m[3] != "" {
			valued[m[2]] = true
			if m[1] != "" {
				valued[m[1]] = true
			}
		}
	}
	return valued
}

// ghSelector is the issue or pull request a gh command names, its first argument that is no
// flag or flag's value, and the repository it names with -R.
func ghSelector(args []string, valued map[string]bool) (sel, repo string) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			if sel == "" && i+1 < len(args) {
				sel = args[i+1]
			}
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			if sel == "" {
				sel = a
			}
			continue
		}
		name, value, has := strings.Cut(a, "=")
		if !strings.HasPrefix(a, "--") && len(a) > 2 { // -Rowner/name, -R=owner/name
			name, value, has = a[:2], strings.TrimPrefix(a[2:], "="), true
		}
		if !has && valued[name] && i+1 < len(args) {
			i++
			value = args[i]
		}
		if name == "-R" || name == "--repo" {
			repo = value
		}
	}
	return sel, repo
}

// Paths of gh api under repos/<owner>/<name>/ that change one issue or pull request, a branch, or
// the labels.
var (
	apiItem         = regexp.MustCompile(`^(?:issues|pulls)/(\d+)(?:/|$)`)
	apiIssueComment = regexp.MustCompile(`^issues/comments/(\d+)(?:/|$)`)
	apiPRComment    = regexp.MustCompile(`^pulls/comments/(\d+)(?:/|$)`)
	apiBranch       = regexp.MustCompile(`^git/refs/heads/(.+)$`)
	apiLabels       = regexp.MustCompile(`^labels(?:/|$)`)
	nodeID          = regexp.MustCompile(`\b(?:I|PR|IC|PRR|PRRC|PRRT|REF)_[A-Za-z0-9_-]{8,}`)
	mutation        = regexp.MustCompile(`\bmutation\b`)
)

// api checks a gh api command: one that changes an issue or a pull request, or what is on one, a
// branch, or a label, by REST or by a GraphQL mutation.
func (g guard) api(ctx context.Context, args []string) error {
	method, endpoint, body, input := "", "", false, ""
	fields := map[string]string{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") {
			if endpoint == "" {
				endpoint = a
			}
			continue
		}
		name, value, has := strings.Cut(a, "=")
		if !strings.HasPrefix(a, "--") && len(a) > 2 {
			name, value, has = a[:2], strings.TrimPrefix(a[2:], "="), true
		}
		switch name {
		case "-X", "--method", "-f", "--raw-field", "-F", "--field", "--input", "-H", "--header", "-q", "--jq", "-t", "--template", "--hostname", "--cache", "-p", "--preview":
			if !has && i+1 < len(args) {
				i++
				value = args[i]
			}
		}
		switch name {
		case "-X", "--method":
			method = strings.ToUpper(value)
		case "-f", "--raw-field", "-F", "--field":
			k, v, _ := strings.Cut(value, "=")
			if (name == "-F" || name == "--field") && strings.HasPrefix(v, "@") && v != "@-" {
				if b, err := os.ReadFile(v[1:]); err == nil {
					v = string(b)
				}
			}
			fields[k], body = v, true
		case "--input":
			body, input = true, value
		}
	}
	if method == "" {
		method = "GET"
		if body {
			method = "POST"
		}
	}
	if u, err := url.Parse(endpoint); err == nil && u.Host != "" { // https://api.github.com/repos/…
		endpoint = strings.TrimPrefix(u.Path, "/api/v3")
	}
	endpoint = strings.TrimPrefix(endpoint, "/")
	if endpoint == "graphql" {
		if input != "" { // the query and its variables in a file, as JSON
			b, err := os.ReadFile(input)
			var in struct {
				Query     string         `json:"query"`
				Variables map[string]any `json:"variables"`
			}
			if input == "-" || err != nil || json.Unmarshal(b, &in) != nil {
				return errors.New("the guard reads a GraphQL query only from the command itself or a file: give it with -f query=…")
			}
			vars, _ := json.Marshal(in.Variables)
			fields["query"], fields["variables"] = in.Query, string(vars)
		}
		return g.graphql(ctx, fields)
	}
	if method == "GET" || method == "HEAD" {
		return nil
	}
	path, _, _ := strings.Cut(endpoint, "?")
	if strings.Contains(path, "{owner}") || strings.Contains(path, "{repo}") {
		var here string
		if err := g.run(ctx, &here, "repo", "view", "--json", "nameWithOwner", "--jq", ".nameWithOwner"); err != nil {
			return fmt.Errorf("the guard could not tell which repository {owner}/{repo} is: %v", err)
		}
		o, n, _ := strings.Cut(strings.TrimSpace(here), "/")
		path = strings.NewReplacer("{owner}", o, "{repo}", n).Replace(path)
	}
	parts := strings.SplitN(path, "/", 4)
	if len(parts) < 4 || parts[0] != "repos" {
		return nil
	}
	repo, rest := parts[1]+"/"+parts[2], parts[3]
	if apiLabels.MatchString(rest) && method != "POST" {
		return errors.New("a label is shared by everyone who works in the repository: only a person changes one")
	}
	if g.anyone { // anyone's issues, pull requests and branches are the shift's to change
		return nil
	}
	switch {
	case apiItem.MatchString(rest):
		n, _ := strconv.Atoi(apiItem.FindStringSubmatch(rest)[1])
		return g.item(ctx, repo, n)
	case apiIssueComment.MatchString(rest), apiPRComment.MatchString(rest):
		var c struct {
			IssueURL string `json:"issue_url"`
			PRURL    string `json:"pull_request_url"`
		}
		id := cmpMatch(apiIssueComment.FindStringSubmatch(rest), apiPRComment.FindStringSubmatch(rest))
		kind := map[bool]string{true: "issues", false: "pulls"}[apiIssueComment.MatchString(rest)]
		if err := g.run(ctx, &c, "api", "repos/"+repo+"/"+kind+"/comments/"+id); err != nil {
			return fmt.Errorf("the guard could not tell whose comment %s is: %v", id, err)
		}
		u := or(c.IssueURL, c.PRURL)
		n, err := strconv.Atoi(u[strings.LastIndex(u, "/")+1:])
		if err != nil {
			return fmt.Errorf("the guard could not tell whose comment %s is", id)
		}
		return g.item(ctx, repo, n)
	case apiBranch.MatchString(rest):
		b, _ := url.PathUnescape(apiBranch.FindStringSubmatch(rest)[1])
		return g.branch(ctx, repo, b)
	case rest == "git/refs" && method == "POST":
		if b, ok := strings.CutPrefix(fields["ref"], "refs/heads/"); ok {
			return g.branch(ctx, repo, b)
		}
	}
	return nil
}

// cmpMatch is the captured id of the first of two submatch lists that matched.
func cmpMatch(a, b []string) string {
	if a != nil {
		return a[1]
	}
	if b != nil {
		return b[1]
	}
	return ""
}

// graphql checks a GraphQL mutation by the issues, pull requests, comments, reviews, threads and
// branches its node ids name, in its variables or its text. One that names none of these, the
// guard cannot tell, and refuses.
func (g guard) graphql(ctx context.Context, fields map[string]string) error {
	query := fields["query"]
	if !mutation.MatchString(query) || g.anyone {
		return nil
	}
	var ids []string
	for _, v := range fields {
		for _, id := range nodeID.FindAllString(v, -1) {
			if !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
	}
	if len(ids) == 0 {
		return errors.New("the guard could not tell which issue, pull request or branch this GraphQL mutation changes: use gh issue, gh pr or git instead")
	}
	for _, id := range ids {
		var out struct {
			Data struct {
				Node *nodeOwner `json:"node"`
			} `json:"data"`
		}
		if err := g.run(ctx, &out, "api", "graphql", "-f", "query="+nodeQuery, "-f", "id="+id); err != nil || out.Data.Node == nil {
			return fmt.Errorf("the guard could not tell what %s is: %v", id, err)
		}
		n := out.Data.Node
		switch {
		case n.Name != "" && n.Repository != nil:
			if err := g.branch(ctx, n.Repository.NameWithOwner, n.Name); err != nil {
				return err
			}
		case n.item() != nil:
			if it := n.item(); !assignedTo(g.only(), loginsOf(it.Assignees.Nodes)) {
				return notAssigned(it.URL, g.only(), loginsOf(it.Assignees.Nodes))
			}
		}
	}
	return nil
}

// nodeQuery asks what a node is, and for one on an issue or a pull request, whom that is assigned to.
const nodeQuery = `query($id: ID!) { node(id: $id) { __typename
  ... on Issue { url assignees(first: 50) { nodes { login } } }
  ... on PullRequest { url assignees(first: 50) { nodes { login } } }
  ... on IssueComment { issue { url assignees(first: 50) { nodes { login } } } pullRequest { url assignees(first: 50) { nodes { login } } } }
  ... on PullRequestReview { pullRequest { url assignees(first: 50) { nodes { login } } } }
  ... on PullRequestReviewComment { pullRequest { url assignees(first: 50) { nodes { login } } } }
  ... on PullRequestReviewThread { pullRequest { url assignees(first: 50) { nodes { login } } } }
  ... on Ref { name repository { nameWithOwner } }
} }`

type nodeItem struct {
	URL       string `json:"url"`
	Assignees struct {
		Nodes []ghLogin `json:"nodes"`
	} `json:"assignees"`
}

type nodeOwner struct {
	nodeItem
	Issue       *nodeItem `json:"issue"`
	PullRequest *nodeItem `json:"pullRequest"`
	Name        string    `json:"name"`
	Repository  *struct {
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"repository"`
}

// item is the issue or pull request the node is, or is on.
func (n *nodeOwner) item() *nodeItem {
	switch {
	case n.PullRequest != nil:
		return n.PullRequest
	case n.Issue != nil:
		return n.Issue
	case n.URL != "":
		return &n.nodeItem
	}
	return nil
}

// item checks that repo#n is assigned to the owner, when the shift may change only the owner's.
func (g guard) item(ctx context.Context, repo string, n int) error {
	var it struct {
		URL       string    `json:"html_url"`
		Assignees []ghLogin `json:"assignees"`
	}
	if err := g.run(ctx, &it, "api", "repos/"+repo+"/issues/"+strconv.Itoa(n)); err != nil {
		return fmt.Errorf("the guard could not tell whom %s#%d is assigned to: %v", repo, n, err)
	}
	if logins := loginsOf(it.Assignees); !assignedTo(g.only(), logins) {
		return notAssigned(or(it.URL, repo+"#"+strconv.Itoa(n)), g.only(), logins)
	}
	return nil
}

// branch checks that the team may push to branch in repo, or delete it.
func (g guard) branch(ctx context.Context, repo, branch string) error {
	ok, why, err := ownBranch(ctx, g.run, g.only(), repo, branch)
	switch {
	case err != nil:
		return fmt.Errorf("the guard could not tell whose branch %s is: %v", branch, err)
	case !ok:
		return errors.New(why)
	}
	return nil
}

// only is the one whose work alone the shift may change: the owner, or "" for anyone's.
func (g guard) only() string {
	if g.anyone {
		return ""
	}
	return g.owner
}

// gitGlobalValued are git's options before its command that take the next argument as a value.
var gitGlobalValued = []string{"-C", "-c", "--git-dir", "--work-tree", "--namespace", "--config-env", "--super-prefix"}

// push checks a git push: git itself works out, in a dry run, which branches it would update or
// delete, and each must be the team's (ownBranch) or the repository's default branch, which
// GitHub's branch protection guards as it does for the person. Tags pass.
func (g guard) push(ctx context.Context, args []string) error {
	if g.anyone { // anyone's branch is the shift's to push to
		return nil
	}
	at := -1
	for i := 0; i < len(args); i++ {
		if a := args[i]; slices.Contains(gitGlobalValued, a) {
			i++
		} else if !strings.HasPrefix(a, "-") {
			at = i
			break
		}
	}
	if at < 0 || args[at] != "push" {
		return nil
	}
	dry := append(slices.Clone(args[:at+1]), "--dry-run", "--porcelain", "--no-verify")
	dry = append(dry, args[at+1:]...)
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, g.git, dry...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	runErr := cmd.Run()
	to, branches := pushedBranches(stdout.String())
	if to == "" {
		if runErr != nil {
			return fmt.Errorf("the guard could not tell which branches this push changes, so it pushes nothing: %s", or(strings.TrimSpace(tail(stderr.String(), 400)), runErr.Error()))
		}
		return nil
	}
	repo, onGitHub := githubRemote(to)
	if !onGitHub || len(branches) == 0 {
		return nil // another host's, such as a deploy target's, is no one's work on GitHub
	}
	var info struct {
		DefaultBranch string `json:"default_branch"`
	}
	if err := g.run(ctx, &info, "api", "repos/"+repo); err != nil {
		return fmt.Errorf("the guard could not read %s: %v", repo, err)
	}
	for _, b := range branches {
		if b == info.DefaultBranch {
			continue
		}
		if err := g.branch(ctx, repo, b); err != nil {
			return err
		}
	}
	return nil
}

// gitRemote is a remote's owner/name, from its URL in any of git's forms.
var gitRemote = regexp.MustCompile(`[:/]([^/:]+)/([^/]+?)(?:\.git)?/?$`)

// githubRemote is the owner/name of a remote's URL on GitHub: github.com, a GitHub Enterprise
// host (*.ghe.com, or gh's GH_HOST), or an SSH alias for one (ssh -G says its host name). ok is
// false for a remote elsewhere, such as a deploy target, or on this machine. Tests replace it.
var githubRemote = func(u string) (repo string, ok bool) {
	host, alias := "", false
	if p, err := url.Parse(u); err == nil && p.Host != "" {
		host, alias = p.Hostname(), p.Scheme == "ssh"
	} else if before, _, found := strings.Cut(u, ":"); found && !strings.Contains(before, "/") {
		host, alias = before[strings.LastIndex(before, "@")+1:], true // [user@]host:owner/name
	}
	github := func(h string) bool {
		return strings.EqualFold(h, "github.com") || strings.HasSuffix(strings.ToLower(h), ".ghe.com") || (os.Getenv("GH_HOST") != "" && strings.EqualFold(h, os.Getenv("GH_HOST")))
	}
	if host != "" && !github(host) && alias {
		if out, err := exec.Command("ssh", "-G", host).Output(); err == nil {
			for _, line := range strings.Split(string(out), "\n") {
				if h, ok := strings.CutPrefix(line, "hostname "); ok {
					host = strings.TrimSpace(h)
				}
			}
		}
	}
	m := gitRemote.FindStringSubmatch(u)
	if host == "" || !github(host) || m == nil {
		return "", false
	}
	return m[1] + "/" + m[2], true
}

// pushedBranches reads git push --porcelain: the URL it pushes to, and the branches it would
// create, update or delete there.
func pushedBranches(out string) (to string, branches []string) {
	for _, line := range strings.Split(out, "\n") {
		if u, ok := strings.CutPrefix(line, "To "); ok {
			to = strings.TrimSpace(u)
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) < 3 || len(f[0]) != 1 || !strings.Contains(" +-*", f[0]) {
			continue // rejected, up to date, or not a ref's line
		}
		_, dst, _ := strings.Cut(f[1], ":")
		if b, ok := strings.CutPrefix(dst, "refs/heads/"); ok && !slices.Contains(branches, b) {
			branches = append(branches, b)
		}
	}
	return to, branches
}

// glossWrites are gloss's commands that write on a pull request.
var glossWrites = []string{"note", "post", "reply", "resolve"}

// gloss checks a gloss command that writes on a pull request: it must be assigned to the owner,
// when the shift may change only the owner's.
func (g guard) gloss(ctx context.Context, args []string) error {
	if len(args) == 0 || !slices.Contains(glossWrites, args[0]) || g.anyone {
		return nil
	}
	var pos []string
	repo := ""
	for i := 1; i < len(args); i++ { // as gloss reads them: --name value or --name=value, the rest positional
		a := args[i]
		if !strings.HasPrefix(a, "--") || a == "--" {
			pos = append(pos, a)
			continue
		}
		name, value, has := strings.Cut(a[2:], "=")
		if !has && !slices.Contains([]string{"json", "open", "help", "no-open"}, name) && i+1 < len(args) {
			i++
			value = args[i]
		}
		if name == "repo" {
			repo = value
		}
	}
	if len(pos) == 0 {
		return nil // gloss says what is missing
	}
	if repo == "" {
		repo = review.RepoFromGit("")
	}
	ref, err := review.ParseRef(pos[0], repo)
	if err != nil {
		return nil // gloss refuses it itself
	}
	return g.item(ctx, ref.Repo(), ref.Number)
}
