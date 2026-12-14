package intake_test

import (
	"context"
	"fmt"
	"log"
	"math"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// filingRepo is the code repository as the filing functions take it.
var filingRepo = kernel.Repo{Owner: "sf", Name: "ai-software-factory-code"}

// filingProject is the code project in force on r's store.
func filingProject(t *testing.T, r *rig) kernel.Project {
	t.Helper()
	p, ok, err := r.pg.ProjectByRepository(context.Background(), codeRepo)
	if err != nil || !ok {
		t.Fatalf("the code project: %v, %v", ok, err)
	}
	return p
}

// filingRefuse makes every row op (INSERT or UPDATE) on table of pg, where
// when holds, fail the way a store that is down does, until lift.
func filingRefuse(t *testing.T, pg *factoryd.PGStore, op, table, when string) (lift func()) {
	t.Helper()
	ctx := context.Background()
	name := "filing_refuse_" + table + "_" + strings.ToLower(op)
	lift = func() {
		if _, err := pg.DB().ExecContext(ctx, `DROP TRIGGER IF EXISTS `+name+` ON `+table); err != nil {
			t.Fatalf("lift %s: %v", name, err)
		}
	}
	lift()
	for _, q := range []string{
		`CREATE OR REPLACE FUNCTION filing_refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'the store is down'; END $$`,
		fmt.Sprintf(`CREATE TRIGGER %s BEFORE %s ON %s FOR EACH ROW WHEN (%s) EXECUTE FUNCTION filing_refuse()`, name, op, table, when),
	} {
		if _, err := pg.DB().ExecContext(ctx, q); err != nil {
			t.Fatalf("refuse %s: %v", name, err)
		}
	}
	t.Cleanup(lift)
	return lift
}

// filingCount is the count of pg's rows that query, a SELECT count(*),
// answers for args.
func filingCount(t *testing.T, pg *factoryd.PGStore, query string, args ...any) int {
	t.Helper()
	var n int
	if err := pg.DB().QueryRowContext(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

// filingEvents is the count of task id's events of kind.
func filingEvents(t *testing.T, pg *factoryd.PGStore, id, kind string) int {
	t.Helper()
	return filingCount(t, pg, `SELECT count(*) FROM events WHERE task_id = $1 AND kind = $2`, id, kind)
}

// filingIssue is a copy of issue n of the code repository, read under the
// fake's lock; nil for none.
func filingIssue(fj *forgetest.Forgejo, n int64) *forgetest.Issue {
	var out *forgetest.Issue
	repo := fj.Repo(codeRepo)
	fj.Edit(func() {
		for _, is := range repo.Issues {
			if is.Number == n {
				c := *is
				c.Labels, c.Comments = slices.Clone(is.Labels), slices.Clone(is.Comments)
				out = &c
			}
		}
	})
	return out
}

// filingIssues is the count of the code repository's issues.
func filingIssues(fj *forgetest.Forgejo) int {
	n, repo := 0, fj.Repo(codeRepo)
	fj.Edit(func() { n = len(repo.Issues) })
	return n
}

// FileAgentTask's cards (the API's, SigNoz alerts') are queued on the
// direct track of the project's process with its class, record their
// card_created and are started; a project with no direct track files none.
func TestFileAgentTaskEntersTheDirectTrack(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, "filing")
	p := filingProject(t, r)
	tl := newTimeline(t, r.pg)
	got, ref, err := factoryd.FileAgentTask(ctx, r.pg, r.f, r.wf, tl, p, factoryd.BriefText{Title: "Fix it", Body: "body"}, []string{"agent"},
		kernel.Task{ID: "t-api", Source: "api", Author: r.fj.BotUser})
	if err != nil || ref.Number != 1 {
		t.Fatal(ref, err)
	}
	row, _, err := r.pg.Task(ctx, "t-api")
	if err != nil || got.Kind != "agent" || got.Status != "queued" || got.Track != policy.TrackDirect || got.Process != "maintenance" ||
		!slices.Equal(got.RequiredCapabilities, []string{policy.ClassCoder}) || !slices.Equal(row.RequiredCapabilities, []string{policy.ClassCoder}) ||
		row.IssueNumber != 1 {
		t.Fatalf("task = %+v, row %+v (%v)", got, row, err)
	}
	if is := filingIssue(r.fj, 1); is == nil || !slices.Equal(is.Labels, []string{"agent", "state/queued"}) || !slices.Equal(r.wf.Started(), []string{"t-api"}) {
		t.Fatalf("issue %+v, started %v", is, r.wf.Started())
	}
	if n := filingEvents(t, r.pg, "t-api", factoryd.EventCardCreated); n != 1 {
		t.Fatalf("%d card_created rows, want 1", n)
	}
	p.Tracks = policy.Tracks{}
	if _, _, err := factoryd.FileAgentTask(ctx, r.pg, r.f, r.wf, tl, p, factoryd.BriefText{Title: "x", Body: "y"}, nil, kernel.Task{ID: "t-none"}); err == nil ||
		err.Error() != "project code follows no process with a direct track" {
		t.Fatalf("no direct track: %v", err)
	}
	if n := filingIssues(r.fj); n != 1 {
		t.Fatalf("%d issues, want no second one for the refused card", n)
	}
}

// A card whose issue cannot take its labels is filed all the same: the
// failed label write is logged, and the card, its issue and its start
// stand.
func TestACardWhoseIssueCannotBeLabelledIsFiledAllTheSame(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, "filing")
	var logs strings.Builder
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	r.fj.FailTimes("PUT /api/v1/repos/"+codeRepo+"/issues/1/labels", 1, http.StatusInternalServerError, `{"message":"labels are down"}`)
	got, ref, err := factoryd.FileAgentTask(ctx, r.pg, r.f, r.wf, newTimeline(t, r.pg), filingProject(t, r), factoryd.BriefText{Title: "Fix it", Body: "body"},
		[]string{"agent"}, kernel.Task{ID: "t-unlabelled", Source: "api", Author: r.fj.BotUser})
	if err != nil || ref.Number != 1 || got.IssueNumber != 1 || got.Status != "queued" {
		t.Fatalf("FileAgentTask = %+v, %+v, %v; want the queued card on issue 1", got, ref, err)
	}
	if _, ok, err := r.pg.Task(ctx, "t-unlabelled"); err != nil || !ok {
		t.Fatalf("the stored card: %v, %v", ok, err)
	}
	if is := filingIssue(r.fj, 1); is == nil || is.State != "open" || len(is.Labels) != 0 || !slices.Equal(r.wf.Started(), []string{"t-unlabelled"}) {
		t.Fatalf("issue %+v, started %v; want issue 1 open without labels and the card started", is, r.wf.Started())
	}
	if !strings.Contains(logs.String(), "task t-unlabelled: label issue 1: ") || !strings.Contains(logs.String(), "labels are down") {
		t.Fatalf("log %q, want the failed label write of issue 1 named", logs.String())
	}
}

// A roll runs the direct track's class with no process of its own, outside
// the work bound, so it records no card_created; a human card has neither
// track nor process and starts no workflow.
func TestARollRunsOutsideTheBound(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, "filing")
	tl := newTimeline(t, r.pg)
	got, _, err := factoryd.FileAgentTask(ctx, r.pg, r.f, r.wf, tl, filingProject(t, r), factoryd.BriefText{Title: "roll abc", Body: "body"}, nil,
		kernel.Task{ID: "t-roll", Source: factoryd.SourceRoll})
	if err != nil {
		t.Fatal(err)
	}
	if is := filingIssue(r.fj, 1); got.Status != "queued" || got.Track != policy.TrackDirect || got.Process != "" || !factoryd.IsUnbound(got) ||
		!slices.Equal(got.RequiredCapabilities, []string{policy.ClassCoder}) || is == nil ||
		!slices.Equal(is.Labels, []string{"state/queued"}) || !slices.Equal(r.wf.Started(), []string{"t-roll"}) {
		t.Fatalf("roll = %+v, issue %+v, started %v", got, is, r.wf.Started())
	}
	if n := filingEvents(t, r.pg, "t-roll", factoryd.EventCardCreated); n != 0 {
		t.Fatalf("%d card_created rows for a roll, want none", n)
	}
	got, ref, err := factoryd.FileHumanCard(ctx, r.pg, r.f, filingRepo, factoryd.BriefText{Title: "config", Body: "body"}, []string{"human"},
		kernel.Task{ID: "t-h", Source: factoryd.SourceConfig},
		factoryd.HumanAsk{Q: factoryd.HumanQuestion{Ask: "Config?", Why: "w", Info: "i"}, By: "factoryd", Asker: factoryd.SourceConfig, Via: factoryd.ViaFactoryd})
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "waiting-agent" || got.Track != "" || got.Process != "" || len(got.RequiredCapabilities) != 0 || len(r.wf.Started()) != 1 ||
		ref.Number != 0 || filingIssues(r.fj) != 1 {
		t.Fatalf("human card = %+v on #%d, started %v, %d issues; want one waiting for its face with no issue", got, ref.Number, r.wf.Started(), filingIssues(r.fj))
	}
}

