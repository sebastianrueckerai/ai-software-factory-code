package intake_test

import (
	"context"
	"errors"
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

// A row reads back as it was written: a machine's verdict closes it at
// once, a missing task, fingerprint or detail reads as none, and the
// newest rows come first.
func TestAnAlertRowReadsBackAsWrittenNewestFirst(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t, "projectalerts")
	bound := alertsInsert(t, s, factoryd.Alert{Kind: factoryd.AlertGateBound, Source: "review", TaskID: "t1", BoundS: 600})
	trip := alertsInsert(t, s, factoryd.Alert{Kind: factoryd.AlertSupervisorTrip, Source: "stall", TaskID: "t1",
		Verdict: factoryd.VerdictNoise, ResolvedBy: "checkin", Detail: map[string]any{"action": "continue"}})
	sig := alertsInsert(t, s, factoryd.Alert{Kind: factoryd.AlertSigNoz, Source: "demo 5xx rate", Fingerprint: "fp1",
		Detail: map[string]any{"namespace": "demo-prod"}})
	ask := alertsInsert(t, s, factoryd.Alert{Kind: factoryd.AlertInfoRequest, Source: "agent", TaskID: "t2"})
	if !(bound < trip && trip < sig && sig < ask) {
		t.Fatalf("ids %d, %d, %d, %d; want rising", bound, trip, sig, ask)
	}
	rows, err := s.Alerts(ctx, 3)
	if err != nil || len(rows) != 3 || rows[0].ID != ask || rows[1].ID != sig || rows[2].ID != trip {
		t.Fatalf("the newest 3 = %+v, %v; want ids %d, %d, %d", rows, err, ask, sig, trip)
	}
	all := alertsByID(t, s)
	if len(all) != 4 {
		t.Fatalf("rows = %d, want 4", len(all))
	}
	if a := all[bound]; a.Kind != factoryd.AlertGateBound || a.Source != "review" || a.TaskID != "t1" || a.BoundS != 600 ||
		a.Verdict != "" || a.ResolvedBy != "" || a.ResolvedAt != nil || a.Fingerprint != "" || a.RaisedAt.IsZero() || len(a.Detail) != 0 || a.Detail == nil {
		t.Fatalf("the open gate_bound row = %+v", a)
	}
	if a := all[trip]; a.Verdict != factoryd.VerdictNoise || a.ResolvedBy != "checkin" || a.ResolvedAt == nil || a.BoundS != 0 || a.Detail["action"] != "continue" {
		t.Fatalf("the judged trip = %+v", a)
	}
	if a := all[sig]; a.TaskID != "" || a.Fingerprint != "fp1" || a.Detail["namespace"] != "demo-prod" || a.ResolvedAt != nil {
		t.Fatalf("the SigNoz row = %+v", a)
	}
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

// NewestAlertRows takes each fingerprint's newest row of the kind, then
// keeps those whose detail names the namespace (every one for ""), oldest
// first; a row without a fingerprint is none of them.
func TestTheNewestRowOfEachFingerprintIsReadByNamespace(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t, "projectalerts")
	sig := func(fp, ns string) int64 {
		return alertsInsert(t, s, factoryd.Alert{Kind: factoryd.AlertSigNoz, Source: "a", Fingerprint: fp, Detail: map[string]any{"namespace": ns}})
	}
	sig("fp1", "demo-prod")
	moved := sig("fp4", "demo-prod")
	staging := sig("fp2", "demo-staging")
	prod := sig("fp1", "demo-prod")
	movedNow := sig("fp4", "demo-staging")
	alertsInsert(t, s, factoryd.Alert{Kind: factoryd.AlertSigNoz, Source: "a", Detail: map[string]any{"namespace": "demo-prod"}})
	alertsInsert(t, s, factoryd.Alert{Kind: factoryd.AlertConfigRejected, Source: "c", Fingerprint: "fp9", Detail: map[string]any{"namespace": "demo-prod"}})
	ids := func(ns string) []int64 {
		t.Helper()
		rows, err := s.NewestAlertRows(ctx, factoryd.AlertSigNoz, ns)
		if err != nil {
			t.Fatal(err)
		}
		var out []int64
		for _, a := range rows {
			out = append(out, a.ID)
		}
		return out
	}
	if got := ids("demo-prod"); len(got) != 1 || got[0] != prod {
		t.Fatalf("demo-prod = %v, want [%d] (fp4's newest row is staging's, not %d)", got, prod, moved)
	}
	if got := ids(""); len(got) != 3 || got[0] != staging || got[1] != prod || got[2] != movedNow {
		t.Fatalf("every namespace = %v, want [%d %d %d]", got, staging, prod, movedNow)
	}
	if got := ids("factory"); len(got) != 0 {
		t.Fatalf("a namespace with no alert = %v", got)
	}
}

