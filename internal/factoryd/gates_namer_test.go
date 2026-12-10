package factoryd

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// fakeNameStore records the namer's writes; open are the names the
// project's other open plans hold.
type fakeNameStore struct {
	answerRepairs
	open  []string
	names map[string]string
	// plans are the project's plan tasks; closed holds the ids of the
	// ended ones
	plans  []Task
	closed map[string]bool
	err    error
	// revs are the plans' newest revisions by task id
	revs map[string]PlanRevision
	// revErr are the ids whose revision read fails
	revErr map[string]error
}

func (f *fakeNameStore) PlanRevision(ctx context.Context, id string, n int) (PlanRevision, bool, error) {
	if err := f.revErr[id]; err != nil {
		return PlanRevision{}, false, err
	}
	rev, ok := f.revs[id]
	return rev, ok, nil
}

func (f *fakeNameStore) UnnamedOpenPlans(ctx context.Context) ([]Task, error) {
	var out []Task
	for _, t := range f.plans {
		if t.PlanName == "" && f.names[t.ID] == "" && !f.closed[t.ID] {
			out = append(out, t)
		}
	}
	return out, f.err
}

func (f *fakeNameStore) OpenPlanNames(ctx context.Context, projectID, excludeID string) ([]string, error) {
	return f.open, nil
}

func (f *fakeNameStore) SetPlanName(ctx context.Context, id, name string) error {
	f.names[id] = name
	return nil
}

// newNamer is a namer on the gateway fake ll, the store's open plans
// holding open.
func newNamer(t *testing.T, ll *fakeLiteLLM, open []string) (*Namer, *fakeNameStore) {
	t.Helper()
	store := &fakeNameStore{open: open, names: map[string]string{}}
	return &Namer{Store: store, Model: testSupervisorModel(ll.srv(t).URL),
		Current: func() policy.Version { return nameVersion() }}, store
}

func nameVersion() policy.Version {
	return policy.Version{Tree: policy.Tree{Document: policy.Document{
		Limits: policy.Limits{SupervisorTimeout: 6 * time.Minute}}}}
}

func nameTask() Task {
	return Task{ID: "p1", Repository: "o/r", RequiredCapabilities: []string{policy.ClassCoder}}
}

// nameAsk is the user message of the naming call i, counted from 1.
func nameAsk(t *testing.T, ll *fakeLiteLLM, i int) string {
	t.Helper()
	if len(ll.chats) < i {
		t.Fatalf("call %d never came; %d did", i, len(ll.chats))
	}
	return userMessage(ll.chats[i-1])
}

func TestNamePlanTakesTheFirstValidAnswer(t *testing.T) {
	ll := &fakeLiteLLM{contents: []string{`{"name":"fix prod latency"}`}}
	n, store := newNamer(t, ll, nil)
	if got := n.Name(context.Background(), nameTask(), "Fix the check!", "the check passes", "it fails on rerun"); got != "fix prod latency" {
		t.Fatalf("name %q, want %q", got, "fix prod latency")
	}
	if store.names["p1"] != "fix prod latency" {
		t.Fatalf("stored %q, want %q", store.names["p1"], "fix prod latency")
	}
	if len(ll.chats) != 1 {
		t.Fatalf("%d calls, want 1", len(ll.chats))
	}
}

// A name of 32 characters, past the cap of 24 the model is told, is
// within the bound of 32 and taken as it is on the first call.
func TestNamePlanTakesANameUpToItsBound(t *testing.T) {
	const name = "cache the gateway's model answer"
	ll := &fakeLiteLLM{contents: []string{`{"name":"` + name + `"}`}}
	n, store := newNamer(t, ll, nil)
	if got := n.Name(context.Background(), nameTask(), "Fix the check!", "the check passes", "it fails on rerun"); got != name || store.names["p1"] != name {
		t.Fatalf("name %q, stored %q; want %q", got, store.names["p1"], name)
	}
	if len(ll.chats) != 1 {
		t.Fatalf("%d calls, want 1", len(ll.chats))
	}
}

