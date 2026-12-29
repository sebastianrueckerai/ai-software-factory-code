package roll_test

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/roll"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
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
	pass    *roll.RevertPass
	wf      *mfWorkflows
	reader  func(name string) map[string]float64
	counter int
}

func newGrPassRig(t *testing.T, repos ...string) *grPassRig {
	t.Helper()
	f, c := grForge(t, repos...)
	s, _ := grStore(t, map[string]string{"demo": grRepo})
	m, reader := grMetrics(t)
	o := objectstest.New(t)
	tl := &factoryd.Timeline{Objects: &objects.S3{Endpoint: o.URL, Region: o.Region, Bucket: o.Bucket, AccessKey: o.AccessKey, SecretKey: o.SecretKey, HTTP: o.Client()}, Store: s, Events: s}
	wf := &mfWorkflows{}
	return &grPassRig{t: t, f: f, c: c, s: s, wf: wf,
		pass:   &roll.RevertPass{Book: s, Forgejo: c, Workflows: wf, Timeline: tl, Metrics: m, Now: func() time.Time { return grPassNow }},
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
	r.cardOf(kernel.Task{ID: id, Objective: "o", Repository: repository, Source: "webhook"}, pr, finished)
}

// cardOf is card for task t, whose risk class, budget and track are the rig's.
func (r *grPassRig) cardOf(t kernel.Task, pr int64, finished *time.Time) {
	r.t.Helper()
	ctx := context.Background()
	t.RiskClass, t.BudgetEUR, t.Status, t.Track = "standard", 1, "queued", "direct"
	if err := r.s.CreateTask(ctx, t); err != nil {
		r.t.Fatal(err)
	}
	id := t.ID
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

func (r *grPassRig) alert(task, fingerprint string, raised *time.Time) {
	r.t.Helper()
	if _, err := r.s.DB().Exec(`INSERT INTO alerts (kind, source, task_id, fingerprint, raised_at) VALUES ($1, 'e', $2, $3, $4)`, alerts.AlertSigNoz, task, fingerprint, raised); err != nil {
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
	if err := r.s.CreateTask(context.Background(), kernel.Task{ID: "t-refiled", RiskClass: "standard", BudgetEUR: 1, Status: "queued", Objective: "o", Repository: "sf/other", Source: alerts.AlertSigNoz, Track: "direct"}); err != nil {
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

// A card whose pull request's diff is past 1 MiB gets no diff size: two
// runs read that diff once and log it once, since a merged diff stays as
// it is.
func TestThePassReadsADiffPastItsBoundOnce(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	r := newGrPassRig(t, grRepo)
	n := grMerge(t, r.f, r.c, grRepo, "a big change", map[string]string{"big.txt": "x\n"})
	reads := 0
	r.f.Handle(fmt.Sprintf("GET /api/v1/repos/%s/pulls/%d.diff", grRepo, n), func(w http.ResponseWriter, _ *http.Request) {
		reads++
		_, _ = w.Write(bytes.Repeat([]byte("+"), 1<<20))
	})
	r.card("t-big", grRepo, n, grDay(30, 0))

	r.run()
	r.run()

	line := fmt.Sprintf("revert pass: pull request #%d of %s is past 1 MiB", n, grRepo)
	if got := strings.Count(logs.String(), line); reads != 1 || got != 1 {
		t.Fatalf("the diff read %d times and logged %d times over two runs, want once each:\n%s", reads, got, logs.String())
	}
}

// The work that a card took off main comes back with a later pull request: that
// undoes the card's diff, and the card did not fail for it. A line that names no
// card's merge, as that of an agent's own commit, saves no card from its mark.
func TestWorkThatComesBackDoesNotMarkItsRevertReverted(t *testing.T) {
	for _, ofACard := range []bool{true, false} {
		t.Run(map[bool]string{true: "a card's merge", false: "no card's"}[ofACard], func(t *testing.T) {
			r := newGrPassRig(t, grRepo)
			works := grMerge(t, r.f, r.c, grRepo, "works", map[string]string{"w.txt": "w\n"})
			taken := r.f.Branch(grRepo, "main")
			if ofACard {
				r.card("t-works", grRepo, works, grDay(29, 0))
				if err := r.s.SetTaskMergeCommit(t.Context(), "t-works", taken); err != nil {
					t.Fatal(err)
				}
				r.f.Handle(fmt.Sprintf("GET /api/v1/repos/%s/pulls/%d.diff", grRepo, works), func(http.ResponseWriter, *http.Request) {})
			}
			r.f.Commit(grRepo, "repair", "Revert works\n\nThis reverts commit "+taken+".", map[string]string{"w.txt": ""})
			pr := r.f.AddPull(grRepo, "", "repair", "main", r.f.BotUser, "Repair main")
			if err := r.c.MergePullRequestAsBot(t.Context(), "sf", "repo", pr.Number, r.f.Branch(grRepo, "repair"), forge.Attribution{}, "Repair main"); err != nil {
				t.Fatal(err)
			}
			merge := r.f.Branch(grRepo, "main")
			r.f.Handle(fmt.Sprintf("GET /api/v1/repos/%s/pulls/%d.diff", grRepo, pr.Number), func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(grChange("w.go", "a", "b")))
			})
			r.merge(grRepo, grChange("w.go", "b", "a"))
			r.cardOf(kernel.Task{ID: "t-repair", Objective: "o", Repository: grRepo, Source: kernel.SourceMainFix}, pr.Number, grDay(30, 0))
			if err := r.s.SetTaskMergeCommit(t.Context(), "t-repair", merge); err != nil {
				t.Fatal(err)
			}
			r.run()
			if at := r.revertedAt("t-repair"); (at != nil) == ofACard {
				t.Fatalf("the repair card is marked reverted at %v, want a mark: %v", at, !ofACard)
			}
		})
	}
}
