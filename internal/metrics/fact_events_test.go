package metrics_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

func factStore(t *testing.T) *factoryd.PGStore {
	t.Helper()
	return pgStore(t, `TRUNCATE events CASCADE`)
}

func factRecord(t *testing.T, s *factoryd.PGStore, e kernel.Event) int64 {
	t.Helper()
	id, err := s.Record(context.Background(), e)
	if err != nil {
		t.Fatalf("Record: %v", err)
	}
	return id
}

func factEvents(t *testing.T, s *factoryd.PGStore) []kernel.Event {
	t.Helper()
	events, err := s.ProjectEvents(context.Background(), "sf/code", 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	return events
}

func TestAHoldIsOneRowWhicheverRetryRecordsItFirst(t *testing.T) {
	s := factStore(t)
	hold := factoryd.HoldIntervalFact{Repository: "sf/code", HeldSince: time.Date(2026, 10, 28, 9, 0, 0, 0, time.UTC),
		How: "closed", Hours: 3.5}
	if id := factRecord(t, s, hold.Event()); id == 0 {
		t.Fatal("first hold not recorded")
	}
	retry := hold
	retry.How, retry.Hours = "deploy_now", 9
	if id := factRecord(t, s, retry.Event()); id != 0 {
		t.Fatalf("retry recorded id %d, want 0", id)
	}
	later := hold
	later.HeldSince = later.HeldSince.Add(time.Hour)
	if id := factRecord(t, s, later.Event()); id == 0 {
		t.Fatal("the next hold not recorded")
	}
	events := factEvents(t, s)
	if len(events) != 2 {
		t.Fatalf("%d events, want 2", len(events))
	}
	var release kernel.Event
	for _, e := range events {
		if e.Kind == factoryd.EventProductionReleased && e.Detail["held_since"] == "2026-10-28T09:00:00Z" {
			release = e
		}
	}
	if release.Detail["how"] != "closed" || release.Detail["hours"] != 3.5 {
		t.Fatalf("the first hold's row = %+v, want the earliest kept", release.Detail)
	}
}

func TestAFilingIsOneRowPerPlanAndRevisionWhateverItsOrigin(t *testing.T) {
	s := factStore(t)
	filing := factoryd.PlanFilingFact{Plan: "t-plan", Revision: 2, Origin: factoryd.ReplanCut}
	if id := factRecord(t, s, filing.Event("sf/code", 41, map[string]any{"by": "sebastian", "comment": "too big"})); id == 0 {
		t.Fatal("filing not recorded")
	}
	again := filing
	again.Origin = factoryd.ReplanPerson
	if id := factRecord(t, s, again.Event("sf/code", 41, nil)); id != 0 {
		t.Fatalf("filing again recorded id %d, want 0", id)
	}
	next := filing
	next.Revision = 3
	if id := factRecord(t, s, next.Event("sf/code", 41, nil)); id == 0 {
		t.Fatal("the next revision not recorded")
	}
}

func TestAFilingsCardRowKeepsItsCardAndKeyCanonicalAndIsOneRowPerKey(t *testing.T) {
	s := factStore(t)
	filing := factoryd.PlanFilingFact{Plan: "t-plan", Revision: 2, Origin: factoryd.ReplanCut}
	factRecord(t, s, filing.Event("sf/code", 41, nil))
	card := filing
	card.Card, card.Key = 41, "links"
	if id := factRecord(t, s, card.Event("sf/code", 41, nil)); id == 0 {
		t.Fatal("card filing not recorded")
	}
	refiled := card
	refiled.Origin, refiled.Card = factoryd.ReplanRound, 99
	if id := factRecord(t, s, refiled.Event("sf/code", 99, nil)); id != 0 {
		t.Fatalf("re-file recorded id %d, want 0", id)
	}
	other := card
	other.Card, other.Key = 42, "redirects"
	if id := factRecord(t, s, other.Event("sf/code", 42, nil)); id == 0 {
		t.Fatal("next card's filing not recorded")
	}
	var row kernel.Event
	for _, e := range factEvents(t, s) {
		if e.Kind == factoryd.EventPlanReplanned && e.Detail["key"] == "links" {
			row = e
		}
	}
	if row.Detail["card"] != float64(41) || row.Detail["revision"] != float64(2) || row.Detail["origin"] != factoryd.ReplanCut {
		t.Fatalf("the card's filing row = %+v, want the card and its key canonical", row.Detail)
	}
}

func TestAFilingsExtrasCannotOverrideTheRevisionRowsCanonicalDetail(t *testing.T) {
	s := factStore(t)
	fact := factoryd.PlanFilingFact{Plan: "t-plan", Revision: 7, Origin: factoryd.ReplanCut}
	extras := map[string]any{"revision": 9, "origin": factoryd.ReplanPerson, "card": 77, "key": "forged", "round": 3, "by": "ana"}
	row := fact.Event("sf/code", 41, extras)
	if row.IdentityKey != factoryd.IdentityKey(factoryd.EventPlanReplanned, "t-plan", "7") {
		t.Fatalf("identity %q, want the fact's revision", row.IdentityKey)
	}
	if row.Detail["revision"] != 7 || row.Detail["origin"] != factoryd.ReplanCut {
		t.Fatalf("canonical detail = %+v", row.Detail)
	}
	if _, ok := row.Detail["card"]; ok {
		t.Fatalf("detail = %+v, forged card membership", row.Detail)
	}
	if _, ok := row.Detail["key"]; ok {
		t.Fatalf("detail = %+v, forged key membership", row.Detail)
	}
	if row.Detail["round"] != 3 || row.Detail["by"] != "ana" {
		t.Fatalf("benign extras = %+v", row.Detail)
	}
	if extras["revision"] != 9 || extras["origin"] != factoryd.ReplanPerson || extras["card"] != 77 ||
		extras["key"] != "forged" || extras["round"] != 3 || len(extras) != 6 {
		t.Fatalf("the caller's extras changed: %+v", extras)
	}
	if id := factRecord(t, s, row); id == 0 {
		t.Fatal("conflicted revision not recorded")
	}
	replay := fact.Event("sf/code", 41, map[string]any{"revision": 9, "origin": factoryd.ReplanPerson, "card": 77, "key": "forged"})
	if id := factRecord(t, s, replay); id != 0 {
		t.Fatalf("replay recorded id %d, want 0", id)
	}
	var persisted kernel.Event
	for _, e := range factEvents(t, s) {
		persisted = e
	}
	if persisted.Detail["revision"] != float64(7) || persisted.Detail["origin"] != factoryd.ReplanCut ||
		persisted.Detail["round"] != float64(3) || persisted.Detail["by"] != "ana" {
		t.Fatalf("persisted row = %+v", persisted.Detail)
	}
	if _, ok := persisted.Detail["card"]; ok {
		t.Fatalf("persisted row = %+v, forged card", persisted.Detail)
	}
}

func TestAFilingsExtrasCannotOverrideTheCardRowsCanonicalDetail(t *testing.T) {
	s := factStore(t)
	fact := factoryd.PlanFilingFact{Plan: "t-plan", Revision: 7, Origin: factoryd.ReplanCut, Card: 71, Key: "clicks"}
	extras := map[string]any{"revision": 9, "origin": factoryd.ReplanRound, "card": 88, "key": "retold", "round": 3, "by": "ana"}
	row := fact.Event("sf/code", 71, extras)
	if row.IdentityKey != factoryd.IdentityKey(factoryd.EventPlanReplanned, "t-plan", "7 clicks") {
		t.Fatalf("identity %q, want the fact's revision and key", row.IdentityKey)
	}
	if row.Detail["revision"] != 7 || row.Detail["origin"] != factoryd.ReplanCut ||
		row.Detail["card"] != int64(71) || row.Detail["key"] != "clicks" {
		t.Fatalf("canonical detail = %+v", row.Detail)
	}
	if row.Detail["round"] != 3 || row.Detail["by"] != "ana" {
		t.Fatalf("benign extras = %+v", row.Detail)
	}
	if extras["revision"] != 9 || extras["origin"] != factoryd.ReplanRound || extras["card"] != 88 ||
		extras["key"] != "retold" || len(extras) != 6 {
		t.Fatalf("the caller's extras changed: %+v", extras)
	}
	if id := factRecord(t, s, row); id == 0 {
		t.Fatal("conflicted card's filing not recorded")
	}
	if id := factRecord(t, s, fact.Event("sf/code", 71, nil)); id != 0 {
		t.Fatalf("reconstructed filing recorded id %d, want 0", id)
	}
	persisted := factEvents(t, s)
	if len(persisted) != 1 {
		t.Fatalf("%d rows, want 1", len(persisted))
	}
	d := persisted[0].Detail
	if d["card"] != float64(71) || d["key"] != "clicks" || d["revision"] != float64(7) || d["origin"] != factoryd.ReplanCut {
		t.Fatalf("persisted row = %+v", d)
	}
}

func TestAGateHeadIsOneRowPerCardAndHeadKeepingTheFirstReading(t *testing.T) {
	s := factStore(t)
	head := factoryd.GateHeadFact{Task: "t-card", Head: "a1b2c3", Gate: factoryd.GateReview, Decision: "approve",
		Bound: 300, PolicyVersion: 7, Files: 9, Insertions: 120, Deletions: 40}
	row := head.Event("sf/code", 42)
	if row.IdentityKey != "gate_head t-card a1b2c3" || row.TaskID != "t-card" || row.IssueNumber != 42 {
		t.Fatalf("row = %+v", row)
	}
	d := row.Detail
	if d["gate"] != factoryd.GateReview || d["head"] != "a1b2c3" || d["decision"] != "approve" || d["bound"] != 300 ||
		d["policy_version"] != int64(7) || d["files"] != 9 || d["insertions"] != 120 || d["deletions"] != 40 {
		t.Fatalf("detail = %+v", d)
	}
	if id := factRecord(t, s, row); id == 0 {
		t.Fatal("gate head not recorded")
	}
	moved := head
	moved.Decision = "concerns"
	if id := factRecord(t, s, moved.Event("sf/code", 42)); id != 0 {
		t.Fatalf("gate head again recorded id %d, want 0", id)
	}
	if got := factEvents(t, s); len(got) != 1 || got[0].Detail["decision"] != "approve" {
		t.Fatalf("events = %+v, want the first reading", got)
	}
}

func TestARowNoPayloadKeysIsRecordedEveryTime(t *testing.T) {
	s := factStore(t)
	for i := 0; i < 2; i++ {
		e := kernel.Event{Repository: "sf/code", TaskID: "t-old", Kind: factoryd.EventCardRetried, Actor: "alice", Via: factoryd.ViaButton}
		if id := factRecord(t, s, e); id == 0 {
			t.Fatalf("unkeyed %d not recorded", i)
		}
	}
	if got := len(factEvents(t, s)); got != 2 {
		t.Fatalf("%d events, want 2", got)
	}
}

func TestEveryFactsRowCarriesItsKindIdentityAndDetail(t *testing.T) {
	at := time.Date(2026, 10, 30, 9, 30, 0, 0, time.UTC)
	started := at.Add(-time.Hour)

	end := factoryd.SessionEndFact{Session: "s-1", Attempt: 2, Outcome: "pushed", Cause: "OOMKilled", Summary: "done", Started: started}
	e := end.Event("t-1", "sf/code", 5, at)
	if e.Kind != factoryd.EventSessionEnd || e.IdentityKey != "session_end s-1 2" || !e.At.Equal(at) || e.TaskID != "t-1" || e.IssueNumber != 5 ||
		e.Actor != factoryd.FactoryDecider || e.Via != factoryd.ViaFactoryd {
		t.Fatalf("end row = %+v", e)
	}
	want := map[string]any{"session": "s-1", "attempt": 2, "outcome": "pushed", "started": "2026-10-30T08:30:00Z",
		"ended": "2026-10-30T09:30:00Z", "cause": "OOMKilled"}
	if len(e.Detail) != len(want) {
		t.Fatalf("end detail = %+v", e.Detail)
	}
	for k, v := range want {
		if e.Detail[k] != v {
			t.Fatalf("end detail[%s] = %v, want %v", k, e.Detail[k], v)
		}
	}
	end.Cause = ""
	if _, ok := end.Event("t-1", "sf/code", 5, at).Detail["cause"]; ok {
		t.Fatal("end row names a cause that was never read")
	}

	start := factoryd.SessionStartFact{Task: "t-1", Session: "s-1", Model: "litellm/big", Attempt: 2}
	e = start.Event("t-1", "sf/code", 5, at)
	if e.Kind != factoryd.EventSessionStarted || e.IdentityKey != "session_started t-1 s-1" || !e.At.Equal(at) ||
		e.Detail["session"] != "s-1" || e.Detail["model"] != "big" || e.Detail["attempt"] != 2 || len(e.Detail) != 3 {
		t.Fatalf("start row = %+v", e)
	}

	cut := factoryd.CutFact{Plan: "t-plan", Card: "t-card", Issue: 41, Group: "t-plan", Revision: 3, Into: []int64{50, 51}, Session: 4, Spent: 1.25}
	e = cut.Event("sf/code", 41)
	if e.Kind != factoryd.EventCut || e.TaskID != "t-card" || e.IdentityKey != "cut t-plan t-card" || e.IssueNumber != 41 {
		t.Fatalf("cut row = %+v", e)
	}
	if e.Detail["plan"] != "t-plan" || e.Detail["group"] != "t-plan" || e.Detail["revision"] != 3 ||
		e.Detail["session"] != 4 || e.Detail["spent"] != 1.25 || len(e.Detail["into"].([]int64)) != 2 {
		t.Fatalf("cut detail = %+v", e.Detail)
	}

	hold := factoryd.HoldIntervalFact{Repository: "sf/code", HeldSince: started, How: "deploy_now", Hours: 2}
	e = hold.Event()
	if e.Kind != factoryd.EventProductionReleased || e.IdentityKey != "production_released sf/code 2026-10-30T08:30:00Z" ||
		e.Detail["how"] != "deploy_now" || e.Detail["hours"] != float64(2) {
		t.Fatalf("hold row = %+v", e)
	}
}

func TestAReviewRowNamesWhetherTheModelJudgedTheHead(t *testing.T) {
	judged := factoryd.ReviewAttemptFact{PR: 7, Commit: "a1b2c3", Round: 2, Model: "litellm/big", Verdict: "approve", TurnedFrom: "concerns", Note: "n"}
	e := judged.Event("t-1", "sf/code", 5)
	if e.Kind != factoryd.EventModelReview || e.IdentityKey != "model_review t-1 a1b2c3 2" || e.TaskID != "t-1" {
		t.Fatalf("row = %+v", e)
	}
	d := e.Detail
	if d["pr"] != int64(7) || d["commit"] != "a1b2c3" || d["round"] != 2 || d["model"] != "big" || d["verdict"] != "approve" ||
		d["reviewed"] != true || d["turned_from"] != "concerns" {
		t.Fatalf("detail = %+v", d)
	}
	if _, ok := d["reason"]; ok {
		t.Fatal("a judged review carries a reason")
	}

	note := strings.Repeat("x", 600)
	unjudged := factoryd.ReviewAttemptFact{PR: 7, Commit: "a1b2c3", Round: 3, Model: "big", Note: note}
	d = unjudged.Event("t-1", "sf/code", 5).Detail
	reason, _ := d["reason"].(string)
	if d["reviewed"] != false || d["verdict"] != "" || reason != strings.Repeat("x", 500)+"…" {
		t.Fatalf("detail = %+v, want reviewed false with a bounded reason", d)
	}
	if _, ok := d["turned_from"]; ok {
		t.Fatal("an unturned review names turned_from")
	}
	if d["model"] != "big" {
		t.Fatalf("model = %v", d["model"])
	}
}