// AlertByFingerprint and AlertByTask find the newest row of the kind; a
// row of another kind, or none, is not found.
func TestAnAlertIsFoundByItsFingerprintAndByItsTask(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t, "projectalerts")
	alertsInsert(t, s, factoryd.Alert{Kind: factoryd.AlertSigNoz, Source: "a", Fingerprint: "fp1", TaskID: "t1"})
	newest := alertsInsert(t, s, factoryd.Alert{Kind: factoryd.AlertSigNoz, Source: "a", Fingerprint: "fp1", TaskID: "t1"})
	alertsInsert(t, s, factoryd.Alert{Kind: factoryd.AlertConfigRejected, Source: "c", Fingerprint: "abc1234", TaskID: "t2"})
	if a, ok, err := s.AlertByFingerprint(ctx, factoryd.AlertSigNoz, "fp1"); err != nil || !ok || a.ID != newest {
		t.Fatalf("fp1 = %+v, %v, %v; want row %d", a, ok, err, newest)
	}
	for name, kind := range map[string]string{"another kind": factoryd.AlertConfigRejected, "an unknown fingerprint": factoryd.AlertSigNoz} {
		fp := "fp1"
		if kind == factoryd.AlertSigNoz {
			fp = "fp-none"
		}
		if a, ok, err := s.AlertByFingerprint(ctx, kind, fp); err != nil || ok || a.ID != 0 {
			t.Fatalf("%s = %+v, %v, %v; want none", name, a, ok, err)
		}
	}
	if a, ok, err := s.AlertByTask(ctx, factoryd.AlertSigNoz, "t1"); err != nil || !ok || a.ID != newest {
		t.Fatalf("t1's alert = %+v, %v, %v; want row %d", a, ok, err, newest)
	}
	if a, ok, err := s.AlertByTask(ctx, factoryd.AlertMonthCap, "t2"); err != nil || ok || a.ID != 0 {
		t.Fatalf("t2's month_cap = %+v, %v, %v; want none", a, ok, err)
	}
}

// A merge adds to the detail and keeps the rest; a link to the task filed
// for the alert does too. An unknown row is ErrNotFound.
func TestADetailMergeAndATaskLinkKeepTheRestOfTheRow(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t, "projectalerts")
	id := alertsInsert(t, s, factoryd.Alert{Kind: factoryd.AlertMonthCap, Source: "100", Fingerprint: "2026-11/100",
		Detail: map[string]any{"percent": 100.0, "starts_at": "old"}})
	if err := s.MergeAlertDetail(ctx, id, map[string]any{"starts_at": "new", "touched": true}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAlertTask(ctx, id, "t-cap", map[string]any{"issue": 7.0}); err != nil {
		t.Fatal(err)
	}
	a := alertsByID(t, s)[id]
	want := map[string]any{"percent": 100.0, "starts_at": "new", "touched": true, "issue": 7.0}
	if a.TaskID != "t-cap" || !maps.Equal(a.Detail, want) {
		t.Fatalf("the row = task %q, detail %v; want t-cap and %v", a.TaskID, a.Detail, want)
	}
	if err := s.MergeAlertDetail(ctx, id+1, map[string]any{"x": 1}); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("a merge into no row = %v, want ErrNotFound", err)
	}
	if err := s.SetAlertTask(ctx, id+1, "t", nil); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("a link of no row = %v, want ErrNotFound", err)
	}
}

