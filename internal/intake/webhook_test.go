package intake_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// issuesLogs is the log output since issuesCaptureLog.
type issuesLogs struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *issuesLogs) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *issuesLogs) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

func (l *issuesLogs) Reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.buf.Reset()
}

// issuesCaptureLog sends the standard logger's output to a buffer until the
// test ends.
func issuesCaptureLog(t *testing.T) *issuesLogs {
	l := &issuesLogs{}
	out, flags := log.Writer(), log.Flags()
	log.SetOutput(l)
	t.Cleanup(func() { log.SetOutput(out); log.SetFlags(flags) })
	return l
}

// issuesTaskCount is the number of task rows on the rig's store.
func issuesTaskCount(r *rig) int {
	r.t.Helper()
	var n int
	if err := r.pg.DB().QueryRowContext(context.Background(), `SELECT count(*) FROM tasks`).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

// A delivery signed with the secret is taken; a missing, wrong or stale
// signature, or a body that is not even JSON, is a 401 before any parse,
// and files no card.
func TestTheWebhookTakesOnlyASignedDelivery(t *testing.T) {
	r := newRig(t, "issues")
	is := r.fj.AddIssue(codeRepo, writer, "Add X", "do the thing", "agent")
	body := issuesJSON(t, issuePayload("opened", is.Number, writer, "Add X", "do the thing", "agent"))
	for _, tc := range []struct {
		name      string
		body      []byte
		signature string
	}{
		{"missing", body, ""},
		{"wrong secret", body, sign("wrong-secret", body)},
		{"tampered body", append(bytes.Clone(body), '\n'), sign(webhookSecret, body)},
		{"not JSON", []byte("not json at all"), "0000"},
	} {
		if rr := postSigned(r.in, "issues", tc.body, tc.signature, ""); rr.Code != http.StatusUnauthorized {
			t.Fatalf("%s: status = %d, want 401", tc.name, rr.Code)
		}
	}
	if n := issuesTaskCount(r); n != 0 {
		t.Fatalf("tasks = %d after unsigned deliveries, want none", n)
	}
	if rr := postSigned(r.in, "issues", body, sign(webhookSecret, body), ""); rr.Code != http.StatusOK {
		t.Fatalf("signed: status = %d, body = %s", rr.Code, rr.Body)
	}
	if n := issuesTaskCount(r); n != 1 {
		t.Fatalf("tasks = %d after the signed delivery, want 1", n)
	}
}

// A body past 1 MiB fails at the read, before the signature is checked.
func TestTheWebhookBoundsTheBody(t *testing.T) {
	r := newRig(t, "issues")
	huge := bytes.Repeat([]byte("a"), (1<<20)+1)
	if rr := postSigned(r.in, "issues", huge, sign(webhookSecret, huge), ""); rr.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", rr.Code)
	}
}

// A push to main reaches MainPushed with the repository, a push to another
// branch does not, and MainPushed's failure fails the delivery. Without
// MainPushed a push is a 200 that files nothing.
func TestAPushToMainReachesMainPushed(t *testing.T) {
	r := newRig(t, "issues")
	if rr := r.post("push", map[string]any{"ref": "refs/heads/main", "repository": map[string]any{"full_name": codeRepo}}); rr.Code != http.StatusOK || issuesTaskCount(r) != 0 {
		t.Fatalf("push without MainPushed: status %d, %d cards; want 200 and none", rr.Code, issuesTaskCount(r))
	}
	var got []string
	fail := false
	r.in.MainPushed = func(_ context.Context, repository string) error {
		got = append(got, repository)
		if fail {
			return errors.New("forgejo down")
		}
		return nil
	}
	push := func(ref string) int {
		return r.post("push", map[string]any{"ref": ref, "repository": map[string]any{"full_name": demoRepo}}).Code
	}
	if c := push("refs/heads/main"); c != http.StatusOK {
		t.Fatalf("main: status %d", c)
	}
	if c := push("refs/heads/task-1"); c != http.StatusOK {
		t.Fatalf("task-1: status %d", c)
	}
	fail = true
	if c := push("refs/heads/main"); c != http.StatusInternalServerError {
		t.Fatalf("failed reconcile: status %d, want 500", c)
	}
	if !slices.Equal(got, []string{demoRepo, demoRepo}) {
		t.Fatalf("MainPushed got %v, want the two pushes to main", got)
	}
}

