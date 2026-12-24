package core

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Every team belongs to one person, its owner: a GitHub login, owner in rota.conf, or else the
// account gh is logged in with on this machine. Several people may each run a team of their own on
// the same repositories, and an issue or a pull request is a team's when it is assigned to its
// owner, and only then. The agents assign what they open to the owner; the person hands one to
// their team by assigning it to themselves, and to a colleague's by assigning it to them. What is
// assigned to no one, or only to others, a team reads and never changes: its lists, its triggers
// and its notes leave it out, but for the Reviews tab, which marks it so, rota merge and rota delete-branch refuse it, and the guard on the
// agents' gh, git and gloss refuses their changes to it (guard.go). One that is taken from a team
// while it works on it waits, as it is, until it is assigned to the owner again.

// activeLogin is the account gh is logged in with on this machine, whatever GH_TOKEN says: the
// person who uses gh here. Tests replace it with no one, and every item is then the team's.
var activeLogin = func() (string, error) {
	out, err := exec.Command("gh", "config", "get", "-h", "github.com", "user").Output()
	if login := strings.TrimSpace(string(out)); err == nil && login != "" {
		return login, nil
	}
	return "", fmt.Errorf("rota cannot tell whose team this is: set owner in rota.conf to your GitHub login, or log in with gh auth login")
}

// owner is the GitHub login the team works for: the owner setting, else gh_login, else gh's
// logged-in account, as gh said it in the last minute.
func (c *Config) owner() (string, error) {
	if c.Owner != "" {
		return c.Owner, nil
	}
	if c.GhLogin != "" {
		return c.GhLogin, nil
	}
	loginSaid.Lock()
	defer loginSaid.Unlock()
	if loginSaid.login != "" && time.Since(loginSaid.at) < time.Minute {
		return loginSaid.login, nil
	}
	login, err := activeLogin()
	if err == nil && login != "" {
		loginSaid.login, loginSaid.at = login, time.Now()
	}
	return login, err
}

// loginSaid is what activeLogin said last, and when.
var loginSaid struct {
	sync.Mutex
	login string
	at    time.Time
}

// asLogin is env for a gh that acts as gh_login: with GH_TOKEN set to the token gh keeps for
// that login on this machine. env as it is when gh_login is empty, so that gh acts as the account
// it is logged in with, or when env has a GH_TOKEN of its own, as a shift's has for its gh_user.
func (c *Config) asLogin(env []string) ([]string, error) {
	if c.GhLogin == "" || hasEnv(env, "GH_TOKEN") {
		return env, nil
	}
	token, err := c.loginToken()
	if err != nil {
		return nil, err
	}
	return append(slices.Clip(env), "GH_TOKEN="+token), nil
}

// loginToken is the token gh keeps for gh_login on this machine, as gh said it in the last
// minute: a login renewed with gh auth login is used within a minute.
func (c *Config) loginToken() (string, error) {
	tokenSaid.Lock()
	defer tokenSaid.Unlock()
	if tokenSaid.login == c.GhLogin && time.Since(tokenSaid.at) < time.Minute {
		return tokenSaid.token, nil
	}
	out, err := probe(c, "", os.Environ(), "gh", "auth", "token", "--user", c.GhLogin)
	token := strings.TrimSpace(string(out))
	if err != nil || token == "" {
		return "", fmt.Errorf("gh is not logged in as %s, the gh_login in %s, on this machine: log in with gh auth login, or change gh_login", c.GhLogin, or(c.File, "rota.conf"))
	}
	tokenSaid.login, tokenSaid.token, tokenSaid.at = c.GhLogin, token, time.Now()
	return token, nil
}

// tokenSaid is the token gh gave for a login last, and when.
var tokenSaid struct {
	sync.Mutex
	login, token string
	at           time.Time
}

// ghLogin is an account as gh's JSON gives it, such as an assignee.
type ghLogin struct {
	Login string `json:"login"`
}

func loginsOf(ls []ghLogin) []string {
	var out []string
	for _, l := range ls {
		out = append(out, l.Login)
	}
	return out
}

// assignedTo says whether owner is among the logins an issue or a pull request is assigned to.
// With no owner, which only tests have, everything is the team's.
func assignedTo(owner string, logins []string) bool {
	return owner == "" || slices.ContainsFunc(logins, func(l string) bool { return strings.EqualFold(l, owner) })
}

// notAssigned says, for an agent, that what it would change is not its owner's.
func notAssigned(what, owner string, logins []string) error {
	who := "no one"
	if len(logins) > 0 {
		who = strings.Join(logins, ", ")
	}
	return fmt.Errorf("%s is assigned to %s, not to %s: this team works only on what is assigned to %s. Leave it as it is, and stop working on it until it is assigned to %s again", what, who, owner, owner, owner)
}

// ghRunner runs a gh command and reads its JSON into out (nil: none), as Team.gh does.
type ghRunner func(ctx context.Context, out any, args ...string) error

