package review

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

// fakeGraphQL is a GitHub that answers a query with load and a mutation with nothing, and
// records each mutation as its name and the thread or comment it names.
func fakeGraphQL(t *testing.T, load string) (*Client, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var got []string
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		if !strings.HasPrefix(req.Query, "mutation") {
			w.Write([]byte(or(load, `{"data":{}}`)))
			return
		}
		rest := req.Query[strings.Index(req.Query, "){")+2:]
		m := rest[:strings.Index(rest, "(")]
		for _, k := range []string{"t", "s"} {
			if v, ok := req.Variables[k]; ok {
				m += " " + v.(string)
			}
		}
		mu.Lock()
		got = append(got, m)
		mu.Unlock()
		w.Write([]byte(`{"data":{}}`))
	}))
	t.Cleanup(gh.Close)
	c := NewClient("x")
	c.API = gh.URL
	return c, func() []string { mu.Lock(); defer mu.Unlock(); return slices.Clone(got) }
}

func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func agentNote(id string) *Note {
	return &Note{ID: id, Author: "developer", Named: true, kind: inComment}
}
func personNote(id string) *Note {
	return &Note{ID: id, Author: "amin", Account: "amin", kind: inComment}
}

// An agent's note on a line a later commit changed resolves by itself, unless a person wrote in
// its thread, an agent's answer to them included, or is writing in it; a person's notes never do.
func TestTheAgentsNotesOnChangedLinesResolve(t *testing.T) {
	rv := &Review{PR: "o/r#1", Threads: []*Thread{
		{ID: "a", ghThread: "TA", Outdated: true, Notes: []*Note{agentNote("a")}},
		{ID: "b", ghThread: "TB", Outdated: true, Notes: []*Note{personNote("b")}},
		{ID: "c", ghThread: "TC", Outdated: true, Notes: []*Note{agentNote("c"), personNote("c2")}},
		{ID: "d", ghThread: "TD", Notes: []*Note{agentNote("d")}},
		{ID: "e", ghThread: "TE", Outdated: true, Resolved: true, Notes: []*Note{agentNote("e")}},
		{ID: "f", ghThread: "TF", Outdated: true, Notes: []*Note{agentNote("f"), {ID: "f2", Draft: true, kind: inComment}}},
		{ID: "g", ghThread: "TG", Outdated: true, Notes: []*Note{agentNote("g"), personNote("g2"), agentNote("g3")}},
	}}
	c, got := fakeGraphQL(t, "")
	done, err := c.ResolveSuperseded(context.Background(), rv)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, th := range done {
		ids = append(ids, th.ID)
	}
	if !slices.Equal(ids, []string{"a"}) || !slices.Equal(got(), []string{"resolveReviewThread TA"}) {
		t.Fatalf("resolved %v by %v, want a", ids, got())
	}
	if !rv.Threads[0].Resolved || rv.Threads[2].Resolved {
		t.Fatal("the review in hand says what was resolved")
	}
}

func triageNote(id string) *Note {
	return &Note{ID: id, Author: "triage", Named: true, kind: inComment}
}

// An agent resolves the threads it began that no person wrote in, a PR comment by hiding it as
// resolved; not another's it has not answered, nor one a person wrote in after it.
func TestAnAgentResolvesItsOwnNotes(t *testing.T) {
	rv := &Review{PR: "o/r#1", Threads: []*Thread{
		{ID: "p", Notes: []*Note{{ID: "p", Author: "developer", Named: true, kind: inIssue}}},
		{ID: "l", ghThread: "TL", Notes: []*Note{agentNote("l")}},
		{ID: "n", ghThread: "TN", Notes: []*Note{agentNote("n"), triageNote("n2")}},
		{ID: "o", ghThread: "TO", Notes: []*Note{triageNote("o")}},
		{ID: "h", ghThread: "TH", Notes: []*Note{personNote("h")}},
		{ID: "w", ghThread: "TW", Notes: []*Note{agentNote("w"), personNote("w2")}},
	}}
	c, got := fakeGraphQL(t, "")
	ctx := context.Background()
	for _, id := range []string{"p", "l", "n"} {
		if err := c.Resolve(ctx, rv, "developer", id); err != nil {
			t.Fatalf("its own %s: %v", id, err)
		}
	}
	for id, want := range map[string]string{"o": "not answered", "h": "not answered", "w2": "after you", "x": "no note"} {
		if err := c.Resolve(ctx, rv, "developer", id); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: %v, want %q", id, err, want)
		}
	}
	if !slices.Equal(got(), []string{"minimizeComment p", "resolveReviewThread TL", "resolveReviewThread TN"}) {
		t.Fatalf("mutations: %v", got())
	}
}

