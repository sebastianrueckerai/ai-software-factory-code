package gates_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// g1TaskTimeline is task's timeline, one JSON line per step.
func g1TaskTimeline(t *testing.T, r *rig, task string) string {
	t.Helper()
	b, _ := r.objects.Get(t.Context(), "sessions/"+task+"/timeline.jsonl")
	return strings.TrimSpace(string(b))
}

// g1CompanionRig is a rig whose Forgejo holds the companions sf/infra (main past the pin),
// sf/other (main at the pin) and sf/locked (unread), readable through the factory-config token.
func g1CompanionRig(t *testing.T) (*rig, string, string, string) {
	t.Helper()
	r := newRig(t, g1Classes(0))
	for _, full := range []string{"sf/infra", "sf/other", "sf/locked"} {
		r.fj.AddRepo(full, map[string]string{"README.md": "companion\n"})
		r.fj.Grant(full, r.fj.BotUser, "read")
	}
	r.fj.Commit("sf/infra", "main", "base", map[string]string{"p": "1\n"})
	infraPin := r.fj.Commit("sf/infra", "work", "at the pin, on a branch main never took", map[string]string{"p": "2\n"})
	past := r.fj.Commit("sf/infra", "main", "main moves elsewhere", map[string]string{"p": "3\n"})
	otherPin := r.fj.Commit("sf/other", "main", "at the pin", map[string]string{"p": "2\n"})
	pin := infraPin
	r.fj.Fail("GET /api/v1/repos/sf/locked/commits", 403, `{"message":"forbidden"}`)
	r.fj.AddToken("cfg-tok", r.fj.BotUser)
	r.f.Seeded = map[string]string{policy.SecretConfig: "cfg-tok"}
	r.build()
	return r, pin, past, otherPin
}

func TestGateCompanionReadsThePinsLiveAndRecordsAReadsCause(t *testing.T) {
	r, pin, past, otherPin := g1CompanionRig(t)
	p := factoryd.Plan{Summary: "the plan", Cards: []factoryd.PlanCard{{Key: "foundation", Role: "feature", Title: "Foundation",
		Companions: []factoryd.CardCompanion{{Repository: "sf/infra", At: pin}, {Repository: "sf/other", At: otherPin}, {Repository: "sf/locked", At: pin}}}}}
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.pg.CreateTask(t.Context(), kernel.Task{ID: "t-plan", Kind: "agent", Track: policy.TrackPlan, Status: "planned", Repository: repoFull, IssueNumber: 7, Source: factoryd.SourceChat, BudgetEUR: 5}); err != nil {
		t.Fatal(err)
	}
	rev, err := r.pg.AddPlanRevision(t.Context(), "t-plan", b, "sha1")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.pg.CreateTask(t.Context(), kernel.Task{ID: "t-card", Kind: "agent", Track: "direct", Status: "running", Repository: repoFull,
		Parent: "t-plan", Source: factoryd.SourcePlan, PlanKey: "foundation", PlanRevision: rev, IssueNumber: 8, BudgetEUR: 5}); err != nil {
		t.Fatal(err)
	}
	cs, err := run[[]factoryd.CompanionGate](t, r, factoryd.ActivityGateCompanion, "t-card")
	if err != nil {
		t.Fatal(err)
	}
	want := []factoryd.CompanionGate{
		{Repository: "sf/infra", Pin: pin, Head: past},
		{Repository: "sf/other", Pin: otherPin, Head: otherPin, Met: true},
		{Repository: "sf/locked", Pin: pin, Unread: "the companion sf/locked cannot be read; check its repository and the factory-config token"},
	}
	if !slices.Equal(cs, want) {
		t.Fatalf("verdicts = %+v, want %+v", cs, want)
	}
	var rec map[string]any
	for _, line := range strings.Split(g1TaskTimeline(t, r, "t-card"), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) == nil && m["step"] == "gate_companion" {
			rec = m
		}
	}
	if rec == nil {
		t.Fatalf("no gate_companion step on the card's timeline: %s", g1TaskTimeline(t, r, "t-card"))
	}
	causes, _ := rec["reads"].([]any)
	if len(causes) != 1 || !strings.Contains(fmt.Sprint(causes[0]), "sf/locked") || !strings.Contains(fmt.Sprint(causes[0]), "403") {
		t.Fatalf("gate_companion reads = %v, want the locked companion's cause", causes)
	}
	// a direct card carries no pins
	if err := r.pg.CreateTask(t.Context(), kernel.Task{ID: "t-direct", Kind: "agent", Track: "direct", Status: "running", Repository: repoFull, IssueNumber: 9, BudgetEUR: 5}); err != nil {
		t.Fatal(err)
	}
	if cs, err = run[[]factoryd.CompanionGate](t, r, factoryd.ActivityGateCompanion, "t-direct"); err != nil {
		t.Fatal(err)
	} else if len(cs) != 0 {
		t.Fatalf("a direct card's companions = %+v, want none", cs)
	}
	// a successor carries its key's card's pins
	if err := r.pg.CreateTask(t.Context(), kernel.Task{ID: "t-succ", Kind: "agent", Track: "direct", Status: "running", Repository: repoFull,
		Parent: "t-plan", Source: factoryd.SourceSuccessor, PlanKey: "foundation", PlanRevision: rev, IssueNumber: 10, BudgetEUR: 5}); err != nil {
		t.Fatal(err)
	}
	if cs, err = run[[]factoryd.CompanionGate](t, r, factoryd.ActivityGateCompanion, "t-succ"); err != nil {
		t.Fatal(err)
	} else if !slices.Equal(cs, want) {
		t.Fatalf("the successor's verdicts = %+v, want its key's card's %+v", cs, want)
	}
}