// A write with no detail keeps the row's detail as it is: a merge, a task
// link or a verdict that carries none leaves the row readable.
func TestAWriteWithoutDetailKeepsTheRowsDetail(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t, "projectalerts")
	id := alertsInsert(t, s, factoryd.Alert{Kind: factoryd.AlertGateBound, Source: "review", Fingerprint: "nodetail",
		Detail: map[string]any{"gate": "review"}})
	if err := s.MergeAlertDetail(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAlertTask(ctx, id, "t-bound", nil); err != nil {
		t.Fatal(err)
	}
	if err := s.ResolveAlert(ctx, id, factoryd.AlertGateBound, factoryd.VerdictReal, "supervisor", nil); err != nil {
		t.Fatal(err)
	}
	a, ok, err := s.AlertByFingerprint(ctx, factoryd.AlertGateBound, "nodetail")
	if err != nil || !ok {
		t.Fatalf("the row reads %v, %v", ok, err)
	}
	if want := map[string]any{"gate": "review"}; a.TaskID != "t-bound" || a.Verdict != factoryd.VerdictReal || !maps.Equal(a.Detail, want) {
		t.Fatalf("the row = task %q, verdict %q, detail %v; want t-bound, real and %v", a.TaskID, a.Verdict, a.Detail, want)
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
	if err := s.JudgeOpenTaskAlerts(ctx, "t1", factoryd.VerdictUnjudged, factoryd.FactoryDecider); err != nil {
		t.Fatal(err)
	}
	if got, want := verdicts(), map[int64]string{open: "real/sebastian", judged: "noise/factoryd", ask: "unjudged/" + factoryd.FactoryDecider, other: "/"}; !maps.Equal(got, want) {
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

// A machine's verdict resolves an open alert of its kind, its detail
// merged in; a judged row or a row of another kind is ErrNotFound and
// stays as it was.
func TestAMachinesVerdictResolvesOnlyAnOpenAlertOfItsKind(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t, "projectalerts")
	id := alertsInsert(t, s, factoryd.Alert{Kind: factoryd.AlertGateBound, Source: "review", TaskID: "t1", BoundS: 600, Detail: map[string]any{"gate": "review"}})
	if err := s.ResolveAlert(ctx, id, factoryd.AlertConfigRejected, factoryd.VerdictReal, "factoryd", nil); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("another kind = %v, want ErrNotFound", err)
	}
	if a := alertsByID(t, s)[id]; a.Verdict != "" || a.ResolvedAt != nil {
		t.Fatalf("another kind judged the row: %+v", a)
	}
	if err := s.ResolveAlert(ctx, id, factoryd.AlertGateBound, factoryd.VerdictNoise, "supervisor", map[string]any{"action": "wait"}); err != nil {
		t.Fatal(err)
	}
	a := alertsByID(t, s)[id]
	if a.Verdict != factoryd.VerdictNoise || a.ResolvedBy != "supervisor" || a.ResolvedAt == nil || !maps.Equal(a.Detail, map[string]any{"gate": "review", "action": "wait"}) {
		t.Fatalf("the resolved row = %+v", a)
	}
	if err := s.ResolveAlert(ctx, id, factoryd.AlertGateBound, factoryd.VerdictReal, "other", nil); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("a judged row = %v, want ErrNotFound", err)
	}
	if b := alertsByID(t, s)[id]; b.Verdict != factoryd.VerdictNoise || b.ResolvedBy != "supervisor" {
		t.Fatalf("a second verdict changed the row: %+v", b)
	}
}

