package projects_test

import (
	"bytes"
	"context"
	"log"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/projects"
)

func TestAPushedCommitBecomesTheVersionInForceAndABadOneStaysOut(t *testing.T) {
	ctx := context.Background()
	rig := newPolicyRig(t)
	rej := &policyRejections{}
	l := &projects.PolicyLoader{Source: rig.src, Store: rig.store, Rejected: rej.raise}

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
	if err := l.Load(ctx); err == nil {
		t.Fatal("an invalid tree loaded")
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
	restarted := &projects.PolicyLoader{Source: rig.src, Store: rig.store, Rejected: rej.raise}
	if err := restarted.Boot(ctx); err != nil {
		t.Fatalf("boot with a stored version and a bad head = %v, want nil", err)
	}
	if want := (policyRejection{c5, 3, true}); restarted.Current().ID != 3 || rej.calls[len(rej.calls)-1] != want {
		t.Fatalf("restarted current = %d, rejections %v, want 3 and %v last", restarted.Current().ID, rej.calls, want)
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
		return edit(t, files, "processes/spec.yaml", "dependencies: {wait_until: merged, on_failed: human}\n", "")
	}
	for name, head := range map[string]func(*testing.T, map[string][]byte) map[string][]byte{
		"the process lost the track": noPlan,
		"the project moved to a process without the track": func(t *testing.T, f map[string][]byte) map[string][]byte {
			return edit(t, f, "projects/linkshort.yaml", "process: spec", "process: maintenance")
		},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newPolicyRig(t)
			rej := &policyRejections{}
			fixture := policyFixture(t)
			l := &projects.PolicyLoader{Source: rig.src, Store: rig.store, Rejected: rej.raise}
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
			c2 := rig.push(head(t, fixture))
			if err := l.Load(ctx); err == nil || !strings.Contains(err.Error(), "#1, #14") {
				t.Fatalf("load = %v, want a refusal naming the open cards #1 and #14", err)
			}
			if want := []policyRejection{{c2, 1, true}}; l.Current().Commit != c1 || rig.versions(t) != 1 || !slices.Equal(rej.calls, want) {
				t.Fatalf("current %s, %d versions, rejections %v: want %s to stay and %v raised", l.Current().Commit, rig.versions(t), rej.calls, c1, want)
			}
			reads := rig.treeReads()
			if err := l.Load(ctx); err == nil {
				t.Fatal("the held head loaded")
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

// A boot with nothing stored over a refused head fails at every try: the
// head is not judged twice, but a nil second answer would let the retried
// boot continue with no version in force. The valid head that lands
// meanwhile is loaded.
func TestABootThatLoadsNoVersionFailsAtEveryTryUntilAValidHeadLands(t *testing.T) {
	ctx := context.Background()
	rig := newPolicyRig(t)
	rej := &policyRejections{}
	bad := policyTreeFiles(policyDocYAML)
	bad["processes/maintenance.yaml"] = []byte(strings.Replace(string(bad["processes/maintenance.yaml"]), "on_findings: fail", "on_findings: maybe", 1))
	rig.push(bad)
	l := &projects.PolicyLoader{Source: rig.src, Store: rig.store, Rejected: rej.raise}
	for try := 1; try <= 2; try++ {
		if err := l.Boot(ctx); err == nil || l.Current().ID != 0 || rig.versions(t) != 0 {
			t.Fatalf("boot %d over the refused head = %v with version %d in force and %d stored, want an error and none", try, err, l.Current().ID, rig.versions(t))
		}
	}
	if len(rej.calls) != 1 {
		t.Fatalf("the refused head was raised %d times, want once", len(rej.calls))
	}
	c2 := rig.push(policyTreeFiles(policyDocYAML))
	if err := l.Boot(ctx); err != nil || l.Current().Commit != c2 {
		t.Fatalf("boot over the valid head = %v with commit %s in force, want no error and commit %s", err, l.Current().Commit, c2)
	}
}

// olderVersion stores the configuration of the release before as the version
// in force: a part that a human moves without by_hand, and pass follow. The
// store keeps the lane, which this binary's part does not know, as no key.
func olderVersion(t *testing.T, rig *policyRig) policy.Version {
	t.Helper()
	tree, err := policy.ParseTree(policyTreeFiles(policyDocYAML))
	if err != nil {
		t.Fatal(err)
	}
	infra := tree.Projects["ai-software-factory-infra"]
	infra.Parts = []policy.Part{{Name: "kubernetes"}}
	infra.Routines = []policy.Routine{{Name: "follow-bump", Files: policy.FilesPullRequest, Pass: "follow"}}
	tree.Projects["ai-software-factory-infra"] = infra
	v, _, err := rig.store.RecordPolicy(t.Context(), "0ld", tree)
	if err != nil || v.Validate() == nil {
		t.Fatalf("the older version: %v, and this binary refuses it: %v", err, v.Validate() != nil)
	}
	return v
}

// The configuration of the next release lands before the roll, so a new
// factoryd finds a stored version it refuses and a head it accepts: it starts
// on the head and says so once.
func TestABootOverAnOlderStoredVersionStartsOnTheHead(t *testing.T) {
	rig := newPolicyRig(t)
	older := olderVersion(t, rig)
	head := rig.push(policyTreeFiles(policyDocYAML))
	var out bytes.Buffer
	log.SetOutput(&out)
	defer log.SetOutput(os.Stderr)
	l := &projects.PolicyLoader{Source: rig.src, Store: rig.store}
	if err := l.Boot(t.Context()); err != nil || l.Current().Commit != head || l.Current().ID == older.ID {
		t.Fatalf("boot = %v on version %d of %s, want the head %s", err, l.Current().ID, l.Current().Commit, head)
	}
	if got := out.String(); strings.Count(got, "refuses the stored version") != 1 || strings.Contains(got, "CONFIG REJECTED") {
		t.Errorf("log %q, want one line that names the refused version and no rejected commit", got)
	}
}

// A head that this binary refuses too ends the boot, at every try with the
// file and the key to change.
func TestABootOverAnOlderVersionAndARefusedHeadNamesTheKeyToChange(t *testing.T) {
	rig := newPolicyRig(t)
	olderVersion(t, rig)
	files := policyTreeFiles(policyDocYAML)
	const infra = "projects/ai-software-factory-infra.yaml"
	files[infra] = append(files[infra], "parts: [{name: kubernetes, lane: hand}]\n"...)
	rig.push(files)
	l := &projects.PolicyLoader{Source: rig.src, Store: rig.store}
	for try := 1; try <= 2; try++ {
		err := l.Boot(t.Context())
		if err == nil || l.Current().ID != 0 {
			t.Fatalf("boot %d = %v on version %d, want an error and none", try, err, l.Current().ID)
		}
		for _, want := range []string{infra, "lane is gone", "Correct the keys these lines name on main", "part kubernetes: no paths"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("boot %d = %q, want it to name %q", try, err, want)
			}
		}
	}
}
