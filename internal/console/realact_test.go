package console

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/cloudres"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/messenger"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/roll"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// The real factoryd Act on Postgres behind the console rig: a human card's case
// in a Runner whose policy names the project at a level, and the console's case
// reads on the same store, so a test sees what Act accepts, refuses or proposes.

type raLeases struct{}

func (raLeases) LiveAddresses(context.Context) (map[string][]string, error) { return nil, nil }
func (raLeases) ClaimCommissioned(context.Context) ([]cloudres.Commissioned, error) {
	return nil, nil
}

type raWorkflows struct{}

func (raWorkflows) Start(context.Context, string) error                                 { return nil }
func (raWorkflows) StartRoutineRun(context.Context, activityio.RoutineRunInput) error   { return nil }
func (raWorkflows) Signal(context.Context, string, string, activityio.TaskSignal) error { return nil }
func (raWorkflows) Reopen(context.Context, string, string, activityio.TaskSignal) error { return nil }

type raObjects struct {
	mu sync.Mutex
	m  map[string][]byte
}

func (o *raObjects) Put(_ context.Context, k string, b []byte) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.m == nil {
		o.m = map[string][]byte{}
	}
	o.m[k] = b
	return nil
}
func (o *raObjects) Get(_ context.Context, k string) ([]byte, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.m[k], nil
}
func (o *raObjects) Delete(_ context.Context, k string) error { return nil }

type realAct struct {
	runner   *factoryd.Runner
	pg       *messenger.Store
	level    string
	mu       sync.Mutex
	comments []string // the runner's own Forgejo calls
	caseID   int64
	// endsAtFacts, when set, runs before each write of a case's facts
	endsAtFacts func(ctx context.Context, id int64)
}

const raRepo = "linkshort/linkshort"

func raVersion(t *testing.T, level string) policy.Version {
	files, err := policy.ReadDir("../policy/testdata/tree")
	if err != nil {
		t.Fatal(err)
	}
	tree, err := policy.ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	v := policy.Version{ID: 7, Commit: "c7", Tree: tree}
	name, p, ok := v.ProjectOf(raRepo)
	if !ok {
		t.Fatal("no linkshort project")
	}
	p.Autonomy, p.MergeRule = level, policy.MergeHuman
	if level == policy.AutonomyFullAuto {
		p.Autonomy, p.MergeRule = policy.AutonomyAutonomous, policy.MergeAuto
	}
	projects := map[string]policy.ProjectConfig{}
	for k, pc := range v.Projects {
		projects[k] = pc
	}
	projects[name] = p
	v.Projects = projects
	return v
}

// newRealAct holds, on the test's store, human card id (#issue, source)
// asking q, and its case at the human, and a Runner on it at level.
func newRealAct(t *testing.T, id string, issue int64, source string, q cases.HumanQuestion, level string) *realAct {
	t.Helper()
	ra := newRealRunner(t, level)
	ctx := context.Background()
	if err := ra.pg.CreateTask(ctx, kernel.Task{ID: id, Kind: "human", Status: "waiting-human", Source: source, Repository: raRepo,
		IssueNumber: issue, Objective: "needs you", SHA: "abc1234"}); err != nil {
		t.Fatal(err)
	}
	// the card's case stands at the human with the face its ask row names
	ask := map[string]any{"source": source, "ask": q.Ask, "comment": 1, "offers": q.Choices}
	card, _, err := ra.pg.Task(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	k, err := factoryd.CaseFromAsk(card, kernel.Event{Kind: kernel.EventQuestionAsked, Detail: ask}, "")
	if err != nil {
		t.Fatal(err)
	}
	if k, _, err = ra.pg.OpenCase(ctx, k); err != nil {
		t.Fatal(err)
	}
	if _, err := ra.pg.DB().ExecContext(ctx, `UPDATE cases SET status = 'at_human', owner_rung = 3, next_wake_at = NULL WHERE id = $1`, k.ID); err != nil {
		t.Fatal(err)
	}
	ask["case_id"] = k.ID
	if _, err := ra.pg.Record(ctx, kernel.Event{Repository: raRepo, TaskID: id, IssueNumber: issue, Kind: kernel.EventQuestionAsked,
		Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd, Detail: ask}); err != nil {
		t.Fatal(err)
	}
	if k, err = ra.pg.NewestAskCase(ctx, id); err != nil || k.ID == 0 || k.Status != cases.CaseAtHuman || k.CommentID != 1 {
		t.Fatalf("no case at the human on comment 1: %+v %v", k, err)
	}
	ra.caseID = k.ID
	return ra
}

// newRealRunner is a Runner at level on the test's store, with no card.
func newRealRunner(t *testing.T, level string) *realAct {
	t.Helper()
	pg := rigStore(t)
	ra := &realAct{pg: pg, level: level}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		ra.mu.Lock()
		ra.comments = append(ra.comments, req.Method+" "+req.URL.Path)
		ra.mu.Unlock()
		if req.Method == http.MethodGet && (strings.HasSuffix(req.URL.Path, "/dependencies") || strings.HasSuffix(req.URL.Path, "/comments")) {
			fmt.Fprint(w, `[]`)
			return
		}
		w.WriteHeader(http.StatusCreated)
		fmt.Fprint(w, `{"id": 9001}`)
	}))
	t.Cleanup(srv.Close)
	versions := map[string]policy.Version{}
	for _, l := range []string{policy.AutonomyManual, policy.AutonomyAssisted, policy.AutonomyAutonomous, policy.AutonomyFullAuto} {
		versions[l] = raVersion(t, l)
	}
	cfg := factoryd.RunnerConfig{
		AgentNamespacePrefix: "factory-agents-",
		WorkerImage:          "reg/worker@sha256:abc",
		RegistryHost:         "store.test",
		GatewayURL:           "http://factory-gateway.factory.svc.cluster.local:8081",
		GitBaseURL:           "http://forgejo-http.forgejo.svc.cluster.local:3000",
		WorkerPort:           harness.MessagePort,
		Models:               activityio.ModelLadder{Start: "factory/small", Stronger: "factory/big"},
		AnswerTokens:         8192,
		HeadroomTokens:       16384,
		EgressCanary:         "example.com:443",
		EgressDirectIP:       "192.0.2.7:443",
		Supervisor:           factoryd.SupervisorConfig{RepetitionEvents: 24},
		Policy: func() policy.Version {
			ra.mu.Lock()
			defer ra.mu.Unlock()
			return versions[ra.level]
		},
		PolicyVersion: func(context.Context, int64) (policy.Version, bool, error) { return versions[level], true, nil },
		Leases:        raLeases{},
		Gates:         &factoryd.GateWatch{},
		LastFailure:   func(context.Context, string, string) (string, error) { return "", nil },
		Workflows:     raWorkflows{},
	}
	fj := &forge.Forgejo{BaseURL: srv.URL, BotUser: "factory-agent", BotPassword: "bot-pw"}
	var err error
	ra.runner, err = factoryd.NewRunner(cfg, raStore{pg, ra}, nil, fj, nil, &raObjects{}, &factoryd.SupervisorModel{})
	if err != nil {
		t.Fatal(err)
	}
	// the next test empties the database and restarts its ids: work left
	// running here would write into that test's cases
	t.Cleanup(ra.runner.WaitRungs)
	return ra
}