// A green head resolves its repository's open chain_red and chain_stalled
// rows as real; the uncarried rows resolve when their card stands no
// more, every one of them when none stands.
func TestTheChainsAlertsResolveByRepository(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t, "projectalerts")
	chain := func(kind, source, fp string) int64 {
		return alertsInsert(t, s, factoryd.Alert{Kind: kind, Source: source, Fingerprint: fp})
	}
	red := chain(factoryd.AlertChainRed, demoRepo, demoRepo)
	stalled := chain(factoryd.AlertChainStalled, demoRepo, demoRepo)
	otherRed := chain(factoryd.AlertChainRed, codeRepo, codeRepo)
	carried := chain(factoryd.AlertChainUncarried, demoRepo, demoRepo+"#1")
	standing := chain(factoryd.AlertChainUncarried, demoRepo, demoRepo+"#2")
	otherUncarried := chain(factoryd.AlertChainUncarried, codeRepo, codeRepo+"#1")
	verdicts := func() map[int64]string {
		out := map[int64]string{}
		for id, a := range alertsByID(t, s) {
			out[id] = a.Verdict + "/" + a.ResolvedBy
		}
		return out
	}
	if err := s.ResolveChainAlerts(ctx, demoRepo); err != nil {
		t.Fatal(err)
	}
	if got, want := verdicts(), map[int64]string{red: "real/factoryd", stalled: "real/factoryd", otherRed: "/", carried: "/", standing: "/", otherUncarried: "/"}; !maps.Equal(got, want) {
		t.Fatalf("after the green head = %v, want %v", got, want)
	}
	if err := s.ResolveChainUncarried(ctx, demoRepo, []string{demoRepo + "#2"}); err != nil {
		t.Fatal(err)
	}
	if got, want := verdicts(), map[int64]string{red: "real/factoryd", stalled: "real/factoryd", otherRed: "/", carried: "real/factoryd", standing: "/", otherUncarried: "/"}; !maps.Equal(got, want) {
		t.Fatalf("with #2 standing = %v, want %v", got, want)
	}
	if err := s.ResolveChainUncarried(ctx, demoRepo, nil); err != nil {
		t.Fatal(err)
	}
	if got, want := verdicts(), map[int64]string{red: "real/factoryd", stalled: "real/factoryd", otherRed: "/", carried: "real/factoryd", standing: "real/factoryd", otherUncarried: "/"}; !maps.Equal(got, want) {
		t.Fatalf("with none standing = %v, want %v", got, want)
	}
	// the open row of a kind is one per fingerprint; a resolved one frees it
	if id := chain(factoryd.AlertChainRed, codeRepo, codeRepo); id != 0 {
		t.Fatalf("a second open chain_red of %s = %d, want 0", codeRepo, id)
	}
	if id := chain(factoryd.AlertChainRed, demoRepo, demoRepo); id == 0 {
		t.Fatal("a new chain_red after the resolved one got no id")
	}
}

// The counts are by kind and verdict, "open" for a row without one.
func TestTheAlertCountsAreByKindAndVerdict(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t, "projectalerts")
	if got, err := s.AlertCounts(ctx); err != nil || len(got) != 0 {
		t.Fatalf("no rows = %+v, %v", got, err)
	}
	alertsInsert(t, s, factoryd.Alert{Kind: factoryd.AlertGateBound, Source: "review", TaskID: "t1"})
	alertsInsert(t, s, factoryd.Alert{Kind: factoryd.AlertSupervisorTrip, Source: "stall", TaskID: "t1", Verdict: factoryd.VerdictNoise, ResolvedBy: "checkin"})
	alertsInsert(t, s, factoryd.Alert{Kind: factoryd.AlertSigNoz, Source: "a", Fingerprint: "fp1", Verdict: factoryd.VerdictReal, ResolvedBy: "x"})
	alertsInsert(t, s, factoryd.Alert{Kind: factoryd.AlertSigNoz, Source: "a", Fingerprint: "fp2", Verdict: factoryd.VerdictReal, ResolvedBy: "x"})
	got, err := s.AlertCounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int64{}
	for _, c := range got {
		counts[c.Kind+"/"+c.Verdict] = c.N
	}
	if want := map[string]int64{"gate_bound/open": 1, "supervisor_trip/noise": 1, "alert/real": 2}; len(got) != 3 || !maps.Equal(counts, want) {
		t.Fatalf("counts = %+v, want %v", got, want)
	}
}

