package gates_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

func TestAPlainRevertMergesWhateverItsSizeButAGroupRevertIsLargeToo(t *testing.T) {
	const large = "large change: 1200 lines over 1000; approve it, or deny it (requesting changes sends it back to the agent)"
	for source, wantLarge := range map[string]bool{factoryd.SourceRevert: false, factoryd.SourceGroupRevert: true} {
		t.Run(source, func(t *testing.T) {
			r := newRig(t, g1Classes(1000))
			g1Pull(r, map[string]string{"README.md": "x\n"})
			r.card(func(k *kernel.Task) { k.Source = source })
			g1Serve(r, g1Mod("internal/a.go", 200, 1000))
			g, err := g1Policy(r)
			if err != nil {
				t.Fatal(err)
			}
			_, met, unmet := factoryd.AutoMerge(factoryd.GateResults{Policy: g, ChecksPassed: true}, factoryd.Review{}, source)
			if got := slices.Contains(unmet, large); got != wantLarge {
				t.Errorf("unmet %q, want the large change %t", unmet, wantLarge)
			}
			if got := slices.Contains(met, "mechanical source revert: factoryd wrote the change, no agent"); got == wantLarge {
				t.Errorf("met %q, want the mechanical source %t", met, !wantLarge)
			}
		})
	}
}

func TestAChangeToTheFactoryFilesHasThemCheckedAtItsHead(t *testing.T) {
	const badImages = "images:\n  default:\n    apt: [\"jq;rm\"]\n"
	const badImagesFinding = `factory/images.yaml at the pull request's head: image "default": apt "jq;rm" must match ^[a-z0-9][a-z0-9+.-]+$ (a Debian package name without a version)`
	for name, tc := range map[string]struct {
		files map[string]string // the branch's files
		want  []string
	}{
		"an invalid file":          {map[string]string{"factory/images.yaml": badImages}, []string{badImagesFinding}},
		"a valid file":             {map[string]string{"factory/images.yaml": "images:\n  default:\n    apt: [jq]\n"}, nil},
		"an untouched broken file": {map[string]string{"main.go": "package main\n"}, nil},
		"both files": {map[string]string{"factory/images.yaml": badImages, "factory/update.yaml": "list: [a]\napply: [b]\negress: [10.0.0.1]\n"},
			[]string{badImagesFinding,
				`factory/update.yaml at the pull request's head: update.yaml: egress 1: "10.0.0.1" is no host name: lowercase labels joined by dots, a ` + "`*`" + ` only inside one label`}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, g1Classes(0))
			if name == "an untouched broken file" {
				r.fj.Commit(repoFull, "main", "a broken file on main", map[string]string{"factory/images.yaml": "images: [broken"})
				r.base = r.fj.Branch(repoFull, "main")
			}
			g1Pull(r, tc.files)
			g, err := g1Policy(r)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(g.FactoryFiles, tc.want) || len(g.Cheats) != 0 {
				t.Fatalf("factory files' findings = %q, want %q", g.FactoryFiles, tc.want)
			}
			got, _ := r.timelineStep("gate_policy")["images"].([]any)
			var want []any
			for _, s := range tc.want {
				want = append(want, s)
			}
			if len(got) != len(want) || (len(want) > 0 && got[0] != want[0]) {
				t.Fatalf("gate_policy step images = %v, want %q", got, tc.want)
			}
		})
	}
}

func TestTheApprovalCardNamesAFactoryPullRequestsForbiddenPathsFirst(t *testing.T) {
	for _, tc := range []struct{ source, first string }{
		{factoryd.SourceRevert, "The factory opened this pull request, not an agent: below full auto a human approves its change to paths forbidden to agents (risk class forbidden): .forgejo/workflows/ci.yml, .github/x.yml"},
		{factoryd.SourceGitHubSync, "The factory opened this pull request from GitHub commits: a human approves its change to paths forbidden to agents at every position (risk class forbidden): .forgejo/workflows/ci.yml, .github/x.yml"},
	} {
		t.Run(tc.source, func(t *testing.T) {
			r := newRig(t, g1Classes(0))
			r.card(func(k *kernel.Task) { k.Source = tc.source })
			in := factoryd.ApprovalInput{PR: r.pull(), Commit: r.head, Gates: factoryd.GateResults{Policy: factoryd.PolicyGate{Class: "forbidden",
				Outcome: policy.OutcomeRequiresApproval, Paths: []string{".forgejo/workflows/ci.yml", ".github/x.yml"}, Factory: true}},
				WhyHuman: []string{"audit: a finding"}}
			if _, err := r.activity(t.Context(), factoryd.ActivityRequestApproval, r.task, in); err != nil {
				t.Fatal(err)
			}
			pending, _ := r.pg.ApprovalRequests(t.Context(), "pending")
			if len(pending) != 1 {
				t.Fatalf("pending = %d", len(pending))
			}
			var spec factoryd.MergeSpec
			if err := json.Unmarshal(pending[0].Spec, &spec); err != nil {
				t.Fatal(err)
			}
			want := []string{tc.first, "audit: a finding"}
			if !slices.Equal(spec.WhyHuman, want) || spec.RiskClass != "forbidden" {
				t.Fatalf("spec = %+v, want why a human %q", spec, want)
			}
		})
	}
}

func TestTheMigrationGateFlagsTheMigrationsForAHuman(t *testing.T) {
	r := newRig(t, g1Classes(0))
	g1InGate(r, factoryd.GateMigration)
	from := time.Now()
	if _, err := r.activity(t.Context(), factoryd.ActivityGateMigration, r.task, r.pr, []string{"internal/factoryd/migrations/0016_x.sql"}); err != nil {
		t.Fatal(err)
	}
	g1Started(r, "gate_migration", from)
	c := r.comments()
	if len(c) != 1 || !strings.Contains(c[0], "schema migration: human review required") || !strings.Contains(c[0], "0016_x.sql") {
		t.Fatalf("comments = %q", c)
	}
	if step := r.timelineStep("gate_migration"); step["pr"] != float64(r.pr) {
		t.Fatalf("step = %v", step)
	}
}