// wire puts the real Act behind the console; stale makes the console read
// the case the store ended as live.
func (ra *realAct) wire(r *rig, id string, stale bool) {
	if !slices.ContainsFunc(r.projects.rows, func(p kernel.Project) bool { return p.Repository == raRepo }) {
		withLinkshort(r)
	}
	if _, ok, _ := r.pg.Task(context.Background(), "t-pl"); ok {
		r.patch(r.t, "t-pl", `repository = $2`, raRepo)
	}
	r.c.cfg.Act, r.c.cfg.RungTwoChoices = ra.runner.Act, ra.runner.RungTwoChoices
	ra.runner.DeployNow = r.c.cfg.DeployNow
	if stale {
		r.c.cfg.OpenCasesOf = func(context.Context, string) ([]cases.Case, error) {
			return []cases.Case{{ID: ra.caseID, TaskID: id, Kind: casekinds.CaseHumanCard, Status: cases.CaseAtHuman}}, nil
		}
	}
}

func (ra *realAct) caseNow(t *testing.T) cases.Case {
	k, err := ra.pg.CaseByID(context.Background(), ra.caseID)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func (ra *realAct) face(t *testing.T, id string) map[string]any {
	evs, err := ra.pg.TaskEventsOfKind(context.Background(), id, kernel.EventQuestionAsked, 10)
	if err != nil || len(evs) == 0 {
		t.Fatalf("faces %v %v", evs, err)
	}
	return evs[0].Detail
}

func raHeldQuestion() cases.HumanQuestion {
	return cases.HumanQuestion{Ask: "Production has waited 7 hours. Wait, deploy anyway, or replan?", Choices: []cases.QuestionChoice{
		{Value: factoryd.AnswerClose, Label: "Done"},
		{Value: cases.ActDeployNow, Label: "Deploy anyway"},
		{Value: factoryd.AnswerReplanOnTop + ":t-pl", Label: "Replan plan #12 on top"},
		{Value: factoryd.AnswerTakeOffMain + ":t-pl", Label: "Take plan #12 off main and replan"}}}
}

// raHeldRig is holdAskRig, its replans and deploys in the order its tests read them.
func raHeldRig(t *testing.T, q cases.HumanQuestion) (*rig, *[]replanCall, *[]deployCall) {
	r, _, deploys, replans := holdAskRig(t)
	return r, replans, deploys
}

// Every choice of a human card meets the real Act: a human's pick runs its work. Rung 2's
// pick below full auto is a proposal, and at full auto the held production's picks run,
// except the take-off of a plan's merged work, which stays the human's. Whether a level
// lets rung 2 act is the ladder's; here each value meets the console's wiring once.
func TestEveryHumanCardChoiceMeetsTheRealAct(t *testing.T) {
	type setup struct {
		task, source string
		issue        int64
		q            cases.HumanQuestion
	}
	held := setup{"t-hq", kernel.SourceProductionHeld, 51, raHeldQuestion()}
	stall := setup{"t-st", kernel.SourceChainStall, 61, cases.HumanQuestion{Ask: "Main's run is stuck.", Choices: []cases.QuestionChoice{
		{Value: cases.AnswerCheckAgain, Label: "Check again"}, {Value: cases.AnswerDismiss, Label: "Dismiss"}}}}
	plain := setup{"t-hq", "", 51, cases.HumanQuestion{Ask: "Wait?", Choices: []cases.QuestionChoice{
		{Value: cases.AnswerPark, Label: "Park"}, {Value: factoryd.AnswerKeepWaiting, Label: "Keep waiting"}, {Value: factoryd.AnswerClose, Label: "Done"}}}}
	offMain := factoryd.AnswerTakeOffMain + ":t-pl"
	type press struct {
		su            setup
		value, caller string
		level         string
	}
	var presses []press
	for _, su := range []setup{held, stall, plain} {
		for _, c := range su.q.Choices {
			presses = append(presses, press{su, c.Value, "member", policy.AutonomyManual})
		}
	}
	presses = append(presses, press{held, factoryd.AnswerClose, "agent", policy.AutonomyAssisted})
	for _, c := range held.q.Choices {
		presses = append(presses, press{held, c.Value, "agent", policy.AutonomyFullAuto})
	}
	for _, p := range presses {
		su, value, caller, level := p.su, p.value, p.caller, p.level
		t.Run(su.task+"/"+value+"/"+caller+"/"+level, func(t *testing.T) {
			var r *rig
			var replans *[]replanCall
			var deploys *[]deployCall
			switch su.source {
			case kernel.SourceProductionHeld:
				r, replans, deploys = raHeldRig(t, su.q)
			default:
				r = newRig(t)
				replans, deploys = &[]replanCall{}, &[]deployCall{}
			}
			ra := newRealAct(t, su.task, su.issue, su.source, su.q, level)
			ra.wire(r, su.task, false)
			_, s := r.loggedIn(t)
			a := actor{s: s, repository: raRepo, via: kernel.ViaButton, decider: "member", level: level}
			if caller == "agent" {
				a = actor{s: s, repository: raRepo, via: kernel.ViaChat, decider: "agent", level: level, wake: true, birth: kernel.EventCaseClimbed}
			}
			said, err := r.c.doAnswerCase(t.Context(), a, su.task, ra.caseID, "", value, nil)
			work := len(r.fg.patched) + len(*replans) + len(*deploys) + len(r.dismissed)
			k := ra.caseNow(t)
			pre, _ := ra.face(t, su.task)["preselected"].(map[string]any)
			keeps := value == cases.AnswerPark || value == factoryd.AnswerKeepWaiting
			switch {
			case caller == "agent" && level == policy.AutonomyFullAuto && value == offMain:
				if err == nil || !strings.HasSuffix(err.Error(), fmt.Sprintf("takes merged work off main. Only a human can take it. Call `hand_up` with `case_id` %d and `%s` as the recommended answer.", ra.caseID, offMain)) || work != 0 || k.Status != cases.CaseAtHuman {
					t.Fatalf("err %v, work %d, case %s; want the agent's take-off refused at full auto and no work", err, work, k.Status)
				}
			case caller == "agent" && level != policy.AutonomyFullAuto:
				if err != nil || work != 0 || k.Status != cases.CaseAtHuman || pre["action"] != value || !strings.HasPrefix(said, "Proposed "+value) {
					t.Fatalf("err %v, work %d, case %s, preselected %v, said %q; want a proposal and no work", err, work, k.Status, pre, said)
				}
			default:
				if err != nil || (k.Status == cases.CaseResolved) == keeps || pre != nil {
					t.Fatalf("err %v, case %s, preselected %v; want the answer accepted, the case ended unless the card keeps waiting", err, k.Status, pre)
				}
				if value != cases.AnswerPark && value != factoryd.AnswerKeepWaiting && work == 0 {
					t.Fatalf("no work ran for %s", value)
				}
			}
		})
	}
}

// The factory agent's answer on a human card's case that names a choice in its text, by the
// choice's label or its value, with the answer tool's continue for no action, takes that
// choice: Done closes the card and ends the case.
func TestAnAgentsAnswerThatNamesAChoiceInItsTextTakesIt(t *testing.T) {
	for _, text := range []string{"Done", factoryd.AnswerClose} {
		t.Run(text, func(t *testing.T) {
			r, _, _ := raHeldRig(t, raHeldQuestion())
			ra := newRealAct(t, "t-hq", 51, kernel.SourceProductionHeld, raHeldQuestion(), policy.AutonomyFullAuto)
			ra.wire(r, "t-hq", false)
			_, s := r.loggedIn(t)
			a := actor{s: s, repository: raRepo, via: kernel.ViaChat, decider: "agent", level: policy.AutonomyFullAuto, wake: true, birth: kernel.EventCaseClimbed}
			if _, err := r.c.doAnswerCase(t.Context(), a, "t-hq", ra.caseID, text, cases.ActContinue, nil); err != nil {
				t.Fatal(err)
			}
			if k := ra.caseNow(t); k.Status != cases.CaseResolved || len(r.fg.patched) == 0 {
				t.Fatalf("case %s, patches %v; want the case resolved and the card closed", k.Status, r.fg.patched)
			}
		})
	}
}

// The red main card's new repair card is Act's own work: a human's press and the factory
// agent's at full auto each file it once with their words as its note, the case ends, and
// the console runs no work of its own.
func TestTheRedMainCardsNewRepairCardMeetsTheRealAct(t *testing.T) {
	q := cases.HumanQuestion{Ask: "Main stays red after its repair card. How should it go on?", Choices: roll.RedMainChoices}
	for _, caller := range []string{"member", "agent"} {
		t.Run(caller, func(t *testing.T) {
			r := newRig(t)
			ra := newRealAct(t, "t-rm", 52, kernel.SourceStillRed, q, policy.AutonomyFullAuto)
			ra.wire(r, "t-rm", false)
			type call struct{ card, note string }
			var calls []call
			ra.runner.RepairMain = func(_ context.Context, card kernel.Task, note string) (kernel.Task, error) {
				calls = append(calls, call{card.ID, note})
				return kernel.Task{ID: "t-new", IssueNumber: 90}, nil
			}
			_, s := r.loggedIn(t)
			a := actor{s: s, repository: raRepo, via: kernel.ViaButton, decider: "member", level: policy.AutonomyFullAuto}
			if caller == "agent" {
				a = actor{s: s, repository: raRepo, via: kernel.ViaChat, decider: "agent", level: policy.AutonomyFullAuto, wake: true, birth: kernel.EventCaseClimbed}
			}
			said, err := r.c.doAnswerCase(t.Context(), a, "t-rm", ra.caseID, "Revert commit 1a2b3c4.", cases.ActSuccessor, nil)
			if err != nil || !strings.Contains(said, "Filed the repair card #90. The merge queue stays paused until main is green.") {
				t.Fatalf("said %q, err %v", said, err)
			}
			if want := []call{{"t-rm", "Revert commit 1a2b3c4."}}; !slices.Equal(calls, want) || ra.caseNow(t).Status != cases.CaseResolved || len(r.fg.patched) != 0 {
				t.Fatalf("calls %+v, case %s, patched %v; want one filing with the note, the case ended and no console work", calls, ra.caseNow(t).Status, r.fg.patched)
			}
		})
	}
}

// A press whose own work ends its ask did what it asked: the replan of card #60 on
// 2026-12-24 stopped the card, whose run's end withdrew the ask the press answered. The
// answer is a success that says what ran and that the ask ended, not a 409.
func TestAPressWhoseWorkEndsItsAskIsASuccess(t *testing.T) {
	q := cases.HumanQuestion{Ask: "Main stays red after its repair card. How should it go on?", Choices: roll.RedMainChoices}
	for _, caller := range []string{"member", "agent"} {
		t.Run(caller, func(t *testing.T) {
			r := newRig(t)
			ra := newRealAct(t, "t-rm", 52, kernel.SourceStillRed, q, policy.AutonomyFullAuto)
			ra.wire(r, "t-rm", false)
			ra.runner.RepairMain = func(ctx context.Context, _ kernel.Task, _ string) (kernel.Task, error) {
				return kernel.Task{ID: "t-new", IssueNumber: 90}, ra.pg.WithdrawCase(ctx, ra.caseID, "the run ended: issue closed without merge")
			}
			_, s := r.loggedIn(t)
			a := actor{s: s, repository: raRepo, via: kernel.ViaButton, decider: "member", level: policy.AutonomyFullAuto}
			if caller == "agent" {
				a = actor{s: s, repository: raRepo, via: kernel.ViaChat, decider: "agent", level: policy.AutonomyFullAuto, wake: true, birth: kernel.EventCaseClimbed}
			}
			said, err := r.c.doAnswerCase(t.Context(), a, "t-rm", ra.caseID, "Revert commit 1a2b3c4.", cases.ActSuccessor, nil)
			k := ra.caseNow(t)
			if k.Status != cases.CaseWithdrawn || k.ResolvedAt == nil {
				t.Fatalf("case %+v; want it withdrawn by the work", k)
			}
			want := "Filed the repair card #90. The merge queue stays paused until main is green. The red main on #52 was withdrawn at " +
				k.ResolvedAt.UTC().Format("15:04") + " UTC: the run ended: issue closed without merge."
			if err != nil || said != want {
				t.Fatalf("said %q, err %v; want %q", said, err, want)
			}
			who := map[string]string{"member": "sebastian", "agent": kernel.ChatUser}[caller]
			steps, err := ra.pg.CaseSteps(t.Context(), ra.caseID)
			if err != nil || !slices.ContainsFunc(steps, func(st cases.CaseStep) bool {
				return st.Actor == who && st.Decision == cases.ActSuccessor && st.Outcome == cases.StepResolved
			}) {
				t.Fatalf("steps %+v, %v; want %s's successor among them", steps, err, who)
			}
			rows, err := ra.pg.TaskEventsOfKind(t.Context(), "t-rm", kernel.EventQuestionAnswered, 10)
			if err != nil || len(rows) != 1 || rows[0].Actor != who || rows[0].Detail["action"] != cases.ActSuccessor {
				t.Fatalf("question_answered rows %+v, %v; want %s's successor", rows, err, who)
			}
		})
	}
}

// raStore is the runner's store: a write of a case's facts first ends the
// case by the realAct's endsAtFacts, when it has one, as the run withdraws
// an ask between Act's read and that write.
type raStore struct {
	*messenger.Store
	ra *realAct
}

func (s raStore) SetCaseFacts(ctx context.Context, id int64, facts map[string]any) error {
	if s.ra.endsAtFacts != nil {
		s.ra.endsAtFacts(ctx, id)
	}
	return s.Store.SetCaseFacts(ctx, id, facts)
}

// An ask that ends after Act read it but before any of the answer's own work ran
// is no answer done: the replan the choice names never runs, and the human reads
// the 409 of an ended ask.
func TestAPressOnAnAskThatEndsBeforeItsWorkRunsNoWork(t *testing.T) {
	q := raHeldQuestion()
	r, replans, _ := raHeldRig(t, q)
	ra := newRealAct(t, "t-hq", 51, kernel.SourceProductionHeld, q, policy.AutonomyManual)
	ra.endsAtFacts = func(ctx context.Context, id int64) {
		if err := ra.pg.WithdrawCase(ctx, id, "the run ended: issue closed without merge"); err != nil {
			t.Error(err)
		}
	}
	ra.wire(r, "t-hq", false)
	_, s := r.loggedIn(t)
	_, err := r.c.doAnswerCase(t.Context(), actor{s: s, repository: raRepo, via: kernel.ViaButton, decider: "member", level: policy.AutonomyManual},
		"t-hq", ra.caseID, "", factoryd.AnswerReplanOnTop+":t-pl", nil)
	if no := refusedWith(err); no == nil || no.status != http.StatusConflict || len(*replans) != 0 || ra.caseNow(t).Status != cases.CaseWithdrawn {
		t.Fatalf("err %v, replans %v, case %s; want the 409, no replan and the ask withdrawn", err, *replans, ra.caseNow(t).Status)
	}
}

// A press on a case that ended before Act read it runs none of the work, for a human and
// for rung 2 at full auto. Act refuses, the issue stays open and no replan runs.
func TestAPressOnAnEndedCaseRunsNoWork(t *testing.T) {
	for _, tc := range []struct{ end, value, caller, level string }{
		{"resolved", factoryd.AnswerClose, "member", policy.AutonomyManual},
		{"resolved", factoryd.AnswerReplanOnTop + ":t-pl", "agent", policy.AutonomyFullAuto},
		{"withdrawn", factoryd.AnswerReplanOnTop + ":t-pl", "member", policy.AutonomyManual},
		{"withdrawn", factoryd.AnswerClose, "agent", policy.AutonomyFullAuto},
	} {
		t.Run(tc.end+"/"+tc.value+"/"+tc.caller, func(t *testing.T) {
			q := raHeldQuestion()
			r, replans, _ := raHeldRig(t, q)
			ra := newRealAct(t, "t-hq", 51, kernel.SourceProductionHeld, q, tc.level)
			ctx := context.Background()
			if tc.end == "resolved" {
				if _, err := ra.pg.Record(ctx, kernel.Event{Repository: raRepo, TaskID: "t-hq", IssueNumber: 51, Kind: kernel.EventQuestionAnswered,
					Actor: "sebastian", Via: "webhook", Detail: map[string]any{"answer": "done by hand", "comment": 77}}); err != nil {
					t.Fatal(err)
				}
			} else if err := ra.pg.WithdrawCase(ctx, ra.caseID, "card ended closed"); err != nil {
				t.Fatal(err)
			}
			ra.wire(r, "t-hq", true)
			_, s := r.loggedIn(t)
			a := actor{s: s, repository: raRepo, via: kernel.ViaButton, decider: "member", level: tc.level}
			if tc.caller == "agent" {
				a = actor{s: s, repository: raRepo, via: kernel.ViaChat, decider: "agent", level: tc.level, wake: true, birth: kernel.EventCaseClimbed}
			}
			_, err := r.c.doAnswerCase(t.Context(), a, "t-hq", ra.caseID, "", tc.value, nil)
			no := refusedWith(err)
			if no == nil || no.status != http.StatusConflict || len(r.fg.patched) != 0 || len(*replans) != 0 {
				t.Fatalf("err %v, patched %v, replans %v; want the 409 and no work", err, r.fg.patched, *replans)
			}
		})
	}
}

func (raWorkflows) Terminate(context.Context, string, string, string) error { return nil }

func (raWorkflows) Alive(context.Context, string) (bool, error)                  { return true, nil }
func (raWorkflows) RunningRuns(context.Context) ([]activityio.RunningRun, error) { return nil, nil }

// The factory agent's wake on an alert's card with the choices Noted and Not
// now: the answer tool takes a choice of the card and a note, and no action.
// An action beside a text that starts with a choice's label takes no choice:
// its refusal names the call that answers the case, with the choice rung 2
// may take, and leaves Not now to a human, as it would keep the card out of
// sight. That call ends the case with the choice and the note.
func TestAHumanCardsQuestionTakesAChoiceAndANote(t *testing.T) {
	r := newRig(t)
	ra := newRealAct(t, "t-alert", 51, kernel.SourceAlert, cases.HumanQuestion{Ask: "SigNoz fires the alert “Chain poller stopped” on platform",
		Choices: []cases.QuestionChoice{{Value: "noted", Label: "Noted"}, {Value: cases.AnswerPark, Label: "Not now"}}}, policy.AutonomyFullAuto)
	ra.wire(r, "t-alert", false)
	r.patch(t, "t-alert", `status = $2`, "waiting-agent")
	_, s := r.loggedIn(t)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, s))
	wake := &turn{c: r.c, r: req, p: kernel.Project{Name: "linkshort", Repository: raRepo}, wakeCases: []int64{ra.caseID},
		a: actor{s: s, repository: raRepo, via: kernel.ViaChat, decider: "agent", level: policy.AutonomyFullAuto, wake: true, birth: kernel.EventCaseClimbed}}
	tool, _ := r.c.chatTool("answer")

	params := wake.def(tool).Parameters.(map[string]any)
	props := params["properties"].(map[string]any)
	var names []string
	for name := range props {
		names = append(names, name)
	}
	slices.Sort(names)
	if want := []string{"case_id", "choice", "task_id", "text"}; !slices.Equal(names, want) || !reflect.DeepEqual(props["choice"].(map[string]any)["enum"], []string{"noted"}) {
		t.Fatalf("the tool takes %q, choice %v; want %q with noted, the one choice rung 2 may take", names, props["choice"], want)
	}

	const note = "The Forgejo pod restarted, and the poller's gap counts it."
	_, _, err := runWriteOn(tool, wake, toolInput{TaskID: "t-alert", CaseID: ra.caseID, Action: cases.ActNote, Text: "Noted. " + note})
	want := fmt.Sprintf("the question of card #51 takes one of its choices, and no action. Call `answer` with `task_id` t-alert and `case_id` %d. Set `choice` to one of these values: `noted` (Noted). Put your note in `text`. "+
		"Only a human takes these: `park` (Not now). To recommend one, call `hand_up` with `case_id` %d and its value as the recommended `answer`.", ra.caseID, ra.caseID)
	if err == nil || err.Error() != want {
		t.Fatalf("the note: %v\nwant %s", err, want)
	}
	if k := ra.caseNow(t); k.Resolution != nil || len(r.fg.patched) != 0 {
		t.Fatalf("after the refusal the case is %+v, patches %v; want nothing done", k, r.fg.patched)
	}

	if _, _, err := runWriteOn(tool, wake, toolInput{TaskID: "t-alert", CaseID: ra.caseID, Choice: "noted", Text: note}); err != nil {
		t.Fatal(err)
	}
	k := ra.caseNow(t)
	if k.Status != cases.CaseResolved || k.Resolution == nil || k.Resolution.Action != "noted" || k.Resolution.Reason != "Noted. "+note || len(r.fg.patched) == 0 {
		t.Fatalf("case %s, resolution %+v, patches %v; want it ended with noted and the note, and the issue closed", k.Status, k.Resolution, r.fg.patched)
	}
}

