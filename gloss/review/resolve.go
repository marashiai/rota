package review

import (
	"context"
	"fmt"
	"slices"
)

// A note that no longer holds is resolved: a thread GitHub keeps, by resolving it; a note GitHub
// does not thread (a PR comment), by hiding it as resolved, which GitHub shows folded. gloss's
// views fold a resolved thread, so the reviewer reads as true of the code now only what still
// holds. An agent resolves its own notes once the code changed under them; a person's reply in a
// resolved thread opens it again, so the agents see it.

// Resolve resolves the thread of note noteID for author, who began it: what it says no longer
// holds. A thread a person wrote in, a draft included, stays open: it is theirs to read.
func (c *Client) Resolve(ctx context.Context, rv *Review, author, noteID string) error {
	t, n := rv.Thread(noteID)
	if t == nil || n.Draft || t.Notes[0].Draft {
		return fmt.Errorf("%s has no note %s", rv.PR, noteID)
	}
	if first := t.Notes[0]; !first.Named || first.Author != author {
		return fmt.Errorf("%s began the thread of note %s: only who began a thread resolves it", first.Author, noteID)
	}
	if personal(t) {
		return fmt.Errorf("a person wrote in the thread of note %s: it stays open for them (answer it with gloss reply if it waits on you)", noteID)
	}
	if t.Resolved {
		return nil
	}
	return c.setResolved(ctx, t, true)
}

// Superseded are the threads an agent began on a line a later commit changed, that are not
// resolved and that no person wrote in: they speak of code that is gone.
func (rv *Review) Superseded() []*Thread {
	var out []*Thread
	for _, t := range rv.Threads {
		if t.Outdated && !t.Resolved && t.Notes[0].Named && !personal(t) {
			out = append(out, t)
		}
	}
	return out
}

// ResolveSuperseded resolves the superseded threads and returns those it resolved.
func (c *Client) ResolveSuperseded(ctx context.Context, rv *Review) ([]*Thread, error) {
	var done []*Thread
	for _, t := range rv.Superseded() {
		if err := c.setResolved(ctx, t, true); err != nil {
			return done, err
		}
		done = append(done, t)
	}
	return done, nil
}

// personal says whether a person wrote in t, a draft included: an agent's answer to them there is
// for them to read, so no agent resolves it. PR comments without a name may be bots' (AsksAgents).
func personal(t *Thread) bool {
	return slices.ContainsFunc(t.Notes, func(n *Note) bool { return !n.Named && n.kind != inIssue })
}

// reopen opens again, before the viewer's drafts are sent, the resolved threads they answer.
func (c *Client) reopen(ctx context.Context, rv *Review) error {
	for _, t := range rv.Threads {
		if t.Resolved && !t.Notes[0].Draft && slices.ContainsFunc(t.Notes, func(n *Note) bool { return n.Draft }) {
			if err := c.setResolved(ctx, t, false); err != nil {
				return err
			}
		}
	}
	return nil
}

// setResolved resolves t on GitHub, or opens it again.
func (c *Client) setResolved(ctx context.Context, t *Thread, resolved bool) error {
	var q string
	var vars map[string]any
	switch {
	case t.ghThread != "" && resolved:
		q, vars = `mutation($t:ID!){resolveReviewThread(input:{threadId:$t}){clientMutationId}}`, map[string]any{"t": t.ghThread}
	case t.ghThread != "":
		q, vars = `mutation($t:ID!){unresolveReviewThread(input:{threadId:$t}){clientMutationId}}`, map[string]any{"t": t.ghThread}
	case t.Notes[0].kind == inIssue && resolved:
		q, vars = `mutation($s:ID!){minimizeComment(input:{subjectId:$s,classifier:RESOLVED}){clientMutationId}}`, map[string]any{"s": t.Notes[0].ID}
	case t.Notes[0].kind == inIssue:
		q, vars = `mutation($s:ID!){unminimizeComment(input:{subjectId:$s}){clientMutationId}}`, map[string]any{"s": t.Notes[0].ID}
	default:
		return fmt.Errorf("note %s is part of a review's text, which GitHub cannot resolve", t.ID)
	}
	if err := c.graphql(ctx, q, vars, nil); err != nil {
		return fmt.Errorf("resolve %s: %w", t.ID, err)
	}
	t.Resolved = resolved
	return nil
}
