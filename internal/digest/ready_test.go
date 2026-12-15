package digest_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A card is filed only with acceptance criteria and only while the project's
// queue holds fewer than its cap. The queue counts the agent cards no
// admission took and that have not ended: an admitted card, a finished one,
// a human's card, a roll and another project's card count none.
func TestAFilingIsRefusedWithoutAcceptanceOrAtTheQueueCap(t *testing.T) {
	s := factorydtest.Store(t, "digest")
	ctx := t.Context()
	tree := policy.Tree{Projects: map[string]policy.ProjectConfig{"p": {Repository: "o/r", WorkInProgress: 2, QueueCap: 3}}}
	const body = "body\n\nAcceptance:\n- TestA\n"
	for _, tt := range []struct {
		id, repository, status, kind, source string
		admitted                             bool
	}{
		{"t-queued-1", "o/r", "queued", "agent", "webhook", false},
		{"t-queued-2", "o/r", "queued", "agent", "webhook", false},
		{"t-admitted", "o/r", "queued", "agent", "webhook", true},
		{"t-running", "o/r", "running", "agent", "webhook", true},
		{"t-done", "o/r", "done", "agent", "webhook", true},
		{"t-human", "o/r", "waiting-human", "human", "webhook", false},
		{"t-roll", "o/r", "queued", "agent", kernel.SourceRoll, false},
		{"t-other", "o/other", "queued", "agent", "webhook", false},
	} {
		if err := s.InsertTask(ctx, kernel.Task{ID: tt.id, Repository: tt.repository, Kind: tt.kind, Track: "direct", Source: tt.source, Status: tt.status, Objective: "b"}, ""); err != nil {
			t.Fatal(err)
		}
		if tt.admitted {
			if err := s.SetAdmitted(ctx, tt.id); err != nil {
				t.Fatal(err)
			}
		}
	}
	if got := factoryd.FileRefusal(ctx, s, tree, "o/r", "t-new", "Title", body); got != "" {
		t.Fatalf("two queued of three: refusal %q, want none", got)
	}
	if got := factoryd.FileRefusal(ctx, s, tree, "o/r", "t-new", "Title", "a body without criteria"); got == "" {
		t.Fatal("a card without acceptance criteria was not refused")
	}
	if err := s.InsertTask(ctx, kernel.Task{ID: "t-queued-3", Repository: "o/r", Kind: "agent", Track: "plan", Source: "webhook", Status: "queued", Objective: "b"}, ""); err != nil {
		t.Fatal(err)
	}
	if got := factoryd.FileRefusal(ctx, s, tree, "o/r", "t-new", "Title", body); got == "" {
		t.Fatal("three queued of three: no refusal")
	}
}
