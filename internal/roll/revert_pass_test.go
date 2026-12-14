package roll_test

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

const grAgentDiff = `diff --git a/slug.go b/slug.go
index 1111111..2222222 100644
--- a/slug.go
+++ b/slug.go
@@ -1,3 +1,3 @@
 package slug
-func Max() int { return 10 }
+func Max() int { return 64 }
diff --git a/slug_test.go b/slug_test.go
new file mode 100644
index 0000000..3333333
--- /dev/null
+++ b/slug_test.go
@@ -0,0 +1,2 @@
+package slug
+func TestMax(t *testing.T) {}
`

const grRevertSlug = `diff --git a/slug.go b/slug.go
index 2222222..4444444 100644
--- a/slug.go
+++ b/slug.go
@@ -1,4 +1,4 @@
 package slug
-func Max() int { return 64 }
+func Max() int { return 10 }
 // a later line moved the context
`

const grRevertTest = `diff --git a/slug_test.go b/slug_test.go
deleted file mode 100644
index 3333333..0000000
--- a/slug_test.go
+++ /dev/null
@@ -1,2 +0,0 @@
-package slug
-func TestMax(t *testing.T) {}
`

const grQuotedDiff = `diff --git "a/my notes.md" "b/my notes.md"
--- "a/my notes.md"
+++ "b/my notes.md"
@@ -1 +1 @@
-old note
+new note
`

const grQuotedRevert = `diff --git "a/my notes.md" "b/my notes.md"
--- "a/my notes.md"
+++ "b/my notes.md"
@@ -1 +1 @@
-new note
+old note
`

const grReadmeDiff = `diff --git a/README.md b/README.md
--- a/README.md
+++ b/README.md
@@ -1 +1,2 @@
 # slug
+A second line.
`

// grChange is a one-file diff turning line from into line to.
func grChange(file, from, to string) string {
	return fmt.Sprintf("diff --git a/%[1]s b/%[1]s\n--- a/%[1]s\n+++ b/%[1]s\n@@ -1,2 +1,2 @@\n package x\n-%[2]s\n+%[3]s\n", file, from, to)
}

// grPassNow is the pass's now; the fake Forgejo's merges all fall on 1 January 2026.
var grPassNow = time.Date(2025, 12, 31, 12, 0, 0, 0, time.UTC)

// grDay is hour of the day of December 2025 (days past 31 run into January).
func grDay(day int, hour int) *time.Time {
	v := time.Date(2025, 12, day, hour, 0, 0, 0, time.UTC)
	return &v
}

// grPassRig is the daily pass on a store that knows project demo as sf/repo,
// and a fake Forgejo holding the repositories given.
type grPassRig struct {
	t       *testing.T
	f       *forgetest.Forgejo
	c       *forge.Forgejo
	s       *factoryd.PGStore
	pass    *factoryd.RevertPass
	reader  func(name string) map[string]float64
	counter int
}

func newGrPassRig(t *testing.T, repos ...string) *grPassRig {
	t.Helper()
	f, c := grForge(t, repos...)
	s, _ := grStore(t, map[string]string{"demo": grRepo})
	m, reader := grMetrics(t)
	return &grPassRig{t: t, f: f, c: c, s: s,
		pass:   &factoryd.RevertPass{Book: s, Forgejo: c, Metrics: m, Now: func() time.Time { return grPassNow }},
		reader: func(name string) map[string]float64 { return grSums(t, reader, name) }}
}

// merge lands a pull request on main of repository whose diff reads diff, and answers its number.
func (r *grPassRig) merge(repository, diff string) int64 {
	r.t.Helper()
	r.counter++
	n := grMerge(r.t, r.f, r.c, repository, fmt.Sprintf("change %d", r.counter), map[string]string{fmt.Sprintf("f%d.txt", r.counter): "x\n"})
	r.f.Handle(fmt.Sprintf("GET /api/v1/repos/%s/pulls/%d.diff", repository, n), func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(diff))
	})
	return n
}

