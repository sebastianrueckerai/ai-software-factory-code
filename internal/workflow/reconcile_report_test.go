package workflow_test

import (
	"context"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

func reportCard(t *testing.T, g *workflowWorld) {
	t.Helper()
	g.task(kernel.Task{ID: "t-rep", Kind: "agent", Repository: "sf/app", Parent: cardID,
		Source: kernel.SourceScreening, Track: policy.TrackDirect, Status: "queued"})
}

// A report card's run restarted after the console answered its stops gets
// the answers back from Reconcile: each resolved case gives its note
// tagged with the stop's question and the day, oldest first; a resolution
// with a comment, a withdrawal and an open case give none.
func TestReconcileRebuildsAReportCardsAnswers(t *testing.T) {
	g := newCardWorld(t, nil)
	reportCard(t, g)
	ctx := context.Background()
	stop := "The gate supervisor stopped RunReport (attempt 1) past its bound of 10m0s: the session made no call"
	open := func(at string, action string, reason string, args map[string]any) factoryd.Case {
		c, _, err := g.pg.OpenCase(ctx, factoryd.Case{TaskID: "t-rep", Kind: factoryd.CaseGateStop,
			Facts: map[string]any{"reason": stop + "\nRecommendation: run it again"}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := g.pg.AppendCaseStep(ctx, factoryd.CaseStep{CaseID: c.ID, Rung: 2, Found: "the rung answered"}); err != nil {
			t.Fatal(err)
		}
		if err := g.pg.ToHuman(ctx, c.ID); err != nil {
			t.Fatal(err)
		}
		if action != "" {
			if err := g.pg.ResolveCase(ctx, c.ID, factoryd.CaseResolution{By: "sebastian", Rung: 3, Action: action, Reason: reason, Args: args}, nil, nil, nil); err != nil {
				t.Fatal(err)
			}
		}
		return c
	}
	open("first", factoryd.ActContinue, " size it from the handler alone ", nil)
	open("second", factoryd.ActContinue, "on the issue", map[string]any{"comment": 900})
	open("third", factoryd.ActWithdraw, "withdrawn by sebastian", nil)
	open("fourth", factoryd.ActContinue, "then the router", nil)
	open("open", "", "", nil)
	var st factoryd.RunState
	actOut(t, g.actEnv(), factoryd.ActivityReconcile, &st, "t-rep")
	if !st.Report {
		t.Fatalf("report card state = %+v, want the report", st)
	}
	if len(st.Answers) != 2 || !strings.Contains(st.Answers[0], "size it from the handler alone") || !strings.Contains(st.Answers[1], "then the router") {
		t.Fatalf("answers = %q, want the two continues, oldest first, each tagged with the stop and the day", st.Answers)
	}
	if !strings.Contains(st.Answers[0], "sebastian (") {
		t.Fatalf("the answer carries no author and day: %q", st.Answers[0])
	}
}
