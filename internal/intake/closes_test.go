package intake_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// eventsIssue files an issue on the code repository and answers its
// number.
func eventsIssue(r *rig) int64 {
	return r.fj.AddIssue(codeRepo, writer, "A card", "its work").Number
}

// eventsClose closes issue n as closer on the fake and delivers the
// webhook of that close.
func eventsClose(t *testing.T, r *rig, n int64, closer string) {
	t.Helper()
	r.fj.Close(codeRepo, n, closer)
	eventsDeliver(t, r, "issues", eventsIssueClosed(n, closer))
}

// eventsFactoryClosed records factoryd's own close of card id's issue n,
// with body.
func eventsFactoryClosed(t *testing.T, r *rig, id string, n int64, body string) {
	t.Helper()
	if _, err := r.pg.InsertIntakeEvent(context.Background(), factoryd.IntakeEvent{TaskID: id, Kind: factoryd.IntakeFactoryClosed,
		Author: factoryd.FactoryDecider, CommentID: n, Body: body}); err != nil {
		t.Fatal(err)
	}
}

// eventsSignalsOf are the rig's signals to card id.
func eventsSignalsOf(r *rig, id string) []string {
	return slices.DeleteFunc(eventsSignals(r), func(s string) bool { return !strings.HasPrefix(s, id+" ") })
}

// eventsDeletes are the rig's DELETE requests so far.
func eventsDeletes(r *rig) []string {
	var out []string
	for _, q := range r.fj.Requests() {
		if q.Method == "DELETE" {
			out = append(out, q.Path)
		}
	}
	return out
}

// Closing the issue ends or signals the card only from someone who
// writes, or from factoryd's bot where factoryd recorded the close; a
// trusted close of a failed card ends it closed and keeps its branch for
// the sweep, a live card's signals its workflow, a human card ends closed
// for its case's answer. The stored reason is the close answer, else the
// close record.
func TestClosingAnIssueEndsOrSignalsItsCard(t *testing.T) {
	r := newRig(t, "events")
	ctx := context.Background()
	for _, tc := range []struct {
		id, kind, status, closer, after string
		recorded, answered              bool
		reason                          string
		signals                         []string
	}{
		{id: "failed-writer", status: "failed", closer: writer, after: "closed", reason: "closed in Forgejo by sebastian"},
		{id: "failed-bot-recorded", status: "failed", closer: r.fj.BotUser, recorded: true, after: "closed", reason: "This card ended failed, so its issue closes."},
		{id: "failed-bot", status: "failed", closer: r.fj.BotUser, after: "failed"},
		{id: "failed-mallory", status: "failed", closer: "mallory", after: "failed"},
		{id: "done-writer", status: "done", closer: writer, after: "done", signals: []string{"done-writer issue_closed sebastian #0: "}},
		{id: "running-writer", status: "running", closer: writer, after: "running", signals: []string{"running-writer issue_closed sebastian #0: "}},
		{id: "review-writer", status: "in-review", closer: writer, after: "in-review", signals: []string{"review-writer issue_closed sebastian #0: "}},
		{id: "waiting-mallory", status: "waiting-human", closer: "mallory", after: "waiting-human"},
		{id: "waiting-reader", status: "waiting-human", closer: reader, after: "waiting-human"},
		{id: "waiting-bot-recorded", status: "waiting-human", closer: r.fj.BotUser, recorded: true, after: "waiting-human",
			signals: []string{"waiting-bot-recorded issue_closed factory-agent #0: "}},
		{id: "human-writer", kind: "human", status: "waiting-human", closer: writer, after: "closed", reason: "closed in Forgejo by sebastian"},
		{id: "human-answered", kind: "human", status: "waiting-human", closer: writer, answered: true, after: "closed", reason: "closed by sebastian: Done by hand."},
	} {
		n := eventsIssue(r)
		eventsCard(t, r, kernel.Task{ID: tc.id, Kind: tc.kind, Status: tc.status, IssueNumber: n})
		if tc.kind == "human" {
			if _, _, err := r.pg.OpenCase(ctx, factoryd.Case{TaskID: tc.id, Repository: codeRepo, Kind: factoryd.CaseHumanCard, StateKey: "ask",
				Status: factoryd.CaseOpen, Problem: "Do it by hand", Facts: map[string]any{"ends": "closed"}}); err != nil {
				t.Fatal(err)
			}
		}
		if tc.answered {
			if _, err := r.in.RecordCloseAnswer(ctx, tc.id, writer, "Done by hand. Twice."); err != nil {
				t.Fatal(err)
			}
		}
		if tc.recorded {
			eventsFactoryClosed(t, r, tc.id, n, "This card ended failed, so its issue closes.")
		}
		eventsClose(t, r, n, tc.closer)
		if got := eventsTask(t, r, tc.id); got.Status != tc.after || got.ClosingReason != tc.reason || !slices.Equal(eventsSignalsOf(r, tc.id), tc.signals) {
			t.Errorf("%s closed by %s: status %q for %q, signals %q; want %q for %q, %q",
				tc.id, tc.closer, got.Status, got.ClosingReason, eventsSignalsOf(r, tc.id), tc.after, tc.reason, tc.signals)
		}
	}
	if d := eventsDeletes(r); len(d) != 0 {
		t.Errorf("deletes %q, want the failed cards' branches kept for the sweep", d)
	}
}