// CloseClearedCard judges the SigNoz alert unjudged and closes the human
// card from its wait, with the reason and its status event, both or
// neither: a judged alert, a card no longer waiting or a row of another
// kind changes nothing.
func TestAClearedCardClosesWithItsAlertOrNotAtAll(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t, "projectalerts")
	issue := int64(0)
	card := func(id, status, kind string) int64 {
		t.Helper()
		issue++
		if err := s.CreateTask(ctx, factoryd.Task{ID: id, Kind: "human", Status: status, Repository: demoRepo, IssueNumber: issue}); err != nil {
			t.Fatal(err)
		}
		return alertsInsert(t, s, factoryd.Alert{Kind: kind, Source: "signoz", Fingerprint: id, TaskID: id})
	}
	state := func(task string, alert int64) (factoryd.Task, factoryd.Alert) {
		t.Helper()
		tk, ok, err := s.Task(ctx, task)
		if err != nil || !ok {
			t.Fatalf("task %s: %v, %v", task, ok, err)
		}
		return tk, alertsByID(t, s)[alert]
	}
	for name, tc := range map[string]struct {
		status, kind string
		judge        bool
	}{
		"a finished card": {"done", factoryd.AlertSigNoz, false},
		"a judged alert":  {"waiting-human", factoryd.AlertSigNoz, true},
		"another kind":    {"waiting-human", factoryd.AlertGateBound, false},
		"a card at work":  {"in-progress", factoryd.AlertSigNoz, false},
	} {
		id := "t-" + name
		alert := card(id, tc.status, tc.kind)
		if tc.judge {
			if err := s.ResolveAlert(ctx, alert, factoryd.AlertSigNoz, factoryd.VerdictReal, "sebastian", map[string]any{}); err != nil {
				t.Fatal(err)
			}
		}
		before, beforeAlert := state(id, alert)
		if err := s.CloseClearedCard(ctx, alert, id, "The alert cleared."); !errors.Is(err, kernel.ErrNotFound) {
			t.Fatalf("%s: err = %v, want ErrNotFound", name, err)
		}
		after, afterAlert := state(id, alert)
		if after.Status != before.Status || after.ClosingReason != "" || afterAlert.Verdict != beforeAlert.Verdict || afterAlert.ResolvedBy != beforeAlert.ResolvedBy {
			t.Fatalf("%s changed the rows: task %s %q, alert %q by %q", name, after.Status, after.ClosingReason, afterAlert.Verdict, afterAlert.ResolvedBy)
		}
	}

	for _, wait := range []string{"waiting-human", "waiting-agent"} {
		id := "t-" + wait
		alert := card(id, wait, factoryd.AlertSigNoz)
		if err := s.CloseClearedCard(ctx, alert, id, "The alert cleared."); err != nil {
			t.Fatalf("%s: %v", wait, err)
		}
		tk, a := state(id, alert)
		if tk.Status != "closed" || tk.FinishedAt == nil || tk.ClosingReason != "The alert cleared." {
			t.Fatalf("%s: the card = %s, finished %v, reason %q; want closed with the alert's clearing", wait, tk.Status, tk.FinishedAt, tk.ClosingReason)
		}
		if a.Verdict != factoryd.VerdictUnjudged || a.ResolvedBy != factoryd.FactoryDecider || a.ResolvedAt == nil || a.Detail["closed"] != "cleared" {
			t.Fatalf("%s: the alert = %+v; want unjudged by factoryd, closed as cleared", wait, a)
		}
		events, err := s.TaskEventsOfKind(ctx, id, factoryd.EventTaskStatus, 10)
		if err != nil || len(events) != 1 || events[0].Detail["status"] != "closed" || events[0].Actor != factoryd.FactoryDecider {
			t.Fatalf("%s: status events = %+v, %v; want the one move to closed", wait, events, err)
		}
	}
}