// An alert returned after a note closed an earlier case of it on 29 December
// at 03:12 UTC. The agent's statement holds that note. The tool offers no
// Noted, and a call that takes it is refused with the hand-up, which passes
// at full auto. A human may still take Noted.
func TestANoteDoesNotEndAnAlertThatReturnedAfterOne(t *testing.T) {
	r := newRig(t)
	ra := newRealAct(t, "t-alert", 51, kernel.SourceAlert, cases.HumanQuestion{Ask: "SigNoz fires the alert “Job failed” on platform",
		Choices: []cases.QuestionChoice{{Value: cases.AnswerNoted, Label: "Noted"}, {Value: cases.AnswerPark, Label: "Not now"}}}, policy.AutonomyFullAuto)
	const earlier = "Noted. The dump outgrew its bound of 5 GB."
	if err := ra.pg.SetCaseFacts(t.Context(), ra.caseID, map[string]any{factoryd.EarlierNoteFact: map[string]any{"at": "2026-12-29T03:12:00Z", "reason": earlier}}); err != nil {
		t.Fatal(err)
	}
	ra.wire(r, "t-alert", false)
	r.patch(t, "t-alert", `status = $2`, "waiting-agent")
	_, s := r.loggedIn(t)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, s))
	wake := &turn{c: r.c, r: req, p: kernel.Project{Name: "linkshort", Repository: raRepo}, wakeCases: []int64{ra.caseID},
		a: actor{s: s, repository: raRepo, via: kernel.ViaChat, decider: "agent", level: policy.AutonomyFullAuto, wake: true, birth: kernel.EventCaseClimbed}}
	tool, _ := r.c.chatTool("answer")

	statement, err := ra.runner.RungTwoStatement(t.Context(), ra.caseID, ra.pg)
	if want := "The alert of this card returned. A note closed an earlier case of it on 29 December at 03:12 UTC: " + earlier + "\n"; err != nil || !strings.Contains(statement, want) {
		t.Fatalf("the statement %q, %v; want it to hold %q", statement, err, want)
	}
	props := wake.def(tool).Parameters.(map[string]any)["properties"].(map[string]any)
	if enum := props["choice"].(map[string]any)["enum"]; enum != nil {
		t.Fatalf("the tool offers %v, want no choice", enum)
	}

	const state = "The alert of card #51 returned after a note closed an earlier case of it on 29 December at 03:12 UTC. A change that removes the cause ends the alert, and another note does not."
	want := state + fmt.Sprintf(" Call `hand_up` with `case_id` %d. Put the cause and that change in `found`, and recommend no choice.", ra.caseID)
	if _, _, err := runWriteOn(tool, wake, toolInput{TaskID: "t-alert", CaseID: ra.caseID, Choice: cases.AnswerNoted, Text: "Same fault."}); err == nil || err.Error() != want {
		t.Fatalf("the second note: %v\nwant %s", err, want)
	}
	if k := ra.caseNow(t); k.Resolution != nil || len(r.fg.patched) != 0 {
		t.Fatalf("after the refusal the case is %+v, patches %v; want nothing done", k, r.fg.patched)
	}

	if _, err := ra.pg.AppendCaseStep(t.Context(), cases.CaseStep{CaseID: ra.caseID, Rung: 2, Actor: kernel.ChatUser, Outcome: cases.StepInProgress}); err != nil {
		t.Fatal(err)
	}
	if got, err := ra.runner.HandUpRung2(t.Context(), "t-alert", ra.caseID, "The dump holds 6 GB. Raise its bound to 10 GB.", factoryd.RungTwoRecommendation{}, nil); err != nil || got != ra.caseID {
		t.Fatalf("the hand-up = %d, %v; want case %d handed up", got, err, ra.caseID)
	}
	r.patch(t, "t-alert", `status = $2`, "waiting-human")
	// a turn that holds no case has no hand_up: the refusal names ask
	chat := wake.a
	chat.wake, chat.birth = false, ""
	const ask = state + " Call `ask` and put the cause and that change to the human."
	if _, err := r.c.doAnswerCase(t.Context(), chat, "t-alert", ra.caseID, "Same fault.", cases.AnswerNoted, nil); err == nil || err.Error() != ask {
		t.Fatalf("in a chat turn: %v\nwant %s", err, ask)
	}
	human := actor{s: s, repository: raRepo, via: kernel.ViaButton, decider: "member", level: policy.AutonomyFullAuto}
	if _, err := r.c.doAnswerCase(t.Context(), human, "t-alert", ra.caseID, "", cases.AnswerNoted, nil); err != nil {
		t.Fatal(err)
	}
	if k := ra.caseNow(t); k.Status != cases.CaseResolved || k.Resolution == nil || k.Resolution.Action != cases.AnswerNoted {
		t.Fatalf("case %s, resolution %+v; want the human's Noted to end it", k.Status, k.Resolution)
	}
}

