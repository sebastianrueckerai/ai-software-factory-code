package intake_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// issuesBlock is a card block of lines, set off from the prose before it.
func issuesBlock(lines ...string) string {
	return "\n\n```card\n" + strings.Join(lines, "\n") + "\n```"
}

// issuesOpen files an issue on codeRepo in the fake Forgejo, posted by
// poster with labels, and is its "issues" opened payload.
func issuesOpen(r *rig, poster, title, body string, labels ...string) map[string]any {
	is := r.fj.AddIssue(codeRepo, poster, title, body, labels...)
	return issuePayload("opened", is.Number, poster, title, body, labels...)
}

// issuesNumber is the issue number of payload p.
func issuesNumber(p map[string]any) int64 {
	return p["issue"].(map[string]any)["number"].(int64)
}

// issuesDeliver posts p as eventType and fails the test on any answer but
// 200.
func issuesDeliver(r *rig, eventType string, p map[string]any) {
	r.t.Helper()
	if rr := r.post(eventType, p); rr.Code != http.StatusOK {
		r.t.Fatalf("%s: status = %d, body = %s", eventType, rr.Code, rr.Body)
	}
}

// issuesCard is the card of issue n of codeRepo, and whether there is one.
func issuesCard(r *rig, n int64) (kernel.Task, bool) {
	r.t.Helper()
	task, ok, err := r.pg.TaskByIssue(context.Background(), codeRepo, n)
	if err != nil {
		r.t.Fatal(err)
	}
	return task, ok
}

// issuesLabels are the labels issue n of codeRepo carries in the fake.
func issuesLabels(r *rig, n int64) []string {
	return slices.Clone(r.fj.Issue(codeRepo, n).Labels)
}

// issuesProject sets the code project, on process with tracks, as the
// policy in force, under the document budget b.
func issuesProject(r *rig, p policy.ProjectConfig, process string, tracks policy.Tracks, b policy.Budget) {
	tree := treeOf(directTracks, map[string]policy.ProjectConfig{codeProject: p})
	tree.Document.Budget = b
	tree.Processes[process] = policy.Process{Tracks: tracks}
	r.setPolicy(tree)
}

// Each track through the webhook, from an outside account and a writer:
// the card's status, kind, track and author standing, whether its
// workflow starts, its state label, and an outside account's writer
// labels taken off the issue. An improvement files no card.
func TestAnIssueFilesTheCardItsLabelsAndPosterAskFor(t *testing.T) {
	for _, tc := range []struct {
		poster     string
		labels     []string
		status     string // "" for no card
		kind       string
		track      string
		stateLabel string
	}{
		{"outsider", nil, "queued", "agent", "direct", "state/queued"},
		{"outsider", []string{"bug"}, "queued", "agent", "direct", "state/queued"},
		{"outsider", []string{"improvement"}, "", "", "", ""},
		{writer, []string{"question"}, "queued", "agent", "direct", "state/queued"},
		{writer, []string{"improvement"}, "", "", "", ""},
		{writer, []string{"human"}, "waiting-agent", "human", "", "state/waiting-agent"},
		// Forgejo applies any label an outsider's new-issue form posts:
		// the writers' track labels do not count from them
		{"outsider", []string{"human"}, "queued", "agent", "direct", "state/queued"},
		{"outsider", []string{"improvement", "agent"}, "", "", "", ""},
	} {
		t.Run(fmt.Sprintf("%s %v", tc.poster, tc.labels), func(t *testing.T) {
			r := newRig(t, "issues")
			labels := tc.labels
			if tc.poster == "outsider" {
				labels = append(slices.Clone(labels), "priority/p0")
			}
			p := issuesOpen(r, tc.poster, "It breaks", "body", labels...)
			n := issuesNumber(p)
			issuesDeliver(r, "issues", p)
			task, ok := issuesCard(r, n)
			if ok != (tc.status != "") {
				t.Fatalf("card filed %v, want %v", ok, tc.status != "")
			}
			writes := tc.poster == writer
			if ok && (task.Status != tc.status || task.Kind != tc.kind || task.Track != tc.track || task.Author != tc.poster ||
				task.AuthorWriter != writes || task.Priority != 0) {
				t.Fatalf("card = %+v, want status %s kind %s track %q author %s writer %v priority 0", task, tc.status, tc.kind, tc.track, tc.poster, writes)
			}
			started := r.wf.Started()
			if want := map[bool][]string{true: {task.ID}}[tc.status == "queued"]; !slices.Equal(started, want) {
				t.Fatalf("started = %v, want %v", started, want)
			}
			got := issuesLabels(r, n)
			if tc.stateLabel != "" && !slices.Contains(got, tc.stateLabel) ||
				tc.stateLabel == "" && slices.ContainsFunc(got, func(l string) bool { return strings.HasPrefix(l, "state/") }) {
				t.Fatalf("labels = %v, want state label %q", got, tc.stateLabel)
			}
			if tc.poster == "outsider" && slices.ContainsFunc(got, func(l string) bool { return l == "agent" || l == "human" || l == "priority/p0" }) {
				t.Fatalf("labels = %v, want the outsider's agent, human and priority off", got)
			}
		})
	}
}

