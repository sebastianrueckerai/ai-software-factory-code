package forge_test

import (
	"errors"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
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

func TestCreateCommitStatus(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"a": "1"})
	sha := f.Branch("sf/r", "main")
	err := c.CreateCommitStatus(t.Context(), "sf", "r", sha, forge.CommitStatus{State: "success", Context: "factory/roll", Description: "rolled"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.CombinedStatus(t.Context(), "sf", "r", sha)
	if err != nil || got.State != "success" || len(got.Statuses) != 1 || got.Statuses[0].Context != "factory/roll" || got.Statuses[0].Description != "rolled" {
		t.Errorf("= %+v, %v", got, err)
	}
	err = c.CreateCommitStatus(t.Context(), "sf", "r", sha, forge.CommitStatus{State: "bogus", Context: "x"})
	if !errors.Is(err, kube.ErrRefused) {
		t.Errorf("an unknown state: %v, want ErrRefused", err)
	}
	if err := c.CreateCommitStatus(t.Context(), "sf", "absent", sha, forge.CommitStatus{State: "success"}); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("an absent repository: %v", err)
	}
}
