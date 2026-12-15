package console

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/cloudres"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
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

func (raWorkflows) Start(context.Context, string) error                               { return nil }
func (raWorkflows) StartRoutineRun(context.Context, factoryd.RoutineRunInput) error   { return nil }
func (raWorkflows) Signal(context.Context, string, string, factoryd.TaskSignal) error { return nil }
func (raWorkflows) Reopen(context.Context, string, string, factoryd.TaskSignal) error { return nil }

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
	pg       *factoryd.PGStore
	level    string
	mu       sync.Mutex
	comments []string // the runner's own Forgejo calls
	caseID   int64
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

var raN int
var raMu sync.Mutex

// newRealAct opens a fresh database with human card id (#issue, source)
// asking q, and its case at the human, and a Runner on it at level.
func newRealAct(t *testing.T, id string, issue int64, source string, q factoryd.HumanQuestion, level string) *realAct {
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
	if k, err = ra.pg.NewestAskCase(ctx, id); err != nil || k.ID == 0 || k.Status != factoryd.CaseAtHuman || k.CommentID != 1 {
		t.Fatalf("no case at the human on comment 1: %+v %v", k, err)
	}
	ra.caseID = k.ID
	return ra
}

// raTemplate is the realAct rig's template database, its schema migrated
// once per test binary: every realAct store is created from it by
// CREATE DATABASE ... TEMPLATE, so a subtest's cost is the copy, not the
// factory's migrations run again. A store opened on a copy finds every
// migration recorded and applies none, its schema and its emptiness the
// same a full OpenStore leaves.
var raTemplate struct {
	once sync.Once
	err  error
}

// raScratch is DSN for a fresh database the rig's template holds the
// schema of, dropped at the test's end.
func raScratch(t *testing.T, name string) string {
	t.Helper()
	base := os.Getenv("FACTORYD_TEST_DATABASE_URL")
	if base == "" {
		t.Fatal("FACTORYD_TEST_DATABASE_URL not set: run `scripts/pg-test.sh go test ./...` or `make test`")
	}
	tpl := schematest.DSN(t, "realact_template")
	raTemplate.once.Do(func() {
		pg, err := factoryd.OpenStore(context.Background(), tpl)
		if err != nil {
			raTemplate.err = err
			return
		}
		pg.Close()
	})
	if raTemplate.err != nil {
		t.Fatalf("the realAct template's store: %v", raTemplate.err)
	}
	u, err := url.Parse(tpl)
	if err != nil {
		t.Fatal(err)
	}
	from := strings.TrimPrefix(u.Path, "/")
	name = from + "_" + name
	u.Path = "/" + name
	db, err := sql.Open("pgx", base)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, stmt := range []string{
		`DROP DATABASE IF EXISTS "` + name + `" WITH (FORCE)`,
		`CREATE DATABASE "` + name + `" TEMPLATE "` + from + `"`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	t.Cleanup(func() {
		db, err := sql.Open("pgx", os.Getenv("FACTORYD_TEST_DATABASE_URL"))
		if err != nil {
			t.Error(err)
			return
		}
		defer db.Close()
		if _, err := db.Exec(`DROP DATABASE IF EXISTS "` + name + `" WITH (FORCE)`); err != nil {
			t.Error(err)
		}
	})
	return u.String()
}

// newRealRunner opens a fresh database and a Runner on it at level, with no card.
func newRealRunner(t *testing.T, level string) *realAct {
	t.Helper()
	raMu.Lock()
	raN++
	name := fmt.Sprintf("realact%d", raN)
	raMu.Unlock()
	ctx := context.Background()
	dsn := raScratch(t, name)
	pg, err := factoryd.OpenStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pg.Close() })
	ra := &realAct{pg: pg, level: level}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		ra.mu.Lock()
		ra.comments = append(ra.comments, req.Method+" "+req.URL.Path)
		ra.mu.Unlock()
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
		SandboxBaseImage:     "reg/sandbox-base@sha256:bcd",
		RegistryHost:         "store.test",
		GatewayURL:           "http://factory-gateway.factory.svc.cluster.local:8081",
		GitBaseURL:           "http://forgejo-http.forgejo.svc.cluster.local:3000",
		Models:               factoryd.ModelLadder{Start: "factory/small", Stronger: "factory/big"},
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
	ra.runner, err = factoryd.NewRunner(cfg, pg, nil, fj, nil, &raObjects{}, &factoryd.SupervisorModel{})
	if err != nil {
		t.Fatal(err)
	}
	return ra
}

