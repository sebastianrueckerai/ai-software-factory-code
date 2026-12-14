package intake_test

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

// projectalertsRoll is one project_rolls row.
type projectalertsRoll struct {
	Repository, Namespace, Digest, Commit string
	ReadyAt                               time.Time
}

// projectalertsRolls are the project_rolls rows of s, by id.
func projectalertsRolls(t *testing.T, s *factoryd.PGStore) []projectalertsRoll {
	t.Helper()
	rows, err := s.DB().QueryContext(context.Background(), `SELECT repository, namespace, digest, commit, ready_at FROM project_rolls ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []projectalertsRoll
	for rows.Next() {
		var r projectalertsRoll
		if err := rows.Scan(&r.Repository, &r.Namespace, &r.Digest, &r.Commit, &r.ReadyAt); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// A confirmed staging wait writes one project_rolls row: the repository,
// the namespace, the digest and the deploy commit. A poll that still
// waits records nothing, and the cached answer records no second row.
func TestAConfirmedPollRecordsOneRoll(t *testing.T) {
	r := newProjectalertsRig(t)
	digest := projectalertsDigest("c")
	r.running("demo-staging", digest)
	path := "/projects/demo-app/alerts?namespace=demo-staging&digest=" + digest + "&commit=abc1234"
	before := time.Now()
	if got := r.list(path); len(got) != 0 {
		t.Fatalf("the confirmed poll = %+v", got)
	}
	if got := r.list(path); len(got) != 0 {
		t.Fatalf("the cached poll = %+v", got)
	}
	rolls := projectalertsRolls(t, r.pg)
	if len(rolls) != 1 {
		t.Fatalf("rolls = %+v, want one row", rolls)
	}
	got := rolls[0]
	if got.Repository != demoRepo || got.Namespace != "demo-staging" || got.Digest != digest || got.Commit != "abc1234" {
		t.Fatalf("roll = %+v", got)
	}
	if got.ReadyAt.Before(before.Add(-time.Second)) || got.ReadyAt.After(time.Now().Add(time.Second)) {
		t.Fatalf("the roll's ready_at = %v, want the poll's time", got.ReadyAt)
	}
	// not rolled out: the wait keeps waiting and records nothing
	waiting := projectalertsDigest("d")
	r.deploy("demo-staging", kube.DeploymentState{Name: "worker", Generation: 2, ObservedGeneration: 2, Replicas: 1, StatusReplicas: 1,
		UpdatedReplicas: 1, AvailableReplicas: 0, Images: []string{"git.example/sf/linkshort@" + waiting}})
	if got := r.list("/projects/demo-app/alerts?namespace=demo-staging&digest=" + waiting + "&commit=abc5678"); len(got) == 0 {
		t.Fatal("the waiting poll answered []")
	}
	// the wrong image runs: the wait keeps waiting
	if got := r.list("/projects/demo-app/alerts?namespace=demo-staging&digest=" + projectalertsDigest("e")); len(got) == 0 {
		t.Fatal("the wrong-digest poll answered []")
	}
	// no digest: the promote gate's poll is no rollout confirmation
	r.list("/projects/demo-app/alerts?namespace=demo-staging")
	// an empty namespace has no rollout to confirm
	if got := r.list("/projects/demo-app/alerts?namespace=demo-prod&digest=" + waiting + "&commit=abc5678"); len(got) != 1 || got[0].Name != "rollout_not_ready" {
		t.Fatalf("the empty-namespace poll = %+v", got)
	}
	if rolls := projectalertsRolls(t, r.pg); len(rolls) != 1 || rolls[0].Digest != digest {
		t.Fatalf("rolls = %+v, want the one confirmed poll only", rolls)
	}
}

// projectalertsCancelling records rolls after it cancels the poll whose
// confirmation asked for the write.
type projectalertsCancelling struct {
	factoryd.ProjectRollRecorder
	cancel context.CancelFunc
}

func (c *projectalertsCancelling) RecordProjectRoll(ctx context.Context, repository, namespace, digest, commit string, readyAt time.Time) error {
	c.cancel()
	return c.ProjectRollRecorder.RecordProjectRoll(ctx, repository, namespace, digest, commit, readyAt)
}

// projectalertsLogs captures the log's output for the rest of the test.
func projectalertsLogs(t *testing.T) *bytes.Buffer {
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	return &buf
}

// The roll write sits at a trust boundary: only a sha256 digest and a hex
// commit (or none) reach the table. A bad shape or a failed write records
// nothing and never fails the answer, and the write outlives the request,
// so a poll cancelled after its confirmation still lands its row.
func TestTheRollWriteKeepsItsShapesAndOutlivesThePoll(t *testing.T) {
	rolls := &projectalertsCancelling{}
	r := newProjectalertsRig(t, rolls)
	rolls.ProjectRollRecorder = r.pg
	logs := projectalertsLogs(t)
	poll := func(digest, commit string) {
		t.Helper()
		r.running("demo-staging", digest)
		path := "/projects/demo-app/alerts?namespace=demo-staging&digest=" + digest
		if commit != "" {
			path += "&commit=" + commit
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		rolls.cancel = cancel
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+r.token)
		rec := httptest.NewRecorder()
		r.h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
			t.Fatalf("the poll of %s, commit %q = %d %s", digest, commit, rec.Code, rec.Body)
		}
	}
	// a digest that is no sha256 confirms nothing into the table
	poll("deadbeef", "")
	// a commit that is no hex records nothing
	poll(projectalertsDigest("a"), "DROP+TABLE+project_rolls")
	if rolls := projectalertsRolls(t, r.pg); len(rolls) != 0 {
		t.Fatalf("a bad shape recorded %+v", rolls)
	}
	if !strings.Contains(logs.String(), `with digest "deadbeef", commit "": not a shape the table keeps`) ||
		!strings.Contains(logs.String(), `commit "DROP TABLE project_rolls": not a shape the table keeps`) {
		t.Fatalf("the refusals were not logged: %s", logs)
	}
	// an absent commit records the roll with none, and the request's end
	// does not end the write
	b := projectalertsDigest("b")
	poll(b, "")
	if rolls := projectalertsRolls(t, r.pg); len(rolls) != 1 || rolls[0].Commit != "" || rolls[0].Digest != b {
		t.Fatalf("rolls = %+v, want the one commit-less confirmation of %s", rolls, b)
	}
	// a write that fails is logged; the answer stays []
	r.exec(`ALTER TABLE project_rolls RENAME TO project_rolls_away`)
	poll(projectalertsDigest("c"), "abc5678")
	r.exec(`ALTER TABLE project_rolls_away RENAME TO project_rolls`)
	if !strings.Contains(logs.String(), `project "demo-app" roll `+projectalertsDigest("c")+` in demo-staging:`) {
		t.Fatalf("the failed write was not logged: %s", logs)
	}
	if rolls := projectalertsRolls(t, r.pg); len(rolls) != 1 {
		t.Fatalf("rolls = %+v, want the one of %s", rolls, b)
	}
}

// The rolls table keeps one row per repository and digest: a second
// confirmation of the same digest keeps the first's row, the next digest
// writes its own; an empty commit is repaired by a later confirmation, and
// a row that has its commit keeps it.
func TestTheFirstConfirmationOfADigestWinsAndAnEmptyCommitIsRepaired(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t, "projectalerts")
	at := time.Date(2026, 10, 19, 9, 0, 0, 0, time.UTC)
	for _, w := range []projectalertsRoll{
		{demoRepo, "demo-staging", "sha256:aa", "abc1234", at},
		{demoRepo, "demo-staging", "sha256:aa", "abc9999", at.Add(time.Minute)},
		{demoRepo, "demo-prod", "sha256:bb", "", at.Add(time.Minute)},
		{demoRepo, "demo-prod", "sha256:bb", "abc5678", at.Add(2 * time.Minute)},
		{demoRepo, "demo-prod", "sha256:bb", "abcdef0", at.Add(3 * time.Minute)},
		{"other/other", "other-ns", "sha256:aa", "", at.Add(4 * time.Minute)},
	} {
		if err := s.RecordProjectRoll(ctx, w.Repository, w.Namespace, w.Digest, w.Commit, w.ReadyAt); err != nil {
			t.Fatal(err)
		}
	}
	want := []projectalertsRoll{
		{demoRepo, "demo-staging", "sha256:aa", "abc1234", at},
		{demoRepo, "demo-prod", "sha256:bb", "abc5678", at.Add(time.Minute)},
		{"other/other", "other-ns", "sha256:aa", "", at.Add(4 * time.Minute)},
	}
	got := projectalertsRolls(t, s)
	if len(got) != len(want) {
		t.Fatalf("rolls = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i].Repository != want[i].Repository || got[i].Namespace != want[i].Namespace || got[i].Digest != want[i].Digest ||
			got[i].Commit != want[i].Commit || !got[i].ReadyAt.Equal(want[i].ReadyAt) {
			t.Errorf("roll %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}
