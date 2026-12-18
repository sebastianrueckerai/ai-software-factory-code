package upkeep_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
)

const (
	reviewTwoCommits = "\x00commit c1 2026-03-01T10:00:00+00:00\n3\t1\ta.go\x000\t0\t\x00old.go\x00new.go\x00\x00" +
		"\x00commit c2 2026-03-02T10:00:00+00:00\n-\t-\tlogo.png\x00"
	reviewOneMore = "\x00commit c3 2026-03-03T10:00:00+00:00\n5\t0\tb.go\x00"
)

// reviewRig is the code project with a code-review routine whose pod prints
// the numstat of the script's next entry, and the SINCE_COMMIT it held.
type reviewRig struct {
	*bumpRig
	changes []string
	since   []string
	runs    int
}

func newReviewRig(t *testing.T, stages []string, changes ...string) *reviewRig {
	t.Helper()
	r := &reviewRig{changes: changes}
	r.bumpRig = newBumpRigTree(t, bumpMain(), func(tree *policy.Tree) {
		p := tree.Projects[bumpProject]
		p.Routines = append(slices.Clone(p.Routines), policy.Routine{Name: "review", Title: "Review the code", Files: policy.FilesReport, Pass: policy.PassCodeReview, Stages: stages})
		tree.Projects[bumpProject] = p
	})
	r.runner.Health = codehealth.NewStore(r.store.DB())
	r.pod = func(kind string, secret map[string]string) (string, int32) {
		if kind != "code-review pod" {
			t.Errorf("a %s ran, want the code-review pod alone", kind)
			return "", 1
		}
		r.since = append(r.since, secret["env:SINCE_COMMIT"])
		out := r.changes[0]
		if len(r.changes) > 1 {
			r.changes = r.changes[1:]
		}
		if out == "fail" {
			return "fatal: unable to access the repository\n", 128
		}
		return "code-review: result\n" + bumpTarB64(t, map[string]string{"./changes": out}) + "code-review: end\n", 0
	}
	return r
}

func (r *reviewRig) review() (string, string, error) {
	r.t.Helper()
	r.runs++
	res, err := r.runner.RoutineRun(r.t.Context(), activityio.RoutineRunInput{Project: bumpProject, Routine: "review", Trigger: "run-now", Due: bumpDue.Add(time.Duration(r.runs) * time.Hour)})
	return res.Outcome, res.Note, err
}

func (r *reviewRig) stored() int {
	r.t.Helper()
	var n int
	if err := r.store.DB().QueryRowContext(r.t.Context(), `SELECT count(*) FROM code_changes WHERE repository = $1`, bumpRepo).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

// The first run holds no commit and stores every change: c1 has a.go and
// the rename, c2 the binary file, three rows of two commits. The second
// run reads from c2, the commit with the newest date, and stores the one
// change after it; a third finds nothing new.
func TestCodeReviewStoresTheNumbersOfNewCommitsAlone(t *testing.T) {
	r := newReviewRig(t, nil, reviewTwoCommits, reviewOneMore, "")
	outcome, note, err := r.review()
	if err != nil || outcome != "reported" || note != "numbers: 3 file changes of 2 commits stored; findings, comparison: not built yet" {
		t.Fatalf("first run: %q %q %v", outcome, note, err)
	}
	if r.stored() != 3 {
		t.Errorf("stored %d rows, want 3", r.stored())
	}
	outcome, note, err = r.review()
	if err != nil || outcome != "reported" || note != "numbers: 1 file change of 1 commit stored; findings, comparison: not built yet" {
		t.Fatalf("second run: %q %q %v", outcome, note, err)
	}
	outcome, note, err = r.review()
	if err != nil || outcome != "no change" || note != "numbers: no change; findings, comparison: not built yet" {
		t.Fatalf("third run: %q %q %v", outcome, note, err)
	}
	if want := []string{"", "c2", "c3"}; !slices.Equal(r.since, want) {
		t.Errorf("the pods held SINCE_COMMIT %q, want %q", r.since, want)
	}
	if r.stored() != 4 {
		t.Errorf("stored %d rows, want 4", r.stored())
	}
}

// A result the parser refuses stores nothing and fails for good with the
// parser's words and the project; a failed pod fails with the project and
// the pod's last line.
func TestCodeReviewStoresNothingWhenThePodOrItsResultFails(t *testing.T) {
	r := newReviewRig(t, nil, "\x00commit c1 2026-03-01T10:00:00+00:00\n3\t1\ta.go\x00\x00commit not-a-commit")
	_, _, err := r.review()
	if err == nil || !activityio.IsTerminal(err) || !strings.Contains(err.Error(), "project "+bumpProject) || !strings.Contains(err.Error(), "numstat at byte") {
		t.Fatalf("malformed changes: %v, want a terminal error that names the project and the byte", err)
	}
	if r.stored() != 0 {
		t.Errorf("stored %d rows, want none", r.stored())
	}
	r.changes = []string{"fail"}
	_, _, err = r.review()
	if err == nil || activityio.IsTerminal(err) || !strings.Contains(err.Error(), "project "+bumpProject) || !strings.Contains(err.Error(), "unable to access the repository") {
		t.Fatalf("a failed pod: %v, want an error that names the project and the cause", err)
	}
	if r.stored() != 0 {
		t.Errorf("stored %d rows, want none", r.stored())
	}
}

// A routine that names only a stage not built yet says so and runs no pod.
func TestCodeReviewWithoutTheNumbersStageRunsNoPod(t *testing.T) {
	r := newReviewRig(t, []string{"findings"})
	r.pod = func(kind string, _ map[string]string) (string, int32) {
		t.Errorf("a %s ran", kind)
		return "", 1
	}
	outcome, note, err := r.review()
	if err != nil || outcome != "no change" || note != "findings: not built yet" {
		t.Fatalf("%q %q %v", outcome, note, err)
	}
}