// A push to master of a document repository raises one doc_written row per
// changed path under the document roots, for every project naming the
// repository as its chat's. A commit with the door's attribution trailers
// raises none, a path outside the roots none, and a push to another
// repository's master none.
func TestAPushToADocumentRepositoryRaisesDocWritten(t *testing.T) {
	r := newRig(t, "issues")
	code, demo := seedProject(codeRepo), seedProject("sf/demo")
	code.Chat, demo.Chat = &policy.ChatConfig{DocRepo: "sf/docs"}, &policy.ChatConfig{DocRepo: "sf/demo-docs"}
	r.tree = treeOf(directTracks, map[string]policy.ProjectConfig{codeProject: code, "demo": demo})
	rr := r.post("push", map[string]any{
		"ref":        "refs/heads/master",
		"repository": map[string]any{"full_name": "sf/docs"},
		"commits": []map[string]any{
			{"id": "d00d1", "message": "docs: the roadmap's fifth round",
				"author":   map[string]string{"name": "Sebastian", "username": writer},
				"added":    []string{"docs/board/night.md"},
				"modified": []string{"docs/roadmap.md", "README.md"}},
			{"id": "d00d2", "message": "docs/roadmap.md: edited in the console\n\nFactory-Role: console\nRequested-by: sebastian\n",
				"author":   map[string]string{"name": writer, "username": writer},
				"modified": []string{"docs/roadmap.md"}},
		},
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rr.Code, rr.Body)
	}
	rows, err := r.pg.ProjectEvents(context.Background(), codeRepo, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(rows) // newest first
	want := []map[string]any{{"path": "docs/board/night.md", "commit": "d00d1"}, {"path": "docs/roadmap.md", "commit": "d00d1"}}
	if len(rows) != len(want) {
		t.Fatalf("doc_written rows = %+v, want two", rows)
	}
	for i, got := range rows {
		if got.Kind != factoryd.EventDocWritten || got.Actor != writer || got.Via != factoryd.ViaWebhook ||
			got.Detail["path"] != want[i]["path"] || got.Detail["commit"] != want[i]["commit"] {
			t.Errorf("row %d = %+v, want %v", i, got, want[i])
		}
	}
	r.post("push", map[string]any{
		"ref":        "refs/heads/master",
		"repository": map[string]any{"full_name": "sf/other-docs"},
		"commits":    []map[string]any{{"id": "x1", "message": "docs", "added": []string{"docs/other.md"}}},
	})
	var n int
	if err := r.pg.DB().QueryRowContext(context.Background(), `SELECT count(*) FROM events`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("events = %d, want the two rows alone: a push to another repository's master raises none", n)
	}
}

// A workflow-run event of any kind nudges the poller with the run's
// repository; an unsigned delivery nudges nothing.
func TestAWorkflowRunEventNudgesThePoller(t *testing.T) {
	r := newRig(t, "issues")
	var got []string
	r.in.Nudge = func(repository string) { got = append(got, repository) }
	body := []byte(`{"action":"success","run":{"status":"success","repository":{"full_name":"sf/demo-app"}}}`)
	if rr := postSigned(r.in, "workflow_run_success", body, "bad", ""); rr.Code != http.StatusUnauthorized {
		t.Fatalf("bad signature: %d, want 401", rr.Code)
	}
	if len(got) != 0 {
		t.Fatalf("nudged by an unsigned delivery: %v", got)
	}
	for _, event := range []string{"workflow_run_success", "workflow_run_failure", "workflow_run_running"} {
		if rr := postSigned(r.in, event, body, sign(webhookSecret, body), ""); rr.Code != http.StatusOK {
			t.Fatalf("%s: %d", event, rr.Code)
		}
	}
	if !slices.Equal(got, []string{"sf/demo-app", "sf/demo-app", "sf/demo-app"}) {
		t.Fatalf("nudges = %v, want one per event", got)
	}
}

// An event type the intake does not handle is a naming mismatch: logged
// once per type, still a 200; a known type logs no such line.
func TestAnUnknownEventTypeLogsOnce(t *testing.T) {
	logs := issuesCaptureLog(t)
	r := newRig(t, "issues")
	body := []byte(`{"run":{"repository":{"full_name":"sf/demo-app"}}}`)
	for range 2 {
		if rr := postSigned(r.in, "workflow_run_sucess", body, sign(webhookSecret, body), ""); rr.Code != http.StatusOK {
			t.Fatalf("unknown type: %d, want 200", rr.Code)
		}
	}
	if n := strings.Count(logs.String(), "unhandled event type"); n != 1 {
		t.Fatalf("unknown type logged %d times, want 1:\n%s", n, logs.String())
	}
	logs.Reset()
	postSigned(r.in, "workflow_run_success", body, sign(webhookSecret, body), "")
	if strings.Contains(logs.String(), "unhandled") {
		t.Fatalf("a known type logged: %s", logs.String())
	}
}

// issuesJSON is v marshalled.
func issuesJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
