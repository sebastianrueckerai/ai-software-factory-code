package planning_test

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

const plancNoDeployOwner = "plan: the spec deploys, and no card has deploy/ in its directories. Add deploy/ to the directories of one card, " +
	"and name in its brief each change to the manifests under deploy/, such as a Secret, an environment variable, a volume or a Service"

// plancDeploys is p with its spec's deploy set.
func plancDeploys(p factoryd.Plan) factoryd.Plan {
	s := *p.Spec
	s.Deploy = true
	p.Spec = &s
	return p
}

// plancPlanComment is the plan comment filing p as revision 1 leaves on issue
// 1: the table of the cards and the details of each.
func plancPlanComment(t *testing.T, p factoryd.Plan) string {
	t.Helper()
	w := plancWorld(t)
	if ref := w.plancFiled(p); len(ref.Filed) != len(p.Cards) {
		t.Fatalf("the children: %+v", ref)
	}
	comments := w.issueCommentsOn(1)
	if len(comments) != 1 {
		t.Fatalf("comments %q, want the plan's alone", comments)
	}
	return comments[0]
}

// The deploy owner is the first card listing deploy or a path under it,
// cleaned; a spec that deploys needs one, and the plan comment marks its row
// in a deploy column.
func TestFilePartNamesTheDeployOwner(t *testing.T) {
	deployDirs := func(p factoryd.Plan, card int, dirs ...string) factoryd.Plan {
		p = plancDeploys(p)
		p.Cards[card].Directories = dirs
		return p
	}
	both := deployDirs(plancPlan(), 2, "deploy/staging", "internal/links")
	both.Cards[3].Directories = []string{"deploy"}
	for name, c := range map[string]struct {
		plan  factoryd.Plan
		owner string
	}{
		"third card":       {deployDirs(plancPlan(), 2, "deploy/staging", "internal/links"), "redirects"},
		"a dot path":       {deployDirs(plancPlan(), 3, "./deploy"), "integration"},
		"the first of two": {both, "redirects"},
		"no card":          {plancDeploys(plancPlan()), ""},
		"only other paths": {deployDirs(plancPlan(), 1, "deployment", "internal/deploy", "internal/links"), ""},
	} {
		t.Run(name, func(t *testing.T) {
			w := plancWorld(t)
			res, err := w.plancFile(c.plan)
			if c.owner == "" {
				if err != nil || res.Revision != 0 || !slices.Equal(res.Findings, []string{plancNoDeployOwner}) {
					t.Fatalf("the filing: %+v, %v, want only the finding %q", res, err, plancNoDeployOwner)
				}
				return
			}
			if err != nil || res.Revision != 1 || len(res.Findings) != 0 {
				t.Fatalf("the filing: %+v, %v, want revision 1", res, err)
			}
			w.plancConfirm(1)
			if _, err := w.plancRequest(1); err != nil {
				t.Fatal(err)
			}
			comment := w.issueCommentsOn(1)[0]
			if !strings.Contains(comment, "| # | key | role | title | depends on | issue | deploy |\n|---|---|---|---|---|---|---|\n") {
				t.Fatalf("the comment has no deploy column:\n%s", comment)
			}
			rows := regexp.MustCompile(`(?m)^\| \d+ \| ([a-z-]+) \|.*\| ( ?[a-z]*) \|$`).FindAllStringSubmatch(comment, -1)
			if len(rows) != 4 {
				t.Fatalf("%d rows in the comment, want 4:\n%s", len(rows), comment)
			}
			for _, row := range rows {
				if mark := strings.TrimSpace(row[2]); (mark == "deploy") != (row[1] == c.owner) {
					t.Errorf("row %s is marked %q, the owner is %s", row[1], mark, c.owner)
				}
			}
		})
	}
}

// A criterion names the fields its kind uses, and a card's issue lists the
// criteria its items cite, in the order of the plan's criteria.
func TestCardBodyListsTheCitedCriteriaByKind(t *testing.T) {
	criteria := []factoryd.PlanCriterion{
		{ID: "links_crud", Kind: factoryd.CriterionTest, Claim: "a link created through the API is stored", Inputs: "POST /api/links with a url", Expected: "201 and the row in the store", Suite: "internal/links", Name: "TestCreateLink"},
		{ID: "all_green", Kind: factoryd.CriterionInvariant, Suite: "./..."},
		{ID: "calm", Kind: factoryd.CriterionJudgement, Claim: "the page reads calm", Inputs: "the page", Prompt: "p"},
		{ID: "signed_off", Kind: factoryd.CriterionHuman, Claim: "c", Evidence: "e"},
		{ID: "uncited", Kind: factoryd.CriterionInvariant, Suite: "./other/..."},
	}
	card := factoryd.PlanCard{Key: "a", Title: "A", Brief: "B.", Acceptance: []factoryd.PlanItem{
		{Criterion: "signed_off", Text: "a person signs"}, {Criterion: "all_green", Text: "go test passes"},
		{Criterion: "links_crud", Text: "POST answers 201"}, {Criterion: "calm", Text: "the page is calm"}}}
	body := factoryd.CardBody(card, criteria, "plan #1", 1, 1, "alice", nil, "")
	want := "Acceptance:\n- a person signs [signed_off]\n- go test passes [all_green]\n- POST answers 201 [links_crud]\n- the page is calm [calm]\n" +
		"Criteria the items cite:\n" +
		"- links_crud (test): a link created through the API is stored: POST /api/links with a url: 201 and the row in the store: internal/links: TestCreateLink\n" +
		"- all_green (invariant): ./...\n" +
		"- calm (judgement): the page reads calm\n" +
		"- signed_off (human): c"
	if !strings.Contains(body, want) {
		t.Fatalf("body:\n%s\nwant it to hold\n%s", body, want)
	}
	if strings.Contains(body, "uncited") {
		t.Fatalf("body names a criterion no item cites:\n%s", body)
	}
	bare := factoryd.CardBody(factoryd.PlanCard{Key: "b", Title: "B", Brief: "B."}, criteria, "plan #1", 1, 1, "alice", nil, "")
	if strings.Contains(bare, "Criteria the items cite") {
		t.Fatalf("a card citing none carries the block:\n%s", bare)
	}
}
