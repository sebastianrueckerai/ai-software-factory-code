package forge_test

import (
	"testing"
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
