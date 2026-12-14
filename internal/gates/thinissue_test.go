package gates_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// TestTheThinIssueCheckAsksOnceAndAnswersFromItsRecord: the check asks the card's author once
// when the issue is thin, the record holds it, and the second check answers from the record
// with no second call of the label model.
func TestTheThinIssueCheckAsksOnceAndAnswersFromItsRecord(t *testing.T) {
	r := g7LabelRig(t, policy.PurposeThinIssue)
	if err := r.objects.Put(t.Context(), "sessions/"+r.task+"/timeline.jsonl", nil); err != nil {
		t.Fatal(err)
	}
	r.gateway.label(`{"choice":"true","p":0.95}`)
	ask, err := run[string](t, r, factoryd.ActivityThinIssue, r.task)
	if err != nil || ask == "" {
		t.Fatalf("ask = %q, %v; want the thin issue's ask", ask, err)
	}
	if step := r.timelineStep(factoryd.StepThinIssue); step["thin"] != true {
		t.Fatalf("thin_issue step = %v, want thin on record", step)
	}
	again, err := run[string](t, r, factoryd.ActivityThinIssue, r.task)
	if err != nil || again != ask {
		t.Fatalf("second ask = %q, %v; want the record's ask %q", again, err, ask)
	}
	if calls := r.gateway.labelCalls(); len(calls) != 1 {
		t.Fatalf("%d label calls, want the record to answer the second check without one", len(calls))
	}
}

// TestAThinIssueThatIsNoThinIssueRunsAsFiledAndABrokenOneFilesTheRepair: the label's no
// asks nothing, and a check whose answer is no yes or no lets the card run as filed and
// files the step's repair card for a human.
func TestAThinIssueThatIsNoThinIssueRunsAsFiledAndABrokenOneFilesTheRepair(t *testing.T) {
	t.Run("the label's no", func(t *testing.T) {
		r := g7LabelRig(t, policy.PurposeThinIssue)
		if err := r.objects.Put(t.Context(), "sessions/"+r.task+"/timeline.jsonl", nil); err != nil {
			t.Fatal(err)
		}
		r.gateway.label(`{"choice":"false","p":0.95}`)
		ask, err := run[string](t, r, factoryd.ActivityThinIssue, r.task)
		if err != nil || ask != "" {
			t.Fatalf("ask = %q, %v; want none: the issue runs as filed", ask, err)
		}
		if step := r.timelineStep(factoryd.StepThinIssue); step["thin"] != false {
			t.Fatalf("thin_issue step = %v, want thin off record", step)
		}
	})
	t.Run("no answer of its shape", func(t *testing.T) {
		r := g7LabelRig(t, policy.PurposeThinIssue)
		if err := r.objects.Put(t.Context(), "sessions/"+r.task+"/timeline.jsonl", nil); err != nil {
			t.Fatal(err)
		}
		// the label is below its bound, and the chat model answers in prose on every rung
		r.gateway.label(`{"choice":"true","p":0.6}`)
		r.gateway.reply(reply{content: "it is thin"}, reply{content: "it is thin"}, reply{content: "it is thin"})
		ask, err := run[string](t, r, factoryd.ActivityThinIssue, r.task)
		if err != nil || ask != "" {
			t.Fatalf("ask = %q, %v; want none: the card runs as filed", ask, err)
		}
		step := r.timelineStep(factoryd.StepThinIssue)
		if step["thin"] != false || !strings.Contains(fmt.Sprint(step["reason"]), "a human card asks for the step's repair") {
			t.Fatalf("thin_issue step = %v, want the repair named on the reason", step)
		}
		rows, err := r.pg.DB().QueryContext(t.Context(), `SELECT id FROM tasks WHERE source = $1`, kernel.SourceAnswerRepair)
		if err != nil {
			t.Fatal(err)
		}
		var repairs []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			repairs = append(repairs, id)
		}
		rows.Close()
		if len(repairs) != 1 {
			t.Fatalf("repairs %v, want the step's one repair card", repairs)
		}
	})
}