// ownBranch says whether branch, in repo, is the team's to push to or delete, and when not, why:
// its latest pull request from repo itself is assigned to owner; or, with none, it is named
// <owner>/…, as the team names the branches it starts.
func ownBranch(ctx context.Context, gh ghRunner, owner, repo, branch string) (bool, string, error) {
	if owner == "" {
		return true, "", nil
	}
	var prs []struct {
		Number    int       `json:"number"`
		Assignees []ghLogin `json:"assignees"`
		IsCross   bool      `json:"isCrossRepository"`
	}
	if err := gh(ctx, &prs, "pr", "list", "-R", repo, "--head", branch, "--state", "all", "--limit", "20", "--json", "number,assignees,isCrossRepository"); err != nil {
		return false, "", err
	}
	for _, pr := range prs { // the newest first; a fork's branch of the same name is another branch
		if pr.IsCross {
			continue
		}
		if logins := loginsOf(pr.Assignees); !assignedTo(owner, logins) {
			return false, notAssigned(fmt.Sprintf("%s, the branch of %s#%d,", branch, repo, pr.Number), owner, logins).Error(), nil
		}
		return true, "", nil
	}
	if prefix, _, ok := strings.Cut(branch, "/"); ok && strings.EqualFold(prefix, owner) {
		return true, "", nil
	}
	return false, fmt.Sprintf("%s is not this team's: no pull request assigned to %s comes from it, and the team names the branches it starts %s/<agent>/<topic>", branch, owner, owner), nil
}

// heldNotes splits a's notes: those it reads now, and those about an open issue or pull request
// that is no longer assigned to the owner, which wait in its inbox until it is again. The human's
// own words are never held, nor anything from an agent that works on anyone's (assigned_only off).
func (t *Team) heldNotes(a *Agent, notes []Note) (now, held []Note) {
	if !a.AssignedOnly {
		return notes, nil
	}
	open := t.openWork()
	for _, n := range notes {
		if m := fullRefOnly.FindStringSubmatch(n.About); m != nil && n.From != "human" {
			num, _ := strconv.Atoi(m[2])
			if it, ok := open.Repos[m[1]][num]; ok && it.Others {
				held = append(held, n)
				continue
			}
		}
		now = append(now, n)
	}
	return now, held
}

// waitingText tells the agent of the notes that wait, and why.
func waitingText(held []Note, owner string) string {
	var refs []string
	for _, n := range held {
		if !slices.Contains(refs, n.About) {
			refs = append(refs, n.About)
		}
	}
	return fmt.Sprintf("Waiting in your inbox, unread: %d note(s) about %s, which are no longer assigned to %s. Do not work on them; the notes reach you once they are assigned to %s again.", len(held), strings.Join(refs, ", "), owner, owner)
}

// anyWork says whether agent works on any issue, pull request and branch in its repositories,
// whoever it is assigned to (assigned_only off). One the team does not have does not.
func (t *Team) anyWork(agent string) bool {
	a := t.Agent(agent)
	return a != nil && !a.AssignedOnly
}

// ownWorkText is what a's brief says of whose work it may change, {ownwork}.
func ownWorkText(a *Agent) string {
	if !a.AssignedOnly {
		return `- This team is {owner}'s. Other people may run teams of their own in the same repositories, and an issue or a pull request is this team's while it is assigned to {owner}. You are not held to those: you may work on any issue, pull request and branch in your repositories, whoever it is assigned to, and your triggers reach you for all of them. Everything you open, rota assigns to {owner}.
- Name each branch you start {owner}/{agent}/<topic>.`
	}
	return `- This team is {owner}'s. Other people may run teams of their own in the same repositories, so an issue or a pull request is this team's only while it is assigned to {owner}. Work only on those: list them with --assignee {owner} ("gh issue list --assignee {owner}", "gh pr list --assignee {owner}"). One assigned to no one, or only to someone else, you may read, and never change: no comment, label, edit, review, push, close or merge. When one you are working on is no longer assigned to {owner}, stop working on it and leave it as it is, until it is assigned to {owner} again. Everything you open, rota assigns to {owner}. rota refuses a change to what is not {owner}'s, and says why: take that as your answer, and do not look for a way around it.
- Name each branch you start {owner}/{agent}/<topic>: rota lets you push only to a branch named so, or to that of a pull request assigned to {owner}.`
}

// branchAgent is the agent of the team that a branch is named for, <owner>/<agent>/… or, as the
// team named its branches before it had an owner, <agent>/…; "" when it names none.
func (t *Team) branchAgent(branch string) string {
	parts := strings.SplitN(branch, "/", 3)
	if len(parts) == 3 {
		if owner, _ := t.owner(); owner != "" && strings.EqualFold(parts[0], owner) && t.Agent(parts[1]) != nil {
			return parts[1]
		}
	}
	if len(parts) >= 2 && t.Agent(parts[0]) != nil {
		return parts[0]
	}
	return ""
}
