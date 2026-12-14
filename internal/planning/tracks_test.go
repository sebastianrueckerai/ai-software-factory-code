package planning_test

import (
	"context"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

var (
	maintenanceTracks = policy.Tracks{Direct: policy.Track{Class: policy.ClassCoder}}
	specTracks        = policy.Tracks{Direct: policy.Track{Class: policy.ClassCoder},
		Plan: &policy.Track{Class: "planner", Plan: &policy.PlanShape{MinCards: 1, MaxCards: 12, Foundation: true, Integration: true}}}
)

// Intake's track rule is the same for every process. Human wins, then agent
// or bug asks for direct, then plan for plan where the process has a plan
// track. Backlog, improvement and a missing plan track file no card. No track
// label files a direct card whose track is open where the process has a plan
// track: the track step decides it.
func TestAnIssuesLabelsPickItsTrack(t *testing.T) {
	for _, tc := range []struct {
		labels            []string
		maintenance, spec string
		open              bool // open on spec; maintenance has no plan track, so never open
	}{
		{nil, "direct", "direct", true},
		{[]string{"question", "priority/p1"}, "direct", "direct", true},
		{[]string{"bug"}, "direct", "direct", false},
		{[]string{"agent"}, "direct", "direct", false},
		{[]string{"plan"}, "", "plan", false},
		{[]string{"backlog"}, "", "", false},
		{[]string{"improvement"}, "", "", false},
		{[]string{"improvement", "bug"}, "direct", "direct", false},
		{[]string{"backlog", "agent"}, "direct", "direct", false},
		{[]string{"plan", "agent"}, "direct", "direct", false},
		{[]string{"plan", "backlog"}, "", "plan", false},
		{[]string{"human"}, "human", "human", false},
		{[]string{"human", "agent"}, "human", "human", false},
		{[]string{"human", "plan"}, "human", "human", false},
		{[]string{"state/queued"}, "direct", "direct", true},
	} {
		if got, open := factoryd.IssueTrack(tc.labels, maintenanceTracks); got != tc.maintenance || open {
			t.Errorf("maintenance %q = %q open %v, want %q, not open", tc.labels, got, open, tc.maintenance)
		}
		if got, open := factoryd.IssueTrack(tc.labels, specTracks); got != tc.spec || open != tc.open {
			t.Errorf("spec %q = %q open %v, want %q open %v", tc.labels, got, open, tc.spec, tc.open)
		}
	}
}

// A roll, a screening, a prover, a group revert and a factory pull request's
// card run outside the work bound; the fix-forward card of a red main also
// takes no slot but stays a card of the bound's other rules.
func TestWhichCardsRunOutsideTheWorkBound(t *testing.T) {
	for _, c := range []struct {
		source            string
		unbound, slotFree bool
	}{
		{factoryd.SourceRoll, true, true},
		{factoryd.SourceScreening, true, true},
		{factoryd.SourceProver, true, true},
		{factoryd.SourceGroupRevert, true, true},
		{factoryd.SourceGitHubSync, true, true},
		{factoryd.SourceSchemaCopy, true, true},
		{factoryd.SourceTemplateUpdate, true, true},
		{factoryd.SourceRevert, true, true},
		{factoryd.SourceFollow, true, true},
		{factoryd.SourceBump, true, true},
		{factoryd.SourceMainFix, false, true},
		{factoryd.SourcePlan, false, false},
		{factoryd.SourceWebhook, false, false},
		{factoryd.SourceAPI, false, false},
		{factoryd.SourceAdapt, false, false},
		{"", false, false},
	} {
		task := kernel.Task{Source: c.source}
		if factoryd.IsUnbound(task) != c.unbound || factoryd.IsSlotFree(task) != c.slotFree {
			t.Errorf("source %q: Unbound %v, TakesNoSlot %v; want %v and %v", c.source, factoryd.IsUnbound(task), factoryd.IsSlotFree(task), c.unbound, c.slotFree)
		}
	}
}

// FileAgentTask files a card on the direct track, queued with the class the
// project's process names, and gives it the process unless it is unbound: a
// roll and a factory pull request's card follow no process of their own.
func TestAFiledCardEntersTheDirectTrackOfItsProcess(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	w.depsLabels()
	tl := &factoryd.Timeline{Objects: w.objects}
	p := kernel.Project{Name: "linkshort", Repository: repo, Agents: "coder", Process: "spec", Tracks: specTracks}
	file := func(source string) kernel.Task {
		t.Helper()
		got, ref, err := factoryd.FileAgentTask(ctx, w.pg, w.fj, w.wf, tl, p, factoryd.BriefText{Title: "Fix the redirect", Body: "The redirect loops."},
			[]string{factoryd.LabelAgent}, kernel.Task{ID: kernel.NewTaskID(), Source: source, BudgetEUR: 2})
		if err != nil {
			t.Fatalf("FileAgentTask(%s): %v", source, err)
		}
		if ref.Number == 0 || got.IssueNumber != ref.Number {
			t.Fatalf("the card's issue %d, the filed issue %d", got.IssueNumber, ref.Number)
		}
		return w.task(got.ID)
	}
	webhook := file(factoryd.SourceWebhook)
	if webhook.Kind != "agent" || webhook.Status != "queued" || webhook.Track != policy.TrackDirect || webhook.Process != "spec" ||
		!slices.Equal(webhook.RequiredCapabilities, []string{policy.ClassCoder}) {
		t.Fatalf("a webhook's card = %+v, want an agent card queued on the direct track of spec for a coder", webhook)
	}
	roll := file(factoryd.SourceRoll)
	if roll.Track != policy.TrackDirect || roll.Process != "" || !slices.Equal(roll.RequiredCapabilities, []string{policy.ClassCoder}) {
		t.Fatalf("a roll's card = %+v, want the direct track's class and no process", roll)
	}
	started := w.wf.startedIDs()
	if !slices.Equal(started, []string{webhook.ID, roll.ID}) {
		t.Fatalf("started %v, want both cards' workflows in order", started)
	}
	var created int
	for _, id := range []string{webhook.ID, roll.ID} {
		for _, e := range w.depsTimeline(id) {
			if e["step"] == factoryd.StepEvent && e["event"] == factoryd.EventCardCreated {
				created++
			}
		}
	}
	if created != 1 {
		t.Fatalf("%d card_created events, want the bound card's alone", created)
	}
}

// A project whose process has no direct track files no card, and the refusal
// names the project.
func TestAProjectWithoutADirectTrackFilesNoCard(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	w.depsLabels()
	p := kernel.Project{Name: "linkshort", Repository: repo, Agents: "none"}
	_, _, err := factoryd.FileAgentTask(ctx, w.pg, w.fj, w.wf, &factoryd.Timeline{Objects: w.objects}, p,
		factoryd.BriefText{Title: "Fix the redirect", Body: "The redirect loops."}, []string{factoryd.LabelAgent}, kernel.Task{ID: "t-x", Source: factoryd.SourceWebhook, BudgetEUR: 2})
	if err == nil || err.Error() != "project linkshort follows no process with a direct track" {
		t.Fatalf("FileAgentTask = %v, want the refusal naming the project", err)
	}
	if _, found, _ := w.pg.Task(ctx, "t-x"); found || len(w.wf.startedIDs()) != 0 {
		t.Fatalf("the refused filing left a card (%v) or a workflow (%v)", found, w.wf.startedIDs())
	}
}

// Every project's repository carries the boot labels and backlog; the plan
// label comes only with a plan track.
func TestAProjectCarriesThePlanLabelOnlyWithAPlanTrack(t *testing.T) {
	direct := factoryd.ProjectIssueLabels(maintenanceTracks)
	for name, color := range factoryd.BootLabels {
		if direct[name] != color {
			t.Errorf("label %s = %q, want the boot label's %q", name, direct[name], color)
		}
	}
	if _, ok := direct[factoryd.LabelBacklog]; !ok {
		t.Error("a project without a plan track lacks backlog")
	}
	if _, ok := direct[factoryd.LabelPlan]; ok {
		t.Error("a project without a plan track carries plan")
	}
	planned := factoryd.ProjectIssueLabels(specTracks)
	if _, ok := planned[factoryd.LabelPlan]; !ok || len(planned) != len(direct)+1 {
		t.Errorf("a plan track adds %d labels, want plan alone", len(planned)-len(direct))
	}
}
