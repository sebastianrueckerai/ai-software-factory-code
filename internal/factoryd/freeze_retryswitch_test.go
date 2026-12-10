package factoryd

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/workflow"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A retry press signalled before a session starts is that session's probe, so the start drops it and the
// next dated wait runs to its reset. A press after the session started ends the wait at once.
func TestRetryPressBeforeASessionEndsNoLaterWait(t *testing.T) {
	const words = "rate limit exceeded until 2026-10-14 18:30:00 (Asia/Singapore)"
	for name, tc := range map[string]struct {
		press  time.Duration
		before bool
		ended  []time.Time
	}{
		"a press mid-s1":                    {time.Minute, false, []time.Time{oct(14, 9, 2), oct(14, 9, 6), oct(14, 10, 32)}},
		"a press mid-s2":                    {5 * time.Minute, false, []time.Time{oct(14, 9, 2), oct(14, 9, 6), oct(14, 9, 8)}},
		"a press mid-s1, a run from before": {time.Minute, true, []time.Time{oct(14, 9, 2), oct(14, 9, 6), oct(14, 9, 8)}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newWorkflowHarness(t)
			if tc.before {
				h.env.OnGetVersion("retry-press-drop", workflow.DefaultVersion, versionRetryPressDrop).Return(workflow.DefaultVersion)
			}
			results := []SessionResult{refusedSession, limitRefused(oct(14, 10, 30), words), pushed("s3", "c1")}
			var ended []time.Time
			h.env.OnActivity(ActivityRunSession, mock.Anything, mock.Anything).After(2 * time.Minute).Return(
				func(ctx context.Context, in SessionInput) (SessionResult, error) {
					h.sessions, ended = append(h.sessions, in), append(ended, h.env.Now())
					return results[min(len(h.sessions), len(results))-1], nil
				})
			var waits []ProviderWait
			h.env.OnActivity(ActivityProviderWait, mock.Anything, "t1", mock.Anything).Return(
				func(ctx context.Context, taskID string, w ProviderWait) error {
					waits = append(waits, w)
					return nil
				})
			h.signalAfter(tc.press, SignalProviderRetry, TaskSignal{Author: "sebastian"})
			h.mergedAfterChecks(t, 5*time.Hour)
			if !sameTimes(ended, tc.ended) {
				t.Fatalf("sessions ended at %v, want %v", ended, tc.ended)
			}
			if len(waits) != 2 || waits[0].Backoff != 2*time.Minute || !waits[1].Until.Equal(oct(14, 10, 30)) || waits[1].Backoff != 84*time.Minute {
				t.Fatalf("provider waits = %+v, want the 2m ladder step, then 84m to the 10:30 reset", waits)
			}
		})
	}
}