// A human-lane card has no workflow: its issue closed by a writer
// finishes it done, mirrored on the label; a reader's close does nothing.
// A bot close counts only where factoryd recorded it, for an agent card
// and a human card alike.
func TestAHumanCardEndsOnATrustedClose(t *testing.T) {
	r := newRig(t, "events")
	for _, tc := range []struct {
		id, closer string
		recorded   bool
		want       string
	}{
		{"t-reader", reader, false, "waiting-human"},
		{"t-writer", writer, false, "done"},
		{"t-bot", r.fj.BotUser, false, "waiting-human"},
		{"t-bot-recorded", r.fj.BotUser, true, "done"},
	} {
		n := eventsIssue(r)
		eventsCard(t, r, kernel.Task{ID: tc.id, Kind: "human", Status: "waiting-human", IssueNumber: n})
		if tc.recorded {
			eventsFactoryClosed(t, r, tc.id, n, "")
		}
		eventsClose(t, r, n, tc.closer)
		if got := eventsTask(t, r, tc.id).Status; got != tc.want {
			t.Errorf("%s: status %q, want %q", tc.id, got, tc.want)
		}
		if tc.want == "done" && !slices.Contains(r.fj.Issue(codeRepo, n).Labels, "state/done") {
			t.Errorf("%s: labels %q, want state/done", tc.id, r.fj.Issue(codeRepo, n).Labels)
		}
	}
	if got := eventsSignals(r); len(got) != 0 {
		t.Fatalf("signals %q, want none: the human lane has no workflow", got)
	}
}

// A re-filed issue holds two cards, one final, one live: the close
// webhook reaches the live one, and its issue_closed row lands on it.
func TestAnIssueCloseSignalsTheLiveCardOfARefiledIssue(t *testing.T) {
	r := newRig(t, "events")
	at := time.Date(2026, 11, 4, 9, 0, 0, 0, time.UTC)
	n := eventsIssue(r)
	eventsCard(t, r, kernel.Task{ID: "t-old", Status: "done", IssueNumber: n, CreatedAt: at})
	eventsCard(t, r, kernel.Task{ID: "t-live", Status: "in-review", IssueNumber: n, CreatedAt: at.Add(time.Hour)})
	eventsClose(t, r, n, writer)
	if got := eventsSignals(r); !slices.Equal(got, []string{"t-live issue_closed sebastian #0: "}) {
		t.Fatalf("signals %q, want the live card's", got)
	}
	if rows := eventsRecorded(t, r, "t-live"); len(rows) != 1 || rows[0].Kind != "issue_closed" || len(eventsRecorded(t, r, "t-old")) != 0 {
		t.Fatalf("intake events %+v, want the close on the live card alone", rows)
	}
}

