//go:build projects_policy

package projects_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

func TestEveryClassATrackOfAnyProcessNamesMustAllowTheWholeLadder(t *testing.T) {
	files := policyFixture(t)
	ladder := policyLadder()
	if _, err := factoryd.CheckTree(files, ladder); err != nil {
		t.Fatalf("the fixture tree: %v", err)
	}
	const planner = "    session: plan\n    models: [small, big]\n"
	if !strings.Contains(string(files["policy.yaml"]), planner) {
		t.Fatal("policy.yaml lacks the planner's models")
	}
	files["policy.yaml"] = []byte(strings.Replace(string(files["policy.yaml"]), planner, "    session: plan\n    models: [small]\n", 1))
	_, err := factoryd.CheckTree(files, ladder)
	if want := `policy.yaml: capability class "planner" does not allow the ladder model "big" (track plan of processes/spec.yaml starts it)`; err == nil || err.Error() != want {
		t.Fatalf("CheckTree = %v, want %s", err, want)
	}
}

func TestAProjectsStepChangesMustFitTheProfiles(t *testing.T) {
	files := policyFixture(t)
	ladder := policyLadder()
	demo := files["projects/demo-app.yaml"]
	with := func(steps string) map[string][]byte {
		files["projects/demo-app.yaml"] = append(slices.Clone(demo), steps...)
		return files
	}
	tree, err := factoryd.CheckTree(with("steps:\n  coding-card: {remove_tools: [outline, uses], add_skills: [coding/code-reading]}\n  planner-spec: {add_skills: [planner/code-reading]}\n"), ladder)
	if err != nil {
		t.Fatalf("a fitting change: %v", err)
	}
	if got := tree.StepChangeOf(tree.Projects["demo-app"].Repository, "planner-spec"); !slices.Equal(got.AddSkills, []string{"planner/code-reading"}) {
		t.Fatalf("planner-spec change = %+v, want planner/code-reading added", got)
	}
	for name, tc := range map[string]struct{ steps, want string }{
		"a step with no profile": {"steps:\n  coding-cards: {remove_tools: [outline]}\n",
			"projects/demo-app.yaml: steps: step coding-cards has no profile: change a harness step, one of " +
				"coding, coding-card, planner-cards, planner-criteria, planner-replan, planner-revert, planner-spec, prover, repo-map, screening"},
		"a tool the step lacks": {"steps:\n  planner-spec: {remove_tools: [edit]}\n",
			"projects/demo-app.yaml: steps: step planner-spec: remove_tools names edit, which the step lacks: name one of outline, uses, glob, grep, read"},
	} {
		if _, err := factoryd.CheckTree(with(tc.steps), ladder); err == nil || err.Error() != tc.want {
			t.Errorf("%s: CheckTree = %v, want %s", name, err, tc.want)
		}
	}
}

func TestANewProjectsFileIsJudgedWithTheTreeAtInfrasHeadAndAKnownNameIsRefused(t *testing.T) {
	files := policyFixture(t)
	ladder := policyLadder()
	linkshort := files["projects/linkshort.yaml"]
	delete(files, "projects/linkshort.yaml")
	if err := factoryd.CheckProjectFile(files, "linkshort", linkshort, ladder); err != nil {
		t.Fatalf("the exit test's file: %v", err)
	}
	if _, ok := files["projects/linkshort.yaml"]; ok {
		t.Error("CheckProjectFile added the file to the caller's map")
	}
	bad := []byte(strings.Replace(string(linkshort), "process: spec", "process: specs", 1))
	err := factoryd.CheckProjectFile(files, "linkshort", bad, ladder)
	if want := `projects/linkshort.yaml: process "specs": no file processes/specs.yaml (processes: maintenance, spec)`; err == nil || err.Error() != want {
		t.Errorf("unknown process: %v, want %s", err, want)
	}
	err = factoryd.CheckProjectFile(files, "demo-app", linkshort, ladder)
	if want := "projects/demo-app.yaml: the file exists at infra's head: the project is there already"; err == nil || err.Error() != want {
		t.Errorf("existing name: %v, want %s", err, want)
	}
}

