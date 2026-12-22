package session_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
)

// TestASessionPushesItsWorkInItsOwnSandbox runs a session to its end: the
// worker reports its file change, asks for its push, pushes and ends. The
// runner mints a read token on the base repository and a write token on
// the fork, revokes both at the end, deletes the task's namespace and
// leaves the session's record and the task's timeline behind.
func TestASessionPushesItsWorkInItsOwnSandbox(t *testing.T) {
	w := newWorld(t)
	w.task(kernel.Task{ID: "t1", Status: "running", Objective: "add a README line",
		Repository: repo, SHA: "abc123", BudgetEUR: 2, Track: "direct", RequiredCapabilities: []string{"coder"}})
	logs := envLine(harness.Event{Kind: harness.EventFileChange, Detail: map[string]any{"path": "README.md"}}) + "\n" +
		pushAskLine("c0ffee", 1) + "\n" + pushedLine("t1", "c0ffee") + "\n" +
		resultLine(true, "pushed branch factory/t1 at c0ffee")
	res, err := w.run(activityio.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"}, logs)
	if err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	if res.Outcome != activityio.OutcomePushed || res.Commit != "c0ffee" || !strings.HasPrefix(res.SessionID, "s-") {
		t.Fatalf("result = %+v, want pushed c0ffee", res)
	}
	mints := mintsOf(t, w.fj)
	if len(mints) != 2 ||
		!slices.ContainsFunc(mints, isMint("task-t1-base", []string{"read:repository"}, []string{repo, fork})) ||
		!slices.ContainsFunc(mints, isMint("task-t1-push-own-1", []string{"write:repository"}, []string{fork})) {
		t.Fatalf("mints = %+v, want a read token on sf and the fork and a write token on the fork", mints)
	}
	if toks := w.fj.Tokens(w.fj.BotUser); len(toks) != 0 {
		t.Fatalf("tokens left = %v, want both session tokens revoked at its end", toks)
	}
	env := w.podEnvs[0]
	if env["REPO_SHA"] != "abc123" || env["MODEL"] != "factory/small" {
		t.Fatalf("pod env = %v, want the base SHA and the cheap model", env)
	}
	// the coder class lists small, but the coding profile names no
	// compaction class: the session compacts on its own model
	if env["COMPACTION_MODEL"] != "" {
		t.Fatalf("COMPACTION_MODEL %q, want none for a coding session", env["COMPACTION_MODEL"])
	}
	if env["PUSH_URL"] != gitBase+"/"+fork+".git" {
		t.Fatalf("pod env = %v, want the push to the fork", env)
	}
	if !slices.ContainsFunc(w.kube.Requests(), func(r kubetestRequest) bool {
		return r.Method == http.MethodDelete && r.Path == "/api/v1/namespaces/factory-agents-t1"
	}) {
		t.Fatal("the task's namespace is not deleted after completion")
	}
	if sec, ok := w.kube.Object("/api/v1/namespaces/factory-agents-t1/secrets/task-git"); ok {
		t.Fatalf("git token secret still exists: %v", sec)
	}
	timeline := timelineOf(t, w, "t1")
	for _, step := range []string{`"step":"session_start"`, `"step":"session_end"`, `"step":"pushed"`, `"commit":"c0ffee"`} {
		if !strings.Contains(timeline, step) {
			t.Fatalf("timeline lacks %s:\n%s", step, timeline)
		}
	}
	// session_started is SessionAnswered's to write, never the pod's start's
	if strings.Contains(timeline, `"event":"session_started"`) {
		t.Fatalf("timeline holds a session_started no answered call wrote:\n%s", timeline)
	}
	if _, ok := w.store.Object("sessions/t1/" + res.SessionID + ".jsonl"); !ok {
		t.Fatalf("the session's record %s is missing", res.SessionID)
	}
}

// mint is one token mint the runner asked of Forgejo.
type mint struct {
	name   string
	scopes []string
	repos  []string
}

// isMint says whether a mint asked name with scopes over repos.
func isMint(name string, scopes, repos []string) func(mint) bool {
	return func(m mint) bool {
		return m.name == name && slices.Equal(m.scopes, scopes) && slices.Equal(m.repos, repos)
	}
}

// mintsOf is every token the runner minted on the fake.
func mintsOf(t *testing.T, fj *forgetest.Forgejo) []mint {
	t.Helper()
	var out []mint
	for _, r := range fj.Requests() {
		if r.Method == http.MethodPost && strings.HasSuffix(r.Path, "/tokens") {
			var in struct {
				Name   string   `json:"name"`
				Scopes []string `json:"scopes"`
				Repos  []struct {
					Owner string `json:"owner"`
					Name  string `json:"name"`
				} `json:"repositories"`
			}
			if err := json.Unmarshal(r.Body, &in); err != nil {
				t.Fatalf("token mint body: %v", err)
			}
			full := make([]string, len(in.Repos))
			for i, rp := range in.Repos {
				full[i] = rp.Owner + "/" + rp.Name
			}
			out = append(out, mint{name: in.Name, scopes: in.Scopes, repos: full})
		}
	}
	return out
}

// kubetestRequest is one request the fake Kubernetes server received.
type kubetestRequest = kubetest.Request

// timelineOf is the task's timeline as one string.
func timelineOf(t *testing.T, w *world, taskID string) string {
	t.Helper()
	body, ok := w.store.Object("sessions/" + taskID + "/timeline.jsonl")
	if !ok {
		t.Fatalf("no timeline for task %s", taskID)
	}
	return string(body)
}
