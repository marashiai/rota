package core

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// rota delete-branch lets an agent remove its own remote branch whenever it decides to: rota
// protects only others. It deletes a branch named <owner>/<agent>/... (or <agent>/..., as the team
// named them before it had an owner) that is the team's (ownBranch: its latest pull request is
// assigned to the owner), that no open pull request comes from (the human's review of it) or is
// based on (a teammate's work), and keeps the commit it pointed at for the shift's journal entry,
// so it can be put back.

// DeleteBranch deletes branch in the team's repository repoName for agent, or says why not.
func (t *Team) DeleteBranch(ctx context.Context, agent, repoName, branch string) (string, error) {
	repo, ok := resolveRepo(t.teamRepos(), repoName)
	if !ok {
		return "", fmt.Errorf("no repository of the team is %q", repoName)
	}
	owner, err := t.owner()
	if err != nil {
		return "", err
	}
	if t.branchAgent(branch) != agent {
		return "", fmt.Errorf("%s is not yours: you delete only branches named %s/%s/<topic>", branch, or(owner, "<owner>"), agent)
	}
	if t.anyWork(agent) { // its branch is its own, whoever the pull request from it is assigned to
		owner = ""
	}
	if ok, why, err := ownBranch(ctx, t.gh, owner, repo, branch); err != nil {
		return "", err
	} else if !ok {
		return "", errors.New(why)
	}
	var from []ghItem
	if err := t.gh(ctx, &from, "pr", "list", "-R", repo, "--head", branch, "--state", "open", "--limit", "1000", "--json", "number,isCrossRepository"); err != nil {
		return "", err
	}
	for _, pr := range from {
		if !pr.IsCross { // a fork's branch of the same name is another branch
			return "", fmt.Errorf("%s#%d, from %s, is still open", repo, pr.Number, branch)
		}
	}
	var above []ghItem
	if err := t.gh(ctx, &above, "pr", "list", "-R", repo, "--base", branch, "--state", "open", "--limit", "1000", "--json", "number"); err != nil {
		return "", err
	}
	if len(above) > 0 {
		return "", fmt.Errorf("%s#%d is based on %s: deleting the branch would close it", repo, above[0].Number, branch)
	}
	ref := "repos/" + repo + "/git/refs/heads/" + escapePath(branch)
	var tip struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := t.gh(ctx, &tip, "api", ref); err != nil {
		return "", fmt.Errorf("reading the tip of %s in %s (deleted already?): %w", branch, repo, err)
	}
	if err := t.gh(ctx, nil, "api", "-X", "DELETE", ref); err != nil {
		return "", err
	}
	put := restoreBranch(repo, branch, tip.Object.SHA)
	if err := appendFile(t.deletedPath(agent), put+"\n"); err != nil {
		return "", fmt.Errorf("deleted %s in %s at %s, but could not keep that for your journal entry (%v): put it back with %s", branch, repo, tip.Object.SHA, err, put)
	}
	return fmt.Sprintf("deleted %s in %s at %s; your journal entry keeps how to put it back: %s", branch, repo, tip.Object.SHA, put), nil
}

// restoreBranch is the command that puts a deleted branch back where it pointed.
func restoreBranch(repo, branch, sha string) string {
	return fmt.Sprintf("gh api repos/%s/git/refs -f ref=refs/heads/%s -f sha=%s", repo, branch, sha)
}

// deletedBranches takes the branches the agent deleted in its shift, as the commands that put
// them back, for its journal entry.
func (t *Team) deletedBranches(agent string) []string {
	path := t.deletedPath(agent)
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	os.Remove(path)
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func (t *Team) deletedPath(agent string) string { return filepath.Join(t.Path(deletedDir), agent) }

// escapePath escapes each segment of a branch name for a URL path, keeping its slashes.
func escapePath(p string) string {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		parts[i] = url.PathEscape(s)
	}
	return strings.Join(parts, "/")
}
