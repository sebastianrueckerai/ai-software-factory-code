package intake_test

import (
	"context"
	"maps"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// alertsInsert inserts a, failing the test on an error.
func alertsInsert(t *testing.T, s *factoryd.PGStore, a factoryd.Alert) int64 {
	t.Helper()
	id, err := s.InsertAlert(context.Background(), a)
	if err != nil {
		t.Fatalf("insert %+v: %v", a, err)
	}
	return id
}

// alertsByID is every alerts row by its id.
func alertsByID(t *testing.T, s *factoryd.PGStore) map[int64]factoryd.Alert {
	t.Helper()
	rows, err := s.Alerts(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	out := map[int64]factoryd.Alert{}
	for _, a := range rows {
		out[a.ID] = a
	}
	return out
}

// One open screening alert per task and one month_cap row per month and
// percent: a second insert writes nothing and answers 0; once the
// screening row is judged, the task may get a new one.
func TestAnAlertTheIndexAlreadyHoldsIsNotWrittenTwice(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t, "projectalerts")
	screening := factoryd.Alert{Kind: factoryd.AlertScreening, Source: "suspect", TaskID: "t1"}
	if alertsInsert(t, s, screening) == 0 {
		t.Fatal("the first screening alert got no id")
	}
	if id := alertsInsert(t, s, screening); id != 0 {
		t.Fatalf("a second open screening alert = %d, want 0", id)
	}
	if err := s.JudgeTaskAlerts(ctx, "t1", factoryd.AlertScreening, factoryd.VerdictReal, "human"); err != nil {
		t.Fatal(err)
	}
	if alertsInsert(t, s, screening) == 0 {
		t.Fatal("a screening alert after the judged one got no id")
	}
	month := factoryd.Alert{Kind: factoryd.AlertMonthCap, Source: "80", Fingerprint: "2026-11/80", Verdict: factoryd.VerdictReal, ResolvedBy: "factoryd"}
	if alertsInsert(t, s, month) == 0 {
		t.Fatal("the month's 80 % alert got no id")
	}
	if id := alertsInsert(t, s, month); id != 0 {
		t.Fatalf("a second 80 %% alert of the month = %d, want 0", id)
	}
	if n := len(alertsByID(t, s)); n != 3 {
		t.Fatalf("rows = %d, want 3", n)
	}
}

// JudgeTaskAlerts judges the task's open rows of the kind, JudgeOpenTaskAlerts
// every open row of the task; neither touches a judged row or another
// task's. A screening alert a human judged noise let its task run.
func TestAVerdictJudgesOnlyTheOpenRowsItNames(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t, "projectalerts")
	open := alertsInsert(t, s, factoryd.Alert{Kind: factoryd.AlertSigNoz, Source: "a", Fingerprint: "fp1", TaskID: "t1"})
	judged := alertsInsert(t, s, factoryd.Alert{Kind: factoryd.AlertSigNoz, Source: "a", Fingerprint: "fp2", TaskID: "t1",
		Verdict: factoryd.VerdictNoise, ResolvedBy: "factoryd"})
	ask := alertsInsert(t, s, factoryd.Alert{Kind: factoryd.AlertInfoRequest, Source: "agent", TaskID: "t1"})
	other := alertsInsert(t, s, factoryd.Alert{Kind: factoryd.AlertSigNoz, Source: "a", Fingerprint: "fp3", TaskID: "t2"})
	verdicts := func() map[int64]string {
		out := map[int64]string{}
		for id, a := range alertsByID(t, s) {
			out[id] = a.Verdict + "/" + a.ResolvedBy
		}
		return out
	}
	if err := s.JudgeTaskAlerts(ctx, "t1", factoryd.AlertSigNoz, factoryd.VerdictReal, "sebastian"); err != nil {
		t.Fatal(err)
	}
	if got, want := verdicts(), map[int64]string{open: "real/sebastian", judged: "noise/factoryd", ask: "/", other: "/"}; !maps.Equal(got, want) {
		t.Fatalf("after JudgeTaskAlerts = %v, want %v", got, want)
	}
	if err := s.JudgeOpenTaskAlerts(ctx, "t1", factoryd.VerdictUnjudged, kernel.FactoryDecider); err != nil {
		t.Fatal(err)
	}
	if got, want := verdicts(), map[int64]string{open: "real/sebastian", judged: "noise/factoryd", ask: "unjudged/" + kernel.FactoryDecider, other: "/"}; !maps.Equal(got, want) {
		t.Fatalf("after JudgeOpenTaskAlerts = %v, want %v", got, want)
	}
	if a := alertsByID(t, s)[ask]; a.ResolvedAt == nil {
		t.Fatal("a judged row has no resolved_at")
	}

	alertsInsert(t, s, factoryd.Alert{Kind: factoryd.AlertScreening, Source: "suspect", TaskID: "t-run"})
	alertsInsert(t, s, factoryd.Alert{Kind: factoryd.AlertScreening, Source: "suspect", TaskID: "t-stop"})
	alertsInsert(t, s, factoryd.Alert{Kind: factoryd.AlertScreening, Source: "suspect", TaskID: "t-wait"})
	alertsInsert(t, s, factoryd.Alert{Kind: factoryd.AlertSigNoz, Source: "a", Fingerprint: "fp4", TaskID: "t-other", Verdict: factoryd.VerdictNoise, ResolvedBy: "x"})
	if err := s.JudgeTaskAlerts(ctx, "t-run", factoryd.AlertScreening, factoryd.VerdictNoise, "human"); err != nil {
		t.Fatal(err)
	}
	if err := s.JudgeTaskAlerts(ctx, "t-stop", factoryd.AlertScreening, factoryd.VerdictReal, "human"); err != nil {
		t.Fatal(err)
	}
	for task, want := range map[string]bool{"t-run": true, "t-stop": false, "t-wait": false, "t-other": false, "t-none": false} {
		if let, err := s.ScreeningLetRun(ctx, task); err != nil || let != want {
			t.Errorf("ScreeningLetRun(%s) = %v, %v; want %v", task, let, err, want)
		}
	}
}
