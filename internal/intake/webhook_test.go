package intake_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"
)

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
	r := newRig(t)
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
	r.in.Secret = ""
	if rr := postSigned(r.in, "issues", body, sign("", body), ""); rr.Code != http.StatusUnauthorized {
		t.Fatalf("no secret configured: status = %d, want 401", rr.Code)
	}
	r.in.Secret = webhookSecret
	if rr := postSigned(r.in, "issues", body, sign(webhookSecret, body), ""); rr.Code != http.StatusOK {
		t.Fatalf("signed: status = %d, body = %s", rr.Code, rr.Body)
	}
	if n := issuesTaskCount(r); n != 1 {
		t.Fatalf("tasks = %d after the signed delivery, want 1", n)
	}
}

// A body past 1 MiB fails at the read, before the signature is checked.
func TestTheWebhookBoundsTheBody(t *testing.T) {
	r := newRig(t)
	huge := bytes.Repeat([]byte("a"), (1<<20)+1)
	if rr := postSigned(r.in, "issues", huge, sign(webhookSecret, huge), ""); rr.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", rr.Code)
	}
}

// Every merge reaches PullMerged once, the bot's own too; a close without a
// merge does not. A failure fails the delivery, so Forgejo can send it again.
func TestAMergedPullRequestReachesPullMerged(t *testing.T) {
	r := newRig(t)
	var got []string
	var fail error
	r.in.PullMerged = func(_ context.Context, repository, headRepo, branch string) error {
		got = append(got, repository+" "+headRepo+" "+branch)
		return fail
	}
	closed := func(sender string, merged bool) int {
		return r.post("pull_request", eventsClosedPull(5, "factory-projects/demo", "factory/template-update", sender, merged)).Code
	}
	for _, c := range []int{closed(writer, false), closed(writer, true), closed(r.in.BotUser, true)} {
		if c != http.StatusOK {
			t.Fatalf("status %d", c)
		}
	}
	fail = errors.New("forgejo down")
	if c := closed(writer, true); c != http.StatusInternalServerError {
		t.Fatalf("a failed reconcile: status %d, want 500", c)
	}
	merged := codeRepo + " factory-projects/demo factory/template-update"
	if !slices.Equal(got, []string{merged, merged, merged}) {
		t.Fatalf("PullMerged got %q, want the three merges", got)
	}
}

// A push to main reaches MainPushed with the repository, a push to another
// branch does not, and MainPushed's failure fails the delivery. Without
// MainPushed a push is a 200 that files nothing.
func TestAPushToMainReachesMainPushed(t *testing.T) {
	r := newRig(t)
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

// issuesJSON is v marshalled.
func issuesJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