// A retry on a frozen case presses the retry switch on the freeze card, whether a human's on rung 3 or
// the project agent's on rung 2, and the factory's own rung 0 presses nothing. Every card the switch does not own is refused with its state and what follows.
func TestActRetryOnAFrozenCaseRunsTheRetrySwitch(t *testing.T) {
	ctx := context.Background()
	r, store, objects, _, _ := newRetryRig(t)
	clock := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	r.now = func() time.Time { return clock }
	v := r.cfg.Policy()
	doc := v.Document
	doc.Classes = maps.Clone(doc.Classes)
	coder := doc.Classes["coder"]
	coder.Provider = "zai"
	doc.Classes["coder"], doc.Classes["plain"], doc.Classes["big"] = coder, policy.Class{}, coder
	doc.ProviderLimits = map[string]policy.ProviderLimit{"zai": {TZ: "Asia/Singapore"}}
	v.Tree.Document = doc
	r.cfg.Policy = func() policy.Version { return v }
	for _, c := range []Task{
		{ID: "t-z", Kind: "agent", Status: "running", Gate: GateProvider, RequiredCapabilities: []string{"coder"}, IssueNumber: 7},
		{ID: "t-y", Kind: "agent", Status: "running", Gate: GateProvider, RequiredCapabilities: []string{"plain"}},
		{ID: "t-x", Kind: "agent", Status: "running", Gate: GateSession, RequiredCapabilities: []string{"coder"}},
		{ID: "t-w", Kind: "agent", Status: "running", Gate: GateProvider, RequiredCapabilities: []string{"coder"}},
		{ID: "t-v", Kind: "agent", Status: "running", Gate: GateProvider, RequiredCapabilities: []string{"big"}},
		{ID: "t-u", Kind: "agent", Status: "running", Gate: GateProvider, RequiredCapabilities: []string{"coder"}},
		{ID: "t-fz", Kind: "human", Status: "waiting-human", Source: SourceFreezeCard, IssueNumber: 8,
			Objective: freezeCardTitle("coder") + "\n\n" + freezeClassMarker("coder")},
		{ID: "t-fr", Kind: "human", Status: "waiting-human", Source: SourceFreezeCard, IssueNumber: 10,
			Objective: freezeCardTitle("plain") + "\n\n" + fmt.Sprintf(freezeResumedFace, "plain", "2026-11-21T12:00:00Z", "1h 00m", "2026-11-21T12:05:00Z", "2026-11-21T11:00:00Z", "2026-11-21T16:00:00Z")},
		{ID: "t-fd", Kind: "human", Status: "done", Source: SourceFreezeCard, IssueNumber: 11,
			Objective: freezePressedBody("coder", "sebastian", clock.Add(-time.Hour), "2026-11-21T11:30:00Z", new(Moments))},
	} {
		c.Track, c.Repository = policy.TrackDirect, "linkshort/linkshort"
		if err := store.CreateTask(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	for id, line := range map[string]string{"t-z": `"2026-11-21T11:00:00Z","backoff_s":18000`, "t-v": `"2026-11-21T11:00:00Z","backoff_s":18000`,
		"t-w": `"2026-11-21T11:59:00Z","backoff_s":120`, "t-u": `"2026-11-21T10:00:00Z","backoff_s":3600`} {
		if err := objects.Put(ctx, "sessions/"+id+"/timeline.jsonl", []byte(`{"step":"provider_refused","time":`+line+"}\n")); err != nil {
			t.Fatal(err)
		}
	}
	var pressed []string
	r.RetryFreeze = func(_ context.Context, cardID, by, via string) error {
		pressed = append(pressed, cardID+" by "+by+" via "+via)
		return nil
	}
	want := []CaseAction{{Action: ActRetry, Args: map[string]any{"freeze_card": "t-fz"},
		Result: "Ended the provider freeze: its hold cleared, its freeze card closed, and its frozen cards call the provider again."}}
	for _, in := range []ActInput{
		{TaskID: "t-z", By: "sebastian", Via: ViaConsole, Rung: 3, Res: Resolution{Action: ActRetry}},
		{TaskID: "t-fz", By: ChatUser, Via: ViaChat, Rung: 2, Res: Resolution{Action: ActRetry}},
	} {
		got, err := r.Act(ctx, in)
		if err != nil || !reflect.DeepEqual(got.Did, want) {
			t.Fatalf("%s's retry on %s = %+v, %v; want the press on t-fz", in.By, in.TaskID, got.Did, err)
		}
	}
	if !slices.Equal(pressed, []string{"t-fz by sebastian via " + ViaConsole, "t-fz by " + ChatUser + " via " + ViaChat}) {
		t.Fatalf("pressed %q, want t-fz by the human, then by the project agent", pressed)
	}
	var refused ErrActRefused
	if _, err := r.Act(ctx, ActInput{TaskID: "t-z", By: FactoryDecider, Rung: 0, Res: Resolution{Action: ActRetry}}); !errors.As(err, &refused) ||
		!strings.HasPrefix(err.Error(), "the factory ends no provider freeze, which a human's press or the factory agent's ends: hand it up (`hand_up`) with `retry` as the recommendation") {
		t.Fatalf("rung 0's retry = %v, want the refusal naming who presses", err)
	}
	const ladder = "no provider freeze holds the card: its newest provider refusal named no reset beyond the ladder's longest backoff of 30 minutes, so its next session starts by itself"
	for id, want := range map[string]string{
		"t-y":  "the card waits on the provider, but its timeline records no provider refusal, so retry cannot tell a freeze from the ladder's backoff: its wait ends by itself, or Retry now on its class's open freeze card ends a freeze",
		"t-u":  "no provider freeze holds the card any more: the reset 2026-11-21T11:00:00Z its provider limit named passed, so its next session starts by itself, and retry has no freeze to end",
		"t-x":  "no failed dependency is open to a retry, and no provider freeze holds the card: retry files a failed dependency again or ends a freeze, so pick the action the card's wait needs",
		"t-w":  ladder + " at 2026-11-21T12:01:00Z, and retry ends no freeze there",
		"t-v":  "the card waits to the provider limit's reset 2026-11-21T16:00:00Z, and no freeze card of the big class stands open to end the freeze sooner: the card starts by itself at the reset",
		"t-fr": "the plain class resumed on its own and #10 closes itself at 2026-11-21T12:05:00Z: nothing waits for a retry, its frozen cards wake once the class has run for five minutes, and a new limit opens a freeze card again",
		"t-fd": "the freeze of #11 ended, the card is done: nothing waits for a retry, and a new limit on the class opens a freeze card again",
	} {
		if _, err := r.Act(ctx, ActInput{TaskID: id, By: "sebastian", Rung: 3, Res: Resolution{Action: ActRetry}}); !errors.As(err, &refused) || !strings.Contains(err.Error(), want) {
			t.Fatalf("the retry on %s = %v, want the refusal %q", id, err, want)
		}
	}
	store.failFreezeCards = errors.New("the store is down")
	if _, err := r.Act(ctx, ActInput{TaskID: "t-z", By: "sebastian", Rung: 3, Res: Resolution{Action: ActRetry}}); !errors.As(err, &refused) ||
		!strings.Contains(err.Error(), "the class's freeze cards could not be read, so it is unknown whether a provider freeze holds the card, which `retry` needs: try again in a minute") {
		t.Fatalf("the retry on t-z with the freeze cards unread = %v, want the unread refusal", err)
	}
	store.failFreezeCards = nil
	got, err := r.Act(ctx, ActInput{TaskID: "t-b", By: "sebastian", Rung: 3, Res: Resolution{Action: ActRetry}})
	if err != nil || len(got.Did) != 1 || got.Did[0].Args["task_id"] != "t-a" || got.Did[0].Args["replacement"] != int64(9) {
		t.Fatalf("t-b's retry = %+v, %v; want #9 filed in place of t-a", got.Did, err)
	}
	if len(pressed) != 2 {
		t.Fatalf("pressed %q, want no press past the two", pressed)
	}
	// a press that cleared the hold and failed part after it reaches the
	// answer's caller as it is, for the caller's own sentence
	r.RetryFreeze = func(context.Context, string, string, string) error {
		return &PartialPressError{Err: errors.New("wake t-z: temporal unavailable")}
	}
	var part *PartialPressError
	if _, err := r.Act(ctx, ActInput{TaskID: "t-z", By: "sebastian", Rung: 3, Res: Resolution{Action: ActRetry}}); !errors.As(err, &part) {
		t.Fatalf("a press that failed past the clear = %v, want its PartialPressError", err)
	}
}

// The freeze card's Retry now is its own answer. A human's press on its case runs the retry switch and
// ends the case, rung 1's press is refused, and the switch's refusal comes back as Act's with the case still open.
func TestTheFreezeCardsRetryNowRunsTheRetrySwitch(t *testing.T) {
	ctx := context.Background()
	g := newFactsRig(t)
	card := Task{ID: "t-fz", Kind: "human", Status: "waiting-human", Source: SourceFreezeCard, Repository: "demo-app/demo-app", IssueNumber: 8,
		Objective: freezeCardTitle("coder") + "\n\n" + freezeClassMarker("coder")}
	g.store.tasks[card.ID] = card
	g.store.cases = []Case{{ID: 9, TaskID: card.ID, Repository: card.Repository, Kind: CaseHumanCard, Status: CaseAtHuman}}
	asked := freezeAsk(FreezeQuestion(FreezeEvent{Class: "coder", Reset: "2026-11-21T17:00:00Z"}, 2, time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC), time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC))).Event(card)
	asked.Detail["case_id"] = 9
	g.store.events = append(g.store.events, asked)
	var pressed []string
	var refusal error
	g.r.RetryFreeze = func(_ context.Context, cardID, by, via string) error {
		pressed = append(pressed, cardID+" by "+by+" via "+via)
		return refusal
	}
	retry := ActInput{TaskID: card.ID, CaseID: 9, By: "sebastian", Via: ViaConsole, Rung: 3, Res: Resolution{Action: ActRetry, Note: "Retry now"}}
	var refused ErrActRefused
	checkin := retry
	checkin.Rung = 1
	if _, err := g.r.Act(ctx, checkin); !errors.As(err, &refused) || err.Error() != "the check-in may not answer a human card: the factory agent and the human may" || len(pressed) != 0 {
		t.Fatalf("rung 1's retry = %v, pressed %q; want the human card's refusal and no press", err, pressed)
	}
	refusal = ErrNoFreeze("the freeze of #8 ended, the card is done: nothing waits for a retry, and the class's next freeze opens its card again")
	if _, err := g.r.Act(ctx, retry); !errors.As(err, &refused) || err.Error() != refusal.Error() || g.store.cases[0].Status != CaseAtHuman {
		t.Fatalf("a press the switch refuses = %v, case %s; want its refusal and the case open", err, g.store.cases[0].Status)
	}
	refusal = nil
	got, err := g.r.Act(ctx, retry)
	want := []CaseAction{{Action: ActRetry, Args: map[string]any{"freeze_card": "t-fz"},
		Result: "Ended the provider freeze: its hold cleared, its freeze card closed, and its frozen cards call the provider again."}}
	if err != nil || !reflect.DeepEqual(got.Did, want) || g.store.cases[0].Status != CaseResolved {
		t.Fatalf("the human's Retry now = %+v, %v, case %s; want the press and the case ended", got.Did, err, g.store.cases[0].Status)
	}
	if !slices.Equal(pressed, []string{"t-fz by sebastian via console", "t-fz by sebastian via console"}) {
		t.Fatalf("pressed %q, want the refused press and the taken one, both on the freeze card by the human through the console", pressed)
	}
}
