package forge_test

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

func TestCombinedStatusIsTheWorstOfTheLatestPerContext(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"a": "1"})
	sha := f.Branch("sf/r", "main")
	ctx := t.Context()
	if got, err := c.CombinedStatus(ctx, "sf", "r", sha); err != nil || got.State != "" || len(got.Statuses) != 0 {
		t.Errorf("no status yet = %+v, %v", got, err)
	}
	f.AddStatus("sf/r", sha, "ci/build", "failure")
	f.AddStatus("sf/r", sha, "ci/lint", "success")
	got, err := c.CombinedStatus(ctx, "sf", "r", sha)
	if err != nil || got.State != "failure" || len(got.Statuses) != 2 {
		t.Fatalf("= %+v, %v; want failure over two checks", got, err)
	}
	if got.Statuses[0].Context != "ci/build" || got.Statuses[0].State != "failure" || got.Statuses[1].Context != "ci/lint" || got.Statuses[1].State != "success" {
		t.Errorf("statuses = %+v", got.Statuses)
	}
	f.AddStatus("sf/r", sha, "ci/build", "success")
	if got, err := c.CombinedStatus(ctx, "sf", "r", sha); err != nil || got.State != "success" || len(got.Statuses) != 2 {
		t.Errorf("after the rerun = %+v, %v; want success", got, err)
	}
}

func TestCombinedStatusReadsEveryField(t *testing.T) {
	f, c := newForge(t)
	f.Handle("GET /api/v1/repos/sf/r/commits/abc123/status", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"state":"failure","statuses":[{"status":"failure","context":"ci/build","target_url":"https://ci.example/1","description":"tests failed"}]}`))
	})
	got, err := c.CombinedStatus(t.Context(), "sf", "r", "abc123")
	if err != nil || got.State != "failure" || len(got.Statuses) != 1 {
		t.Fatalf("= %+v, %v", got, err)
	}
	if s := got.Statuses[0]; s.State != "failure" || s.Context != "ci/build" || s.TargetURL != "https://ci.example/1" || s.Description != "tests failed" {
		t.Errorf("status = %+v", s)
	}
	f.Handle("GET /api/v1/repos/sf/odd/commits/abc/status", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`[`)) })
	if _, err := c.CombinedStatus(t.Context(), "sf", "odd", "abc"); err == nil || !strings.Contains(err.Error(), "forgejo combined status sf/odd abc") {
		t.Errorf("a broken answer: %v", err)
	}
	if _, err := c.CombinedStatus(t.Context(), "sf", "absent", "abc"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("an absent repository: %v", err)
	}
}

func TestCreateCommitStatus(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"a": "1"})
	sha := f.Branch("sf/r", "main")
	err := c.CreateCommitStatus(t.Context(), "sf", "r", sha, factoryd.CommitStatus{State: "success", Context: "factory/roll", Description: "rolled"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.CombinedStatus(t.Context(), "sf", "r", sha)
	if err != nil || got.State != "success" || len(got.Statuses) != 1 || got.Statuses[0].Context != "factory/roll" || got.Statuses[0].Description != "rolled" {
		t.Errorf("= %+v, %v", got, err)
	}
	err = c.CreateCommitStatus(t.Context(), "sf", "r", sha, factoryd.CommitStatus{State: "bogus", Context: "x"})
	if !errors.Is(err, kube.ErrRefused) {
		t.Errorf("an unknown state: %v, want ErrRefused", err)
	}
	if err := c.CreateCommitStatus(t.Context(), "sf", "absent", sha, factoryd.CommitStatus{State: "success"}); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("an absent repository: %v", err)
	}
}