// A name of 33 characters, one past its bound, is rung 1 of the answer
// ladder, whose refusal names the length and the cap of 24.
func TestNamePlanShrinksALongAnswer(t *testing.T) {
	ll := &fakeLiteLLM{contents: []string{`{"name":"cache the gateway's model answers"}`, `{"name":"fix prod latency"}`}}
	n, store := newNamer(t, ll, nil)
	if got := n.Name(context.Background(), nameTask(), "Fix the check!", "the check passes", "it fails on rerun"); got != "fix prod latency" {
		t.Fatalf("name %q, want %q", got, "fix prod latency")
	}
	if len(ll.chats) != 2 || !strings.Contains(refusal(ll, 1), "\nname: 33 characters, at most 24") {
		t.Fatalf("rung 1's refusal = %q, want the length named", refusal(ll, 1))
	}
	if store.names["p1"] != "fix prod latency" {
		t.Fatalf("stored %q, want %q", store.names["p1"], "fix prod latency")
	}
}

// A taken name is rung 1 of the answer ladder, whose refusal names it.
func TestNamePlanRetriesATakenName(t *testing.T) {
	ll := &fakeLiteLLM{contents: []string{`{"name":"Quota  Guard"}`, `{"name":"quota lift"}`}}
	n, store := newNamer(t, ll, []string{"quota guard"})
	if got := n.Name(context.Background(), nameTask(), "Quota the pager", "no more pages", "the quota blocks"); got != "quota lift" {
		t.Fatalf("name %q, want %q", got, "quota lift")
	}
	if want := "Already taken by other open plans: quota guard"; !strings.Contains(nameAsk(t, ll, 2), want) {
		t.Fatalf("the retry lists the taken name: %q", nameAsk(t, ll, 2))
	}
	if want := "\nname: Quota Guard is the name of another open plan"; !strings.HasSuffix(refusal(ll, 1), want) {
		t.Fatalf("rung 1's refusal = %q, want it to end in %q", refusal(ll, 1), want)
	}
	if store.names["p1"] != "quota lift" {
		t.Fatalf("stored %q, want %q", store.names["p1"], "quota lift")
	}
}

// A name of a newline or of two letters is refused on the ladder's rungs,
// each with its line, and the third answer names the plan single-spaced.
func TestNamePlanRefusesANameThatDoesNotHold(t *testing.T) {
	ll := &fakeLiteLLM{contents: []string{`{"name":"fix\nprod"}`, `{"name":"ab"}`, `{"name":"  fix   prod latency "}`}}
	n, store := newNamer(t, ll, nil)
	if got := n.Name(context.Background(), nameTask(), "Fix the check!", "the check passes", "it fails on rerun"); got != "fix prod latency" {
		t.Fatalf("name %q, want %q", got, "fix prod latency")
	}
	if !strings.HasSuffix(refusal(ll, 1), "\nname: holds a control or format character") || !strings.HasSuffix(refusal(ll, 2), "\nname: 2 characters, at least 3") {
		t.Fatalf("refusals = %q, %q; want the newline and the length named", refusal(ll, 1), refusal(ll, 2))
	}
	if store.names["p1"] != "fix prod latency" {
		t.Fatalf("stored %q, want %q", store.names["p1"], "fix prod latency")
	}
}

// A name cut at its cap past rung 3 is checked as any answer: "quota
// guard is the plan name forever" cuts to "quota guard is the plan", which
// another open plan holds, so no name stands and a human is asked.
func TestNamePlanCutToATakenNameAsksAHuman(t *testing.T) {
	ll := &fakeLiteLLM{content: `{"name":"quota guard is the plan name forever"}`}
	n, store := newNamer(t, ll, []string{"Quota guard is the plan"})
	if got := n.Name(context.Background(), nameTask(), "Fix the check!", "the check passes", "it fails on rerun"); got != "" {
		t.Fatalf("name %q, want none", got)
	}
	if len(ll.chats) != 4 || len(store.filed) != 1 || !strings.Contains(store.filed[0].Objective, "name: 36 characters, at most 24") {
		t.Fatalf("%d calls and cards %+v, want the ladder's 4 and one repair card", len(ll.chats), store.filed)
	}
}

func TestNamePlanSurvivesABadShape(t *testing.T) {
	ll := &fakeLiteLLM{contents: []string{`"fix prod latency"`, `{"name": "fix prod`, `{"name":"fix prod latency"}`}}
	n, store := newNamer(t, ll, nil)
	if got := n.Name(context.Background(), nameTask(), "Fix the check!", "the check passes", "it fails on rerun"); got != "fix prod latency" {
		t.Fatalf("name %q, want %q", got, "fix prod latency")
	}
	if len(ll.chats) != 3 {
		t.Fatalf("%d calls, want 3: a bare JSON string and a broken object are bad answers", len(ll.chats))
	}
	if store.names["p1"] != "fix prod latency" {
		t.Fatalf("stored %q, want %q", store.names["p1"], "fix prod latency")
	}
}

