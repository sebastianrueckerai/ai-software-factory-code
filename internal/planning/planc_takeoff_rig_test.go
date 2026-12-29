package planning_test

import (
	"context"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// plancMerge merges a pull request of the card key, which works on main, that
// writes text to file there, and marks the card done at the merge. It answers
// the merge.
func (w *world) plancMerge(key, file, text string) string {
	w.t.Helper()
	return w.plancMergeInto("main", "done", key, file, text)
}

// plancMergeInto is plancMerge of a card that works on base and ends status.
func (w *world) plancMergeInto(base, status, key, file, text string) string {
	w.t.Helper()
	branch := "merge-" + key
	w.f.SetBranch(repo, branch, w.f.Branch(repo, base))
	w.f.Commit(repo, branch, key, map[string]string{file: text})
	is := w.f.AddPull(repo, "", branch, base, w.f.BotUser, key)
	if err := w.fj.MergePullRequestAsBot(context.Background(), "linkshort", "linkshort", is.Number, w.f.Branch(repo, branch), forge.Attribution{}, key); err != nil {
		w.t.Fatal(err)
	}
	pr, err := w.fj.PullRequestState(context.Background(), "linkshort", "linkshort", is.Number)
	if err != nil {
		w.t.Fatal(err)
	}
	w.exec(`UPDATE tasks SET status = $3, base = $4, integration = integration AND $4 <> 'main', plan_revision = 1, pr_number = $5, merge_commit = $2, finished_at = now() WHERE id = $1`,
		w.plancCards()[key].ID, pr.MergeCommit, status, base, is.Number)
	return pr.MergeCommit
}

// plancOpenPulls are the titles of the open pull requests of linkshort.
func (w *world) plancOpenPulls() []string {
	var out []string
	for n := int64(1); ; n++ {
		is := w.f.Issue(repo, n)
		if is == nil {
			return out
		}
		if is.Pull != nil && !is.Pull.Merged && is.State == "open" {
			out = append(out, is.Title+"\n\n"+is.Body)
		}
	}
}

// plancRevertCards are the plain revert cards of the store.
func (w *world) plancRevertCards() []string {
	w.t.Helper()
	rows, err := w.pg.DB().Query(`SELECT id FROM tasks WHERE source = $1 ORDER BY id`, kernel.SourceRevert)
	if err != nil {
		w.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			w.t.Fatal(err)
		}
		out = append(out, id)
	}
	return out
}

// plancDrop is a world whose plan filed revision 1 with links-api and
// integration merged on main (links-api, merge m-api; integration, m-int)
// and ana's replan pending. Revision 2, which leaves both out, adds
// links-api-2 and integration-2 and names takeOff in take_off_main, is
// stored. links_crud, which links-api met, comes off main with it, so
// revision 2 files it again as links_crud_2 under a new id; with cites it
// keeps citing links_crud.
func plancDrop(t *testing.T, cites bool, takeOff ...string) (*world, plans.PlanResult) {
	t.Helper()
	w := plancWorld(t)
	if ref := w.plancFiled(testPlan()); len(ref.Filed) != 4 {
		t.Fatalf("the children: %+v", ref)
	}
	w.plancMerge("links-api", "api.go", "package api\n")
	w.plancMerge("integration", "acceptance/links_test.go", "package acceptance\n")
	w.plancReplan(1, "the api is wrong", map[string]any{"off_main": len(takeOff) > 0})
	p := testPlan()
	if !cites {
		p.Criteria[0].ID, p.Criteria[0].Replaces = "links_crud_2", "links_crud"
		for _, c := range p.Cards {
			for i, it := range c.Acceptance {
				if it.Criterion == "links_crud" {
					it.Criterion = "links_crud_2"
					c.Acceptance[i] = it
				}
			}
		}
	}
	p.Cards[1].Key, p.Cards[1].Title = "links-api-2", "Links API, again"
	p.Cards[2].DependsOn = []string{"links-api-2"}
	p.Cards[3].Key = "integration-2"
	p.TakeOffMain = takeOff
	for _, k := range takeOff {
		if p.TakeOffReasons == nil {
			p.TakeOffReasons = map[string]string{}
		}
		p.TakeOffReasons[k] = "its work breaks the redirects"
	}
	res, err := w.plancFileReplan(p)
	if err != nil {
		t.Fatal(err)
	}
	if res.Revision == 2 {
		w.confirmSpec(plancTask, 2)
	}
	return w, res
}

// plancTakeOffAPI is plancDrop with links-api named in take_off_main,
// revision 2 stored.
func plancTakeOffAPI(t *testing.T) *world {
	t.Helper()
	w, res := plancDrop(t, false, "links-api")
	if res.Revision != 2 || len(res.Findings) != 0 {
		t.Fatalf("revision 2: %+v", res)
	}
	return w
}

// plancFileRevision2 runs RequestPlan of revision 2 and wants its 4 cards filed.
func (w *world) plancFileRevision2() {
	w.t.Helper()
	if ref, err := w.requestPlan(plancTask, 2); err != nil || len(ref.Filed) != 4 || len(ref.Refused) != 0 {
		w.t.Fatalf("the filing of revision 2: %+v, %v", ref, err)
	}
}
