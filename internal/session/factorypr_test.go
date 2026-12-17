package session_test

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
)

// The credentials a session mints reach its pod's secret and nowhere that outlives it: not the
// result the workflow records in its history, not the task's timeline, not the session's record.
func TestASessionsMintedTokensAreInNoRecord(t *testing.T) {
	w := newWorld(t)
	w.task(kernel.Task{ID: "t1", Status: "running", Objective: "add a README line", Repository: repo, SHA: "abc123", BudgetEUR: 2, Track: "direct"})
	logs := envLine(harness.Event{Kind: harness.EventFileChange, Detail: map[string]any{"path": "README.md"}}) + "\n" +
		pushAskLine("c0ffee", 1) + "\n" + pushedLine("t1", "c0ffee") + "\n" + resultLine(true, "pushed branch factory/t1 at c0ffee")
	res, err := w.run(activityio.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"}, logs)
	if err != nil {
		t.Fatal(err)
	}
	var secret string
	for _, r := range w.kube.Requests() {
		if r.Method == http.MethodPost && strings.HasSuffix(r.Path, "/secrets") && strings.Contains(string(r.Body), "task-git") {
			var s struct{ StringData, Data map[string]string }
			if err := json.Unmarshal(r.Body, &s); err != nil {
				t.Fatal(err)
			}
			secret = s.StringData["REPO_TOKEN"]
			if raw, err := base64.StdEncoding.DecodeString(s.Data["REPO_TOKEN"]); err == nil && secret == "" {
				secret = string(raw)
			}
		}
	}
	if len(secret) < 20 {
		t.Fatalf("the pod's token secret was not captured (%q)", secret)
	}
	result, _ := json.Marshal(res)
	record, _ := w.store.Object("sessions/t1/" + res.SessionID + ".jsonl")
	for name, held := range map[string]string{"result": string(result), "timeline": timelineOf(t, w, "t1"), "session record": string(record)} {
		if held == "" || strings.Contains(held, secret) {
			t.Errorf("%s = %q; want it non-empty and free of the minted token", name, held)
		}
	}
}
