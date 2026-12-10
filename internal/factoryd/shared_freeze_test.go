package factoryd

import (
	"context"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// monthPolicy is a policy.yaml whose month_eur is on line 7.
const monthPolicy = "# yaml-language-server: $schema=schema/policy.schema.json\nversion: 1\n\nbudget:\n  task_default_eur: 2\n  day_eur: 20\n  month_eur: 50\n"

func monthAlarm(t *testing.T, store *fakeStore, monthEUR float64) (*MonthAlarm, *alertForgejo) {
	forgejo, fj := infraForgejo(t, map[string][]byte{"policy.yaml": []byte(monthPolicy)})
	repo := Repo{Owner: "sf", Name: "ai-software-factory-infra"}
	return &MonthAlarm{Store: store, Forgejo: forgejo, Repo: repo, Dir: "factory",
		Config: &ForgejoConfig{Forgejo: forgejo, Token: "cfg-tok", Repo: repo, Branch: "main", Dir: "factory"},
		Current: func() policy.Version {
			return policy.Version{ID: 4, Commit: "c9", Tree: policy.Tree{Document: policy.Document{Budget: policy.Budget{MonthEUR: monthEUR}}}}
		}}, fj
}

// withdrawnRows are the question_withdrawn rows of card id.
func withdrawnRows(store *fakeStore, id string) []Event {
	var out []Event
	for _, e := range store.events {
		if e.Kind == EventQuestionWithdrawn && e.TaskID == id {
			out = append(out, e)
		}
	}
	return out
}

// requireWithdrawn fails unless card id's one question_withdrawn row, by
// the factory, carries reason and the moments said, and the live ask it
// names ended withdrawn with that reason.
func requireWithdrawn(t *testing.T, store *fakeStore, id, reason string, said Moments) {
	t.Helper()
	rows := withdrawnRows(store, id)
	if len(rows) != 1 {
		t.Fatalf("card %s has %d question_withdrawn rows, want 1: %+v", id, len(rows), rows)
	}
	row := rows[0]
	if row.Actor != FactoryDecider || row.Via != ViaFactoryd || row.Detail["reason"] != reason {
		t.Fatalf("withdrawn row = %+v, want the factory's with reason %q", row, reason)
	}
	got := MomentsOf(row.Detail)
	if len(got) != len(said) {
		t.Fatalf("row moments = %+v, want %+v", got, said)
	}
	for i := range said {
		if !got[i].At.Equal(said[i].At) || got[i].Layout != said[i].Layout {
			t.Fatalf("row moments = %+v, want %+v", got, said)
		}
	}
	caseID, _ := toInt(row.Detail["case_id"])
	c, err := store.CaseByID(context.Background(), int64(caseID))
	if err != nil || c.TaskID != id || c.Status != CaseWithdrawn || c.Resolution == nil || c.Resolution.Reason != reason {
		t.Fatalf("the row's case = %+v (%v), want card %s's, withdrawn with %q", c, err, id, reason)
	}
}
