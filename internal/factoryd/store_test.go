package factoryd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// fakeStore is the in-memory Store for tests of everything that persists.
type fakeStore struct {
	faces           map[int64]map[string]any // the face keys SetCaseFace stored last, by case
	heads           map[string][2]string     // each repository's chain head row: its commit and status
	pending         []PendingSignal          // the case signals no send delivered
	refusals        map[string][]IntakeRefusal
	released        map[string]bool
	tasks           map[string]Task
	drafts          map[string]PlanDraft
	memories        map[string]CodeMemory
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
	// casesMu guards cases, caseSteps, waitingSince, resolved, faces and
	// pending: two activities of one workflow may touch them at once
	casesMu sync.Mutex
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
		return 0, 0, kernel.ErrNotFound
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
		return 0, 0, kernel.ErrNotFound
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
			return false, kernel.ErrNotFound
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
		return kernel.ErrNotFound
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
		refile := CardOf(t.Objective).RefileOf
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

func (s *fakeStore) CodeMemory(ctx context.Context, id string) (CodeMemory, bool, error) {
	m, ok := s.memories[id]
	m.Memory = slices.Clone(m.Memory)
	return m, ok, nil
}

func (s *fakeStore) SetCodeMemory(ctx context.Context, id string, m CodeMemory) error {
	if s.memories == nil {
		s.memories = map[string]CodeMemory{}
	}
	m.At = time.Now()
	s.memories[id] = m
	return nil
}

func (s *fakeStore) AddPlace(ctx context.Context, id string, p answers.Place) (bool, error) {
	m := s.memories[id]
	if len(m.Memory) >= answers.MaxPlaces {
		return false, nil
	}
	m.Memory = append(m.Memory, p)
	return true, s.SetCodeMemory(ctx, id, m)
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
		return fmt.Errorf("task %s: %w", id, kernel.ErrNotFound)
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
		t.Objective, t.Image, t.Rung = card.Objective, card.Image, card.Rung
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
	s.casesMu.Lock()
	defer s.casesMu.Unlock()
	cases, _ := s.casesOf(ctx, taskID)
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
		return fmt.Errorf("task %s: %w (not in %v, cannot move to %s)", id, kernel.ErrNotFound, from, to)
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
		return fmt.Errorf("task %s: %w", id, kernel.ErrNotFound)
	}
	t.Status, t.ResumedAt, t.QueueReason, t.QueueSince = "running", nil, "", nil
	s.tasks[id] = t
	s.started[id] = true
	return nil
}