// wire puts the real Act and the real cases behind the console; stale
// keeps the console's own case reads (the rig's openCases) so it reads a
// case the store ended as live.
func (ra *realAct) wire(r *rig, id string, stale bool) {
	r.c.cfg.Act = ra.runner.Act
	ra.runner.DeployNow = r.c.cfg.DeployNow
	if stale {
		r.openCases = map[string][]factoryd.Case{id: {{ID: ra.caseID, TaskID: id, Kind: factoryd.CaseHumanCard, Status: factoryd.CaseAtHuman}}}
		return
	}
	r.c.cfg.OpenCasesOf = ra.pg.OpenCasesOf
	r.c.cfg.NewestAskCase = ra.pg.NewestAskCase
	r.c.cfg.CaseByID = ra.pg.CaseByID
	r.c.cfg.CaseSteps = ra.pg.CaseSteps
}

func (ra *realAct) caseNow(t *testing.T) factoryd.Case {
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

func raHeldQuestion() factoryd.HumanQuestion {
	return factoryd.HumanQuestion{Ask: "Production has waited 7 hours. Wait, deploy anyway, or replan?", Choices: []factoryd.QuestionChoice{
		{Value: factoryd.AnswerClose, Label: "Done"},
		{Value: factoryd.ActDeployNow, Label: "Deploy anyway"},
		{Value: factoryd.AnswerReplanOnTop + ":t-pl", Label: "Replan plan #12 on top"},
		{Value: factoryd.AnswerTakeOffMain + ":t-pl", Label: "Take plan #12 off main and replan"}}}
}

// held is holdAskRig with card t-hq #51 held-production asking q
func raHeldRig(t *testing.T, q factoryd.HumanQuestion) (*rig, *[]replanCall, *[]deployCall) {
	r, _, deploys, replans := holdAskRig(t)
	bt := factoryd.BoardTask{Task: kernel.Task{ID: "t-hq", Kind: "human", Status: "waiting-human", Source: kernel.SourceProductionHeld,
		Repository: "sf/code", IssueNumber: 51, Objective: "needs you: production is held"}, Escalation: q.Ask, Question: &q}
	r.tasks.tasks = append(r.tasks.tasks, bt)
	return r, replans, deploys
}

// Every choice of a human card meets the real Act at manual, assisted and full auto, for rung 2
// and for a human. A human's pick runs its work. Rung 2's pick below full auto is a proposal, and
// at full auto it runs, except Deploy anyway and the take-off of a plan's merged work.
func TestEveryHumanCardChoiceMeetsTheRealAct(t *testing.T) {
	type setup struct {
		task, source string
		issue        int64
		q            factoryd.HumanQuestion
		values       []string
	}
	held, stall := raHeldQuestion(), factoryd.HumanQuestion{Ask: "Main's run is stuck.", Choices: []factoryd.QuestionChoice{
		{Value: factoryd.AnswerRerunAgain, Label: "Re-run again"}, {Value: factoryd.AnswerCheckAgain, Label: "Check again"}, {Value: factoryd.AnswerDismiss, Label: "Dismiss"}}}
	plain := factoryd.HumanQuestion{Ask: "Wait?", Choices: []factoryd.QuestionChoice{
		{Value: factoryd.AnswerPark, Label: "Park"}, {Value: factoryd.AnswerKeepWaiting, Label: "Keep waiting"}, {Value: factoryd.AnswerClose, Label: "Done"}}}
	for _, su := range []setup{
		{"t-hq", kernel.SourceProductionHeld, 51, held, []string{factoryd.AnswerClose, factoryd.ActDeployNow, factoryd.AnswerReplanOnTop + ":t-pl", factoryd.AnswerTakeOffMain + ":t-pl"}},
		{"t-st", kernel.SourceChainStall, 61, stall, []string{factoryd.AnswerRerunAgain, factoryd.AnswerCheckAgain, factoryd.AnswerDismiss}},
		{"t-hq", "", 51, plain, []string{factoryd.AnswerPark, factoryd.AnswerKeepWaiting, factoryd.AnswerClose}},
	} {
		for _, value := range su.values {
			for _, caller := range []string{"member", "agent"} {
				for _, level := range []string{policy.AutonomyManual, policy.AutonomyAssisted, policy.AutonomyFullAuto} {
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
							bt := factoryd.BoardTask{Task: kernel.Task{ID: su.task, Kind: "human", Status: "waiting-human", Source: su.source,
								Repository: "sf/code", IssueNumber: su.issue, SHA: "abc1234", Objective: "needs you"}, Escalation: su.q.Ask, Question: &su.q}
							r.tasks.tasks = append(r.tasks.tasks, bt)
						}
						ra := newRealAct(t, su.task, su.issue, su.source, su.q, level)
						ra.wire(r, su.task, false)
						_, s := r.loggedIn(t)
						a := actor{s: s, repository: "sf/code", via: kernel.ViaButton, decider: "member", level: level}
						if caller == "agent" {
							a = actor{s: s, repository: "sf/code", via: kernel.ViaChat, decider: "agent", level: level, wake: true, birth: kernel.EventCaseClimbed}
						}
						said, err := r.c.doAnswerCase(t.Context(), a, su.task, ra.caseID, "", value, nil)
						work := len(r.fg.patched) + len(*replans) + len(*deploys) + len(r.reran) + len(r.dismissed)
						k := ra.caseNow(t)
						pre, _ := ra.face(t, su.task)["preselected"].(map[string]any)
						keeps := value == factoryd.AnswerRerunAgain || value == factoryd.AnswerPark || value == factoryd.AnswerKeepWaiting
						switch {
						case caller == "agent" && level == policy.AutonomyFullAuto && strings.HasPrefix(value, factoryd.AnswerTakeOffMain):
							if err == nil || !strings.Contains(err.Error(), "Taking plan #12 off main is the human's, made with this card's choice \"Take plan #12 off main and replan\".") || work != 0 || k.Status != factoryd.CaseAtHuman {
								t.Fatalf("err %v, work %d, case %s; want the agent's take-off refused at full auto and no work", err, work, k.Status)
							}
						case caller == "agent" && level != policy.AutonomyFullAuto:
							if err != nil || work != 0 || k.Status != factoryd.CaseAtHuman || pre["action"] != value || !strings.HasPrefix(said, "Proposed "+value) {
								t.Fatalf("err %v, work %d, case %s, preselected %v, said %q; want a proposal and no work", err, work, k.Status, pre, said)
							}
						default:
							if err != nil || (k.Status == factoryd.CaseResolved) == keeps || pre != nil {
								t.Fatalf("err %v, case %s, preselected %v; want the answer accepted, the case ended unless the card keeps waiting", err, k.Status, pre)
							}
							if value != factoryd.AnswerPark && value != factoryd.AnswerKeepWaiting && work == 0 {
								t.Fatalf("no work ran for %s", value)
							}
						}
					})
				}
			}
		}
	}
}