// card files a done agent task of repository whose pull request is pr, finished at finished.
func (r *grPassRig) card(id, repository string, pr int64, finished *time.Time) {
	r.t.Helper()
	ctx := context.Background()
	if err := r.s.CreateTask(ctx, kernel.Task{ID: id, RiskClass: "standard", BudgetEUR: 1, Status: "queued", Objective: "o", Repository: repository, Source: "webhook", Track: "direct"}); err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.s.DB().ExecContext(ctx, `UPDATE tasks SET status = 'done', pr_number = $2, finished_at = $3 WHERE id = $1`, id, pr, finished); err != nil {
		r.t.Fatal(err)
	}
}

func (r *grPassRig) run() {
	r.t.Helper()
	if err := r.pass.Run(context.Background()); err != nil {
		r.t.Fatalf("Run: %v", err)
	}
}

func (r *grPassRig) revertedAt(id string) *time.Time {
	r.t.Helper()
	got, _, err := r.s.Task(context.Background(), id)
	if err != nil {
		r.t.Fatal(err)
	}
	return got.RevertedAt
}

// mergedAt is when pull request n of repository merged.
func (r *grPassRig) mergedAt(repository string, n int64) time.Time {
	r.t.Helper()
	owner, name, _ := strings.Cut(repository, "/")
	prs, err := r.c.MergedPullRequestsSince(context.Background(), owner, name, time.Time{})
	if err != nil {
		r.t.Fatal(err)
	}
	for _, p := range prs {
		if p.Number == n {
			return p.MergedAt
		}
	}
	r.t.Fatalf("pull request #%d is not merged", n)
	return time.Time{}
}

// size is the diff size the pass wrote to the task: nil, nil, nil before it wrote one.
func (r *grPassRig) size(id string) (files, insertions, deletions any) {
	r.t.Helper()
	if err := r.s.DB().QueryRow(`SELECT files, insertions, deletions FROM tasks WHERE id = $1`, id).Scan(&files, &insertions, &deletions); err != nil {
		r.t.Fatal(err)
	}
	return
}

func (r *grPassRig) alert(task, fingerprint string, raised *time.Time) {
	r.t.Helper()
	if _, err := r.s.DB().Exec(`INSERT INTO alerts (kind, source, task_id, fingerprint, raised_at) VALUES ($1, 'e', $2, $3, $4)`, factoryd.AlertSigNoz, task, fingerprint, raised); err != nil {
		r.t.Fatal(err)
	}
}

// The pass marks a merged agent card reverted by a later merged pull request
// within 14 days that undoes it, once however often it runs, and counts the card
// in factory.task.reverted. A card stays unmarked whose revert undoes part of it,
// merged after the window or before the card finished, or never merged. A fix
// whose alert is filed again after it is marked too, and counted under its repository.
func TestThePassMarksACardRevertedByALaterMergeWithinTheWindow(t *testing.T) {
	r := newGrPassRig(t, grRepo)
	agent, revert := r.merge(grRepo, grAgentDiff), r.merge(grRepo, grRevertSlug+grRevertTest)
	partial := r.merge(grRepo, grChange("cut.go", "a", "b")+grChange("cut_test.go", "c", "d"))
	r.merge(grRepo, grChange("cut.go", "b", "a"))
	late := r.merge(grRepo, grChange("late.go", "a", "b"))
	r.merge(grRepo, grChange("late.go", "b", "a"))
	early := r.merge(grRepo, grChange("early.go", "a", "b"))
	r.merge(grRepo, grChange("early.go", "b", "a"))
	closed := r.merge(grRepo, grChange("closed.go", "a", "b"))
	never := r.f.AddPull(grRepo, "", "b-change-1", "main", r.f.BotUser, "never merged")
	r.f.Close(grRepo, never.Number, r.f.BotUser)
	r.f.Handle(fmt.Sprintf("GET /api/v1/repos/%s/pulls/%d.diff", grRepo, never.Number), func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(grChange("closed.go", "b", "a")))
	})
	r.card("t-rev", grRepo, agent, grDay(30, 0))
	r.card("t-partial", grRepo, partial, grDay(30, 0))
	r.card("t-late", grRepo, late, grDay(17, 0))
	r.card("t-before", grRepo, early, grDay(33, 0))
	r.card("t-closed", grRepo, closed, grDay(30, 0))
	r.card("t-fix", "sf/other", 4, grDay(29, 0))
	if err := r.s.CreateTask(context.Background(), kernel.Task{ID: "t-refiled", RiskClass: "standard", BudgetEUR: 1, Status: "queued", Objective: "o", Repository: "sf/other", Source: factoryd.AlertSigNoz, Track: "direct"}); err != nil {
		t.Fatal(err)
	}
	r.alert("t-fix", "fp1", grDay(28, 0))
	r.alert("t-refiled", "fp1", grDay(30, 0))

	r.run()
	r.run()

	if got := r.revertedAt("t-rev"); got == nil || !got.Equal(r.mergedAt(grRepo, revert)) {
		t.Errorf("t-rev reverted_at = %v, want when #%d merged: %v", got, revert, r.mergedAt(grRepo, revert))
	}
	if got := r.revertedAt("t-fix"); got == nil || !got.Equal(*grDay(30, 0)) {
		t.Errorf("t-fix reverted_at = %v, want when its alert was filed again: %v", got, grDay(30, 0))
	}
	for _, id := range []string{"t-partial", "t-late", "t-before", "t-closed"} {
		if got := r.revertedAt(id); got != nil {
			t.Errorf("%s reverted_at = %v, want none", id, got)
		}
	}
	if got, want := r.reader("factory.task.reverted"), map[string]float64{"project=demo": 1, "project=sf/other": 1}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("factory.task.reverted = %v, want %v after two runs", got, want)
	}
}

