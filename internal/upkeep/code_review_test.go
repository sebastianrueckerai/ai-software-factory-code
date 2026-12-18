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
	changes  []string
	since    []string
	measured []string
	// measure is the pod's files of a run of the script, none when it has no mode
	measure map[string]string
	runs    int
}

const reviewHead = "h1"

func newReviewRig(t *testing.T, stages []string, changes ...string) *reviewRig {
	t.Helper()
	return newReviewRigWith(t, func(rt *policy.Routine) { rt.Stages = stages }, changes...)
}

// newReviewRigWith is newReviewRig for the routine that tweak changes.
func newReviewRigWith(t *testing.T, tweak func(*policy.Routine), changes ...string) *reviewRig {
	t.Helper()
	r := &reviewRig{changes: changes}
	r.bumpRig = newBumpRigTree(t, bumpMain(), func(tree *policy.Tree) {
		p := tree.Projects[bumpProject]
		rt := policy.Routine{Name: "review", Title: "Review the code", Files: policy.FilesReport, Pass: policy.PassCodeReview}
		tweak(&rt)
		p.Routines = append(slices.Clone(p.Routines), rt)
		tree.Projects[bumpProject] = p
	})
	r.runner.Health = codehealth.NewStore(r.store.DB())
	r.pod = func(kind string, secret map[string]string) (string, int32) {
		if kind != "code-review pod" {
			t.Errorf("a %s ran, want the code-review pod alone", kind)
			return "", 1
		}
		r.since = append(r.since, secret["env:SINCE_COMMIT"])
		r.measured = append(r.measured, secret["env:MEASURED_COMMIT"])
		out := r.changes[0]
		if len(r.changes) > 1 {
			r.changes = r.changes[1:]
		}
		if out == "fail" {
			return "fatal: unable to access the repository\n", 128
		}
		files := map[string]string{"./changes": out, "./head": reviewHead + "\n"}
		if secret["env:MEASURED_COMMIT"] != reviewHead {
			for name, content := range r.measure {
				files["./"+name] = content
			}
		}
		return "code-review: result\n" + bumpTarB64(t, files) + "code-review: end\n", 0
	}
	return r
}

func (r *reviewRig) review() (string, string, error) {
	r.t.Helper()
	r.runs++
	res, err := r.runner.RoutineRun(r.t.Context(), activityio.RoutineRunInput{Project: bumpProject, Routine: "review", Trigger: "run-now", Due: bumpDue.Add(time.Duration(r.runs) * time.Hour)})
	return res.Outcome, res.Note, err
}

func (r *reviewRig) numbers() int {
	r.t.Helper()
	var n int
	if err := r.store.DB().QueryRowContext(r.t.Context(), `SELECT count(*) FROM code_numbers WHERE repository = $1 AND commit = $2`, bumpRepo, reviewHead).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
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
	if err != nil || outcome != "reported" || note != "numbers: 3 file changes of 2 commits stored, no numbers measured: the check script has no mode measure; comparison: no change; findings: not built yet" {
		t.Fatalf("first run: %q %q %v", outcome, note, err)
	}
	if r.stored() != 3 {
		t.Errorf("stored %d rows, want 3", r.stored())
	}
	outcome, note, err = r.review()
	if err != nil || outcome != "reported" || note != "numbers: 1 file change of 1 commit stored, no numbers measured: the check script has no mode measure; comparison: no change; findings: not built yet" {
		t.Fatalf("second run: %q %q %v", outcome, note, err)
	}
	outcome, note, err = r.review()
	if err != nil || outcome != "no change" || note != "numbers: no change; comparison: no change; findings: not built yet" {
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

const reviewMeasured = `[{"metric":"complexity","path":".","value":12.5,"unit":"","better":"lower"},` +
	`{"metric":"coverage","path":".","value":0.8,"unit":"share","better":"higher"}]`

// A script with the mode is measured for the head commit once: the first
// run stores its two numbers beside the three changes, and a run with no new
// commit that is told the head's number measures nothing.
func TestCodeReviewStoresTheMeasuredNumbersOfTheHeadOnce(t *testing.T) {
	r := newReviewRig(t, nil, reviewTwoCommits, "")
	r.measure = map[string]string{"numbers": reviewMeasured, "measure.err": "", "measure.exit": "0\n"}
	outcome, note, err := r.review()
	if err != nil || outcome != "reported" || note != "numbers: 3 file changes of 2 commits stored, 2 numbers measured; comparison: no change; findings: not built yet" {
		t.Fatalf("first run: %q %q %v", outcome, note, err)
	}
	if r.numbers() != 2 {
		t.Errorf("stored %d numbers of the head, want 2", r.numbers())
	}
	outcome, note, err = r.review()
	if err != nil || outcome != "no change" || note != "numbers: no change; comparison: no change; findings: not built yet" {
		t.Fatalf("second run: %q %q %v", outcome, note, err)
	}
	if want := []string{"", reviewHead}; !slices.Equal(r.measured, want) {
		t.Errorf("the pods held MEASURED_COMMIT %q, want %q", r.measured, want)
	}
}

// Output the parser refuses fails the run with the parser's words and the
// script's last lines, and a script that fails or runs past its time fails
// it with the cause; the changes stay stored and no number is.
func TestCodeReviewFailsOnABadMeasureAndKeepsTheChanges(t *testing.T) {
	log := "one\ntwo\nthree\nfour\nfive\nsix\n"
	for _, c := range []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{"malformed", map[string]string{"numbers": `[{"metric":"x"}]`, "measure.err": log, "measure.exit": "0"},
			[]string{"numbers: entry 0: needs the keys metric, path, value, unit and better", "two\nthree\nfour\nfive\nsix"}},
		{"failed", map[string]string{"numbers": "", "measure.err": log, "measure.exit": "2"},
			[]string{"bash check measure exited with 2", "two\nthree\nfour\nfive\nsix"}},
		{"timeout", map[string]string{"numbers": "", "measure.err": log, "measure.exit": "124"},
			[]string{"ran past its 600 seconds", "two\nthree\nfour\nfive\nsix"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newReviewRig(t, nil, reviewTwoCommits)
			r.measure = c.files
			_, _, err := r.review()
			if err == nil || !strings.Contains(err.Error(), "project "+bumpProject) || strings.Contains(err.Error(), "one") {
				t.Fatalf("error %v, want one that names the project and not the first line", err)
			}
			for _, w := range c.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %v lacks %q", err, w)
				}
			}
			if r.stored() != 3 || r.numbers() != 0 {
				t.Errorf("stored %d changes and %d numbers, want 3 and 0", r.stored(), r.numbers())
			}
		})
	}
}
