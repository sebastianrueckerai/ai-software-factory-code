package routines_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// The live toggle read when the run fires decides what it files: a routine
// the human flipped to run on its own files an agent card, one flipped to
// need the human files a human card, the undo follows the config again,
// and a routine that files a pull request ignores the toggle.
func TestTheNeedsMeToggleDecidesWhatARunFiles(t *testing.T) {
	no, yes := false, true
	ctx := t.Context()

	// the weekly bump, a human routine, flipped to run on its own
	w := newWorld(t, bumpAsHuman(t), nil)
	svc := w.routines(&fakeSchedules{})
	w.repo()
	if err := svc.NeedsMe(ctx, codeProject, "weekly-bump", &no, "sebastian"); err != nil {
		t.Fatal(err)
	}
	res, err := w.run(codeProject, "weekly-bump", "cron", at)
	if err != nil {
		t.Fatal(err)
	}
	card := w.oneCard()
	if card.Kind != "agent" || card.Status != "queued" || card.Source != kernel.SourceRoutine || card.IssueNumber == 0 {
		t.Fatalf("the flipped bump's run filed %+v (%+v), want an agent card on an issue", res, card)
	}
	if first := strings.SplitN(card.Objective, "\n\n", 2)[0]; first != "Update the fixed versions of outside software every week" {
		t.Errorf("the card's title %q, want the routine's", first)
	}
	issues := w.fj.Repo("sf/" + codeProject).Issues
	if len(issues) != 1 || !slices.Equal(issues[0].Labels, []string{"routine", "state/queued"}) {
		t.Fatalf("the issue %+v, want the one issue labelled routine and state/queued", issues)
	}
	if !strings.HasSuffix(issues[0].Body, factoryd.RoutineProvenance+"weekly-bump · run 1") {
		t.Errorf("the issue does not name the routine and run:\n%s", issues[0].Body)
	}
	if ev := w.events(); len(ev) != 1 || ev[0].detail["poke"] == nil {
		t.Fatalf("the run's events %+v, want the poke the inbox hears", ev)
	}

	// the audit, an agent routine, flipped to need the human
	if err := svc.NeedsMe(ctx, codeProject, "audit", &yes, "sebastian"); err != nil {
		t.Fatal(err)
	}
	if res, err := w.run(codeProject, "audit", "merges", at.Add(time.Minute)); err != nil ||
		res.Outcome != "filed" || res.TaskID == "" || res.Issue != 0 {
		t.Fatalf("the flipped audit's run %+v (%v), want a human card with no issue", res, err)
	}
	cards := w.taskRows()
	if len(cards) != 2 {
		t.Fatalf("tasks %+v, want the agent card and the human card", cards)
	}
	for _, c := range cards {
		if c.kind == "human" && (c.status != "waiting-agent" || c.source != kernel.SourceRoutine || c.author != w.f.BotUser) {
			t.Fatalf("the flipped audit's card %+v, want it waiting for the face under the bot", c)
		}
	}

	// the undo follows the config again; the bump's agent card ends, so the
	// hold no longer stops the next run
	w.closeCards()
	if err := svc.NeedsMe(ctx, codeProject, "weekly-bump", nil, ""); err != nil {
		t.Fatal(err)
	}
	if res, err := w.run(codeProject, "weekly-bump", "cron", at.Add(7*24*time.Hour)); err != nil ||
		res.Outcome != "filed" || res.Issue != 0 {
		t.Fatalf("the undone bump's run %+v (%v), want a human card", res, err)
	}
	if err := svc.NeedsMe(ctx, codeProject, "weekly-bump", &no, "sebastian"); err != nil {
		t.Fatal(err)
	}
	if st, err := w.pg.RoutineState(ctx, codeProject, "weekly-bump"); err != nil || st.NeedsMe == nil || *st.NeedsMe || st.NeedsMeBy != "sebastian" {
		t.Fatalf("the toggle's row %+v (%v), want the side with who set it", st, err)
	}
}

// closeCards ends every open card, as their sessions ending do to the
// hold rule (a routine card that is final holds no run).
func (w *world) closeCards() {
	w.t.Helper()
	w.exec(`UPDATE tasks SET status = 'done', finished_at = now() WHERE status NOT IN ('done', 'closed', 'failed', 'merged')`)
}

// failFirstTaskInsert fails every task row's insert, by a trigger: the
// store write a crash loses. stopFailingTaskInsert ends it.
func (w *world) failFirstTaskInsert() {
	w.t.Helper()
	w.exec(`CREATE OR REPLACE FUNCTION routines_fail_task_insert() RETURNS trigger AS $$
		BEGIN
			RAISE EXCEPTION 'the row is lost';
		END $$ LANGUAGE plpgsql`)
	w.exec(`CREATE TRIGGER routines_fail_one_task BEFORE INSERT ON tasks
		FOR EACH ROW EXECUTE FUNCTION routines_fail_task_insert()`)
	w.t.Cleanup(w.stopFailingTaskInsert)
}

// stopFailingTaskInsert takes the failing trigger back; it runs in a
// cleanup, whose test context is gone.
func (w *world) stopFailingTaskInsert() {
	w.t.Helper()
	db := w.pg.DB()
	for _, q := range []string{`DROP TRIGGER IF EXISTS routines_fail_one_task ON tasks`, `DROP FUNCTION IF EXISTS routines_fail_task_insert()`, `DROP FUNCTION IF EXISTS routines_fail_one_task_insert() CASCADE`} {
		if _, err := db.ExecContext(context.Background(), q); err != nil {
			w.t.Error(err)
		}
	}
}

// cardRow is a task's row as its columns hold it.
type cardRow struct {
	id, kind, status, source, author string
	issue                            int64
}

// taskRows are the store's tasks, oldest first.
func (w *world) taskRows() []cardRow {
	w.t.Helper()
	rows, err := w.pg.DB().QueryContext(w.t.Context(),
		`SELECT id, kind, status, coalesce(source, ''), coalesce(author, ''), coalesce(issue_number, 0) FROM tasks ORDER BY created_at, id`)
	if err != nil {
		w.t.Fatal(err)
	}
	defer rows.Close()
	var out []cardRow
	for rows.Next() {
		var c cardRow
		if err := rows.Scan(&c.id, &c.kind, &c.status, &c.source, &c.author, &c.issue); err != nil {
			w.t.Fatal(err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		w.t.Fatal(err)
	}
	return out
}

// A routine that files a pull request ignores the toggle: the pass runs
// over every project and the factory's routine pokes no inbox.
func TestAPullRequestRoutineIgnoresTheToggle(t *testing.T) {
	w := newWorld(t, fixtureTree(t), nil)
	svc := w.routines(&fakeSchedules{})
	w.templatePass()
	if err := svc.NeedsMe(t.Context(), "", "template-pass", func() *bool { b := false; return &b }(), "sebastian"); err != nil {
		t.Fatal(err)
	}
	w.cards = 2
	res, err := w.run("", "template-pass", "cron", at)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != "filed" || res.Note != "2 cards" || w.passes != 1 {
		t.Fatalf("the pass ran %+v (%d passes, %v), want one pass filing 2 cards", res, w.passes, err)
	}
	if ev := w.events(); len(ev) != 0 {
		t.Fatalf("the factory's routine recorded %+v, want no event", ev)
	}
}