// A pull request reverts a card when, for every file the card changed, it adds
// exactly the lines the card removed and removes exactly the lines it added,
// whichever way git aligned either diff. More files are allowed. A file it
// leaves alone, changes in the same direction or changes otherwise is no revert.
func TestARevertIsTheExactOppositeOfTheCardsNetChangePerFile(t *testing.T) {
	gitAgent, err := os.ReadFile("testdata/revert-agent-pr6.diff")
	if err != nil {
		t.Fatal(err)
	}
	gitRevert, err := os.ReadFile("testdata/revert-of-pr6.diff")
	if err != nil {
		t.Fatal(err)
	}
	anotherEdit := grRevertTest + "diff --git a/slug.go b/slug.go\n--- a/slug.go\n+++ b/slug.go\n@@ -1,3 +1,3 @@\n-func Max() int { return 64 }\n+func Max() int { return 32 }\n"
	cases := []struct {
		name         string
		agent, later string
		want         bool
	}{
		{"the whole revert", grAgentDiff, grRevertSlug + grRevertTest, true},
		{"the revert and another file", grAgentDiff, grReadmeDiff + grRevertTest + grRevertSlug, true},
		{"the revert of a quoted path too", grAgentDiff + grQuotedDiff, grRevertSlug + grRevertTest + grQuotedRevert, true},
		{"git's own revert, its loop moved the other way", string(gitAgent), string(gitRevert), true},
		{"partial overlap: one file", grAgentDiff, grRevertSlug, false},
		{"the same change again", grAgentDiff, grAgentDiff, false},
		{"another edit of the file", grAgentDiff, anotherEdit, false},
		{"another file only", grAgentDiff, grReadmeDiff, false},
		{"a quoted path left alone", grAgentDiff + grQuotedDiff, grRevertSlug + grRevertTest, false},
		{"git's change again", string(gitAgent), string(gitAgent), false},
		{"nothing", grAgentDiff, "", false},
		{"an empty card diff", "", grRevertSlug, false},
	}
	var repos []string
	for i := range cases {
		repos = append(repos, fmt.Sprintf("sf/rule-%d", i))
	}
	r := newGrPassRig(t, repos...)
	for i, tc := range cases {
		agent := r.merge(repos[i], tc.agent)
		r.merge(repos[i], tc.later)
		r.card(fmt.Sprintf("t-%d", i), repos[i], agent, grDay(30, 0))
	}
	r.run()
	for i, tc := range cases {
		if got := r.revertedAt(fmt.Sprintf("t-%d", i)) != nil; got != tc.want {
			t.Errorf("%s: reverted = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// The pass writes each card's diff size: the changed files (a file the diff
// names twice counts once) and the inserted and deleted lines. A card whose diff
// is empty keeps NULL.
func TestThePassWritesEachCardsDiffSize(t *testing.T) {
	r := newGrPassRig(t, grRepo)
	one := r.merge(grRepo, grChange("a.go", "one", "two"))
	two := r.merge(grRepo, grChange("b.go", "x", "y")+grChange("c.go", "p", "q")+grChange("b.go", "y", "z"))
	empty := r.merge(grRepo, "")
	r.card("t-one", grRepo, one, grDay(30, 0))
	r.card("t-two", grRepo, two, grDay(30, 0))
	r.card("t-empty", grRepo, empty, grDay(30, 0))
	if f, i, d := r.size("t-one"); f != nil || i != nil || d != nil {
		t.Fatalf("a card the pass has not seen has diff size %v/%v/%v, want NULL", f, i, d)
	}

	r.run()

	for id, want := range map[string][3]any{"t-one": {int64(1), int64(1), int64(1)}, "t-two": {int64(2), int64(3), int64(3)}, "t-empty": {nil, nil, nil}} {
		if f, i, d := r.size(id); f != want[0] || i != want[1] || d != want[2] {
			t.Errorf("%s diff size = %v/%v/%v, want %v", id, f, i, d, want)
		}
	}
}

// A diff Forgejo cut at 1 MiB records no size, and the log names the pull request.
func TestAnOverlongDiffRecordsNoSizeAndIsLogged(t *testing.T) {
	r := newGrPassRig(t, grRepo)
	big := r.merge(grRepo, "diff --git a/big.go b/big.go\n@@ -1 +1,2 @@\n+x\n"+strings.Repeat("y", 1<<20))
	r.card("t-big", grRepo, big, grDay(30, 0))
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	r.run()

	if f, i, d := r.size("t-big"); f != nil || i != nil || d != nil {
		t.Errorf("a cut diff recorded %v/%v/%v", f, i, d)
	}
	if got := buf.String(); !strings.Contains(got, fmt.Sprintf("pull request #%d", big)) || !strings.Contains(got, "no diff size") {
		t.Errorf("the cut went unlogged: %q", got)
	}
}

// A removed project's repository is gone from Forgejo: its cards have nothing
// left to revert, and the pass goes on to the others without an error.
func TestThePassSkipsARemovedRepository(t *testing.T) {
	r := newGrPassRig(t, grRepo)
	agent := r.merge(grRepo, grAgentDiff)
	r.merge(grRepo, grRevertSlug+grRevertTest)
	r.card("t-gone", "gone/gone", 3, grDay(30, 0))
	r.card("t-here", grRepo, agent, grDay(30, 0))

	r.run()

	if r.revertedAt("t-here") == nil || r.revertedAt("t-gone") != nil {
		t.Errorf("t-here reverted %v, t-gone %v; want only t-here", r.revertedAt("t-here"), r.revertedAt("t-gone"))
	}
}

// Only a done card with a pull request, not a roll, finished within the pass's
// reach and not marked is a candidate: no other card is marked, however its
// pull request was reverted. A card marked once is not marked again.
func TestThePassJudgesOnlyDoneCardsWithAPullRequestWithinItsReach(t *testing.T) {
	r := newGrPassRig(t, grRepo)
	agent := r.merge(grRepo, grAgentDiff)
	r.merge(grRepo, grRevertSlug+grRevertTest)
	r.card("t-a", grRepo, agent, grDay(30, 0))
	r.card("t-nopr", grRepo, 0, grDay(30, 0))
	r.card("t-failed", grRepo, agent, grDay(30, 0))
	r.card("t-roll", grRepo, agent, grDay(30, 0))
	r.card("t-old", grRepo, agent, grDay(1, 0))
	for id, set := range map[string]string{"t-failed": "status = 'failed'", "t-roll": "source = 'roll'"} {
		if _, err := r.s.DB().Exec(`UPDATE tasks SET ` + set + ` WHERE id = '` + id + `'`); err != nil {
			t.Fatal(err)
		}
	}

	r.run()
	first := r.revertedAt("t-a")
	r.run()

	if first == nil {
		t.Fatal("t-a is not marked")
	}
	if again := r.revertedAt("t-a"); !again.Equal(*first) {
		t.Errorf("t-a marked again: %v then %v", first, again)
	}
	for _, id := range []string{"t-nopr", "t-failed", "t-roll", "t-old"} {
		if got := r.revertedAt(id); got != nil {
			t.Errorf("%s reverted_at = %v, want none", id, got)
		}
	}
}

// A fix is reverted when its alert is filed again after it finished, within 14
// days of it and of the pass's reach. Another alert, one filed before the fix, one
// filed after the window, a fix still running, and a fix finished before the
// pass's reach do not mark it.
func TestAFixIsRevertedByItsAlertFiledAgainWithinTheWindow(t *testing.T) {
	r := newGrPassRig(t, grRepo)
	filed := func(id string) {
		if err := r.s.CreateTask(context.Background(), kernel.Task{ID: id, RiskClass: "standard", BudgetEUR: 1, Status: "queued", Objective: "o", Repository: "sf/other", Source: factoryd.AlertSigNoz, Track: "direct"}); err != nil {
			t.Fatal(err)
		}
	}
	fix := func(id, status string, finished *time.Time) {
		filed(id)
		if _, err := r.s.DB().Exec(`UPDATE tasks SET status = $2, finished_at = $3 WHERE id = $1`, id, status, finished); err != nil {
			t.Fatal(err)
		}
	}
	fix("t-fix", "done", grDay(29, 0))
	filed("t-refiled")
	fix("t-fix-late", "done", grDay(17, 0))
	filed("t-refiled-late")
	fix("t-fix-open", "running", nil)
	filed("t-again")
	r.alert("t-fix", "fp1", grDay(28, 0))
	r.alert("t-refiled", "fp1", grDay(30, 0))
	r.alert("t-fix-late", "fp2", grDay(18, 0))
	r.alert("t-refiled-late", "fp2", grDay(33, 0))
	r.alert("t-fix-open", "fp3", grDay(29, 0))
	r.alert("t-again", "fp3", grDay(30, 0))
	// finished before the pass's reach, refiled within its own 14 days
	fix("t-hist", "done", grDay(14, 0))
	filed("t-hist-refiled")
	r.alert("t-hist", "fp4", grDay(13, 0))
	r.alert("t-hist-refiled", "fp4", grDay(20, 0))

	r.run()
	r.run()

	if got := r.revertedAt("t-fix"); got == nil || !got.Equal(*grDay(30, 0)) {
		t.Errorf("t-fix reverted_at = %v, want when the alert was filed again: %v", got, grDay(30, 0))
	}
	for _, id := range []string{"t-fix-late", "t-fix-open", "t-hist"} {
		if got := r.revertedAt(id); got != nil {
			t.Errorf("%s reverted_at = %v, want none", id, got)
		}
	}
	if got, want := r.reader("factory.task.reverted"), map[string]float64{"project=sf/other": 1}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("factory.task.reverted = %v, want %v", got, want)
	}
}

// grReversed is a book whose candidates come newest finish first.
type grReversed struct{ *factoryd.PGStore }

func (b grReversed) RevertCandidates(ctx context.Context, since time.Time) ([]kernel.Task, error) {
	tasks, err := b.PGStore.RevertCandidates(ctx, since)
	slices.Reverse(tasks)
	return tasks, err
}

// The pass reads a repository's merged pull requests back to its oldest candidate's finish,
// whatever order the book lists the candidates in: the revert of the card that finished first
// merged before the other card finished.
func TestThePassReadsBackToTheOldestCandidateOfARepository(t *testing.T) {
	r := newGrPassRig(t, grRepo)
	r.pass.Book = grReversed{r.s}
	first := r.merge(grRepo, grAgentDiff)
	r.merge(grRepo, grRevertSlug+grRevertTest)
	second := r.merge(grRepo, grChange("later.go", "a", "b"))
	r.card("t-first", grRepo, first, grDay(33, 0))
	r.card("t-second", grRepo, second, grDay(33, 0))
	if _, err := r.s.DB().Exec(`UPDATE tasks SET finished_at = $2 WHERE id = $1`, "t-first", r.mergedAt(grRepo, first).Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.DB().Exec(`UPDATE tasks SET finished_at = $2 WHERE id = $1`, "t-second", r.mergedAt(grRepo, second).Add(time.Second)); err != nil {
		t.Fatal(err)
	}

	r.run()

	if r.revertedAt("t-first") == nil || r.revertedAt("t-second") != nil {
		t.Errorf("t-first reverted %v, t-second %v; want only t-first marked", r.revertedAt("t-first"), r.revertedAt("t-second"))
	}
}