// A plan always gets a name: past rung 3 a name still over its bound of 32
// is cut at its cap of 24 at a word boundary, "plan" cut off after "a".
func TestNamePlanCutsALongNameAfterRungThree(t *testing.T) {
	ll := &fakeLiteLLM{content: `{"name":"way too long to be a plan name at all"}`}
	n, store := newNamer(t, ll, nil)
	if got := n.Name(context.Background(), nameTask(), "Fix the check!", "the check passes", "it fails on rerun"); got != "way too long to be a" {
		t.Fatalf("name %q, want way too long to be a", got)
	}
	if !slices.Equal(asked(ll), []string{"small", "small", "big", "premium"}) || store.names["p1"] != "way too long to be a" {
		t.Fatalf("calls on %v, stored %q; want small, small, big, premium and the cut name", asked(ll), store.names["p1"])
	}
}

// Past three answers no rung of the ladder makes a name the plan stays
// unnamed, and the next start asks again: no slug stands in for a name.
func TestNamePlanLeavesThePlanUnnamed(t *testing.T) {
	ll := &fakeLiteLLM{content: "fix prod latency"}
	n, store := newNamer(t, ll, nil)
	if got := n.Name(context.Background(), nameTask(), "Fix the check!", "the check passes", "it fails on rerun"); got != "" {
		t.Fatalf("name %q, want none", got)
	}
	if len(ll.chats) != 4 {
		t.Fatalf("%d calls, want the ladder's 4", len(ll.chats))
	}
	if name, ok := store.names["p1"]; ok {
		t.Fatalf("stored %q, want nothing", name)
	}
}

// Three namings whose every rung answers an empty name file one human
// card: its text names the step, the plan and the last refusal, and the
// misses while it waits file none. The plan keeps its title.
func TestNamePlanFilesOneRepairCardForAFaultNoRungFixes(t *testing.T) {
	ll := &fakeLiteLLM{content: `{"name":""}`}
	n, store := newNamer(t, ll, nil)
	for range 3 {
		if got := n.Name(context.Background(), nameTask(), "Fix the check!", "the check passes", "it fails on rerun"); got != "" {
			t.Fatalf("name %q, want none", got)
		}
	}
	if len(ll.chats) != 12 || len(store.filed) != 1 {
		t.Fatalf("%d calls and %d cards, want three ladders of 4 calls and one card", len(ll.chats), len(store.filed))
	}
	card := store.filed[0]
	if card.Source != SourceAnswerRepair || card.Kind != "human" || card.Status != "waiting-agent" || card.Repository != "o/r" ||
		!strings.HasPrefix(card.Objective, "Fix the plan-namer step's answers, then close this card\n\n") ||
		!strings.Contains(card.Objective, "Step plan-namer answered for card p1, and no rung") ||
		!strings.Contains(card.Objective, "The last refusal:\n\n```\nname: empty\n```") ||
		!strings.Contains(card.Objective, "Meanwhile each plan keeps its title as its name.") {
		t.Fatalf("card = %+v, want the plan-namer's repair card naming plan p1 and its last refusal", card)
	}
	if name, ok := store.names["p1"]; ok {
		t.Fatalf("stored %q, want the title to stand", name)
	}
}

// A second plan the step misses while the repair card stands files no
// second card: the standing card's ask names it in the repair card's own
// happened line, once however often it misses.
func TestNamePlanNamesEachMissedPlanOnTheStandingRepairCard(t *testing.T) {
	ll := &fakeLiteLLM{content: `{"name":""}`}
	n, store := newNamer(t, ll, nil)
	second := nameTask()
	second.ID = "p2"
	for _, task := range []Task{nameTask(), second, second} {
		n.Name(context.Background(), task, "Fix the check!", "the check passes", "it fails on rerun")
	}
	if len(store.filed) != 1 || !strings.Contains(store.filed[0].Objective, "answered for card p1") {
		t.Fatalf("cards %+v, want the one repair card of p1", store.filed)
	}
	if want := []string{"Step plan-namer gave no answer of its shape for card p2."}; !reflect.DeepEqual(store.lines, map[string][]string{store.filed[0].ID: want}) {
		t.Fatalf("lines %v, want %q on the standing card", store.lines, want)
	}
}