// FileTask files no human card: one asks for its ask through
// FileHumanCard, and nothing is filed.
func TestFileTaskRefusesAHumanCard(t *testing.T) {
	r := newRig(t, "filing")
	_, _, err := factoryd.FileTask(context.Background(), r.pg, r.f, filingRepo, factoryd.BriefText{Title: "config", Body: "body"}, nil,
		kernel.Task{ID: "t-h", Kind: "human"})
	if err == nil || err.Error() != "task t-h is a human card: FileHumanCard files it with its ask" {
		t.Fatalf("FileTask = %v, want the refusal naming FileHumanCard", err)
	}
	if n, tasks := filingIssues(r.fj), filingCount(t, r.pg, `SELECT count(*) FROM tasks`); n != 0 || tasks != 0 {
		t.Fatalf("issues %d, tasks %d; want nothing filed", n, tasks)
	}
}

// The schema refuses an agent card without a track, so no source files one
// undecided, and FileTask closes the issue it filed for the row the store
// refused: no issue stands open without its card.
func TestFileTaskClosesTheIssueOfAnAgentCardTheStoreRefuses(t *testing.T) {
	r := newRig(t, "filing")
	_, _, err := factoryd.FileTask(context.Background(), r.pg, r.f, filingRepo, factoryd.BriefText{Title: "config", Body: "body"}, []string{"agent"},
		kernel.Task{ID: "t-a", Source: factoryd.SourceConfig, Kind: "agent", Status: "queued"})
	if err == nil || !strings.Contains(err.Error(), "tasks_agent_track") {
		t.Fatalf("FileTask = %v, want the track refusal", err)
	}
	if is, tasks := filingIssue(r.fj, 1), filingCount(t, r.pg, `SELECT count(*) FROM tasks`); is == nil || is.State != "closed" || filingIssues(r.fj) != 1 || tasks != 0 {
		t.Fatalf("issue %+v, %d issues, tasks %d; want issue #1 filed and closed, no card", is, filingIssues(r.fj), tasks)
	}
}

