package policy_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

func TestRoutineNextCron(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	r := policy.Routine{Schedule: []policy.Trigger{{Cron: "0 6 * * 1"}}}
	now := time.Date(2026, 10, 12, 5, 40, 0, 0, berlin) // a Monday
	next, ok := r.NextCron(now, berlin)
	if !ok || !next.Equal(time.Date(2026, 10, 12, 6, 0, 0, 0, berlin)) {
		t.Fatalf("got %v %v", next, ok)
	}
	// the earliest of two patterns, read in the zone given, not now's
	r = policy.Routine{Schedule: []policy.Trigger{{Cron: "0 6 * * 1"}, {Cron: "30 7 * * *"}, {Merges: 4}}}
	next, ok = r.NextCron(time.Date(2026, 10, 12, 4, 10, 0, 0, time.UTC), berlin)
	if !ok || !next.Equal(time.Date(2026, 10, 12, 7, 30, 0, 0, berlin)) {
		t.Fatalf("two patterns: got %v %v", next, ok)
	}
	// a pattern that never fires leaves the others their next time
	r = policy.Routine{Schedule: []policy.Trigger{{Cron: "0 6 * * 1"}, {Cron: "0 0 30 2 *"}}}
	next, ok = r.NextCron(now, berlin)
	if !ok || !next.Equal(time.Date(2026, 10, 12, 6, 0, 0, 0, berlin)) {
		t.Fatalf("beside a pattern that never fires: got %v %v", next, ok)
	}
	if _, ok := (policy.Routine{Schedule: []policy.Trigger{{Cron: "0 0 30 2 *"}}}).NextCron(now, berlin); ok {
		t.Fatal("a pattern that never fires has a next time")
	}
	// both day fields restricted: the first Sunday of the month, as
	// Temporal fires it, not every Sunday and every day up to the 7th
	r = policy.Routine{Schedule: []policy.Trigger{{Cron: "0 3 1-7 * 0"}}}
	if next, ok = r.NextCron(now, berlin); !ok || !next.Equal(time.Date(2026, 11, 1, 3, 0, 0, 0, berlin)) {
		t.Fatalf("the first Sunday after Monday 12 October: got %v %v, want Sunday 1 November 03:00", next, ok)
	}
	if next, ok = r.NextCron(next, berlin); !ok || !next.Equal(time.Date(2026, 12, 6, 3, 0, 0, 0, berlin)) {
		t.Fatalf("the first Sunday after 1 November: got %v %v, want Sunday 6 December 03:00", next, ok)
	}
	if _, ok := (policy.Routine{Schedule: []policy.Trigger{{Cron: "0 0 30 2 1"}}}).NextCron(now, berlin); ok {
		t.Fatal("a Monday 30 February has a next time")
	}
	if _, ok := (policy.Routine{Schedule: []policy.Trigger{{Merges: 3}}}).NextCron(now, berlin); ok {
		t.Fatal("a merges-only routine has no next time")
	}
}

func TestCodeReviewRoutineSettings(t *testing.T) {
	zero, two := 0.0, 2.0
	base := policy.Routine{Name: "review", Title: "Review the code", Files: policy.FilesReport, Pass: policy.PassCodeReview}
	with := func(f func(*policy.Routine)) policy.Routine { r := base; f(&r); return r }
	for _, tc := range []struct {
		name string
		r    policy.Routine
		want string
	}{
		{"none", base, ""},
		{"all", with(func(r *policy.Routine) {
			r.Stages, r.Factor, r.Starts, r.Cleanup = []string{"numbers", "comparison"}, &two, []string{"cmd/factoryd"}, policy.CleanupStart
		}), ""},
		{"cleanup ask", with(func(r *policy.Routine) { r.Cleanup = policy.CleanupAsk }), ""},
		{"unknown cleanup", with(func(r *policy.Routine) { r.Cleanup = "now" }), `cleanup "now" is not one of [ask start]`},
		{"cleanup on another pass", policy.Routine{Name: "waits", Title: "Waits", Files: policy.FilesReport, Pass: policy.PassLongWaits, Cleanup: policy.CleanupStart},
			`cleanup are the code-review pass's settings, and this routine's pass is "long-waits"`},
		{"unknown stage", with(func(r *policy.Routine) { r.Stages = []string{"numbers", "numbres"} }),
			`stages: "numbres" is not one of [numbers findings comparison]`},
		{"stage twice", with(func(r *policy.Routine) { r.Stages = []string{"numbers", "numbers"} }), `stages: "numbers" is given twice`},
		{"factor 0", with(func(r *policy.Routine) { r.Factor = &zero }), "factor 0: a number above 0"},
		{"empty start", with(func(r *policy.Routine) { r.Starts = []string{"a", ""} }), "starts: a start is a non-empty name"},
		{"settings on another pass", policy.Routine{Name: "waits", Title: "Waits", Files: policy.FilesReport, Pass: policy.PassLongWaits, Stages: []string{"numbers"}},
			`stages, factor, starts and cleanup are the code-review pass's settings, and this routine's pass is "long-waits"`},
		{"factor on a brief routine", policy.Routine{Name: "note", Title: "Note", Files: policy.FilesReport, Factor: &two},
			`this routine's pass is ""`},
		{"a brief", with(func(r *policy.Routine) { r.Brief = "routines/review.md" }), "the code-review pass has no brief"},
		{"while_open", with(func(r *policy.Routine) { r.WhileOpen = policy.WhileOpenHold }), "while_open is a card's rule"},
		{"files agent", with(func(r *policy.Routine) { r.Files = policy.FilesAgent }), "pass is a pull-request or report routine's"},
	} {
		err := tc.r.Validate("project demo")
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: %v", tc.name, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: got %v, want an error with %q", tc.name, err, tc.want)
		}
	}
	if base.ReviewCleanup() != policy.CleanupAsk || (policy.Routine{Cleanup: policy.CleanupStart}).ReviewCleanup() != policy.CleanupStart {
		t.Error("the cleanup defaults to ask and keeps start")
	}
	if base.WhileOpenRule() != policy.WhileOpenFile || (policy.Routine{}).WhileOpenRule() != policy.WhileOpenHold {
		t.Error("a code-review routine always files its run, every other defaults to hold")
	}
	if got := base.ReviewStages(); !slices.Equal(got, []string{"numbers", "findings", "comparison"}) {
		t.Errorf("default stages %v", got)
	}
}
