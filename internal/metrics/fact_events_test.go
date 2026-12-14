package metrics_test

import (
	"context"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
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
	hold := metrics.HoldIntervalFact{Repository: "sf/code", HeldSince: time.Date(2026, 10, 28, 9, 0, 0, 0, time.UTC),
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
		if e.Kind == kernel.EventProductionReleased && e.Detail["held_since"] == "2026-10-28T09:00:00Z" {
			release = e
		}
	}
	if release.Detail["how"] != "closed" || release.Detail["hours"] != 3.5 {
		t.Fatalf("the first hold's row = %+v, want the earliest kept", release.Detail)
	}
}

func TestAFilingIsOneRowPerPlanAndRevisionWhateverItsOrigin(t *testing.T) {
	s := factStore(t)
	filing := metrics.PlanFilingFact{Plan: "t-plan", Revision: 2, Origin: kernel.ReplanCut}
	if id := factRecord(t, s, filing.Event("sf/code", 41, map[string]any{"by": "sebastian", "comment": "too big"})); id == 0 {
		t.Fatal("filing not recorded")
	}
	again := filing
	again.Origin = kernel.ReplanPerson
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
	filing := metrics.PlanFilingFact{Plan: "t-plan", Revision: 2, Origin: kernel.ReplanCut}
	factRecord(t, s, filing.Event("sf/code", 41, nil))
	card := filing
	card.Card, card.Key = 41, "links"
	if id := factRecord(t, s, card.Event("sf/code", 41, nil)); id == 0 {
		t.Fatal("card filing not recorded")
	}
	refiled := card
	refiled.Origin, refiled.Card = kernel.ReplanRound, 99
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
		if e.Kind == kernel.EventPlanReplanned && e.Detail["key"] == "links" {
			row = e
		}
	}
	if row.Detail["card"] != float64(41) || row.Detail["revision"] != float64(2) || row.Detail["origin"] != kernel.ReplanCut {
		t.Fatalf("the card's filing row = %+v, want the card and its key canonical", row.Detail)
	}
}

func TestAGateHeadIsOneRowPerCardAndHeadKeepingTheFirstReading(t *testing.T) {
	s := factStore(t)
	head := metrics.GateHeadFact{Task: "t-card", Head: "a1b2c3", Gate: factoryd.GateReview, Decision: "approve",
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
