package digest_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// waitsOutItsBudget is a digester whose window answers only when the digest's budget ends it.
type waitsOutItsBudget struct {
	window bool
}

func (w waitsOutItsBudget) Window(ctx context.Context, _, _ string) (int, error) {
	if w.window {
		<-ctx.Done()
		return 0, ctx.Err()
	}
	return 22_538, nil
}

func (w waitsOutItsBudget) Digest(context.Context, string, string, string, string) (string, error) {
	return "x", nil
}

// serveInBubble answers one digest request on a clock that stands still until every goroutine waits,
// so the budget of 570 s ends in no real time.
func serveInBubble(t *testing.T, e *stepEnv, d factoryd.Digester, body string) (code int, text string) {
	t.Helper()
	// a connection the bubble opens keeps a goroutine that never ends, so the request may reach Postgres,
	// whose pool was opened before, and no other system
	if _, _, err := e.pg.Task(t.Context(), cardID); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		rr := httptest.NewRecorder()
		e.runner.DigestHandler(d)(rr, httptest.NewRequest(http.MethodPost, "/internal/digest", strings.NewReader(body)))
		code, text = rr.Code, strings.TrimSpace(rr.Body.String())
	})
	return code, text
}

// A digest whose window the gateway does not answer before the budget ends has read no byte and
// says so. The clock of the bubble moves to the budget's end when every goroutine waits.
func TestADigestThatWaitsForTheWindowAnswersItsBudgetsEnd(t *testing.T) {
	e := newU4Env(t)
	code, body := serveInBubble(t, e, waitsOutItsBudget{window: true}, e.in(cardID, "docs/plan.md", ""))
	if want := "digest: docs/plan.md ran past its 570 s before it was read: ask about a part of it, found with grep"; code != http.StatusRequestTimeout || body != want {
		t.Errorf("a window that never answers: %d %q, want %d %q", code, body, http.StatusRequestTimeout, want)
	}
}
