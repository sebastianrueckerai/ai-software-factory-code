package projects_test

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

func TestAPushedCommitBecomesTheVersionInForceAndABadOneStaysOut(t *testing.T) {
	ctx := context.Background()
	rig := newPolicyRig(t)
	rej := &policyRejections{}
	l := &factoryd.PolicyLoader{Source: rig.src, Store: rig.store, Rejected: rej.raise}

	c1 := rig.push(policyTreeFiles(policyDocYAML))
	if err := l.Boot(ctx); err != nil {
		t.Fatal(err)
	}
	if cur := l.Current(); cur.ID != 1 || cur.Commit != c1 || cur.Document.Budget.DayEUR != 20 || cur.Projects["ai-software-factory-infra"].Agents != policy.AgentsNone {
		t.Fatalf("after boot current = %+v, want version 1 of commit %s", cur, c1)
	}
	if got := l.Budget(); got.DayEUR != 20 || got.TaskMaxEUR != 5 {
		t.Fatalf("budget = %+v, want the current version's block", got)
	}

	reads := rig.treeReads()
	if err := l.Load(ctx); err != nil || rig.versions(t) != 1 || rig.treeReads() != reads {
		t.Fatalf("reload of the same head = %v with %d versions and %d tree reads, want nil, 1 and none", err, rig.versions(t), rig.treeReads()-reads)
	}

	c2 := rig.push(policyTreeFiles(strings.Replace(policyDocYAML, "day_eur: 20", "day_eur: 7", 1)))
	if err := l.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if cur := l.Current(); cur.ID != 2 || cur.Commit != c2 || cur.Document.Budget.DayEUR != 7 {
		t.Fatalf("after a push current = %+v, want version 2 with day_eur 7", cur)
	}

	rig.down.Store(true)
	if err := l.Load(ctx); err == nil || l.Current().ID != 2 || len(rej.calls) != 0 {
		t.Fatalf("unreachable source = %v, current %d, %d rejections", err, l.Current().ID, len(rej.calls))
	}
	rig.down.Store(false)

	bad := policyTreeFiles(policyDocYAML)
	bad["processes/maintenance.yaml"] = []byte(strings.Replace(string(bad["processes/maintenance.yaml"]), "on_findings: fail", "on_findings: maybe", 1))
	c3 := rig.push(bad)
	if err := l.Load(ctx); err == nil || !strings.Contains(err.Error(), `on_findings "maybe"`) {
		t.Fatalf("invalid tree = %v, want the on_findings reason", err)
	}
	if want := []policyRejection{{c3, 2, true}}; !slices.Equal(rej.calls, want) || l.Current().ID != 2 {
		t.Fatalf("after a bad push current = %d, rejections %v, want 2 and %v", l.Current().ID, rej.calls, want)
	}

	reads = rig.treeReads()
	if err := l.Load(ctx); err != nil || rig.treeReads() != reads || len(rej.calls) != 1 || rig.versions(t) != 2 {
		t.Fatalf("second look at the bad head = %v, %d tree reads, %d rejections, %d versions", err, rig.treeReads()-reads, len(rej.calls), rig.versions(t))
	}

	c4 := rig.push(policyTreeFiles(policyDocYAML))
	if err := l.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if cur := l.Current(); cur.ID != 3 || cur.Commit != c4 {
		t.Fatalf("after the fix current = %+v, want version 3 of %s", cur, c4)
	}

	c5 := rig.push(bad)
	restarted := &factoryd.PolicyLoader{Source: rig.src, Store: rig.store, Rejected: rej.raise}
	if err := restarted.Boot(ctx); err != nil {
		t.Fatalf("boot with a stored version and a bad head = %v, want nil", err)
	}
	if want := (policyRejection{c5, 3, true}); restarted.Current().ID != 3 || rej.calls[len(rej.calls)-1] != want {
		t.Fatalf("restarted current = %d, rejections %v, want 3 and %v last", restarted.Current().ID, rej.calls, want)
	}
}

func TestAVersionThatDropsAModelOfTheLadderIsRefused(t *testing.T) {
	ctx := context.Background()
	rig := newPolicyRig(t)
	ladder := factoryd.ModelLadder{Start: "factory/small", Stronger: "factory/big"}
	if got := ladder.Aliases(); !slices.Equal(got, []string{"small", "big"}) {
		t.Fatalf("aliases = %v", got)
	}
	newLoader := func() *factoryd.PolicyLoader {
		return &factoryd.PolicyLoader{Source: rig.src, Store: rig.store, LadderModels: ladder.Aliases()}
	}
	narrow := strings.Replace(policyDocYAML, "[small, big]", "[small]", 1)

	rig.push(policyTreeFiles(narrow))
	if err := newLoader().Boot(ctx); err == nil || rig.versions(t) != 0 {
		t.Fatalf("boot with a policy that drops big = %v after %d versions, want a refusal", err, rig.versions(t))
	}
	rig.push(policyTreeFiles(policyDocYAML))
	l := newLoader()
	if err := l.Boot(ctx); err != nil {
		t.Fatal(err)
	}
	rig.push(policyTreeFiles(narrow + "# again\n"))
	if err := l.Load(ctx); err == nil || !strings.Contains(err.Error(), "big") || l.Current().ID != 1 {
		t.Fatalf("push dropping a rung = %v with version %d current, want a rejection with 1", err, l.Current().ID)
	}

	stored, _, err := policy.Record(ctx, rig.store.DB(), "narrow-stored", policyTree(t, narrow))
	if err != nil || stored.ID == 0 {
		t.Fatalf("record the narrow version: %v", err)
	}
	if err := newLoader().Boot(ctx); err == nil {
		t.Fatal("boot with only a stored narrow version and a narrow head succeeded")
	}
}