// A press on a case that ended before Act read it runs none of the work at any level, for rung 2
// and for a human. Act refuses, the issue stays open and no replan runs.
func TestAPressOnAnEndedCaseRunsNoWorkAtAnyLevel(t *testing.T) {
	for _, end := range []string{"resolved", "withdrawn"} {
		for _, value := range []string{factoryd.AnswerClose, factoryd.AnswerReplanOnTop + ":t-pl"} {
			for _, caller := range []string{"member", "agent"} {
				for _, level := range []string{policy.AutonomyManual, policy.AutonomyAssisted, policy.AutonomyFullAuto} {
					t.Run(end+"/"+value+"/"+caller+"/"+level, func(t *testing.T) {
						q := raHeldQuestion()
						r, replans, _ := raHeldRig(t, q)
						ra := newRealAct(t, "t-hq", 51, kernel.SourceProductionHeld, q, level)
						ctx := context.Background()
						if end == "resolved" {
							if _, err := ra.pg.Record(ctx, kernel.Event{Repository: raRepo, TaskID: "t-hq", IssueNumber: 51, Kind: kernel.EventQuestionAnswered,
								Actor: "sebastian", Via: "webhook", Detail: map[string]any{"answer": "done by hand", "comment": 77}}); err != nil {
								t.Fatal(err)
							}
						} else if err := ra.pg.WithdrawCase(ctx, ra.caseID, "card ended closed"); err != nil {
							t.Fatal(err)
						}
						ra.wire(r, "t-hq", true)
						_, s := r.loggedIn(t)
						a := actor{s: s, repository: "sf/code", via: kernel.ViaButton, decider: "member", level: level}
						if caller == "agent" {
							a = actor{s: s, repository: "sf/code", via: kernel.ViaChat, decider: "agent", level: level, wake: true, birth: kernel.EventCaseClimbed}
						}
						_, err := r.c.doAnswerCase(t.Context(), a, "t-hq", ra.caseID, "", value, nil)
						no := refusedWith(err)
						if no == nil || no.status != http.StatusConflict || len(r.fg.patched) != 0 || len(*replans) != 0 {
							t.Fatalf("err %v, patched %v, replans %v; want the 409 and no work", err, r.fg.patched, *replans)
						}
					})
				}
			}
		}
	}
}

func (raWorkflows) Terminate(context.Context, string, string, string) error { return nil }

func (raWorkflows) Alive(context.Context, string) (bool, error) { return true, nil }
func (raWorkflows) ExecutionStatus(context.Context, string, string) (string, error) {
	return factoryd.ExecutionRunning, nil
}
func (raWorkflows) RunningRuns(context.Context) ([]factoryd.RunningRun, error) { return nil, nil }
