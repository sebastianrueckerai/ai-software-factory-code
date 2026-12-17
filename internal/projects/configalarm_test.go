package projects_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/projects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
)

// policyRefuseInserts makes every insert into table that when selects fail
// until the returned function lifts it, as a store that is down would.
func policyRefuseInserts(t *testing.T, rig *policyRig, table, when string) (lift func()) {
	t.Helper()
	ctx := context.Background()
	for _, q := range []string{
		`CREATE OR REPLACE FUNCTION policy_refuse() RETURNS trigger AS $$ BEGIN RAISE EXCEPTION 'the store is down'; END $$ LANGUAGE plpgsql`,
		fmt.Sprintf(`CREATE TRIGGER policy_refuse BEFORE INSERT ON %s FOR EACH ROW WHEN (%s) EXECUTE FUNCTION policy_refuse()`, table, when),
	} {
		if _, err := rig.store.DB().ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	lifted := false
	lift = func() {
		if !lifted {
			lifted = true
			if _, err := rig.store.DB().ExecContext(ctx, `DROP TRIGGER policy_refuse ON `+table); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Cleanup(lift)
	return lift
}

func policyAlarm(rig *policyRig) *projects.ConfigAlarm {
	return &projects.ConfigAlarm{Store: rig.store, Forgejo: rig.fj, Repo: kernel.Repo{Owner: "sf", Name: "ai-software-factory-infra"}, Dir: "factory"}
}

// policyConfigCard is the one open card of a refused commit.
func policyConfigCard(t *testing.T, rig *policyRig) kernel.Task {
	t.Helper()
	cards, err := rig.store.ListTasksByStatus(context.Background(), "waiting-agent")
	if err != nil || len(cards) != 1 {
		t.Fatalf("waiting-agent cards = %+v, %v, want one", cards, err)
	}
	return cards[0]
}

func TestARefusedCommitFilesOneCardAndOneAlertHoweverOftenItIsRaisedAndTheNextValidCommitClosesBoth(t *testing.T) {
	ctx := context.Background()
	rig := newPolicyRig(t)
	m, reader := policyMetrics(t)
	alarm := policyAlarm(rig)
	alarm.Metrics = m
	commit := "c9c9c9c9c9c9c9c9"
	reason := errors.New("processes/maintenance.yaml: stages.policy: on_findings \"maybe\", want one of [agent human fail]")
	current := policy.Version{ID: 12, Commit: "c8c8c8c8c8c8"}

	lift := policyRefuseInserts(t, rig, "events", "NEW.kind = 'question_asked'")
	if err := alarm.Raise(ctx, commit, reason, current, true); err == nil {
		t.Fatal("a failed filing raised nothing")
	}
	lift()
	for range 2 {
		if err := alarm.Raise(ctx, commit, reason, current, true); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range rig.forge.Requests() {
		if q.Method != "GET" {
			t.Errorf("forgejo saw %s %s, want no issue before the card's face", q.Method, q.Path)
		}
	}
	task := policyConfigCard(t, rig)
	if !strings.Contains(task.Objective, "on_findings \"maybe\"") {
		t.Errorf("the card does not carry the refusal:\n%s", task.Objective)
	}
	if task.Kind != "human" || task.Repository != "sf/ai-software-factory-infra" || task.IssueNumber != 0 ||
		task.Source != kernel.SourceConfig || task.SHA != commit || len(task.RequiredCapabilities) != 0 {
		t.Fatalf("task = %+v", task)
	}
	a, ok, err := rig.store.AlertByFingerprint(ctx, alerts.AlertConfigRejected, commit)
	rows, _ := rig.store.Alerts(ctx, 10)
	if err != nil || !ok || a.TaskID != task.ID || a.Verdict != "" || a.Detail["issue"] != float64(0) || a.Detail["current"] != float64(12) || len(rows) != 1 {
		t.Fatalf("alert = %+v, %v, %v (%d rows), want one open row on the task", a, ok, err, len(rows))
	}

	if err := alarm.Resolve(ctx, policy.Version{ID: 13, Commit: "cacacacacaca"}); err != nil {
		t.Fatal(err)
	}
	want := map[string]float64{"attempts=0,merge_rule=human,model_alias=none,process=none,project=sf/ai-software-factory-infra,state=done,track=none": 1}
	if got := policySums(t, reader, "factory.task.outcome"); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("outcomes = %v, want %v", got, want)
	}
	events, err := rig.store.IntakeEvents(ctx, task.ID)
	if err != nil || len(events) != 1 || events[0].Kind != factoryd.IntakeFactoryClosed || events[0].CommentID != 0 {
		t.Fatalf("records = %+v, %v; want the card's close recorded alone", events, err)
	}
	for _, q := range rig.forge.Requests() {
		if q.Method != "GET" {
			t.Errorf("forgejo saw %s %s, want no close and no comment", q.Method, q.Path)
		}
	}
	got, ok, err := rig.store.Task(ctx, task.ID)
	if err != nil || !ok || got.Status != "done" || got.FinishedAt == nil {
		t.Fatalf("task after the fix = %+v, %v, %v, want done", got, ok, err)
	}
	a, _, _ = rig.store.AlertByFingerprint(ctx, alerts.AlertConfigRejected, commit)
	if a.Verdict != alerts.VerdictReal || a.ResolvedBy != "factoryd" || a.Detail["fixed_by"] != "cacacacacaca" {
		t.Fatalf("alert after the fix = %+v", a)
	}

	if err := alarm.Resolve(ctx, policy.Version{ID: 14, Commit: "cbcb"}); err != nil {
		t.Fatal(err)
	}
	if events, _ := rig.store.IntakeEvents(ctx, task.ID); len(events) != 1 {
		t.Fatalf("second resolve recorded %+v, want nothing new", events)
	}
}
