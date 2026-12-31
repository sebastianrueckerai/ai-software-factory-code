package forge_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

const (
	actionsFull  = "sf/code"
	actionsToken = "ci-tok"
	actionsRead  = "reader-tok"
)

var actionsRepo = kernel.Repo{Owner: "sf", Name: "code"}

// actionsForge is a repository sf/code with a writer's token and a
// reader's token.
func actionsForge(t *testing.T) (*forgetest.Forgejo, *forge.Forgejo) {
	t.Helper()
	f, c := newForge(t)
	newRepo(t, f, actionsFull, map[string]string{"README.md": "x\n"})
	f.AddUser("ci", "pw")
	f.AddToken(actionsToken, "ci")
	f.Grant(actionsFull, "ci", "admin")
	f.AddUser("reader", "pw")
	f.AddToken(actionsRead, "reader")
	f.Grant(actionsFull, "reader", "read")
	return f, c
}

func actionRunIDs(runs []forge.ActionRun) []int64 {
	var ids []int64
	for _, r := range runs {
		ids = append(ids, r.ID)
	}
	return ids
}

func TestOnlyTheBranchMainIsMain(t *testing.T) {
	for payload, want := range map[string]bool{
		`{"ref":"refs/heads/main"}`:   true,
		`{"ref":"refs/tags/main"}`:    false,
		`{"ref":"refs/heads/x/main"}`: false,
		`{"action":"opened"}`:         false,
		``:                            false,
	} {
		if got := (forge.ActionRun{PrettyRef: "main", EventPayload: payload}).OnMain(); got != want {
			t.Errorf("payload %q: on main %v, want %v", payload, got, want)
		}
	}
}

func TestActionRunsForAnEventDropRunsAnotherTriggerStarted(t *testing.T) {
	f, c := actionsForge(t)
	f.AddRun(actionsFull, forgetest.Run{ID: 1, Event: "push", Status: "success"})
	f.AddRun(actionsFull, forgetest.Run{ID: 2, Event: "push", TriggerEvent: "push", Status: "success"})
	f.AddRun(actionsFull, forgetest.Run{ID: 3, Event: "push", TriggerEvent: "schedule", Status: "success"})
	ctx := context.Background()

	runs, err := c.ActionRuns(ctx, actionsToken, "sf", "code", url.Values{"event": {"push"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := actionRunIDs(runs); !slices.Equal(got, []int64{2, 1}) {
		t.Errorf("push runs = %v, want [2 1]: the scheduled run 3 is not a push", got)
	}
	runs, err = c.ActionRuns(ctx, actionsToken, "sf", "code", url.Values{})
	if err != nil {
		t.Fatal(err)
	}
	if got := actionRunIDs(runs); !slices.Equal(got, []int64{3, 2, 1}) {
		t.Errorf("runs of no event = %v, want [3 2 1]", got)
	}
}

// Forgejo's list of jobs holds no times, so they come from the statuses of the
// commit. A job that runs again has no end, and another run's status says nothing.
func TestTheTimesOfAJobComeFromTheStatusesOfItsCommit(t *testing.T) {
	const at = "2026-12-31T04:0%d:00Z"
	row := func(minute int, job, state, description string, run int) string {
		return fmt.Sprintf(`{"status":%q,"context":"ci / %s (push)","description":%q,"target_url":"/o/r/actions/runs/%d/jobs/0","created_at":"`+at+`"}`, state, job, description, run, minute)
	}
	oldestFirst := []string{
		row(1, "smoke", "pending", "Has started running", 7), row(2, "smoke", "success", "Successful in 1m0s", 7),
		row(1, "promote", "pending", "Has started running", 7), row(2, "promote", "failure", "Failing after 1m0s", 7),
		row(3, "promote", "pending", "Blocked by required conditions", 7), row(4, "promote", "pending", "Has started running", 7),
		row(3, "revert", "failure", "Has been cancelled", 7), row(5, "revert", "success", "Successful in 1s", 8),
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer := "[]"
		switch {
		case r.URL.Path == "/api/v1/repos/o/r/actions/runs/70/jobs":
			answer = `[{"id":1,"name":"smoke"},{"id":2,"name":"promote"},{"id":3,"name":"revert"},{"id":4,"name":"image"}]`
		case r.URL.Path == "/api/v1/repos/o/r/commits/abc/statuses" && r.URL.Query().Get("page") == "1":
			// what trial 8 read from Forgejo 17
			rows := slices.Clone(oldestFirst)
			switch s := r.URL.Query().Get("sort"); s {
			case "highestindex":
			case "leastindex":
				slices.Reverse(rows)
			default:
				t.Errorf("no order is known for the sort %q", s)
			}
			answer = "[" + strings.Join(rows, ",") + "]"
		}
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(srv.Close)
	jobs, err := (&forge.Forgejo{BaseURL: srv.URL}).TimedRunJobs(t.Context(), "tok", "o", "r", forge.ActionRun{ID: 70, Index: 7, CommitSHA: "abc"})
	if err != nil {
		t.Fatal(err)
	}
	minute := func(m int) time.Time { return time.Date(2026, 12, 31, 4, m, 0, 0, time.UTC) }
	want := []forge.ActionJob{
		{ID: 1, Name: "smoke", Started: minute(1), Stopped: minute(2)}, {ID: 2, Name: "promote", Started: minute(4)},
		{ID: 3, Name: "revert", Stopped: minute(3)}, {ID: 4, Name: "image"},
	}
	if !slices.Equal(jobs, want) {
		t.Errorf("jobs %+v\nwant %+v", jobs, want)
	}
}
