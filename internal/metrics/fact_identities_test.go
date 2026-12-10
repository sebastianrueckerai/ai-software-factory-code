package metrics_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
)

func factTimeline(t *testing.T) (*factoryd.Timeline, *objectstest.Store) {
	t.Helper()
	o := objectstest.New(t)
	return &factoryd.Timeline{Objects: &objects.S3{Endpoint: o.URL, Region: o.Region, Bucket: o.Bucket,
		AccessKey: o.AccessKey, SecretKey: o.SecretKey}}, o
}

func TestATimelineHoldsOneLinePerFactIdentityPerTask(t *testing.T) {
	ctx := context.Background()
	tl, o := factTimeline(t)
	end := factoryd.SessionEndFact{Session: "s-1", Attempt: 2, Parent: "p", Model: "big",
		Outcome: string(factoryd.OutcomePushed), Cause: "OOMKilled", Summary: "done", Started: time.Date(2026, 10, 30, 9, 0, 0, 0, time.UTC)}
	for _, c := range []struct {
		name string
		fact factoryd.StepFact
		step string
		want bool
	}{
		{"the session's end", end, "session_end", true},
		{"the retry after the crash", factoryd.SessionEndFact{Session: "s-1", Attempt: 2, Outcome: string(factoryd.OutcomeWallClock)}, "session_end", false},
		{"the session's next attempt", factoryd.SessionEndFact{Session: "s-1", Attempt: 3}, "session_end", true},
		{"another session", factoryd.SessionEndFact{Session: "s-2", Attempt: 1}, "session_end", true},
		{"a review of the head", factoryd.ReviewAttemptFact{PR: 7, Commit: "a1b2c3", Round: 1, Verdict: "concerns"}, "model_review", true},
		{"the same round again", factoryd.ReviewAttemptFact{PR: 7, Commit: "a1b2c3", Round: 1, Verdict: "approve"}, "model_review", false},
		{"the next round", factoryd.ReviewAttemptFact{PR: 7, Commit: "a1b2c3", Round: 2}, "model_review", true},
	} {
		if wrote, err := tl.AppendFactOnce(ctx, "t-1", c.step, c.fact); err != nil || wrote != c.want {
			t.Errorf("%s: wrote %t, %v; want %t", c.name, wrote, err, c.want)
		}
	}
	body, ok := o.Object("sessions/t-1/timeline.jsonl")
	if !ok {
		t.Fatal("no timeline written")
	}
	if lines := bytes.Count(body, []byte("\n")); lines != 5 {
		t.Fatalf("%d timeline lines, want 5:\n%s", lines, body)
	}
	var first map[string]any
	if err := json.Unmarshal(bytes.Split(body, []byte("\n"))[0], &first); err != nil {
		t.Fatal(err)
	}
	if first["session"] != "s-1" || first["attempt"] != float64(2) || first["outcome"] != string(factoryd.OutcomePushed) ||
		first["step"] != "session_end" || first["started"] != "2026-10-30T09:00:00Z" || first["cause"] != "OOMKilled" {
		t.Fatalf("first line = %v, want the first write's", first)
	}
	if wrote, err := tl.AppendFactOnce(ctx, "t-2", "session_end", end); err != nil || !wrote {
		t.Errorf("t-2 wrote %t, %v; want true", wrote, err)
	}
}

func TestAnIdentityIsPerStepNotPerTimeline(t *testing.T) {
	ctx := context.Background()
	tl, _ := factTimeline(t)
	a := factoryd.SessionEndFact{Session: "s-1", Attempt: 1}
	if wrote, err := tl.AppendFactOnce(ctx, "t-1", "session_end", a); err != nil || !wrote {
		t.Fatalf("wrote %t, %v", wrote, err)
	}
	if wrote, err := tl.AppendFactOnce(ctx, "t-1", "other_step", a); err != nil || !wrote {
		t.Fatalf("same identity under another step: wrote %t, %v; want true", wrote, err)
	}
}

func TestAnIdentityMatchesANumberHoweverTheTimelineEncodedIt(t *testing.T) {
	ctx := context.Background()
	tl, o := factTimeline(t)
	o.Put("sessions/t-1/timeline.jsonl", []byte("not json\n{\"step\":\"session_end\",\"session\":\"s-1\",\"attempt\":2.0}\n"))
	if wrote, err := tl.AppendFactOnce(ctx, "t-1", "session_end", factoryd.SessionEndFact{Session: "s-1", Attempt: 2}); err != nil || wrote {
		t.Fatalf("wrote %t, %v; want the line with attempt 2.0 to hold identity", wrote, err)
	}
	if wrote, err := tl.AppendFactOnce(ctx, "t-1", "session_end", factoryd.SessionEndFact{Session: "s-1", Attempt: 3}); err != nil || !wrote {
		t.Fatalf("wrote %t, %v; want true", wrote, err)
	}
}

func TestAFactRowFailureIsReturnedNotLogged(t *testing.T) {
	ctx := context.Background()
	s := factStore(t)
	tl := &factoryd.Timeline{Events: s}
	hold := factoryd.HoldIntervalFact{Repository: "sf/code", HeldSince: time.Date(2026, 10, 28, 9, 0, 0, 0, time.UTC), How: "closed"}
	if err := tl.RecordFactRow(ctx, hold.Event()); err != nil {
		t.Fatal(err)
	}
	if err := tl.RecordFactRow(ctx, hold.Event()); err != nil {
		t.Fatalf("repeat: %v", err)
	}
	if got := len(factEvents(t, s)); got != 1 {
		t.Fatalf("%d events, want 1", got)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	later := hold
	later.HeldSince = later.HeldSince.Add(time.Hour)
	if err := tl.RecordFactRow(canceled, later.Event()); err == nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want the store's failure", err)
	}
}

func TestATimelineWithoutARecorderRecordsNoFactRow(t *testing.T) {
	hold := factoryd.HoldIntervalFact{Repository: "sf/code"}
	if err := (&factoryd.Timeline{}).RecordFactRow(context.Background(), hold.Event()); err != nil {
		t.Fatal(err)
	}
	var none *factoryd.Timeline
	if err := none.RecordFactRow(context.Background(), hold.Event()); err != nil {
		t.Fatal(err)
	}
}