// An agent resolves a thread anyone began, a person or another agent, once its answer there is
// the last note: nothing is left for it to do. One it has not answered, or that someone wrote in
// after its answer, a draft included, stays open, and the refusal says to answer with gloss reply.
func TestAnAgentResolvesAThreadItAnswered(t *testing.T) {
	rv := &Review{PR: "o/r#1", Threads: []*Thread{
		{ID: "a", ghThread: "TA", Notes: []*Note{personNote("a"), agentNote("a2")}},
		{ID: "q", Notes: []*Note{{ID: "q", Author: "amin", Account: "amin", kind: inIssue}, {ID: "q2", Author: "developer", Named: true, kind: inIssue}}},
		{ID: "t", ghThread: "TT", Notes: []*Note{triageNote("t"), agentNote("t2")}},
		{ID: "v", ghThread: "TV", Notes: []*Note{agentNote("v"), personNote("v2"), agentNote("v3")}},
		{ID: "g", ghThread: "TG", Notes: []*Note{personNote("g"), triageNote("g2")}},
		{ID: "r", ghThread: "TR", Notes: []*Note{personNote("r"), agentNote("r2"), personNote("r3")}},
		{ID: "u", ghThread: "TU", Notes: []*Note{triageNote("u"), agentNote("u2"), triageNote("u3")}},
		{ID: "d", ghThread: "TD", Notes: []*Note{personNote("d"), agentNote("d2"), {ID: "d3", Account: "amin", Draft: true, kind: inComment}}},
	}}
	c, got := fakeGraphQL(t, "")
	ctx := context.Background()
	for _, id := range []string{"a", "q2", "t", "v"} {
		if err := c.Resolve(ctx, rv, "developer", id); err != nil {
			t.Fatalf("answered %s: %v", id, err)
		}
	}
	for id, want := range map[string]string{"g": "not answered", "r": "after you", "u": "after you", "d2": "after you"} {
		err := c.Resolve(ctx, rv, "developer", id)
		if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "gloss reply") {
			t.Fatalf("%s: %v, want %q and what to do", id, err, want)
		}
	}
	if !slices.Equal(got(), []string{"resolveReviewThread TA", "minimizeComment q", "resolveReviewThread TT", "resolveReviewThread TV"}) {
		t.Fatalf("mutations: %v", got())
	}
	if rv.Threads[4].Resolved || rv.Threads[5].Resolved || rv.Threads[7].Resolved {
		t.Fatal("a thread left for someone else stays open")
	}
}

// The reviewer's reply in a resolved thread opens it again before it is sent, so the agents see
// it waiting on them.
func TestAReplyOpensAResolvedThreadAgain(t *testing.T) {
	rv := &Review{PR: "o/r#1", pending: "R1", Threads: []*Thread{
		{ID: "a", ghThread: "TA", Resolved: true, Notes: []*Note{agentNote("a"), {ID: "a2", Draft: true, kind: inComment}}},
		{ID: "p", Resolved: true, Notes: []*Note{{ID: "p", Author: "developer", Named: true, kind: inIssue}, {ID: "R1/0", Draft: true, kind: inSection}}},
		{ID: "b", ghThread: "TB", Resolved: true, Notes: []*Note{agentNote("b")}},
	}}
	c, got := fakeGraphQL(t, "")
	if n, err := c.Send(context.Background(), rv); err != nil || n != 2 {
		t.Fatalf("send: %d %v", n, err)
	}
	if !slices.Equal(got(), []string{"unresolveReviewThread TA", "unminimizeComment p", "submitPullRequestReview"}) {
		t.Fatalf("mutations: %v", got())
	}
}

// A note hidden on GitHub loads resolved, and folds for the reviewer without counting as new.
func TestAHiddenNoteLoadsResolvedAndFolds(t *testing.T) {
	note := func(id string, hidden bool) string {
		b, _ := json.Marshal(map[string]any{"id": id, "body": "<!-- gloss {\"author\":\"developer\"} -->\n**developer**\n\n" + id,
			"url": "u", "createdAt": "2026-12-15T10:00:00Z", "isMinimized": hidden, "author": map[string]string{"login": "amin"}})
		return string(b)
	}
	load := `{"data":{"viewer":{"login":"amin"},"repository":{"pullRequest":{"id":"PR1","title":"t","body":"","url":"u","state":"OPEN",
		"author":{"login":"amin"},"baseRefOid":"b","headRefOid":"h","commits":{"nodes":[]},"reviewThreads":{"nodes":[]},"reviews":{"nodes":[]},
		"comments":{"nodes":[` + note("old", true) + `,` + note("now", false) + `]}}}}}`
	c, _ := fakeGraphQL(t, load)
	ref, _ := ParseRef("o/r#1", "")
	rv, err := c.Load(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	old, now := rv.Threads[0], rv.Threads[1]
	if old.ID != "old" || !old.Resolved || now.Resolved {
		t.Fatalf("resolved: %s %v, %s %v", old.ID, old.Resolved, now.ID, now.Resolved)
	}
	var r Read
	if !r.Folded(rv, old) || r.Folded(rv, now) || r.New(rv, rv.Threads) != 1 {
		t.Fatal("a resolved note folds and is not new; the other is")
	}
}
