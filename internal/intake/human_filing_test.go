package intake_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// filingNoAgents makes the code project one agents do not work on.
func filingNoAgents(r *rig) {
	none := seedProject(codeRepo)
	none.Agents = policy.AgentsNone
	r.setPolicy(treeOf(directTracks, map[string]policy.ProjectConfig{codeProject: none}))
}

// filingTouched are the paths of the requests to issue n of the code
// repository or below it: its labels, comments, state and the rest.
func filingTouched(fj *forgetest.Forgejo, n int64) []string {
	var out []string
	for _, q := range fj.Requests() {
		if strings.Contains(q.Path+"/", fmt.Sprintf("/repos/%s/issues/%d/", codeRepo, n)) {
			out = append(out, q.Path)
		}
	}
	return out
}

// A human card's row and its ask row land in one transaction. The webhook
// intake's failed one answers an error, so Forgejo delivers it again, and
// leaves neither row; the person's issue is not written to before the card
// exists. The redelivery files the card whole and mirrors its state.
func TestTheWebhookFilesNoHumanCardWhenItsTransactionFails(t *testing.T) {
	r := newRig(t, "filing")
	filingNoAgents(r)
	r.fj.AddIssue(codeRepo, writer, "Decide the colour", "red or blue", "human")
	lift := filingRefuse(t, r.pg, "INSERT", "events", "NEW.kind = 'question_asked'")
	payload := issuePayload("opened", 1, writer, "Decide the colour", "red or blue", "human")
	if rr := r.post("issues", payload); rr.Code == 200 {
		t.Fatalf("the failed delivery answered %d, want an error so Forgejo delivers it again", rr.Code)
	}
	if tasks, asks := filingCount(t, r.pg, `SELECT count(*) FROM tasks`), filingCount(t, r.pg, `SELECT count(*) FROM events WHERE kind = 'question_asked'`); tasks != 0 || asks != 0 {
		t.Fatalf("%d card rows and %d ask rows stand after a failed transaction, want none", tasks, asks)
	}
	if touched := filingTouched(r.fj, 1); len(touched) != 0 {
		t.Fatalf("the person's issue was touched: %q", touched)
	}
	lift()
	if rr := r.post("issues", payload); rr.Code != 200 {
		t.Fatalf("the redelivery answered %d: %s", rr.Code, rr.Body)
	}
	card, ok, err := r.pg.TaskByIssue(context.Background(), codeRepo, 1)
	if err != nil || !ok || card.Kind != "human" || card.Status != "waiting-agent" || filingCount(t, r.pg, `SELECT count(*) FROM tasks`) != 1 ||
		filingEvents(t, r.pg, card.ID, kernel.EventQuestionAsked) != 1 {
		t.Fatalf("card %+v (%v, %v), want one waiting-agent human card on #1 with its one ask", card, ok, err)
	}
	if touched := filingTouched(r.fj, 1); !slices.Contains(touched, "/api/v1/repos/"+codeRepo+"/issues/1/labels") {
		t.Fatalf("requests to the issue after the redelivery %q, want its state labels", touched)
	}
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
