package planning_test

import (
	"context"
	"errors"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A person's go files a human card's work as an agent card queued on the
// direct track of its process, a plan's card's agent card takes the plan
// card's place, and a card whose every file is a workflow file goes to no
// agent.
func TestGoFilesTheWorkAsAnAgentCardOnTheDirectTrack(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	w.runner.Routines = w.pg

	w.create(kernel.Task{ID: "t-human", Kind: "human", Status: "waiting-human", Repository: repo, IssueNumber: 7,
		Source: factoryd.SourceWebhook, RiskClass: "standard", Author: "alice",
		Objective: "Fix the counter\n\nThe counter skips a row.\n\n```card\ndirectories: internal/count\n```"})
	n, err := w.runner.Go(ctx, "t-human", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	agent := w.task(goTaskAt(w, n))
	if agent.Kind != "agent" || agent.Status != "queued" || agent.Track != policy.TrackDirect || agent.Process != "spec" ||
		agent.Source != factoryd.SourceWebhook || agent.Author != "alice" ||
		len(agent.RequiredCapabilities) != 1 || agent.RequiredCapabilities[0] != policy.ClassCoder {
		t.Fatalf("the agent card = %+v, want alice's webhook card queued on the direct track of spec for a coder", agent)
	}

	w.create(kernel.Task{ID: "p", Kind: "agent", Track: policy.TrackPlan, Source: factoryd.SourceWebhook, Repository: repo,
		IssueNumber: 101, Status: "queued", Process: "spec"})
	w.create(kernel.Task{ID: "t-child", Kind: "human", Status: "waiting-human", Repository: repo, IssueNumber: 8,
		Source: factoryd.SourcePlan, Parent: "p", PlanKey: "links-api", Author: "alice",
		Objective: "Mind the plan's card\n\nIts work is a human's.\n\n```card\ndirectories: internal/links\n```"})
	m, err := w.runner.Go(ctx, "t-child", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	inPlace := w.task(goTaskAt(w, m))
	if inPlace.Parent != "p" || inPlace.PlanKey != "links-api" || inPlace.Process != "spec" {
		t.Fatalf("the plan card's agent card = %+v, want it in the plan's place with the plan's process", inPlace)
	}
	if left := w.task("t-child"); left.Status != "waiting-human" {
		t.Fatalf("the plan's human card = %+v, want it left as it was for the close that follows", left)
	}

	w.create(kernel.Task{ID: "t-workflow", Kind: "human", Status: "waiting-human", Repository: repo, IssueNumber: 9,
		Source: factoryd.SourceWebhook, Author: "alice",
		Objective: "Mind the workflows\n\nOnly workflow files.\n\n```card\ndirectories: .github/workflows\n```"})
	var no factoryd.ErrNoGo
	if _, err := w.runner.Go(ctx, "t-workflow", "sebastian"); !errors.As(err, &no) || n <= 0 {
		t.Fatalf("Go on a workflow-only card = %v, want the refusal for a person", err)
	}
}

// goTaskAt is the id of the task whose issue is n.
func goTaskAt(w *world, n int64) string {
	w.t.Helper()
	var id string
	if err := w.pg.DB().QueryRowContext(context.Background(),
		`SELECT id FROM tasks WHERE issue_number = $1 AND kind = 'agent' ORDER BY created_at DESC LIMIT 1`, n).Scan(&id); err != nil {
		w.t.Fatalf("no agent card at issue %d: %v", n, err)
	}
	return id
}
