package session_test

import (
	"net/http"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
)

// A card's re-cut revokes the live push token of its running session. The
// push on that token is refused, the worker asks again, and the one fresh
// mint carries the push.
func TestASessionWhoseTokenIsRevokedMidPushKeepsAWorkingPush(t *testing.T) {
	w := newWorld(t)
	w.task(kernel.Task{ID: "t1", Status: "running", Objective: "fix it", Repository: repo, SHA: "abc123", BudgetEUR: 2, Track: "direct"})
	var cut atomic.Bool
	w.worker.OnPush(func() {
		if !cut.CompareAndSwap(false, true) {
			return
		}
		for _, tok := range w.fj.Tokens(w.fj.BotUser) {
			req, _ := http.NewRequest(http.MethodDelete, w.fj.URL+"/api/v1/users/"+w.fj.BotUser+"/tokens/"+strconv.FormatInt(tok.ID, 10), nil)
			req.SetBasicAuth(w.fj.BotUser, w.fj.BotPassword)
			if resp, err := http.DefaultClient.Do(req); err != nil {
				t.Errorf("revoking %s: %v", tok.Name, err)
			} else {
				resp.Body.Close()
			}
		}
	})
	refused := envLine(harness.Event{Kind: harness.EventPushFailed, Time: time.Now(), Detail: map[string]any{
		"branch": "factory/t1", "error": "push credential task-t1-push-own-1 refused: remote: Repository not found"}})
	logs := envLine(harness.Event{Kind: harness.EventFileChange, Detail: map[string]any{"path": "a.go"}}) + "\n" +
		pushAskLine("c1", 1) + "\n" + refused + "\n" +
		pushAskLine("c1", 2) + "\n" + pushedLine("t1", "c1") + "\n" +
		resultLine(true, "pushed branch factory/t1 at c1")
	res, err := w.run(activityio.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"}, logs)
	if err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	if res.Outcome != activityio.OutcomePushed || res.Commit != "c1" {
		t.Fatalf("result = %+v, want pushed c1 on the fresh token", res)
	}
	var writes []string
	for _, m := range mintsOf(t, w.fj) {
		if slices.Contains(m.scopes, "write:repository") {
			writes = append(writes, m.name)
		}
	}
	if want := []string{"task-t1-push-own-1", "task-t1-push-own-2"}; !slices.Equal(writes, want) {
		t.Fatalf("write mints = %v, want the first ask's token then exactly one fresh mint %v", writes, want)
	}
	if toks := w.fj.Tokens(w.fj.BotUser); len(toks) != 0 {
		t.Fatalf("tokens left = %v, want every minted name revoked at the end", toks)
	}
}
