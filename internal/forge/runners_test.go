package forge_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

func runnersRepo(token string) factoryd.CIRepo {
	return factoryd.CIRepo{Repo: actionsRepo, Token: token, Project: "demo"}
}

func TestARegisteredRunnerIsEphemeralAndHandsBackItsSecretOnce(t *testing.T) {
	f, c := actionsForge(t)
	ctx := context.Background()

	reg, err := c.RegisterCIRunner(ctx, runnersRepo(actionsToken), "spawn-17")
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

	refs, err := c.ListCIRunners(ctx, runnersRepo(actionsToken))
	if err != nil {
		t.Fatal(err)
	}
	if want := []factoryd.CIRunnerRef{{ID: reg.ID, Name: "spawn-17"}}; !slices.Equal(refs, want) {
		t.Errorf("listed runners = %+v, want %+v", refs, want)
	}
	if strings.Contains(string(mustMarshal(t, refs)), reg.Secret) {
		t.Error("the listing carries the registration secret")
	}
}

func TestRunnersAreListedInRegistrationOrderAndDeletedOneByOne(t *testing.T) {
	_, c := actionsForge(t)
	ctx := context.Background()
	r := runnersRepo(actionsToken)

	var ids []int64
	for _, name := range []string{"a", "b", "c"} {
		reg, err := c.RegisterCIRunner(ctx, r, name)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, reg.ID)
	}
	if err := c.DeleteCIRunner(ctx, r, ids[1]); err != nil {
		t.Fatal(err)
	}
	refs, err := c.ListCIRunners(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	if want := []factoryd.CIRunnerRef{{ID: ids[0], Name: "a"}, {ID: ids[2], Name: "c"}}; !slices.Equal(refs, want) {
		t.Errorf("runners after deleting b = %+v, want %+v", refs, want)
	}
}

func TestDeletingARunnerAlreadyGoneIsNotAnError(t *testing.T) {
	_, c := actionsForge(t)
	ctx := context.Background()
	r := runnersRepo(actionsToken)
	reg, err := c.RegisterCIRunner(ctx, r, "self-deregistering")
	if err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		if err := c.DeleteCIRunner(ctx, r, reg.ID); err != nil {
			t.Errorf("delete no. %d: %v, want nil: an ephemeral runner deregisters itself", i+1, err)
		}
	}
}

func TestARunnerCannotBeManagedWithATokenThatMayNotWrite(t *testing.T) {
	_, c := actionsForge(t)
	ctx := context.Background()
	reg, err := c.RegisterCIRunner(ctx, runnersRepo(actionsToken), "kept")
	if err != nil {
		t.Fatal(err)
	}
	r := runnersRepo(actionsRead)

	if _, err := c.RegisterCIRunner(ctx, r, "x"); err == nil {
		t.Error("a reader registered a runner")
	}
	if err := c.DeleteCIRunner(ctx, r, reg.ID); err == nil {
		t.Error("a reader deleted a runner")
	}
	if _, err := c.ListCIRunners(ctx, r); err == nil {
		t.Error("a reader listed the runners")
	}
	refs, err := c.ListCIRunners(ctx, runnersRepo(actionsToken))
	if err != nil || len(refs) != 1 {
		t.Errorf("runners after the refusals = %+v, %v; want the one kept", refs, err)
	}
}

func TestRunnerCallsOnAnUnknownRepositoryFail(t *testing.T) {
	_, c := actionsForge(t)
	ctx := context.Background()
	r := factoryd.CIRepo{Repo: kernel.Repo{Owner: "sf", Name: "nope"}, Token: actionsToken}
	if _, err := c.RegisterCIRunner(ctx, r, "x"); err == nil {
		t.Error("registered a runner in a missing repository")
	}
	if _, err := c.ListCIRunners(ctx, r); err == nil {
		t.Error("listed the runners of a missing repository")
	}
	if _, err := c.RunJobs(ctx, r, "ubuntu"); err == nil {
		t.Error("listed the jobs of a missing repository")
	}
	if err := c.DeleteCIRunner(ctx, r, 1); err != nil {
		t.Errorf("delete in a missing repository: %v, want nil: 404 means gone", err)
	}
}

