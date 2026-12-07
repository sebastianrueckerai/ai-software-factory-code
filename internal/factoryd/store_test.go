package factoryd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
	"maps"
	"math"
	"net/url"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// fromJSON must surface a decode failure rather than silently returning an
// empty slice, so corrupt required_capabilities/findings columns fail the
// read instead of quietly discarding data.
func TestFromJSONSurfacesDecodeErrors(t *testing.T) {
	if _, err := fromJSON([]byte(`not json`)); err == nil {
		t.Fatal("want an error for malformed JSON, got nil")
	}
	out, err := fromJSON(nil)
	if err != nil || out != nil {
		t.Fatalf("fromJSON(nil) = %v, %v, want nil, nil", out, err)
	}
	out, err = fromJSON([]byte(`["a","b"]`))
	if err != nil || !slices.Equal(out, []string{"a", "b"}) {
		t.Fatalf("fromJSON = %v, %v, want [a b], nil", out, err)
	}
}

// fakeStore is the in-memory Store for tests of everything that persists.
type fakeStore struct {
	faces           map[int64]map[string]any // the face keys SetCaseFace stored last, by case
	heads           map[string][2]string     // each repository's chain head row: its commit and status
	pending         []PendingSignal          // the case signals no send delivered
	refusals        map[string][]IntakeRefusal
	released        map[string]bool
	tasks           map[string]Task
	drafts          map[string]PlanDraft
	sessions        map[string]Session
	started         map[string]bool
	finished        map[string]time.Time
	settled         map[string]bool
	intakeEvents    []IntakeEvent
	confirmedCloses map[[2]any]bool
	// webhookOnClose lands the intake's webhook of factoryd's own close as
	// the close confirms: it ends a waiting human card (finishHumanTask)
	// before the closer moves the row
	webhookOnClose bool
	// now is the clock that stamps intake events, as the database's does;
	// nil is the wall clock
	now func() time.Time
	// failFreezeCards is FreezeCards' error, set to test its readers
	failFreezeCards error
	// failIntakeEvent is InsertIntakeEvent's error, set to test the writers
	failIntakeEvent error
	events          []Event // newest last, as NewestTaskEvents reads them
	// recordFails fails that many Record calls by event kind, to test the
	// fact writers that must not lose a row to a log line
	recordFails map[string]int
	deliveries  map[string]bool
	pruned      []time.Duration
	reconciled  []string // the repositories ReconcileCases ran on, in order
	approvals   []ApprovalRequest
	gates       []string // "task gate since", in order
	projects    []Project
	// projectReadFails fails that many ProjectByRepository calls
	projectReadFails int
	// projectSpend is each repository's month spend, as ProjectMonthSpend
	// reads it, and projectReset the reset it counts from
	projectSpend   map[string]float64
	projectReset   map[string]*policy.CapReset
	alertsMu       sync.Mutex
	alerts         []Alert
	rolls          []RollRequest
	rollSettled    map[string]time.Time // when each roll request settled failed
	rollClock      func() time.Time
	chain          []fakeChainRun
	chainNow       func() time.Time // stamps the fake's chain writes; zero where nil
	unsettledReads int              // the UnsettledChainCommits calls served
	liveSessions   map[string]LiveSession
	liveMu         sync.Mutex
	pauses         map[string]QueuePause
	// monthSpend is MonthSpend's answer, capRefusals CapRefusal's by task,
	// budgetRefused BudgetRefused's by task
	monthSpend    MonthSpend
	capRefusals   map[string]CapRefusal
	budgetRefused map[string]bool
	// providerRefusals are ProviderRefusal's answers by task
	providerRefusals map[string]string
	// providerDecisions are those answers' decisions, by task; "" the
	// fake reads as error_upstream
	providerDecisions map[string]string
	answered          map[string]bool // ModelAnswered's answer by task
	answeredCalls     []fakeCall      // the allowed calls ModelAnsweredSince reads
	platformDeaths    []PodDeath      // the deaths PlatformDeaths reads
	// chatErr is EnsureChatTask's error
	chatErr error
	// chatSpent is the spend EnsureChatTask's task shows
	chatSpent float64
	// spends are the gateway's audit rows SpendAndCallsBetween
	// read
	spends []fakeSpend
	// callTotals are TaskCallTotals' answers by task
	callTotals map[string]TaskCallTotals
	// callTotalsErr is TaskCallTotals' error by task
	callTotalsErr map[string]error
	// cases are CasesOf's rows, oldest first; caseSteps CaseSteps' by case
	cases     []Case
	caseSteps map[int64][]CaseStep
	// waitingSince is when a step's wait on its model provider began, by step
	waitingSince map[int64]time.Time
	// resolved are ResolveCase's calls, by case id
	resolved []int64
	// enforced is Enforced's answer
	enforced policy.Enforced
	// capResets are the resets NewestCapReset reads, capResetErr its
	// failure
	capResets   []policy.CapReset
	capResetErr error
	// held are Free's outstanding holds by task (Held, Holds, Expires);
	// capsFree is Free's free day, month and project headroom; when nil
	// the day and the project are unbounded and the month is the
	// request's whole month cap, as ReadFree reads a month of no spend;
	// openings are Opening's answers by ref
	held     map[string]policy.TaskFree
	capsFree *policy.Free
	// estimates are CalibrateEstimate's earlier call and mean output by ref
	estimates map[string]refHistory
	openings  map[string]policy.Opening
	overHolds map[string]OverHoldCall
	// createFails fails that many CreateTask calls
	createFails int
	// caseFactsFails fails that many SetCaseFacts calls
	caseFactsFails int
	// askRowFails fails that many SetAskFace calls at their last write,
	// the ask row's, so the transaction writes nothing
	askRowFails int
	// sizeFails fails that many SetTaskSizeBudget calls
	sizeFails int
	// createCalls counts every CreateTask call, failed or not
	createCalls      int
	deps             map[string][]string  // task → the tasks it depends on
	parks            map[string]ImagePark // image_parks by task
	plans            map[string][]PlanRevision
	questions        map[string][]PlanQuestion     // by "task revision"
	kinds            map[string][]string           // each question's kind beside it, by "task revision"
	catches          map[string][]string           // the recording rule's ledger, by "task revision kind finder"
	criteriaVerdicts map[string][]CriterionVerdict // rows by task, every source's
	proofs           map[string][]PlanProof        // the plan proof rows, idx order, by task
	openErr          error                         // answered once by OpenPlanProof
	spendSince       float64                       // TaskSpendSince's answer
	spendFrom        time.Time                     // TaskSpendSince's last since
	spendErr         error                         // TaskSpendSince's error
	queue            []queueEntry                  // the merge queues, oldest first
	// routineStates and routineRuns (oldest first) are keyed by
	// project + "/" + routine
	routineStates map[string]RoutineState
	routineRuns   map[string][]RoutineRun
	// runStart is the time a routine run of this fake begins, for a test
	// whose result must not depend on the day the suite runs: zero takes
	// the clock, as the real store's database does
	runStart      time.Time
	bumpDrops     map[string][]BumpDrop
	routineCursor int64
	// monitorCursor is the monitor's cursor, nil until its first read
	monitorCursor *int64
	closed        map[string]time.Time // the plans with a plan_closed event row, at its time
	releases      map[string]Release
	// mergeReceipts are the stored merge receipts by task; the first
	// write stands, as PutMergeReceipt keeps it
	mergeReceipts map[string]MergeReceipt
	// afterRead runs once OpenGroups or QueuedPlans (the name) has read
	afterRead func(name string)
}

func (s *fakeStore) RemoveTaskDeps(ctx context.Context, id string, dependsOn []string) error {
	if s.deps != nil {
		s.deps[id] = slices.DeleteFunc(s.deps[id], func(d string) bool { return slices.Contains(dependsOn, d) })
	}
	return nil
}

func (s *fakeStore) AddTaskDeps(ctx context.Context, id string, dependsOn []string) error {
	if s.deps == nil {
		s.deps = map[string][]string{}
	}
	for _, d := range dependsOn {
		if d == id {
			return fmt.Errorf("task %s depends on itself", id)
		}
		if !slices.Contains(s.deps[id], d) {
			s.deps[id] = append(s.deps[id], d)
		}
	}
	return nil
}

func (s *fakeStore) OpenDependencies(ctx context.Context, id string) ([]Dependency, error) {
	var out []Dependency
	for _, d := range s.deps[id] {
		if t := s.tasks[d]; t.Status != "done" {
			out = append(out, Dependency{TaskID: d, Issue: t.IssueNumber, Key: t.PlanKey, Status: t.Status})
		}
	}
	slices.SortFunc(out, func(a, b Dependency) int { return int(a.Issue - b.Issue) })
	return out, nil
}

func (s *fakeStore) Dependencies(ctx context.Context, id string) ([]Dependency, error) {
	var out []Dependency
	for _, d := range s.deps[id] {
		t := s.tasks[d]
		out = append(out, Dependency{TaskID: d, Issue: t.IssueNumber, Key: t.PlanKey, Status: t.Status})
	}
	slices.SortFunc(out, func(a, b Dependency) int {
		return cmp.Or(cmp.Compare(b2i(a.Status == "done"), b2i(b.Status == "done")), cmp.Compare(a.Issue, b.Issue))
	})
	return out, nil
}

func (s *fakeStore) WaitingDependents(ctx context.Context, id string) ([]string, error) {
	var out []string
	for task, deps := range s.deps {
		if slices.Contains(deps, id) && s.tasks[task].Status == "waiting-deps" {
			out = append(out, task)
		}
	}
	slices.Sort(out)
	return out, nil
}

func (s *fakeStore) Dependents(ctx context.Context, id string) ([]Dependency, error) {
	var out []Dependency
	for task, deps := range s.deps {
		if t := s.tasks[task]; slices.Contains(deps, id) {
			out = append(out, Dependency{TaskID: task, Issue: t.IssueNumber, Key: t.PlanKey, Status: t.Status})
		}
	}
	slices.SortFunc(out, func(a, b Dependency) int { return int(a.Issue - b.Issue) })
	return out, nil
}

func (s *fakeStore) ReplaceCard(ctx context.Context, id, status string, t Task) (bool, error) {
	old := s.tasks[id]
	if _, exists := s.tasks[t.ID]; exists || old.Status != status || old.PlanKey != t.PlanKey {
		return false, nil
	}
	old.PlanKey = ""
	s.tasks[id] = old
	return true, s.CreateSuccessor(ctx, id, t)
}

func (s *fakeStore) CreateSuccessor(ctx context.Context, id string, t Task) error {
	if err := s.CreateTask(ctx, t); err != nil {
		return err
	}
	if err := s.AddTaskDeps(ctx, t.ID, s.deps[id]); err != nil {
		return err
	}
	for _, deps := range s.deps {
		for i, d := range deps {
			if d == id {
				deps[i] = t.ID
			}
		}
	}
	for k, held := range s.tasks {
		if held.Hold != nil && held.Hold.Release == id {
			h := *held.Hold
			h.Release, held.Hold = t.ID, &h
			s.tasks[k] = held
		}
	}
	return nil
}

func (s *fakeStore) MoveDependents(ctx context.Context, from, to string) ([]string, error) {
	var moved []string
	for id, deps := range s.deps {
		if t := s.tasks[id]; t.PlanCard() && t.Parent == to && slices.Contains(deps, from) {
			s.deps[id] = append(slices.DeleteFunc(deps, func(d string) bool { return d == from || d == to }), to)
			moved = append(moved, id)
		}
	}
	slices.Sort(moved)
	return moved, nil
}

// FundCard raises task id's budget by eur and records e with the raise in
// its detail; the card's ceiling, else ceiling, refuses a raise past it.
func (s *fakeStore) FundCard(ctx context.Context, id string, eur, ceiling float64, e Event) (from, to float64, err error) {
	t, ok := s.tasks[id]
	if !ok {
		return 0, 0, ErrNotFound
	}
	if bound := cmp.Or(t.CeilingEUR, ceiling); bound > 0 && Cents(t.BudgetEUR)+Cents(eur) > Cents(bound) {
		return 0, 0, &CardCapError{Budget: t.BudgetEUR}
	}
	from, t.BudgetEUR = t.BudgetEUR, t.BudgetEUR+eur
	s.tasks[id] = t
	e.Detail = maps.Clone(e.Detail)
	if e.Detail == nil {
		e.Detail = map[string]any{}
	}
	e.Detail["from_eur"], e.Detail["to_eur"], e.Detail["amount_eur"] = from, t.BudgetEUR, eur
	_, err = s.Record(ctx, e)
	return from, t.BudgetEUR, err
}

// extendCard raises task id's caps by d and records e with the
// raise in its detail, as PGStore's drawCase does: d's sessions and agent
// time in the row alone when the run grants them (runGrants).
func (s *fakeStore) extendCard(ctx context.Context, id string, d policy.Draw, runGrants bool, e Event) (from, to float64, err error) {
	t, ok := s.tasks[id]
	if !ok {
		return 0, 0, ErrNotFound
	}
	from, t.BudgetEUR = t.BudgetEUR, t.BudgetEUR+d.EUR
	if !runGrants {
		t.Usage.RaisedSessions += d.Sessions
		t.Usage.RaisedTime += d.AgentTime
	}
	s.tasks[id] = t
	e.Detail = maps.Clone(e.Detail)
	if e.Detail == nil {
		e.Detail = map[string]any{}
	}
	e.Detail["from_eur"], e.Detail["to_eur"], e.Detail["amount_eur"] = from, t.BudgetEUR, d.EUR
	e.Detail["sessions"], e.Detail["agent_time_s"] = d.Sessions, int64(d.AgentTime/time.Second)
	_, err = s.Record(ctx, e)
	return from, t.BudgetEUR, err
}

// PoolDrawn sums repository's pool draws in the UTC month of month but a
// human's, of rung 3.
func (s *fakeStore) PoolDrawn(_ context.Context, repository string, month time.Time) (policy.Draw, error) {
	from := time.Date(month.UTC().Year(), month.UTC().Month(), 1, 0, 0, 0, 0, time.UTC)
	return s.drawn(func(e Event) bool {
		at := cmp.Or(e.At, time.Now())
		rung, ok := toInt(e.Detail["rung"])
		return e.Repository == repository && !at.Before(from) && at.Before(from.AddDate(0, 1, 0)) && (!ok || rung != 3)
	}), nil
}

// CardDrawn sums task taskID's pool draws of rungs 0 and 1.
func (s *fakeStore) CardDrawn(_ context.Context, taskID string) (policy.Draw, error) {
	return s.drawn(func(e Event) bool {
		rung, ok := toInt(e.Detail["rung"])
		return e.TaskID == taskID && ok && rung <= 1
	}), nil
}

// drawn sums the recorded pool draws pick keeps.
func (s *fakeStore) drawn(pick func(Event) bool) policy.Draw {
	var d policy.Draw
	for _, e := range s.events {
		if (e.Kind != EventCardFunded && e.Kind != EventCardExtended) || e.Detail["pool"] != true || !pick(e) {
			continue
		}
		sessions, _ := toInt(e.Detail["sessions"])
		seconds, _ := toInt(e.Detail["agent_time_s"])
		eur, _ := e.Detail["amount_eur"].(float64)
		d = d.Plus(policy.Draw{Sessions: sessions, AgentTime: time.Duration(seconds) * time.Second, EUR: eur})
	}
	return d
}

// DrawCard writes d as PGStore.DrawCard does: the rung's bounds first,
// then the raise of the ceiling, the extend and the fund, the card and its
// rows as they were when a part fails.
func (s *fakeStore) DrawCard(ctx context.Context, taskID string, d CaseDraw) (wrote bool, err error) {
	ceiling, extend, fund := d.rows()
	before, had := s.tasks[taskID]
	rows := len(s.events)
	defer func() {
		if err != nil && had {
			s.tasks[taskID], s.events = before, s.events[:rows]
		}
	}()
	// a draw whose identity key a row holds already is weighed against no
	// bound, as PGStore's drawFits
	if d.Event.IdentityKey == "" || !slices.ContainsFunc(s.events, func(e Event) bool { return e.IdentityKey == d.Event.IdentityKey }) {
		cardDrawn, _ := s.CardDrawn(ctx, taskID)
		poolDrawn, _ := s.PoolDrawn(ctx, d.Event.Repository, time.Now())
		if e := newDrawBound(d.Rung, d.amount(), d.Below, d.CardBound.Minus(cardDrawn), d.Pool.Minus(poolDrawn)); e != nil {
			return false, e
		}
	}
	if d.Raise != 0 {
		t, ok := s.tasks[taskID]
		if !ok {
			return false, ErrNotFound
		}
		t.CeilingEUR = cmp.Or(t.CeilingEUR, d.PolicyCeiling) + d.Raise
		s.tasks[taskID] = t
		if ceiling.Detail == nil {
			ceiling.Detail = map[string]any{}
		}
		ceiling.Detail["ceiling_eur"], ceiling.Detail["amount_eur"] = t.CeilingEUR, 0.0
		ceiling.TaskID, ceiling.Kind = taskID, EventCardFunded
		if _, err := s.Record(ctx, ceiling); err != nil {
			return false, err
		}
	}
	if !d.Extend.IsZero() {
		if _, _, err := s.extendCard(ctx, taskID, d.Extend, d.RunGrants, extend); err != nil {
			return false, err
		}
	}
	if d.FundEUR > 0 {
		if _, _, err := s.FundCard(ctx, taskID, d.FundEUR, d.PolicyCeiling, fund); err != nil {
			return false, err
		}
	}
	return len(s.events) > rows, nil
}

func (s *fakeStore) SetPlanName(ctx context.Context, id, name string) error {
	t, ok := s.tasks[id]
	if !ok {
		return ErrNotFound
	}
	t.PlanName = name
	s.tasks[id] = t
	return nil
}

func (s *fakeStore) OpenPlanNames(ctx context.Context, projectID, excludeID string) ([]string, error) {
	var out []string
	for _, t := range s.tasks {
		if t.Repository == projectID && t.Track == policy.TrackPlan && t.ID != excludeID && t.PlanName != "" {
			if _, closed := s.closed[t.ID]; !closed {
				out = append(out, t.PlanName)
			}
		}
	}
	slices.Sort(out)
	return out, nil
}

