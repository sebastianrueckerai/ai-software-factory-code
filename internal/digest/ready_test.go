package digest_test

import (
	"context"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

type fakeCounts struct {
	admitted, queue int
	err             error
}

func (f fakeCounts) CountAdmitted(context.Context, string) (int, error) { return f.admitted, f.err }
func (f fakeCounts) CountQueue(context.Context, string) (int, error)    { return f.queue, f.err }

func readyTree() policy.Tree {
	return policy.Tree{Projects: map[string]policy.ProjectConfig{
		"p": {Repository: "o/r", WorkInProgress: 2, QueueCap: 3}}}
}

func TestFileRefusal(t *testing.T) {
	ctx := context.Background()
	tree := readyTree()
	got := factoryd.FileRefusal(ctx, fakeCounts{queue: 3}, tree, "o/r", "t-new", "Title", "body\n\nAcceptance:\n- TestA\n")
	if got != "card t-new: the queue holds 3 of its 3 cards; file it when one starts" {
		t.Errorf("at the cap: refusal %q, want the cap line", got)
	}
	if got := factoryd.FileRefusal(ctx, fakeCounts{queue: 2}, tree, "o/r", "t-new", "Title", "body\n\nAcceptance:\n- TestA\n"); got != "" {
		t.Errorf("under the cap: refusal %q, want none", got)
	}
	got = factoryd.FileRefusal(ctx, fakeCounts{queue: 0}, tree, "o/r", "t-new", "Title", "a body without criteria")
	if got != "card t-new: 0 acceptance tests, want 1 to 10" {
		t.Errorf("without criteria: refusal %q, want the acceptance line", got)
	}
}

// CountQueue counts the agent cards under the work bound that hold no admission stamp and
// have not ended. An admitted card, a finished one, a person's card and a roll count none.
func TestCountQueue(t *testing.T) {
	s := newStore(t)
	ctx := t.Context()
	for _, tt := range []struct {
		id, status, kind, track, source string
		admitted                        bool
	}{
		{"t-queued-1", "queued", "agent", "direct", "webhook", false},
		{"t-queued-2", "queued", "agent", "plan", "webhook", false},
		{"t-admitted", "queued", "agent", "direct", "webhook", true},
		{"t-running", "running", "agent", "direct", "webhook", true},
		{"t-waiting-human", "waiting-human", "agent", "direct", "webhook", true},
		{"t-done", "done", "agent", "direct", "webhook", true},
		{"t-human", "waiting-human", "human", "", "webhook", false},
		{"t-roll", "queued", "agent", "direct", kernel.SourceRoll, false},
	} {
		if err := s.InsertTask(ctx, kernel.Task{ID: tt.id, Repository: "o/r", Kind: tt.kind, Track: tt.track, Source: tt.source, Status: tt.status, Objective: "b"}, ""); err != nil {
			t.Fatal(err)
		}
		if tt.admitted {
			if err := s.SetAdmitted(ctx, tt.id); err != nil {
				t.Fatal(err)
			}
		}
	}
	n, err := s.CountQueue(ctx, "o/r")
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Errorf("CountQueue = %d, want 2: the unadmitted queued cards", n)
	}
	if n, err := s.CountQueue(ctx, "o/other"); err != nil || n != 0 {
		t.Errorf("CountQueue(other) = %d, %v, want 0, nil", n, err)
	}
}