func TestARegistrationWithoutIdentityIsRefused(t *testing.T) {
	for name, body := range map[string]string{
		"no id":     `{"id":0,"uuid":"u","token":"s"}`,
		"no uuid":   `{"id":3,"token":"s"}`,
		"no secret": `{"id":3,"uuid":"u"}`,
	} {
		t.Run(name, func(t *testing.T) {
			f, c := actionsForge(t)
			f.Handle("POST /api/v1/repos/sf/code/actions/runners", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(body))
			})
			_, err := c.RegisterCIRunner(context.Background(), runnersRepo(actionsToken), "r")
			if err == nil || !strings.Contains(err.Error(), "forgejo register ci runner r: response carries no registration") {
				t.Errorf("err = %v", err)
			}
		})
	}
}

func TestARegistrationAnsweredWithGarbageOrTheWrongStatusFails(t *testing.T) {
	f, c := actionsForge(t)
	f.Handle("POST /api/v1/repos/sf/code/actions/runners", func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(string(readAll(r)), "garbage") {
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte("{"))
			return
		}
		_, _ = w.Write([]byte(`{"id":3,"uuid":"u","token":"s"}`))
	})
	ctx := context.Background()
	if _, err := c.RegisterCIRunner(ctx, runnersRepo(actionsToken), "garbage"); err == nil || !strings.Contains(err.Error(), "forgejo register ci runner garbage") {
		t.Errorf("garbled answer: %v", err)
	}
	if _, err := c.RegisterCIRunner(ctx, runnersRepo(actionsToken), "ok"); err == nil {
		t.Error("a 200 answer registered a runner; Forgejo answers 201")
	}
}

func TestAGarbledRunnerListingFails(t *testing.T) {
	f, c := actionsForge(t)
	f.Handle("GET /api/v1/repos/sf/code/actions/runners", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"runners":[]}`))
	})
	if _, err := c.ListCIRunners(context.Background(), runnersRepo(actionsToken)); err == nil || !strings.Contains(err.Error(), "forgejo list ci runners") {
		t.Errorf("err = %v", err)
	}
}

func TestRunJobsListsTheJobsOfALabelInEveryStateTheyShow(t *testing.T) {
	f, c := actionsForge(t)
	f.AddRun(actionsFull, forgetest.Run{Status: "running"},
		forgetest.Job{ID: 11, Name: "build", Status: "waiting", RunsOn: []string{"ubuntu-latest"}, Handle: "h11"},
		forgetest.Job{ID: 12, Name: "test", Status: "running", RunsOn: []string{"ubuntu-latest", "docker"}, TaskID: 55, Handle: "h12"},
		forgetest.Job{ID: 13, Name: "deploy", Status: "waiting", RunsOn: []string{"arm"}})

	jobs, err := c.RunJobs(context.Background(), runnersRepo(actionsToken), "ubuntu-latest")
	if err != nil {
		t.Fatal(err)
	}
	want := []factoryd.CIJob{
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

func jobEqual(a, b factoryd.CIJob) bool {
	return a.ID == b.ID && a.Name == b.Name && a.Status == b.Status && a.TaskID == b.TaskID && a.Handle == b.Handle && slices.Equal(a.RunsOn, b.RunsOn)
}

func TestRunJobsEscapesItsLabel(t *testing.T) {
	f, c := actionsForge(t)
	f.AddRun(actionsFull, forgetest.Run{Status: "running"}, forgetest.Job{ID: 1, Status: "waiting", RunsOn: []string{"a&b=c"}})

	jobs, err := c.RunJobs(context.Background(), runnersRepo(actionsToken), "a&b=c")
	if err != nil || len(jobs) != 1 {
		t.Errorf("jobs, err = %+v, %v; want the 1 job of the label", jobs, err)
	}
}

func TestRunJobsOfAGarbledAnswerFails(t *testing.T) {
	f, c := actionsForge(t)
	f.Handle("GET /api/v1/repos/sf/code/actions/runners/jobs", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"jobs":[]}`))
	})
	if _, err := c.RunJobs(context.Background(), runnersRepo(actionsToken), "x"); err == nil || !strings.Contains(err.Error(), "forgejo run jobs") {
		t.Errorf("err = %v", err)
	}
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
