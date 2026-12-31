package forge_test

import (
	"context"
	"net/url"
	"slices"
	"testing"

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