// A card for a pull request factoryd opened outside any card's workflow
// enters like a roll, whatever its source: the issue filed and labelled,
// the row inserted queued on the direct track's class with no process and
// the pull request linked, outside the work bound (no card_created), the
// workflow started once.
func TestFactoryPRCardsEnterLikeARoll(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, "filing")
	p, tl := filingProject(t, r), newTimeline(t, r.pg)
	for i, source := range []string{factoryd.SourceGitHubSync, factoryd.SourceSchemaCopy, factoryd.SourceTemplateUpdate} {
		t.Run(source, func(t *testing.T) {
			id := "t-" + source
			got, ref, err := factoryd.FileFactoryPRTask(ctx, r.pg, r.f, r.wf, tl, budget, p, factoryd.BriefText{Title: "Schema copies for abc123", Body: "body"},
				[]string{"improvement"}, kernel.Task{ID: id, Source: source}, 9, "")
			if err != nil {
				t.Fatal(err)
			}
			want := int64(i + 1)
			if got.PRNumber != 9 || got.IssueNumber != want || ref.Number != want {
				t.Fatalf("task = %+v on ref #%d, want pull request 9 on issue #%d", got, ref.Number, want)
			}
			row, _, err := r.pg.Task(ctx, id)
			if err != nil || row.PRNumber != 9 || row.IssueNumber != want || row.Kind != "agent" || row.Status != "queued" || row.Source != source ||
				row.Track != policy.TrackDirect || row.Process != "" || !factoryd.IsUnbound(row) || !slices.Equal(row.RequiredCapabilities, []string{policy.ClassCoder}) {
				t.Fatalf("stored row = %+v (%v), want the roll's entry with pull request 9 linked", row, err)
			}
			if is := filingIssue(r.fj, want); is == nil || !slices.Equal(is.Labels, []string{"improvement", "state/queued"}) {
				t.Fatalf("issue %+v, want its labels and state", is)
			}
			if started := r.wf.Started(); len(started) != i+1 || started[i] != id {
				t.Fatalf("started %v, want %s started once", started, id)
			}
			if n := filingEvents(t, r.pg, id, factoryd.EventCardCreated); n != 0 {
				t.Fatalf("%d card_created rows, want none outside the work bound", n)
			}
		})
	}
}