func TestAChangeOfTheTreeIsJudgedWithTheCallersMapLeftAlone(t *testing.T) {
	files := policyFixture(t)
	ladder := policyLadder()
	const brief = "routines/demo-app-deps.md"
	demo := []byte(string(files["projects/demo-app.yaml"]) + "routines:\n  - name: deps\n    title: Deps\n    schedule:\n      - cron: \"0 6 * * 4\"\n" +
		"    files: human\n    brief: " + brief + "\n")
	if err := factoryd.CheckChange(files, map[string][]byte{"projects/demo-app.yaml": demo, brief: []byte("Update them.\n")}, ladder); err != nil {
		t.Fatalf("the routine with its brief: %v", err)
	}
	if _, ok := files[brief]; ok || string(files["projects/demo-app.yaml"]) == string(demo) {
		t.Error("CheckChange changed the caller's map")
	}
	err := factoryd.CheckChange(files, map[string][]byte{"projects/demo-app.yaml": demo}, ladder)
	if want := `projects/demo-app.yaml: routine "deps": brief routines/demo-app-deps.md: no such file (briefs: routines/audit.md)`; err == nil || err.Error() != want {
		t.Errorf("the routine without its brief: %v, want %s", err, want)
	}
	err = factoryd.CheckChange(files, map[string][]byte{"routines/audit.md": nil}, ladder)
	if want := `projects/ai-software-factory-code.yaml: routine "audit": brief routines/audit.md: no such file`; err == nil || err.Error() != want {
		t.Errorf("a named brief deleted: %v, want %s", err, want)
	}
}

func TestOpenCardsOnATrackTheTreeLacksAreNamedPerProjectAndTrack(t *testing.T) {
	tree, err := factoryd.CheckTree(policyFixture(t), policyLadder())
	if err != nil {
		t.Fatal(err)
	}
	cards := []factoryd.OpenCard{
		{Project: "demo-app", Track: "direct", Process: "maintenance", Issue: 1},
		{Project: "demo-app", Track: "plan", Process: "maintenance", Issue: 9},
		{Project: "demo-app", Track: "plan", Process: "spec", Issue: 7},
		{Project: "demo-app", Track: "plan", Process: "spec", Issue: 5},
		{Project: "demo-app", Track: "plan", Process: "", Issue: 11},
		{Project: "ghost", Track: "plan", Process: "spec", Issue: 3},
	}
	want := []string{
		"processes/maintenance.yaml: tracks: track plan is gone from process maintenance, which project demo-app follows: it holds 2 open cards (#9, #11); close them first",
		"projects/demo-app.yaml: process maintenance has no track plan, which holds 2 open cards of project demo-app (#5, #7); close them first",
	}
	if got := factoryd.CheckOpenTracks(tree, cards); !slices.Equal(got, want) {
		t.Fatalf("CheckOpenTracks = %q, want %q", got, want)
	}
	if got := factoryd.CheckOpenTracks(tree, cards[:1]); len(got) != 0 {
		t.Fatalf("CheckOpenTracks of a card on a track the process has = %q, want none", got)
	}
	one := factoryd.CheckOpenTracks(tree, cards[1:2])
	if want := "processes/maintenance.yaml: tracks: track plan is gone from process maintenance, which project demo-app follows: it holds 1 open card (#9); close them first"; !slices.Equal(one, []string{want}) {
		t.Fatalf("CheckOpenTracks of one card = %q, want %q", one, want)
	}
}

func TestAConfigRejectionSaysWhichVersionStaysInForce(t *testing.T) {
	if got, want := factoryd.ConfigStays(policy.Version{ID: 12, Commit: "c8c8"}, true), "Version 12 (commit c8c8) stays current."; got != want {
		t.Errorf("with a version = %q, want %q", got, want)
	}
	if got, want := factoryd.ConfigStays(policy.Version{}, false), "No version is current: factoryd cannot run tasks until a valid commit lands."; got != want {
		t.Errorf("without = %q, want %q", got, want)
	}
}