func TestNamePlanAsksTheSmallModel(t *testing.T) {
	ll := &fakeLiteLLM{contents: []string{`{"name":"fix prod latency"}`, `{"name":"quota lift"}`}}
	n, _ := newNamer(t, ll, nil)
	n.Name(context.Background(), nameTask(), "Fix the check!", "the check passes", "it fails on rerun")
	chat := nameTask()
	chat.RequiredCapabilities = []string{policy.ClassChat}
	n.Name(context.Background(), chat, "Quota the pager", "no more pages", "the quota blocks")
	if len(ll.chats) != 2 {
		t.Fatalf("%d calls, want 2", len(ll.chats))
	}
	// the plan-classed task reaches the tier through the fallback, the
	// chat-classed one through the policy's own title route: small either way
	for i, call := range ll.chats {
		if m, _ := call["model"].(string); m != policy.Small {
			t.Fatalf("call %d asks %q, want the small tier %q", i+1, m, policy.Small)
		}
	}
}

func TestNamePlanSurvivesAGatewayError(t *testing.T) {
	ll := &fakeLiteLLM{status: http.StatusInternalServerError}
	n, store := newNamer(t, ll, nil)
	if got := n.Name(context.Background(), nameTask(), "Fix the check!", "the check passes", "it fails on rerun"); got != "" {
		t.Fatalf("name %q, want none", got)
	}
	if name, ok := store.names["p1"]; ok {
		t.Fatalf("stored %q, want nothing", name)
	}
	if len(ll.chats) != 2 {
		t.Fatalf("%d calls, want 2: a failed ask is asked once more on its rung and no more", len(ll.chats))
	}
	store.plans = []Task{{ID: "p1", Repository: "o/r", Objective: "Fix the check!"}}
	store.revs = map[string]PlanRevision{"p1": {Plan: []byte(`{"summary":"a"}`)}}
	if got := n.NameOpenPlans(context.Background()); got != 0 {
		t.Fatalf("NameOpenPlans named %d, want 0: the plan is still unnamed", got)
	}
}

func TestNameOpenPlansNamesSkipsAndIsIdempotent(t *testing.T) {
	ll := &fakeLiteLLM{contents: []string{`{"name":"fix prod latency"}`}}
	n, store := newNamer(t, ll, nil)
	store.plans = []Task{
		{ID: "open", Repository: "o/r", Objective: "Fix the check!\n\nIt fails.", RequiredCapabilities: []string{policy.ClassCoder}},
		{ID: "drafting", Repository: "o/r", Objective: "Not filed yet"},
		{ID: "named", Repository: "o/r", PlanName: "already here"},
		{ID: "ended", Repository: "o/r", Objective: "Old plan"},
	}
	store.closed = map[string]bool{"ended": true}
	store.revs = map[string]PlanRevision{
		"open":  {Plan: []byte(`{"spec":{"outcome":"the check passes"},"summary":"it fails on rerun"}`)},
		"ended": {Plan: []byte(`{"summary":"old"}`)},
	}
	if got := n.NameOpenPlans(context.Background()); got != 1 {
		t.Fatalf("named %d, want 1: the filed open plan only", got)
	}
	if len(store.names) != 1 || store.names["open"] != "fix prod latency" {
		t.Fatalf("names %v, want only open: %q", store.names, "fix prod latency")
	}
	ask := nameAsk(t, ll, 1)
	for _, want := range []string{"Issue title: Fix the check!", "Spec outcome: the check passes", "Summary: it fails on rerun"} {
		if !strings.Contains(ask, want) {
			t.Fatalf("the ask lacks %q: %q", want, ask)
		}
	}
	if got := n.NameOpenPlans(context.Background()); got != 0 || len(ll.chats) != 1 {
		t.Fatalf("second pass named %d with %d calls in all, want 0 and 1", got, len(ll.chats))
	}
}