// A plan's work card for a human offers "I did it" and "I cannot do this":
// the factory checks neither, so both stay with a human, and so does the
// card's end. The tool offers
// the agent the third choice alone, the refusal of each names hand_up, and
// at full auto the hand-up that recommends it passes.
func TestOnlyAHumanSaysThatAHumansWorkIsDone(t *testing.T) {
	for choice, why := range map[string]string{
		cases.AnswerDone:  "Card #52 is work for a human, and the factory does not check it. Only a human can say that it is done.",
		cases.ActHandBack: "Card #52 is work for a human. Only a human can return it to its planner.",
		cases.ActClose:    "Card #52 is a plan's work for a human. Only a human can end it.",
	} {
		t.Run(choice, func(t *testing.T) {
			r := newRig(t)
			ra := newRealAct(t, "t-work", 52, kernel.SourcePlan, factoryd.PlanHumanAsk(kernel.Task{ID: "t-pl", IssueNumber: 12}, "Add the deploy job to the workflow").Q, policy.AutonomyFullAuto)
			if err := ra.pg.CreateTask(t.Context(), kernel.Task{ID: "t-pl", Kind: "agent", Status: "done", Track: policy.TrackPlan, Repository: raRepo, IssueNumber: 12, Objective: "A plan."}); err != nil {
				t.Fatal(err)
			}
			if _, err := ra.pg.DB().ExecContext(t.Context(), `UPDATE tasks SET parent_task = 't-pl' WHERE id = 't-work'`); err != nil {
				t.Fatal(err)
			}
			ra.wire(r, "t-work", false)
			_, s := r.loggedIn(t)
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, s))
			wake := &turn{c: r.c, r: req, p: kernel.Project{Name: "linkshort", Repository: raRepo}, wakeCases: []int64{ra.caseID},
				a: actor{s: s, repository: raRepo, via: kernel.ViaChat, decider: "agent", level: policy.AutonomyFullAuto, wake: true, birth: kernel.EventCaseClimbed}}
			tool, _ := r.c.chatTool("answer")
			props := wake.def(tool).Parameters.(map[string]any)["properties"].(map[string]any)
			if got := props["choice"].(map[string]any)["enum"]; !reflect.DeepEqual(got, []string{cases.AnswerPark}) {
				t.Fatalf("the tool offers %v, want park alone", got)
			}
			why += fmt.Sprintf(" Call `hand_up` with `case_id` %d and `%s` as the recommended answer.", ra.caseID, choice)
			if _, _, err := runWriteOn(tool, wake, toolInput{TaskID: "t-work", CaseID: ra.caseID, Choice: choice, Text: "The job is on main."}); err == nil || err.Error() != why {
				t.Fatalf("the choice: %v\nwant %s", err, why)
			}
			// a turn that holds no case has no hand_up: the refusal names ask
			chat := wake.a
			chat.wake, chat.birth = false, ""
			ask, _, _ := strings.Cut(why, " Call `hand_up`")
			ask += fmt.Sprintf(" Call `ask` to offer it to the human. Set `tool` to `answer`, and in `args` set `task_id` to t-work, `case_id` to %d and `choice` to `%s`. In the `choice` of `ask`, name the answer whose press runs it.", ra.caseID, choice)
			if _, err := r.c.doAnswerCase(t.Context(), chat, "t-work", ra.caseID, "The job is on main.", choice, nil); err == nil || err.Error() != ask {
				t.Fatalf("in a chat turn: %v\nwant %s", err, ask)
			}
			if k := ra.caseNow(t); k.Resolution != nil || len(r.fg.patched) != 0 {
				t.Fatalf("after the refusal the case is %+v, patches %v; want nothing done", k, r.fg.patched)
			}
			if _, err := ra.pg.AppendCaseStep(t.Context(), cases.CaseStep{CaseID: ra.caseID, Rung: 2, Actor: kernel.ChatUser, Outcome: cases.StepInProgress}); err != nil {
				t.Fatal(err)
			}
			if got, err := ra.runner.HandUpRung2(t.Context(), "t-work", ra.caseID, "The job is on main.", factoryd.RungTwoRecommendation{Action: choice}, nil); err != nil || got != ra.caseID {
				t.Fatalf("the hand-up = %d, %v; want case %d handed up", got, err, ra.caseID)
			}
		})
	}
}