// An ended card's issue closed is a row on the card's events, by its
// closer through the webhook: the monitor reads it.
func TestAnEndedCardsIssueCloseIsARow(t *testing.T) {
	r := newRig(t, "events")
	n := eventsIssue(r)
	eventsCard(t, r, kernel.Task{ID: "t-pr", Kind: "human", Status: "done", Source: factoryd.SourceSchemaCopy, PRNumber: 5, IssueNumber: n})
	eventsClose(t, r, n, writer)
	if rows := eventsRows(t, r, "t-pr", ""); len(rows) != 1 || rows[0].Kind != factoryd.EventIssueClosed || rows[0].Actor != writer || rows[0].Via != factoryd.ViaWebhook {
		t.Fatalf("rows %+v, want the issue's close by sebastian through the webhook", rows)
	}
}

// A merged card's issue closes with its own merge, a close the webhook
// tells from no human's: the close leaves the merged card merged and
// signals nothing. The console's Close ends it through CloseMerged with
// the closer.
func TestClosingAMergedCardEndsItThroughCloseMerged(t *testing.T) {
	r := newRig(t, "events")
	var closed []string
	r.in.CloseMerged = func(_ context.Context, id, closer string) error {
		closed = append(closed, id+" by "+closer)
		return nil
	}
	n := eventsIssue(r)
	eventsCard(t, r, kernel.Task{ID: "t1", Status: "merged", IssueNumber: n, PRNumber: 7})
	eventsCard(t, r, kernel.Task{ID: "t2", Status: "merged", IssueNumber: eventsIssue(r), PRNumber: 8})
	eventsClose(t, r, n, writer)
	if len(closed) != 0 || len(eventsSignals(r)) != 0 || eventsTask(t, r, "t1").Status != "merged" {
		t.Fatalf("the issue's close: closed %q, signals %q, status %s; want the card left merged", closed, eventsSignals(r), eventsTask(t, r, "t1").Status)
	}
	if err := r.in.CloseCard(context.Background(), "t2", "alice"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(closed, []string{"t2 by alice"}) || len(eventsSignals(r)) != 0 {
		t.Fatalf("closed %q, signals %q; want t2 by alice and no signal", closed, eventsSignals(r))
	}
}

// The console's Close of a card without an issue ends it in the store
// alone, with no Forgejo call: a failed card closes for the recorded close
// answer's first sentence and its closer, a human card ends done, and a
// card waiting through its workflow is signalled as by an issue close.
func TestClosingACardWithoutAnIssue(t *testing.T) {
	r := newRig(t, "events")
	ctx := context.Background()
	cases := []struct{ id, kind, status, after, reason string }{
		{"t-failed", "agent", "failed", "closed", "closed by sebastian: Moved to the local plan."},
		{"t-waiting", "agent", "waiting-human", "waiting-human", ""},
		{"t-human", "human", "waiting-human", "done", ""},
	}
	for _, tc := range cases {
		eventsCard(t, r, kernel.Task{ID: tc.id, Kind: tc.kind, Status: tc.status})
		if _, err := r.in.RecordCloseAnswer(ctx, tc.id, writer, "Moved to the local plan. It lands there."); err != nil {
			t.Fatal(err)
		}
	}
	before := len(r.fj.Requests())
	for _, tc := range cases {
		err := r.in.CloseCard(ctx, tc.id, writer)
		if got := eventsTask(t, r, tc.id); err != nil || got.Status != tc.after || got.ClosingReason != tc.reason {
			t.Errorf("close %s: %v, status %q for %q, want %q for %q", tc.id, err, got.Status, got.ClosingReason, tc.after, tc.reason)
		}
	}
	if got := eventsSignals(r); !slices.Equal(got, []string{"t-waiting issue_closed sebastian #0: "}) || len(r.fj.Requests()) != before {
		t.Fatalf("signals %q, %d Forgejo requests; want the waiting card's issue_closed alone and none", got, len(r.fj.Requests())-before)
	}
}

// eventsCriteria are a plan's three criteria: two tests and the suite
// staying green.
var eventsCriteria = []factoryd.PlanCriterion{
	{ID: "links_crud", Kind: factoryd.CriterionTest, Promise: "A link made through the API is kept.", Claim: "a link created through the API is stored",
		Inputs: "POST /api/links with a url", Expected: "201 and the row in the store", Suite: "internal/links", Name: "TestCreateLink"},
	{ID: "redirect_302", Kind: factoryd.CriterionTest, Promise: "A short link sends its visitor on.", Claim: "a slug redirects",
		Inputs: "GET /abc", Expected: "302", Suite: "internal/links", Name: "TestRedirect"},
	{ID: "all_green", Kind: factoryd.CriterionInvariant, Promise: "The existing tests stay green.", Suite: "./..."},
}

// eventsPlan is round one of a link shortener's plan: its foundation,
// links and redirects cards, with criteria when criteria is set and the
// outline of a later round when later is.
func eventsPlan(criteria, later bool) factoryd.Plan {
	p := factoryd.Plan{Spec: &factoryd.Spec{Outcome: "A link shortener."}, Summary: "The foundation, then links and redirects.", Round: 1,
		Cards: []factoryd.PlanCard{
			{Key: "foundation", Role: factoryd.RoleFoundation, Title: "Foundation", Why: "One layout.", Summary: "The layout.", Brief: "Lay out the server.",
				Directories: []string{"cmd/server"}, Acceptance: []factoryd.PlanItem{{Criterion: "all_green", Text: "go test ./... passes"}}, Round: 1},
			{Key: "links-api", Role: factoryd.RoleFeature, Title: "Links API", Why: "Links.", Summary: "The API.", Brief: "Create links.",
				Directories: []string{"internal/links"}, Acceptance: []factoryd.PlanItem{{Criterion: "links_crud", Text: "POST /api/links answers 201"}}, Round: 1},
			{Key: "redirects", Role: factoryd.RoleFeature, Title: "Redirects", Why: "Redirects.", Summary: "The redirect.", Brief: "Redirect a slug.",
				DependsOn: []string{"links-api"}, Directories: []string{"internal/links"}, Acceptance: []factoryd.PlanItem{{Criterion: "redirect_302", Text: "GET /abc answers 302"}}, Round: 1},
		}}
	if criteria {
		p.Criteria = eventsCriteria
	}
	if later {
		p.Outline = []string{"click stats", "the acceptance tests"}
	}
	return p
}

// A trusted close of a done plan's issue ends the plan closed and signals
// nothing, once no criterion holds production; otherwise the plan stays
// done and its issue opens again. Factoryd's own close of a plan with no
// later round leaves it done.
func TestClosingADonePlansIssue(t *testing.T) {
	r := newRig(t, "events")
	ctx := context.Background()
	for _, tc := range []struct {
		name, closer, after, reason string
		criteria, later, recorded   bool
	}{
		{name: "between-rounds", criteria: true, later: true, closer: writer, after: "closed", reason: "closed in Forgejo by sebastian"},
		{name: "between-rounds-recorded", criteria: true, later: true, closer: r.fj.BotUser, recorded: true, after: "closed", reason: "Closing pull request #3: superseded."},
		{name: "between-rounds-bot", criteria: true, later: true, closer: r.fj.BotUser, after: "done"},
		{name: "between-rounds-stranger", criteria: true, later: true, closer: "mallory", after: "done"},
		{name: "last-round-free", closer: writer, after: "closed", reason: "closed in Forgejo by sebastian"},
		{name: "last-round-criteria", criteria: true, closer: writer, after: "done"},
		{name: "last-round-recorded", closer: r.fj.BotUser, recorded: true, after: "done"},
	} {
		n := eventsIssue(r)
		id := "t-" + tc.name
		eventsCard(t, r, kernel.Task{ID: id, Status: "done", Track: policy.TrackPlan, IssueNumber: n})
		plan, err := json.Marshal(eventsPlan(tc.criteria, tc.later))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.pg.AddPlanRevision(ctx, id, plan, "sha-1"); err != nil {
			t.Fatal(err)
		}
		// a merged card makes the plan hold production
		eventsCard(t, r, kernel.Task{ID: id + "-card", Parent: id, Source: factoryd.SourcePlan, PlanKey: "foundation", Status: "done"})
		if err := r.pg.SetTaskMergeCommit(ctx, id+"-card", "abc"); err != nil {
			t.Fatal(err)
		}
		if tc.recorded {
			eventsFactoryClosed(t, r, id, n, "Closing pull request #3: superseded. This card ends with it.")
		}
		eventsClose(t, r, n, tc.closer)
		if got := eventsTask(t, r, id); got.Status != tc.after || got.ClosingReason != tc.reason || len(eventsSignals(r)) != 0 {
			t.Errorf("%s: status %q for %q, signals %q; want %q for %q and none", tc.name, got.Status, got.ClosingReason, eventsSignals(r), tc.after, tc.reason)
		}
		if state := r.fj.Issue(codeRepo, n).State; tc.name == "last-round-criteria" && state != "open" {
			t.Errorf("%s: issue %s, want it open again", tc.name, state)
		}
	}
}

// A close that counts on a human card of a SigNoz alert judges the alert:
// real when a writer closes the issue as fixed, noise when they labelled
// it noise first. The heal pass reads the close off the issue's timeline.
func TestAHumanLaneAlertIsJudgedByItsClose(t *testing.T) {
	r := newRig(t, "events")
	ctx := context.Background()
	const infra = "sf/ai-software-factory-infra"
	r.fj.AddRepo(infra, map[string]string{"README.md": "infra\n"})
	r.fj.Grant(infra, r.fj.BotUser, "write")
	r.fj.Grant(infra, registrarUser, "admin")
	r.fj.Grant(infra, writer, "write")
	if _, err := r.f.EnsureLabels(ctx, "sf", "ai-software-factory-infra", factoryd.ProjectIssueLabels(directTracks)); err != nil {
		t.Fatal(err)
	}
	project := seedProject(infra)
	project.Agents, project.Process = policy.AgentsNone, ""
	r.setPolicy(treeOf(directTracks, map[string]policy.ProjectConfig{codeProject: seedProject(codeRepo), "ai-software-factory-infra": project}))
	for _, tc := range []struct {
		labels  []string
		verdict string
	}{
		{[]string{"bug", "human"}, factoryd.VerdictReal},
		{[]string{"bug", "human", factoryd.LabelNoise}, factoryd.VerdictNoise},
	} {
		n := r.fj.AddIssue(infra, r.fj.BotUser, "5xx above 5 %", "the alert", tc.labels...).Number
		id, fp := fmt.Sprintf("t-%d", n), fmt.Sprintf("fp%d", n)
		eventsCard(t, r, kernel.Task{ID: id, Kind: "human", Status: "waiting-human", Repository: infra, IssueNumber: n, Source: factoryd.SourceAlert})
		if _, err := r.pg.InsertAlert(ctx, factoryd.Alert{Kind: factoryd.AlertSigNoz, TaskID: id, Fingerprint: fp}); err != nil {
			t.Fatal(err)
		}
		r.fj.Close(infra, n, writer)
		if err := r.in.Resync(ctx, eventsTask(t, r, id)); err != nil {
			t.Fatal(err)
		}
		a, _, err := r.pg.AlertByFingerprint(ctx, factoryd.AlertSigNoz, fp)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := a.Verdict+" by "+a.ResolvedBy+", "+eventsTask(t, r, id).Status, tc.verdict+" by sebastian, done"; got != want {
			t.Errorf("%s labelled %q: %s, want %s", fp, tc.labels, got, want)
		}
	}
}