// The card block's budget_eur asks for a budget, else the card takes its
// track's: 5 EUR for a direct card. The project's card maximum and the
// policy's task maximum of 10 cap it. Lines outside the block are prose.
func TestTheCardBudgetIsTheBlocksCappedElseTheTracks(t *testing.T) {
	r := newRig(t, "issues")
	b := policy.Budget{TaskDefaultEUR: 5, PlanEUR: 8, TaskMaxEUR: 10, DayEUR: 20, MonthEUR: 50}
	for _, tc := range []struct {
		body    string
		project float64
		want    float64
	}{
		{"Build it.", 0, 5},
		{"Build it." + issuesBlock("budget_eur: 15"), 15, 10},
		{"Build it." + issuesBlock("budget_eur: 9"), 0, 9},
		{issuesBlock("budget_eur: 40"), 8, 8},
		{issuesBlock("budget_eur: 7", "rung: frontier", "rung_reason: subtle"), 0, 7},
		{issuesBlock("rung: frontier", "rung_reason: the queue code is subtle"), 0, 5},
		{"Budget: 7 EUR\nFix internal/factoryd/rolltask.go", 0, 5},
		{issuesBlock("budget_eur: 1"), 0, 1},
	} {
		p := seedProject(codeRepo)
		if tc.project > 0 {
			p.Budget = &policy.ProjectBudget{MonthEUR: 50, TaskMaxEUR: tc.project}
		}
		issuesProject(r, p, "maintenance", directTracks, b)
		pl := issuesOpen(r, writer, "Add X", tc.body, "agent")
		issuesDeliver(r, "issues", pl)
		if got, ok := issuesCard(r, issuesNumber(pl)); !ok || got.BudgetEUR != tc.want {
			t.Errorf("%q with project maximum %g: budget %g (%v), want %g", tc.body, tc.project, got.BudgetEUR, ok, tc.want)
		}
	}
}

// A card block the factory cannot read makes no card: the heal pass's
// read of the issue leaves one comment that names what it found and what
// to change, and the refused state label.
func TestAnUnreadableCardBlockFilesNoCard(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"unknown key", "Build it." + issuesBlock("sizee: small"), "the key `sizee`"},
		{"the size, which no card has", "Build it.\n\n```card\nsize: small\n```", "the key `size`"},
		{"unpinned image", "Build it." + issuesBlock("image: nope"), "pins no sandbox images"},
		{"rung without reason", "Build it." + issuesBlock("rung: cheap"), "gives no reason"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, "issues")
			is := r.fj.AddIssue(codeRepo, writer, "Build", tc.body, "agent")
			if err := r.in.ResyncIssues(context.Background()); err != nil {
				t.Fatal(err)
			}
			if c := issuesTaskCount(r); c != 0 {
				t.Fatalf("tasks = %d, want none", c)
			}
			is = r.fj.Issue(codeRepo, is.Number)
			if len(is.Comments) != 1 || !strings.Contains(is.Comments[0].Body, tc.want) || !strings.Contains(is.Comments[0].Body, "Edit the card block") {
				t.Fatalf("comments = %+v, want one naming %q and the edit", is.Comments, tc.want)
			}
			if !slices.Contains(is.Labels, factoryd.StateRefused) {
				t.Errorf("labels = %v, want %s", is.Labels, factoryd.StateRefused)
			}
		})
	}
}