func TestNameOpenPlansNamesAPlanWhoseRevisionDoesNotRead(t *testing.T) {
	ll := &fakeLiteLLM{contents: []string{`{"name":"fix prod latency"}`}}
	n, store := newNamer(t, ll, nil)
	store.plans = []Task{{ID: "open", Repository: "o/r", Objective: "Fix the check!"}}
	store.revs = map[string]PlanRevision{"open": {Plan: []byte(`not json`)}}
	if got := n.NameOpenPlans(context.Background()); got != 1 || store.names["open"] != "fix prod latency" {
		t.Fatalf("named %d as %v, want 1 as %q", got, store.names, "fix prod latency")
	}
}

func TestNameOpenPlansStopsOnAStoreError(t *testing.T) {
	ll := &fakeLiteLLM{}
	n, store := newNamer(t, ll, nil)
	store.err = errors.New("db down")
	if got := n.NameOpenPlans(context.Background()); got != 0 || len(ll.chats) != 0 {
		t.Fatalf("named %d with %d calls, want none", got, len(ll.chats))
	}
}

func TestNameOpenPlansStopsOnARevisionReadError(t *testing.T) {
	ll := &fakeLiteLLM{contents: []string{`{"name":"fix prod latency"}`}}
	n, store := newNamer(t, ll, nil)
	store.plans = []Task{{ID: "first", Repository: "o/r", Objective: "Fix the check!"}, {ID: "second", Repository: "o/r", Objective: "Quota the pager"}}
	store.revs = map[string]PlanRevision{"first": {Plan: []byte(`{"summary":"a"}`)}, "second": {Plan: []byte(`{"summary":"b"}`)}}
	store.revErr = map[string]error{"second": errors.New("db down")}
	if got := n.NameOpenPlans(context.Background()); got != 1 {
		t.Fatalf("named %d, want 1: the first plan, then the read of the second fails", got)
	}
	if len(store.names) != 1 || store.names["first"] != "fix prod latency" || len(ll.chats) != 1 {
		t.Fatalf("names %v with %d calls, want only first named with 1 call", store.names, len(ll.chats))
	}
}

// signalNameStore tells when a plan's name is stored, so a test waits for
// naming that runs off the filing's path. Its first OpenPlanNames waits
// for hold, which the test closes once the filing has returned: naming on
// the filing's path never reaches that, waits out holdWait and sets
// heldTooLong.
type signalNameStore struct {
	NameStore
	named       chan struct{}
	hold        chan struct{}
	once        sync.Once
	heldTooLong atomic.Bool
}

const holdWait = 3 * time.Second

func newSignalNameStore(s NameStore) *signalNameStore {
	return &signalNameStore{NameStore: s, named: make(chan struct{}, 4), hold: make(chan struct{})}
}

func (s *signalNameStore) OpenPlanNames(ctx context.Context, projectID, excludeID string) ([]string, error) {
	s.once.Do(func() {
		select {
		case <-s.hold:
		case <-time.After(holdWait):
			s.heldTooLong.Store(true)
		}
	})
	return s.NameStore.OpenPlanNames(ctx, projectID, excludeID)
}

func (s *signalNameStore) SetPlanName(ctx context.Context, id, name string) error {
	// a database write fails on a dead context, as ExecContext does
	err := ctx.Err()
	if err == nil {
		err = s.NameStore.SetPlanName(ctx, id, name)
	}
	s.named <- struct{}{}
	return err
}

// released lets the held naming go and waits for the name; it fails when
// the naming had to wait out the hold, as naming on the filing's path
// does.
func (s *signalNameStore) released(t *testing.T) {
	t.Helper()
	close(s.hold)
	select {
	case <-s.named:
	case <-time.After(10 * time.Second):
		t.Fatal("the plan was not named in 10s")
	}
	if s.heldTooLong.Load() {
		t.Fatal("naming ran before the filing returned")
	}
}

func TestNameOpenPlansStopsOnACancelledContext(t *testing.T) {
	ll := &fakeLiteLLM{contents: []string{`{"name":"fix prod latency"}`}}
	n, store := newNamer(t, ll, nil)
	store.plans = []Task{{ID: "open", Repository: "o/r", Objective: "Fix the check!"}}
	store.revs = map[string]PlanRevision{"open": {Plan: []byte(`{"summary":"a"}`)}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := n.NameOpenPlans(ctx); got != 0 || len(ll.chats) != 0 || len(store.names) != 0 {
		t.Fatalf("named %d with %d calls and names %v, want none", got, len(ll.chats), store.names)
	}
}
