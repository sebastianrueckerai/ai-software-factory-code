package console

import (
	"reflect"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A card's life as the Time section tells it: one run per stage in order, a
// session's start on the building run, and the checks, the review and a provider
// stall as notes on the run they fall in. Each building run shows its cost.
func TestRunsOfACardsLife(t *testing.T) {
	at := func(h, m int) time.Time { return time.Date(2026, 10, 14, h, m, 0, 0, time.UTC) }
	stamp := func(h, m, s int) string { return time.Date(2026, 10, 14, h, m, s, 0, time.UTC).Format(time.RFC3339) }
	task := kernel.Task{ID: "t-life", Kind: "agent", Status: "waiting-human", Track: "direct", Repository: "sf/code", CreatedAt: at(10, 0), SpentEUR: 0.70}
	status := func(h, m int, s string) kernel.Event {
		return kernel.Event{TaskID: "t-life", Kind: kernel.EventTaskStatus, At: at(h, m), Detail: map[string]any{"status": s}}
	}
	events := []kernel.Event{status(10, 5, "running"), status(10, 30, "in-review"), status(10, 36, "running"), status(10, 50, "in-review"),
		status(10, 57, "waiting-human"), {TaskID: "t-life", Kind: kernel.EventQuestionAsked, At: at(10, 57), Detail: map[string]any{"question": "Merge PR #9?"}}}
	steps := []map[string]any{
		{"step": "session_start", "time": stamp(10, 5, 30), "session": "s-1", "model": "small", "attempt": 1.0},
		{"step": "session_end", "time": stamp(10, 30, 0), "session": "s-1", "attempt": 1.0, "outcome": "pushed"},
		{"step": "checks", "time": stamp(10, 35, 50), "started": stamp(10, 30, 10), "state": "failure",
			"jobs": []any{map[string]any{"name": "test", "status": "failure"}, map[string]any{"name": "vet", "status": "success"}}},
		{"step": "session_start", "time": stamp(10, 36, 10), "session": "s-2", "model": "big", "attempt": 2.0},
		{"step": factoryd.StepProviderRefused, "time": stamp(10, 40, 0), "status": 429.0},
		{"step": "session_end", "time": stamp(10, 50, 0), "session": "s-2", "attempt": 2.0, "outcome": "pushed"},
		{"step": "checks", "time": stamp(10, 55, 0), "started": stamp(10, 50, 10), "state": "success",
			"jobs": []any{map[string]any{"name": "test", "status": "success"}, map[string]any{"name": "vet", "status": "success"}}},
		{"step": "model_review", "time": stamp(10, 56, 0), "verdict": "approve"},
	}
	calls := []policy.ModelCall{{At: at(10, 10), EUR: 0.30}, {At: at(10, 40), EUR: 0.40}}
	runs := runsOf(task, events, steps, calls, at(11, 30))
	want := []struct {
		kind, at, dur, note string
		eur                 float64
	}{
		{"queued", "10:00", "5 min", "", 0},
		{"building", "10:05", "25 min", "attempt 1, small, pushed", 0.30},
		{"verifying", "10:30", "6 min", "checks 1/2, test failed", 0},
		{"building", "10:36", "14 min", "stalled on the provider, 429 · attempt 2, big, pushed", 0.40},
		{"verifying", "10:50", "7 min", "checks 2/2 · review by factoryd: approve", 0},
		{"waiting on you", "10:57", "33 min", "asked: Merge PR #9?", 0},
	}
	if len(runs) != len(want) {
		t.Fatalf("%d runs, want %d: %+v", len(runs), len(want), runs)
	}
	for i, w := range want {
		r := runs[i]
		if r.Kind != w.kind || r.Start.UTC().Format("15:04") != w.at || r.Duration() != w.dur || r.Note() != w.note || r.EUR != w.eur {
			t.Errorf("run %d: %s at %s for %s, %q, €%.2f; want %s at %s for %s, %q, €%.2f", i, r.Kind, r.Start.UTC().Format("15:04"), r.Duration(), r.Note(), r.EUR, w.kind, w.at, w.dur, w.note, w.eur)
		}
	}
	if runs[1].Attempt != 1 || runs[1].Model != "small" || runs[3].Attempt != 2 || runs[3].Model != "big" {
		t.Errorf("the building runs' attempts: %+v, %+v", runs[1], runs[3])
	}
	if got, want := lifeLine(runs, task.SpentEUR), "52 min factory in 2 attempts · 38 min waiting · 0.70 EUR"; got != want {
		t.Errorf("the line is %q, want %q", got, want)
	}
	// a card without a session or an event is one queued run from its filing
	fresh := kernel.Task{ID: "t-new", Status: "queued", CreatedAt: at(11, 0)}
	if runs := runsOf(fresh, nil, nil, nil, at(11, 30)); len(runs) != 1 || runs[0].Kind != "queued" || runs[0].Minutes != 30 {
		t.Errorf("a fresh card's runs: %+v", runs)
	}
	if got := lifeLine(runsOf(fresh, nil, nil, nil, at(11, 30)), 0); got != "30 min waiting" {
		t.Errorf("a fresh card's line is %q", got)
	}
}

// A question withdrawn unanswered is a note on the run it falls in. The
// withdrawal puts the card in review again, after the minutes waiting on the
// human, and the next session builds from there.
func TestRunsOfACardsLifeNoteAWithdrawnQuestion(t *testing.T) {
	at := func(h, m, s int) time.Time { return time.Date(2026, 10, 15, h, m, s, 0, time.UTC) }
	task := kernel.Task{ID: "t-w", Kind: "agent", Status: "running", Track: "direct", CreatedAt: at(9, 50, 0)}
	status := func(t time.Time, s string) kernel.Event {
		return kernel.Event{TaskID: "t-w", Kind: kernel.EventTaskStatus, At: t, Detail: map[string]any{"status": s}}
	}
	const q = "The gate supervisor stopped ModelReview (attempt 1) past its bound of 10m0s: the model hangs"
	events := []kernel.Event{status(at(10, 0, 0), "in-review"), status(at(10, 15, 0), "waiting-human"),
		{TaskID: "t-w", Kind: kernel.EventQuestionAsked, At: at(10, 15, 0), Detail: map[string]any{"question": q, "comment": 601.0}},
		status(at(10, 20, 0), "in-review"),
		{TaskID: "t-w", Kind: kernel.EventQuestionWithdrawn, At: at(10, 20, 1), Detail: map[string]any{"question": q, "comment": 601.0, "reason": "the checks failed"}},
		status(at(10, 21, 0), "running"),
		{TaskID: "t-w", Kind: kernel.EventQuestionWithdrawn, At: at(10, 22, 0), Detail: map[string]any{"reason": "the flag no longer holds",
			"moments": kernel.Moments{{At: at(10, 21, 30), Layout: kernel.LayoutClock}}}}}
	runs := runsOf(task, events, nil, nil, at(10, 30, 0))
	want := []struct{ kind, at, note string }{
		{"queued", "09:50", ""},
		{"verifying", "10:00", ""},
		{"waiting on you", "10:15", "asked: " + q},
		{"verifying", "10:20", "withdrawn because the checks failed: " + q},
		{"building", "10:21", "withdrawn because the flag no longer holds"},
	}
	if len(runs) != len(want) {
		t.Fatalf("%d runs, want %d: %+v", len(runs), len(want), runs)
	}
	for i, w := range want {
		if r := runs[i]; r.Kind != w.kind || r.Start.UTC().Format("15:04") != w.at || r.Note() != w.note {
			t.Errorf("run %d: %s at %s, %q; want %s at %s, %q", i, r.Kind, r.Start.UTC().Format("15:04"), r.Note(), w.kind, w.at, w.note)
		}
	}
	if want := (kernel.Moments{{At: at(10, 21, 30), Layout: kernel.LayoutClock}}); !reflect.DeepEqual(runs[4].Moments, want) {
		t.Errorf("the building run's moments = %+v, want %+v", runs[4].Moments, want)
	}
}
