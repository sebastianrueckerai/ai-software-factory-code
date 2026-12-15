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