// The note beside a replan of held production reaches the planner with the
// replan and the ask's issue with the choice. The project agent's choice at
// full auto carries it as a human's press does.
func TestTheReplanOfHeldProductionCarriesItsNote(t *testing.T) {
	q := raHeldQuestion()
	r, replans, _ := raHeldRig(t, q)
	ra := newRealAct(t, "t-hq", 51, kernel.SourceProductionHeld, q, policy.AutonomyFullAuto)
	ra.wire(r, "t-hq", false)
	_, s := r.loggedIn(t)
	a := actor{s: s, repository: raRepo, via: kernel.ViaChat, decider: "agent", level: policy.AutonomyFullAuto, wake: true, birth: kernel.EventCaseClimbed}
	const note = "Keep the old route until the new one serves."
	if _, err := r.c.doAnswerCase(t.Context(), a, "t-hq", ra.caseID, note, factoryd.AnswerReplanOnTop+":t-pl", nil); err != nil {
		t.Fatal(err)
	}
	if len(*replans) != 1 || (*replans)[0].comment != "Chosen on #51, the ask about held production. "+note {
		t.Fatalf("the replans %+v, want one with the note", *replans)
	}
	if got := r.fg.commentBodies("/api/v1/repos/" + raRepo + "/issues/51/comments"); !strings.Contains(strings.Join(got, "\n"), "Replan plan #12 on top. "+note) {
		t.Fatalf("the ask's comments %q, want the choice with its note", got)
	}
}

