package ladder_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// diesAt is a store whose first event row of kind is never written, as for an
// attempt that died before it.
type diesAt struct {
	*factoryd.PGStore
	kind string
	died bool
}

func (s *diesAt) Record(ctx context.Context, e kernel.Event) (int64, error) {
	if e.Kind == s.kind && !s.died {
		s.died = true
		return 0, errors.New("the attempt died")
	}
	return s.PGStore.Record(ctx, e)
}

const timelineKey = "sessions/t-run/timeline.jsonl"

// linesOf are the lines of step on t-run's timeline.
func (w *world) linesOf(step string) []map[string]any {
	w.t.Helper()
	b, err := w.obj.Get(w.t.Context(), timelineKey)
	if err != nil {
		w.t.Fatal(err)
	}
	var out []map[string]any
	for line := range bytes.SplitSeq(bytes.TrimSpace(b), []byte("\n")) {
		var m map[string]any
		if len(line) == 0 {
			continue
		}
		if err := json.Unmarshal(line, &m); err != nil {
			w.t.Fatal(err)
		}
		if m["step"] == step {
			out = append(out, m)
		}
	}
	return out
}

// askingCard is running card t-run on a new issue, and its trip on the agent's
// request for information with two choices, by attempt.
func askingCard(t *testing.T) (*world, int64, func(n int32) (cases.TripOutcome, error)) {
	w := newWorld(t)
	w.repo()
	issue := w.fj.AddIssue(demoRepo, "alice", "the card", "").Number
	w.task("t-run", "running", func(k *kernel.Task) { k.IssueNumber = issue })
	in := cases.Stop{Reason: "the agent asked for information", Kind: casekinds.CaseAgentRequestInfo}.Input()
	in.TaskID, in.Choices = "t-run", []string{"the newer", "the older"}
	return w, issue, func(n int32) (cases.TripOutcome, error) {
		return w.r.OpenTrip(t.Context(), in, factoryd.TripAttempt{ID: "run/1", N: n})
	}
}

// An attempt that died between its question's comment and the question's row
// is followed by one that takes that comment: one comment, one row that names it.
func TestAnAskThatDiedAfterItsCommentPostsNoSecondOne(t *testing.T) {
	w, issue, trip := askingCard(t)
	w.r = w.build(&diesAt{PGStore: w.pg, kind: kernel.EventQuestionAsked}, w.kube)
	if _, err := trip(1); err == nil {
		t.Fatal("the first attempt ended well, want it dead before the row")
	}
	posted := w.fj.Issue(demoRepo, issue).Comments
	if len(posted) != 1 || len(w.eventRows(kernel.EventQuestionAsked)) != 0 {
		t.Fatalf("%d comments after the dead attempt, want its one and no row", len(posted))
	}
	out, err := trip(2)
	rows := w.eventRows(kernel.EventQuestionAsked)
	if n := len(w.fj.Issue(demoRepo, issue).Comments); err != nil || n != 1 || out.Comment != posted[0].ID || len(rows) != 1 || rows[0]["comment"] != float64(posted[0].ID) {
		t.Errorf("the second attempt = %+v (%v), %d comments, rows %v; want comment %d alone, named by one row", out, err, n, rows, posted[0].ID)
	}
}

// An attempt that died after the card's move, before the escalated line, is
// followed by one that writes the line as the first would have, once.
func TestAnAskThatDiedAfterTheMoveWritesItsEscalatedLine(t *testing.T) {
	w, _, trip := askingCard(t)
	first, err := trip(1)
	if err != nil {
		t.Fatal(err)
	}
	want := w.linesOf("escalated")
	if len(want) != 1 || want[0]["comment"] != float64(first.Comment) || want[0]["reason"] != "the agent asked for information" {
		t.Fatalf("the first attempt's lines %v, want one with its comment %d and its reason", want, first.Comment)
	}
	if err := w.obj.Put(t.Context(), timelineKey, nil); err != nil {
		t.Fatal(err)
	}
	for n := int32(2); n < 4; n++ {
		if _, err := trip(n); err != nil {
			t.Fatal(err)
		}
		got := w.linesOf("escalated")
		if len(got) != 1 || got[0]["comment"] != float64(first.Comment) || got[0]["reason"] != want[0]["reason"] || got[0]["case"] != float64(first.CaseID) {
			t.Fatalf("attempt %d: lines %v, want the first's %v alone", n, got, want)
		}
		if c, _ := got[0]["choices"].([]any); !slices.Equal(c, []any{"the newer", "the older"}) {
			t.Errorf("attempt %d: choices %v, want the two asked", n, c)
		}
	}
}

// A withdrawal that runs again adds nothing: after a lost answer it reads its
// row, and after a death before the row it takes the comment it posted.
func TestAWithdrawalThatRunsTwicePostsAndRecordsOnce(t *testing.T) {
	for name, dies := range map[string]string{"a lost answer": "", "a death before the row": kernel.EventQuestionWithdrawn} {
		t.Run(name, func(t *testing.T) {
			w, issue, trip := askingCard(t)
			ask, err := trip(1)
			if err != nil {
				t.Fatal(err)
			}
			w.r = w.build(&diesAt{PGStore: w.pg, kind: dies}, w.kube)
			withdraw := func() (int64, error) {
				return w.r.WithdrawQuestion(t.Context(), "t-run", "", ask.Comment, "the checks ended", ask.CaseID)
			}
			if _, err := withdraw(); (err != nil) != (dies != "") {
				t.Fatalf("the first run = %v", err)
			}
			id, err := withdraw()
			if err != nil {
				t.Fatal(err)
			}
			said, rows, lines := w.fj.Issue(demoRepo, issue).Comments, w.eventRows(kernel.EventQuestionWithdrawn), w.linesOf("question_withdrawn")
			if len(said) != 2 || id != said[1].ID || len(rows) != 1 || rows[0]["withdrawal"] != float64(id) || len(lines) != 1 {
				t.Errorf("comment %d of %d, rows %v, %d lines; want the ask's comment and one withdrawal, one row and one line", id, len(said), rows, len(lines))
			}
			if got := w.taskNow("t-run").Status; got != "in-review" || w.caseByID(ask.CaseID).Status != cases.CaseWithdrawn {
				t.Errorf("card %s, case %s; want in-review and withdrawn", got, w.caseByID(ask.CaseID).Status)
			}
		})
	}
}