// SetAskFace writes the card's objective and why line, merges the facts
// into its live case and sets the face on the case's newest ask row,
// dropping the old pick; an ended case or an unknown card writes none of
// them.
func TestAnAsksFaceIsWrittenWholeOrNotAtAll(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t, "projectalerts")
	if err := s.CreateTask(ctx, factoryd.Task{ID: "t-h", Kind: "human", Status: "waiting-human", Repository: demoRepo, IssueNumber: 1,
		Objective: "SigNoz fires the alert\n\nthe body", Why: "It fires."}); err != nil {
		t.Fatal(err)
	}
	c, _, err := s.OpenCase(ctx, factoryd.Case{TaskID: "t-h", Repository: demoRepo, Kind: factoryd.CaseAgentRequestInfo, StateKey: "ask",
		Problem: "fires", Facts: map[string]any{"rule": "5xx"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, ask := range []string{"an older ask", "SigNoz fires the alert"} {
		if _, err := s.Record(ctx, factoryd.Event{Repository: demoRepo, TaskID: "t-h", Kind: factoryd.EventQuestionAsked, Actor: factoryd.FactoryDecider,
			Via: factoryd.ViaFactoryd, Detail: map[string]any{"ask": ask, "case_id": c.ID, "recommended_by": "the factory"}}); err != nil {
			t.Fatal(err)
		}
	}
	read := func() (factoryd.Task, factoryd.Case, []factoryd.Event) {
		t.Helper()
		tk, _, err := s.Task(ctx, "t-h")
		if err != nil {
			t.Fatal(err)
		}
		cs, err := s.CaseByID(ctx, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		asks, err := s.TaskEventsOfKind(ctx, "t-h", factoryd.EventQuestionAsked, 10)
		if err != nil || len(asks) != 2 {
			t.Fatalf("asks = %+v, %v", asks, err)
		}
		return tk, cs, asks
	}
	card := factoryd.Task{ID: "t-h", Objective: "SigNoz cleared the alert\n\nthe body", Why: "It may still be there."}
	if err := s.SetAskFace(ctx, card, c.ID, map[string]any{"ask": "SigNoz cleared the alert"}, map[string]any{"ask": "SigNoz cleared the alert"}); err != nil {
		t.Fatal(err)
	}
	tk, cs, asks := read()
	if tk.Objective != card.Objective || tk.Why != card.Why || cs.Facts["ask"] != "SigNoz cleared the alert" || cs.Facts["rule"] != "5xx" {
		t.Fatalf("after the write: objective %q, why %q, facts %v", tk.Objective, tk.Why, cs.Facts)
	}
	newest, older := asks[0].Detail, asks[1].Detail
	if newest["ask"] != "SigNoz cleared the alert" || newest["recommended_by"] != nil || older["ask"] != "an older ask" || older["recommended_by"] != "the factory" {
		t.Fatalf("the ask rows = %v and %v; want the face on the newest, the pick dropped, the older as it was", newest, older)
	}

	if err := s.SetAskFace(ctx, factoryd.Task{ID: "t-none", Objective: "x", Why: "y"}, c.ID, map[string]any{"ask": "x"}, map[string]any{"ask": "x"}); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("an unknown card: err = %v, want ErrNotFound", err)
	}
	if err := s.WithdrawCase(ctx, c.ID, "answered"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAskFace(ctx, factoryd.Task{ID: "t-h", Objective: "SigNoz fires again", Why: "It fires again."}, c.ID, map[string]any{"ask": "again"}, map[string]any{"ask": "again"}); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("an ended case: err = %v, want ErrNotFound", err)
	}
	tk, cs, asks = read()
	if tk.Objective != card.Objective || tk.Why != card.Why || cs.Facts["ask"] != "SigNoz cleared the alert" || asks[0].Detail["ask"] != "SigNoz cleared the alert" {
		t.Fatalf("an ended case changed the card: objective %q, why %q, facts %v, ask %v", tk.Objective, tk.Why, cs.Facts, asks[0].Detail)
	}
}