// A choice beside an action, or on an agent's card, is refused with the
// field that fits.
func TestAChoiceOutOfPlaceIsRefusedWithTheFieldThatFits(t *testing.T) {
	r := newRig(t)
	r.replaceCards(t, cardfaces.BoardTask{Task: kernel.Task{ID: "t-ag", Kind: "agent", Status: "running", Track: policy.TrackDirect, Repository: raRepo, IssueNumber: 53}})
	_, s := r.loggedIn(t)
	tu := &turn{c: r.c, r: httptest.NewRequest(http.MethodGet, "/", nil), p: kernel.Project{Name: "linkshort", Repository: raRepo},
		a: actor{s: s, repository: raRepo, via: kernel.ViaChat, decider: "agent", level: policy.AutonomyFullAuto}}
	for want, in := range map[string]toolInput{
		"Pass either `choice` or `action`, never both. `choice` answers a human card's question, and `action` answers any other case.": {TaskID: "t-ag", Choice: "noted", Action: cases.ActRetry},
		"Card #53 is an agent card, and `choice` answers a human card's question. Pass `action`, or your words alone as `text`.":       {TaskID: "t-ag", Choice: "noted", Text: "x"},
	} {
		if _, err := tu.answerChoice(t.Context(), in); err == nil || err.Error() != want {
			t.Errorf("%+v: %v, want %q", in, err, want)
		}
	}
}