func (s *fakeStore) UnnamedOpenPlans(ctx context.Context) ([]Task, error) {
	var out []Task
	for _, t := range s.tasks {
		if _, closed := s.closed[t.ID]; t.Track == policy.TrackPlan && t.PlanName == "" && !closed {
			out = append(out, t)
		}
	}
	slices.SortFunc(out, func(a, b Task) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

func newFakeStore() *fakeStore {
	return &fakeStore{tasks: map[string]Task{}, sessions: map[string]Session{},
		started: map[string]bool{}, finished: map[string]time.Time{}, settled: map[string]bool{},
		routineStates: map[string]RoutineState{}, routineRuns: map[string][]RoutineRun{}, bumpDrops: map[string][]BumpDrop{}, closed: map[string]time.Time{},
		callTotals: map[string]TaskCallTotals{}}
}

func (s *fakeStore) CreateTask(ctx context.Context, t Task) error {
	s.createCalls++
	if s.createFails > 0 {
		s.createFails--
		return errors.New("insert failed")
	}
	if t.Status == "merged" && t.FinishedAt == nil {
		panic("fixture " + t.ID + ": merged without finished_at")
	}
	if t.Kind == "" {
		t.Kind = "agent"
	}
	if t.CreatedAt.IsZero() {
		t.CreatedAt = time.Now()
	}
	if t.Kind == "agent" && t.Track == "" {
		return fmt.Errorf("task %s: an agent card needs a track (tasks_agent_track)", t.ID)
	}
	if t.RoadmapItem != 0 {
		refile := AskedRefile(t.Objective)
		for id, h := range s.tasks {
			if h.Repository != t.Repository || h.RoadmapItem != t.RoadmapItem || id == t.ID || s.released[id] {
				continue
			}
			if refile != 0 && h.IssueNumber == refile && (h.Status == "closed" || h.Status == "failed") {
				if s.released == nil {
					s.released = map[string]bool{}
				}
				s.released[id] = true
				continue
			}
			return &Refusal{Kind: RefusalRoadmap, Holder: id, Status: h.Status, HolderIssue: h.IssueNumber, Item: t.RoadmapItem, Repository: t.Repository}
		}
	}
	if t.Kind == "agent" && t.Gate == "" {
		t.Gate, t.GateSince = GateIntake, &t.CreatedAt
	}
	// the insert stamps a task already ended with its filing, as the
	// database insert does (roadmap 271)
	if Final(t.Status) && t.FinishedAt == nil {
		t.FinishedAt = &t.CreatedAt
	}
	s.tasks[t.ID] = t
	return nil
}

func (s *fakeStore) OpenReportTask(ctx context.Context, t Task) (Task, error) {
	if have, ok, _ := s.ReportOf(ctx, t.Parent, t.Source); ok {
		return have, nil
	}
	return t, s.CreateTask(ctx, t)
}

func (s *fakeStore) ReportOf(ctx context.Context, parent, source string) (Task, bool, error) {
	for _, t := range s.tasks {
		if t.Parent == parent && t.Source == source {
			return t, true, nil
		}
	}
	return Task{}, false, nil
}

func (s *fakeStore) AddPlanRevision(ctx context.Context, id string, plan json.RawMessage, sha string) (int, error) {
	if s.plans == nil {
		s.plans = map[string][]PlanRevision{}
	}
	revs := s.plans[id]
	if n := len(revs); n > 0 && revs[n-1].SHA256 == sha {
		return n, nil
	}
	delete(s.drafts, id)
	s.plans[id] = append(revs, PlanRevision{TaskID: id, Revision: len(revs) + 1, Plan: plan, SHA256: sha, CreatedAt: time.Now()})
	return len(revs) + 1, nil
}

func (s *fakeStore) SetPlanDraft(ctx context.Context, id string, plan json.RawMessage, findings []string) error {
	if s.drafts == nil {
		s.drafts = map[string]PlanDraft{}
	}
	s.drafts[id] = PlanDraft{TaskID: id, Plan: plan, Findings: findings}
	return nil
}

func (s *fakeStore) DeletePlanDraft(ctx context.Context, id string) error {
	delete(s.drafts, id)
	return nil
}

func (s *fakeStore) PlanDraft(ctx context.Context, id string) (PlanDraft, bool, error) {
	d, ok := s.drafts[id]
	return d, ok, nil
}

func (s *fakeStore) PlanRevision(ctx context.Context, id string, n int) (PlanRevision, bool, error) {
	revs := s.plans[id]
	if n == 0 {
		n = len(revs)
	}
	if n < 1 || n > len(revs) {
		return PlanRevision{}, false, nil
	}
	return revs[n-1], true, nil
}

func (s *fakeStore) CreatePlanCard(ctx context.Context, t Task) (Task, error) {
	for _, have := range s.tasks {
		if have.Parent == t.Parent && have.Source == SourcePlan && have.PlanKey == t.PlanKey {
			return have, nil
		}
	}
	if err := s.CreateTask(ctx, t); err != nil {
		return Task{}, err
	}
	return s.tasks[t.ID], nil
}

func (s *fakeStore) SetTaskIssue(ctx context.Context, id string, issue int64) error {
	t, ok := s.tasks[id]
	if !ok {
		return fmt.Errorf("task %s: %w", id, ErrNotFound)
	}
	t.IssueNumber = issue
	s.tasks[id] = t
	return nil
}

func (s *fakeStore) PlanCards(ctx context.Context, plan string) ([]Task, error) {
	var out []Task
	for _, t := range s.tasks {
		if t.Parent == plan && t.Source == SourcePlan && t.PlanKey != "" {
			out = append(out, t)
		}
	}
	slices.SortFunc(out, func(a, b Task) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

func (s *fakeStore) PlanClosed(ctx context.Context, plan string) (time.Time, bool, error) {
	at, ok := s.closed[plan]
	return at, ok, nil
}

func (s *fakeStore) HeldPlanCards(ctx context.Context, repository string) ([]Task, error) {
	var out []Task
	for _, t := range s.tasks {
		if t.Repository == repository && t.PlanCard() && t.Status == "waiting-human" && t.Gate == "approval" {
			out = append(out, t)
		}
	}
	slices.SortFunc(out, func(a, b Task) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

// cardMerged is the rule of groupOpenings: a merge commit or a
// pull_request_merged row, and no revert.
func (s *fakeStore) cardMerged(c Task) bool {
	if c.RevertedAt != nil {
		return false
	}
	return c.MergeCommit != "" || slices.ContainsFunc(s.events, func(e Event) bool { return e.TaskID == c.ID && e.Kind == "pull_request_merged" })
}

// holdsKey is planCardRow with its key: a plan's card (Task.PlanCard)
// that holds its key.
func holdsKey(c Task) bool { return c.PlanCard() && c.PlanKey != "" }

func (s *fakeStore) PlanMerged(ctx context.Context, plan string) (bool, error) {
	for _, c := range s.tasks {
		if c.Parent == plan && holdsKey(c) && s.cardMerged(c) {
			return true, nil
		}
	}
	return false, nil
}

func (s *fakeStore) OpenGroups(ctx context.Context) (map[string][]Group, error) {
	groups := map[string]*Group{}
	merged := map[string]bool{}
	newest := map[[2]string]Task{}
	for _, c := range s.tasks {
		if _, closed := s.closed[c.Parent]; !holdsKey(c) || closed {
			continue
		}
		g := groups[c.Parent]
		if g == nil {
			p := s.tasks[c.Parent]
			g = &Group{Plan: p.ID, Issue: p.IssueNumber, Name: planName(p), Repository: p.Repository, Children: map[string]int{}}
			groups[c.Parent] = g
		}
		key := [2]string{c.Parent, c.PlanKey}
		if n, ok := newest[key]; !ok || cmp.Or(c.CreatedAt.Compare(n.CreatedAt), strings.Compare(c.ID, n.ID)) > 0 {
			newest[key] = c
		}
		if !s.cardMerged(c) {
			continue
		}
		merged[c.Parent] = true
		if c.FinishedAt != nil && (g.FirstMerge.IsZero() || c.FinishedAt.Before(g.FirstMerge)) {
			g.FirstMerge = *c.FinishedAt
		}
	}
	for _, c := range newest {
		groups[c.Parent].Children[c.Status]++
	}
	out := map[string][]Group{}
	for plan, g := range groups {
		if merged[plan] {
			out[g.Repository] = append(out[g.Repository], *g)
		}
	}
	for _, gs := range out {
		slices.SortFunc(gs, func(a, b Group) int { return cmp.Or(a.FirstMerge.Compare(b.FirstMerge), cmp.Compare(a.Plan, b.Plan)) })
	}
	if s.afterRead != nil {
		s.afterRead("OpenGroups")
	}
	return out, nil
}

func (s *fakeStore) PlanClosesToFinish(ctx context.Context) (map[string]string, error) {
	out := map[string]string{}
	for _, e := range s.events {
		words, _ := e.Detail["words"].(string)
		status := s.tasks[e.TaskID].Status
		if e.Kind == EventPlanClosed && (status == "failed" || status == "done" && words != "") && (e.At.IsZero() || time.Since(e.At) > time.Minute) {
			out[e.TaskID] = words
		}
	}
	return out, nil
}

func (s *fakeStore) PlansBetweenRounds(ctx context.Context) ([]string, error) {
	// the same rule as the PG query in the store's PlansBetweenRounds,
	// stated here through leavesRounds
	var out []string
	for id, t := range s.tasks {
		if _, closed := s.closed[id]; t.Status != "done" && t.Status != "closed" || closed {
			continue
		}
		if later, err := leavesRounds(ctx, s, id); err != nil {
			return nil, err
		} else if later {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out, nil
}

func (s *fakeStore) PlansAwaitingCriteria(ctx context.Context) ([]string, error) {
	var out []string
	for id, t := range s.tasks {
		ranOnMain := slices.ContainsFunc(s.events, func(e Event) bool {
			return e.TaskID == id && e.Kind == EventCriteriaGateRun && fmt.Sprint(e.Detail["pr"]) == "0"
		})
		if _, closed := s.closed[id]; t.Status != "done" && t.Status != "failed" && !(t.Status == "closed" && ranOnMain) || closed {
			continue
		}
		rev, ok, err := s.PlanRevision(ctx, id, 0)
		if err != nil {
			return nil, err
		}
		var p Plan
		if !ok || json.Unmarshal(rev.Plan, &p) != nil || len(p.Criteria) == 0 || len(p.Outline) > 0 {
			continue
		}
		cards, _ := s.PlanCards(ctx, id)
		open := false
		for _, c := range s.tasks {
			open = open || c.Parent == id && holdsKey(c) && !Final(c.Status) && c.Status != "merged"
		}
		if _, filed := integrationCardOf(cards, p); !filed || open {
			continue
		}
		out = append(out, id)
	}
	slices.Sort(out)
	return out, nil
}

func (s *fakeStore) QueuedPlans(ctx context.Context, repository string) ([]int64, error) {
	var out []int64
	for _, c := range s.tasks {
		queued := c.Gate == GateMergeQueue || c.Gate == GateApproval || slices.ContainsFunc(s.queue, func(e queueEntry) bool { return e.task == c.ID })
		if issue := s.tasks[c.Parent].IssueNumber; c.Repository == repository && holdsKey(c) &&
			c.Status == "in-review" && queued && !slices.Contains(out, issue) {
			out = append(out, issue)
		}
	}
	slices.Sort(out)
	if s.afterRead != nil {
		s.afterRead("QueuedPlans")
	}
	return out, nil
}

func (s *fakeStore) Release(ctx context.Context, repository string) (Release, error) {
	if r, ok := s.releases[repository]; ok {
		return r, nil
	}
	return Release{Repository: repository}, nil
}

func (s *fakeStore) Releases(ctx context.Context) ([]Release, error) {
	return slices.SortedFunc(maps.Values(s.releases), func(a, b Release) int { return strings.Compare(a.Repository, b.Repository) }), nil
}

// putRelease writes repository's row as change makes it, the row created
// when it has none.
func (s *fakeStore) putRelease(repository string, change func(*Release)) {
	if s.releases == nil {
		s.releases = map[string]Release{}
	}
	r, _ := s.Release(context.Background(), repository)
	change(&r)
	s.releases[repository] = r
}

func (s *fakeStore) RecordReleaseAsk(ctx context.Context, repository, commit string, held bool, at time.Time) error {
	s.putRelease(repository, func(r *Release) {
		r.AsksAt = at
		if held {
			r.ToldHeld = commit
		}
	})
	return nil
}

func (s *fakeStore) PutReleaseHold(ctx context.Context, repository string, since, asked, was, wasHeld time.Time) (bool, error) {
	if r, ok := s.releases[repository]; ok && (!r.AskedAt.Equal(was) || !r.HeldSince.Equal(wasHeld)) {
		return false, nil
	}
	s.putRelease(repository, func(r *Release) {
		if r.HeldSince.IsZero() {
			r.HeldSince = since
		}
		r.AskedAt = asked
	})
	return true, nil
}

func (s *fakeStore) SetDeployNow(ctx context.Context, repository, commit string, since time.Time, ended Event) error {
	if err := s.recordEnded(ctx, repository, ended, true); err != nil {
		return err
	}
	s.putRelease(repository, func(r *Release) { r.DeployNow, r.HeldSince, r.AskedAt = commit, since, time.Time{} })
	return nil
}

func (s *fakeStore) ClearDeployNow(ctx context.Context, repository, commit string) error {
	if r, ok := s.releases[repository]; ok && r.DeployNow == commit {
		r.DeployNow = ""
		s.releases[repository] = r
	}
	return nil
}

func (s *fakeStore) EndReleaseHold(ctx context.Context, repository string, ended Event) error {
	if err := s.recordEnded(ctx, repository, ended, false); err != nil {
		return err
	}
	if r, ok := s.releases[repository]; ok {
		r.HeldSince, r.AskedAt, r.DeployNow = time.Time{}, time.Time{}, ""
		s.releases[repository] = r
	}
	return nil
}

// recordEnded writes a hold's fact before the release state it closes,
// as PGStore's one transaction holds them: a refused fact changes
// nothing, and a hold that moved from the one the fact ends refuses with
// ErrHoldMoved, as does a missing row the write cannot create. A zero
// ended writes none and guards nothing.
func (s *fakeStore) recordEnded(ctx context.Context, repository string, ended Event, creates bool) error {
	if ended.Kind == "" {
		return nil
	}
	r, ok := s.releases[repository]
	held, _ := time.Parse(time.RFC3339Nano, fmt.Sprint(ended.Detail["held_since"]))
	if !ok && !creates || ok && !r.HeldSince.IsZero() && !r.HeldSince.Equal(held) {
		return ErrHoldMoved
	}
	_, err := s.Record(ctx, ended)
	return err
}

func (s *fakeStore) ClearToldHeld(ctx context.Context, repository, commit string) error {
	if r, ok := s.releases[repository]; ok && r.ToldHeld == commit {
		r.ToldHeld = ""
		s.releases[repository] = r
	}
	return nil
}

// FixesMergedSince takes a card's merge as its earliest merge event, else
// its finish when it has a merge commit, as OpenGroups does.
func (s *fakeStore) FixesMergedSince(ctx context.Context, repository string, since time.Time) ([]Task, error) {
	merged := map[string]time.Time{}
	for _, e := range s.events {
		if at, ok := merged[e.TaskID]; e.Kind == EventPullRequestMerged && (!ok || e.At.Before(at)) {
			merged[e.TaskID] = e.At
		}
	}
	var out []Task
	for _, t := range s.tasks {
		if _, ok := merged[t.ID]; !ok && t.MergeCommit != "" && t.FinishedAt != nil {
			merged[t.ID] = *t.FinishedAt
		}
		if at, ok := merged[t.ID]; ok && at.After(since) && t.Repository == repository && slices.Contains(fixSources, t.Source) {
			out = append(out, t)
		}
	}
	slices.SortFunc(out, func(a, b Task) int { return cmp.Or(merged[a.ID].Compare(merged[b.ID]), strings.Compare(a.ID, b.ID)) })
	return out, nil
}

func (s *fakeStore) SetTaskPlanRevision(ctx context.Context, id string, revision int) error {
	if t, ok := s.tasks[id]; ok && (t.PlanRevision == 0 || t.Source == SourceProver) {
		t.PlanRevision = revision
		s.tasks[id] = t
	}
	return nil
}

func (s *fakeStore) UpdatePlanCardBrief(ctx context.Context, id string, card Task) error {
	if t, ok := s.tasks[id]; ok {
		t.Objective, t.Image, t.Rung, t.Size = card.Objective, card.Image, card.Rung, card.Size
		s.tasks[id] = t
	}
	return nil
}

func (s *fakeStore) CardBrief(ctx context.Context, taskID string) (CardBrief, error) {
	return ReadCardBrief(ctx, s, taskID)
}

// SessionBriefs: a fake card's sessions stored no text.
func (s *fakeStore) SessionBriefs(context.Context, string) ([]SessionBrief, error) {
	return nil, nil
}

func (s *fakeStore) Task(ctx context.Context, id string) (Task, bool, error) {
	t, ok := s.tasks[id]
	return t, ok, nil
}

// FiledFor reads the console's card_filed row of the issue among the
// events, as PGStore.FiledFor does.
func (s *fakeStore) FiledFor(_ context.Context, repository string, issue int64) (Filing, bool, error) {
	for _, e := range s.events {
		if e.Kind == EventCardFiled && e.Repository == repository && e.IssueNumber == issue {
			unchecked, _ := e.Detail["brief_unchecked"].(bool)
			return Filing{By: e.Actor, Unchecked: unchecked, Chat: e.Via == ViaChat}, true, nil
		}
	}
	return Filing{}, false, nil
}

func (s *fakeStore) MarkChatFiled(ctx context.Context, repository string, issue int64, why string) error {
	f, ok, _ := s.FiledFor(ctx, repository, issue)
	if !ok || !f.Chat {
		return nil
	}
	for id, t := range s.tasks {
		if t.Repository == repository && t.IssueNumber == issue && !t.ChatFiled {
			t.ChatFiled, t.BriefUnchecked, t.Why = true, f.Unchecked, why
			s.tasks[id] = t
		}
	}
	return nil
}

// TaskByIssue mirrors PGStore.TaskByIssue: the live card first, the
// newest one among the rest.
func (s *fakeStore) RecordRefusal(ctx context.Context, repository string, issue int64, key, reason, bodySHA string) error {
	k := fmt.Sprintf("%s %d", repository, issue)
	if s.refusals == nil {
		s.refusals = map[string][]IntakeRefusal{}
	}
	if i := slices.IndexFunc(s.refusals[k], func(r IntakeRefusal) bool { return r.Key == key }); i >= 0 {
		s.refusals[k][i].At, s.refusals[k][i].BodySHA, s.refusals[k][i].Reason = time.Now(), bodySHA, reason
		return nil
	}
	s.refusals[k] = append(s.refusals[k], IntakeRefusal{Key: key, Reason: reason, BodySHA: bodySHA, At: time.Now()})
	return nil
}

func (s *fakeStore) IntakeRefusals(ctx context.Context, repository string, issue int64) ([]IntakeRefusal, error) {
	out := slices.Clone(s.refusals[fmt.Sprintf("%s %d", repository, issue)])
	slices.SortStableFunc(out, func(a, b IntakeRefusal) int { return a.At.Compare(b.At) })
	return out, nil
}

func (s *fakeStore) TaskByIssue(ctx context.Context, repository string, issueNumber int64) (Task, bool, error) {
	var held []Task
	for _, t := range s.tasks {
		if t.Repository == repository && t.IssueNumber == issueNumber && issueNumber != 0 {
			held = append(held, t)
		}
	}
	slices.SortFunc(held, IssueCardOrder)
	if len(held) == 0 {
		return Task{}, false, nil
	}
	return held[0], true, nil
}

func (s *fakeStore) TaskByPR(ctx context.Context, repository string, pr int64) (Task, bool, error) {
	cards, _ := s.TasksByPR(ctx, repository, pr)
	if len(cards) == 0 {
		return Task{}, false, nil
	}
	return cards[0], true, nil
}

func (s *fakeStore) TasksByPR(ctx context.Context, repository string, pr int64) ([]Task, error) {
	var out []Task
	for _, t := range s.tasks {
		if t.Repository == repository && t.PRNumber == pr {
			out = append(out, t)
		}
	}
	slices.SortFunc(out, func(a, b Task) int { return cmp.Or(b.CreatedAt.Compare(a.CreatedAt), strings.Compare(b.ID, a.ID)) })
	return out, nil
}

func (s *fakeStore) TasksByRuling(ctx context.Context, repository, ruling string) ([]Task, error) {
	var out []Task
	for _, t := range s.tasks {
		if t.Repository == repository && t.ShipsRuling == ruling {
			out = append(out, t)
		}
	}
	slices.SortFunc(out, func(a, b Task) int { return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), strings.Compare(a.ID, b.ID)) })
	return out, nil
}

func (s *fakeStore) ReachedReview(ctx context.Context, id string) (bool, error) {
	return slices.ContainsFunc(s.events, func(e Event) bool {
		return e.TaskID == id && e.Kind == EventTaskStatus && e.Detail["status"] == "in-review"
	}), nil
}

func (s *fakeStore) SetQuestionInfo(ctx context.Context, taskID string, commentID int64, info string) error {
	for i := len(s.events) - 1; i >= 0; i-- {
		comment, _ := toInt(s.events[i].Detail["comment"])
		if e := s.events[i]; e.TaskID == taskID && e.Kind == EventQuestionAsked && int64(comment) == commentID {
			detail := maps.Clone(e.Detail)
			detail["info"] = info
			s.events[i].Detail = detail
			break
		}
	}
	return nil
}

func (s *fakeStore) AddAskLine(ctx context.Context, taskID, source, line string) error {
	for i := len(s.events) - 1; i >= 0; i-- {
		if e := s.events[i]; e.TaskID == taskID && e.Kind == EventQuestionAsked && e.Detail["source"] == source {
			if info, _ := e.Detail["info"].(string); !strings.Contains(info, line) {
				detail := maps.Clone(e.Detail)
				detail["info"] = info + "\n\n" + line
				s.events[i].Detail = detail
			}
			break
		}
	}
	return nil
}

func (s *fakeStore) SetAskInfo(ctx context.Context, taskID, source, info string) error {
	for i := len(s.events) - 1; i >= 0; i-- {
		if e := s.events[i]; e.TaskID == taskID && e.Kind == EventQuestionAsked && e.Detail["source"] == source {
			detail := maps.Clone(e.Detail)
			detail["info"] = info
			s.events[i].Detail = detail
			break
		}
	}
	return nil
}

func (s *fakeStore) SetQuestionProposal(ctx context.Context, taskID string, caseID int64, recommendation, by string, preselected map[string]any) error {
	for i := len(s.events) - 1; i >= 0; i-- {
		e := s.events[i]
		id, has := toInt(e.Detail["case_id"])
		if e.TaskID == taskID && e.Kind == EventQuestionAsked && has && int64(id) == caseID {
			detail := maps.Clone(e.Detail)
			detail["recommendation"], detail["recommended_by"], detail["preselected"] = recommendation, by, preselected
			s.events[i].Detail = detail
			break
		}
	}
	return nil
}

func (s *fakeStore) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *fakeStore) InsertIntakeEvent(ctx context.Context, e IntakeEvent) (int64, error) {
	if s.failIntakeEvent != nil {
		return 0, s.failIntakeEvent
	}
	for _, have := range s.intakeEvents {
		if (e.DeliveryID != "" && have.DeliveryID == e.DeliveryID) ||
			(e.CommentID != 0 && have.TaskID == e.TaskID && have.Kind == e.Kind && have.CommentID == e.CommentID) ||
			(e.Kind == IntakeHandover && have.TaskID == e.TaskID && have.Kind == IntakeHandover) {
			return 0, nil
		}
	}
	e.ID = s.nextIntakeID()
	if e.CreatedAt.IsZero() {
		e.CreatedAt = s.clock()
	}
	s.intakeEvents = append(s.intakeEvents, e)
	return e.ID, nil
}

func (s *fakeStore) DeleteIntakeEvent(ctx context.Context, id int64) error {
	s.intakeEvents = slices.DeleteFunc(s.intakeEvents, func(e IntakeEvent) bool { return e.ID == id })
	return nil
}

func (s *fakeStore) ConfirmFactoryClose(ctx context.Context, taskID string, issue int64) error {
	if !slices.ContainsFunc(s.intakeEvents, func(e IntakeEvent) bool {
		return e.TaskID == taskID && e.Kind == IntakeFactoryClosed && e.CommentID == issue
	}) {
		return nil
	}
	if s.confirmedCloses == nil {
		s.confirmedCloses = map[[2]any]bool{}
	}
	s.confirmedCloses[[2]any{taskID, issue}] = true
	// as the store's UPDATE does: every record of the issue, a forgotten one too
	for _, e := range s.intakeEvents {
		if e.TaskID == taskID && e.Kind == IntakeFactoryClosed && e.CommentID == issue {
			s.confirmedCloses[closeKey(e)] = true
		}
	}
	if t, ok := s.tasks[taskID]; ok && s.webhookOnClose && t.Kind == "human" && t.Status == "waiting-human" {
		return s.TransitionTask(ctx, taskID, []string{"waiting-human"}, "done")
	}
	return nil
}

// closeKey keys a close record's confirmation: by its task and issue, and
// by its own id once the record is off its issue (ReopenFreezeCard), so
// each such record of a task keeps its own.
func closeKey(e IntakeEvent) [2]any {
	if e.CommentID == 0 {
		return [2]any{e.TaskID, fmt.Sprintf("forgotten %d", e.ID)}
	}
	return [2]any{e.TaskID, e.CommentID}
}

func (s *fakeStore) UnconfirmedFactoryCloses(ctx context.Context, olderThan time.Duration, limit int) ([]IntakeEvent, error) {
	var out []IntakeEvent
	for _, e := range s.intakeEvents {
		if e.Kind == IntakeFactoryClosed && s.tasks[e.TaskID].Source != SourceFreezeCard && !s.confirmedCloses[closeKey(e)] &&
			(e.CommentID == 0 || s.clock().Sub(e.CreatedAt) > olderThan) && len(out) < limit {
			out = append(out, e)
		}
	}
	return out, nil
}

// UnconfirmedFreezeCloses lists the fake's closes of freeze cards that
// stand on their issues unconfirmed for olderThan, oldest first.
func (s *fakeStore) UnconfirmedFreezeCloses(ctx context.Context, olderThan time.Duration) ([]IntakeEvent, error) {
	var out []IntakeEvent
	for _, e := range s.intakeEvents {
		if e.Kind == IntakeFactoryClosed && e.CommentID != 0 && s.tasks[e.TaskID].Source == SourceFreezeCard &&
			!s.confirmedCloses[closeKey(e)] && s.clock().Sub(e.CreatedAt) > olderThan {
			out = append(out, e)
		}
	}
	return out, nil
}

func (s *fakeStore) ReleaseHandover(ctx context.Context, taskID string) error {
	s.intakeEvents = slices.DeleteFunc(s.intakeEvents, func(e IntakeEvent) bool {
		return e.TaskID == taskID && e.Kind == IntakeHandover
	})
	return nil
}

func (s *fakeStore) IntakeEvents(ctx context.Context, taskID string) ([]IntakeEvent, error) {
	var out []IntakeEvent
	for _, e := range s.intakeEvents {
		if e.TaskID == taskID {
			out = append(out, e)
		}
	}
	return out, nil
}

// AskAnchors reads the fake's cases, face steps and rows as PGStore does.
func (s *fakeStore) AskAnchors(ctx context.Context, taskID string) ([]AskAnchor, error) {
	cases, _ := s.CasesOf(ctx, taskID)
	var faces []CaseStep
	for _, c := range cases {
		for _, st := range s.caseSteps[c.ID] {
			if st.Rung == 3 && st.Actor == FactoryDecider {
				faces = append(faces, st)
			}
		}
	}
	newest := func(kind string, keep func(Event) bool) map[int64]Event {
		out := map[int64]Event{}
		for _, e := range s.events {
			if id, _ := toInt(e.Detail["case_id"]); e.TaskID == taskID && e.Kind == kind && id != 0 && keep(e) {
				out[int64(id)] = e
			}
		}
		return out
	}
	asks := newest(EventQuestionAsked, func(Event) bool { return true })
	withdrawn := newest(EventQuestionWithdrawn, func(e Event) bool { return withdrawalComment(e) != 0 })
	return askAnchorsOf(cases, faces, asksOf(asks), withdrawalsOf(withdrawn)), nil
}

func (s *fakeStore) TouchedByPerson(ctx context.Context, taskID string, bots ...string) (bool, error) {
	for _, e := range s.intakeEvents {
		if e.TaskID == taskID && e.Author != FactoryDecider && !slices.Contains(bots, e.Author) {
			return true, nil
		}
	}
	return slices.ContainsFunc(s.events, func(e Event) bool { return e.TaskID == taskID && e.Kind == EventQuestionAnswered }), nil
}

func (s *fakeStore) SetSignalled(ctx context.Context, id int64, signalled bool) (bool, error) {
	for i := range s.intakeEvents {
		if s.intakeEvents[i].ID == id {
			changed := s.intakeEvents[i].Signalled != signalled
			s.intakeEvents[i].Signalled = signalled
			return changed, nil
		}
	}
	return false, fmt.Errorf("intake event %d: no such row", id)
}

func (s *fakeStore) UnaddressedChangeRequests(ctx context.Context, taskID string) ([]IntakeEvent, error) {
	var latest time.Time
	for _, sess := range s.sessions {
		if sess.TaskID == taskID && sess.CreatedAt.After(latest) {
			latest = sess.CreatedAt
		}
	}
	var out []IntakeEvent
	for _, e := range s.intakeEvents {
		if e.TaskID == taskID && e.Signalled && slices.Contains(changeRequestKinds, e.Kind) && e.CreatedAt.After(latest) {
			out = append(out, e)
		}
	}
	return out, nil
}

func (s *fakeStore) CloseTask(ctx context.Context, id string, from []string, final, reason string) error {
	if err := s.TransitionTask(ctx, id, from, "closing"); err != nil {
		return err
	}
	t := s.tasks[id]
	t.ClosingFinal, t.ClosingReason = final, reason
	s.tasks[id] = t
	return nil
}

func (s *fakeStore) TransitionTask(ctx context.Context, id string, from []string, to string) error {
	if to == "closed" {
		return fmt.Errorf("task %s: a card ends closed through EndClosed, which stores why it closed", id)
	}
	return s.transition(id, from, to)
}

// EndClosed moves task id to closed as transition does and stores reason,
// as PGStore.EndClosed does.
func (s *fakeStore) EndClosed(ctx context.Context, id string, from []string, reason string) error {
	if err := s.transition(id, from, "closed"); err != nil {
		return err
	}
	t := s.tasks[id]
	t.ClosingReason = reason
	s.tasks[id] = t
	return nil
}

func (s *fakeStore) transition(id string, from []string, to string) error {
	t, ok := s.tasks[id]
	if !ok || !slices.Contains(from, t.Status) {
		return fmt.Errorf("task %s: %w (not in %v, cannot move to %s)", id, ErrNotFound, from, to)
	}
	t.Status = to
	if t.ResumedAt != nil {
		t.ResumedAt, t.QueueReason, t.QueueSince = nil, "", nil
	}
	if !Final(to) {
		delete(s.settled, id)
	}
	if Final(to) || to == "merged" {
		now := time.Now()
		if s.chainNow != nil {
			now = s.chainNow()
		}
		t.FinishedAt = &now
		if Final(to) {
			s.finished[id] = now
			if t.Hold != nil {
				s.events = append(s.events, Event{Kind: EventCardHoldEnded, TaskID: id, Repository: t.Repository, IssueNumber: t.IssueNumber,
					Actor: FactoryDecider, Via: ViaFactoryd, Detail: map[string]any{"reason": t.Hold.Reason, "card_status": to}})
			}
			t.Gate, t.GateSince, t.Hold = "", nil, nil
		}
	} else {
		t.FinishedAt = nil
		delete(s.finished, id)
	}
	s.tasks[id] = t
	return nil
}

func (s *fakeStore) MarkStarted(ctx context.Context, id string) error {
	t, ok := s.tasks[id]
	if !ok || !slices.Contains([]string{"queued", "waiting-deps", "running", "in-review", "waiting-human", "waiting-poster", "waiting-image"}, t.Status) {
		return fmt.Errorf("task %s: %w", id, ErrNotFound)
	}
	t.Status, t.ResumedAt, t.QueueReason, t.QueueSince = "running", nil, "", nil
	s.tasks[id] = t
	s.started[id] = true
	return nil
}

func (s *fakeStore) SetAdmitted(ctx context.Context, id string) error {
	t, ok := s.tasks[id]
	if !ok {
		return fmt.Errorf("task %s: %w", id, ErrNotFound)
	}
	if t.AdmittedAt == nil && t.Hold != nil {
		return errHeld
	}
	if t.AdmittedAt == nil {
		now := time.Now()
		t.AdmittedAt, t.QueueReason, t.QueueSince = &now, "", nil
		s.tasks[id] = t
	}
	return nil
}

// SetCardHold mirrors Postgres: a holdable card, one in waiting-deps only
// on a dependency that has not ended, takes the hold.
func (s *fakeStore) SetCardHold(ctx context.Context, id string, h CardHold) (bool, error) {
	t, ok := s.tasks[id]
	live := slices.ContainsFunc(s.deps[id], func(d string) bool { return !Final(s.tasks[d].Status) })
	if !ok || !t.Holdable() || t.Status == "waiting-deps" && !live {
		return false, nil
	}
	t.Hold = &h
	s.tasks[id] = t
	return true, nil
}

// EndCardHold mirrors Postgres: any hold that holds the card for release
// "", else only one whose release card is release.
func (s *fakeStore) EndCardHold(ctx context.Context, id, release string) (bool, error) {
	t, ok := s.tasks[id]
	if !ok || !t.Held() || release != "" && t.Hold.Release != release {
		return false, nil
	}
	t.Hold = nil
	s.tasks[id] = t
	return true, nil
}

// HeldOn mirrors Postgres: the cards a hold keeps until release, by id.
func (s *fakeStore) HeldOn(ctx context.Context, release string) ([]Task, error) {
	var out []Task
	for _, t := range s.tasks {
		if t.Held() && t.Hold.Release == release {
			out = append(out, t)
		}
	}
	slices.SortFunc(out, func(a, b Task) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

// SetQueueReason mirrors Postgres: a reason of a new kind restarts
// queue_since at now, the same one or the count's at new numbers keeps
// it, and an admitted card takes none.
func (s *fakeStore) SetQueueReason(ctx context.Context, id, reason string, now time.Time) error {
	t, ok := s.tasks[id]
	if !ok || t.AdmittedAt != nil || t.QueueReason == reason {
		return nil
	}
	if !strings.HasPrefix(t.QueueReason, WorkBoundReason) || !strings.HasPrefix(reason, WorkBoundReason) {
		t.QueueSince = &now
	}
	t.QueueReason = reason
	s.tasks[id] = t
	return nil
}

func (s *fakeStore) SetNodeWait(_ context.Context, id, reason string) error {
	t, ok := s.tasks[id]
	if !ok || t.QueueReason == reason || (reason != "" && t.Status != "running") || (reason == "" && !strings.HasPrefix(t.QueueReason, NodeWaitReason)) {
		return nil
	}
	t.QueueReason = reason
	s.tasks[id] = t
	return nil
}

// SetResumeWait mirrors Postgres: a parked card goes queued with its
// resumption's first time kept.
func (s *fakeStore) SetResumeWait(ctx context.Context, id, reason string, now time.Time) (bool, error) {
	t, ok := s.tasks[id]
	if !ok {
		return false, nil
	}
	parked := slices.Contains([]string{"waiting-deps", "in-review", "waiting-human", "waiting-poster", "waiting-image"}, t.Status)
	if !parked && !(t.Status == "queued" && t.ResumedAt != nil) && !(t.Status == "running" && t.Hold != nil) {
		return false, nil
	}
	if t.ResumedAt == nil {
		t.ResumedAt = &now
	}
	t.QueueSince = t.ResumedAt
	t.Status, t.QueueReason = "queued", reason
	s.tasks[id] = t
	return true, nil
}

func (s *fakeStore) ResumeWaiters(ctx context.Context, repository string) ([]Task, error) {
	var out []Task
	for _, t := range s.tasks {
		if (repository == "" || t.Repository == repository) && t.Kind == "agent" && !t.Unbound() && t.Status == "queued" && t.ResumedAt != nil {
			out = append(out, t)
		}
	}
	slices.SortFunc(out, func(a, b Task) int { return cmp.Or(a.ResumedAt.Compare(*b.ResumedAt), strings.Compare(a.ID, b.ID)) })
	return out, nil
}

func (s *fakeStore) CountAdmitted(ctx context.Context, repository string) (int, error) {
	n := 0
	for _, t := range s.tasks {
		if (repository == "" || t.Repository == repository) && t.Kind == "agent" && HoldsSlot(t) {
			n++
		}
	}
	return n, nil
}

func (s *fakeStore) PassedOver(ctx context.Context, t Task, since time.Time) (int64, error) {
	var issue int64
	var first time.Time
	for _, u := range s.tasks {
		if u.Repository != t.Repository || u.ID == t.ID || u.Kind != "agent" || u.TakesNoSlot() || u.AdmittedAt == nil {
			continue
		}
		later := u.CreatedAt.After(t.CreatedAt) || u.CreatedAt.Equal(t.CreatedAt) && (u.IssueNumber > t.IssueNumber || u.IssueNumber == t.IssueNumber && u.ID > t.ID)
		if u.AdmittedAt.After(since) && (t.ResumedAt != nil || later) && (first.IsZero() || u.AdmittedAt.Before(first)) {
			issue, first = u.IssueNumber, *u.AdmittedAt
		}
	}
	return issue, nil
}

func (s *fakeStore) SlotHolders(ctx context.Context) ([]Task, error) {
	var out []Task
	for _, t := range s.tasks {
		if HoldsSlot(t) {
			out = append(out, t)
		}
	}
	return out, nil
}

func (s *fakeStore) CountQueue(ctx context.Context, repository string) (int, error) {
	n := 0
	for _, t := range s.tasks {
		if t.Repository == repository && t.Kind == "agent" && !t.Unbound() && t.Status == "queued" && t.AdmittedAt == nil {
			n++
		}
	}
	return n, nil
}

// factorydFinal is Final for the fake, which cannot import its own
// package's helper by name.
func factorydFinal(status string) bool {
	switch status {
	case "done", "failed", "closed":
		return true
	}
	return false
}

func (s *fakeStore) ListQueuedByRepository(ctx context.Context, repository string) ([]Task, error) {
	var out []Task
	for _, t := range s.tasks {
		if t.Repository == repository && t.Kind == "agent" && !t.Unbound() && t.Status == "queued" && t.IssueNumber > 0 && t.ResumedAt == nil {
			out = append(out, t)
		}
	}
	slices.SortFunc(out, func(a, b Task) int {
		if !a.CreatedAt.Equal(b.CreatedAt) {
			return a.CreatedAt.Compare(b.CreatedAt)
		}
		// same second: the issue number is the filing sequence, as the
		// SQL's ORDER BY
		if a.IssueNumber != b.IssueNumber {
			return cmp.Compare(a.IssueNumber, b.IssueNumber)
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out, nil
}

func (s *fakeStore) SetTaskPR(ctx context.Context, id string, number int64) error {
	t, ok := s.tasks[id]
	if !ok {
		return fmt.Errorf("task %s: %w", id, ErrNotFound)
	}
	t.PRNumber = number
	s.tasks[id] = t
	return nil
}

func (s *fakeStore) SetAgentSummary(ctx context.Context, id, summary string) error {
	t, ok := s.tasks[id]
	if !ok {
		return fmt.Errorf("task %s: %w", id, ErrNotFound)
	}
	t.AgentSummary = summary
	s.tasks[id] = t
	return nil
}

func (s *fakeStore) SetAgentRepro(ctx context.Context, id string, repro answers.ReproAnswer) error {
	t, ok := s.tasks[id]
	if !ok {
		return fmt.Errorf("task %s: %w", id, ErrNotFound)
	}
	t.AgentRepro = repro
	s.tasks[id] = t
	return nil
}

// CreateHumanCard files card t and its ask as PGStore.CreateHumanCard does,
// all or nothing: a failed row or a failed ask leaves no card.
func (s *fakeStore) CreateHumanCard(ctx context.Context, t Task, ask HumanAsk) (Task, bool, error) {
	t.Kind, t.Status = "human", HumanCardStatus(t.Source)
	if have, ok := s.tasks[t.ID]; ok {
		if have.Kind != "agent" || have.Status != "queued" {
			return have, false, nil
		}
		moved := have
		moved.Kind, moved.Status, moved.Gate, moved.GateSince, moved.Track, moved.Process, moved.Hold = "human", t.Status, "", nil, "", "", nil
		s.tasks[t.ID] = moved
		if _, err := s.Record(ctx, ask.Event(t)); err != nil {
			s.tasks[t.ID] = have
			return Task{}, false, err
		}
		return t, true, nil
	}
	if t.Source == SourcePlan {
		for _, have := range s.tasks {
			if have.Parent == t.Parent && have.Source == SourcePlan && have.PlanKey == t.PlanKey {
				return have, false, nil
			}
		}
	}
	if err := s.CreateTask(ctx, t); err != nil {
		return Task{}, false, err
	}
	if _, err := s.Record(ctx, ask.Event(t)); err != nil {
		delete(s.tasks, t.ID)
		return Task{}, false, err
	}
	return s.tasks[t.ID], true, nil
}

func (s *fakeStore) SwitchToPlan(ctx context.Context, id string, capabilities []string) (bool, error) {
	t, ok := s.tasks[id]
	if !ok || t.Track != policy.TrackDirect || t.Source == SourcePlan || t.PlanKey != "" || t.MergeCommit != "" || !slices.Contains(switchableStatuses, t.Status) {
		return false, nil
	}
	t.Track, t.RequiredCapabilities, t.PRNumber = policy.TrackPlan, capabilities, 0
	s.tasks[id] = t
	return true, nil
}

// ProjectMonthSpend is the month's spend a test set for repository.
func (s *fakeStore) ProjectMonthSpend(ctx context.Context, repository string, at time.Time) (ProjectSpend, error) {
	return ProjectSpend{EUR: s.projectSpend[repository], Reset: s.projectReset[repository]}, nil
}

// NewestCapReset is the newest of the test's resets of cap and repository
// in the cap's UTC period of at.
func (s *fakeStore) NewestCapReset(ctx context.Context, cap, repository string, at time.Time) (*policy.CapReset, error) {
	if s.capResetErr != nil {
		return nil, s.capResetErr
	}
	y, m, d := at.UTC().Date()
	start := time.Date(y, m, 1, 0, 0, 0, 0, time.UTC)
	if cap == policy.CapDay {
		start = time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	}
	var newest *policy.CapReset
	for _, r := range s.capResets {
		if r.Cap == cap && r.Repository == repository && !r.At.Before(start) && (newest == nil || r.At.After(newest.At)) {
			newest = &r
		}
	}
	return newest, nil
}

// testSeeded are the seeded tokens a test's Forgejo holds.
var testSeeded = map[string]string{policy.SecretCIRegistrar: "registrar-tok", policy.SecretMerge: "merge-tok", policy.SecretConfig: "config-tok",
	policy.SecretGate: "gate-tok", policy.SecretChat: "chat-tok"}

// seedProject is repository as the code repository's project: seed, agents
// coder, the registrar token reading and running its Actions, the merge
// token merging, the gate token approving the merge gate's merges, the
// chat token the project agent's own turns.
func seedProject(repository string) Project {
	return Project{Name: strings.ReplaceAll(repository, "/", "-"), Repository: repository, MergeRule: "human", Objects: "seed", Agents: "coder",
		File: true, Tokens: policy.SeedTokens{Read: policy.SecretCIRegistrar, Actions: policy.SecretCIRegistrar, Merge: policy.SecretMerge, Gate: policy.SecretGate,
			Chat: policy.SecretChat},
		Process: "maintenance", Tracks: maintenanceTracks}
}

// ProjectByRepository: with no projects set, every repository is a seed
// project agents work on, as the code repository is.
func (s *fakeStore) ProjectByRepository(ctx context.Context, repository string) (Project, bool, error) {
	if s.projectReadFails > 0 {
		s.projectReadFails--
		return Project{}, false, errors.New("the database is gone")
	}
	if s.projects == nil {
		return seedProject(repository), true, nil
	}
	for _, p := range s.projects {
		if p.Repository == repository {
			return p, true, nil
		}
	}
	return Project{}, false, nil
}

func (s *fakeStore) ResetTaskUsage(ctx context.Context, id string) error {
	t, ok := s.tasks[id]
	if !ok {
		return fmt.Errorf("task %s: %w", id, ErrNotFound)
	}
	t.Usage = TaskUsage{}
	s.tasks[id] = t
	return nil
}

// SetTaskUsage keeps the console's raises and the proof lines, as the
// store does.
func (s *fakeStore) SetTaskUsage(ctx context.Context, id string, u TaskUsage) error {
	t, ok := s.tasks[id]
	if !ok {
		return fmt.Errorf("task %s: %w", id, ErrNotFound)
	}
	u.RaisedSessions, u.RaisedTime, u.ProofLines = t.Usage.RaisedSessions, t.Usage.RaisedTime, t.Usage.ProofLines
	t.Usage = u
	s.tasks[id] = t
	return nil
}

func (s *fakeStore) SetTaskProofLines(ctx context.Context, id string, lines int) error {
	t, ok := s.tasks[id]
	if !ok {
		return fmt.Errorf("task %s: %w", id, ErrNotFound)
	}
	t.Usage.ProofLines = lines
	s.tasks[id] = t
	return nil
}

func (s *fakeStore) SetTaskSizeBudget(ctx context.Context, id, size string, heldCents int64, eur float64) error {
	if s.sizeFails > 0 {
		s.sizeFails--
		return errors.New("the database is down")
	}
	t, ok := s.tasks[id]
	if !ok {
		return fmt.Errorf("task %s: %w", id, ErrNotFound)
	}
	if t.Size == size {
		return nil
	}
	t.Size = size
	from := t.BudgetEUR
	if Cents(t.BudgetEUR) == heldCents {
		t.BudgetEUR = eur
	}
	s.tasks[id] = t
	if Cents(t.BudgetEUR) == Cents(from) {
		return nil
	}
	_, err := s.Record(ctx, Event{Repository: t.Repository, TaskID: id, IssueNumber: t.IssueNumber, Kind: EventCardFunded, Actor: FactoryDecider, Via: ViaFactoryd,
		Detail: map[string]any{"size": size, "from_eur": from, "to_eur": t.BudgetEUR, "amount_eur": float64(Cents(t.BudgetEUR)-Cents(from)) / 100, "by": sizeGateBy}})
	return err
}

func (s *fakeStore) DeliverySeen(ctx context.Context, id string) (bool, error) {
	return s.deliveries[id], nil
}

func (s *fakeStore) RecordDelivery(ctx context.Context, id string) error {
	if s.deliveries == nil {
		s.deliveries = map[string]bool{}
	}
	s.deliveries[id] = true
	return nil
}

// Record is the Timeline's sink: rows land newest last, as the webhook's
// doc_written rows are read back. A row whose identity another row
// already holds drops, as Postgres's unique indexes drop it — a row with
// an identity lands once, whichever retry writes it. recordFails fails
// that many Record calls by event kind, to test the callers that carry
// the error.
func (s *fakeStore) Record(ctx context.Context, e Event) (int64, error) {
	if n := s.recordFails[e.Kind]; n > 0 {
		s.recordFails[e.Kind] = n - 1
		return 0, fmt.Errorf("record %s: the store is down", e.Kind)
	}
	if e.IdentityKey != "" && slices.ContainsFunc(s.events, func(have Event) bool { return have.IdentityKey == e.IdentityKey }) {
		return 0, nil
	}
	if t, ok := s.tasks[e.TaskID]; ok && e.Kind == EventQuestionAsked {
		if id, _ := toInt(e.Detail["case_id"]); id == 0 {
			if _, err := CaseFromAsk(t, e, ""); err != nil {
				return 0, err
			}
		}
	}
	s.events = append(s.events, e)
	if e.Kind == EventQuestionAsked {
		id, _ := toInt(e.Detail["case_id"])
		if id == 0 {
			// a case the ask opens climbs to its face, unless the ask
			// reaches the human at its opening
			if c, opened := s.askOpensCase(e); opened && asksAtOnce(e, c.Kind) {
				id = int(c.ID)
				if e.Via == ViaChat {
					recommendation, _ := e.Detail["recommendation"].(string)
					why, _ := e.Detail["why"].(string)
					if _, err := s.AppendCaseStep(ctx, CaseStep{CaseID: c.ID, Rung: 2, Actor: ChatUser, Outcome: StepHandedUp, Grounds: recommendation, Found: why}); err != nil {
						return 0, err
					}
				}
			}
		}
		if id != 0 {
			if err := s.faced(int64(id), e); err != nil {
				s.events = s.events[:len(s.events)-1]
				return 0, err
			}
		}
	}
	if e.Kind == EventQuestionWithdrawn {
		// the events writer ends the case the row names, else the card's newest ask
		reason, _ := e.Detail["reason"].(string)
		id, _ := toInt(e.Detail["case_id"])
		if c, err := s.CaseByID(ctx, int64(id)); id != 0 && err == nil && c.TaskID == e.TaskID {
			_ = s.WithdrawCase(ctx, c.ID, reason)
		} else if c, _ := s.NewestAskCase(ctx, e.TaskID); id == 0 && c.ID != 0 {
			_ = s.WithdrawCase(ctx, c.ID, reason)
		}
	}
	if _, ok := s.closed[e.TaskID]; e.Kind == EventPlanClosed && !ok {
		s.closed[e.TaskID] = cmp.Or(e.At, time.Now())
		// the close ends the plan's held ask, as endHoldCase does
		for _, c := range s.cases {
			if c.TaskID == e.TaskID && c.Kind == CasePlanHeld && (c.Status == CaseOpen || c.Status == CaseAtHuman) {
				words, _ := e.Detail["words"].(string)
				if e.Actor == FactoryDecider {
					_ = s.WithdrawCase(ctx, c.ID, HeldPlanSettled)
				} else {
					_ = s.ResolveCase(ctx, c.ID, CaseResolution{By: e.Actor, Action: AnswerDropAndEnd, Reason: words}, nil, nil, nil)
				}
			}
		}
	}
	return int64(len(s.events)), nil
}

// askOpensCase opens the case ask row e goes to when it names none, as the
// events writer does, stamps the row with it and answers it and whether it
// opened it; the zero Case when the card is unknown or the ask has no words.
func (s *fakeStore) askOpensCase(e Event) (Case, bool) {
	t, ok := s.tasks[e.TaskID]
	if !ok {
		return Case{}, false
	}
	c, err := CaseFromAsk(t, e, "")
	if err != nil {
		return Case{}, false
	}
	got, opened, _ := s.OpenCase(context.Background(), c)
	last := &s.events[len(s.events)-1]
	last.Detail = maps.Clone(last.Detail)
	if last.Detail == nil {
		last.Detail = map[string]any{}
	}
	last.Detail["case_id"] = got.ID
	return got, opened
}

// faced is the events writer's face of ask row e on its case: the case at
// the human through the door with the face's comment, and the face step
// that carries it.
func (s *fakeStore) faced(caseID int64, e Event) error {
	i := slices.IndexFunc(s.cases, func(c Case) bool {
		return c.ID == caseID && c.TaskID == e.TaskID && (c.Status == CaseOpen || c.Status == CaseAtHuman)
	})
	if i < 0 {
		return nil
	}
	if err := s.ToHuman(context.Background(), caseID); err != nil {
		return err
	}
	comment, _ := toInt(e.Detail["comment"])
	if comment != 0 {
		s.cases[i].CommentID = int64(comment)
	}
	if s.caseSteps == nil {
		s.caseSteps = map[int64][]CaseStep{}
	}
	s.caseSteps[caseID] = append(s.caseSteps[caseID], CaseStep{ID: int64(len(s.caseSteps[caseID]) + 1), CaseID: caseID, Rung: 3, Actor: FactoryDecider,
		StartedAt: cmp.Or(e.At, time.Now()), CommentID: int64(comment), Outcome: StepHandedUp})
	return nil
}

func (s *fakeStore) PruneDeliveries(ctx context.Context, age time.Duration) error {
	s.pruned = append(s.pruned, age)
	return nil
}

func (s *fakeStore) ListTasksByStatus(ctx context.Context, status string) ([]Task, error) {
	var tasks []Task
	for _, t := range s.tasks {
		if t.Status == status {
			tasks = append(tasks, t)
		}
	}
	sort.Slice(tasks, func(i, j int) bool {
		if tasks[i].Priority != tasks[j].Priority {
			return tasks[i].Priority > tasks[j].Priority
		}
		return tasks[i].ID < tasks[j].ID
	})
	return tasks, nil
}

// FreezeCards lists the fake's freeze cards in status, in id order.
func (s *fakeStore) FreezeCards(ctx context.Context, status string) ([]Task, error) {
	if s.failFreezeCards != nil {
		return nil, s.failFreezeCards
	}
	var out []Task
	for _, id := range slices.Sorted(maps.Keys(s.tasks)) {
		if t := s.tasks[id]; t.Source == SourceFreezeCard && t.Status == status {
			out = append(out, t)
		}
	}
	return out, nil
}

// EndFreezeCard ends the fake's waiting freeze card t as the store's
// transaction does: all of it, or nothing and false when the row no longer
// waits or a close record stands on the issue.
func (s *fakeStore) EndFreezeCard(ctx context.Context, t Task, face, comment string, said Moments) (bool, error) {
	c, ok := s.tasks[t.ID]
	if !ok || c.Status != "waiting-human" || c.Source != SourceFreezeCard {
		return false, nil
	}
	if comment != "" {
		if slices.ContainsFunc(s.intakeEvents, func(e IntakeEvent) bool {
			return e.TaskID == t.ID && e.Kind == IntakeFactoryClosed && e.CommentID == t.IssueNumber
		}) {
			return false, nil
		}
		s.intakeEvents = append(s.intakeEvents, IntakeEvent{ID: s.nextIntakeID(), TaskID: t.ID, Kind: IntakeFactoryClosed,
			Author: FactoryDecider, CommentID: t.IssueNumber, Body: comment, CreatedAt: s.clock()})
	}
	if face != "" {
		c.Objective, c.Moments = face, said.In(face)
		s.tasks[t.ID] = c
	}
	if err := s.TransitionTask(ctx, t.ID, []string{"waiting-human"}, "done"); err != nil {
		return false, err
	}
	return true, s.SettleFreezeReopen(ctx, t.ID, t.IssueNumber)
}

// ReopenFreezeCard opens the fake's done freeze card t again as the
// store's transaction does: the row, its face, the close's record off the
// issue and confirmed, and the owed reopen, which carries the comment of a
// close that was not confirmed. The card's ask is recorded with it: an
// ask the store refuses leaves the card done under its old face.
func (s *fakeStore) ReopenFreezeCard(ctx context.Context, t Task, face, comment string, ask HumanAsk) (string, error) {
	was, ok := s.tasks[t.ID]
	if !ok || was.Status != "done" || was.Source != SourceFreezeCard {
		return "", fmt.Errorf("freeze card %s: %w (not done, cannot open again)", t.ID, ErrNotFound)
	}
	c := was
	c.Objective = face
	s.tasks[t.ID] = c
	if err := s.TransitionTask(ctx, t.ID, []string{"done"}, "waiting-human"); err != nil {
		s.tasks[t.ID] = was
		return "", err
	}
	if _, err := s.Record(ctx, ask.Event(t)); err != nil {
		s.tasks[t.ID] = was
		return "", err
	}
	if s.confirmedCloses == nil {
		s.confirmedCloses = map[[2]any]bool{}
	}
	for i, e := range s.intakeEvents {
		if e.TaskID == t.ID && e.Kind == IntakeFactoryClosed && e.CommentID == t.IssueNumber {
			if !s.confirmedCloses[closeKey(e)] && e.Body != "" {
				comment = e.Body + freezeOwedSplit + comment
			}
			delete(s.confirmedCloses, closeKey(e))
			s.intakeEvents[i].CommentID = 0
			s.confirmedCloses[closeKey(s.intakeEvents[i])] = true
		}
	}
	if err := s.SettleFreezeReopen(ctx, t.ID, t.IssueNumber); err != nil {
		return "", err
	}
	s.intakeEvents = append(s.intakeEvents, IntakeEvent{ID: s.nextIntakeID(), TaskID: t.ID, Kind: IntakeFactoryReopened,
		Author: FactoryDecider, CommentID: t.IssueNumber, Body: comment, CreatedAt: s.clock()})
	return comment, nil
}

// FaceFreezeCard writes face on the fake's freeze card and info on its
// newest ask, as the store's transaction does.
func (s *fakeStore) FaceFreezeCard(ctx context.Context, taskID, face, info string, said Moments) error {
	c := s.tasks[taskID]
	if c.Source != SourceFreezeCard {
		return fmt.Errorf("freeze card %s: %w", taskID, ErrNotFound)
	}
	c.Objective, c.Moments = face, said.In(face)
	s.tasks[taskID] = c
	return s.SetAskInfo(ctx, taskID, SourceFreezeCard, info)
}

// AskFreezeCard writes face on the fake's freeze card t and records ask,
// as the store's transaction does: an ask the store refuses leaves the
// face as it was.
func (s *fakeStore) AskFreezeCard(ctx context.Context, t Task, face string, ask HumanAsk) error {
	was, ok := s.tasks[t.ID]
	if !ok || was.Source != SourceFreezeCard {
		return fmt.Errorf("freeze card %s: %w", t.ID, ErrNotFound)
	}
	c := was
	c.Objective, c.Moments = face, ask.Q.Moments.In(face)
	s.tasks[t.ID] = c
	if _, err := s.Record(ctx, ask.Event(t)); err != nil {
		s.tasks[t.ID] = was
		return err
	}
	return nil
}

// OwedFreezeReopens lists the fake's owed reopens, oldest first.
func (s *fakeStore) OwedFreezeReopens(ctx context.Context) ([]IntakeEvent, error) {
	var out []IntakeEvent
	for _, e := range s.intakeEvents {
		if e.Kind == IntakeFactoryReopened {
			out = append(out, e)
		}
	}
	return out, nil
}

// nextIntakeID is an id above every intake event the fake holds, so a
// deleted row frees no id of a row that stands.
func (s *fakeStore) nextIntakeID() int64 {
	var newest int64
	for _, e := range s.intakeEvents {
		newest = max(newest, e.ID)
	}
	return newest + 1
}

// SettleFreezeReopen deletes the fake's owed reopen of task taskID's issue.
func (s *fakeStore) SettleFreezeReopen(ctx context.Context, taskID string, issue int64) error {
	s.intakeEvents = slices.DeleteFunc(s.intakeEvents, func(e IntakeEvent) bool {
		return e.TaskID == taskID && e.Kind == IntakeFactoryReopened && e.CommentID == issue
	})
	return nil
}

// TasksByParent is the tasks whose parent is task id, in any status.
func (s *fakeStore) TasksByParent(ctx context.Context, id string) ([]Task, error) {
	var out []Task
	for _, t := range s.tasks {
		if t.Parent == id {
			out = append(out, t)
		}
	}
	return out, nil
}

// TaskEvents is task id's events newest first, at most limit.
func (s *fakeStore) TaskEvents(ctx context.Context, id string, limit int) ([]Event, error) {
	var out []Event
	for i := len(s.events) - 1; i >= 0 && len(out) < limit; i-- {
		if s.events[i].TaskID == id {
			out = append(out, s.events[i])
		}
	}
	return out, nil
}

// TaskEventsOfKind is task id's events of kind newest first, at most limit.
func (s *fakeStore) TaskEventsOfKind(ctx context.Context, id, kind string, limit int) ([]Event, error) {
	var out []Event
	for i := len(s.events) - 1; i >= 0 && len(out) < limit; i-- {
		if s.events[i].TaskID == id && s.events[i].Kind == kind {
			out = append(out, s.events[i])
		}
	}
	return out, nil
}

// NewestTaskEvents is the newest event of each of tasks, newest row last.
func (s *fakeStore) NewestTaskEvents(ctx context.Context, tasks []string) (map[string]Event, error) {
	set := map[string]bool{}
	for _, t := range tasks {
		set[t] = true
	}
	out := map[string]Event{}
	for i := len(s.events) - 1; i >= 0; i-- {
		e := s.events[i]
		if e.TaskID != "" && set[e.TaskID] {
			if _, ok := out[e.TaskID]; !ok {
				out[e.TaskID] = e
			}
		}
	}
	return out, nil
}

func (s *fakeStore) RecentlyFinishedTasks(ctx context.Context, within time.Duration) ([]string, error) {
	var ids []string
	for id, at := range s.finished {
		if st := s.tasks[id].Status; (st == "done" || st == "failed") && time.Since(at) < within {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids, nil
}

func (s *fakeStore) SettleSpend(ctx context.Context, id string, reported float64) (bool, error) {
	t, ok := s.tasks[id]
	if !ok {
		return false, fmt.Errorf("task %s: not found", id)
	}
	changed := reported > t.SpentEUR
	t.SpentEUR = max(t.SpentEUR, reported)
	s.tasks[id] = t
	return changed, nil
}

func (s *fakeStore) UnsettledTasks(ctx context.Context, olderThan time.Duration) ([]string, error) {
	var ids []string
	for id, at := range s.finished {
		if st := s.tasks[id].Status; (st == "done" || st == "failed") && time.Since(at) >= olderThan && !s.settled[id] {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids, nil
}

func (s *fakeStore) SettleSpendFinal(ctx context.Context, id string, reported float64) (bool, error) {
	t, ok := s.tasks[id]
	if !ok || s.settled[id] {
		return false, fmt.Errorf("task %s: not found", id)
	}
	changed := reported != t.SpentEUR
	t.SpentEUR = reported
	s.tasks[id] = t
	s.settled[id] = true
	return changed, nil
}

func (s *fakeStore) InsertSession(ctx context.Context, sess Session) error {
	s.sessions[sess.ID] = sess
	if t, ok := s.tasks[sess.TaskID]; ok {
		t.ModelAlias, t.AgentRepro = sess.Model, answers.ReproAnswer{}
		s.tasks[sess.TaskID] = t
	}
	return nil
}

func (s *fakeStore) Session(ctx context.Context, id string) (Session, bool, error) {
	sess, ok := s.sessions[id]
	return sess, ok, nil
}

func (s *fakeStore) RecentSessions(ctx context.Context, taskID string, before time.Time, n int) ([]Session, error) {
	var out []Session
	for _, sess := range s.sessions {
		if sess.TaskID == taskID && sess.CreatedAt.Before(before) {
			out = append(out, sess)
		}
	}
	slices.SortFunc(out, func(a, b Session) int { return b.CreatedAt.Compare(a.CreatedAt) })
	return out[:min(n, len(out))], nil
}

func (s *fakeStore) UpdateSession(ctx context.Context, id string, findings []string, restartState []byte) error {
	sess, ok := s.sessions[id]
	if !ok {
		return nil
	}
	sess.Findings = findings
	sess.RestartState = restartState
	s.sessions[id] = sess
	return nil
}

var _ Store = (*fakeStore)(nil)

// OpenCase opens c as PGStore.OpenCase does: unless a live case of its
// task, kind and key exists, which it answers with false, it inserts c
// with the next id, open when it names no status, owned by rung 0 when
// open and by rung 3 at the human, due at its own wake.
func (s *fakeStore) OpenCase(ctx context.Context, c Case) (Case, bool, error) {
	if c.Status = cmp.Or(c.Status, CaseOpen); c.Status != CaseOpen {
		return Case{}, false, errOpenOnly
	}
	live := func(o Case) bool { return o.Status == CaseOpen || o.Status == CaseAtHuman }
	if i := slices.IndexFunc(s.cases, func(o Case) bool {
		return o.TaskID == c.TaskID && o.Kind == c.Kind && o.StateKey == c.StateKey && live(o)
	}); i >= 0 {
		return s.cases[i], false, nil
	}
	for _, o := range s.cases {
		c.ID = max(c.ID, o.ID)
	}
	c.ID++
	c.OwnerRung, c.WakeOn = 0, []string{}
	s.cases = append(s.cases, c)
	return c, true, nil
}

// AppendCaseStep appends st as PGStore.AppendCaseStep does: started now,
// in progress when it names no outcome, its id the next over every case's
// steps.
func (s *fakeStore) AppendCaseStep(ctx context.Context, st CaseStep) (int64, error) {
	if s.caseSteps == nil {
		s.caseSteps = map[int64][]CaseStep{}
	}
	st.ID = 0
	for _, steps := range s.caseSteps {
		for _, o := range steps {
			st.ID = max(st.ID, o.ID)
		}
	}
	st.ID++
	st.StartedAt, st.Outcome = time.Now(), cmp.Or(st.Outcome, StepInProgress)
	s.caseSteps[st.CaseID] = append(s.caseSteps[st.CaseID], st)
	return st.ID, nil
}

func (s *fakeStore) EndCaseStep(ctx context.Context, st CaseStep) error {
	for id, steps := range s.caseSteps {
		for i, o := range steps {
			if o.ID == st.ID && o.Outcome == StepInProgress {
				o.Outcome, o.Found, o.Did, o.Decision, o.Grounds, o.Read, o.CostEUR = st.Outcome, st.Found, st.Did, st.Decision, st.Grounds, st.Read, st.CostEUR
				s.caseSteps[id][i] = o
				return nil
			}
		}
	}
	return nil
}

func (s *fakeStore) EnsureChatTask(_ context.Context, name, repository string, budget float64, at time.Time) (Task, error) {
	if s.chatErr != nil {
		return Task{}, s.chatErr
	}
	return Task{ID: ChatTaskID(name, at), Kind: KindChat, Repository: repository, BudgetEUR: budget, SpentEUR: s.chatSpent}, nil
}

// ToHuman moves live case id to the human as PGStore.ToHuman does: through
// the door, owned by rung 3 with no wake.
func (s *fakeStore) ToHuman(ctx context.Context, id int64) error {
	i := slices.IndexFunc(s.cases, func(c Case) bool { return c.ID == id && (c.Status == CaseOpen || c.Status == CaseAtHuman) })
	if i < 0 {
		return fmt.Errorf("live case %d: %w", id, ErrNotFound)
	}
	if s.cases[i].Status == CaseAtHuman {
		return nil
	}
	if err := doorRefusal(s.cases[i], climbed(s.caseSteps[id])); err != nil {
		return err
	}
	s.cases[i].Status, s.cases[i].OwnerRung, s.cases[i].NextWakeAt = CaseAtHuman, 3, nil
	return nil
}

func (s *fakeStore) SetCaseFact(ctx context.Context, id int64, key, value string) error {
	i := slices.IndexFunc(s.cases, func(c Case) bool { return c.ID == id && (c.Status == CaseOpen || c.Status == CaseAtHuman) })
	if i < 0 {
		return fmt.Errorf("live case %d: %w", id, ErrNotFound)
	}
	facts := maps.Clone(s.cases[i].Facts)
	if facts == nil {
		facts = map[string]any{}
	}
	if value == "" {
		delete(facts, key)
	} else {
		facts[key] = value
	}
	s.cases[i].Facts = facts
	return nil
}

func (s *fakeStore) SetCaseFacts(ctx context.Context, id int64, facts map[string]any) error {
	if s.caseFactsFails > 0 {
		s.caseFactsFails--
		return errors.New("the store is away")
	}
	i := slices.IndexFunc(s.cases, func(c Case) bool { return c.ID == id && (c.Status == CaseOpen || c.Status == CaseAtHuman) })
	if i < 0 {
		return fmt.Errorf("live case %d: %w", id, ErrNotFound)
	}
	merged := maps.Clone(s.cases[i].Facts)
	if merged == nil {
		merged = map[string]any{}
	}
	maps.Copy(merged, facts)
	s.cases[i].Facts = merged
	return nil
}

// SetCaseWake sets live case id's wake as PGStore.SetCaseWake does; a
// rung other than 0 to 3 is refused, as the column's check refuses it.
func (s *fakeStore) SetCaseWake(ctx context.Context, id int64, rung int, on []string, at *time.Time) error {
	if rung < 0 || rung > 3 {
		return fmt.Errorf("case %d: owner rung %d is not 0 to 3", id, rung)
	}
	i := slices.IndexFunc(s.cases, func(c Case) bool { return c.ID == id && (c.Status == CaseOpen || c.Status == CaseAtHuman) })
	if i < 0 {
		return fmt.Errorf("live case %d: %w", id, ErrNotFound)
	}
	s.cases[i].OwnerRung, s.cases[i].WakeOn, s.cases[i].NextWakeAt = rung, nonNil(on), at
	return nil
}

// StartRungStep sets the wake of st's open case to st.DueAt, owned by st's
// rung, and appends st, as PGStore.StartRungStep does in one transaction; a
// case at the human keeps rung 3 and no wake.
func (s *fakeStore) StartRungStep(ctx context.Context, st CaseStep) (int64, error) {
	if c, err := s.CaseByID(ctx, st.CaseID); err == nil && c.Status == CaseAtHuman {
		return s.AppendCaseStep(ctx, st)
	}
	if err := s.SetCaseWake(ctx, st.CaseID, st.Rung, nil, st.DueAt); err != nil {
		return 0, err
	}
	return s.AppendCaseStep(ctx, st)
}

// PendingCaseSignals answers the signals a test put in pending.
func (s *fakeStore) PendingCaseSignals(context.Context, time.Time, int) ([]PendingSignal, error) {
	return slices.Clone(s.pending), nil
}

// SettleCaseSignal ends a pending signal when done, else counts its failure.
func (s *fakeStore) SettleCaseSignal(_ context.Context, caseID int64, name string, done bool) error {
	i := slices.IndexFunc(s.pending, func(p PendingSignal) bool { return p.CaseID == caseID && p.Name == name })
	switch {
	case i < 0:
	case done:
		s.pending = slices.Delete(s.pending, i, i+1)
	default:
		s.pending[i].Tries++
	}
	return nil
}

// DueCases are the live cases whose wake is at or before now, the oldest
// wake first, at most limit, as PGStore.DueCases reads them.
func (s *fakeStore) DueCases(ctx context.Context, now time.Time, limit int) ([]Case, error) {
	var out []Case
	for _, c := range s.cases {
		if (c.Status == CaseOpen || c.Status == CaseAtHuman) && c.NextWakeAt != nil && !c.NextWakeAt.After(now) {
			out = append(out, c)
		}
	}
	slices.SortFunc(out, func(a, b Case) int { return cmp.Or(a.NextWakeAt.Compare(*b.NextWakeAt), cmp.Compare(a.ID, b.ID)) })
	return out[:min(limit, len(out))], nil
}

// ExpireSteps hands up the in-progress steps due before now as
// PGStore.ExpireSteps does, oldest first.
func (s *fakeStore) ExpireSteps(ctx context.Context, now time.Time) ([]CaseStep, error) {
	var out []CaseStep
	for id, steps := range s.caseSteps {
		for i, st := range steps {
			if st.Outcome != StepInProgress || st.DueAt == nil || !st.DueAt.Before(now) {
				continue
			}
			ended := time.Now()
			st.Outcome, st.Found, st.EndedAt = StepHandedUp, stepExpired(st.Found, st.Rung, tookSince(steps, st), st.StartedAt, *st.DueAt), &ended
			s.caseSteps[id][i] = st
			out = append(out, st)
		}
	}
	slices.SortFunc(out, func(a, b CaseStep) int { return cmp.Compare(a.ID, b.ID) })
	return out, nil
}

// MonitorEvents reads past the monitor's cursor and after as
// PGStore.MonitorEvents does, an event's id its place in events, 1-based:
// the first read plants the cursor at the newest event.
func (s *fakeStore) MonitorEvents(ctx context.Context, after int64, kinds []string, limit int) ([]Event, error) {
	if s.monitorCursor == nil {
		n := int64(len(s.events))
		s.monitorCursor = &n
	}
	var out []Event
	for i, e := range s.events {
		if id := int64(i + 1); id > max(after, *s.monitorCursor) && slices.Contains(kinds, e.Kind) && len(out) < limit {
			e.ID = id
			out = append(out, e)
		}
	}
	return out, nil
}

// SetMonitorCursor moves a planted cursor to eventID, never back, as
// PGStore.SetMonitorCursor does.
func (s *fakeStore) SetMonitorCursor(ctx context.Context, eventID int64) error {
	if s.monitorCursor != nil {
		*s.monitorCursor = max(*s.monitorCursor, eventID)
	}
	return nil
}

// FlaggedEnds are the ended cards that hold a live monitor flag's case,
// and no chat card's, as PGStore.FlaggedEnds reads them.
func (s *fakeStore) FlaggedEnds(ctx context.Context) ([]string, error) {
	var out []string
	for _, c := range s.cases {
		if c.Kind != CaseMonitorFlag || c.Status != CaseOpen && c.Status != CaseAtHuman {
			continue
		}
		t, ok := s.tasks[c.TaskID]
		if !ok || t.Kind == KindChat || !slices.Contains(FinalStatuses, t.Status) || slices.Contains(out, c.TaskID) {
			continue
		}
		out = append(out, c.TaskID)
	}
	return out, nil
}

// ResolveCase records its call in resolved and ends case id of cases by r
// as PGStore.ResolveCase does, its in-progress steps, the draw and the step
// with it: a live case, or one the webhook's copy of r's comment resolved
// as a plain answer.
func (s *fakeStore) ResolveCase(ctx context.Context, id int64, r CaseResolution, d *CaseDraw, st *CaseStep, _ *TaskSignal) error {
	s.resolved = append(s.resolved, id)
	i := slices.IndexFunc(s.cases, func(c Case) bool { return c.ID == id })
	if i < 0 {
		return fmt.Errorf("case %d: %w", id, ErrNotFound)
	}
	comment, _ := toInt(r.Args["comment"])
	copied := func(c Case) bool {
		if comment == 0 || c.Status != CaseResolved || c.Resolution == nil || c.Resolution.Action != CaseAnswer {
			return false
		}
		answered, _ := toInt(c.Resolution.Args["comment"])
		return answered == comment
	}
	if c := s.cases[i]; c.Status != CaseOpen && c.Status != CaseAtHuman && !copied(c) {
		return ErrCaseEnded{Case: c}
	}
	if d != nil {
		if _, err := s.DrawCard(ctx, s.cases[i].TaskID, *d); err != nil {
			return err
		}
	}
	status, outcome := CaseResolved, StepResolved
	if r.Action == ActWithdraw {
		status, outcome = CaseWithdrawn, StepWithdrawn
	}
	s.endCase(i, status, outcome, r)
	if st != nil {
		step := *st
		step.CaseID = id
		_, _ = s.AppendCaseStep(ctx, step)
	}
	return nil
}

// WithdrawCase ends live case id as withdrawn by the factory for reason,
// its in-progress steps with it, as PGStore.WithdrawCase does.
func (s *fakeStore) WithdrawCase(ctx context.Context, id int64, reason string) error {
	i := slices.IndexFunc(s.cases, func(c Case) bool { return c.ID == id && (c.Status == CaseOpen || c.Status == CaseAtHuman) })
	if i < 0 {
		return fmt.Errorf("live case %d: %w", id, ErrNotFound)
	}
	s.endCase(i, CaseWithdrawn, StepWithdrawn, CaseResolution{By: FactoryDecider, Rung: 0, Action: "withdraw", Reason: reason})
	return nil
}

// endCase ends case i of cases with status by r, and its in-progress steps
// with outcome, as endCase does.
func (s *fakeStore) endCase(i int, status, outcome string, r CaseResolution) {
	now := time.Now()
	s.cases[i].Status, s.cases[i].Resolution, s.cases[i].ResolvedAt = status, &r, &now
	steps := s.caseSteps[s.cases[i].ID]
	for j := range steps {
		if steps[j].Outcome == StepInProgress {
			steps[j].Outcome, steps[j].EndedAt = outcome, &now
		}
	}
}

func (s *fakeStore) CaseByID(ctx context.Context, id int64) (Case, error) {
	i := slices.IndexFunc(s.cases, func(c Case) bool { return c.ID == id })
	if i < 0 {
		return Case{}, fmt.Errorf("case %d: %w", id, ErrNotFound)
	}
	return s.cases[i], nil
}

func (s *fakeStore) OpenCasesOf(ctx context.Context, taskID string) ([]Case, error) {
	var out []Case
	for _, c := range s.cases {
		if c.TaskID == taskID && (c.Status == CaseOpen || c.Status == CaseAtHuman) {
			out = append(out, c)
		}
	}
	return out, nil
}

// NewestAskCase is taskID's newest live case an answer on the card ends,
// as PGStore's newestAskCase reads it.
func (s *fakeStore) NewestAskCase(ctx context.Context, taskID string) (Case, error) {
	var newest Case
	for _, c := range s.cases {
		if c.TaskID == taskID && (c.Status == CaseOpen || c.Status == CaseAtHuman) && AnsweredOnCard(c.Kind) && c.ID > newest.ID {
			newest = c
		}
	}
	return newest, nil
}

func (s *fakeStore) CasesOf(ctx context.Context, taskID string) ([]Case, error) {
	var out []Case
	for _, c := range s.cases {
		if c.TaskID == taskID {
			out = append(out, c)
		}
	}
	return out, nil
}

func (s *fakeStore) StartRung1Step(ctx context.Context, taskID string, limit int, st CaseStep) (int64, bool, error) {
	n := 0
	for _, c := range s.cases {
		if c.TaskID == taskID {
			for _, k := range s.caseSteps[c.ID] {
				if k.Rung == 1 {
					n++
				}
			}
		}
	}
	if n >= limit {
		return 0, true, nil
	}
	id, err := s.StartRungStep(ctx, st)
	return id, false, err
}

func (s *fakeStore) CaseSteps(ctx context.Context, caseID int64) ([]CaseStep, error) {
	return s.caseSteps[caseID], nil
}

// BoardTasks are repository's live cards as BoardTasks reads them, by
// priority and id; a chat task and a helper task are no card, and each
// card holds its live helpers.
func (s *fakeStore) BoardTasks(ctx context.Context, repository string) ([]BoardTask, error) {
	var all, out []BoardTask
	for _, t := range s.tasks {
		all = append(all, BoardTask{Task: t})
	}
	for _, t := range s.tasks {
		if t.Repository == repository && t.Kind != KindChat && !factorydFinal(t.Status) && !t.Report() {
			b := BoardTask{Task: t, Helpers: HelpersOf(all, t.ID)}
			if t.Held() {
				v, err := holdView(ctx, s, t)
				if err != nil {
					return nil, err
				}
				b.HoldView = v
			}
			out = append(out, b)
		}
	}
	slices.SortFunc(out, func(a, b BoardTask) int {
		return cmp.Or(cmp.Compare(b.Priority, a.Priority), strings.Compare(a.ID, b.ID))
	})
	return out, nil
}

func (s *fakeStore) Enforced(ctx context.Context, at time.Time) (policy.Enforced, error) {
	return s.enforced, nil
}

// OpenPlans are repository's plan cards without a plan_closed event, in
// filing order.
func (s *fakeStore) OpenPlans(ctx context.Context, repository string) ([]Task, error) {
	var out []Task
	for _, t := range s.tasks {
		if _, closed := s.closed[t.ID]; t.Repository == repository && t.Track == policy.TrackPlan && !closed {
			out = append(out, t)
		}
	}
	slices.SortFunc(out, func(a, b Task) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.IssueNumber, b.IssueNumber), strings.Compare(a.ID, b.ID))
	})
	return out, nil
}

func (s *fakeStore) OpenCasesIn(ctx context.Context, repository string) ([]Case, error) {
	var out []Case
	for _, c := range s.cases {
		if c.Repository == repository && (c.Status == CaseOpen || c.Status == CaseAtHuman) {
			out = append(out, c)
		}
	}
	return out, nil
}

func (s *fakeStore) OpenCasesOfKinds(ctx context.Context, kinds ...CaseKind) ([]Case, error) {
	var out []Case
	for _, c := range s.cases {
		if slices.Contains(kinds, c.Kind) && (c.Status == CaseOpen || c.Status == CaseAtHuman) && !Final(s.tasks[c.TaskID].Status) {
			out = append(out, c)
		}
	}
	slices.SortFunc(out, func(a, b Case) int { return cmp.Compare(a.ID, b.ID) })
	return out, nil
}

func (s *fakeStore) ReconcileCases(ctx context.Context, repository string) (CaseHealReport, error) {
	s.reconciled = append(s.reconciled, repository)
	return CaseHealReport{}, nil
}

// Requires a disposable Postgres: FACTORYD_TEST_DATABASE_URL must point at a
// database this test may wipe. Skipped otherwise; CI stays hermetic.
func (s *fakeStore) SetTaskRisk(ctx context.Context, id, class string) error {
	t, ok := s.tasks[id]
	if !ok {
		return fmt.Errorf("task %s: %w", id, ErrNotFound)
	}
	t.RiskClass = class
	s.tasks[id] = t
	return nil
}

func (s *fakeStore) SetTaskAlertFingerprint(ctx context.Context, id, fingerprint string) error {
	t, ok := s.tasks[id]
	if !ok {
		return fmt.Errorf("task %s: %w", id, ErrNotFound)
	}
	t.AlertFingerprint = fingerprint
	s.tasks[id] = t
	return nil
}

func (s *fakeStore) SetTaskImage(ctx context.Context, id, digest string, egress []string) error {
	t, ok := s.tasks[id]
	if !ok {
		return fmt.Errorf("task %s: %w", id, ErrNotFound)
	}
	t.ImageDigest, t.ImageEgress = digest, slices.Clone(egress)
	s.tasks[id] = t
	return nil
}

func (s *fakeStore) SetTaskImageName(ctx context.Context, id, image string) error {
	t, ok := s.tasks[id]
	if !ok {
		return fmt.Errorf("task %s: %w", id, ErrNotFound)
	}
	t.Image = image
	s.tasks[id] = t
	return nil
}

func (s *fakeStore) SetObjective(ctx context.Context, id, objective string) error {
	t, ok := s.tasks[id]
	if !ok {
		return fmt.Errorf("task %s: %w", id, ErrNotFound)
	}
	t.Objective = objective
	s.tasks[id] = t
	return nil
}

func (s *fakeStore) ImagePark(ctx context.Context, task string) (ImagePark, bool, error) {
	p, ok := s.parks[task]
	if ok && p.ToolTask != "" {
		p.ToolIssue = s.tasks[p.ToolTask].IssueNumber
	}
	return p, ok, nil
}

// ParkImage stamps a park a microsecond after the one before, as the
// database's clock does.
func (s *fakeStore) ParkImage(ctx context.Context, p ImagePark, waits bool) (ImagePark, error) {
	if s.parks == nil {
		s.parks = map[string]ImagePark{}
	}
	p.CreatedAt, p.WokenAt = time.Now().Truncate(time.Microsecond), nil
	if prev, ok := s.parks[p.Task]; ok && !p.CreatedAt.After(prev.CreatedAt) {
		p.CreatedAt = prev.CreatedAt.Add(time.Microsecond)
	}
	if !waits {
		at := p.CreatedAt
		p.WokenAt = &at
	}
	s.parks[p.Task] = p
	return p, nil
}

func (s *fakeStore) OpenToolCard(ctx context.Context, repository, target string) (Task, bool, error) {
	var newest Task
	for _, t := range s.tasks {
		if t.Repository != repository || t.ToolImage != target ||
			Final(t.Status) || t.Status == "merged" || t.CreatedAt.Before(newest.CreatedAt) {
			continue
		}
		newest = t
	}
	return newest, newest.ID != "", nil
}

func (s *fakeStore) SetTaskMergeCommit(ctx context.Context, id, commit string) error {
	t, ok := s.tasks[id]
	if !ok {
		return fmt.Errorf("task %s: %w", id, ErrNotFound)
	}
	if t.MergeCommit == "" {
		t.MergeCommit = commit
		s.tasks[id] = t
	}
	return nil
}

func (s *fakeStore) PutMergeReceipt(ctx context.Context, taskID string, receipt MergeReceipt) (bool, error) {
	if s.mergeReceipts == nil {
		s.mergeReceipts = map[string]MergeReceipt{}
	}
	if _, ok := s.mergeReceipts[taskID]; ok {
		return false, nil
	}
	s.mergeReceipts[taskID] = receipt
	return true, nil
}

func (s *fakeStore) MergeReceipt(ctx context.Context, taskID string) (MergeReceipt, bool, error) {
	r, ok := s.mergeReceipts[taskID]
	return r, ok, nil
}

func (s *fakeStore) OpenApproval(ctx context.Context, a ApprovalRequest) (int64, error) {
	for i := range s.approvals {
		if (a.Kind == ApprovalMerge || a.Kind == ApprovalPlan) && s.approvals[i].TaskID == a.TaskID && s.approvals[i].Kind == a.Kind && s.approvals[i].Status == "pending" {
			s.approvals[i].Status, s.approvals[i].DecidedBy, s.approvals[i].DecisionNote = "denied", FactoryDecider, "superseded by a newer request"
		}
	}
	a.ID, a.Status = int64(len(s.approvals)+1), "pending"
	s.approvals = append(s.approvals, a)
	return a.ID, nil
}

func (s *fakeStore) ResolveApprovals(ctx context.Context, taskID, kind, status, by, note string) error {
	for i := range s.approvals {
		if s.approvals[i].TaskID == taskID && (kind == "" || s.approvals[i].Kind == kind) && s.approvals[i].Status == "pending" {
			s.approvals[i].Status, s.approvals[i].DecidedBy, s.approvals[i].DecisionNote = status, by, note
		}
	}
	return nil
}

func (s *fakeStore) DecideApproval(ctx context.Context, id int64, kind, status, by, note string) error {
	for i, a := range s.approvals {
		if a.ID == id && a.Kind == kind && a.Status == "pending" {
			s.approvals[i].Status, s.approvals[i].DecidedBy, s.approvals[i].DecisionNote = status, by, note
			return nil
		}
	}
	return ErrNotFound
}

func (s *fakeStore) UndecideApproval(ctx context.Context, id int64, reason string) error {
	for i := range s.approvals {
		if a := &s.approvals[i]; a.ID == id {
			a.Status, a.DecidedBy, a.DecisionNote = "pending", "", ""
		}
	}
	return nil
}

func (s *fakeStore) ReopenApproval(ctx context.Context, taskID, kind, note string) error {
	for i := len(s.approvals) - 1; i >= 0; i-- {
		if a := &s.approvals[i]; a.TaskID == taskID && a.Kind == kind {
			if a.Status != "denied" {
				a.Status, a.DecidedBy, a.DecisionNote = "pending", "", note
			}
			return nil
		}
	}
	return nil
}

func (s *fakeStore) NewestApproval(ctx context.Context, taskID, kind string) (ApprovalRequest, bool, error) {
	for i := len(s.approvals) - 1; i >= 0; i-- {
		if a := s.approvals[i]; a.TaskID == taskID && a.Kind == kind {
			return a, true, nil
		}
	}
	return ApprovalRequest{}, false, nil
}

func (s *fakeStore) ApprovalRequests(ctx context.Context, status string) ([]ApprovalRequest, error) {
	var out []ApprovalRequest
	for _, a := range s.approvals {
		if a.Status == status {
			out = append(out, a)
		}
	}
	return out, nil
}

func (s *fakeStore) SetGate(ctx context.Context, id, gate string, since time.Time) error {
	t, ok := s.tasks[id]
	if !ok || t.Status == "done" || t.Status == "failed" {
		return nil
	}
	t.Gate, t.GateSince = gate, &since
	s.tasks[id] = t
	s.gates = append(s.gates, id+" "+gate+" "+since.UTC().Format(time.RFC3339Nano))
	return nil
}

func (s *fakeStore) InsertAlert(ctx context.Context, a Alert) (int64, error) {
	s.alertsMu.Lock()
	defer s.alertsMu.Unlock()
	if a.Kind == AlertScreening && slices.ContainsFunc(s.alerts, func(b Alert) bool { return b.Kind == AlertScreening && b.TaskID == a.TaskID && b.Verdict == "" }) {
		return 0, nil
	}
	if a.Kind == AlertMonthCap && slices.ContainsFunc(s.alerts, func(b Alert) bool { return b.Kind == AlertMonthCap && b.Fingerprint == a.Fingerprint }) {
		return 0, nil
	}
	if (a.Kind == AlertChainRed || a.Kind == AlertChainStalled || a.Kind == AlertChainUncarried) && slices.ContainsFunc(s.alerts, func(b Alert) bool {
		return b.Kind == a.Kind && b.Fingerprint == a.Fingerprint && b.Verdict == ""
	}) {
		return 0, nil
	}
	a.ID = int64(len(s.alerts) + 1)
	s.alerts = append(s.alerts, a)
	return a.ID, nil
}

func (s *fakeStore) AlertByTask(ctx context.Context, kind, taskID string) (Alert, bool, error) {
	s.alertsMu.Lock()
	defer s.alertsMu.Unlock()
	for _, a := range slices.Backward(s.alerts) {
		if a.Kind == kind && a.TaskID == taskID {
			return a, true, nil
		}
	}
	return Alert{}, false, nil
}

func (s *fakeStore) MonthSpend(ctx context.Context, at time.Time) (MonthSpend, error) {
	return s.monthSpend, nil
}

func (s *fakeStore) CapRefusal(ctx context.Context, taskID string, since time.Time) (*CapRefusal, error) {
	if r, ok := s.capRefusals[taskID]; ok {
		return &r, nil
	}
	return nil, nil
}

func (s *fakeStore) BudgetRefused(ctx context.Context, taskID string, since time.Time) (bool, error) {
	return s.budgetRefused[taskID], nil
}

func (s *fakeStore) ModelAnswered(ctx context.Context, taskID string, since time.Time) (bool, error) {
	return s.answered[taskID], nil
}

// fakeCall is one model call the gateway allowed: its alias and time.
type fakeCall struct {
	alias string
	at    time.Time
}

func (s *fakeStore) ModelAnsweredSince(ctx context.Context, alias string, since time.Time) (time.Time, error) {
	var first time.Time
	for _, c := range s.answeredCalls {
		if (alias == "" || c.alias == alias) && c.at.After(since) && (first.IsZero() || c.at.Before(first)) {
			first = c.at
		}
	}
	return first, nil
}

// SessionsStartedSince counts the fake's session_started rows after since.
func (s *fakeStore) SessionsStartedSince(ctx context.Context, since time.Time) (int, error) {
	n := 0
	for _, e := range s.events {
		if e.Kind == EventSessionStarted && e.At.After(since) {
			n++
		}
	}
	return n, nil
}

// PlatformDeaths are the fake's platformDeaths at or after since.
func (s *fakeStore) PlatformDeaths(_ context.Context, since time.Time) ([]PodDeath, error) {
	var out []PodDeath
	for _, d := range s.platformDeaths {
		if !d.Record.At.Before(since) {
			out = append(out, d)
		}
	}
	return out, nil
}

// fakeSpend is one gateway audit row of a task, an agent's model call:
// its time, its cost, and the gateway's decision when it refused it.
type fakeSpend struct {
	task    string
	at      time.Time
	eur     float64
	refused string
}

func (s *fakeStore) SpendAndCallsBetween(ctx context.Context, taskID string, from, to time.Time) (CallWindow, error) {
	var w CallWindow
	for _, sp := range s.spends {
		if sp.task == taskID && !sp.at.Before(from) && sp.at.Before(to) {
			w.EUR += sp.eur
			w.Calls++
			if sp.refused == "" {
				w.Answered++
			} else if w.Refused == "" {
				w.Refused = sp.refused
			}
		}
	}
	return w, nil
}

func (s *fakeStore) NewestCallAt(ctx context.Context, taskID string) (time.Time, error) {
	var at time.Time
	for _, sp := range s.spends {
		if sp.task == taskID && sp.at.After(at) {
			at = sp.at
		}
	}
	return at, nil
}

func (s *fakeStore) TaskCallTotals(ctx context.Context, taskID string) (TaskCallTotals, error) {
	if err := s.callTotalsErr[taskID]; err != nil {
		return TaskCallTotals{}, err
	}
	if t, ok := s.callTotals[taskID]; ok {
		return t, nil
	}
	return TaskCallTotals{}, nil
}

func (s *fakeStore) ProviderRefusal(ctx context.Context, taskID string, since time.Time) (string, string, bool, error) {
	r, ok := s.providerRefusals[taskID]
	return s.providerDecisions[taskID], r, ok, nil
}

func (s *fakeStore) Free(ctx context.Context, r policy.HoldRequest) (policy.TaskFree, policy.Free, error) {
	t, ok := s.tasks[r.TaskID]
	if !ok {
		return policy.TaskFree{}, policy.Free{}, fmt.Errorf("hold: no task row for %s", r.TaskID)
	}
	tf := s.held[r.TaskID]
	tf.Status, tf.Budget, tf.Spent = t.Status, t.BudgetEUR, t.SpentEUR
	inf := math.Inf(1)
	f := policy.Free{Day: inf, Month: r.MonthEUR, Project: inf}
	if s.capsFree != nil {
		f = *s.capsFree
	}
	f.Task = policy.SessionHeadroom(tf.Free(), r.ReserveEUR)
	f.Reserve, f.Spent = r.ReserveEUR, t.SpentEUR
	return tf, f, nil
}

// refHistory is what a ref's settled calls tell an estimate.
type refHistory struct {
	earlier policy.Usage
	meanOut int
}

func (s *fakeStore) CalibrateEstimate(ctx context.Context, r policy.HoldRequest) (policy.HoldRequest, int, error) {
	h := s.estimates[r.Ref]
	r.Earlier = h.earlier
	return r, h.meanOut, nil
}

func (s *fakeStore) Opening(ctx context.Context, taskID, ref string) (policy.Opening, error) {
	return s.openings[ref], nil
}

func (s *fakeStore) SetTaskModelAlias(ctx context.Context, id, alias string) error {
	t := s.tasks[id]
	t.ModelAlias = alias
	s.tasks[id] = t
	return nil
}

func (s *fakeStore) PauseQueue(ctx context.Context, p QueuePause) (bool, error) {
	if s.pauses == nil {
		s.pauses = map[string]QueuePause{}
	}
	old, ok := s.pauses[p.Project]
	if old.Plan != "" {
		return false, nil
	}
	if ok {
		p.Since, p.RevertTask = old.Since, old.RevertTask
	}
	s.pauses[p.Project] = p
	return true, nil
}

func (s *fakeStore) PauseQueueForRevert(ctx context.Context, p QueuePause) (bool, error) {
	if _, ok := s.pauses[p.Project]; ok {
		return false, nil
	}
	if s.pauses == nil {
		s.pauses = map[string]QueuePause{}
	}
	s.pauses[p.Project] = p
	return true, nil
}

func (s *fakeStore) MarkReverted(ctx context.Context, id string, at time.Time) (bool, error) {
	t, ok := s.tasks[id]
	if !ok || t.RevertedAt != nil {
		return false, nil
	}
	t.RevertedAt = &at
	s.tasks[id] = t
	return true, nil
}

func (s *fakeStore) PlanQueuePauses(ctx context.Context) ([]QueuePause, error) {
	var out []QueuePause
	for _, p := range s.pauses {
		if p.Plan != "" {
			out = append(out, p)
		}
	}
	slices.SortFunc(out, func(a, b QueuePause) int { return strings.Compare(a.Project, b.Project) })
	return out, nil
}

func (s *fakeStore) QueuePause(ctx context.Context, project string) (QueuePause, bool, error) {
	p, ok := s.pauses[project]
	return p, ok, nil
}

func (s *fakeStore) ChainHeadRow(ctx context.Context, repository string) (string, string, bool, error) {
	h, ok := s.heads[repository]
	return h[0], h[1], ok, nil
}

func (s *fakeStore) SetQueuePauseRevert(ctx context.Context, project, taskID string) error {
	if p, ok := s.pauses[project]; ok {
		p.RevertTask = taskID
		s.pauses[project] = p
	}
	return nil
}

func (s *fakeStore) ClearRevertPause(ctx context.Context, project, revertTask string) error {
	if p, ok := s.pauses[project]; ok && p.RevertTask == revertTask {
		delete(s.pauses, project)
	}
	return nil
}

func (s *fakeStore) ClearQueuePause(ctx context.Context, project string) error {
	delete(s.pauses, project)
	return nil
}

func (s *fakeStore) RoutineState(ctx context.Context, project, routine string) (RoutineState, error) {
	k := project + "/" + routine
	st, ok := s.routineStates[k]
	if !ok {
		st = RoutineState{Project: project, Routine: routine}
		s.routineStates[k] = st
	}
	return st, nil
}

func (s *fakeStore) RoutineStates(ctx context.Context, project string) ([]RoutineState, error) {
	var out []RoutineState
	for _, st := range s.routineStates {
		if st.Project == project {
			out = append(out, st)
		}
	}
	slices.SortFunc(out, func(a, b RoutineState) int { return strings.Compare(a.Routine, b.Routine) })
	return out, nil
}

func (s *fakeStore) SetRoutineMerges(ctx context.Context, project, routine string, merges int) error {
	st, _ := s.RoutineState(ctx, project, routine)
	st.Merges = merges
	s.routineStates[project+"/"+routine] = st
	return nil
}

func (s *fakeStore) SetRoutineSkip(ctx context.Context, project, routine string, skip bool, by string) error {
	st, _ := s.RoutineState(ctx, project, routine)
	st.SkipNext, st.SkipBy = skip, by
	if !skip {
		st.SkipBy = ""
	}
	s.routineStates[project+"/"+routine] = st
	return nil
}

func (s *fakeStore) SetRoutineNeedsMe(ctx context.Context, project, routine string, needsMe *bool, by string) error {
	st, _ := s.RoutineState(ctx, project, routine)
	st.NeedsMe, st.NeedsMeBy = needsMe, by
	if needsMe == nil {
		st.NeedsMeBy = ""
	}
	s.routineStates[project+"/"+routine] = st
	return nil
}

func (s *fakeStore) BeginRoutineRun(ctx context.Context, r RoutineRun, skip bool) (RoutineRun, bool, error) {
	k := r.Project + "/" + r.Routine
	for _, have := range s.routineRuns[k] {
		if have.Due.Equal(r.Due) {
			return have, false, nil
		}
	}
	st, _ := s.RoutineState(ctx, r.Project, r.Routine)
	st.Runs++
	start := s.runStart
	if start.IsZero() {
		start = time.Now()
	}
	run := RoutineRun{Project: r.Project, Routine: r.Routine, Run: st.Runs, Due: r.Due, Started: start, Trigger: r.Trigger}
	if skip && st.SkipNext {
		run.Outcome, run.Note = "skipped", "skipped once by "+st.SkipBy
		st.SkipNext, st.SkipBy = false, ""
	}
	s.routineStates[k] = st
	s.routineRuns[k] = append(s.routineRuns[k], run)
	return run, true, nil
}

func (s *fakeStore) RoutineRunFiled(ctx context.Context, project, routine string, run int, taskID string, issue int64, note string) error {
	runs := s.routineRuns[project+"/"+routine]
	for i := range runs {
		if runs[i].Run == run && runs[i].Ended.IsZero() {
			runs[i].Outcome, runs[i].TaskID, runs[i].Issue, runs[i].Note = "filed", taskID, issue, note
			return nil
		}
	}
	return fmt.Errorf("routine run %s/%s #%d: %w", project, routine, run, ErrNotFound)
}

func (s *fakeStore) EndRoutineRun(ctx context.Context, project, routine string, run int, outcome, note, taskID string, issue int64, costEUR float64) error {
	runs := s.routineRuns[project+"/"+routine]
	for i := range runs {
		if runs[i].Run == run {
			runs[i].Ended, runs[i].Outcome, runs[i].Note, runs[i].TaskID, runs[i].Issue, runs[i].CostEUR = time.Now(), outcome, note, taskID, issue, costEUR
			return nil
		}
	}
	return fmt.Errorf("routine run %s/%s #%d: %w", project, routine, run, ErrNotFound)
}

func (s *fakeStore) RepointRoutineRun(ctx context.Context, taskID, newTaskID string, issue int64) error {
	for _, runs := range s.routineRuns {
		for i := range runs {
			if runs[i].TaskID == taskID && runs[i].Ended.IsZero() {
				runs[i].TaskID, runs[i].Issue = newTaskID, issue
				return nil
			}
		}
	}
	return nil
}

func (s *fakeStore) RoutineRuns(ctx context.Context, project, routine string, limit int) ([]RoutineRun, error) {
	runs := slices.Clone(s.routineRuns[project+"/"+routine])
	slices.Reverse(runs)
	return runs[:min(limit, len(runs))], nil
}

func (s *fakeStore) BumpDrops(ctx context.Context, project, routine string) ([]BumpDrop, error) {
	return slices.Clone(s.bumpDrops[project+"/"+routine]), nil
}

func (s *fakeStore) EndBumpRun(ctx context.Context, project, routine string, run int, outcome, note, taskID string, issue int64, costEUR float64, drops []BumpDrop) (bool, error) {
	key := project + "/" + routine
	runs := s.routineRuns[key]
	i := slices.IndexFunc(runs, func(r RoutineRun) bool { return r.Run == run })
	if i < 0 {
		return false, fmt.Errorf("routine run %s/%s #%d: %w", project, routine, run, ErrNotFound)
	}
	if !runs[i].Ended.IsZero() {
		return false, nil
	}
	runs[i].Ended, runs[i].Outcome, runs[i].Note, runs[i].TaskID, runs[i].Issue, runs[i].CostEUR = time.Now(), outcome, note, taskID, issue, costEUR
	for _, d := range drops {
		s.bumpDrops[key] = slices.DeleteFunc(s.bumpDrops[key], func(o BumpDrop) bool { return o.Group == d.Group && o.To == d.To })
		s.bumpDrops[key] = append(s.bumpDrops[key], d)
	}
	return true, nil
}

func (s *fakeStore) SetBumpLoopRun(ctx context.Context, project, routine string, run int, workflowID, runID string) error {
	runs := s.routineRuns[project+"/"+routine]
	if i := slices.IndexFunc(runs, func(r RoutineRun) bool { return r.Run == run }); i >= 0 {
		runs[i].LoopWorkflowID, runs[i].LoopRunID = workflowID, runID
		return nil
	}
	return fmt.Errorf("routine run %s/%s #%d: %w", project, routine, run, ErrNotFound)
}

func (s *fakeStore) BumpRunsInFlight(ctx context.Context) ([]RoutineRun, error) {
	var out []RoutineRun
	for _, key := range slices.Sorted(maps.Keys(s.routineRuns)) {
		for _, r := range s.routineRuns[key] {
			if t, ok := s.tasks[r.TaskID]; ok && r.Ended.IsZero() && r.TaskID != "" && t.Source == SourceBump {
				out = append(out, r)
			}
		}
	}
	return out, nil
}

func (s *fakeStore) RoutineRunOfTask(ctx context.Context, taskID string) (RoutineRun, bool, error) {
	for _, runs := range s.routineRuns {
		for _, r := range runs {
			if taskID != "" && r.TaskID == taskID {
				return r, true, nil
			}
		}
	}
	return RoutineRun{}, false, nil
}

func (s *fakeStore) OpenRoutineRun(ctx context.Context, project, routine string, before int) (RoutineRun, Task, bool, error) {
	runs := s.routineRuns[project+"/"+routine]
	for i := len(runs) - 1; i >= 0; i-- {
		if t, ok := s.tasks[runs[i].TaskID]; ok && runs[i].Run < before && runs[i].Ended.IsZero() && (t.Source == SourceBump || !Final(t.Status)) {
			return runs[i], t, true, nil
		}
	}
	return RoutineRun{}, Task{}, false, nil
}

func (s *fakeStore) RoutineMergeCursor(ctx context.Context) (int64, error) {
	return s.routineCursor, nil
}

func (s *fakeStore) CountRoutineMerges(ctx context.Context, through int64, merged map[string]int) error {
	for k, st := range s.routineStates {
		st.Merges += merged[st.Project]
		s.routineStates[k] = st
	}
	s.routineCursor = through
	return nil
}

// Project is the project of s.projects named name.
func (s *fakeStore) Project(ctx context.Context, name string) (Project, bool, error) {
	i := slices.IndexFunc(s.projects, func(p Project) bool { return p.Name == name })
	if i < 0 {
		return Project{}, false, nil
	}
	return s.projects[i], true, nil
}

func (s *fakeStore) PutLiveSession(ctx context.Context, l LiveSession) error {
	s.liveMu.Lock()
	defer s.liveMu.Unlock()
	if s.liveSessions == nil {
		s.liveSessions = map[string]LiveSession{}
	}
	s.liveSessions[l.TaskID] = l
	return nil
}

func (s *fakeStore) SetLiveSessionLines(ctx context.Context, taskID string, lines int) error {
	s.liveMu.Lock()
	defer s.liveMu.Unlock()
	if l, ok := s.liveSessions[taskID]; ok {
		l.Lines = lines
		s.liveSessions[taskID] = l
	}
	return nil
}

func (s *fakeStore) SetLiveSessionDeadline(ctx context.Context, taskID, owner string, deadline time.Time, added time.Duration, budget float64) error {
	s.liveMu.Lock()
	defer s.liveMu.Unlock()
	if l, ok := s.liveSessions[taskID]; ok && l.Owner == owner {
		l.Deadline, l.TimeAdded, l.BudgetEUR = deadline, &added, &budget
		s.liveSessions[taskID] = l
	}
	return nil
}

func (s *fakeStore) SetLiveSessionPod(ctx context.Context, taskID, owner, uid, node, boot string, running, deadline time.Time) error {
	s.liveMu.Lock()
	defer s.liveMu.Unlock()
	if l, ok := s.liveSessions[taskID]; ok && l.Owner == owner {
		l.PodUID, l.Node, l.BootID, l.RunningAt, l.Deadline = uid, node, boot, &running, deadline
		s.liveSessions[taskID] = l
	}
	return nil
}

func (s *fakeStore) SetLiveSessionStopping(ctx context.Context, taskID, owner string, at time.Time) error {
	s.liveMu.Lock()
	defer s.liveMu.Unlock()
	if l, ok := s.liveSessions[taskID]; ok && l.Owner == owner {
		l.StoppingAt = &at
		s.liveSessions[taskID] = l
	}
	return nil
}

func (s *fakeStore) LiveSession(ctx context.Context, taskID string) (LiveSession, bool, error) {
	s.liveMu.Lock()
	defer s.liveMu.Unlock()
	l, ok := s.liveSessions[taskID]
	return l, ok, nil
}

func (s *fakeStore) DeleteLiveSession(ctx context.Context, taskID string) error {
	s.liveMu.Lock()
	defer s.liveMu.Unlock()
	delete(s.liveSessions, taskID)
	return nil
}

func (s *fakeStore) ReleaseLiveSession(ctx context.Context, taskID, owner string) (bool, error) {
	s.liveMu.Lock()
	defer s.liveMu.Unlock()
	l, ok := s.liveSessions[taskID]
	if !ok || l.Owner != owner {
		return false, nil
	}
	delete(s.liveSessions, taskID)
	return true, nil
}

func (s *fakeStore) TakeLiveSession(ctx context.Context, taskID, from, to string) (bool, error) {
	s.liveMu.Lock()
	defer s.liveMu.Unlock()
	l, ok := s.liveSessions[taskID]
	if !ok || l.Owner != from {
		return false, nil
	}
	l.Owner = to
	s.liveSessions[taskID] = l
	return true, nil
}

func (s *fakeStore) SetAlertTask(ctx context.Context, id int64, taskID string, detail map[string]any) error {
	s.alertsMu.Lock()
	defer s.alertsMu.Unlock()
	for i, a := range s.alerts {
		if a.ID == id {
			a.TaskID, a.Detail = taskID, maps.Clone(a.Detail)
			if a.Detail == nil {
				a.Detail = map[string]any{}
			}
			maps.Copy(a.Detail, detail)
			s.alerts[i] = a
			return nil
		}
	}
	return ErrNotFound
}

func (s *fakeStore) ResolveAlert(ctx context.Context, id int64, kind, verdict, by string, detail map[string]any) error {
	s.alertsMu.Lock()
	defer s.alertsMu.Unlock()
	for i, a := range s.alerts {
		if a.ID == id && a.Kind == kind && a.Verdict == "" {
			now := time.Now()
			a.Verdict, a.ResolvedBy, a.ResolvedAt = verdict, by, &now
			a.Detail = maps.Clone(a.Detail)
			if a.Detail == nil {
				a.Detail = map[string]any{}
			}
			maps.Copy(a.Detail, detail)
			s.alerts[i] = a
			return nil
		}
	}
	return fmt.Errorf("open gate_bound alert: %w", ErrNotFound)
}

func (s *fakeStore) SetAskFace(ctx context.Context, t Task, caseID int64, facts, face map[string]any) error {
	cur, ok := s.tasks[t.ID]
	if !ok || !slices.ContainsFunc(s.cases, func(c Case) bool {
		return c.ID == caseID && c.TaskID == t.ID && (c.Status == CaseOpen || c.Status == CaseAtHuman)
	}) {
		return fmt.Errorf("task %s or case %d: %w", t.ID, caseID, ErrNotFound)
	}
	// a failed write leaves the card, the case and the row as they were,
	// as the store's one transaction does
	if s.askRowFails > 0 {
		s.askRowFails--
		return errors.New("the ask row: the store did not answer")
	}
	if err := s.SetCaseFacts(ctx, caseID, facts); err != nil {
		return err
	}
	cur.Objective, cur.Why = t.Objective, t.Why
	s.tasks[t.ID] = cur
	return s.SetCaseFace(ctx, caseID, face)
}

func (s *fakeStore) CloseClearedCard(ctx context.Context, alertID int64, taskID, reason string) error {
	t, ok := s.tasks[taskID]
	s.alertsMu.Lock()
	open := slices.ContainsFunc(s.alerts, func(a Alert) bool { return a.ID == alertID && a.Kind == AlertSigNoz && a.Verdict == "" })
	s.alertsMu.Unlock()
	if !ok || !slices.Contains(humanCardWaits, t.Status) || !open {
		return fmt.Errorf("task %s or alert %d: %w", taskID, alertID, ErrNotFound)
	}
	if err := s.ResolveAlert(ctx, alertID, AlertSigNoz, VerdictUnjudged, FactoryDecider, map[string]any{"closed": "cleared"}); err != nil {
		return err
	}
	return s.EndClosed(ctx, taskID, humanCardWaits, reason)
}

func (s *fakeStore) AlertByFingerprint(ctx context.Context, kind, fingerprint string) (Alert, bool, error) {
	s.alertsMu.Lock()
	defer s.alertsMu.Unlock()
	for i := len(s.alerts) - 1; i >= 0; i-- {
		if a := s.alerts[i]; a.Kind == kind && a.Fingerprint == fingerprint {
			a.Detail = maps.Clone(a.Detail)
			return a, true, nil
		}
	}
	return Alert{}, false, nil
}

func (s *fakeStore) NewestAlertRows(ctx context.Context, kind, namespace string) ([]Alert, error) {
	s.alertsMu.Lock()
	defer s.alertsMu.Unlock()
	newest := map[string]int{}
	for i, a := range s.alerts {
		if a.Kind == kind && a.Fingerprint != "" {
			newest[a.Fingerprint] = i
		}
	}
	var out []Alert
	for i, a := range s.alerts {
		if a.Kind == kind && a.Fingerprint != "" && newest[a.Fingerprint] == i && (namespace == "" || a.Detail["namespace"] == namespace) {
			a.Detail = maps.Clone(a.Detail)
			out = append(out, a)
		}
	}
	return out, nil
}

func (s *fakeStore) MergeAlertDetail(ctx context.Context, id int64, detail map[string]any) error {
	s.alertsMu.Lock()
	defer s.alertsMu.Unlock()
	for i, a := range s.alerts {
		if a.ID == id {
			a.Detail = maps.Clone(a.Detail)
			if a.Detail == nil {
				a.Detail = map[string]any{}
			}
			maps.Copy(a.Detail, detail)
			s.alerts[i] = a
			return nil
		}
	}
	return ErrNotFound
}

func (s *fakeStore) JudgeTaskAlerts(ctx context.Context, taskID, kind, verdict, by string) error {
	s.alertsMu.Lock()
	defer s.alertsMu.Unlock()
	for i, a := range s.alerts {
		if a.TaskID == taskID && a.Kind == kind && a.Verdict == "" {
			now := time.Now()
			a.Verdict, a.ResolvedBy, a.ResolvedAt = verdict, by, &now
			s.alerts[i] = a
		}
	}
	return nil
}

func (s *fakeStore) JudgeOpenTaskAlerts(ctx context.Context, taskID, verdict, by string) error {
	s.alertsMu.Lock()
	defer s.alertsMu.Unlock()
	for i, a := range s.alerts {
		if a.TaskID == taskID && a.Verdict == "" {
			now := time.Now()
			a.Verdict, a.ResolvedBy, a.ResolvedAt = verdict, by, &now
			s.alerts[i] = a
		}
	}
	return nil
}

func (s *fakeStore) ScreeningLetRun(ctx context.Context, taskID string) (bool, error) {
	s.alertsMu.Lock()
	defer s.alertsMu.Unlock()
	return slices.ContainsFunc(s.alerts, func(a Alert) bool {
		return a.TaskID == taskID && a.Kind == AlertScreening && a.Verdict == VerdictNoise
	}), nil
}

func (s *fakeStore) alertRows() []Alert {
	s.alertsMu.Lock()
	defer s.alertsMu.Unlock()
	return slices.Clone(s.alerts)
}

func TestPGStore(t *testing.T) {
	dsn := schematest.DSN(t, "factoryd")
	ctx := context.Background()

	s, err := OpenStore(ctx, dsn)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer s.db.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE tasks, sessions, intake_events, ledger, holds, approval_requests CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}

	// Booting twice must be safe: migrations are idempotent.
	s2, err := OpenStore(ctx, dsn)
	if err != nil {
		t.Fatalf("second OpenStore: %v", err)
	}
	defer s2.db.Close()

	in := Task{
		ID:                   "t1",
		Priority:             2,
		RequiredCapabilities: []string{"repository.write", "shell"},
		RiskClass:            "high",
		BudgetEUR:            10,
		Status:               "queued",
		Objective:            "Add the runner",
		Repository:           "sf/ai-software-factory-code",
		SHA:                  "abc123",
		Kind:                 "agent",
		IssueNumber:          42,
		Source:               "api",
		ReproCommand:         "go test ./internal/x",
		CreatedAt:            time.Date(2026, 9, 28, 9, 0, 0, 0, time.UTC),
		Track:                "direct",
	}
	if err := s.CreateTask(ctx, in); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	got, ok, err := s.Task(ctx, "t1")
	if err != nil || !ok {
		t.Fatalf("Task = (%v, %v), want (true, nil)", ok, err)
	}
	if !got.CreatedAt.Equal(in.CreatedAt) || got.Gate != GateIntake || got.GateSince == nil || !got.GateSince.Equal(in.CreatedAt) {
		t.Fatalf("task created %s, gate %q since %v; want intake since %s", got.CreatedAt, got.Gate, got.GateSince, in.CreatedAt)
	}
	got.CreatedAt, got.Gate, got.GateSince = in.CreatedAt, "", nil
	if !reflect.DeepEqual(got, in) {
		t.Fatalf("task = %+v, want %+v", got, in)
	}
	byIssue, ok, err := s.TaskByIssue(ctx, "sf/ai-software-factory-code", 42)
	if err != nil || !ok || byIssue.ID != "t1" {
		t.Fatalf("TaskByIssue = (%+v, %v, %v), want (t1, true, nil)", byIssue, ok, err)
	}
	if _, ok, err := s.TaskByIssue(ctx, "sf/ai-software-factory-code", 999); err != nil || ok {
		t.Fatalf("TaskByIssue unknown issue = (%v, %v), want (false, nil)", ok, err)
	}
	if id, err := s.InsertIntakeEvent(ctx, IntakeEvent{TaskID: "t1", Kind: "issue_comment", Author: "sebastian", Body: "looks good"}); err != nil || id == 0 {
		t.Fatalf("InsertIntakeEvent = (%d, %v)", id, err)
	}
	// a comment is recorded once per task and kind, whichever path saw it first
	commentEvent, err := s.InsertIntakeEvent(ctx, IntakeEvent{TaskID: "t1", Kind: "pull_request_comment", Author: "sebastian", Body: "nit", CommentID: 80, Trusted: true})
	if err != nil || commentEvent == 0 {
		t.Fatalf("InsertIntakeEvent comment = (%d, %v)", commentEvent, err)
	}
	if again, err := s.InsertIntakeEvent(ctx, IntakeEvent{TaskID: "t1", Kind: "pull_request_comment", Author: "sebastian", Body: "nit", CommentID: 80, DeliveryID: "d-80"}); err != nil || again != 0 {
		t.Fatalf("InsertIntakeEvent same comment = (%d, %v), want 0", again, err)
	}
	// a claim is exclusive: the second claimant does not signal
	if claimed, err := s.SetSignalled(ctx, commentEvent, true); err != nil || !claimed {
		t.Fatalf("SetSignalled first claim = (%v, %v), want (true, nil)", claimed, err)
	}
	if claimed, err := s.SetSignalled(ctx, commentEvent, true); err != nil || claimed {
		t.Fatalf("SetSignalled second claim = (%v, %v), want (false, nil)", claimed, err)
	}
	if _, err := s.SetSignalled(ctx, 999999, true); err == nil {
		t.Fatal("SetSignalled on no row = nil, want an error")
	}
	events, err := s.IntakeEvents(ctx, "t1")
	if err != nil || len(events) != 2 || events[1].CommentID != 80 || !events[1].Trusted || !events[1].Signalled || events[0].Signalled {
		t.Fatalf("IntakeEvents = %+v, %v", events, err)
	}
	// unaddressed: signalled change requests newer than the latest session
	if got, err := s.UnaddressedChangeRequests(ctx, "t1"); err != nil || len(got) != 1 || got[0].ID != commentEvent {
		t.Fatalf("UnaddressedChangeRequests before any session = %+v, %v", got, err)
	}
	if err := s.InsertSession(ctx, Session{ID: "s-after", TaskID: "t1", CreatedAt: time.Now().Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.UnaddressedChangeRequests(ctx, "t1"); err != nil || len(got) != 0 {
		t.Fatalf("UnaddressedChangeRequests after a session = %+v, %v, want none", got, err)
	}
	if seen, err := s.DeliverySeen(ctx, "d-1"); err != nil || seen {
		t.Fatalf("unseen delivery = (%v, %v)", seen, err)
	}
	for range 2 {
		if err := s.RecordDelivery(ctx, "d-1"); err != nil {
			t.Fatalf("RecordDelivery: %v", err)
		}
	}
	if seen, err := s.DeliverySeen(ctx, "d-1"); err != nil || !seen {
		t.Fatalf("recorded delivery = (%v, %v), want seen", seen, err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE webhook_deliveries SET received_at = now() - interval '31 days' WHERE id = 'd-1'`); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordDelivery(ctx, "d-2"); err != nil {
		t.Fatal(err)
	}
	if err := s.PruneDeliveries(ctx, 30*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{"d-1": false, "d-2": true} {
		if seen, _ := s.DeliverySeen(ctx, id); seen != want {
			t.Fatalf("after prune %s seen = %v, want %v", id, seen, want)
		}
	}
	for i := range 2 {
		id, err := s.InsertIntakeEvent(ctx, IntakeEvent{TaskID: "t1", Kind: "issue_comment", Author: "sebastian", Body: "again", DeliveryID: "d-9"})
		if err != nil || (id == 0) != (i == 1) {
			t.Fatalf("InsertIntakeEvent with delivery, round %d = (%d, %v)", i, id, err)
		}
	}
	if err := s.SetTaskPR(ctx, "t1", 12); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.Task(ctx, "t1"); got.PRNumber != 12 {
		t.Fatalf("pr_number = %d, want 12", got.PRNumber)
	}
	usage := TaskUsage{AgentTime: 90 * time.Second, Attempts: 2, ExtraTime: time.Minute, RetryTime: 2 * time.Minute, ExtraAttempts: 1, PosterAttempts: 1, LastUncounted: true}
	if err := s.SetTaskUsage(ctx, "t1", usage); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.Task(ctx, "t1"); got.Usage != usage {
		t.Fatalf("usage = %+v, want %+v", got.Usage, usage)
	}
	if err := s.SetTaskUsage(ctx, "nope", usage); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SetTaskUsage unknown task = %v, want ErrNotFound", err)
	}
	// the console's Extend raises columns the workflow's snapshot leaves:
	// a snapshot written after the raise, holding none of it, keeps it
	if _, err := s.DrawCard(ctx, "t1", CaseDraw{Rung: 3, Extend: policy.Draw{Sessions: 1},
		Event: Event{Repository: "sf/code", TaskID: "t1", Actor: "sebastian", Via: ViaConsole, Detail: map[string]any{"pool": true, "rung": 3}}}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetTaskUsage(ctx, "t1", usage); err != nil {
		t.Fatal(err)
	}
	raised := usage
	raised.RaisedSessions = 1
	if got, _, _ := s.Task(ctx, "t1"); got.Usage != raised || got.Usage.SessionsAdded() != 2 {
		t.Fatalf("usage after the raise and a snapshot = %+v, want %+v: the snapshot keeps the raise", got.Usage, raised)
	}
	// the opened proofs' lines are set, not added, and a snapshot keeps
	// them too
	for range 2 {
		if err := s.SetTaskProofLines(ctx, "t1", 300); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetTaskUsage(ctx, "t1", usage); err != nil {
		t.Fatal(err)
	}
	raised.ProofLines = 300
	if got, _, _ := s.Task(ctx, "t1"); got.Usage != raised {
		t.Fatalf("usage after the proof lines and a snapshot = %+v, want %+v", got.Usage, raised)
	}
	if err := s.SetTaskProofLines(ctx, "nope", 300); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SetTaskProofLines unknown task = %v, want ErrNotFound", err)
	}
	if err := s.ResetTaskUsage(ctx, "t1"); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.Task(ctx, "t1"); got.Usage != (TaskUsage{}) {
		t.Fatalf("usage after the reset = %+v, want every counter zero", got.Usage)
	}
	// t1 holds 10 EUR: a write that read 1000 cents sets the budget, one
	// that read 200 sets the size and leaves it
	if err := s.SetTaskSizeBudget(ctx, "t1", "medium", 1000, 5); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.Task(ctx, "t1"); got.Size != "medium" || got.BudgetEUR != 5 {
		t.Fatalf("size %q, budget %v, want medium and 5", got.Size, got.BudgetEUR)
	}
	if err := s.SetTaskSizeBudget(ctx, "t1", "large", 200, 10); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.Task(ctx, "t1"); got.Size != "large" || got.BudgetEUR != 5 {
		t.Fatalf("size %q, budget %v, want large and the moved budget 5 kept", got.Size, got.BudgetEUR)
	}
	// the size is written: a repeat whose cents land on the budget changes nothing
	if err := s.SetTaskSizeBudget(ctx, "t1", "large", 500, 10); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.Task(ctx, "t1"); got.Size != "large" || got.BudgetEUR != 5 {
		t.Fatalf("size %q, budget %v, want large and 5 after the repeat", got.Size, got.BudgetEUR)
	}
	if err := s.SetTaskSizeBudget(ctx, "nope", "small", 200, 2); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SetTaskSizeBudget unknown task = %v, want ErrNotFound", err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE tasks SET pr_number = 0 WHERE id = 't1'`); err != nil {
		t.Fatal(err)
	}
	var intakeCount int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM intake_events WHERE task_id = 't1'`).Scan(&intakeCount); err != nil {
		t.Fatal(err)
	}
	if intakeCount != 3 {
		t.Fatalf("intake_events for t1 = %d, want 3 (the redelivered d-9 and the re-recorded comment 80 count once each)", intakeCount)
	}

	if err := s.MarkStarted(ctx, "t1"); err != nil {
		t.Fatalf("MarkStarted: %v", err)
	}
	if _, err := s.db.ExecContext(ctx, `SELECT started_at FROM tasks`); err == nil {
		t.Fatal("started_at still exists: nothing read it, migration 0013 drops it")
	}
	for _, step := range [][2]string{{"running", "in-review"}} {
		if err := s.TransitionTask(ctx, "t1", []string{step[0]}, step[1]); err != nil {
			t.Fatalf("TransitionTask %s -> %s: %v", step[0], step[1], err)
		}
	}
	if err := s.MarkStarted(ctx, "t1"); err != nil {
		t.Fatalf("MarkStarted from in-review: %v", err)
	}
	if err := s.TransitionTask(ctx, "t1", []string{"running"}, "waiting-human"); err != nil {
		t.Fatalf("TransitionTask running -> waiting-human: %v", err)
	}
	if err := s.MarkStarted(ctx, "t1"); err != nil {
		t.Fatalf("MarkStarted from waiting-human (a human answered): %v", err)
	}
	if err := s.MarkStarted(ctx, "t1"); err != nil {
		t.Fatalf("MarkStarted: %v", err)
	}
	if _, err := s.db.ExecContext(ctx, `SELECT started_at FROM tasks`); err == nil {
		t.Fatal("started_at still exists: nothing read it, migration 0013 drops it")
	}
	got, _, _ = s.Task(ctx, "t1")
	if got.Status != "running" {
		t.Fatalf("status = %q", got.Status)
	}
	if err := s.TransitionTask(ctx, "t1", []string{"queued"}, "done"); err == nil {
		t.Fatal("a running task moved from queued")
	}
	if err := s.TransitionTask(ctx, "nope", []string{"running"}, "closing"); err == nil {
		t.Fatal("TransitionTask on a missing task must fail")
	}
	if err := s.CreateTask(ctx, Task{ID: "t0", Priority: 1, BudgetEUR: 1, Status: "running", Objective: "x", Track: "direct"}); err != nil {
		t.Fatalf("CreateTask t0: %v", err)
	}
	running, err := s.ListTasksByStatus(ctx, "running")
	if err != nil || len(running) != 2 || running[0].ID != "t1" || running[0].Source != "api" {
		t.Fatalf("running = (%+v, %v), want t1 (priority 2, source round-tripped) before t0", running, err)
	}
	if err := s.TransitionTask(ctx, "t1", []string{"running"}, "closing"); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkStarted(ctx, "t1"); err == nil {
		t.Fatal("MarkStarted revived a closing task")
	}

	// spend settlement: finished tasks inside the window, raised to at least
	// LiteLLM's figure on every call, never lowered
	for _, row := range []struct {
		id     string
		status string
	}{{"s-done", "done"}, {"s-failed", "failed"}, {"s-old", "done"}, {"s-run", "running"}} {
		if err := s.CreateTask(ctx, Task{ID: row.id, BudgetEUR: 1, SpentEUR: 0.5, Status: "closing", Track: "direct"}); err != nil {
			t.Fatal(err)
		}
		if err := s.TransitionTask(ctx, row.id, []string{"closing"}, row.status); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.ExecContext(ctx, `INSERT INTO ledger (task_id, kind, ref, eur) VALUES ($1, 'model', 'small', 0.5)`, row.id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE tasks SET finished_at = now() - interval '2 hours' WHERE id = 's-old'`); err != nil {
		t.Fatal(err)
	}
	ids, err := s.RecentlyFinishedTasks(ctx, time.Hour)
	sort.Strings(ids)
	if err != nil || !reflect.DeepEqual(ids, []string{"s-done", "s-failed"}) {
		t.Fatalf("recently finished = (%v, %v), want [s-done s-failed]", ids, err)
	}
	// an open tool hold never touches LiteLLM key spend, so it does not
	// starve the task of settlement
	if _, err := s.db.ExecContext(ctx, `INSERT INTO holds (task_id, kind, ref, eur, expires_at) VALUES ('s-failed', 'tool', 'web_scrape', 0.02, now() + interval '1 hour')`); err != nil {
		t.Fatal(err)
	}
	if ids, err := s.RecentlyFinishedTasks(ctx, time.Hour); err != nil || !reflect.DeepEqual(ids, []string{"s-done", "s-failed"}) {
		t.Fatalf("recently finished with an open tool hold = (%v, %v), want [s-done s-failed]", ids, err)
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM holds`); err != nil {
		t.Fatal(err)
	}
	// a finished task with a call still holding headroom is left to that call
	if _, err := s.db.ExecContext(ctx, `INSERT INTO holds (task_id, kind, ref, eur, expires_at) VALUES ('s-failed', 'model', 'small', 0.1, now() + interval '1 hour')`); err != nil {
		t.Fatal(err)
	}
	if ids, err := s.RecentlyFinishedTasks(ctx, time.Hour); err != nil || !reflect.DeepEqual(ids, []string{"s-done"}) {
		t.Fatalf("recently finished with an open hold = (%v, %v), want [s-done]", ids, err)
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM holds`); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		id       string
		reported float64
	}{{"s-done", 0.75}, {"s-failed", 0.25}, {"s-done", 0.625}, {"s-done", 0.875}} {
		if _, err := s.SettleSpend(ctx, step.id, step.reported); err != nil {
			t.Fatal(err)
		}
	}
	for id, want := range map[string]float64{"s-done": 0.875, "s-failed": 0.5} {
		if got, _, _ := s.Task(ctx, id); got.SpentEUR != want {
			t.Fatalf("%s spent = %v, want %v (max of booked and every LiteLLM figure)", id, got.SpentEUR, want)
		}
	}
	// each raise is booked as its delta: 0.5 -> 0.75, then 0.75 -> 0.875
	var settled []string
	rows, err := s.db.QueryContext(ctx, `SELECT task_id || ' ' || kind || ' ' || ref || ' ' || eur::text FROM ledger WHERE kind = 'settlement' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var l string
		if err := rows.Scan(&l); err != nil {
			t.Fatal(err)
		}
		settled = append(settled, l)
	}
	if want := []string{"s-done settlement litellm 0.25", "s-done settlement litellm 0.125"}; !reflect.DeepEqual(settled, want) {
		t.Fatalf("ledger = %q, want %q", settled, want)
	}
	// settlement weighs LiteLLM's model spend against the booked model spend
	// only: a task that booked 0.75 of models and 0.25 of tools (spent 1.0)
	// while LiteLLM reports 1.0 of models under-booked 0.25; LiteLLM's next
	// 1.125 raises it by another 0.125, 0.9 by nothing
	if err := s.CreateTask(ctx, Task{ID: "s-tool", BudgetEUR: 2, SpentEUR: 1, Status: "done", Track: "direct"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO ledger (task_id, kind, ref, eur) VALUES ('s-tool', 'model', 'small', 0.75), ('s-tool', 'tool', 'web_scrape', 0.25)`); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		reported, want float64
	}{{1, 1.25}, {1.125, 1.375}, {0.9, 1.375}} {
		if _, err := s.SettleSpend(ctx, "s-tool", step.reported); err != nil {
			t.Fatal(err)
		}
		if got, _, _ := s.Task(ctx, "s-tool"); got.SpentEUR != step.want {
			t.Fatalf("LiteLLM %v: spent = %v, want %v", step.reported, got.SpentEUR, step.want)
		}
	}
	// a difference below a nano-euro is float noise and books nothing
	if _, err := s.SettleSpend(ctx, "s-tool", 1.125+5e-10); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.Task(ctx, "s-tool"); got.SpentEUR != 1.375 {
		t.Fatalf("after 5e-10: spent = %v, want 1.375", got.SpentEUR)
	}
	var toolSettled string
	if err := s.db.QueryRowContext(ctx, `SELECT string_agg(eur::text, ' ' ORDER BY id) FROM ledger WHERE task_id = 's-tool' AND kind = 'settlement'`).Scan(&toolSettled); err != nil || toolSettled != "0.25 0.125" {
		t.Fatalf("s-tool settlement rows = %q (%v), want 0.25 0.125", toolSettled, err)
	}
	// 2e-9 above the booked 1.125 is a real raise: one row of it
	if _, err := s.SettleSpend(ctx, "s-tool", 1.125+2e-9); err != nil {
		t.Fatal(err)
	}
	var n int
	var last float64
	if err := s.db.QueryRowContext(ctx, `SELECT count(*), (array_agg(eur::float8 ORDER BY id DESC))[1] FROM ledger WHERE task_id = 's-tool' AND kind = 'settlement'`).Scan(&n, &last); err != nil ||
		n != 3 || math.Abs(last-2e-9) > 1e-12 {
		t.Fatalf("after 2e-9: %d settlement rows, last %v (%v); want 3, 2e-9", n, last, err)
	}
	if _, err := s.SettleSpend(ctx, "nope", 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SettleSpend of an unknown task = %v, want ErrNotFound", err)
	}
	// the final settlement: a task past the window, two
	// reviews the gate cut booked at their hold of 0.1447 each on top of
	// 0.1873 of answered calls (0.4767), while LiteLLM charged 0.2751: set
	// to 0.2751, the difference a negative settlement row on the task's
	// own day, and settled once
	if err := s.CreateTask(ctx, Task{ID: "s-cut", BudgetEUR: 2, SpentEUR: 0.4767, Status: "done", Track: "direct"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE tasks SET finished_at = now() - interval '3 hours' WHERE id = 's-cut'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO ledger (task_id, day, kind, ref, eur) VALUES ('s-cut', current_date - 1, 'model', 'small', 0.1873), ('s-cut', current_date - 1, 'model', 'review/big', 0.1447), ('s-cut', current_date - 1, 'model', 'review/big', 0.1447)`); err != nil {
		t.Fatal(err)
	}
	if ids, err := s.UnsettledTasks(ctx, 2*time.Hour); err != nil || !reflect.DeepEqual(ids, []string{"s-cut", "s-old"}) {
		t.Fatalf("unsettled past 2h = (%v, %v), want [s-cut s-old]", ids, err)
	}
	if _, err := s.SettleSpendFinal(ctx, "s-cut", 0.2751); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.Task(ctx, "s-cut"); math.Abs(got.SpentEUR-0.2751) > 1e-9 {
		t.Fatalf("s-cut spent = %v, want 0.2751 (LiteLLM's final figure)", got.SpentEUR)
	}
	var cutRow string
	if err := s.db.QueryRowContext(ctx, `SELECT ledger.ref || ' ' || round(ledger.eur::numeric, 4)::text || ' ' || (ledger.day = (tasks.finished_at::date))::text FROM ledger JOIN tasks ON tasks.id = ledger.task_id WHERE ledger.task_id = 's-cut' AND ledger.kind = 'settlement'`).Scan(&cutRow); err != nil || cutRow != "litellm-final -0.2016 true" {
		t.Fatalf("s-cut settlement row = %q (%v), want litellm-final -0.2016 on the task's finish day", cutRow, err)
	}
	if ids, err := s.UnsettledTasks(ctx, 2*time.Hour); err != nil || !reflect.DeepEqual(ids, []string{"s-old"}) {
		t.Fatalf("unsettled after the final settlement = (%v, %v), want [s-old]", ids, err)
	}
	if _, err := s.SettleSpendFinal(ctx, "s-cut", 0.1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a second final settlement = %v, want ErrNotFound (settled once)", err)
	}
	// LiteLLM's figure equal to the booked spend marks the task settled with no row
	if _, err := s.SettleSpendFinal(ctx, "s-old", 0.5); err != nil {
		t.Fatal(err)
	}
	var oldRows int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM ledger WHERE task_id = 's-old' AND kind = 'settlement'`).Scan(&oldRows); err != nil || oldRows != 0 {
		t.Fatalf("s-old settlement rows = %d (%v), want 0", oldRows, err)
	}
	if ids, err := s.UnsettledTasks(ctx, 2*time.Hour); err != nil || len(ids) != 0 {
		t.Fatalf("unsettled after both = (%v, %v), want none", ids, err)
	}

	_, ok, err = s.Task(ctx, "nope")
	if err != nil || ok {
		t.Fatalf("unknown task = (%v, %v), want (false, nil)", ok, err)
	}

	restart, _ := json.Marshal(map[string]any{"last_step": 3})
	when := time.Date(2026, 9, 26, 12, 0, 0, 0, time.UTC)
	sessIn := Session{ID: "s1", TaskID: "t1", Findings: []string{"repo cloned"}, RestartState: restart, CreatedAt: when}
	if err := s.InsertSession(ctx, sessIn); err != nil {
		t.Fatalf("InsertSession: %v", err)
	}
	sess, ok, err := s.Session(ctx, "s1")
	if err != nil || !ok {
		t.Fatalf("Session = (%v, %v), want (true, nil)", ok, err)
	}
	var rs map[string]any
	if err := json.Unmarshal(sess.RestartState, &rs); err != nil {
		t.Fatalf("restart_state is not JSON: %v", err)
	}
	if sess.TaskID != "t1" || !reflect.DeepEqual(sess.Findings, []string{"repo cloned"}) ||
		!reflect.DeepEqual(rs, map[string]any{"last_step": float64(3)}) {
		t.Fatalf("session = %+v restart=%v", sess, rs)
	}

	restart2, _ := json.Marshal(map[string]any{"last_step": 7})
	if err := s.UpdateSession(ctx, "s1", []string{"repo cloned", "tests green"}, restart2); err != nil {
		t.Fatalf("UpdateSession: %v", err)
	}
	sess, _, _ = s.Session(ctx, "s1")
	rs = nil
	json.Unmarshal(sess.RestartState, &rs)
	if len(sess.Findings) != 2 || !reflect.DeepEqual(rs, map[string]any{"last_step": float64(7)}) {
		t.Fatalf("updated session = %+v restart=%v", sess, rs)
	}

	// Order independence: a task row created the way the gateway seeds one
	// (only its columns) must survive factoryd's boot and gain the defaults.
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO tasks (id, budget_eur, spent_eur, status, track) VALUES ('t-gw', 5, 0, 'running', 'direct')`,
	); err != nil {
		t.Fatalf("gateway-style seed: %v", err)
	}
	if err := schema.Migrate(ctx, s2.db); err != nil {
		t.Fatalf("migrate over gateway-created row: %v", err)
	}
	gw, ok, err := s2.Task(ctx, "t-gw")
	if err != nil || !ok || gw.Priority != 0 || gw.RiskClass != "standard" || len(gw.RequiredCapabilities) != 0 ||
		gw.Kind != "agent" || gw.IssueNumber != 0 {
		t.Fatalf("gateway-seeded task = %+v (%v, %v)", gw, ok, err)
	}

	// the capability backfill gives pre-policy agent tasks "coder", once
	// (the rows carry their finish time: the finished check refuses a
	// final row without one)
	if _, err := s.db.ExecContext(ctx, `DELETE FROM backfills WHERE name = '0014_task_capabilities';
		DELETE FROM schema_migrations WHERE name = 'factoryd/0014_task_capabilities.sql';
		INSERT INTO tasks (id, budget_eur, status, kind, required_capabilities, finished_at, track) VALUES
		('b-agent', 1, 'done', 'agent', 'null', now(), 'direct'), ('b-human', 1, 'done', 'human', 'null', now(), NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := schema.Migrate(ctx, s2.db); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string][]string{"b-agent": {"coder"}, "b-human": nil, "t-gw": {"coder"}} {
		if got, _, _ := s2.Task(ctx, id); !reflect.DeepEqual(got.RequiredCapabilities, want) {
			t.Fatalf("%s capabilities after the backfill = %v, want %v", id, got.RequiredCapabilities, want)
		}
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE tasks SET required_capabilities = '[]' WHERE id = 't-gw'`); err != nil {
		t.Fatal(err)
	}
	if err := schema.Migrate(ctx, s2.db); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s2.Task(ctx, "t-gw"); len(got.RequiredCapabilities) != 0 {
		t.Fatalf("the backfill ran twice: t-gw capabilities = %v", got.RequiredCapabilities)
	}
}

// A build card's Ships data reaches the store and the review gate's
// read of every card citing the ruling: the parsed ruling and clauses
// round-trip through CreateTask's plain INSERT — the conflict clauses
// insertTask appends (report, plan and chat cards) are all DO NOTHING
// and none of those kinds ever carries a Ships line — and TasksByRuling
// lists the citing cards oldest first, whatever their status.
// Re-creating an existing card is a loud unique violation, never a
// silent upsert that could drop its stated clauses.
// A final card moved back to queued (a reopen) is unfinished again: its
// finish and its spend settlement are cleared, so the settlement runs at
// its next end. A merge still stamps its finish.
func TestPGStoreReopenClearsTheFinish(t *testing.T) {
	ctx := context.Background()
	s, err := OpenStore(ctx, schematest.DSN(t, "factoryd_reopen"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.CreateTask(ctx, Task{ID: "t-p", BudgetEUR: 1, Status: "done", Kind: "agent", Track: policy.TrackDirect, Repository: "sf/r"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE tasks SET settled_at = now() WHERE id = 't-p'`); err != nil {
		t.Fatal(err)
	}
	finish := func() (finished, settled bool) {
		t.Helper()
		if err := s.db.QueryRowContext(ctx, `SELECT finished_at IS NOT NULL, settled_at IS NOT NULL FROM tasks WHERE id = 't-p'`).Scan(&finished, &settled); err != nil {
			t.Fatal(err)
		}
		return finished, settled
	}
	if f, st := finish(); !f || !st {
		t.Fatalf("the done card: finished %t, settled %t; want both", f, st)
	}
	if err := s.TransitionTask(ctx, "t-p", []string{"done"}, "queued"); err != nil {
		t.Fatal(err)
	}
	if f, st := finish(); f || st {
		t.Fatalf("the reopened card: finished %t, settled %t; want neither", f, st)
	}
	if err := s.MarkStarted(ctx, "t-p"); err != nil {
		t.Fatal(err)
	}
	if err := s.TransitionTask(ctx, "t-p", []string{"running"}, "merged"); err != nil {
		t.Fatal(err)
	}
	if f, st := finish(); !f || st {
		t.Fatalf("the merged card: finished %t, settled %t; want finished, not settled", f, st)
	}
}

// The fake store moves a card as the SQL does: a move to any status but
// done, failed or closed clears the spend settlement, a merge too.
func TestFakeStoreTransitionClearsTheSettlement(t *testing.T) {
	ctx := context.Background()
	s := newFakeStore()
	s.tasks["t-p"] = Task{ID: "t-p", Status: "running"}
	s.settled["t-p"] = true
	if err := s.TransitionTask(ctx, "t-p", []string{"running"}, "merged"); err != nil {
		t.Fatal(err)
	}
	if s.settled["t-p"] || s.tasks["t-p"].FinishedAt == nil {
		t.Fatalf("the merged card: settled %t, finished %v; want finished, not settled", s.settled["t-p"], s.tasks["t-p"].FinishedAt)
	}
	s.settled["t-p"] = true
	if err := s.TransitionTask(ctx, "t-p", []string{"merged"}, "done"); err != nil {
		t.Fatal(err)
	}
	if !s.settled["t-p"] {
		t.Fatal("the done card lost its settlement")
	}
}

func TestPGStoreShipsRuling(t *testing.T) {
	dsn := schematest.DSN(t, "factoryd")
	ctx := context.Background()
	s, err := OpenStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE tasks CASCADE`); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 10, 17, 9, 0, 0, 0, time.UTC)
	for _, c := range []Task{
		{ID: "t-band", Status: "done", Repository: "sf/r", Kind: "agent", Source: "webhook", CreatedAt: at, ShipsRuling: "C20", ShipsClauses: []int{1, 3}, Track: "direct"},
		{ID: "t-panel", Status: "queued", Repository: "sf/r", Kind: "agent", Source: "webhook", CreatedAt: at.Add(time.Hour), ShipsRuling: "C20", ShipsClauses: []int{2}, Track: "direct"},
		{ID: "t-uncited", Status: "queued", Repository: "sf/r", Kind: "agent", Source: "webhook", CreatedAt: at.Add(2 * time.Hour), Track: "direct"},
	} {
		if err := s.CreateTask(ctx, c); err != nil {
			t.Fatalf("CreateTask %s: %v", c.ID, err)
		}
	}
	if got, _, _ := s.Task(ctx, "t-band"); got.ShipsRuling != "C20" || !reflect.DeepEqual(got.ShipsClauses, []int{1, 3}) {
		t.Fatalf("t-band ships %q %v, want C20 [1 3]", got.ShipsRuling, got.ShipsClauses)
	}
	citing, err := s.TasksByRuling(ctx, "sf/r", "C20")
	if err != nil {
		t.Fatal(err)
	}
	if len(citing) != 2 || citing[0].ID != "t-band" || citing[1].ID != "t-panel" {
		var ids []string
		for _, c := range citing {
			ids = append(ids, c.ID)
		}
		t.Fatalf("TasksByRuling = %v, want [t-band t-panel]", ids)
	}
	dup := Task{ID: "t-band", Status: "queued", Repository: "sf/r", Kind: "agent", Source: "webhook", ShipsRuling: "C20", ShipsClauses: []int{1, 2, 3}, Track: "direct"}
	if err := s.CreateTask(ctx, dup); err == nil {
		t.Fatal("re-creating t-band was accepted, want a unique violation")
	}
	if got, _, _ := s.Task(ctx, "t-band"); !reflect.DeepEqual(got.ShipsClauses, []int{1, 3}) {
		t.Fatalf("t-band clauses after the refused re-create = %v, want [1 3]", got.ShipsClauses)
	}
}

// A plan card's image is filed with its row; the image and the names its
// latest sandbox ran on and reached are recorded at each start, the
// factory's image before the first.
func TestPGStoreTaskImage(t *testing.T) {
	dsn := schematest.DSN(t, "factoryd")
	ctx := context.Background()
	s, err := OpenStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE tasks CASCADE`); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateTask(ctx, Task{ID: "t-plan", Status: "running", Repository: "sf/r", Kind: "agent", Source: "webhook", Track: "plan"}); err != nil {
		t.Fatal(err)
	}
	card, err := s.CreatePlanCard(ctx, Task{ID: "t-card", Status: "queued", Track: "direct", Repository: "sf/r", Kind: "agent", Source: SourcePlan, Parent: "t-plan", PlanKey: "ui", Image: "browser"})
	if err != nil || card.Image != "browser" || card.ImageDigest != "" || len(card.ImageEgress) != 0 {
		t.Fatalf("filed card %+v, %v; want image browser, no run yet", card, err)
	}
	const ref = "git.aisoftwarefactory.world/sf/sandbox-r.browser@sha256:0b"
	if err := s.SetTaskImage(ctx, "t-card", ref, []string{"cdn.example.org"}); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.Task(ctx, "t-card"); got.ImageDigest != ref || !slices.Equal(got.ImageEgress, []string{"cdn.example.org"}) {
		t.Fatalf("after a start: %q %q", got.ImageDigest, got.ImageEgress)
	}
	if err := s.SetTaskImage(ctx, "t-card", "reg/worker@sha256:abc", nil); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.Task(ctx, "t-card"); got.ImageDigest != "reg/worker@sha256:abc" || len(got.ImageEgress) != 0 {
		t.Fatalf("after a start reaching no registry: %q %q", got.ImageDigest, got.ImageEgress)
	}
}

// SwitchToPlan moves a running direct card that did not merge to the plan
// track with the planner's class, once, and drops its open pull request's
// number; a merged card, a plan's card, the successor that carries a plan
// card's key and an ended card stay as they are.
func TestSwitchToPlan(t *testing.T) {
	dsn := schematest.DSN(t, "factoryd")
	ctx := context.Background()
	s, err := OpenStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE tasks CASCADE`); err != nil {
		t.Fatal(err)
	}
	coder, planner := []string{policy.ClassCoder}, []string{"planner"}
	for _, c := range []Task{
		{ID: "t-run", Status: "running", Repository: "sf/r", Kind: "agent", Source: "webhook", Track: "direct", RequiredCapabilities: coder},
		{ID: "t-pr", Status: "running", Repository: "sf/r", Kind: "agent", Source: "webhook", Track: "direct", RequiredCapabilities: coder, PRNumber: 3},
		{ID: "t-merged", Status: "running", Repository: "sf/r", Kind: "agent", Source: "webhook", Track: "direct", RequiredCapabilities: coder, PRNumber: 4},
		{ID: "t-done", Status: "done", Repository: "sf/r", Kind: "agent", Source: "webhook", Track: "direct", RequiredCapabilities: coder},
		{ID: "t-plan", Status: "running", Repository: "sf/r", Kind: "agent", Source: "webhook", Track: "plan", RequiredCapabilities: planner},
	} {
		if err := s.CreateTask(ctx, c); err != nil {
			t.Fatalf("CreateTask %s: %v", c.ID, err)
		}
	}
	if _, err := s.CreatePlanCard(ctx, Task{ID: "t-card", Status: "running", Track: "direct", Repository: "sf/r", Kind: "agent", Source: SourcePlan,
		Parent: "t-plan", PlanKey: "ui", RequiredCapabilities: coder}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateTask(ctx, Task{ID: "t-succ", Status: "running", Track: "direct", Repository: "sf/r", Kind: "agent", Source: SourceSuccessor,
		Parent: "t-plan", PlanKey: "api", RequiredCapabilities: coder}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetTaskMergeCommit(ctx, "t-merged", "abc"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id       string
		switched bool
		pr       int64
	}{{"t-run", true, 0}, {"t-pr", true, 0}, {"t-merged", false, 4}, {"t-card", false, 0}, {"t-succ", false, 0}, {"t-done", false, 0}, {"t-run", false, 0}} {
		switched, err := s.SwitchToPlan(ctx, tc.id, planner)
		if err != nil {
			t.Fatalf("SwitchToPlan(%s): %v", tc.id, err)
		}
		got, ok, err := s.Task(ctx, tc.id)
		if err != nil || !ok {
			t.Fatalf("Task(%s) = %v, %v", tc.id, ok, err)
		}
		track, caps := "direct", coder
		if tc.id == "t-run" || tc.id == "t-pr" {
			track, caps = "plan", planner
		}
		if switched != tc.switched || got.Track != track || !slices.Equal(got.RequiredCapabilities, caps) || got.PRNumber != tc.pr {
			t.Fatalf("SwitchToPlan(%s) = %v; track %q, capabilities %q, pull request %d; want %v, %s, %q, %d",
				tc.id, switched, got.Track, got.RequiredCapabilities, got.PRNumber, tc.switched, track, caps, tc.pr)
		}
	}
}

// HeldPlanCards are the repository's plan cards held at their approval,
// a plan card's successor among them, as its key's card: a running card,
// a successor without a key and another repository's card are not.
func TestHeldPlanCards(t *testing.T) {
	ctx := context.Background()
	s, err := OpenStore(ctx, schematest.DSN(t, "factoryd"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE tasks CASCADE`); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateTask(ctx, Task{ID: "t-plan", Status: "running", Repository: "sf/r", Kind: "agent", Source: "webhook", Track: "plan"}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []Task{
		{ID: "t-card", Source: SourcePlan, PlanKey: "api"},
		{ID: "t-succ", Source: SourceSuccessor, PlanKey: "ui"},
		{ID: "t-run", Source: SourcePlan, PlanKey: "cli"},
		{ID: "t-loose", Source: SourceSuccessor},
		{ID: "t-other", Source: SourcePlan, PlanKey: "ops", Repository: "sf/q"},
	} {
		c.Status, c.Kind, c.Track, c.Parent, c.Repository = "running", "agent", "direct", "t-plan", cmp.Or(c.Repository, "sf/r")
		if err := s.CreateTask(ctx, c); err != nil {
			t.Fatalf("CreateTask %s: %v", c.ID, err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE tasks SET status = 'waiting-human', gate = 'approval' WHERE id IN ('t-card', 't-succ', 't-loose', 't-other')`); err != nil {
		t.Fatal(err)
	}
	held, err := s.HeldPlanCards(ctx, "sf/r")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, k := range held {
		ids = append(ids, k.ID)
	}
	if !slices.Equal(ids, []string{"t-card", "t-succ"}) {
		t.Fatalf("HeldPlanCards = %q, want t-card and t-succ", ids)
	}
}

// The briefless read takes back a row a failure once marked, so a card
// heals when the writer learns its kind, and a row the judgment budget
// refused once it is raised; a terminal failure stays marked, and a request
// a case carries is the case's to brief.
func TestPGStoreBrieflessApprovalsRetry(t *testing.T) {
	dsn := schematest.DSN(t, "factoryd")
	ctx := context.Background()
	s, err := OpenStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE tasks, approval_requests CASCADE`); err != nil {
		t.Fatal(err)
	}
	spec := json.RawMessage(`{"task":"t-int"}`)
	newTask := func(id string) {
		t.Helper()
		if err := s.CreateTask(ctx, Task{ID: id, Status: "queued", Repository: "sf/r", Track: "direct"}); err != nil {
			t.Fatal(err)
		}
	}
	open := func(task string) int64 {
		t.Helper()
		id, err := s.OpenApproval(ctx, ApprovalRequest{Kind: ApprovalResource, TaskID: task, Project: "sf/r", Spec: spec, Reason: "a resource"})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	mark := func(id int64, e string) {
		t.Helper()
		if _, err := s.db.ExecContext(ctx, `UPDATE approval_requests SET brief_error = $2 WHERE id = $1`, id, e); err != nil {
			t.Fatal(err)
		}
	}
	newTask("a1")
	newTask("a2")
	newTask("a3")
	newTask("a4")
	newTask("a5")
	marked := open("a1")
	mark(marked, `kind "resource" carries no brief`)
	refused := open("a2")
	mark(refused, "refused_budget: free headroom 0 EUR fits 0 output tokens")
	briefed := open("a3")
	if err := s.SetApprovalBrief(ctx, briefed, "Two criteria wait on you.", "- c1 met"); err != nil {
		t.Fatal(err)
	}
	terminal := open("a4")
	mark(terminal, "terminal: plan a4 has no revision")
	if _, err := s.OpenApproval(ctx, ApprovalRequest{Kind: ApprovalCriteria, TaskID: "a5", Project: "sf/r", Spec: spec, Reason: "a criterion unmet"}); err != nil {
		t.Fatal(err)
	}
	rows, err := s.BrieflessApprovals(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].ID != marked || rows[1].ID != refused {
		t.Fatalf("the briefless rows = %+v, want the once-marked %d and the budget-refused %d: the terminal failure stays marked, the briefed row is done, the criteria request is its case's", rows, marked, refused)
	}
}

// The briefless read takes at most a share of each project's requests, so a
// project with many leaves room for the others.
func TestPGStoreBrieflessApprovalsTakeAShareOfEachProject(t *testing.T) {
	dsn := schematest.DSN(t, "factoryd")
	ctx := context.Background()
	s, err := OpenStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE tasks, approval_requests CASCADE`); err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, c := range []struct{ task, project string }{{"a1", "sf/a"}, {"a2", "sf/a"}, {"b1", "sf/b"}} {
		if err := s.CreateTask(ctx, Task{ID: c.task, Status: "queued", Repository: c.project, Track: "direct"}); err != nil {
			t.Fatal(err)
		}
		id, err := s.OpenApproval(ctx, ApprovalRequest{Kind: ApprovalResource, TaskID: c.task, Project: c.project, Spec: json.RawMessage(`{}`), Reason: "r"})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	rows, err := s.BrieflessApprovals(ctx, 1)
	if err != nil || len(rows) != 2 || rows[0].ID != ids[0] || rows[1].ID != ids[2] {
		t.Fatalf("rows = %+v, %v; want a's first %d and b's %d, not a's second %d", rows, err, ids[0], ids[2], ids[1])
	}
}

// NewestApproval is the task's newest request of the kind, whatever its
// status: a superseded one gives way to its successor, decided or not.
func TestPGStoreNewestApproval(t *testing.T) {
	dsn := schematest.DSN(t, "factoryd")
	ctx := context.Background()
	s, err := OpenStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE tasks, sessions, intake_events, approval_requests CASCADE`); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateTask(ctx, Task{ID: "a1", Status: "in-review", Repository: "sf/r", Track: "direct"}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.NewestApproval(ctx, "a1", ApprovalMerge); err != nil || ok {
		t.Fatalf("before any request: ok %v, %v; want none", ok, err)
	}
	if _, err := s.OpenApproval(ctx, ApprovalRequest{Kind: ApprovalMerge, TaskID: "a1", Project: "sf/r", PRNumber: 9, Reason: "r1"}); err != nil {
		t.Fatal(err)
	}
	second, err := s.OpenApproval(ctx, ApprovalRequest{Kind: ApprovalMerge, TaskID: "a1", Project: "sf/r", PRNumber: 9, Spec: json.RawMessage(`{"head_sha":"c2"}`), Reason: "r2"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DecideApproval(ctx, second, ApprovalMerge, "approved", "sebastian", "approved in the console"); err != nil {
		t.Fatal(err)
	}
	q, ok, err := s.NewestApproval(ctx, "a1", ApprovalMerge)
	if err != nil || !ok || q.ID != second || q.Status != "approved" || q.Reason != "r2" || q.PRNumber != 9 || string(q.Spec) != `{"head_sha": "c2"}` {
		t.Fatalf("newest = %+v, %v, %v; want the approved second", q, ok, err)
	}
	if _, ok, err := s.NewestApproval(ctx, "a1", ApprovalPlan); err != nil || ok {
		t.Fatalf("another kind: ok %v, %v; want none", ok, err)
	}
}

func TestPGStoreApprovals(t *testing.T) {
	dsn := schematest.DSN(t, "factoryd")
	ctx := context.Background()
	s, err := OpenStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE tasks, sessions, intake_events, approval_requests CASCADE`); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateTask(ctx, Task{ID: "a1", Status: "in-review", Repository: "sf/r", Track: "direct"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetTaskRisk(ctx, "a1", "high"); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.Task(ctx, "a1"); got.RiskClass != "high" {
		t.Fatalf("risk class = %q", got.RiskClass)
	}
	first, err := s.OpenApproval(ctx, ApprovalRequest{Kind: "merge", TaskID: "a1", Project: "sf/r", PRNumber: 9, Spec: json.RawMessage(`{"risk_class":"high"}`), Reason: "r1"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.OpenApproval(ctx, ApprovalRequest{Kind: "merge", TaskID: "a1", Project: "sf/r", PRNumber: 9, Spec: json.RawMessage(`{"risk_class":"normal"}`), Reason: "r2"})
	if err != nil {
		t.Fatal(err)
	}
	eur := 3.5
	res, err := s.OpenApproval(ctx, ApprovalRequest{Kind: "resource", TaskID: "a1", Project: "sf/r", Reason: "a VM", MonthlyEUR: &eur})
	if err != nil {
		t.Fatal(err)
	}
	pending, err := s.ApprovalRequests(ctx, "pending")
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 2 || pending[0].ID != second || pending[0].PRNumber != 9 || string(pending[0].Spec) != `{"risk_class": "normal"}` ||
		pending[1].ID != res || pending[1].PRNumber != 0 || *pending[1].MonthlyEUR != 3.5 {
		t.Fatalf("pending = %+v", pending)
	}
	denied, _ := s.ApprovalRequests(ctx, "denied")
	if len(denied) != 1 || denied[0].ID != first || denied[0].DecidedBy != "factoryd" || denied[0].DecidedAt == nil {
		t.Fatalf("denied = %+v", denied)
	}
	// the database refuses a second pending merge request of a task
	if _, err := s.db.ExecContext(ctx, `INSERT INTO approval_requests (kind, task_id, project) VALUES ('merge', 'a1', 'sf/r')`); err == nil {
		t.Fatal("a second pending merge request was accepted")
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO approval_requests (kind, task_id, project, status) VALUES ('merge', 'a2', 'sf/r', 'closed')`); err == nil {
		t.Fatal("an unknown status was accepted")
	}
	// a merge approves the merge request only: the task's resource
	// request is no merge's business
	if err := s.ResolveApprovals(ctx, "a1", "merge", "approved", "sebastian", "merged"); err != nil {
		t.Fatal(err)
	}
	approved, _ := s.ApprovalRequests(ctx, "approved")
	if len(approved) != 1 || approved[0].ID != second || approved[0].DecidedBy != "sebastian" || approved[0].DecisionNote != "merged" {
		t.Fatalf("approved = %+v", approved)
	}
	// the console decides one pending request of its kind, once
	if err := s.DecideApproval(ctx, res, "merge", "denied", "sebastian", "wrong kind"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deciding a resource request as a merge: %v", err)
	}
	if err := s.DecideApproval(ctx, res, "resource", "denied", "sebastian", "too big"); err != nil {
		t.Fatal(err)
	}
	if err := s.DecideApproval(ctx, res, "resource", "approved", "sebastian", "changed my mind"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a decided request was decided again: %v", err)
	}
	denied, _ = s.ApprovalRequests(ctx, "denied")
	if len(denied) != 2 || denied[1].ID != res || denied[1].DecidedBy != "sebastian" || denied[1].DecisionNote != "too big" || denied[1].DecidedAt == nil {
		t.Fatalf("denied = %+v", denied)
	}
	// the workflow's resolve leaves the console's decision; a reopen does not
	a3, err := s.OpenApproval(ctx, ApprovalRequest{Kind: "merge", TaskID: "a3", Project: "sf/r", PRNumber: 4})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DecideApproval(ctx, a3, "merge", "approved", "sebastian", "approved in the console"); err != nil {
		t.Fatal(err)
	}
	if err := s.ResolveApprovals(ctx, "a3", "merge", "approved", "factoryd", "merged"); err != nil {
		t.Fatal(err)
	}
	if a, _ := s.ApprovalRequests(ctx, "approved"); len(a) != 2 || a[1].ID != a3 || a[1].DecidedBy != "sebastian" || a[1].DecisionNote != "approved in the console" {
		t.Fatalf("approved after the workflow's resolve = %+v", a)
	}
	if err := s.ReopenApproval(ctx, "a3", "merge", "waiting: Forgejo refused the merge"); err != nil {
		t.Fatal(err)
	}
	if p, _ := s.ApprovalRequests(ctx, "pending"); len(p) != 1 || p[0].ID != a3 || p[0].DecisionNote != "waiting: Forgejo refused the merge" || p[0].DecidedBy != "" || p[0].DecidedAt != nil {
		t.Fatalf("reopened = %+v", p)
	}
	if err := s.ResolveApprovals(ctx, "a3", "", "denied", "factoryd", "done"); err != nil {
		t.Fatal(err)
	}
	if err := s.ReopenApproval(ctx, "a3", "merge", "again"); err != nil {
		t.Fatal(err)
	}
	// a decision whose signal failed is undone, denied or not
	if err := s.UndecideApproval(ctx, a3, "the signal failed"); err != nil {
		t.Fatal(err)
	}
	if p, _ := s.ApprovalRequests(ctx, "pending"); len(p) != 1 || p[0].ID != a3 || p[0].DecidedBy != "" || p[0].DecisionNote != "" || p[0].DecidedAt != nil {
		t.Fatalf("undone = %+v", p)
	}
	if err := s.ResolveApprovals(ctx, "a3", "", "denied", "factoryd", "done"); err != nil {
		t.Fatal(err)
	}
	// the task's end denies whatever of every kind is still pending
	third, err := s.OpenApproval(ctx, ApprovalRequest{Kind: "resource", TaskID: "a1", Project: "sf/r", Reason: "another VM"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ResolveApprovals(ctx, "a1", "", "denied", "factoryd", "the task ended"); err != nil {
		t.Fatal(err)
	}
	if pending, _ := s.ApprovalRequests(ctx, "pending"); len(pending) != 0 {
		t.Fatalf("pending after the end = %+v (third %d)", pending, third)
	}
}

func TestPGStoreRollsAndAlertCounts(t *testing.T) {
	dsn := schematest.DSN(t, "factoryd")
	ctx := context.Background()
	s, err := OpenStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE rolls, alerts`); err != nil {
		t.Fatal(err)
	}
	r := Roll{SHA: "abc", Image: "gateway", Deployment: "factory-gateway",
		PushedAt: at("2026-09-28T10:05:40Z"), AppliedAt: at("2026-09-28T10:07:11Z"), LiveAt: at("2026-09-28T10:09:50Z")}
	if ok, err := s.RollRecorded(ctx, "abc", "gateway"); err != nil || ok {
		t.Fatalf("recorded before insert: %v %v", ok, err)
	}
	if ok, err := s.RecordRoll(ctx, r); err != nil || !ok {
		t.Fatalf("first record: %v %v", ok, err)
	}
	second := r
	second.PushedAt = at("2026-09-28T11:00:00Z")
	if ok, err := s.RecordRoll(ctx, second); err != nil || ok {
		t.Fatalf("second record of the same sha and image: %v %v", ok, err)
	}
	var pushed time.Time
	var deployment string
	if err := s.db.QueryRowContext(ctx, `SELECT pushed_at, deployment FROM rolls WHERE sha = 'abc' AND image = 'gateway'`).Scan(&pushed, &deployment); err != nil ||
		!pushed.Equal(r.PushedAt) || deployment != "factory-gateway" {
		t.Fatalf("the first row stands: pushed %v deployment %q, %v", pushed, deployment, err)
	}
	if ok, err := s.RollRecorded(ctx, "abc", "gateway"); err != nil || !ok {
		t.Fatalf("recorded: %v %v", ok, err)
	}
	if ok, err := s.RollRecorded(ctx, "abc", "worker"); err != nil || ok {
		t.Fatalf("another image of the same commit recorded: %v %v", ok, err)
	}
	worker := r
	worker.Image, worker.Deployment = "worker", "factoryd"
	if ok, err := s.RecordRoll(ctx, worker); err != nil || !ok {
		t.Fatalf("record another image of the same commit: %v %v", ok, err)
	}

	for _, a := range []Alert{
		{Kind: AlertGateBound, Source: "WaitChecks", TaskID: "t1", BoundS: 600},
		{Kind: AlertGateBound, Source: "WaitChecks", TaskID: "t1", BoundS: 600},
	} {
		if _, err := s.InsertAlert(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.InsertAlert(ctx, Alert{Kind: AlertInfoRequest, Source: "agent", TaskID: "t1"}); err != nil {
		t.Fatal(err)
	}
	if err := s.JudgeTaskAlerts(ctx, "t1", AlertInfoRequest, VerdictUnjudged, FactoryDecider); err != nil {
		t.Fatal(err)
	}
	counts, err := s.AlertCounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(counts, func(a, b AlertCount) int { return strings.Compare(a.Kind, b.Kind) })
	if want := []AlertCount{{"gate_bound", "open", 2}, {"info_request", "unjudged", 1}}; !reflect.DeepEqual(counts, want) {
		t.Fatalf("counts %v, want %v", counts, want)
	}
	if _, err := s.InsertAlert(ctx, Alert{Kind: AlertSupervisorTrip, Source: "runner", TaskID: "t1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertAlert(ctx, Alert{Kind: AlertGateBound, Source: "WaitChecks", TaskID: "t2", BoundS: 600}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertAlert(ctx, Alert{Kind: AlertScreening, Source: "screen", TaskID: "t1", Verdict: VerdictReal, ResolvedBy: "sebastian"}); err != nil {
		t.Fatal(err)
	}
	if err := s.JudgeOpenTaskAlerts(ctx, "t1", VerdictUnjudged, FactoryDecider); err != nil {
		t.Fatal(err)
	}
	if counts, err = s.AlertCounts(ctx); err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(counts, func(a, b AlertCount) int {
		return strings.Compare(a.Kind+a.Verdict, b.Kind+b.Verdict)
	})
	if want := []AlertCount{{"gate_bound", "open", 1}, {"gate_bound", "unjudged", 2}, {"info_request", "unjudged", 1}, {"screening", "real", 1}, {"supervisor_trip", "unjudged", 1}}; !reflect.DeepEqual(counts, want) {
		t.Fatalf("counts after the end %v, want %v", counts, want)
	}
}

// DeployedCommit (roadmap 194): the commit of a deployment's newest
// recorded roll — the tree that was live when an alert on it fires, which
// a signal card's filing pins as its reproduction base — and ok false for
// a deployment with no roll.
func TestPGStoreDeployedCommit(t *testing.T) {
	dsn := schematest.DSN(t, "factoryd")
	ctx := context.Background()
	s, err := OpenStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE rolls`); err != nil {
		t.Fatal(err)
	}
	if sha, ok, err := s.DeployedCommit(ctx, "factoryd"); err != nil || ok || sha != "" {
		t.Fatalf("no roll recorded: %q %v %v", sha, ok, err)
	}
	base := Roll{SHA: "roll-7", Image: "worker", Deployment: "factoryd",
		PushedAt: at("2026-10-13T06:00:00Z"), AppliedAt: at("2026-10-13T06:02:00Z"), LiveAt: at("2026-10-13T06:04:00Z")}
	if ok, err := s.RecordRoll(ctx, base); err != nil || !ok {
		t.Fatalf("record roll-7: %v %v", ok, err)
	}
	newer := base
	newer.SHA, newer.Image = "roll-8", "gateway"
	newer.PushedAt, newer.AppliedAt, newer.LiveAt = at("2026-10-14T06:00:00Z"), at("2026-10-14T06:02:00Z"), at("2026-10-14T06:04:00Z")
	if ok, err := s.RecordRoll(ctx, newer); err != nil || !ok {
		t.Fatalf("record roll-8: %v %v", ok, err)
	}
	if sha, ok, err := s.DeployedCommit(ctx, "factoryd"); err != nil || !ok || sha != "roll-8" {
		t.Fatalf("deployed commit = %q %v %v, want roll-8", sha, ok, err)
	}
	if sha, ok, err := s.DeployedCommit(ctx, "factory-gateway"); err != nil || ok || sha != "" {
		t.Fatalf("another deployment: %q %v %v", sha, ok, err)
	}
}

// Migration 0026 on a real Postgres: the author and the agent's summary
// on the row, a filed card queued in the intake gate, closed as a final
// state, the info_request alert kind, projects by repository.
// The intake switch's rows: no row reads open, a set writes the state,
// and a second set flips it back.
func TestPGStoreChatIntake(t *testing.T) {
	dsn := schematest.DSN(t, "factoryd")
	ctx := context.Background()
	s, err := OpenStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE chat_intake`); err != nil {
		t.Fatal(err)
	}
	if closed, err := s.ChatIntakeClosed(ctx, "sf/code"); err != nil || closed {
		t.Fatalf("no row reads %v, %v; want open", closed, err)
	}
	if err := s.SetChatIntake(ctx, "sf/code", true, "sebastian", time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if closed, err := s.ChatIntakeClosed(ctx, "sf/code"); err != nil || !closed {
		t.Fatalf("the closed row reads %v, %v; want closed", closed, err)
	}
	if err := s.SetChatIntake(ctx, "sf/code", false, "sebastian", time.Now()); err != nil {
		t.Fatal(err)
	}
	if closed, err := s.ChatIntakeClosed(ctx, "sf/code"); err != nil || closed {
		t.Fatalf("the reopened row reads %v, %v; want open", closed, err)
	}
}

// The intake switch's row whole: who set it and when, for the board's
// switch line; no row answers open with no setter.
func TestPGStoreChatIntakeRow(t *testing.T) {
	ctx := context.Background()
	s, err := OpenStore(ctx, schematest.DSN(t, "factoryd"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE chat_intake`); err != nil {
		t.Fatal(err)
	}
	if row, ok, err := s.ChatIntake(ctx, "sf/code"); err != nil || ok || row.Closed {
		t.Fatalf("no row reads %+v, %v, %v; want open with no setter", row, ok, err)
	}
	at := time.Date(2026, 11, 1, 9, 30, 0, 0, time.UTC)
	if err := s.SetChatIntake(ctx, "sf/code", true, "sebastian", at); err != nil {
		t.Fatal(err)
	}
	row, ok, err := s.ChatIntake(ctx, "sf/code")
	if err != nil || !ok {
		t.Fatalf("the row reads %v, %v", ok, err)
	}
	if !row.Closed || row.By != "sebastian" || !row.At.Equal(at) {
		t.Fatalf("the row = %+v, want closed by sebastian at %s", row, at)
	}
}

// A filing belongs to the session that made it: a new session of the
// card starts without one, so the gate never counts an earlier session's
// filing on a change a later session made.
func TestPGStoreANewSessionStartsWithoutTheLastFiling(t *testing.T) {
	ctx := context.Background()
	s := pgSessionStore(t)
	if err := s.CreateTask(ctx, Task{ID: "t-a", Kind: "agent", Status: "running", Track: policy.TrackDirect, Repository: "sf/r", Source: SourceAlert, Objective: "o"}); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertSession(ctx, Session{ID: "s-1", TaskID: "t-a", Model: "factory/small"}); err != nil {
		t.Fatal(err)
	}
	filed := answers.ReproAnswer{Command: "go test ./x -run TestY", InTest: true}
	if err := s.SetAgentRepro(ctx, "t-a", filed); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.Task(ctx, "t-a"); got.AgentRepro != filed {
		t.Fatalf("the filing of s-1 = %+v, want %+v", got.AgentRepro, filed)
	}
	if err := s.InsertSession(ctx, Session{ID: "s-2", TaskID: "t-a", ParentSessionID: "s-1", Model: "factory/big"}); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.Task(ctx, "t-a"); got.AgentRepro != (answers.ReproAnswer{}) || got.ModelAlias != "factory/big" {
		t.Fatalf("after s-2 starts: filing %+v, model %q; want no filing and s-2's model", got.AgentRepro, got.ModelAlias)
	}
}

func TestPGStoreIntakeAuto(t *testing.T) {
	dsn := schematest.DSN(t, "factoryd")
	ctx := context.Background()
	s, err := OpenStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE tasks, sessions, intake_events, ledger, holds, approval_requests, alerts CASCADE`); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateTask(ctx, Task{ID: "t-out", Status: "queued", Objective: "o", Repository: "sf/r", Kind: "agent", IssueNumber: 7, Source: "webhook",
		Author: "outsider", Track: "direct", Process: "maintenance", RequiredCapabilities: []string{"coder"}, SHA: "abc"}); err != nil {
		t.Fatal(err)
	}
	got, _, err := s.Task(ctx, "t-out")
	if err != nil || got.Author != "outsider" || got.AuthorWriter || got.Status != "queued" || got.Track != "direct" || got.Process != "maintenance" ||
		!slices.Equal(got.RequiredCapabilities, []string{"coder"}) || got.SHA != "abc" || got.Gate != GateIntake || got.GateSince == nil {
		t.Fatalf("filed row = %+v, %v; want the outsider's card queued on the direct track as coder at abc in the intake gate", got, err)
	}
	if err := s.CreateTask(ctx, Task{ID: "t-w", Status: "queued", Objective: "o", Repository: "sf/r", Kind: "agent",
		IssueNumber: 8, Source: "webhook", Author: "sebastian", AuthorWriter: true, Track: "direct"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAgentSummary(ctx, "t-w", "fixed it"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAgentRepro(ctx, "t-w", answers.ReproAnswer{Command: "go test ./x -run TestY", InTest: true}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAgentRepro(ctx, "t-w", answers.ReproAnswer{NotReproduced: "the cache key"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAgentRepro(ctx, "t-none", answers.ReproAnswer{NotReproduced: "x"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the filing of an unknown task = %v, want ErrNotFound", err)
	}
	if err := s.TransitionTask(ctx, "t-w", []string{"queued"}, "waiting-poster"); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkStarted(ctx, "t-w"); err != nil {
		t.Fatalf("waiting-poster to running: %v", err)
	}
	if err := s.EndClosed(ctx, "t-w", []string{"running"}, "closed in Forgejo by sebastian"); err != nil {
		t.Fatal(err)
	}
	got, _, _ = s.Task(ctx, "t-w")
	if !got.AuthorWriter || got.AgentSummary != "fixed it" || got.AgentRepro != (answers.ReproAnswer{NotReproduced: "the cache key"}) || got.FinishedAt == nil || got.Gate != "" {
		t.Fatalf("closed row = %+v; want writer, the summary, the last filing alone, finished, no gate", got)
	}
	if ids, err := s.RecentlyFinishedTasks(ctx, time.Hour); err != nil || !slices.Contains(ids, "t-w") {
		t.Fatalf("recently finished = %v, %v; want t-w", ids, err)
	}
	if _, err := s.InsertAlert(ctx, Alert{Kind: AlertInfoRequest, Source: "agent", TaskID: "t-w"}); err != nil {
		t.Fatalf("info_request alert: %v", err)
	}
	if _, ok, err := s.ProjectByRepository(ctx, "sf/nothing"); err != nil || ok {
		t.Fatalf("unknown repository: %v %v", ok, err)
	}
}

// The plan_proofs table on a real Postgres: a round's hold-out proposals
// store once, the human's okay and drop decide only a proposal, the sweep
// drops what no click can reach, the checks refuse a stored proof without
// its test and a criterion's proof without its criterion, and the past
// reverts are the project's own last failures, one line each.
func TestPGStoreProofs(t *testing.T) {
	ctx := context.Background()
	s, err := OpenStore(ctx, schematest.DSN(t, "factoryd"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE tasks, plan_questions, plan_proofs CASCADE`); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateTask(ctx, Task{ID: "t-ho", Status: "queued", Objective: "o", Repository: "sf/r", Kind: "agent", Source: "issue", Track: "direct"}); err != nil {
		t.Fatal(err)
	}
	proposals := []PlanProof{
		{Idx: 1, ID: "door_state", Origin: ProofOriginHoldout, Claim: "The door stays shut until a key that fits turns the lock",
			Inputs: "POST /doors/1/open with key 9", Expected: "403 and the door row still shut", State: ProofProposed},
		{Idx: 2, ID: "key_log", Origin: ProofOriginHoldout, Claim: "Every key turn lands in the log",
			Inputs: "three turns of key 7", Expected: "three log rows", State: ProofProposed},
	}
	if ok, err := s.PutPlanProofs(ctx, "t-ho", 1, proposals); err != nil || !ok {
		t.Fatalf("first put: %v %v", ok, err)
	}
	if ok, err := s.PutPlanProofs(ctx, "t-ho", 1, proposals); err != nil || ok {
		t.Fatalf("put over a round with rows: %v %v, want false", ok, err)
	}
	rows, err := s.PlanProofs(ctx, "t-ho")
	if err != nil || len(rows) != 2 {
		t.Fatalf("rows = %v, %v; want two", rows, err)
	}
	for i, want := range proposals {
		want.Round = 1
		if rows[i] != want {
			t.Fatalf("row %d = %+v, want %+v", i, rows[i], want)
		}
	}
	if n, err := s.UndecidedProofs(ctx, "t-ho", 1); err != nil || n != 2 {
		t.Fatalf("undecided = %d, %v; want 2", n, err)
	}

	// The clicks: okay and drop take a proposal, every other click on an
	// existing row is ErrHoldoutClick, on no row ErrNoHoldout.
	if err := s.DecidePlanProof(ctx, "t-ho", 1, 1, ProofOkayed); err != nil {
		t.Fatalf("okay door_state: %v", err)
	}
	for _, tc := range []struct {
		round, idx int
		state      string
		want       error
	}{
		{1, 1, ProofOkayed, ErrHoldoutClick},  // decided already
		{1, 2, ProofStored, ErrHoldoutClick},  // a click stores nothing
		{2, 1, ProofDropped, ErrHoldoutClick}, // the idx belongs to round 1
		{1, 9, ProofDropped, ErrNoHoldout},
	} {
		if err := s.DecidePlanProof(ctx, "t-ho", tc.round, tc.idx, tc.state); !errors.Is(err, tc.want) {
			t.Errorf("decide %d/%d %s = %v, want %v", tc.round, tc.idx, tc.state, err, tc.want)
		}
	}
	if err := s.DecidePlanProof(ctx, "t-ho", 1, 2, ProofDropped); err != nil {
		t.Fatalf("drop key_log: %v", err)
	}
	if n, err := s.UndecidedProofs(ctx, "t-ho", 1); err != nil || n != 0 {
		t.Fatalf("undecided after the clicks = %d, %v; want 0", n, err)
	}

	// The sweep drops every proposal of the task and leaves the decided.
	if ok, err := s.PutPlanProofs(ctx, "t-ho", 2, []PlanProof{
		{Idx: 3, ID: "sweep_me", Origin: ProofOriginHoldout, Claim: "swept", Inputs: "i", Expected: "e", State: ProofProposed},
	}); err != nil || !ok {
		t.Fatalf("round 2 put: %v %v", ok, err)
	}
	if err := s.SweepPlanProofs(ctx, "t-ho"); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	rows, _ = s.PlanProofs(ctx, "t-ho")
	if len(rows) != 3 || rows[0].State != ProofOkayed || rows[2].State != ProofDropped {
		t.Fatalf("rows after the sweep = %+v; want idx 1 okayed, idx 3 dropped", rows)
	}

	// A criterion's proof filed at a round is no hold-out of it: the
	// round's proposals still store.
	if err := s.FilePlanProofs(ctx, "t-ho", []PlanProof{{Round: 3, ID: "green_login", Origin: ProofOriginCriterion, Criterion: "green_login",
		Path: "proofs/green_login/green_login_test.go", Suite: "./proofs/green_login", Name: "TestGreenLogin", Code: "package green_login"}}); err != nil {
		t.Fatalf("file a criterion's proof: %v", err)
	}
	if ok, err := s.PutPlanProofs(ctx, "t-ho", 3, []PlanProof{
		{Idx: 5, ID: "late_gap", Origin: ProofOriginHoldout, Claim: "c", Inputs: "i", Expected: "e", State: ProofProposed},
	}); err != nil || !ok {
		t.Fatalf("round 3 put beside a criterion's proof: %v %v, want true", ok, err)
	}

	// A stored row opens once; a row in any other state does not open.
	if _, err := s.db.ExecContext(ctx, `UPDATE plan_proofs SET state = 'stored', path = 'proofs/door_state/door_state_test.go',
		suite = './proofs/door_state', name = 'TestDoorState', code = 'package door_state' WHERE task_id = 't-ho' AND idx = 1`); err != nil {
		t.Fatal(err)
	}
	for i, want := range []bool{true, false} {
		if ok, err := s.OpenPlanProof(ctx, "t-ho", 1); err != nil || ok != want {
			t.Fatalf("open %d of a stored row = %v, %v; want %v", i+1, ok, err, want)
		}
	}
	before, err := s.PlanProofs(ctx, "t-ho")
	if err != nil || before[0].Idx != 1 || before[0].State != ProofOpened {
		t.Fatalf("rows after the open = %+v, %v; want idx 1 opened", before, err)
	}
	filed := slices.IndexFunc(before, func(pp PlanProof) bool { return pp.State == ProofFiled })
	if filed < 0 {
		t.Fatalf("rows = %+v, want a filed one", before)
	}
	if ok, err := s.OpenPlanProof(ctx, "t-ho", before[filed].Idx); err != nil || ok {
		t.Fatalf("open of a filed row = %v, %v; want false", ok, err)
	}
	if after, err := s.PlanProofs(ctx, "t-ho"); err != nil || !slices.Equal(after, before) {
		t.Fatalf("rows after the open of a filed row = %+v, %v; want them as they were", after, err)
	}

	// The review model's judgment lands on its row with its flag, found by
	// idx; a row the plan does not hold stores no judgment of the call.
	judged := before[0]
	judged.Judgment, judged.Blocker, judged.JudgmentReason, judged.Recommendation, judged.Flag = JudgmentCannotPass, BlockerOutside,
		"No card changes the door.", "Add a card for the door.", ProofFlagUnrunnable
	if err := s.JudgePlanProofs(ctx, "t-ho", []PlanProof{judged}); err != nil {
		t.Fatalf("judge: %v", err)
	}
	if after, err := s.PlanProofs(ctx, "t-ho"); err != nil || after[0] != judged || !slices.Equal(after[1:], before[1:]) {
		t.Fatalf("rows after the judgment = %+v, %v; want row 1 judged and the rest as they were", after, err)
	}
	if err := s.JudgePlanProofs(ctx, "t-ho", []PlanProof{judged, {Idx: 99, Judgment: JudgmentCanPass}}); err == nil {
		t.Fatal("a judgment of no row of the plan stored")
	}

	// A stored proof holds its test; a criterion's proof names its criterion.
	for constraint, insert := range map[string]string{
		"plan_proofs_file_check": `INSERT INTO plan_proofs (task_id, idx, round, id, origin, claim, state, suite, name, code)
			VALUES ('t-ho', 10, 1, 'no_path', 'hold-out', 'c', 'stored', './a', 'TestA', 'package a')`,
		"plan_proofs_origin_check": `INSERT INTO plan_proofs (task_id, idx, round, id, origin, claim, state)
			VALUES ('t-ho', 11, 1, 'no_criterion', 'criterion', 'c', 'proposed')`,
	} {
		if _, err := s.db.ExecContext(ctx, insert); err == nil || !strings.Contains(err.Error(), constraint) {
			t.Errorf("insert = %v, want %s", err, constraint)
		}
	}

	// The past reverts are the repository's last three, first lines only,
	// newest first.
	for i, o := range []string{"oldest revert stays out", "first revert line\nbody dropped", "second revert line",
		"\nonly the second line"} {
		if err := s.CreateTask(ctx, Task{ID: fmt.Sprintf("t-r%d", i), Status: "closed", Objective: o,
			Repository: "sf/r", Kind: "agent", Source: "revert", Track: "direct"}); err != nil {
			t.Fatal(err)
		}
	}
	if lines, err := s.PastReverts(ctx, "sf/r"); err != nil || !slices.Equal(lines, []string{"second revert line", "first revert line"}) {
		t.Fatalf("past reverts = %q, %v; want the last three's first lines, newest first, blanks skipped", lines, err)
	}
}

// The prover's rows: the open plans with filed cards and no prover, one
// prover per plan, a filing in place and its store with the flags.
func TestPGStoreProverRows(t *testing.T) {
	ctx := context.Background()
	s, err := OpenStore(ctx, schematest.DSN(t, "factoryd"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE tasks, plan_proofs, events CASCADE`); err != nil {
		t.Fatal(err)
	}
	plan := func(id string) Task {
		return Task{ID: id, Status: "done", Objective: "o", Repository: "sf/r", Kind: "agent", Source: "webhook", Track: policy.TrackPlan}
	}
	card := func(id, parent string) Task {
		return Task{ID: id, Status: "queued", Objective: "o", Repository: "sf/r", Kind: "agent", Source: SourcePlan, Parent: parent, PlanKey: "a", Track: "direct"}
	}
	for _, task := range []Task{plan("t-plan"), plan("t-bare"), plan("t-closed"), card("t-c", "t-plan"), card("t-cc", "t-closed")} {
		if err := s.CreateTask(ctx, task); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Record(ctx, Event{Repository: "sf/r", TaskID: "t-closed", Kind: EventPlanClosed, Actor: FactoryDecider, Via: ViaFactoryd,
		Detail: map[string]any{"criteria": 1}}); err != nil {
		t.Fatal(err)
	}
	if ids, err := s.PlansOwedProofs(ctx); err != nil || !slices.Equal(ids, []string{"t-plan"}) {
		t.Fatalf("plans owed proofs = %q, %v; want t-plan", ids, err)
	}
	prover := Task{ID: "t-prove", Status: "queued", Objective: "o", Repository: "sf/r", Kind: "agent", Source: SourceProver, Parent: "t-plan",
		RequiredCapabilities: []string{policy.ClassProver}, Track: "direct"}
	first, err := s.OpenReportTask(ctx, prover)
	if err != nil {
		t.Fatal(err)
	}
	prover.ID = "t-prove-2"
	if again, err := s.OpenReportTask(ctx, prover); err != nil || again.ID != first.ID || first.ID != "t-prove" {
		t.Fatalf("open the prover twice = %s then %s, %v; want t-prove both times", first.ID, again.ID, err)
	}
	// a plan whose prover ran stays among them: the pass reads its proofs
	// to see what a replan left without a test
	if ids, err := s.PlansOwedProofs(ctx); err != nil || !slices.Equal(ids, []string{"t-plan"}) {
		t.Fatalf("plans owed proofs after the prover opened = %q, %v; want t-plan", ids, err)
	}

	if ok, err := s.PutPlanProofs(ctx, "t-plan", 1, []PlanProof{{Idx: 2, ID: "key_log", Origin: ProofOriginHoldout, Claim: "Every key turn lands in the log",
		Inputs: "three turns of key 7", Expected: "three log rows", State: ProofProposed}}); err != nil || !ok {
		t.Fatalf("put: %v %v", ok, err)
	}
	if err := s.DecidePlanProof(ctx, "t-plan", 1, 2, ProofOkayed); err != nil {
		t.Fatal(err)
	}
	filing := func(code string) []PlanProof {
		return []PlanProof{
			{Round: 1, ID: "a", Origin: ProofOriginCriterion, Criterion: "a", Claim: "c", Inputs: "i", Expected: "e", State: ProofFiled,
				Path: "proofs/a/a_test.go", Suite: "./proofs/a", Name: "TestA", Code: code},
			{Idx: 2, Origin: ProofOriginHoldout, State: ProofFiled, Path: "proofs/key_log/key_log_test.go", Suite: "./proofs/key_log", Name: "TestKeyLog",
				Code: "package key_log", Result: proofMissing, Output: "no test TestKeyLog", Flag: ProofFlagUnrunnable},
		}
	}
	if err := s.FilePlanProofs(ctx, "t-plan", filing("package a")); err != nil {
		t.Fatal(err)
	}
	// the judgment of the first filing's run, which the second filing drops:
	// its run at main is another
	for _, pp := range []PlanProof{{Idx: 2, Judgment: JudgmentCannotPass, Blocker: BlockerOutside, JudgmentReason: "No card changes it.",
		Recommendation: "Add a card.", Flag: ProofFlagUnrunnable}, {Idx: 3, Judgment: JudgmentCanPass, JudgmentReason: "The a card does it."}} {
		if err := s.JudgePlanProofs(ctx, "t-plan", []PlanProof{pp}); err != nil {
			t.Fatal(err)
		}
	}
	again := filing("package a // v2")
	again[0].Round, again[0].Claim, again[0].Inputs, again[0].Expected = 2, "c2", "i2", "e2"
	again[0].Result, again[0].Output = proofFailed, "want 400, got 404"
	if err := s.FilePlanProofs(ctx, "t-plan", again); err != nil {
		t.Fatal(err)
	}
	hold := PlanProof{Idx: 2, Round: 1, ID: "key_log", Origin: ProofOriginHoldout, Claim: "Every key turn lands in the log", Inputs: "three turns of key 7",
		Expected: "three log rows", State: ProofFiled, Path: "proofs/key_log/key_log_test.go", Suite: "./proofs/key_log", Name: "TestKeyLog", Code: "package key_log",
		Result: proofMissing, Output: "no test TestKeyLog", Flag: ProofFlagUnrunnable}
	crit := again[0]
	crit.Idx = 3
	if rows, err := s.PlanProofs(ctx, "t-plan"); err != nil || !slices.Equal(rows, []PlanProof{hold, crit}) {
		t.Fatalf("rows = %+v, %v; want\n%+v", rows, err, []PlanProof{hold, crit})
	}
	if err := s.FilePlanProofs(ctx, "t-plan", []PlanProof{{Idx: 9, Origin: ProofOriginHoldout, State: ProofFiled, Path: "p_test.go", Suite: "./p",
		Name: "TestP", Code: "package p"}}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a filing of no such hold-out = %v, want ErrNotFound", err)
	}
	if err := s.StorePlanProofs(ctx, "t-plan"); err != nil {
		t.Fatal(err)
	}
	hold.State, crit.State = ProofStored, ProofStored
	if rows, err := s.PlanProofs(ctx, "t-plan"); err != nil || !slices.Equal(rows, []PlanProof{hold, crit}) {
		t.Fatalf("rows after the store = %+v, %v; want\n%+v", rows, err, []PlanProof{hold, crit})
	}
}

func TestTouchedByPerson(t *testing.T) {
	ctx := context.Background()
	s, err := OpenStore(ctx, schematest.DSN(t, "factoryd"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE tasks, intake_events, events CASCADE`); err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"t-bot", "t-member", "t-park", "t-none"} {
		if err := s.CreateTask(ctx, Task{ID: id, Status: "waiting-human", Objective: "o", Repository: "sf/r", Kind: "human", IssueNumber: int64(10 + i)}); err != nil {
			t.Fatal(err)
		}
	}
	for _, e := range []IntakeEvent{
		{TaskID: "t-bot", Kind: "issue_comment", Author: "factory-bot", CommentID: 1},
		{TaskID: "t-bot", Kind: IntakeHandover, Author: FactoryDecider, CommentID: 2},
		{TaskID: "t-member", Kind: "issue_comment", Author: "factory-bot", CommentID: 3},
		{TaskID: "t-member", Kind: "issue_comment", Author: "sebastian", CommentID: 4},
	} {
		if _, err := s.InsertIntakeEvent(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Record(ctx, Event{Repository: "sf/r", TaskID: "t-park", Kind: EventQuestionAnswered, Actor: "sebastian", Via: ViaConsole}); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{"t-bot": false, "t-member": true, "t-park": true, "t-none": false} {
		if got, err := s.TouchedByPerson(ctx, id, "factory-bot"); err != nil || got != want {
			t.Errorf("TouchedByPerson(%s) = (%v, %v), want %v", id, got, err, want)
		}
	}
}

// A factory_closed row keeps its comment and waits for its confirmation:
// listed once older than the bound, oldest first, until confirmed; a
// confirmation is final, and no other kind of row is ever confirmed.
func TestFactoryCloseConfirmation(t *testing.T) {
	ctx := context.Background()
	s, err := OpenStore(ctx, schematest.DSN(t, "factoryd"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE tasks, intake_events CASCADE`); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateTask(ctx, Task{ID: "t-fc", Status: "in-review", Objective: "o", Repository: "sf/r", Kind: "agent", IssueNumber: 9, Track: "direct"}); err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, e := range []IntakeEvent{
		{TaskID: "t-fc", Kind: IntakeFactoryClosed, Author: "factoryd", CommentID: 9, Body: "closing: done"},
		{TaskID: "t-fc", Kind: IntakeFactoryClosed, Author: "factoryd", CommentID: 10, Body: "closing: also done"},
		{TaskID: "t-fc", Kind: "issue_comment", Author: "sebastian", CommentID: 11, Body: "hello"},
	} {
		id, err := s.InsertIntakeEvent(ctx, e)
		if err != nil || id == 0 {
			t.Fatalf("insert %s: id %d, err %v", e.Kind, id, err)
		}
		ids = append(ids, id)
	}
	got, err := s.UnconfirmedFactoryCloses(ctx, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != ids[0] || got[1].ID != ids[1] {
		t.Fatalf("unconfirmed = %+v, want rows %d then %d", got, ids[0], ids[1])
	}
	if e := got[0]; e.TaskID != "t-fc" || e.Kind != IntakeFactoryClosed || e.CommentID != 9 || e.Body != "closing: done" || e.CreatedAt.IsZero() {
		t.Fatalf("unconfirmed[0] = %+v", e)
	}
	if got, err := s.UnconfirmedFactoryCloses(ctx, 2*time.Minute, 10); err != nil || len(got) != 0 {
		t.Fatalf("a row made now, olderThan 2m: %+v, %v", got, err)
	}
	if got, err := s.UnconfirmedFactoryCloses(ctx, 0, 1); err != nil || len(got) != 1 || got[0].ID != ids[0] {
		t.Fatalf("limit 1: %+v, %v", got, err)
	}
	if err := s.ConfirmFactoryClose(ctx, "t-fc", 9); err != nil {
		t.Fatal(err)
	}
	if err := s.ConfirmFactoryClose(ctx, "t-fc", 9); err != nil {
		t.Fatalf("second confirm: %v", err)
	}
	if err := s.ConfirmFactoryClose(ctx, "t-fc", 11); err != nil {
		t.Fatalf("confirm of a comment row: %v", err)
	}
	if err := s.ConfirmFactoryClose(ctx, "t-other", 10); err != nil {
		t.Fatalf("confirm of another task's issue: %v", err)
	}
	if err := s.ConfirmFactoryClose(ctx, "t-fc", 99); err != nil {
		t.Fatalf("confirm of a missing row: %v", err)
	}
	got, err = s.UnconfirmedFactoryCloses(ctx, 0, 10)
	if err != nil || len(got) != 1 || got[0].ID != ids[1] {
		t.Fatalf("after confirming %d: %+v, %v", ids[0], got, err)
	}
	var confirmed int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM intake_events WHERE confirmed_at IS NOT NULL`).Scan(&confirmed); err != nil || confirmed != 1 {
		t.Fatalf("confirmed rows = %d, err %v, want 1", confirmed, err)
	}
}

// The age bound waits for Forgejo's webhook of a close, which a close of a
// card with no issue (comment_id 0) never gets: such a row is listed at
// any age, one of an issue only past the bound. By hand, with the heal
// pass's two minutes: the issue-less row 10 seconds old is listed, issue
// #31's row 10 seconds old is not, and issue #32's row 3 minutes old is.
func TestAFactoryCloseWithNoIssueIsListedAtOnce(t *testing.T) {
	ctx := context.Background()
	s, err := OpenStore(ctx, schematest.DSN(t, "factoryd"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE tasks, intake_events CASCADE`); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateTask(ctx, Task{ID: "t-fc", Status: "in-review", Objective: "o", Repository: "sf/r", Kind: "agent", IssueNumber: 31, Track: "direct"}); err != nil {
		t.Fatal(err)
	}
	ids := map[int64]int64{}
	for issue, age := range map[int64]string{0: "10 seconds", 31: "10 seconds", 32: "3 minutes"} {
		id, err := s.InsertIntakeEvent(ctx, IntakeEvent{TaskID: "t-fc", Kind: IntakeFactoryClosed, Author: "factoryd", CommentID: issue, Body: "closing"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.ExecContext(ctx, `UPDATE intake_events SET created_at = now() - $2::interval WHERE id = $1`, id, age); err != nil {
			t.Fatal(err)
		}
		ids[issue] = id
	}
	got, err := s.UnconfirmedFactoryCloses(ctx, 2*time.Minute, 10)
	if err != nil {
		t.Fatal(err)
	}
	var listed []int64
	for _, e := range got {
		listed = append(listed, e.CommentID)
	}
	slices.Sort(listed)
	if !slices.Equal(listed, []int64{0, 32}) {
		t.Fatalf("listed the closes of issues %v, want [0 32] (rows %v)", listed, ids)
	}
}

// Migration 0027 on a real Postgres: a SigNoz alert row found again by its
// fingerprint (the newest one), its detail merged, and the verdict set once
// on a task's open alert rows only.
func TestPGStoreConfigRejectedAlert(t *testing.T) {
	dsn := schematest.DSN(t, "factoryd")
	ctx := context.Background()
	s, err := OpenStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE alerts`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertAlert(ctx, Alert{Kind: AlertSigNoz, Source: "5xx", TaskID: "t-alert", Fingerprint: "c1"}); err != nil {
		t.Fatal(err)
	}
	// a refused configuration commit is its own kind, keyed by the commit
	if _, ok, err := s.AlertByFingerprint(ctx, AlertConfigRejected, "c1"); err != nil || ok {
		t.Fatalf("config_rejected before any row: %v %v", ok, err)
	}
	rejected, err := s.InsertAlert(ctx, Alert{Kind: AlertConfigRejected, Source: "loader", Fingerprint: "c1", Detail: map[string]any{"commit": "c1"}})
	if err != nil {
		t.Fatalf("insert config_rejected: %v", err)
	}
	if err := s.SetAlertTask(ctx, rejected, "t-cfg", map[string]any{"issue": 41}); err != nil {
		t.Fatal(err)
	}
	a, ok, err := s.AlertByFingerprint(ctx, AlertConfigRejected, "c1")
	if err != nil || !ok || a.ID != rejected || a.Verdict != "" || a.TaskID != "t-cfg" || a.Detail["issue"] != float64(41) || a.Detail["commit"] != "c1" {
		t.Fatalf("config_rejected by fingerprint: %+v %v %v, want row %d open on t-cfg", a, ok, err, rejected)
	}
	if err := s.ResolveAlert(ctx, rejected, AlertGateBound, VerdictReal, "factoryd", nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("resolve as another kind = %v, want ErrNotFound", err)
	}
	if err := s.ResolveAlert(ctx, rejected, AlertConfigRejected, VerdictReal, "factoryd", map[string]any{"fixed_by": "c2"}); err != nil {
		t.Fatal(err)
	}
	a, _, _ = s.AlertByFingerprint(ctx, AlertConfigRejected, "c1")
	if a.Verdict != VerdictReal || a.ResolvedBy != "factoryd" || a.ResolvedAt == nil || a.Detail["fixed_by"] != "c2" {
		t.Fatalf("resolved config_rejected = %+v", a)
	}
}

// NewestAlertRows keeps each fingerprint's newest row of the kind, and that
// only when it names the namespace, oldest first: a fingerprint whose
// newest row names none is not listed by an older row that does. "" reads
// every namespace's.
func TestPGStoreNewestAlertRows(t *testing.T) {
	dsn := schematest.DSN(t, "factoryd")
	ctx := context.Background()
	s, err := OpenStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE alerts`); err != nil {
		t.Fatal(err)
	}
	insert := func(kind, fingerprint, namespace string) int64 {
		t.Helper()
		detail := map[string]any{"starts_at": "2026-10-15T09:00:00Z"}
		if namespace != "" {
			detail["namespace"] = namespace
		}
		id, err := s.InsertAlert(ctx, Alert{Kind: kind, Source: "r", Fingerprint: fingerprint, Detail: detail})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	insert(AlertSigNoz, "fp1", "demo-prod")
	fp1 := insert(AlertSigNoz, "fp1", "demo-prod")
	flux := insert(AlertSigNoz, "flux/demo-prod/demo-app", "demo-prod")
	insert(AlertSigNoz, "fp3", "demo-prod")
	fp3 := insert(AlertSigNoz, "fp3", "")
	fp4 := insert(AlertSigNoz, "fp4", "demo-staging")
	insert(AlertInfoRequest, "fp5", "demo-prod")
	got, err := s.NewestAlertRows(ctx, AlertSigNoz, "demo-prod")
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, a := range got {
		ids = append(ids, a.ID)
	}
	if want := []int64{fp1, flux}; !slices.Equal(ids, want) || got[1].Detail["starts_at"] != "2026-10-15T09:00:00Z" {
		t.Fatalf("rows %+v, want ids %v", got, want)
	}
	every, err := s.NewestAlertRows(ctx, AlertSigNoz, "")
	if err != nil {
		t.Fatal(err)
	}
	ids = nil
	for _, a := range every {
		ids = append(ids, a.ID)
	}
	if want := []int64{fp1, flux, fp3, fp4}; !slices.Equal(ids, want) {
		t.Fatalf("every namespace's rows %v, want %v", ids, want)
	}
}

func TestPGStoreSigNozAlerts(t *testing.T) {
	dsn := schematest.DSN(t, "factoryd")
	ctx := context.Background()
	s, err := OpenStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE alerts`); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.AlertByFingerprint(ctx, AlertSigNoz, "fp1"); err != nil || ok {
		t.Fatalf("before any row: %v %v", ok, err)
	}
	old, err := s.InsertAlert(ctx, Alert{Kind: AlertSigNoz, Source: "5xx", TaskID: "t-old", Fingerprint: "fp1", Detail: map[string]any{"issue": 3}})
	if err != nil {
		t.Fatal(err)
	}
	newest, err := s.InsertAlert(ctx, Alert{Kind: AlertSigNoz, Source: "5xx", TaskID: "t-new", Fingerprint: "fp1", Detail: map[string]any{"issue": 9}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertAlert(ctx, Alert{Kind: AlertSigNoz, Source: "p95", TaskID: "t-new", Fingerprint: "fp2"}); err != nil {
		t.Fatal(err)
	}
	a, ok, err := s.AlertByFingerprint(ctx, AlertSigNoz, "fp1")
	if err != nil || !ok || a.ID != newest || a.TaskID != "t-new" || a.Fingerprint != "fp1" || a.Detail["issue"] != float64(9) {
		t.Fatalf("by fingerprint: %+v %v %v, want row %d", a, ok, err, newest)
	}
	if err := s.MergeAlertDetail(ctx, newest, map[string]any{"resolved_at": "2026-09-28T20:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	a, _, _ = s.AlertByFingerprint(ctx, AlertSigNoz, "fp1")
	if a.Detail["issue"] != float64(9) || a.Detail["resolved_at"] != "2026-09-28T20:00:00Z" {
		t.Fatalf("merged detail %v", a.Detail)
	}
	if err := s.JudgeTaskAlerts(ctx, "t-new", AlertSigNoz, VerdictReal, "merge"); err != nil {
		t.Fatal(err)
	}
	if err := s.JudgeTaskAlerts(ctx, "t-new", AlertSigNoz, VerdictNoise, "sebastian"); err != nil {
		t.Fatal(err)
	}
	counts, err := s.AlertCounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(counts, func(a, b AlertCount) int { return strings.Compare(a.Verdict, b.Verdict) })
	if want := []AlertCount{{"alert", "open", 1}, {"alert", "real", 2}}; !reflect.DeepEqual(counts, want) {
		t.Fatalf("counts %v, want %v (row %d stays open)", counts, want, old)
	}
}

// Migration 0028 on a real Postgres: a report task opens once per parent
// and source, keeps its parent, and is found again; a screening alert is
// judged apart from the task's SigNoz alerts.
func TestPGStoreReportTasksAndScreeningAlerts(t *testing.T) {
	dsn := schematest.DSN(t, "factoryd")
	ctx := context.Background()
	s, err := OpenStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE tasks, alerts CASCADE`); err != nil {
		t.Fatal(err)
	}
	parent := Task{ID: "t-parent", RiskClass: "standard", BudgetEUR: 2, Status: "queued", Objective: "o", Repository: "sf/r", IssueNumber: 5, Source: "webhook", Track: "direct"}
	if err := s.CreateTask(ctx, parent); err != nil {
		t.Fatal(err)
	}
	report := Task{ID: "t-report", RiskClass: "standard", BudgetEUR: 2, Status: "queued", Objective: "o", Repository: "sf/r", Source: SourceScreening,
		Parent: "t-parent", RequiredCapabilities: []string{"analyzer"}, Track: "direct"}
	got, err := s.OpenReportTask(ctx, report)
	if err != nil || got.ID != "t-report" || got.Parent != "t-parent" || got.RequiredCapabilities[0] != "analyzer" {
		t.Fatalf("open: %+v %v", got, err)
	}
	again := report
	again.ID = "t-other"
	if got, err := s.OpenReportTask(ctx, again); err != nil || got.ID != "t-report" {
		t.Fatalf("open again: %+v %v, want the first row", got, err)
	}
	if _, ok, _ := s.Task(ctx, "t-other"); ok {
		t.Fatal("a second report row exists")
	}
	if got, ok, err := s.ReportOf(ctx, "t-parent", SourceScreening); err != nil || !ok || got.ID != "t-report" {
		t.Fatalf("report of: %+v %v %v", got, ok, err)
	}
	prover := report
	prover.ID, prover.Source = "t-prover", SourceProver
	if got, err := s.OpenReportTask(ctx, prover); err != nil || got.ID != "t-prover" {
		t.Fatalf("open prover: %+v %v, want a second row", got, err)
	}
	prover.ID = "t-prover-2"
	if got, err := s.OpenReportTask(ctx, prover); err != nil || got.ID != "t-prover" {
		t.Fatalf("open prover again: %+v %v, want the first prover row", got, err)
	}
	if _, ok, _ := s.Task(ctx, "t-prover-2"); ok {
		t.Fatal("a second prover row exists")
	}
	if got, ok, err := s.ReportOf(ctx, "t-parent", SourceProver); err != nil || !ok || got.ID != "t-prover" {
		t.Fatalf("prover report of: %+v %v %v", got, ok, err)
	}
	if _, ok, err := s.ReportOf(ctx, "t-parent", "webhook"); err != nil || ok {
		t.Fatalf("no report of another source: %v %v", ok, err)
	}
	if p, _, _ := s.Task(ctx, "t-parent"); p.Parent != "" {
		t.Fatalf("parent's parent = %q", p.Parent)
	}
	if _, err := s.InsertAlert(ctx, Alert{Kind: AlertScreening, Source: "outside account", TaskID: "t-parent"}); err != nil {
		t.Fatal(err)
	}
	// a retried screening finds its row: no second one, id 0
	if id, err := s.InsertAlert(ctx, Alert{Kind: AlertScreening, Source: "outside account", TaskID: "t-parent"}); err != nil || id != 0 {
		t.Fatalf("second screening alert: id %d, %v", id, err)
	}
	if _, err := s.InsertAlert(ctx, Alert{Kind: AlertSigNoz, Source: "5xx", TaskID: "t-parent", Fingerprint: "fp"}); err != nil {
		t.Fatal(err)
	}
	if err := s.JudgeTaskAlerts(ctx, "t-parent", AlertScreening, VerdictNoise, "sebastian"); err != nil {
		t.Fatal(err)
	}
	counts, err := s.AlertCounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(counts, func(a, b AlertCount) int { return strings.Compare(a.Kind, b.Kind) })
	if want := []AlertCount{{"alert", "open", 1}, {"screening", "noise", 1}}; !reflect.DeepEqual(counts, want) {
		t.Fatalf("counts %v, want %v", counts, want)
	}
	// a later answer's suspect verdict opens its own once the earlier one
	// is judged (item 132), and a retry still finds it
	if id, err := s.InsertAlert(ctx, Alert{Kind: AlertScreening, Source: "outside account", TaskID: "t-parent"}); err != nil || id == 0 {
		t.Fatalf("screening alert after the judged one: id %d, %v", id, err)
	}
	if id, err := s.InsertAlert(ctx, Alert{Kind: AlertScreening, Source: "outside account", TaskID: "t-parent"}); err != nil || id != 0 {
		t.Fatalf("second open screening alert: id %d, %v", id, err)
	}
}

// Settlement sets spent_eur to the task's ledger sum instead of adding its
// delta: a task whose spend predates the ledger holds LiteLLM's figure in
// spent_eur and no model row, so an added delta counted that spend twice
// (41 tasks at the final pass of 2026-09-29 20:38:20Z). Each call reports
// whether it changed the task's spend.
func TestPGStoreSettlesSpendFromTheLedger(t *testing.T) {
	dsn := schematest.DSN(t, "factoryd")
	ctx := context.Background()
	s, err := OpenStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, tk := range []Task{
		{ID: "pre-final", BudgetEUR: 2, SpentEUR: 0.5, Status: "done", Track: "direct"},
		{ID: "pre-window", BudgetEUR: 2, SpentEUR: 0.5, Status: "done", Track: "direct"},
		{ID: "same", BudgetEUR: 2, SpentEUR: 0.25, Status: "done", Track: "direct"},
	} {
		if err := s.CreateTask(ctx, tk); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE tasks SET finished_at = now() - interval '3 hours' WHERE id IN ('pre-final', 'pre-window', 'same');
		INSERT INTO ledger (task_id, kind, ref, eur) VALUES ('same', 'model', 'small', 0.25)`); err != nil {
		t.Fatal(err)
	}
	spent := func(id string) float64 {
		t.Helper()
		got, _, err := s.Task(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return got.SpentEUR
	}

	// no model row: the whole 0.5 is booked as the settlement, and spent_eur
	// is that row, not 0.5 + 0.5
	if changed, err := s.SettleSpendFinal(ctx, "pre-final", 0.5); err != nil || !changed {
		t.Fatalf("SettleSpendFinal(pre-final) = (%v, %v), want (true, nil)", changed, err)
	}
	if got := spent("pre-final"); math.Abs(got-0.5) > 1e-9 {
		t.Fatalf("pre-final spent = %v, want 0.5 (its ledger sum)", got)
	}
	// inside the window likewise: 0.625 booked, spent 0.625, not 1.125
	if changed, err := s.SettleSpend(ctx, "pre-window", 0.625); err != nil || !changed {
		t.Fatalf("SettleSpend(pre-window) = (%v, %v), want (true, nil)", changed, err)
	}
	if got := spent("pre-window"); math.Abs(got-0.625) > 1e-9 {
		t.Fatalf("pre-window spent = %v, want 0.625 (its ledger sum)", got)
	}
	// the same figure again books nothing and changes nothing
	if changed, err := s.SettleSpend(ctx, "pre-window", 0.625); err != nil || changed {
		t.Fatalf("second SettleSpend(pre-window) = (%v, %v), want (false, nil)", changed, err)
	}
	// LiteLLM's figure equal to the booked model spend: settled, unchanged
	if changed, err := s.SettleSpendFinal(ctx, "same", 0.25); err != nil || changed {
		t.Fatalf("SettleSpendFinal(same) = (%v, %v), want (false, nil)", changed, err)
	}
	if got := spent("same"); math.Abs(got-0.25) > 1e-9 {
		t.Fatalf("same spent = %v, want 0.25", got)
	}
}

// Card 10 of sf/app, filed at 10:00, waits for a slot from 11:00. Card 13,
// filed after it, was admitted at 11:50 and card 12 at 12:00: 13 went
// ahead first. Card 11, filed after it, was admitted at 10:45, before the
// wait. Card 5, filed before it, was admitted at 11:30, which passes over
// card 10 only when it is a resumed card. The main-fix card takes no slot
// and another project's card is not its queue's.
func TestPGStorePassedOverReadsTheCardAhead(t *testing.T) {
	ctx := context.Background()
	s, err := OpenStore(ctx, schematest.DSN(t, "passed_over"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer s.Close()
	at := func(h, m int) time.Time { return time.Date(2026, 12, 3, h, m, 0, 0, time.UTC) }
	for _, c := range []struct {
		id, repository, source string
		issue                  int64
		filed, admitted        time.Time
	}{
		{"w", "sf/app", "webhook", 10, at(10, 0), time.Time{}},
		{"a", "sf/app", "webhook", 5, at(9, 0), at(11, 30)},
		{"b", "sf/app", "webhook", 11, at(10, 30), at(10, 45)},
		{"c", "sf/app", "webhook", 12, at(10, 40), at(12, 0)},
		{"d", "sf/app", "webhook", 13, at(10, 50), at(11, 50)},
		{"e", "sf/app", SourceMainFix, 14, at(10, 55), at(11, 10)},
		{"f", "sf/other", "webhook", 15, at(10, 56), at(11, 5)},
	} {
		if err := s.CreateTask(ctx, Task{ID: c.id, Kind: "agent", Track: policy.TrackDirect, Repository: c.repository, Source: c.source, IssueNumber: c.issue, Status: "running", Objective: "o"}); err != nil {
			t.Fatal(err)
		}
		var admitted any
		if !c.admitted.IsZero() {
			admitted = c.admitted
		}
		if _, err := s.db.ExecContext(ctx, `UPDATE tasks SET created_at = $2, admitted_at = $3 WHERE id = $1`, c.id, c.filed, admitted); err != nil {
			t.Fatal(err)
		}
	}
	w, _, err := s.Task(ctx, "w")
	if err != nil {
		t.Fatal(err)
	}
	if issue, err := s.PassedOver(ctx, w, at(11, 0)); err != nil || issue != 13 {
		t.Fatalf("PassedOver = %d, %v; want card 13 ahead", issue, err)
	}
	resumed := at(11, 0)
	w.ResumedAt = &resumed
	if issue, err := s.PassedOver(ctx, w, at(11, 0)); err != nil || issue != 5 {
		t.Fatalf("PassedOver of the resumed card = %d, %v; want card 5 ahead", issue, err)
	}
}

// SpendAndCallsBetween sums the call costs of a task's audit rows in
// [from, to), whatever their kind, and counts the rows, one without a
// cost too: 0.25 + 0.10 over five rows of t1. The agent's call at 00:41
// alone was allowed: the check-in's and the tool's are not the agent's
// model calls, the one its caller left is no refusal, and the gateway
// refused the one at 00:42 at the project cap. The rows at 00:40:59 and
// at the window's end, 00:55, and t2's lie outside.
func TestPGStoreSpendAndCallsBetweenReadsTheWindow(t *testing.T) {
	ctx := context.Background()
	s, err := OpenStore(ctx, schematest.DSN(t, "spend_between"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE audit;
		INSERT INTO audit (task_id, decision, reason, kind, tool, call_cost_eur, ts) VALUES
		('t1', 'allowed', '', 'agent', '', 0.40, '2026-11-01 00:40:59Z'),
		('t1', 'allowed', '', 'agent', '', 0.25, '2026-11-01 00:41:00Z'),
		('t1', 'client_canceled', 'caller left', 'agent', '', NULL, '2026-11-01 00:41:30Z'),
		('t1', 'refused_project_cap', 'no headroom', 'agent', '', NULL, '2026-11-01 00:42:00Z'),
		('t1', 'allowed', '', 'checkin', '', 0.10, '2026-11-01 00:50:00Z'),
		('t1', 'allowed', '', 'agent', 'web_fetch', NULL, '2026-11-01 00:54:59Z'),
		('t1', 'allowed', '', 'agent', '', 0.07, '2026-11-01 00:55:00Z'),
		('t2', 'allowed', '', 'agent', '', 1.00, '2026-11-01 00:45:00Z')`); err != nil {
		t.Fatalf("seed the audit rows: %v", err)
	}
	from, to := time.Date(2026, 11, 1, 0, 41, 0, 0, time.UTC), time.Date(2026, 11, 1, 0, 55, 0, 0, time.UTC)
	if w, err := s.SpendAndCallsBetween(ctx, "t1", from, to); err != nil || math.Abs(w.EUR-0.35) > 1e-9 || w.Calls != 5 || w.Answered != 1 || w.Refused != policy.RefusedProjectCap {
		t.Fatalf("SpendAndCallsBetween t1 = %+v, %v; want 0.35 over 5 rows, 1 answered, refused at the project cap", w, err)
	}
	if w, err := s.SpendAndCallsBetween(ctx, "t3", from, to); err != nil || w != (CallWindow{}) {
		t.Fatalf("SpendAndCallsBetween of a task with no row = %+v, %v; want 0 over 0 rows", w, err)
	}
}

// NewestCallAt is the time of a task's newest audit row, whatever its
// kind: t1's at 00:55, and the zero time for t3, which has none.
func TestPGStoreNewestCallAtReadsTheNewestRow(t *testing.T) {
	ctx := context.Background()
	s, err := OpenStore(ctx, schematest.DSN(t, "newest_call"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE audit;
		INSERT INTO audit (task_id, decision, reason, kind, tool, call_cost_eur, ts) VALUES
		('t1', 'allowed', '', 'agent', '', 0.40, '2026-11-01 00:40:59Z'),
		('t1', 'refused_budget', '', 'agent', '', NULL, '2026-11-01 00:55:00Z'),
		('t1', 'allowed', '', 'checkin', '', 0.10, '2026-11-01 00:50:00Z'),
		('t2', 'allowed', '', 'agent', '', 1.00, '2026-11-01 01:45:00Z')`); err != nil {
		t.Fatalf("seed the audit rows: %v", err)
	}
	if at, err := s.NewestCallAt(ctx, "t1"); err != nil || !at.Equal(time.Date(2026, 11, 1, 0, 55, 0, 0, time.UTC)) {
		t.Fatalf("NewestCallAt t1 = %s, %v; want 2026-11-01 00:55 UTC", at, err)
	}
	if at, err := s.NewestCallAt(ctx, "t3"); err != nil || !at.IsZero() {
		t.Fatalf("NewestCallAt of a task with no row = %s, %v; want the zero time", at, err)
	}
}

// The month is the UTC calendar month over the ledger, standing lines left
// out, whatever the session's zone; the cap counts as reached at the
// month's newest refused_month_cap of a model call. Hand-derived at
// 2026-10-01 05:00 UTC (2026-09-30 22:00 in Los Angeles): 30 on 2026-09-30
// and a standing 10 do not count, 0.03 on 2026-10-01 and 0.01 on
// 2026-10-02 do: 0.04.
func TestPGStoreMonthCap(t *testing.T) {
	u, err := url.Parse(schematest.DSN(t, "factoryd"))
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("timezone", "America/Los_Angeles")
	u.RawQuery = q.Encode()
	ctx := context.Background()
	s, err := OpenStore(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE alerts, ledger, audit;
		INSERT INTO ledger (task_id, day, kind, ref, eur) VALUES
			('sep', '2026-09-30', 'model', 'x', 30),
			('oct1', '2026-10-01', 'model', 'x', 0.03),
			('standing:sf/app', '2026-10-01', 'standing', 'resource/1', 10),
			('oct2', '2026-10-02', 'model', 'x', 0.01);
		INSERT INTO audit (task_id, decision, reason, tool, ts) VALUES
			('u', 'refused_month_cap', 'last month', '', '2026-09-30 23:59:59Z'),
			('r', 'refused_month_cap', 'the reservation exceeds the month''s remaining headroom', 'commission_server', '2026-10-01 00:10:00Z'),
			('t', 'refused_day_cap', 'the day', '', '2026-10-01 00:20:00Z')`); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 10, 1, 5, 0, 0, 0, time.UTC)
	m, err := s.MonthSpend(ctx, at)
	if err != nil || m.Month != "2026-10" || math.Abs(m.EUR-0.04) > 1e-12 || m.Refusal != "" || !m.RefusedAt.IsZero() {
		t.Fatalf("MonthSpend = (%+v, %v), want 2026-10, 0.04 EUR, no model call refused", m, err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO audit (task_id, decision, reason, ts) VALUES
		('t', 'refused_month_cap', 'the month', '2026-10-01 00:30:00Z'), ('t', 'refused_month_cap', 'later', '2026-10-01 00:40:00Z')`); err != nil {
		t.Fatal(err)
	}
	if m, err := s.MonthSpend(ctx, at); err != nil || m.Refusal != "later" || !m.RefusedAt.Equal(time.Date(2026, 10, 1, 0, 40, 0, 0, time.UTC)) {
		t.Fatalf("MonthSpend after a model call's refusal = (%+v, %v), want the month's newest, later at 00:40", m, err)
	}
	if _, err := s.InsertAlert(ctx, Alert{Kind: AlertMonthCap, Source: "100", Fingerprint: "2026-10/100/544", Verdict: VerdictReal, ResolvedBy: "factoryd"}); err != nil {
		t.Fatal(err)
	}
	row, _, _ := s.AlertByFingerprint(ctx, AlertMonthCap, "2026-10/100/544")
	if _, ok, err := s.AlertByTask(ctx, AlertMonthCap, "card-1"); err != nil || ok {
		t.Fatalf("AlertByTask before the link = (%v, %v), want none", ok, err)
	}
	if err := s.SetAlertTask(ctx, row.ID, "card-1", map[string]any{"issue": 7}); err != nil {
		t.Fatal(err)
	}
	if a, ok, err := s.AlertByTask(ctx, AlertMonthCap, "card-1"); err != nil || !ok || a.ID != row.ID || a.Fingerprint != "2026-10/100/544" {
		t.Fatalf("AlertByTask = (%+v, %v, %v), want alert %d", a, ok, err, row.ID)
	}
	if r, err := s.CapRefusal(ctx, "t", time.Date(2026, 10, 1, 0, 35, 0, 0, time.UTC)); err != nil || r == nil || r.Refusal != (policy.Refusal{Decision: policy.RefusedMonthCap, Reason: "later"}) {
		t.Fatalf("t's refusal since 00:35 = (%+v, %v), want later", r, err)
	}
	// the month's cap before the day's, which resets on its own
	if r, err := s.CapRefusal(ctx, "t", time.Date(2026, 10, 1, 0, 15, 0, 0, time.UTC)); err != nil || r == nil || r.Refusal != (policy.Refusal{Decision: policy.RefusedMonthCap, Reason: "later"}) {
		t.Fatalf("t's refusal since 00:15 = (%+v, %v), want later", r, err)
	}
	if r, err := s.CapRefusal(ctx, "t", time.Date(2026, 10, 1, 0, 45, 0, 0, time.UTC)); err != nil || r != nil {
		t.Fatalf("t's refusal since 00:45 = %+v, %v, want none", r, err)
	}
	// a reservation's worst case is refused while model calls still fit:
	// no session is capped by it
	if r, err := s.CapRefusal(ctx, "r", time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)); err != nil || r != nil {
		t.Fatalf("r's refusal = (%+v, %v), want none: a tool call's", r, err)
	}
	if r, err := s.CapRefusal(ctx, "v", time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)); err != nil || r != nil {
		t.Fatalf("v's refusal = %+v, %v, want none", r, err)
	}
	// the project's cap is read beside the month's, the newer of the two,
	// and before a newer day cap's
	if _, err := s.db.ExecContext(ctx, `INSERT INTO audit (task_id, decision, reason, ts) VALUES
		('p', 'refused_month_cap', 'the month', '2026-10-01 00:50:00Z'), ('p', 'refused_project_cap', 'the project', '2026-10-01 00:55:00Z'),
		('p', 'refused_budget', 'the task', '2026-10-01 00:58:00Z'), ('p', 'refused_day_cap', 'the day', '2026-10-01 00:59:00Z')`); err != nil {
		t.Fatal(err)
	}
	if r, err := s.CapRefusal(ctx, "p", time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)); err != nil || r == nil || r.Refusal != (policy.Refusal{Decision: policy.RefusedProjectCap, Reason: "the project"}) {
		t.Fatalf("p's refusal = (%+v, %v), want the project's", r, err)
	}
	// a task the day cap alone refused: its newest, with its time, whose
	// UTC day turns at 2026-10-02 00:00 UTC though the session's zone is
	// still on 2026-10-01 16:20
	if _, err := s.db.ExecContext(ctx, `INSERT INTO audit (task_id, decision, reason, ts) VALUES
		('d', 'refused_day_cap', 'first', '2026-10-01 23:10:00Z'), ('d', 'refused_day_cap', 'second', '2026-10-01 23:20:00Z')`); err != nil {
		t.Fatal(err)
	}
	r, err := s.CapRefusal(ctx, "d", time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC))
	if err != nil || r == nil || r.Refusal != (policy.Refusal{Decision: policy.RefusedDayCap, Reason: "second"}) || !r.At.Equal(time.Date(2026, 10, 1, 23, 20, 0, 0, time.UTC)) || r.Allowed {
		t.Fatalf("d's refusal = (%+v, %v), want the day cap's second at 23:20 UTC, no call allowed", r, err)
	}
	if got := dayTurn(r.At); !got.Equal(time.Date(2026, 10, 2, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("the day of %v turns at %v, want 2026-10-02 00:00 UTC", r.At, got)
	}
	// an agent's call allowed before the refusal: the session made calls;
	// a supervisor's allowed call is no session's
	if _, err := s.db.ExecContext(ctx, `INSERT INTO audit (task_id, decision, reason, kind, ts) VALUES
		('e', 'allowed', '', 'supervisor', '2026-10-01 22:00:00Z'), ('e', 'refused_day_cap', 'the day', 'agent', '2026-10-01 22:10:00Z'),
		('f', 'allowed', '', 'agent', '2026-10-01 22:00:00Z'), ('f', 'refused_day_cap', 'the day', 'agent', '2026-10-01 22:10:00Z')`); err != nil {
		t.Fatal(err)
	}
	for id, allowed := range map[string]bool{"e": false, "f": true} {
		if r, err := s.CapRefusal(ctx, id, time.Date(2026, 10, 1, 21, 0, 0, 0, time.UTC)); err != nil || r == nil || r.Allowed != allowed {
			t.Fatalf("%s's refusal = (%+v, %v), want allowed %v", id, r, err, allowed)
		}
	}
	// a tool call refused at the day cap beside model calls that fit is no
	// cap of the session's
	if _, err := s.db.ExecContext(ctx, `INSERT INTO audit (task_id, decision, reason, tool, ts) VALUES
		('g', 'allowed', '', '', '2026-10-01 22:00:00Z'), ('g', 'refused_day_cap', 'web search worst case', 'web_search', '2026-10-01 22:05:00Z'),
		('g', 'allowed', '', '', '2026-10-01 22:10:00Z')`); err != nil {
		t.Fatal(err)
	}
	if r, err := s.CapRefusal(ctx, "g", time.Date(2026, 10, 1, 21, 0, 0, 0, time.UTC)); err != nil || r != nil {
		t.Fatalf("g's refusal = (%+v, %v), want none: only a tool call was refused", r, err)
	}
	month := m.Month
	// one alert per month and percent
	first, err := s.InsertAlert(ctx, Alert{Kind: AlertMonthCap, Source: "50", Fingerprint: month + "/50"})
	if err != nil || first == 0 {
		t.Fatalf("first 50 percent alert = %d, %v", first, err)
	}
	if again, err := s.InsertAlert(ctx, Alert{Kind: AlertMonthCap, Source: "50", Fingerprint: month + "/50"}); err != nil || again != 0 {
		t.Fatalf("second 50 percent alert = %d, %v, want 0", again, err)
	}
	if next, err := s.InsertAlert(ctx, Alert{Kind: AlertMonthCap, Source: "80", Fingerprint: month + "/80"}); err != nil || next == 0 {
		t.Fatalf("80 percent alert = %d, %v", next, err)
	}
	// SigNoz alerts share a fingerprint freely
	for range 2 {
		if id, err := s.InsertAlert(ctx, Alert{Kind: AlertSigNoz, Source: "5xx", Fingerprint: month + "/50"}); err != nil || id == 0 {
			t.Fatalf("SigNoz alert = %d, %v", id, err)
		}
	}
}

// monthStore is the factoryd test database with no ledger, audit, holds,
// alerts or resets, left without resets: a reset of the real clock's month
// would move the count of every test at an earlier time of it.
func monthStore(t *testing.T) *PGStore {
	t.Helper()
	ctx := context.Background()
	s, err := OpenStore(ctx, schematest.DSN(t, "factoryd"))
	if err != nil {
		t.Fatal(err)
	}
	wipe := func() {
		if _, err := s.db.ExecContext(ctx, `TRUNCATE alerts, ledger, audit, holds, cap_resets`); err != nil {
			t.Fatal(err)
		}
	}
	wipe()
	t.Cleanup(func() { wipe(); s.Close() })
	return s
}

// The month alarm counts from the month's newest reset, as the gateway's
// month headroom does, and reads that reset and the month's whole: 30 EUR
// and a model call refused at the cap before the reset leave the count at
// the 10 EUR booked after it, 40 in all, with no refusal; a refusal after
// the reset is the month's again. The press is
// the real clock's, the rows around it.
func TestMonthSpendFollowsReset(t *testing.T) {
	s, ctx := monthStore(t), context.Background()
	now := time.Now().UTC()
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	book := func(task string, at time.Time, eur float64) {
		t.Helper()
		if _, err := s.db.ExecContext(ctx, `INSERT INTO ledger (task_id, day, kind, ref, eur, created_at) VALUES ($1, $2, 'model', 'x', $3, $4)`,
			task, at.UTC().Format(policy.DateLayout), eur, at); err != nil {
			t.Fatal(err)
		}
	}
	refuse := func(reason string, at time.Time) {
		t.Helper()
		if _, err := s.db.ExecContext(ctx, `INSERT INTO audit (task_id, decision, reason, tool, ts) VALUES ('m', $1, $2, '', $3)`,
			policy.RefusedMonthCap, reason, at); err != nil {
			t.Fatal(err)
		}
	}
	book("m1", month, 30)
	refuse("before", month)
	if m, err := s.MonthSpend(ctx, now); err != nil || m.EUR != 30 || m.AllEUR != 30 || m.Refusal != "before" || !m.RefusedAt.Equal(month) || m.Reset != nil {
		t.Fatalf("before the reset = (%+v, %v), want 30 EUR, 30 in all, the refusal at the month's start and no reset", m, err)
	}
	r, err := s.ResetCap(ctx, policy.CapMonth, "", "sebastian", 0)
	if err != nil || r.BeforeEUR != 30 {
		t.Fatalf("reset = (%+v, %v), want 30 EUR before", r, err)
	}
	book("m2", r.At.Add(time.Millisecond), 10)
	if m, err := s.MonthSpend(ctx, r.At); err != nil || m.EUR != 10 || m.AllEUR != 40 || m.Refusal != "" || !m.RefusedAt.IsZero() || m.Reset == nil || *m.Reset != r {
		t.Fatalf("after the reset = (%+v, %v), want 10 EUR counted, 40 in all, no refusal and the reset %+v", m, err, r)
	}
	refuse("after", r.At.Add(2*time.Millisecond))
	if m, err := s.MonthSpend(ctx, r.At); err != nil || m.EUR != 10 || m.Refusal != "after" || !m.RefusedAt.Equal(r.At.Add(2*time.Millisecond)) {
		t.Fatalf("after a refusal past the reset = (%+v, %v), want 10 EUR and the refusal after it", m, err)
	}
}

// The shipped schema takes a premium reset, which ends the premium count
// alone: 20 EUR booked on Premium and 5 on another alias make a reset 20
// EUR before, and it is the premium cap's newest reset of the month. The
// press is the real clock's.
func TestPremiumResetPassesTheSchema(t *testing.T) {
	s, ctx := monthStore(t), context.Background()
	now := time.Now().UTC()
	for ref, eur := range map[string]float64{policy.Premium: 20, "x": 5} {
		if _, err := s.db.ExecContext(ctx, `INSERT INTO ledger (task_id, day, kind, ref, eur, created_at) VALUES ('p', $1, 'model', $2, $3, $4)`,
			now.Format(policy.DateLayout), ref, eur, now); err != nil {
			t.Fatal(err)
		}
	}
	r, err := s.ResetCap(ctx, policy.CapPremium, "", "sebastian", 0)
	if err != nil || r.Cap != policy.CapPremium || r.BeforeEUR != 20 {
		t.Fatalf("reset = (%+v, %v), want the premium's, 20 EUR before", r, err)
	}
	if n, err := s.NewestCapReset(ctx, policy.CapPremium, "", r.At); err != nil || n == nil || *n != r {
		t.Fatalf("the newest premium reset = (%+v, %v), want %+v", n, err, r)
	}
}

// A session got a model answer when the gateway booked one of its agent's
// calls allowed: a supervisor's call, a refused call and an earlier session's
// do not count.
func TestPGStoreModelAnswered(t *testing.T) {
	ctx := context.Background()
	s, err := OpenStore(ctx, schematest.DSN(t, "factoryd_answered"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE audit;
		INSERT INTO audit (task_id, decision, reason, kind, ts) VALUES
		('a', 'allowed', '', 'supervisor', '2026-10-15 10:00:00Z'),
		('b', 'refused_budget', 'the task', 'agent', '2026-10-15 10:00:00Z'),
		('c', 'allowed', '', 'agent', '2026-10-15 10:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	at := func(h, m int) time.Time { return time.Date(2026, 10, 15, h, m, 0, 0, time.UTC) }
	for _, tc := range []struct {
		task  string
		since time.Time
		want  bool
	}{
		{"a", at(9, 0), false}, {"b", at(9, 0), false}, {"c", at(9, 0), true}, {"c", at(10, 0), true}, {"c", at(10, 1), false}, {"nobody", at(9, 0), false},
	} {
		if got, err := s.ModelAnswered(ctx, tc.task, tc.since); err != nil || got != tc.want {
			t.Errorf("ModelAnswered(%s, %v) = (%v, %v), want %v", tc.task, tc.since, got, err, tc.want)
		}
	}
}

// The provider answers a model again from the first call on its alias the
// gateway allowed after since, whichever card or purpose made it: a
// refused call, a tool's call, a call on another alias and one before
// since count not.
func TestPGStoreModelAnsweredSince(t *testing.T) {
	ctx := context.Background()
	s, err := OpenStore(ctx, schematest.DSN(t, "factoryd_answered_since"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE audit;
		INSERT INTO audit (task_id, decision, reason, kind, model_alias, tool, ts) VALUES
		('a', 'allowed', '', 'agent', 'big', '', '2026-11-18 04:59:00Z'),
		('b', 'error_upstream', 'status 429', 'agent', 'big', '', '2026-11-18 05:10:00Z'),
		('c', 'allowed', '', 'agent', 'big', 'web_search', '2026-11-18 05:20:00Z'),
		('d', 'allowed', '', 'agent', 'small', '', '2026-11-18 05:30:00Z'),
		('e', 'allowed', '', 'review', 'big', '', '2026-11-18 05:43:10Z'),
		('f', 'allowed', '', 'agent', 'big', '', '2026-11-18 05:50:00Z')`); err != nil {
		t.Fatal(err)
	}
	at := func(h, m, sec int) time.Time { return time.Date(2026, 11, 18, h, m, sec, 0, time.UTC) }
	for _, tc := range []struct {
		alias string
		since time.Time
		want  time.Time
	}{
		{"big", at(5, 0, 0), at(5, 43, 10)}, {"big", at(5, 45, 0), at(5, 50, 0)}, {"big", at(5, 50, 0), time.Time{}},
		{"small", at(5, 0, 0), at(5, 30, 0)}, {"premium", at(4, 0, 0), time.Time{}},
		// any alias: small's call at 05:30 is the first after 05:00
		{"", at(5, 0, 0), at(5, 30, 0)}, {"", at(5, 50, 0), time.Time{}},
	} {
		if got, err := s.ModelAnsweredSince(ctx, tc.alias, tc.since); err != nil || !got.Equal(tc.want) {
			t.Errorf("ModelAnsweredSince(%s, %v) = (%v, %v), want %v", tc.alias, tc.since, got, err, tc.want)
		}
	}
}

// A provider refusal is the first model call an agent made since the
// session began refused upstream or at a named provider limit, with no
// call of it allowed since: a call before the session, a tool's call and
// factoryd's own calls count not.
func TestPGStoreProviderRefusal(t *testing.T) {
	ctx := context.Background()
	s, err := OpenStore(ctx, schematest.DSN(t, "factoryd"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE audit;
		INSERT INTO audit (task_id, decision, reason, tool, kind, ts) VALUES
			('a', 'error_upstream', 'upstream 429', '', 'agent', '2026-10-11 05:00:01Z'),
			('a', 'error_upstream', 'upstream 429', '', 'agent', '2026-10-11 05:00:02Z'),
			('b', 'allowed', '', '', 'agent', '2026-10-11 05:00:01Z'),
			('b', 'error_upstream', 'upstream 429', '', 'agent', '2026-10-11 05:00:02Z'),
			('d', 'refused_budget', 'the task', '', 'agent', '2026-10-11 05:00:01Z'),
			('d', 'error_upstream', 'upstream 503', '', 'agent', '2026-10-11 05:00:02Z'),
			('e', 'allowed', '', '', 'agent', '2026-10-11 04:59:59Z'),
			('e', 'error_upstream', 'upstream 503', '', 'agent', '2026-10-11 05:00:01Z'),
			('e', 'allowed', '', 'web_search', 'agent', '2026-10-11 05:00:02Z'),
			('e', 'allowed', '', '', 'supervisor', '2026-10-11 05:00:03Z'),
			('f', 'error_upstream', 'upstream 429', '', 'agent', '2026-10-11 05:00:01Z'),
			('f', 'allowed', '', '', 'agent', '2026-10-11 05:00:02Z'),
			('g', 'refused_provider_limit', 'provider limit for class big: reset 2026-10-11T06:04:50Z: five hours', '', 'agent', '2026-10-11 05:00:01Z')`); err != nil {
		t.Fatal(err)
	}
	since := time.Date(2026, 10, 11, 5, 0, 0, 0, time.UTC)
	for _, want := range []struct{ task, decision, reason string }{
		{"a", "error_upstream", "upstream 429"},
		{"b", "", ""},
		{"c", "", ""},
		{"d", "", ""},
		{"e", "error_upstream", "upstream 503"},
		{"f", "", ""},
		{"g", "refused_provider_limit", "provider limit for class big: reset 2026-10-11T06:04:50Z: five hours"},
	} {
		decision, reason, ok, err := s.ProviderRefusal(ctx, want.task, since)
		if err != nil || ok != (want.reason != "") || decision != want.decision || reason != want.reason {
			t.Errorf("ProviderRefusal(%s) = %q, %q, %v, %v; want %q, %q", want.task, decision, reason, ok, err, want.decision, want.reason)
		}
	}
}

func (s *fakeStore) PutPlanQuestions(ctx context.Context, id string, revision int, qs []PlanQuestion) (bool, error) {
	k := fmt.Sprintf("%s %d", id, revision)
	if _, ok := s.questions[k]; ok {
		return false, nil
	}
	if s.questions == nil {
		s.questions = map[string][]PlanQuestion{}
		s.kinds = map[string][]string{}
	}
	s.questions[k] = slices.Clone(qs)
	s.kinds[k] = make([]string, len(qs))
	for i := range s.kinds[k] {
		s.kinds[k][i] = CatchQuestion
	}
	return true, nil
}

func (s *fakeStore) PutPlanConfirmation(ctx context.Context, id string, revision int, q PlanQuestion) (int, bool, error) {
	k := fmt.Sprintf("%s %d", id, revision)
	if slices.Contains(s.kinds[k], "confirmation") {
		return 0, false, nil
	}
	if s.questions == nil {
		s.questions = map[string][]PlanQuestion{}
		s.kinds = map[string][]string{}
	}
	s.questions[k] = append(s.questions[k], q)
	s.kinds[k] = append(s.kinds[k], "confirmation")
	return len(s.questions[k]), true, nil
}

func (s *fakeStore) PlanConfirmed(ctx context.Context, id string) (int, bool, error) {
	newest, answered := 0, false
	for k, kinds := range s.kinds {
		var revision int
		if _, err := fmt.Sscanf(strings.TrimPrefix(k, id+" "), "%d", &revision); err != nil || !strings.HasPrefix(k, id+" ") {
			continue
		}
		for i, kind := range kinds {
			if kind == "confirmation" && s.questions[k][i].Decision == DecisionConfirm && (!answered || revision > newest) {
				newest, answered = revision, true
			}
		}
	}
	return newest, answered, nil
}

func (s *fakeStore) PutPlanCatches(ctx context.Context, id string, revision int, kind, finder string, details []string) (bool, error) {
	if s.catches == nil {
		s.catches = map[string][]string{}
	}
	held := map[string]bool{}
	for k, ds := range s.catches {
		if strings.HasPrefix(k, fmt.Sprintf("%s %d %s ", id, revision, kind)) {
			for _, d := range ds {
				held[d] = true
			}
		}
	}
	k := fmt.Sprintf("%s %d %s %s", id, revision, kind, finder)
	added := false
	for _, d := range details {
		if !held[d] {
			s.catches[k] = append(s.catches[k], d)
			added = true
		}
	}
	return added, nil
}

func (s *fakeStore) PutCriteriaVerdicts(ctx context.Context, taskID, source, by string, rows []CriterionVerdict) error {
	if s.criteriaVerdicts == nil {
		s.criteriaVerdicts = map[string][]CriterionVerdict{}
	}
	replaced := map[string]bool{}
	for _, v := range rows {
		replaced[v.Criterion] = true
	}
	var out []CriterionVerdict
	for _, v := range s.criteriaVerdicts[taskID] {
		if v.Source != source || !replaced[v.Criterion] {
			out = append(out, v)
		}
	}
	for _, v := range rows {
		v.Source, v.DecidedBy = source, by
		out = append(out, v)
	}
	s.criteriaVerdicts[taskID] = out
	return nil
}

func (s *fakeStore) ClosePlanWithWaivers(ctx context.Context, plan, by string, prepare func(context.Context) (PlanClose, error)) error {
	t, ok := s.tasks[plan]
	switch _, stands := s.closed[plan]; {
	case !ok:
		return ErrNotFound
	case !ClosablePlan(t):
		return ErrNotDonePlan
	case stands:
		return ErrPlanClosed
	}
	pc, err := prepare(ctx)
	if err != nil {
		return err
	}
	if err := s.PutCriteriaVerdicts(ctx, pc.Home, CriteriaSourceApprover, by, pc.Waive); err != nil {
		return err
	}
	if pc.Closed != nil {
		if _, err := s.Record(ctx, *pc.Closed); err != nil {
			return err
		}
	}
	for _, kind := range criteriaKinds {
		if err := s.ResolveApprovals(ctx, plan, kind, "approved", by, pc.Words); err != nil {
			return err
		}
	}
	return nil
}

func (s *fakeStore) PutGateVerdicts(ctx context.Context, writer, taskID, source string, rows []CriterionVerdict, drop []string) error {
	if len(rows) == 0 && len(drop) == 0 {
		return nil
	}
	if w, ok := s.tasks[writer]; writer != "" && ok && Final(w.Status) && !(w.Status == "done" && w.MergeCommit != "") {
		return ErrCardEnded
	}
	if err := s.PutCriteriaVerdicts(ctx, taskID, source, FactoryDecider, rows); err != nil {
		return err
	}
	for _, id := range drop {
		if err := s.DeleteVerdictsButApprover(ctx, taskID, id); err != nil {
			return err
		}
	}
	return nil
}

func (s *fakeStore) DeleteVerdictsButApprover(ctx context.Context, taskID, criterion string) error {
	if s.criteriaVerdicts == nil {
		return nil
	}
	s.criteriaVerdicts[taskID] = slices.DeleteFunc(s.criteriaVerdicts[taskID], func(v CriterionVerdict) bool {
		return v.Source != CriteriaSourceApprover && v.Criterion == criterion
	})
	return nil
}

func (s *fakeStore) CriteriaVerdicts(ctx context.Context, taskID string) ([]CriterionVerdict, error) {
	return s.criteriaVerdicts[taskID], nil
}

func (s *fakeStore) CriteriaVerdictTasks(ctx context.Context) ([]string, error) {
	var ids []string
	for id, rows := range s.criteriaVerdicts {
		if len(rows) > 0 {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

func (s *fakeStore) PlanCatches(ctx context.Context, id string) ([]PlanCatch, error) {
	var out []PlanCatch
	for k, details := range s.catches {
		var cID string
		var rev int
		var kind, finder string
		if _, err := fmt.Sscanf(k, "%s %d %s %s", &cID, &rev, &kind, &finder); err != nil || cID != id {
			continue
		}
		for _, d := range details {
			out = append(out, PlanCatch{TaskID: id, Revision: rev, Kind: kind, Finder: finder, Detail: d})
		}
	}
	return out, nil
}

func (s *fakeStore) PlanQuestions(ctx context.Context, id string, revision int) ([]PlanQuestion, error) {
	k := fmt.Sprintf("%s %d", id, revision)
	qs := slices.Clone(s.questions[k])
	for i := range qs {
		if s.planKind(k, i) == QuestionConfirmation {
			qs[i].Kind = QuestionConfirmation
		}
	}
	return qs, nil
}

// planKind is question i's kind in the fake's two maps.
func (s *fakeStore) planKind(k string, i int) string {
	if kinds := s.kinds[k]; i < len(kinds) && kinds[i] == QuestionConfirmation {
		return QuestionConfirmation
	}
	return "question"
}

// planAnswered tells whether question i is answered: a confirmation by
// its decision, every other question by its answer.
func (s *fakeStore) planAnswered(k string, i int) bool {
	if s.planKind(k, i) == QuestionConfirmation {
		return s.questions[k][i].Decision != ""
	}
	return s.questions[k][i].Answer != ""
}

func (s *fakeStore) AnswerPlanQuestion(ctx context.Context, id string, revision, idx int, decision, answer, by string) error {
	k := fmt.Sprintf("%s %d", id, revision)
	qs := s.questions[k]
	switch {
	case idx < 1 || idx > len(qs):
		return ErrNotFound
	case s.planAnswered(k, idx-1):
		return ErrAnswered
	}
	qs[idx-1].Decision, qs[idx-1].Answer, qs[idx-1].AnsweredBy, qs[idx-1].AnsweredAt = decision, answer, by, time.Now()
	return nil
}

func (s *fakeStore) AnswerPlanQuestions(ctx context.Context, id string, revision int, answers []PlanAnswer, by string) error {
	k := fmt.Sprintf("%s %d", id, revision)
	qs := s.questions[k]
	for _, a := range answers {
		switch {
		case a.Idx < 1 || a.Idx > len(qs):
			return ErrNotFound
		case s.planAnswered(k, a.Idx-1):
			return ErrAnswered
		}
	}
	for _, a := range answers {
		qs[a.Idx-1].Decision, qs[a.Idx-1].Answer, qs[a.Idx-1].AnsweredBy, qs[a.Idx-1].AnsweredAt = a.Decision, a.Text, by, time.Now()
	}
	return nil
}

func (s *fakeStore) OpenPlanQuestions(ctx context.Context, id string, revision int) (int, error) {
	k := fmt.Sprintf("%s %d", id, revision)
	open := 0
	for i := range s.questions[k] {
		if !s.planAnswered(k, i) {
			open++
		}
	}
	return open, nil
}

func (s *fakeStore) ConfirmationIndex(ctx context.Context, id string, revision int) (int, bool, error) {
	for i, kind := range s.kinds[fmt.Sprintf("%s %d", id, revision)] {
		if kind == QuestionConfirmation {
			return i + 1, true, nil
		}
	}
	return 0, false, nil
}

func (s *fakeStore) PutPlanProofs(ctx context.Context, id string, round int, proposals []PlanProof) (bool, error) {
	for _, p := range s.proofs[id] {
		if p.Round == round && p.Origin == ProofOriginHoldout {
			return false, nil
		}
	}
	if s.proofs == nil {
		s.proofs = map[string][]PlanProof{}
	}
	for _, p := range proposals {
		p.Round = round
		s.proofs[id] = append(s.proofs[id], p)
	}
	return len(proposals) > 0, nil
}

func (s *fakeStore) PlanProofs(ctx context.Context, id string) ([]PlanProof, error) {
	return slices.Clone(s.proofs[id]), nil
}

func (s *fakeStore) UndecidedProofs(ctx context.Context, id string, round int) (int, error) {
	n := 0
	for _, p := range s.proofs[id] {
		if p.Round == round && p.State == ProofProposed {
			n++
		}
	}
	return n, nil
}

func (s *fakeStore) DecidePlanProof(ctx context.Context, id string, round, idx int, state string) error {
	holds := false
	for i, p := range s.proofs[id] {
		if p.Idx != idx || p.Origin != ProofOriginHoldout {
			continue
		}
		holds = true
		if p.Round == round && p.State == ProofProposed && (state == ProofOkayed || state == ProofDropped) {
			s.proofs[id][i].State = state
			return nil
		}
	}
	if holds {
		return ErrHoldoutClick
	}
	return ErrNoHoldout
}

func (s *fakeStore) SweepPlanProofs(ctx context.Context, id string) error {
	for i, p := range s.proofs[id] {
		if p.State == ProofProposed {
			s.proofs[id][i].State = ProofDropped
		}
	}
	return nil
}

func (s *fakeStore) FilePlanProofs(ctx context.Context, id string, filed []PlanProof) error {
	rows := slices.Clone(s.proofs[id])
	for _, pp := range filed {
		pp.State = ProofFiled
		i := slices.IndexFunc(rows, func(h PlanProof) bool {
			if pp.Origin == ProofOriginHoldout {
				return h.Origin == ProofOriginHoldout && h.Idx == pp.Idx
			}
			return h.Criterion != "" && h.Criterion == pp.Criterion
		})
		switch {
		case i < 0 && pp.Origin == ProofOriginHoldout:
			return fmt.Errorf("hold-out %d of %s: %w", pp.Idx, id, ErrNotFound)
		case i < 0:
			pp.Idx = 1
			for _, h := range rows {
				pp.Idx = max(pp.Idx, h.Idx+1)
			}
			rows = append(rows, pp)
		case pp.Origin == ProofOriginHoldout:
			h := &rows[i]
			h.State, h.Path, h.Suite, h.Name, h.Code, h.Artifact = ProofFiled, pp.Path, pp.Suite, pp.Name, pp.Code, pp.Artifact
			h.Result, h.Output, h.Flag = pp.Result, pp.Output, pp.Flag
			h.Judgment, h.Blocker, h.JudgmentReason, h.Recommendation = "", "", "", ""
		default:
			pp.Idx = rows[i].Idx
			rows[i] = pp
		}
	}
	if s.proofs == nil {
		s.proofs = map[string][]PlanProof{}
	}
	s.proofs[id] = rows
	return nil
}

func (s *fakeStore) JudgePlanProofs(ctx context.Context, id string, judged []PlanProof) error {
	for _, pp := range judged {
		i := slices.IndexFunc(s.proofs[id], func(h PlanProof) bool { return h.Idx == pp.Idx })
		if i < 0 {
			return fmt.Errorf("proof %d of %s: %w", pp.Idx, id, ErrNotFound)
		}
		h := &s.proofs[id][i]
		h.Judgment, h.Blocker, h.JudgmentReason, h.Recommendation, h.Flag = pp.Judgment, pp.Blocker, pp.JudgmentReason, pp.Recommendation, pp.Flag
	}
	return nil
}

func (s *fakeStore) DropPlanProof(ctx context.Context, id string, idx int) (bool, error) {
	i := slices.IndexFunc(s.proofs[id], func(h PlanProof) bool { return h.Idx == idx && h.Origin == ProofOriginHoldout })
	if i < 0 {
		return false, ErrNoHoldout
	}
	h := &s.proofs[id][i]
	if !slices.Contains([]string{ProofOkayed, ProofFiled, ProofStored}, h.State) {
		return false, nil
	}
	h.State = ProofDropped
	return true, nil
}

func (s *fakeStore) StorePlanProofs(ctx context.Context, id string) error {
	for i, pp := range s.proofs[id] {
		if pp.State == ProofFiled {
			s.proofs[id][i].State = ProofStored
		}
	}
	return nil
}

func (s *fakeStore) TaskSpendSince(ctx context.Context, id string, since time.Time) (float64, error) {
	s.spendFrom = since
	return s.spendSince, s.spendErr
}

func (s *fakeStore) OpenPlanProof(ctx context.Context, id string, idx int) (bool, error) {
	if err := s.openErr; err != nil {
		s.openErr = nil
		return false, err
	}
	for i, pp := range s.proofs[id] {
		if pp.Idx == idx && pp.State == ProofStored {
			s.proofs[id][i].State = ProofOpened
			return true, nil
		}
	}
	return false, nil
}

func (s *fakeStore) PlansOwedProofs(ctx context.Context) ([]string, error) {
	var out []string
	for id, t := range s.tasks {
		if _, closed := s.closed[id]; t.Track != policy.TrackPlan || closed {
			continue
		}
		for _, c := range s.tasks {
			if c.Parent == id && c.Source == SourcePlan && c.PlanKey != "" {
				out = append(out, id)
				break
			}
		}
	}
	slices.Sort(out)
	return out, nil
}

func (s *fakeStore) PastReverts(ctx context.Context, repository string) ([]string, error) {
	var reverts []Task
	for _, t := range s.tasks {
		if t.Repository == repository && t.Source == SourceRevert {
			reverts = append(reverts, t)
		}
	}
	slices.SortFunc(reverts, func(a, b Task) int { return b.CreatedAt.Compare(a.CreatedAt) })
	var out []string
	for _, t := range reverts[:min(3, len(reverts))] {
		if line, _, _ := strings.Cut(t.Objective, "\n"); strings.TrimSpace(line) != "" {
			out = append(out, textutil.Truncate(strings.TrimSpace(line), maxHoldoutText))
		}
	}
	return out, nil
}

// RaiseTaskBudget (roadmap 210: the console's Fund action) raises
// budget_eur by the stated amount in one statement and answers the budget
// before and after; a missing task is ErrNotFound.
func TestPGStoreRaiseTaskBudget(t *testing.T) {
	dsn := schematest.DSN(t, "factoryd")
	ctx := context.Background()
	s, err := OpenStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE tasks CASCADE`); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateTask(ctx, Task{ID: "t-c", BudgetEUR: 2, SpentEUR: 1.83, Status: "waiting-human", Repository: "sf/r", Track: "direct"}); err != nil {
		t.Fatal(err)
	}
	from, to, err := s.RaiseTaskBudget(ctx, "t-c", 0.5)
	if err != nil || from != 2 || to != 2.5 {
		t.Fatalf("raise = (%v, %v, %v), want (2, 2.5, nil)", from, to, err)
	}
	if got, _, _ := s.Task(ctx, "t-c"); got.BudgetEUR != 2.5 || got.SpentEUR != 1.83 {
		t.Fatalf("after the raise: budget %v spent %v, want 2.5 and 1.83", got.BudgetEUR, got.SpentEUR)
	}
	if _, _, err := s.RaiseTaskBudget(ctx, "nope", 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("raise of no task = %v, want ErrNotFound", err)
	}
}

func (s *fakeStore) OverHoldCall(ctx context.Context, taskID string, since time.Time) (*OverHoldCall, error) {
	if c, ok := s.overHolds[taskID]; ok {
		return &c, nil
	}
	return nil, nil
}

// BudgetRefused on a real Postgres: only an agent's model call refused at
// the task's own budget since since counts — not one before it, not one a
// tool's worst case caused, not one the supervisor got.
func TestPGStoreBudgetRefused(t *testing.T) {
	ctx := context.Background()
	s, err := OpenStore(ctx, schematest.DSN(t, "factoryd"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE audit;
		INSERT INTO audit (task_id, kind, decision, reason, tool, ts) VALUES
			('a', 'agent', 'refused_budget', 'before the session', '', '2026-10-15 10:00:00Z'),
			('b', 'agent', 'refused_budget', 'a tool', 'web_scrape', '2026-10-15 11:30:00Z'),
			('c', 'supervisor', 'refused_budget', 'factoryd call', '', '2026-10-15 11:30:00Z'),
			('d', 'agent', 'refused_budget', 'in the session', '', '2026-10-15 11:30:00Z')`); err != nil {
		t.Fatal(err)
	}
	since := time.Date(2026, 10, 15, 11, 0, 0, 0, time.UTC)
	for task, want := range map[string]bool{"a": false, "b": false, "c": false, "d": true, "none": false} {
		if got, err := s.BudgetRefused(ctx, task, since); err != nil || got != want {
			t.Errorf("BudgetRefused(%s) = (%v, %v), want %v", task, got, err, want)
		}
	}
}

// TaskStatuses reads many cards' statuses at once: a card with no row no
// entry.
func TestTaskStatuses(t *testing.T) {
	ctx := context.Background()
	s, err := OpenStore(ctx, schematest.DSN(t, "factoryd_statuses"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE tasks CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO tasks (id, budget_eur, spent_eur, status, repository, kind, source, finished_at, track) VALUES
		('t-wait', 1, 0, 'waiting-human', 'sf/r', 'agent', 'webhook', NULL, 'direct'),
		('t-run', 1, 0, 'running', 'sf/r', 'agent', 'webhook', NULL, 'direct'),
		('t-done', 1, 0, 'done', 'sf/r', 'agent', 'webhook', now(), 'direct')`); err != nil {
		t.Fatal(err)
	}
	got, err := s.TaskStatuses(ctx, []string{"t-wait", "t-run", "t-missing"})
	if err != nil {
		t.Fatalf("TaskStatuses: %v", err)
	}
	if len(got) != 2 || got["t-wait"] != "waiting-human" || got["t-run"] != "running" {
		t.Fatalf("TaskStatuses = %v, want the two rows' statuses", got)
	}
	if empty, err := s.TaskStatuses(ctx, nil); err != nil || len(empty) != 0 {
		t.Fatalf("TaskStatuses of none = %v, %v, want empty", empty, err)
	}
}

// A card's parent end counts once the parent is final: the proof writing
// of a done card and the plan card of a closed one answer their parent's
// finished_at, the step of a running card and a card with no parent none.
func TestParentEnds(t *testing.T) {
	ctx := context.Background()
	s, err := OpenStore(ctx, schematest.DSN(t, "factoryd_parent_ends"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE tasks CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO tasks (id, budget_eur, spent_eur, status, repository, kind, source, finished_at, track, parent_task) VALUES
		('t-done', 1, 0, 'done', 'sf/r', 'agent', 'webhook', '2026-11-10 08:00:00Z', 'direct', NULL),
		('t-closed', 1, 0, 'closed', 'sf/r', 'agent', 'webhook', '2026-11-12 09:30:00Z', 'direct', NULL),
		('t-run', 1, 0, 'running', 'sf/r', 'agent', 'webhook', NULL, 'direct', NULL),
		('t-prove', 1, 0, 'failed', 'sf/r', 'agent', 'prover', '2026-11-09 20:00:00Z', 'direct', 't-done'),
		('t-plan', 1, 0, 'failed', 'sf/r', 'agent', 'plan', '2026-11-11 10:00:00Z', 'direct', 't-closed'),
		('t-step', 1, 0, 'failed', 'sf/r', 'agent', 'prover', '2026-11-11 11:00:00Z', 'direct', 't-run'),
		('t-alone', 1, 0, 'failed', 'sf/r', 'agent', 'webhook', '2026-11-11 12:00:00Z', 'direct', NULL)`); err != nil {
		t.Fatal(err)
	}
	got, err := s.ParentEnds(ctx, []string{"t-prove", "t-plan", "t-step", "t-alone", "t-missing"})
	if err != nil {
		t.Fatalf("ParentEnds: %v", err)
	}
	want := map[string]time.Time{"t-prove": time.Date(2026, 11, 10, 8, 0, 0, 0, time.UTC), "t-plan": time.Date(2026, 11, 12, 9, 30, 0, 0, time.UTC)}
	if len(got) != len(want) || !got["t-prove"].Equal(want["t-prove"]) || !got["t-plan"].Equal(want["t-plan"]) {
		t.Fatalf("ParentEnds = %v, want %v", got, want)
	}
	if empty, err := s.ParentEnds(ctx, nil); err != nil || len(empty) != 0 {
		t.Fatalf("ParentEnds of none = %v, %v, want empty", empty, err)
	}
}

// One card per issue (roadmap 298): the store refuses a second task still
// live on the same issue number of the same repository, naming the card
// that holds it; a final one frees the issue, and another repository's
// same number is another issue. Identity only — likeness never judged.
func TestPGStoreOneCardPerIssue(t *testing.T) {
	ctx := context.Background()
	s, err := OpenStore(ctx, schematest.DSN(t, "factoryd"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE tasks CASCADE`); err != nil {
		t.Fatal(err)
	}
	const repo = "sf/ai-software-factory-code"
	file := func(id string, issue int64, repo string) error {
		return s.CreateTask(ctx, Task{ID: id, Status: "queued", Repository: repo, Kind: "agent", Source: "webhook", IssueNumber: issue, Track: "direct"})
	}
	if err := file("t-first", 1109, repo); err != nil {
		t.Fatal(err)
	}
	err = file("t-second", 1109, repo)
	if err == nil || !strings.Contains(err.Error(), "t-first already holds issue 1109") {
		t.Fatalf("a second live card on issue 1109: %v", err)
	}
	if err := file("t-other-repo", 1109, "sf/another-repo"); err != nil {
		t.Fatalf("another repository's issue 1109: %v", err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE tasks SET status = 'done', finished_at = now() WHERE id = 't-first'`); err != nil {
		t.Fatal(err)
	}
	if err := file("t-second", 1109, repo); err != nil {
		t.Fatalf("a done card frees its issue: %v", err)
	}
}

// One card per roadmap item (the roadmap pull of 2026-11-01): any card
// that cites the item holds it — open or done, the issue check frees only
// final cards — and a second filing of the item is refused naming the
// holder. Another repository's same item is another pull; an item without
// a card returns to the pull.
func TestPGStoreOneCardPerRoadmapItem(t *testing.T) {
	ctx := context.Background()
	s, err := OpenStore(ctx, schematest.DSN(t, "factoryd"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE tasks CASCADE`); err != nil {
		t.Fatal(err)
	}
	const repo = "sf/ai-software-factory-code"
	file := func(id string, item int, repo string) error {
		return s.CreateTask(ctx, Task{ID: id, Status: "queued", Repository: repo, Kind: "agent", Source: "webhook", Track: "direct", RoadmapItem: item})
	}
	if err := file("t-holder", 276, repo); err != nil {
		t.Fatal(err)
	}
	err = file("t-second", 276, repo)
	if err == nil || !strings.Contains(err.Error(), "t-holder already builds roadmap item 276") {
		t.Fatalf("a second card on item 276: %v", err)
	}
	if err := file("t-other-item", 312, repo); err != nil {
		t.Fatalf("another item of the same repository: %v", err)
	}
	if err := file("t-other-repo", 276, "sf/another-repo"); err != nil {
		t.Fatalf("another repository's item 276: %v", err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE tasks SET status = 'done', finished_at = now() WHERE id = 't-holder'`); err != nil {
		t.Fatal(err)
	}
	err = file("t-second", 276, repo)
	if err == nil || !strings.Contains(err.Error(), "t-holder already builds roadmap item 276") {
		t.Fatalf("a done card still holds its item: %v", err)
	}
	// RoadmapHolder names the same holder the insert refuses.
	if holder, ok, err := s.RoadmapHolder(ctx, repo, 276, 0); err != nil || !ok || holder.ID != "t-holder" {
		t.Fatalf("RoadmapHolder = %+v, %v, %v; want t-holder", holder, ok, err)
	}
	if _, ok, err := s.RoadmapHolder(ctx, repo, 999, 0); err != nil || ok {
		t.Fatalf("an item no card cites = %v, %v; want none", ok, err)
	}
}

// The roadmap pull stamp (the roadmap pull of 2026-11-01): a repository's
// last pulled head of docs/roadmap.md and when the pull read it; no row
// before the first pull, and a later head moves it.
func TestPGStoreRoadmapPullStamp(t *testing.T) {
	ctx := context.Background()
	s, err := OpenStore(ctx, schematest.DSN(t, "factoryd"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE roadmap_pull`); err != nil {
		t.Fatal(err)
	}
	if head, ok, err := s.RoadmapPullStamp(ctx, "sf/code"); err != nil || ok || head != "" {
		t.Fatalf("no stamp reads %q, %v, %v", head, ok, err)
	}
	at := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	if err := s.SetRoadmapPullStamp(ctx, "sf/code", "head-1", at); err != nil {
		t.Fatal(err)
	}
	if head, ok, err := s.RoadmapPullStamp(ctx, "sf/code"); err != nil || !ok || head != "head-1" {
		t.Fatalf("the stamp reads %q, %v, %v; want head-1", head, ok, err)
	}
	if err := s.SetRoadmapPullStamp(ctx, "sf/code", "head-2", at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if head, ok, err := s.RoadmapPullStamp(ctx, "sf/code"); err != nil || !ok || head != "head-2" {
		t.Fatalf("the moved stamp reads %q, %v, %v; want head-2", head, ok, err)
	}
	if head, ok, err := s.RoadmapPullStamp(ctx, "sf/other"); err != nil || ok || head != "" {
		t.Fatalf("another repository's stamp = %q, %v, %v", head, ok, err)
	}
}

// justNow is a merged fixture's finish stamp, as the database gives every
// merged row.
func justNow() *time.Time {
	now := time.Now()
	return &now
}

// ScreeningLetRun is true once a person let the task run past its suspect
// screening (its screening alert judged noise), and only then.
func TestPGStoreScreeningLetRun(t *testing.T) {
	dsn := schematest.DSN(t, "factoryd")
	ctx := context.Background()
	s, err := OpenStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE alerts`); err != nil {
		t.Fatal(err)
	}
	for _, a := range []Alert{{Kind: AlertScreening, Source: "outside", TaskID: "t-let"}, {Kind: AlertScreening, Source: "outside", TaskID: "t-real"},
		{Kind: AlertScreening, Source: "outside", TaskID: "t-open"}, {Kind: AlertInfoRequest, Source: "agent", TaskID: "t-other"}} {
		if _, err := s.InsertAlert(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	for id, verdict := range map[string]string{"t-let": VerdictNoise, "t-real": VerdictReal} {
		if err := s.JudgeTaskAlerts(ctx, id, AlertScreening, verdict, "human"); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.JudgeTaskAlerts(ctx, "t-other", AlertInfoRequest, VerdictNoise, "human"); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{"t-let": true, "t-real": false, "t-open": false, "t-other": false, "t-none": false} {
		if got, err := s.ScreeningLetRun(ctx, id); err != nil || got != want {
			t.Fatalf("ScreeningLetRun(%s) = %v, %v; want %v", id, got, err, want)
		}
	}
}

// Requires a disposable Postgres (FACTORYD_TEST_DATABASE_URL). A task's
// recent sessions are its newest rows created before a time, newest
// first, n at most; a row created at that time is not before it, another
// task's rows are not its own, and a task with none has none.
func TestRecentSessions(t *testing.T) {
	ctx := context.Background()
	s, err := OpenStore(ctx, schematest.DSN(t, "factoryd_recent_sessions"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, id := range []string{"t1", "t2", "t3"} {
		if err := s.CreateTask(ctx, Task{ID: id, Status: "running", Repository: "sf/r", Kind: "agent", Track: "direct", BudgetEUR: 1}); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Date(2026, 10, 29, 9, 0, 0, 0, time.UTC)
	for _, sess := range []Session{
		{ID: "s-b", TaskID: "t1", CreatedAt: at.Add(time.Minute)},
		{ID: "s-c", TaskID: "t1", CreatedAt: at.Add(2 * time.Minute)},
		{ID: "s-a", TaskID: "t1", ParentSessionID: "s-0", CreatedAt: at},
		{ID: "s-x", TaskID: "t2", CreatedAt: at.Add(time.Hour)},
	} {
		if err := s.InsertSession(ctx, sess); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.RecentSessions(ctx, "t1", at.Add(time.Hour), 2)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, sess := range got {
		ids = append(ids, sess.ID)
		if sess.TaskID != "t1" {
			t.Fatalf("session %s of task %q, want t1", sess.ID, sess.TaskID)
		}
	}
	if !slices.Equal(ids, []string{"s-c", "s-b"}) || !got[0].CreatedAt.Equal(at.Add(2*time.Minute)) {
		t.Fatalf("RecentSessions(t1, 2) = %+v, want s-c then s-b", got)
	}
	if got, err := s.RecentSessions(ctx, "t1", at.Add(time.Hour), 5); err != nil || len(got) != 3 || got[2].ID != "s-a" || got[2].ParentSessionID != "s-0" {
		t.Fatalf("RecentSessions(t1, 5) = %+v, %v; want all three, s-a last with its parent", got, err)
	}
	if got, err := s.RecentSessions(ctx, "t1", at.Add(2*time.Minute), 5); err != nil || len(got) != 2 || got[0].ID != "s-b" || got[1].ID != "s-a" {
		t.Fatalf("RecentSessions(t1) before s-c's time = %+v, %v; want s-b then s-a", got, err)
	}
	if got, err := s.RecentSessions(ctx, "t3", at.Add(time.Hour), 2); err != nil || len(got) != 0 {
		t.Fatalf("RecentSessions of a task without sessions = %+v, %v; want none", got, err)
	}
}

// Requires a disposable Postgres (FACTORYD_TEST_DATABASE_URL). SetPlanName
// writes a plan's name and Task reads it back; a plan never named reads
// the empty string.
func TestSetPlanNameRoundTrip(t *testing.T) {
	ctx := context.Background()
	s, err := OpenStore(ctx, schematest.DSN(t, "factoryd"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE tasks, events CASCADE`); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateTask(ctx, Task{ID: "p-name", Status: "queued", Repository: "sf/r", Kind: "agent", Track: "plan", IssueNumber: 1}); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := s.Task(ctx, "p-name"); err != nil || !ok || got.PlanName != "" {
		t.Fatalf("unnamed plan's name = (%q, %v, %v), want (\"\", true, nil)", got.PlanName, ok, err)
	}
	if err := s.SetPlanName(ctx, "p-name", "Harden the gate"); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.Task(ctx, "p-name")
	if err != nil || !ok {
		t.Fatalf("Task = (%v, %v), want (true, nil)", ok, err)
	}
	if got.PlanName != "Harden the gate" {
		t.Fatalf("plan's name = %q, want %q", got.PlanName, "Harden the gate")
	}
	if err := s.SetPlanName(ctx, "p-name", ""); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := s.Task(ctx, "p-name"); err != nil || !ok || got.PlanName != "" {
		t.Fatalf("cleared plan's name = (%q, %v, %v), want (\"\", true, nil)", got.PlanName, ok, err)
	}
}

// Requires a disposable Postgres (FACTORYD_TEST_DATABASE_URL). PutMergeReceipt
// stores the task's receipt, the version-2 document whole, and
// MergeReceipt reads it back; a second put changes nothing, and a task
// without a receipt has none.
func TestMergeReceiptRoundTrip(t *testing.T) {
	ctx := context.Background()
	s, err := OpenStore(ctx, schematest.DSN(t, "factoryd"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE tasks, events CASCADE`); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateTask(ctx, Task{ID: "t-rcpt", Status: "merged", FinishedAt: &[]time.Time{time.Date(2026, 11, 9, 19, 0, 0, 0, time.UTC)}[0],
		Repository: "sf/r", Kind: "agent", Track: "direct", IssueNumber: 4}); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 9, 18, 5, 0, 0, time.UTC)
	exit := 1
	rec := MergeReceipt{Version: MergeReceiptVersion, Facts: ReceiptFacts{TaskID: "t-rcpt", Repository: "sf/r", Issue: 4, PR: 9,
		Base: "base", Head: "c1", MergeCommit: "m1", DiffSHA256: "9f2c", PolicyVersion: 7,
		Gates:   []ReceiptGate{{Gate: GatePolicy, Verdict: "auto"}, {Gate: GateReproduction, Command: "bash check", Exit: &exit, Verdict: "failed"}},
		CostEUR: 3.5,
		Decisions: []ReceiptDecision{{Kind: ApprovalMerge, Decision: "approved", By: "sebastian", Note: "the strict improvement holds", At: &at},
			{Kind: "case", Decision: ActExtend, By: "sebastian", Draw: "2 sessions and 60 minutes of agent time", Note: "the flaky checkout needs two more sessions", At: &at}}},
		Assessments: []ReceiptAssessment{{Source: CriteriaSourceReview, Verdict: "approved"}, {Source: CriteriaSourceJudgement, Criterion: "reads_calm", Verdict: "met", Evidence: "the page keeps its calm with 200 rows on it"}},
	}
	if stored, err := s.PutMergeReceipt(ctx, "t-rcpt", rec); err != nil || !stored {
		t.Fatalf("first PutMergeReceipt = (%v, %v), want (true, nil)", stored, err)
	}
	got, ok, err := s.MergeReceipt(ctx, "t-rcpt")
	if err != nil || !ok {
		t.Fatalf("MergeReceipt = (%v, %v), want (true, nil)", ok, err)
	}
	if !reflect.DeepEqual(got, rec) {
		t.Fatalf("stored receipt =\n%+v\nwant\n%+v", got, rec)
	}

	// the stored document is the version-2 shape: its facts one nested
	// document carrying task and diff_sha256
	var raw []byte
	if err := s.db.QueryRowContext(ctx, `SELECT document FROM merge_receipts WHERE task_id = 't-rcpt'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if MergeReceiptVersion != 2 {
		t.Fatalf("MergeReceiptVersion = %d, want 2: the shape changed, and no real merge may record a mislabelled document", MergeReceiptVersion)
	}
	if doc["version"] != float64(MergeReceiptVersion) {
		t.Fatalf("stored document's version = %v, want %d", doc["version"], MergeReceiptVersion)
	}
	facts, _ := doc["facts"].(map[string]any)
	if facts["task"] != "t-rcpt" || facts["diff_sha256"] != "9f2c" || facts["diff_hash"] != nil {
		t.Fatalf("stored document's facts = %v, want the nested task and diff_sha256", facts)
	}

	// the first write stands: a second put stores nothing and changes
	// nothing
	rec.Facts.CostEUR, rec.Facts.PolicyVersion = 99, 1
	if stored, err := s.PutMergeReceipt(ctx, "t-rcpt", rec); err != nil || stored {
		t.Fatalf("second PutMergeReceipt = (%v, %v), want (false, nil)", stored, err)
	}
	if got, ok, err := s.MergeReceipt(ctx, "t-rcpt"); err != nil || !ok || got.Facts.CostEUR != 3.5 || got.Facts.PolicyVersion != 7 {
		t.Fatalf("after a second put = (%+v, %v, %v), want the first receipt", got, ok, err)
	}
	if got, ok, err := s.MergeReceipt(ctx, "t-none"); err != nil || ok || !reflect.DeepEqual(got, MergeReceipt{}) {
		t.Fatalf("task without a receipt = (%+v, %v, %v), want none", got, ok, err)
	}
}

// Requires a disposable Postgres (FACTORYD_TEST_DATABASE_URL). OpenPlanNames
// lists the project's named open plans; a plan with a plan_closed event,
// another project's plan and the excluded id's own are not among them.
func TestOpenPlanNamesExcludesClosedOtherProjectsAndSelf(t *testing.T) {
	ctx := context.Background()
	s, err := OpenStore(ctx, schematest.DSN(t, "factoryd"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE tasks, events CASCADE`); err != nil {
		t.Fatal(err)
	}
	for _, p := range []Task{
		{ID: "p-open", Status: "queued", Repository: "sf/r", Kind: "agent", Track: "plan", IssueNumber: 1},
		{ID: "p-shut", Status: "done", Repository: "sf/r", Kind: "agent", Track: "plan", IssueNumber: 2},
		{ID: "p-self", Status: "queued", Repository: "sf/r", Kind: "agent", Track: "plan", IssueNumber: 3},
		{ID: "p-blank", Status: "queued", Repository: "sf/r", Kind: "agent", Track: "plan", IssueNumber: 4},
		{ID: "p-elsewhere", Status: "queued", Repository: "sf/other", Kind: "agent", Track: "plan", IssueNumber: 1},
	} {
		if err := s.CreateTask(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	// p-blank stays nameless: an open plan of the project without a name
	for _, id := range []string{"p-open", "p-shut", "p-self", "p-elsewhere"} {
		if err := s.SetPlanName(ctx, id, "name of "+id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Record(ctx, Event{Repository: "sf/r", TaskID: "p-shut", Kind: EventPlanClosed, Actor: FactoryDecider, Via: ViaFactoryd}); err != nil {
		t.Fatal(err)
	}
	names, err := s.OpenPlanNames(ctx, "sf/r", "p-self")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"name of p-open"}; !slices.Equal(names, want) {
		t.Fatalf("OpenPlanNames(sf/r, p-self) = %q, want %q", names, want)
	}
}

// Requires a disposable Postgres (FACTORYD_TEST_DATABASE_URL). OpenPlans
// lists the project's plans without a plan_closed event in filing order,
// a failed one too; a closed plan, another project's plan and a direct
// card are not among them.
func TestOpenPlansListsTheProjectsPlansWithoutAClose(t *testing.T) {
	ctx := context.Background()
	s, err := OpenStore(ctx, schematest.DSN(t, "factoryd"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE tasks, events CASCADE`); err != nil {
		t.Fatal(err)
	}
	old := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	for _, p := range []Task{
		{ID: "p-new", Status: "queued", Repository: "sf/r", Kind: "agent", Track: "plan", IssueNumber: 2, CreatedAt: old.Add(time.Hour)},
		{ID: "p-old", Status: "done", Repository: "sf/r", Kind: "agent", Track: "plan", IssueNumber: 1, CreatedAt: old},
		{ID: "p-failed", Status: "failed", Repository: "sf/r", Kind: "agent", Track: "plan", IssueNumber: 3, CreatedAt: old.Add(2 * time.Hour)},
		{ID: "p-shut", Status: "done", Repository: "sf/r", Kind: "agent", Track: "plan", IssueNumber: 4, CreatedAt: old.Add(-time.Hour)},
		{ID: "p-elsewhere", Status: "queued", Repository: "sf/other", Kind: "agent", Track: "plan", IssueNumber: 1, CreatedAt: old},
		{ID: "t-direct", Status: "queued", Repository: "sf/r", Kind: "agent", Track: "direct", IssueNumber: 5, CreatedAt: old},
	} {
		if err := s.CreateTask(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Record(ctx, Event{Repository: "sf/r", TaskID: "p-shut", Kind: EventPlanClosed, Actor: FactoryDecider, Via: ViaFactoryd}); err != nil {
		t.Fatal(err)
	}
	got, err := s.OpenPlans(ctx, "sf/r")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, p := range got {
		ids = append(ids, p.ID)
	}
	if want := []string{"p-old", "p-new", "p-failed"}; !slices.Equal(ids, want) {
		t.Fatalf("OpenPlans(sf/r) = %q, want %q", ids, want)
	}
}

// Requires a disposable Postgres (FACTORYD_TEST_DATABASE_URL).
// UnnamedOpenPlans lists the open plans that hold no name, oldest first;
// a named plan, a closed one and a direct-track card are not listed.
func TestUnnamedOpenPlansListsOnlyNamelessOpenPlans(t *testing.T) {
	ctx := context.Background()
	s, err := OpenStore(ctx, schematest.DSN(t, "factoryd"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE tasks, events CASCADE`); err != nil {
		t.Fatal(err)
	}
	old := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	for _, p := range []Task{
		{ID: "p-old", Status: "queued", Repository: "sf/r", Kind: "agent", Track: "plan", IssueNumber: 1, CreatedAt: old},
		{ID: "p-new", Status: "queued", Repository: "sf/r", Kind: "agent", Track: "plan", IssueNumber: 2, CreatedAt: old.Add(time.Hour)},
		{ID: "p-named", Status: "queued", Repository: "sf/r", Kind: "agent", Track: "plan", IssueNumber: 3, CreatedAt: old.Add(2 * time.Hour)},
		{ID: "p-closed", Status: "done", Repository: "sf/r", Kind: "agent", Track: "plan", IssueNumber: 4, CreatedAt: old.Add(-time.Hour)},
		{ID: "t-direct", Status: "queued", Repository: "sf/r", Kind: "agent", Track: "direct", IssueNumber: 5, CreatedAt: old},
	} {
		if err := s.CreateTask(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetPlanName(ctx, "p-named", "The named one"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Record(ctx, Event{Repository: "sf/r", TaskID: "p-closed", Kind: EventPlanClosed, Actor: FactoryDecider, Via: ViaFactoryd}); err != nil {
		t.Fatal(err)
	}
	got, err := s.UnnamedOpenPlans(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, p := range got {
		ids = append(ids, p.ID)
	}
	if want := []string{"p-old", "p-new"}; !slices.Equal(ids, want) {
		t.Fatalf("UnnamedOpenPlans = %q, want %q", ids, want)
	}
}

const endedIssuesBackfill = "factoryd/20261113100000_ended_card_issues.sql"

// The backfill hands the issues of ended cards that stood open to the heal
// pass, once. The factory's closes of closed cards stand unconfirmed again
// (c-1 and c-2, dropped cards Forgejo refused to close: 412), a closed
// card's close of an older issue too, so the heal pass reads each issue;
// d-1's close of a done card stays confirmed. A merged factory-PR card of
// the agent lane gets the close its done end now writes (#1157 and #1333
// as reverts, a template update in merged), one with a close keeps it;
// a human-lane schema copy, a failed revert and a card with no issue get
// none. A plan with plan_closed gets a close with no comment (#495), a
// plan without none. A second run changes nothing.
func TestEndedCardIssuesBackfill(t *testing.T) {
	ctx := context.Background()
	s, err := OpenStore(ctx, schematest.DSN(t, "factoryd_ended_card_issues"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, q := range []string{
		`INSERT INTO tasks (id, budget_eur, spent_eur, status, repository, kind, source, track, issue_number, pr_number, finished_at) VALUES
			('c-1', 1, 0, 'closed', 'sf/r', 'agent', 'plan', 'direct', 1355, 0, now()),
			('c-2', 1, 0, 'closed', 'sf/r', 'agent', 'plan', 'direct', 1356, 0, now()),
			('c-3', 1, 0, 'closed', 'sf/r', 'agent', 'webhook', 'direct', 1400, 0, now()),
			('d-1', 1, 0, 'done', 'sf/r', 'agent', 'webhook', 'direct', 1401, 0, now()),
			('rv-1157', 1, 0, 'done', 'sf/r', 'agent', 'revert', 'direct', 1157, 1156, now()),
			('rv-1333', 1, 0, 'done', 'sf/r', 'agent', 'revert', 'direct', 1333, 1332, now()),
			('tu-6', 1, 0, 'merged', 'sf/r', 'agent', 'template-update', 'direct', 6, 5, now()),
			('tu-8', 1, 0, 'done', 'sf/r', 'agent', 'template-update', 'direct', 8, 7, now()),
			('sc-9', 1, 0, 'done', 'sf/r', 'human', 'schema-copy', 'direct', 9, 10, now()),
			('rv-11', 1, 0, 'failed', 'sf/r', 'agent', 'revert', 'direct', 11, 12, now()),
			('gs-0', 1, 0, 'done', 'sf/r', 'agent', 'github-sync', 'direct', 0, 13, now()),
			('p-495', 1, 0, 'done', 'sf/r', 'agent', 'webhook', 'plan', 495, 0, now()),
			('p-496', 1, 0, 'done', 'sf/r', 'agent', 'webhook', 'plan', 496, 0, now())`,
		`INSERT INTO intake_events (task_id, kind, author, body, comment_id, created_at, confirmed_at) VALUES
			('c-1', 'factory_closed', 'factoryd', 'factoryd: task c-1 closed: the plan''s revision 10 drops it', 1355, '2026-11-01 09:00+00', '2026-11-01 09:06+00'),
			('c-2', 'factory_closed', 'factoryd', 'factoryd: task c-2 closed: the plan''s revision 10 drops it', 1356, '2026-11-01 09:00+00', '2026-11-01 09:06+00'),
			('c-3', 'factory_closed', 'factoryd', 'factoryd: Retried as #1400.', 1399, '2026-10-30 09:00+00', '2026-10-30 09:00+00'),
			('d-1', 'factory_closed', 'factoryd', 'factoryd: the alert cleared', 1401, '2026-10-30 09:00+00', '2026-10-30 09:00+00'),
			('tu-8', 'factory_closed', 'factoryd', 'factoryd: an older close', 8, '2026-10-30 09:00+00', '2026-10-30 09:00+00')`,
		`INSERT INTO events (repository, task_id, issue_number, kind, actor, via, detail) VALUES
			('sf/r', 'p-495', 495, 'plan_closed', 'factoryd', 'factoryd', '{"criteria": 0}')`,
	} {
		if _, err := s.db.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	want := []string{
		"c-1 1355 confirmed false: factoryd: task c-1 closed: the plan's revision 10 drops it",
		"c-2 1356 confirmed false: factoryd: task c-2 closed: the plan's revision 10 drops it",
		"c-3 1399 confirmed false: factoryd: Retried as #1400.",
		"d-1 1401 confirmed true: factoryd: the alert cleared",
		"p-495 495 confirmed false: ",
		"rv-1157 1157 confirmed false: factoryd: pull request #1156 merged; this card ends with it.",
		"rv-1333 1333 confirmed false: factoryd: pull request #1332 merged; this card ends with it.",
		"tu-6 6 confirmed false: factoryd: pull request #5 merged; this card ends with it.",
		"tu-8 8 confirmed true: factoryd: an older close",
	}
	for run := 1; run <= 2; run++ {
		if _, err := s.db.ExecContext(ctx, `DELETE FROM schema_migrations WHERE name = $1`, endedIssuesBackfill); err != nil {
			t.Fatal(err)
		}
		if err := schema.Migrate(ctx, s.db); err != nil {
			t.Fatal(err)
		}
		rows, err := s.db.QueryContext(ctx, `SELECT task_id || ' ' || comment_id || ' confirmed ' || (confirmed_at IS NOT NULL) || ': ' || body
			FROM intake_events WHERE kind = 'factory_closed' ORDER BY task_id`)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for rows.Next() {
			var r string
			if err := rows.Scan(&r); err != nil {
				t.Fatal(err)
			}
			got = append(got, r)
		}
		rows.Close()
		if !slices.Equal(got, want) {
			t.Fatalf("run %d: factory closes\n%s\nwant\n%s", run, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
}

// heldStore opens the store with task t-held filed: a budget of 5.00
// with 4.50 spent. Requires a disposable Postgres
// (FACTORYD_TEST_DATABASE_URL).
func heldStore(t *testing.T) *PGStore {
	t.Helper()
	ctx := context.Background()
	s, err := OpenStore(ctx, schematest.DSN(t, "factoryd"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { s.db.Close() })
	if _, err := s.db.ExecContext(ctx, `TRUNCATE tasks, holds CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	if err := s.CreateTask(ctx, Task{ID: "t-held", Kind: "agent", Track: "direct", Repository: "sf/r", Status: "running",
		BudgetEUR: 5, SpentEUR: 4.5}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	return s
}

// putHold takes a hold of eur on task id, expiring after the interval
// expires (negative: already expired).
func putHold(t *testing.T, s *PGStore, id string, eur float64, expires string) {
	t.Helper()
	if _, err := s.db.ExecContext(context.Background(), `INSERT INTO holds (task_id, kind, ref, eur, expires_at)
		VALUES ($1, 'model', 'small', $2, now() + $3::interval)`, id, eur, expires); err != nil {
		t.Fatalf("hold: %v", err)
	}
}

// A call in flight holds its money in holds, not in spent_eur: the task
// row reads net it, the point read and the list reads alike. A card of
// 5.00 with 4.50 spent and one hold of 0.40 has 4.90 spent as the caps
// count it and 0.10 left, its settled spend still 4.50.
func TestTaskReadNetsHolds(t *testing.T) {
	ctx := context.Background()
	s := heldStore(t)
	putHold(t, s, "t-held", 0.4, "1 hour")
	k, ok, err := s.Task(ctx, "t-held")
	if err != nil || !ok {
		t.Fatalf("Task = %v, %v", ok, err)
	}
	if k.SpentEUR != 4.5 || k.HeldEUR != 0.4 || k.EnforcedSpent() != 4.9 || Cents(k.Left()) != 10 {
		t.Fatalf("spent %v, held %v, enforced %v, left %v; want 4.50 settled, 0.40 held, 4.90 enforced, 0.10 left",
			k.SpentEUR, k.HeldEUR, k.EnforcedSpent(), k.Left())
	}
	list, err := s.ListTasksByStatus(ctx, "running")
	if err != nil || len(list) != 1 || list[0].HeldEUR != 0.4 {
		t.Fatalf("ListTasksByStatus = %+v, %v; want t-held with 0.40 held", list, err)
	}
}

// A card with no hold of its own reads its settled spend: another card's
// hold is not its, so 4.50 of 5.00 spent leaves 0.50.
func TestTaskReadWithoutHoldsIsUnchanged(t *testing.T) {
	s := heldStore(t)
	putHold(t, s, "t-other", 0.4, "1 hour")
	k, ok, err := s.Task(context.Background(), "t-held")
	if err != nil || !ok {
		t.Fatalf("Task = %v, %v", ok, err)
	}
	if k.HeldEUR != 0 || k.EnforcedSpent() != 4.5 || Cents(k.Left()) != 50 {
		t.Fatalf("held %v, enforced %v, left %v; want nothing held, 4.50 spent, 0.50 left", k.HeldEUR, k.EnforcedSpent(), k.Left())
	}
}

// A hold past its expiry that the sweep has not released yet still
// counts, as it does for the gateway's TakeHold and the floor.
func TestTaskReadCountsAnExpiredUnsweptHold(t *testing.T) {
	s := heldStore(t)
	putHold(t, s, "t-held", 0.4, "-1 minute")
	k, ok, err := s.Task(context.Background(), "t-held")
	if err != nil || !ok {
		t.Fatalf("Task = %v, %v", ok, err)
	}
	if k.HeldEUR != 0.4 || Cents(k.Left()) != 10 {
		t.Fatalf("held %v, left %v; want the expired hold's 0.40 held and 0.10 left", k.HeldEUR, k.Left())
	}
}

// TasksByParent is a task's children in any status in creation order: the
// two cards of a chat task, not an unrelated task.
func TestPGStoreTasksByParent(t *testing.T) {
	ctx := context.Background()
	s, err := OpenStore(ctx, schematest.DSN(t, "factoryd"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE tasks CASCADE`); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	chat := "t-chat-p-2026-11"
	for _, c := range []Task{
		{ID: chat, Status: "running", Repository: "sf/r", Kind: KindChat, CreatedAt: at.Add(-time.Hour)},
		{ID: "t-b", Status: "done", Repository: "sf/r", Kind: "human", Parent: chat, CreatedAt: at.Add(time.Hour)},
		{ID: "t-a", Status: "waiting-human", Repository: "sf/r", Kind: "human", Parent: chat, CreatedAt: at},
		{ID: "t-other", Status: "queued", Repository: "sf/r", Kind: "agent", Track: "direct", CreatedAt: at},
	} {
		if err := s.CreateTask(ctx, c); err != nil {
			t.Fatalf("CreateTask %s: %v", c.ID, err)
		}
	}
	got, err := s.TasksByParent(ctx, chat)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, k := range got {
		ids = append(ids, k.ID)
	}
	if !slices.Equal(ids, []string{"t-a", "t-b"}) {
		t.Fatalf("TasksByParent = %v, want [t-a t-b] in creation order", ids)
	}
}

func (s *fakeStore) SetCaseFace(_ context.Context, caseID int64, keys map[string]any) error {
	if s.faces == nil {
		s.faces = map[int64]map[string]any{}
	}
	s.faces[caseID] = keys
	// the newest ask row of the case takes the face, as the store's merge
	for i := len(s.events) - 1; i >= 0; i-- {
		if e := s.events[i]; e.Kind == EventQuestionAsked && fmt.Sprint(e.Detail["case_id"]) == fmt.Sprint(caseID) {
			for _, k := range []string{"preselected", "recommended_by", "recommendation"} {
				delete(e.Detail, k)
			}
			maps.Copy(e.Detail, keys)
			break
		}
	}
	return nil
}

// openAtHuman opens case c in s and seats it at the human as the door leaves
// a case, owned by rung 3 with no wake: the seed of a test whose case reached
// the human by a path the test does not drive.
func openAtHuman(ctx context.Context, s Store, c Case) (Case, bool, error) {
	got, opened, err := s.OpenCase(ctx, c)
	if err != nil {
		return got, opened, err
	}
	switch st := s.(type) {
	case *fakeStore:
		i := slices.IndexFunc(st.cases, func(o Case) bool { return o.ID == got.ID })
		st.cases[i].Status, st.cases[i].OwnerRung, st.cases[i].NextWakeAt = CaseAtHuman, 3, nil
		got = st.cases[i]
	case *PGStore:
		if _, err = st.db.ExecContext(ctx, `UPDATE cases SET status = 'at_human', owner_rung = 3, next_wake_at = NULL WHERE id = $1`, got.ID); err == nil {
			got, err = st.CaseByID(ctx, got.ID)
		}
	default:
		err = fmt.Errorf("openAtHuman: no seat for a %T", s)
	}
	return got, opened, err
}

// WaitCaseStep puts in-progress step id on the provider's wait as
// PGStore.WaitCaseStep does; a step not in progress is ErrNotFound.
func (s *fakeStore) WaitCaseStep(_ context.Context, id int64, found string) error {
	for caseID, steps := range s.caseSteps {
		for i, st := range steps {
			if st.ID != id || st.Outcome != StepInProgress {
				continue
			}
			st.DueAt, st.Found = nil, found
			if s.waitingSince == nil {
				s.waitingSince = map[int64]time.Time{}
			}
			if s.waitingSince[id].IsZero() {
				s.waitingSince[id] = time.Now()
			}
			s.caseSteps[caseID][i] = st
			if i := slices.IndexFunc(s.cases, func(c Case) bool { return c.ID == caseID }); i >= 0 {
				s.cases[i].NextWakeAt = nil
			}
			return nil
		}
	}
	return ErrNotFound
}

// ProviderWaits lists the rung-2 steps in progress of the repositories
// that wait on their provider as PGStore.ProviderWaits does.
func (s *fakeStore) ProviderWaits(_ context.Context) ([]WaitingStep, error) {
	caseOf := func(id int64) (Case, bool) {
		i := slices.IndexFunc(s.cases, func(c Case) bool { return c.ID == id })
		if i < 0 {
			return Case{}, false
		}
		return s.cases[i], true
	}
	outage := map[string]bool{}
	for _, steps := range s.caseSteps {
		for _, st := range steps {
			if c, ok := caseOf(st.CaseID); ok && !s.waitingSince[st.ID].IsZero() {
				outage[s.tasks[c.TaskID].Repository] = true
			}
		}
	}
	var out []WaitingStep
	for _, steps := range s.caseSteps {
		for _, st := range steps {
			c, ok := caseOf(st.CaseID)
			if st.Rung != 2 || st.Outcome != StepInProgress || !ok || !outage[s.tasks[c.TaskID].Repository] {
				continue
			}
			t := s.tasks[c.TaskID]
			out = append(out, WaitingStep{StepID: st.ID, CaseID: c.ID, TaskID: c.TaskID, Repository: t.Repository, Issue: t.IssueNumber,
				Kind: c.Kind, Problem: c.Problem, Since: s.waitingSince[st.ID], Found: st.Found})
		}
	}
	slices.SortFunc(out, func(a, b WaitingStep) int {
		switch {
		case a.Since.IsZero() && !b.Since.IsZero():
			return 1
		case !a.Since.IsZero() && b.Since.IsZero():
			return -1
		}
		return cmp.Or(a.Since.Compare(b.Since), cmp.Compare(a.StepID, b.StepID))
	})
	return out, nil
}

// RearmCaseSteps ends the wait of steps ids at due as PGStore.RearmCaseSteps
// does, and answers the ids it re-armed.
func (s *fakeStore) RearmCaseSteps(_ context.Context, ids []int64, due time.Time) ([]int64, error) {
	var out []int64
	for caseID, steps := range s.caseSteps {
		for i, st := range steps {
			if !slices.Contains(ids, st.ID) || st.Outcome != StepInProgress || s.waitingSince[st.ID].IsZero() {
				continue
			}
			st.DueAt = &due
			s.caseSteps[caseID][i] = st
			delete(s.waitingSince, st.ID)
			if i := slices.IndexFunc(s.cases, func(c Case) bool { return c.ID == caseID }); i >= 0 && s.cases[i].Status == CaseOpen {
				s.cases[i].NextWakeAt = &due
			}
			out = append(out, st.ID)
		}
	}
	return out, nil
}

// ProviderOutageCards lists the provider outage cards, newest first.
func (s *fakeStore) ProviderOutageCards(_ context.Context) ([]Task, error) {
	var out []Task
	for _, t := range s.tasks {
		if t.Source == SourceProviderOutage {
			out = append(out, t)
		}
	}
	slices.SortFunc(out, func(a, b Task) int { return cmp.Or(b.CreatedAt.Compare(a.CreatedAt), strings.Compare(b.ID, a.ID)) })
	return out, nil
}
