package forge_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
)

func TestARegisteredRunnerIsEphemeralAndHandsBackItsSecretOnce(t *testing.T) {
	f, c := actionsForge(t)
	ctx := context.Background()

	reg, err := c.RegisterCIRunner(ctx, actionsRepo, actionsToken, "spawn-17")
	if err != nil {
		t.Fatal(err)
	}
	if reg.ID == 0 || reg.UUID == "" || reg.Secret == "" {
		t.Fatalf("registration = %+v, want an id, a uuid and a secret", reg)
	}
	var sent struct {
		Name      string `json:"name"`
		Ephemeral bool   `json:"ephemeral"`
	}
	reqs := f.Requests()
	last := reqs[len(reqs)-1]
	if last.Method != http.MethodPost || last.Auth != "token "+actionsToken {
		t.Errorf("request = %s, want a POST with the repository token", last)
	}
	if err := json.Unmarshal(last.Body, &sent); err != nil || sent.Name != "spawn-17" || !sent.Ephemeral {
		t.Errorf("body = %s (%v), want name spawn-17 and ephemeral", last.Body, err)
	}

	refs, err := c.ListCIRunners(ctx, actionsRepo, actionsToken)
	if err != nil {
		t.Fatal(err)
	}
	if want := []forge.CIRunnerRef{{ID: reg.ID, Name: "spawn-17"}}; !slices.Equal(refs, want) {
		t.Errorf("listed runners = %+v, want %+v", refs, want)
	}
	if strings.Contains(string(mustMarshal(t, refs)), reg.Secret) {
		t.Error("the listing carries the registration secret")
	}
}

func TestRunnersAreListedInRegistrationOrderAndDeletedOneByOne(t *testing.T) {
	_, c := actionsForge(t)
	ctx := context.Background()
	repo, token := actionsRepo, actionsToken

	var ids []int64
	for _, name := range []string{"a", "b", "c"} {
		reg, err := c.RegisterCIRunner(ctx, repo, token, name)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, reg.ID)
	}
	if err := c.DeleteCIRunner(ctx, repo, token, ids[1]); err != nil {
		t.Fatal(err)
	}
	refs, err := c.ListCIRunners(ctx, repo, token)
	if err != nil {
		t.Fatal(err)
	}
	if want := []forge.CIRunnerRef{{ID: ids[0], Name: "a"}, {ID: ids[2], Name: "c"}}; !slices.Equal(refs, want) {
		t.Errorf("runners after deleting b = %+v, want %+v", refs, want)
	}
}

func TestRunJobsListsTheJobsOfALabelInEveryStateTheyShow(t *testing.T) {
	f, c := actionsForge(t)
	f.AddRun(actionsFull, forgetest.Run{Status: "running"},
		forgetest.Job{ID: 11, Name: "build", Status: "waiting", RunsOn: []string{"ubuntu-latest"}, Handle: "h11"},
		forgetest.Job{ID: 12, Name: "test", Status: "running", RunsOn: []string{"ubuntu-latest", "docker"}, TaskID: 55, Handle: "h12"},
		forgetest.Job{ID: 13, Name: "deploy", Status: "waiting", RunsOn: []string{"arm"}})

	jobs, err := c.RunJobs(context.Background(), actionsRepo, actionsToken, "ubuntu-latest")
	if err != nil {
		t.Fatal(err)
	}
	want := []forge.CIJob{
		{ID: 11, Name: "build", RunsOn: []string{"ubuntu-latest"}, Status: "waiting", Handle: "h11"},
		{ID: 12, Name: "test", RunsOn: []string{"ubuntu-latest", "docker"}, Status: "running", TaskID: 55, Handle: "h12"},
	}
	if len(jobs) != 2 || !jobEqual(jobs[0], want[0]) || !jobEqual(jobs[1], want[1]) {
		t.Errorf("jobs = %+v, want %+v", jobs, want)
	}
	reqs := f.Requests()
	if got := reqs[len(reqs)-1].Query.Get("labels"); got != "ubuntu-latest" {
		t.Errorf("labels sent = %q", got)
	}
}

func jobEqual(a, b forge.CIJob) bool {
	return a.ID == b.ID && a.Name == b.Name && a.Status == b.Status && a.TaskID == b.TaskID && a.Handle == b.Handle && slices.Equal(a.RunsOn, b.RunsOn)
}

func mustMarshal(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func readAll(r *http.Request) []byte {
	b, _ := io.ReadAll(r.Body)
	return b
}