func TestBootNeedsAValidVersion(t *testing.T) {
	ctx := context.Background()
	rig := newPolicyRig(t)
	rig.down.Store(true)
	if err := (&factoryd.PolicyLoader{Source: rig.src, Store: rig.store}).Boot(ctx); err == nil {
		t.Fatal("boot without a readable head and without a stored version succeeded")
	}
	rig.down.Store(false)
	rig.push(policyTreeFiles("version: 1\n"))
	if err := (&factoryd.PolicyLoader{Source: rig.src, Store: rig.store}).Boot(ctx); err == nil {
		t.Fatal("boot with an invalid head and without a stored version succeeded")
	}
}

func TestACardOnATrackTheHeadDropsHoldsTheHeadBackUntilTheCardsLeave(t *testing.T) {
	ctx := context.Background()
	edit := func(t *testing.T, fixture map[string][]byte, file, old, new string) map[string][]byte {
		t.Helper()
		files := maps.Clone(fixture)
		if !strings.Contains(string(files[file]), old) {
			t.Fatalf("%s lacks %q", file, old)
		}
		files[file] = []byte(strings.Replace(string(files[file]), old, new, 1))
		return files
	}
	noPlan := func(t *testing.T, fixture map[string][]byte) map[string][]byte {
		files := edit(t, fixture, "processes/spec.yaml", "  plan:\n    class: planner\n    plan: {max_cards: 12, min_cards: 1, foundation: true, integration: true}\n", "")
		return edit(t, files, "processes/spec.yaml", "dependencies: {wait_until: done, on_failed: human}\n", "")
	}
	for name, tc := range map[string]struct {
		head func(*testing.T, map[string][]byte) map[string][]byte
		want string
	}{
		"the process lost the track": {noPlan, "processes/spec.yaml: tracks: track plan is gone from process spec, which project linkshort follows: it holds 2 open cards (#1, #14); close them first"},
		"the project moved to a process without the track": {func(t *testing.T, f map[string][]byte) map[string][]byte {
			return edit(t, f, "projects/linkshort.yaml", "process: spec", "process: maintenance")
		}, "projects/linkshort.yaml: process maintenance has no track plan, which holds 2 open cards of project linkshort (#1, #14); close them first"},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newPolicyRig(t)
			rej := &policyRejections{}
			fixture := policyFixture(t)
			l := &factoryd.PolicyLoader{Source: rig.src, Store: rig.store, Rejected: rej.raise}
			c1 := rig.push(fixture)
			if err := l.Boot(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := rig.store.DB().ExecContext(ctx, `INSERT INTO tasks (id, budget_eur, spent_eur, status, repository, kind, source, track, process, issue_number) VALUES
				('t14', 1, 0, 'queued', 'linkshort/linkshort', 'agent', 'webhook', 'plan', 'spec', 14),
				('t2', 1, 0, 'queued', 'linkshort/linkshort', 'agent', 'webhook', 'direct', 'spec', 2),
				('t1', 1, 0, 'queued', 'linkshort/linkshort', 'agent', 'webhook', 'plan', 'spec', 1),
				('t3', 1, 0, 'queued', 'demo-app/demo-app', 'agent', 'webhook', 'direct', 'maintenance', 3)`); err != nil {
				t.Fatal(err)
			}
			c2 := rig.push(tc.head(t, fixture))
			if err := l.Load(ctx); err == nil || err.Error() != tc.want {
				t.Fatalf("load = %v\nwant %s", err, tc.want)
			}
			if want := []policyRejection{{c2, 1, true}}; l.Current().Commit != c1 || rig.versions(t) != 1 || !slices.Equal(rej.calls, want) {
				t.Fatalf("current %s, %d versions, rejections %v: want %s to stay and %v raised", l.Current().Commit, rig.versions(t), rej.calls, c1, want)
			}
			reads := rig.treeReads()
			if err := l.Load(ctx); err == nil || err.Error() != tc.want {
				t.Fatalf("the held head again = %v", err)
			}
			if l.Current().Commit != c1 || rig.versions(t) != 1 || len(rej.calls) != 1 || rig.treeReads() != reads {
				t.Fatalf("held head again: current %s, %d versions, rejections %v, %d tree reads: want it held quietly, the tree not read again",
					l.Current().Commit, rig.versions(t), rej.calls, rig.treeReads()-reads)
			}
			if _, err := rig.store.DB().ExecContext(ctx, `UPDATE tasks SET status = 'done', finished_at = now() WHERE id IN ('t14', 't1')`); err != nil {
				t.Fatal(err)
			}
			if err := l.Load(ctx); err != nil || l.Current().Commit != c2 {
				t.Fatalf("after the cards left the track: %v, current %s", err, l.Current().Commit)
			}
		})
	}
}
