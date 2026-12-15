package digest_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
)

// windowNeverAnswers is a digester whose window answers only when the digest's budget ends it.
type windowNeverAnswers struct{}

func (windowNeverAnswers) Window(ctx context.Context, _, _ string) (int, error) {
	<-ctx.Done()
	return 0, ctx.Err()
}

func (windowNeverAnswers) Digest(context.Context, string, string, string, string) (string, error) {
	return "x", nil
}

// A digest whose window the gateway does not answer before the budget ends has read no byte and
// says so. The clock of the bubble moves to the budget's end of 570 s when every goroutine waits.
func TestADigestThatWaitsForTheWindowAnswersItsBudgetsEnd(t *testing.T) {
	g := newDigest(t, 100, nil)
	// a connection the bubble opens keeps a goroutine that never ends, so the request may reach Postgres,
	// whose pool was opened before, and no other system
	if _, _, err := g.pg.Task(t.Context(), cardID); err != nil {
		t.Fatal(err)
	}
	var code int
	var body string
	synctest.Test(t, func(t *testing.T) {
		rr := httptest.NewRecorder()
		g.r.DigestHandler(windowNeverAnswers{})(rr, httptest.NewRequest(http.MethodPost, "/internal/digest",
			strings.NewReader(`{"task_id":"`+cardID+`","path":"docs/plan.md"}`)))
		code, body = rr.Code, strings.TrimSpace(rr.Body.String())
	})
	if want := "digest: docs/plan.md ran past its 570 s before it was read: ask about a part of it, found with grep"; code != http.StatusRequestTimeout || body != want {
		t.Errorf("a window that never answers: %d %q, want %d %q", code, body, http.StatusRequestTimeout, want)
	}
}