// The project agent may not end the card of the factory's own pull request,
// which no gate checked, and may end another human card.
func TestOnlyAHumanEndsTheCardOfTheFactorysPullRequest(t *testing.T) {
	for _, pr := range []int64{0, 9} {
		t.Run(fmt.Sprint(pr), func(t *testing.T) {
			r := newRig(t)
			ra := newRealAct(t, "t-sync", 52, kernel.SourceGitHubSync, cases.HumanQuestion{Ask: "Merge the sync?", Choices: []cases.QuestionChoice{
				{Value: cases.ActApproveMerge, Label: "Merge it"}, {Value: cases.ActDenyMerge, Label: "Reject and close it"}}}, policy.AutonomyFullAuto)
			ra.wire(r, "t-sync", false)
			if _, err := ra.pg.DB().ExecContext(t.Context(), `UPDATE tasks SET pr_number = $1 WHERE id = 't-sync'`, pr); err != nil {
				t.Fatal(err)
			}
			_, s := r.loggedIn(t)
			a := actor{s: s, repository: raRepo, via: kernel.ViaChat, decider: "agent", level: policy.AutonomyFullAuto, wake: true, birth: kernel.EventCaseClimbed}
			_, err := r.c.doAnswerCase(t.Context(), a, "t-sync", ra.caseID, "Main holds it.", cases.ActClose, nil)
			want := fmt.Sprintf("The factory opened pull request #9 of card #52, and no gate checked it. Only a human can merge it or end the card. Call `hand_up` with `case_id` %d and `close` as the recommended answer.", ra.caseID)
			if pr == 0 && err != nil || pr != 0 && (err == nil || err.Error() != want) {
				t.Errorf("pull request %d: %v", pr, err)
			}
		})
	}
}

