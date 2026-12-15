package intake_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// issuesPersonsCard fails the test unless the card of issue n is a
// person's card waiting on its face, with no track, no class and no
// reproduction command, and nothing started; it is that card.
func issuesPersonsCard(r *rig, n int64) kernel.Task {
	r.t.Helper()
	got, ok := issuesCard(r, n)
	if !ok || got.Kind != "human" || got.Status != "waiting-agent" || got.Track != "" || len(got.RequiredCapabilities) != 0 ||
		got.ReproCommand != "" || got.SHA != "" || got.EnforcedSpent() != 0 {
		r.t.Fatalf("card = %+v (%v), want a person's card waiting on its face", got, ok)
	}
	if started := r.wf.Started(); len(started) != 0 {
		r.t.Fatalf("started %q, want nothing", started)
	}
	return got
}

// Every issue of a project on agents none is a person's card, its labels
// as filed, and runs nothing. The heal pass ends it when a writer closes
// it, reading writers with the project's own read token. An issue of a
// repository no project names is ignored.
func TestAProjectWithoutAgentsFilesEveryIssueToAHuman(t *testing.T) {
	r := newRig(t, "issues")
	none := seedProject(codeRepo)
	none.Agents = policy.AgentsNone
	issuesProject(r, none, "maintenance", directTracks, budget)
	p := issuesOpen(r, writer, "Rotate the key", "please", "agent", "bug")
	n := issuesNumber(p)
	elsewhere := issuePayload("opened", 22, writer, "Rotate the key", "please", "agent")
	elsewhere["repository"] = map[string]any{"full_name": "sf/elsewhere", "default_branch": "main"}
	issuesDeliver(r, "issues", p)
	issuesDeliver(r, "issues", elsewhere)
	if c := issuesTaskCount(r); c != 1 {
		t.Fatalf("tasks = %d, want the project's issue's alone", c)
	}
	task := issuesPersonsCard(r, n)
	if !task.AuthorWriter {
		t.Fatalf("card = %+v, want its writer author", task)
	}
	r.fj.Close(codeRepo, n, writer)
	if err := r.in.Resync(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := r.pg.Task(context.Background(), task.ID); got.Status != "done" {
		t.Fatalf("after a writer's close: %s, want done", got.Status)
	}
	var auth []string
	for _, req := range r.fj.Requests() {
		if strings.HasSuffix(req.Path, "/collaborators") || strings.HasSuffix(req.Path, "/assignees") {
			auth = append(auth, req.Auth)
		}
	}
	want := "token " + seeded[policy.SecretCIRegistrar]
	if len(auth) == 0 || slices.ContainsFunc(auth, func(a string) bool { return a != want }) {
		t.Fatalf("writers read with %q, want %q alone", auth, want)
	}
}
