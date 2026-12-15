package core

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// Marking a pull request ready resolves the agents' notes on lines a later commit changed, so
// the human does not read them as true of the code now; making it a draft again does not.
func TestMarkingReadyResolvesTheAgentsNotesOnChangedLines(t *testing.T) {
	dir, gh := fakeGitHub(t)
	answer(t, dir, "pr_view_6", `{"url":"https://github.com/o/app/pull/6","assignees":[{"login":"amin"}]}`)
	answer(t, dir, "auth_token", "tok")
	var mu sync.Mutex
	var resolved []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if strings.Contains(string(b), "resolveReviewThread") {
			mu.Lock()
			resolved = append(resolved, string(b))
			mu.Unlock()
			w.Write([]byte(`{"data":{}}`))
			return
		}
		w.Write([]byte(`{"data":{"viewer":{"login":"amin"},"repository":{"pullRequest":{"id":"PR6","title":"t","body":"","url":"https://github.com/o/app/pull/6",
			"state":"OPEN","author":{"login":"amin"},"baseRefOid":"b","headRefOid":"h","commits":{"nodes":[]},"reviews":{"nodes":[]},"comments":{"nodes":[]},
			"reviewThreads":{"nodes":[{"id":"PRRT_old","isResolved":false,"isOutdated":true,"path":"a.go","line":null,"originalLine":3,"diffSide":"RIGHT","subjectType":"LINE",
			"comments":{"nodes":[{"id":"C1","databaseId":1,"body":"<!-- gloss {\"author\":\"developer\"} -->\nold","url":"u","createdAt":"2026-12-15T10:00:00Z",
			"state":"SUBMITTED","author":{"login":"amin"},"pullRequestReview":{"id":"R1"}}]}}]}}}}}`))
	}))
	defer api.Close()
	g := guard{owner: "amin", run: ghAt(gh), glossAPI: api.URL}
	ctx := context.Background()
	if args, err := g.gh(ctx, []string{"pr", "ready", "6"}); err != nil || len(args) != 3 {
		t.Fatalf("ready goes: %v %v", args, err)
	}
	if len(resolved) != 1 || !strings.Contains(resolved[0], "PRRT_old") {
		t.Fatalf("resolved: %v", resolved)
	}
	if _, err := g.gh(ctx, []string{"pr", "ready", "6", "--undo"}); err != nil {
		t.Fatal(err)
	}
	if len(resolved) != 1 {
		t.Fatalf("a draft again resolves nothing: %v", resolved)
	}
}