// A wake on several human cards offers the choices of them all, one with a
// human's choices alone among them, and no action. A wake with such cards
// alone is told to hand up. A case with no such question gets the whole
// tool. Each case's choices are read once a turn.
func TestAWakeOnSeveralHumanCardsOffersTheirChoices(t *testing.T) {
	r := newRig(t)
	reads := 0
	r.c.cfg.RungTwoChoices = func(_ context.Context, id int64) (takes, humans []cases.QuestionChoice, err error) {
		reads++
		switch id {
		case 1:
			return []cases.QuestionChoice{{Value: "noted", Label: "Noted"}}, nil, nil
		case 2:
			return nil, []cases.QuestionChoice{{Value: cases.AnswerPark, Label: "Not now"}}, nil
		}
		return nil, nil, nil
	}
	_, s := r.loggedIn(t)
	tool, _ := r.c.chatTool("answer")
	for _, tc := range []struct {
		cases  []int64
		enum   any
		action bool
		says   string
	}{
		{[]int64{1, 2}, []string{"noted"}, false, "Answer the question of a human card's case with one of its choices and your note."},
		{[]int64{2}, nil, false, "Only a human can take the choices of the cases you hold, and the human needs your recommendation with its reason. Call `hand_up` for each case, with its `case_id`. In `found`, say what you learned. In `recommendation`, say what you recommend and why. If you recommend one of the choices, give its value in `recommended.answer`."},
		{[]int64{1, 3}, nil, true, tool.def(false).Description},
	} {
		wake := &turn{c: r.c, r: httptest.NewRequest(http.MethodGet, "/", nil), p: kernel.Project{Name: "linkshort", Repository: raRepo}, wakeCases: tc.cases,
			a: actor{s: s, repository: raRepo, via: kernel.ViaChat, decider: "agent", level: policy.AutonomyFullAuto, wake: true, birth: kernel.EventCaseClimbed}}
		reads = 0
		wake.def(tool)
		d := wake.def(tool)
		props := d.Parameters.(map[string]any)["properties"].(map[string]any)
		_, action := props["action"]
		want := []string{"task_id", "case_id", "choice"}
		if len(tc.cases) == 1 {
			want = want[:2] // no choice is left to take
		}
		if required := d.Parameters.(map[string]any)["required"]; !tc.action && !reflect.DeepEqual(required, want) {
			t.Errorf("cases %v: required %v, want %v", tc.cases, required, want)
		}
		if enum := props["choice"].(map[string]any)["enum"]; !reflect.DeepEqual(enum, tc.enum) || action != tc.action || d.Description != tc.says || reads != len(tc.cases) {
			t.Errorf("cases %v: choices %v, action %v, %q after %d reads", tc.cases, enum, action, d.Description, reads)
		}
	}
}
