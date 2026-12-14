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
// and its notes leave it out, rota merge and rota delete-branch refuse it, and the guard on the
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

// owner is the GitHub login the team works for: the owner setting, else gh's logged-in account,
// as gh said it in the last minute.
func (c *Config) owner() (string, error) {
	if c.Owner != "" {
		return c.Owner, nil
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

// claimedFile records that the team took over, once, the open issues and pull requests it had
// made before teams worked for an owner.
const claimedFile = ".claimed"

// claimOnce assigns to the owner, once, the open issues labelled rota and the open pull requests,
// in the team's repositories, that are assigned to no one and were opened by the owner or by an
// account the team's agents act as: before teams worked for an owner, all of them were the team's.
// What anyone else opened stays as it is. It says what it assigned.
func (t *Team) claimOnce(ctx context.Context) ([]string, error) {
	if fileExists(t.Path(claimedFile)) {
		return nil, nil
	}
	owner, err := t.owner()
	if err != nil || owner == "" {
		return nil, err
	}
	ours := []string{owner}
	for _, u := range append([]string{t.Def.GhUser}, t.agentGhUsers()...) {
		if u != "" {
			ours = append(ours, u)
		}
	}
	var claimed, failed []string
	for _, repo := range t.teamRepos() {
		for _, kind := range []string{"issue", "pr"} {
			args := []string{kind, "list", "-R", repo, "--state", "open", "--limit", strconv.Itoa(openLimit), "--json", "number,author,assignees"}
			if kind == "issue" {
				args = append(args, "--label", "rota")
			}
			var items []struct {
				Number    int       `json:"number"`
				Author    ghLogin   `json:"author"`
				Assignees []ghLogin `json:"assignees"`
			}
			if err := t.gh(ctx, &items, args...); err != nil {
				failed = append(failed, repo+": "+err.Error())
				continue
			}
			for _, it := range items {
				if len(it.Assignees) > 0 || !slices.ContainsFunc(ours, func(u string) bool { return strings.EqualFold(u, it.Author.Login) }) {
					continue
				}
				ref := repo + "#" + strconv.Itoa(it.Number)
				if err := t.gh(ctx, nil, kind, "edit", strconv.Itoa(it.Number), "-R", repo, "--add-assignee", owner); err != nil {
					failed = append(failed, ref+": "+err.Error())
					continue
				}
				claimed = append(claimed, ref)
			}
		}
	}
	if len(failed) > 0 {
		return claimed, fmt.Errorf("assigning the team's open issues and pull requests to %s: %s", owner, strings.Join(failed, "; "))
	}
	return claimed, os.WriteFile(t.Path(claimedFile), []byte(owner+"\n"), 0o644)
}

// agentGhUsers are the gh logins the team's agents act as, besides the default.
func (t *Team) agentGhUsers() []string {
	var out []string
	for _, a := range t.Agents {
		if a.GhUser != "" && !slices.Contains(out, a.GhUser) {
			out = append(out, a.GhUser)
		}
	}
	return out
}

// heldNotes splits an agent's notes: those it reads now, and those about an open issue or pull
// request that is no longer assigned to the owner, which wait in its inbox until it is again. The
// human's own words are never held.
func (t *Team) heldNotes(notes []Note) (now, held []Note) {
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
