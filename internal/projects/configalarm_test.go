package projects_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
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

func policyAlarm(rig *policyRig) *factoryd.ConfigAlarm {
	return &factoryd.ConfigAlarm{Store: rig.store, Forgejo: rig.fj, Repo: kernel.Repo{Owner: "sf", Name: "ai-software-factory-infra"}, Dir: "factory"}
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
	for _, want := range []string{"Fix the rejected configuration in factory/ and push\n\n", "The commit c9c9c9c9c9 of factory/ was rejected. ",
		"https://git.example/sf/ai-software-factory-infra/src/commit/c9c9c9c9c9c9c9c9/factory", "Version 12 (commit c8c8c8c8c8c8) stays current.", "on_findings \"maybe\""} {
		if !strings.Contains(task.Objective, want) {
			t.Errorf("the card lacks %q:\n%s", want, task.Objective)
		}
	}
	if task.Kind != "human" || task.Repository != "sf/ai-software-factory-infra" || task.IssueNumber != 0 ||
		task.Source != factoryd.SourceConfig || task.SHA != commit || len(task.RequiredCapabilities) != 0 {
		t.Fatalf("task = %+v", task)
	}
	a, ok, err := rig.store.AlertByFingerprint(ctx, factoryd.AlertConfigRejected, commit)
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
	if err != nil || len(events) != 1 || events[0].Kind != factoryd.IntakeFactoryClosed || events[0].CommentID != 0 ||
		events[0].Body != "The factory loaded commit cacacac as version 13, so this rejection is resolved." {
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
	a, _, _ = rig.store.AlertByFingerprint(ctx, factoryd.AlertConfigRejected, commit)
	if a.Verdict != factoryd.VerdictReal || a.ResolvedBy != "factoryd" || a.Detail["fixed_by"] != "cacacacacaca" {
		t.Fatalf("alert after the fix = %+v", a)
	}

	if err := alarm.Resolve(ctx, policy.Version{ID: 14, Commit: "cbcb"}); err != nil {
		t.Fatal(err)
	}
	if events, _ := rig.store.IntakeEvents(ctx, task.ID); len(events) != 1 {
		t.Fatalf("second resolve recorded %+v, want nothing new", events)
	}
}

func TestAFailedCloseLeavesTheCardWaitingWithItsAlertJudgedRealAlready(t *testing.T) {
	ctx := context.Background()
	rig := newPolicyRig(t)
	alarm := policyAlarm(rig)
	if err := alarm.Raise(ctx, "d1d1d1d1d1d1", errors.New("bad"), policy.Version{ID: 5, Commit: "d0d0"}, true); err != nil {
		t.Fatal(err)
	}
	task := policyConfigCard(t, rig)

	lift := policyRefuseInserts(t, rig, "intake_events", "true")
	if err := alarm.Resolve(ctx, policy.Version{ID: 6, Commit: "d2d2"}); err == nil {
		t.Fatal("a failed close resolved")
	}
	lift()
	if got, _, _ := rig.store.Task(ctx, task.ID); got.Status != "waiting-agent" {
		t.Fatalf("task after the failed close = %q, want waiting-agent", got.Status)
	}
	a, _, _ := rig.store.AlertByFingerprint(ctx, factoryd.AlertConfigRejected, "d1d1d1d1d1d1")
	if a.Verdict != factoryd.VerdictReal || a.Detail["fixed_by"] != "d2d2" {
		t.Fatalf("alert after the failed close = %+v, want real, fixed_by d2d2", a)
	}

	if err := alarm.Resolve(ctx, policy.Version{ID: 7, Commit: "d3d3"}); err != nil {
		t.Fatal(err)
	}
	a, _, _ = rig.store.AlertByFingerprint(ctx, factoryd.AlertConfigRejected, "d1d1d1d1d1d1")
	events, _ := rig.store.IntakeEvents(ctx, task.ID)
	if len(events) != 1 || a.Detail["fixed_by"] != "d2d2" {
		t.Fatalf("after the retry: alert %+v, records %+v; want the first judgment kept and the card's close recorded", a, events)
	}
	if got, _, _ := rig.store.Task(ctx, task.ID); got.Status != "done" {
		t.Fatalf("task after the retry = %q, want done", got.Status)
	}
}

func TestTheNextCommitThatLoadsWithdrawsTheCardsLiveAskFirst(t *testing.T) {
	ctx := context.Background()
	rig := newPolicyRig(t)
	alarm := policyAlarm(rig)
	objs := objectstest.New(t)
	alarm.Timeline = &factoryd.Timeline{Objects: &objects.S3{Endpoint: objs.URL, Region: objs.Region, Bucket: objs.Bucket, AccessKey: objs.AccessKey, SecretKey: objs.SecretKey},
		Store: rig.store, Events: rig.store}
	if err := alarm.Raise(ctx, "c9c9c9c9c9c9c9c9", errors.New("policy.yaml: version: want 1"), policy.Version{ID: 12, Commit: "c8c8c8c8c8c8"}, true); err != nil {
		t.Fatal(err)
	}
	task := policyConfigCard(t, rig)
	live, err := rig.store.NewestAskCase(ctx, task.ID)
	if err != nil || live.ID == 0 || live.Status != factoryd.CaseOpen {
		t.Fatalf("the card's ask case = %+v, %v, want a live one", live, err)
	}
	if err := alarm.Resolve(ctx, policy.Version{ID: 13, Commit: "cacacacacaca"}); err != nil {
		t.Fatal(err)
	}
	const reason = "the factory loaded commit cacacac as version 13, so this rejection is resolved"
	rows, err := rig.store.TaskEventsOfKind(ctx, task.ID, factoryd.EventQuestionWithdrawn, 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("card %s has %d question_withdrawn rows (%v), want 1: %+v", task.ID, len(rows), err, rows)
	}
	if row := rows[0]; row.Actor != factoryd.FactoryDecider || row.Via != factoryd.ViaFactoryd || row.Detail["reason"] != reason {
		t.Fatalf("withdrawn row = %+v, want the factory's with reason %q", row, reason)
	}
	c, err := rig.store.CaseByID(ctx, live.ID)
	if err != nil || c.TaskID != task.ID || c.Status != factoryd.CaseWithdrawn || c.Resolution == nil || c.Resolution.Reason != reason {
		t.Fatalf("the row's case = %+v (%v), want card %s's, withdrawn with %q", c, err, task.ID, reason)
	}
}

func TestAStreakOfFailedReadsIsAnAlertJudgedRealWithNoIssue(t *testing.T) {
	ctx := context.Background()
	rig := newPolicyRig(t)
	alarm := policyAlarm(rig)
	if err := alarm.ReadFailing(ctx, errors.New("GET branches/main: forgejo not found")); err != nil {
		t.Fatal(err)
	}
	rows, err := rig.store.Alerts(ctx, 10)
	if err != nil || len(rows) != 1 || rows[0].Kind != factoryd.AlertConfigRejected || rows[0].Source != "read" || rows[0].Verdict != factoryd.VerdictReal ||
		rows[0].ResolvedBy != "factoryd" || rows[0].Detail["error"] != "GET branches/main: forgejo not found" || rows[0].Detail["failed_reads"] != float64(10) {
		t.Fatalf("alerts = %+v, %v", rows, err)
	}
	for _, status := range []string{"waiting-agent", "waiting-human"} {
		if cards, _ := rig.store.ListTasksByStatus(ctx, status); len(cards) != 0 {
			t.Fatalf("%s cards = %+v, want none", status, cards)
		}
	}
}