// A factory pull request card is refused before its issue when asked for
// no pull request. A store that refuses the insert leaves no row and starts
// no run, and the issue filed for it is closed. The row is inserted with
// its pull request linked, in one statement: no update of a card follows.
func TestFileFactoryPRTaskInsertsThePullRequestWithTheRow(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, "filing")
	p := filingProject(t, r)
	file := func(id, source string, pr int64) error {
		_, _, err := factoryd.FileFactoryPRTask(ctx, r.pg, r.f, r.wf, nil, budget, p, factoryd.BriefText{Title: "title", Body: "body"}, nil,
			kernel.Task{ID: id, Source: source}, pr, "")
		return err
	}
	if err := file("t0", factoryd.SourceSchemaCopy, 0); err == nil || err.Error() != "a schema-copy card needs its pull request" || filingIssues(r.fj) != 0 {
		t.Fatalf("err %v, %d issues: want the refusal before any issue", err, filingIssues(r.fj))
	}
	lift := filingRefuse(t, r.pg, "INSERT", "tasks", "true")
	if err := file("t1", factoryd.SourceTemplateUpdate, 9); err == nil || !strings.Contains(err.Error(), "the store is down") {
		t.Fatalf("err %v, want the refused insert's error", err)
	}
	if tasks := filingCount(t, r.pg, `SELECT count(*) FROM tasks`); tasks != 0 || len(r.wf.Started()) != 0 {
		t.Fatalf("tasks %d, started %v: a refused insert leaves no card", tasks, r.wf.Started())
	}
	if is := filingIssue(r.fj, 1); is == nil || is.State != "closed" {
		t.Fatalf("issue %+v, want the refused card's issue closed", is)
	}
	lift()
	filingRefuse(t, r.pg, "UPDATE", "tasks", "true")
	if err := file("t1", factoryd.SourceTemplateUpdate, 9); err != nil {
		t.Fatal(err)
	}
	if row, _, err := r.pg.Task(ctx, "t1"); err != nil || row.PRNumber != 9 || row.IssueNumber != 2 || !slices.Equal(r.wf.Started(), []string{"t1"}) {
		t.Fatalf("row %+v (%v), started %v: want the row inserted with pull request #9 on #2", row, err, r.wf.Started())
	}
}

// A factory pull request card runs no session, only its model gates, so it
// is filed with the policy's task default. The review's largest call and
// the audit's like call each take a hold the budget covers.
func TestAFactoryPRCardFundsItsGates(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, "filing")
	p := filingProject(t, r)
	for _, source := range []string{factoryd.SourceGitHubSync, factoryd.SourceSchemaCopy, factoryd.SourceTemplateUpdate, factoryd.SourceRevert} {
		id := "t-gates-" + source
		card, _, err := factoryd.FileFactoryPRTask(ctx, r.pg, r.f, r.wf, nil, budget, p, factoryd.BriefText{Title: "title", Body: "body"}, nil,
			kernel.Task{ID: id, Source: source}, 9, "")
		if err != nil {
			t.Fatal(err)
		}
		if row, _, _ := r.pg.Task(ctx, id); card.BudgetEUR != 1.5 || row.BudgetEUR != 1.5 {
			t.Fatalf("%s: card %v EUR, row %v EUR, want the policy's task default of 1.5", source, card.BudgetEUR, row.BudgetEUR)
		}
		if _, err := r.pg.DB().ExecContext(ctx, `UPDATE tasks SET status = 'in-review' WHERE id = $1`, id); err != nil {
			t.Fatal(err)
		}
		// 48 KiB of diff and 16 KiB of prompt, a token a byte: 65536 in at
		// 3e-6 and 18432 out at 1.5e-5 EUR
		call := policy.HoldRequest{TaskID: id, Kind: policy.KindModel, Ref: "big", Bytes: policy.DefaultReviewDiffKiB<<10 + 16<<10,
			Price: policy.Price{In: 3e-6, Out: 1.5e-5, MaxOutput: 32768}, WantOut: 2048 + 16384, DayEUR: 20, MonthEUR: 50, ProjectEUR: math.Inf(1)}
		review, err := policy.TakeHold(ctx, r.pg.DB(), call)
		if err != nil || review.MaxOut != call.WantOut || math.Abs(review.EUR-0.473088) > 1e-9 {
			t.Fatalf("%s: the review's hold = (%+v, %v), want 0.473088 EUR for all %d output tokens", source, review, err, call.WantOut)
		}
		if audit, err := policy.TakeHold(ctx, r.pg.DB(), call); err != nil || audit.MaxOut != call.WantOut {
			t.Fatalf("%s: the audit's hold beside the review's = (%+v, %v), want all %d output tokens", source, audit, err, call.WantOut)
		}
	}
}