func (s *fakeStore) SetAdmitted(ctx context.Context, id string) error {
	t, ok := s.tasks[id]
	if !ok {
		return fmt.Errorf("task %s: %w", id, kernel.ErrNotFound)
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

// SetResumeWait mirrors Postgres: a parked card goes queued with its
// resumption's first time kept.
func (s *fakeStore) SetResumeWait(ctx context.Context, id, reason string, now time.Time) (bool, error) {
	t, ok := s.tasks[id]
	if !ok {
		return false, nil
	}
	parked := slices.Contains([]string{"waiting-deps", "in-review", "waiting-human", "waiting-poster", "waiting-image"}, t.Status)
	if !parked && !(t.Status == "queued" && t.ResumedAt != nil) && !(t.Status == "running" && (t.Hold != nil || strings.HasPrefix(reason, NodeWaitReason))) {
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
		return fmt.Errorf("task %s: %w", id, kernel.ErrNotFound)
	}
	t.PRNumber = number
	s.tasks[id] = t
	return nil
}

func (s *fakeStore) SetAgentSummary(ctx context.Context, id, summary string) error {
	t, ok := s.tasks[id]
	if !ok {
		return fmt.Errorf("task %s: %w", id, kernel.ErrNotFound)
	}
	t.AgentSummary = summary
	s.tasks[id] = t
	return nil
}

func (s *fakeStore) SetAgentRepro(ctx context.Context, id string, repro answers.ReproAnswer) error {
	t, ok := s.tasks[id]
	if !ok {
		return fmt.Errorf("task %s: %w", id, kernel.ErrNotFound)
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
		return fmt.Errorf("task %s: %w", id, kernel.ErrNotFound)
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
		return fmt.Errorf("task %s: %w", id, kernel.ErrNotFound)
	}
	u.RaisedSessions, u.RaisedTime, u.ProofLines = t.Usage.RaisedSessions, t.Usage.RaisedTime, t.Usage.ProofLines
	t.Usage = u
	s.tasks[id] = t
	return nil
}

func (s *fakeStore) SetTaskProofLines(ctx context.Context, id string, lines int) error {
	t, ok := s.tasks[id]
	if !ok {
		return fmt.Errorf("task %s: %w", id, kernel.ErrNotFound)
	}
	t.Usage.ProofLines = lines
	s.tasks[id] = t
	return nil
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
	if e.Kind == EventQuestionAsked || e.Kind == EventQuestionWithdrawn || e.Kind == EventPlanClosed {
		s.casesMu.Lock()
		defer s.casesMu.Unlock()
	}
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
					if _, err := s.appendCaseStep(ctx, CaseStep{CaseID: c.ID, Rung: 2, Actor: ChatUser, Outcome: StepHandedUp, Grounds: recommendation, Found: why}); err != nil {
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
		if c, err := s.caseByID(ctx, int64(id)); id != 0 && err == nil && c.TaskID == e.TaskID {
			_ = s.withdrawCase(ctx, c.ID, reason)
		} else if c, _ := s.newestAskCase(ctx, e.TaskID); id == 0 && c.ID != 0 {
			_ = s.withdrawCase(ctx, c.ID, reason)
		}
	}
	if _, ok := s.closed[e.TaskID]; e.Kind == EventPlanClosed && !ok {
		s.closed[e.TaskID] = cmp.Or(e.At, time.Now())
		// the close ends the plan's held ask, as endHoldCase does
		for _, c := range s.cases {
			if c.TaskID == e.TaskID && c.Kind == CasePlanHeld && (c.Status == CaseOpen || c.Status == CaseAtHuman) {
				words, _ := e.Detail["words"].(string)
				if e.Actor == FactoryDecider {
					_ = s.withdrawCase(ctx, c.ID, HeldPlanSettled)
				} else {
					_ = s.resolveCase(ctx, c.ID, CaseResolution{By: e.Actor, Action: AnswerDropAndEnd, Reason: words}, nil, nil)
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
	got, opened, _ := s.openCase(context.Background(), c)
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
	if err := s.toHuman(context.Background(), caseID); err != nil {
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
		return "", fmt.Errorf("freeze card %s: %w (not done, cannot open again)", t.ID, kernel.ErrNotFound)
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
		return fmt.Errorf("freeze card %s: %w", taskID, kernel.ErrNotFound)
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
		return fmt.Errorf("freeze card %s: %w", t.ID, kernel.ErrNotFound)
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
	s.casesMu.Lock()
	defer s.casesMu.Unlock()
	return s.openCase(ctx, c)
}

func (s *fakeStore) openCase(ctx context.Context, c Case) (Case, bool, error) {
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
	s.casesMu.Lock()
	defer s.casesMu.Unlock()
	return s.appendCaseStep(ctx, st)
}

func (s *fakeStore) appendCaseStep(ctx context.Context, st CaseStep) (int64, error) {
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
	s.casesMu.Lock()
	defer s.casesMu.Unlock()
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
	return Task{ID: ChatTaskID(name, time.Time{}, at), Kind: KindChat, Repository: repository, BudgetEUR: budget, SpentEUR: s.chatSpent}, nil
}

// ToHuman moves live case id to the human as PGStore.ToHuman does: through
// the door, owned by rung 3 with no wake.
func (s *fakeStore) ToHuman(ctx context.Context, id int64) error {
	s.casesMu.Lock()
	defer s.casesMu.Unlock()
	return s.toHuman(ctx, id)
}

func (s *fakeStore) toHuman(ctx context.Context, id int64) error {
	i := slices.IndexFunc(s.cases, func(c Case) bool { return c.ID == id && (c.Status == CaseOpen || c.Status == CaseAtHuman) })
	if i < 0 {
		return fmt.Errorf("live case %d: %w", id, kernel.ErrNotFound)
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
	s.casesMu.Lock()
	defer s.casesMu.Unlock()
	i := slices.IndexFunc(s.cases, func(c Case) bool { return c.ID == id && (c.Status == CaseOpen || c.Status == CaseAtHuman) })
	if i < 0 {
		return fmt.Errorf("live case %d: %w", id, kernel.ErrNotFound)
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
	s.casesMu.Lock()
	defer s.casesMu.Unlock()
	return s.setCaseFacts(ctx, id, facts)
}

func (s *fakeStore) setCaseFacts(ctx context.Context, id int64, facts map[string]any) error {
	if s.caseFactsFails > 0 {
		s.caseFactsFails--
		return errors.New("the store is away")
	}
	i := slices.IndexFunc(s.cases, func(c Case) bool { return c.ID == id && (c.Status == CaseOpen || c.Status == CaseAtHuman) })
	if i < 0 {
		return fmt.Errorf("live case %d: %w", id, kernel.ErrNotFound)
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
	s.casesMu.Lock()
	defer s.casesMu.Unlock()
	return s.setCaseWake(ctx, id, rung, on, at)
}

func (s *fakeStore) setCaseWake(ctx context.Context, id int64, rung int, on []string, at *time.Time) error {
	if rung < 0 || rung > 3 {
		return fmt.Errorf("case %d: owner rung %d is not 0 to 3", id, rung)
	}
	i := slices.IndexFunc(s.cases, func(c Case) bool { return c.ID == id && (c.Status == CaseOpen || c.Status == CaseAtHuman) })
	if i < 0 {
		return fmt.Errorf("live case %d: %w", id, kernel.ErrNotFound)
	}
	s.cases[i].OwnerRung, s.cases[i].WakeOn, s.cases[i].NextWakeAt = rung, nonNil(on), at
	return nil
}

// StartRungStep sets the wake of st's open case to st.DueAt, owned by st's
// rung, and appends st, as PGStore.StartRungStep does in one transaction; a
// case at the human keeps rung 3 and no wake.
func (s *fakeStore) StartRungStep(ctx context.Context, st CaseStep) (int64, error) {
	s.casesMu.Lock()
	defer s.casesMu.Unlock()
	return s.startRungStep(ctx, st)
}

func (s *fakeStore) startRungStep(ctx context.Context, st CaseStep) (int64, error) {
	if c, err := s.caseByID(ctx, st.CaseID); err == nil && c.Status == CaseAtHuman {
		return s.appendCaseStep(ctx, st)
	}
	if err := s.setCaseWake(ctx, st.CaseID, st.Rung, nil, st.DueAt); err != nil {
		return 0, err
	}
	return s.appendCaseStep(ctx, st)
}

// PendingCaseSignals answers the signals a test put in pending.
func (s *fakeStore) PendingCaseSignals(context.Context, time.Time, int) ([]PendingSignal, error) {
	s.casesMu.Lock()
	defer s.casesMu.Unlock()
	return slices.Clone(s.pending), nil
}

// SettleCaseSignal ends a pending signal when done, else counts its failure.
func (s *fakeStore) SettleCaseSignal(_ context.Context, caseID int64, name string, done bool) error {
	s.casesMu.Lock()
	defer s.casesMu.Unlock()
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
	s.casesMu.Lock()
	defer s.casesMu.Unlock()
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
	s.casesMu.Lock()
	defer s.casesMu.Unlock()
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
	s.casesMu.Lock()
	defer s.casesMu.Unlock()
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
	s.casesMu.Lock()
	defer s.casesMu.Unlock()
	return s.resolveCase(ctx, id, r, d, st)
}

func (s *fakeStore) resolveCase(ctx context.Context, id int64, r CaseResolution, d *CaseDraw, st *CaseStep) error {
	s.resolved = append(s.resolved, id)
	i := slices.IndexFunc(s.cases, func(c Case) bool { return c.ID == id })
	if i < 0 {
		return fmt.Errorf("case %d: %w", id, kernel.ErrNotFound)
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
		_, _ = s.appendCaseStep(ctx, step)
	}
	return nil
}

// WithdrawCase ends live case id as withdrawn by the factory for reason,
// its in-progress steps with it, as PGStore.WithdrawCase does.
func (s *fakeStore) WithdrawCase(ctx context.Context, id int64, reason string) error {
	s.casesMu.Lock()
	defer s.casesMu.Unlock()
	return s.withdrawCase(ctx, id, reason)
}

func (s *fakeStore) withdrawCase(ctx context.Context, id int64, reason string) error {
	i := slices.IndexFunc(s.cases, func(c Case) bool { return c.ID == id && (c.Status == CaseOpen || c.Status == CaseAtHuman) })
	if i < 0 {
		return fmt.Errorf("live case %d: %w", id, kernel.ErrNotFound)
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
	s.casesMu.Lock()
	defer s.casesMu.Unlock()
	return s.caseByID(ctx, id)
}

func (s *fakeStore) caseByID(ctx context.Context, id int64) (Case, error) {
	i := slices.IndexFunc(s.cases, func(c Case) bool { return c.ID == id })
	if i < 0 {
		return Case{}, fmt.Errorf("case %d: %w", id, kernel.ErrNotFound)
	}
	return s.cases[i], nil
}

func (s *fakeStore) OpenCasesOf(ctx context.Context, taskID string) ([]Case, error) {
	s.casesMu.Lock()
	defer s.casesMu.Unlock()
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
	s.casesMu.Lock()
	defer s.casesMu.Unlock()
	return s.newestAskCase(ctx, taskID)
}

func (s *fakeStore) newestAskCase(ctx context.Context, taskID string) (Case, error) {
	var newest Case
	for _, c := range s.cases {
		if c.TaskID == taskID && (c.Status == CaseOpen || c.Status == CaseAtHuman) && AnsweredOnCard(c.Kind) && c.ID > newest.ID {
			newest = c
		}
	}
	return newest, nil
}

func (s *fakeStore) CasesOf(ctx context.Context, taskID string) ([]Case, error) {
	s.casesMu.Lock()
	defer s.casesMu.Unlock()
	return s.casesOf(ctx, taskID)
}

func (s *fakeStore) casesOf(ctx context.Context, taskID string) ([]Case, error) {
	var out []Case
	for _, c := range s.cases {
		if c.TaskID == taskID {
			out = append(out, c)
		}
	}
	return out, nil
}

func (s *fakeStore) StartRung1Step(ctx context.Context, taskID string, limit int, st CaseStep) (int64, bool, error) {
	s.casesMu.Lock()
	defer s.casesMu.Unlock()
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
	id, err := s.startRungStep(ctx, st)
	return id, false, err
}

func (s *fakeStore) CaseSteps(ctx context.Context, caseID int64) ([]CaseStep, error) {
	s.casesMu.Lock()
	defer s.casesMu.Unlock()
	return slices.Clone(s.caseSteps[caseID]), nil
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
	s.casesMu.Lock()
	defer s.casesMu.Unlock()
	var out []Case
	for _, c := range s.cases {
		if c.Repository == repository && (c.Status == CaseOpen || c.Status == CaseAtHuman) {
			out = append(out, c)
		}
	}
	return out, nil
}

func (s *fakeStore) OpenCasesOfKinds(ctx context.Context, kinds ...CaseKind) ([]Case, error) {
	s.casesMu.Lock()
	defer s.casesMu.Unlock()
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
		return fmt.Errorf("task %s: %w", id, kernel.ErrNotFound)
	}
	t.RiskClass = class
	s.tasks[id] = t
	return nil
}

func (s *fakeStore) SetTaskAlertFingerprint(ctx context.Context, id, fingerprint string) error {
	t, ok := s.tasks[id]
	if !ok {
		return fmt.Errorf("task %s: %w", id, kernel.ErrNotFound)
	}
	t.AlertFingerprint = fingerprint
	s.tasks[id] = t
	return nil
}

func (s *fakeStore) SetTaskImage(ctx context.Context, id, digest string, egress []string) error {
	t, ok := s.tasks[id]
	if !ok {
		return fmt.Errorf("task %s: %w", id, kernel.ErrNotFound)
	}
	t.ImageDigest, t.ImageEgress = digest, slices.Clone(egress)
	s.tasks[id] = t
	return nil
}

func (s *fakeStore) SetTaskImageName(ctx context.Context, id, image string) error {
	t, ok := s.tasks[id]
	if !ok {
		return fmt.Errorf("task %s: %w", id, kernel.ErrNotFound)
	}
	t.Image = image
	s.tasks[id] = t
	return nil
}

func (s *fakeStore) SetObjective(ctx context.Context, id, objective string) error {
	t, ok := s.tasks[id]
	if !ok {
		return fmt.Errorf("task %s: %w", id, kernel.ErrNotFound)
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
		return fmt.Errorf("task %s: %w", id, kernel.ErrNotFound)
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
	return kernel.ErrNotFound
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
	return fmt.Errorf("routine run %s/%s #%d: %w", project, routine, run, kernel.ErrNotFound)
}

func (s *fakeStore) EndRoutineRun(ctx context.Context, project, routine string, run int, outcome, note, taskID string, issue int64, costEUR float64) error {
	runs := s.routineRuns[project+"/"+routine]
	for i := range runs {
		if runs[i].Run == run {
			runs[i].Ended, runs[i].Outcome, runs[i].Note, runs[i].TaskID, runs[i].Issue, runs[i].CostEUR = time.Now(), outcome, note, taskID, issue, costEUR
			return nil
		}
	}
	return fmt.Errorf("routine run %s/%s #%d: %w", project, routine, run, kernel.ErrNotFound)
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
		return false, fmt.Errorf("routine run %s/%s #%d: %w", project, routine, run, kernel.ErrNotFound)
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
	return fmt.Errorf("routine run %s/%s #%d: %w", project, routine, run, kernel.ErrNotFound)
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
	return kernel.ErrNotFound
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
	return fmt.Errorf("open gate_bound alert: %w", kernel.ErrNotFound)
}

func (s *fakeStore) SetAskFace(ctx context.Context, t Task, caseID int64, facts, face map[string]any) error {
	s.casesMu.Lock()
	defer s.casesMu.Unlock()
	cur, ok := s.tasks[t.ID]
	if !ok || !slices.ContainsFunc(s.cases, func(c Case) bool {
		return c.ID == caseID && c.TaskID == t.ID && (c.Status == CaseOpen || c.Status == CaseAtHuman)
	}) {
		return fmt.Errorf("task %s or case %d: %w", t.ID, caseID, kernel.ErrNotFound)
	}
	// a failed write leaves the card, the case and the row as they were,
	// as the store's one transaction does
	if s.askRowFails > 0 {
		s.askRowFails--
		return errors.New("the ask row: the store did not answer")
	}
	if err := s.setCaseFacts(ctx, caseID, facts); err != nil {
		return err
	}
	cur.Objective, cur.Why = t.Objective, t.Why
	s.tasks[t.ID] = cur
	return s.setCaseFace(caseID, face)
}

func (s *fakeStore) CloseClearedCard(ctx context.Context, alertID int64, taskID, reason string) error {
	t, ok := s.tasks[taskID]
	s.alertsMu.Lock()
	open := slices.ContainsFunc(s.alerts, func(a Alert) bool { return a.ID == alertID && a.Kind == AlertSigNoz && a.Verdict == "" })
	s.alertsMu.Unlock()
	if !ok || !slices.Contains(humanCardWaits, t.Status) || !open {
		return fmt.Errorf("task %s or alert %d: %w", taskID, alertID, kernel.ErrNotFound)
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
	return kernel.ErrNotFound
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

// pgStore opens the test database name, closed when the test ends, and
// runs reset on it first unless reset is empty.
func pgStore(t *testing.T, name, reset string) *PGStore {
	t.Helper()
	s, err := OpenStore(context.Background(), schematest.DSN(t, name))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	if reset != "" {
		if _, err := s.db.ExecContext(context.Background(), reset); err != nil {
			t.Fatalf("reset %q: %v", reset, err)
		}
	}
	return s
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
		return kernel.ErrNotFound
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
		return kernel.ErrNotFound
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
			return kernel.ErrNotFound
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
			return fmt.Errorf("hold-out %d of %s: %w", pp.Idx, id, kernel.ErrNotFound)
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
			return fmt.Errorf("proof %d of %s: %w", pp.Idx, id, kernel.ErrNotFound)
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
			out = append(out, textutil.Truncate(strings.TrimSpace(line), maxRevertLine))
		}
	}
	return out, nil
}

func (s *fakeStore) OverHoldCall(ctx context.Context, taskID string, since time.Time) (*OverHoldCall, error) {
	if c, ok := s.overHolds[taskID]; ok {
		return &c, nil
	}
	return nil, nil
}

// justNow is a merged fixture's finish stamp, as the database gives every
// merged row.
func justNow() *time.Time {
	now := time.Now()
	return &now
}

func (s *fakeStore) SetCaseFace(_ context.Context, caseID int64, keys map[string]any) error {
	s.casesMu.Lock()
	defer s.casesMu.Unlock()
	return s.setCaseFace(caseID, keys)
}

func (s *fakeStore) setCaseFace(caseID int64, keys map[string]any) error {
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
		st.casesMu.Lock()
		defer st.casesMu.Unlock()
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
	s.casesMu.Lock()
	defer s.casesMu.Unlock()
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
	return kernel.ErrNotFound
}

// ProviderWaits lists the rung-2 steps in progress of the repositories
// that wait on their provider as PGStore.ProviderWaits does.
func (s *fakeStore) ProviderWaits(_ context.Context) ([]WaitingStep, error) {
	s.casesMu.Lock()
	defer s.casesMu.Unlock()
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
	s.casesMu.Lock()
	defer s.casesMu.Unlock()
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
