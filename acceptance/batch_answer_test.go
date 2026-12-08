// Package acceptance holds the plan's acceptance tests. This file is the
// live check of "every plan answer in one turn" (roadmap 179, Stage 18
// item 3.7), card batch-answer-acceptance of plan #506 (3 of 3): a plan
// with three open questions is filed; one chat message answering all
// three lands as exactly one answer tool call — one turn — stores all
// three answers, posts all three comments on the issue, and resolves the
// plan's approval as superseded.
package acceptance

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/console"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The fixture plan: card t-p of issue 506, revision 3 with three open
// questions, and its pending plan approval 42 at that revision.
const (
	planTask   = "t-p"
	planIssue  = int64(506)
	planRev    = 3
	planSHA    = "a000000000000000000000000000000000000000000000000000000000000000"
	planApprID = int64(42)
)

var planFixtureQuestions = []factoryd.PlanQuestion{
	{Text: "Which timeout?", Choices: []string{"60s", "120s"}},
	{Text: "Where do retries live?", Choices: []string{"runner", "gateway"}},
	{Text: "Keep the old flag?", Choices: []string{"yes", "no"}},
}

var planWantAnswers = map[int]string{1: "60 seconds", 2: "in the runner", 3: "keep it"}

// accBatchTasks are the board's rows plus the fixture plan: its revision
// and its questions with their stored answers. answerBatch is the
// store-side batch semantics factoryd.AnswerPlanQuestions stands on:
// every entry must name an open question of the revision or none is
// stored.
type accBatchTasks struct {
	mu        sync.Mutex
	tasks     []factoryd.BoardTask
	plans     map[string][]factoryd.PlanRevision
	questions map[string][]factoryd.PlanQuestion
	proofs    map[string][]factoryd.PlanProof
}

func newAccBatchTasks() *accBatchTasks {
	qs := make([]factoryd.PlanQuestion, len(planFixtureQuestions))
	copy(qs, planFixtureQuestions)
	return &accBatchTasks{
		tasks: []factoryd.BoardTask{
			{Task: factoryd.Task{ID: planTask, Kind: "agent", Status: "waiting-human", Track: policy.TrackPlan,
				Process: "maintenance", Repository: "sf/code", IssueNumber: planIssue,
				Objective: "Every plan answer in one turn."}},
		},
		plans:     map[string][]factoryd.PlanRevision{planTask: {{TaskID: planTask, Revision: planRev, SHA256: planSHA, Plan: json.RawMessage(`{"summary":"Answer every plan question in one turn.","cards":[{"key":"batch-answer-store","role":"foundation","title":"Store the batch answer"},{"key":"answer-tool-batch","role":"integration","title":"Answer all questions in one call"}]}`)}}},
		questions: map[string][]factoryd.PlanQuestion{fmt.Sprintf("%s %d", planTask, planRev): qs},
	}
}

// ChainFacts: these cards ride no chain.
func (s *accBatchTasks) ChainFacts(context.Context, string, int64) (factoryd.ChainFacts, error) {
	return factoryd.ChainFacts{}, nil
}

func (s *accBatchTasks) Task(_ context.Context, id string) (factoryd.Task, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.tasks {
		if t.ID == id {
			return t.Task, true, nil
		}
	}
	return factoryd.Task{}, false, nil
}

func (s *accBatchTasks) ParentEnds(_ context.Context, ids []string) (map[string]time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return parentEnds(s.tasks, ids), nil
}

func (s *accBatchTasks) TaskStatuses(_ context.Context, ids []string) (map[string]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]string{}
	for _, id := range ids {
		for _, t := range s.tasks {
			if t.ID == id {
				out[id] = t.Status
			}
		}
	}
	return out, nil
}

func (s *accBatchTasks) SetAdmitted(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, bt := range s.tasks {
		if bt.ID == id {
			if bt.AdmittedAt == nil {
				now := time.Now()
				bt.AdmittedAt, bt.QueueReason, bt.QueueSince = &now, "", nil
				s.tasks[i] = bt
			}
			return nil
		}
	}
	return fmt.Errorf("task %s: %w", id, factoryd.ErrNotFound)
}

func (s *accBatchTasks) CountAdmitted(_ context.Context, repository string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, t := range s.tasks {
		if repository != "" && t.Repository != repository || t.Kind != "agent" || t.Unbound() {
			continue
		}
		if slices.Contains([]string{"running", "closing"}, t.Status) || (t.Status == "in-review" && t.Gate != factoryd.GateApproval) ||
			(t.Status == "queued" && t.AdmittedAt != nil) {
			n++
		}
	}
	return n, nil
}

func (s *accBatchTasks) ListQueuedByRepository(_ context.Context, repository string) ([]factoryd.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []factoryd.Task
	for _, bt := range s.tasks {
		if bt.Repository == repository && bt.Kind == "agent" && !bt.Unbound() && bt.Status == "queued" {
			out = append(out, bt.Task)
		}
	}
	slices.SortFunc(out, func(a, b factoryd.Task) int {
		if !a.CreatedAt.Equal(b.CreatedAt) {
			return a.CreatedAt.Compare(b.CreatedAt)
		}
		// same second: the issue number is the filing sequence, as the
		// SQL's ORDER BY; 0 means no issue and sorts last
		if a.IssueNumber != b.IssueNumber {
			if a.IssueNumber == 0 {
				return 1
			}
			if b.IssueNumber == 0 {
				return -1
			}
			return cmp.Compare(a.IssueNumber, b.IssueNumber)
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out, nil
}

func (s *accBatchTasks) TaskByPR(_ context.Context, repository string, pr int64) (factoryd.Task, bool, error) {
	cards, err := s.TasksByPR(context.Background(), repository, pr)
	if err != nil || len(cards) == 0 {
		return factoryd.Task{}, false, err
	}
	return cards[0], true, nil
}

// TasksByPR lists every card linked to pr on repository, newest first, as
// the SQL store does.
func (s *accBatchTasks) TasksByPR(_ context.Context, repository string, pr int64) ([]factoryd.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var cards []factoryd.Task
	for _, bt := range s.tasks {
		if bt.Task.Repository == repository && bt.Task.PRNumber == pr && pr != 0 {
			cards = append(cards, bt.Task)
		}
	}
	slices.SortFunc(cards, func(a, b factoryd.Task) int {
		if !a.CreatedAt.Equal(b.CreatedAt) {
			return b.CreatedAt.Compare(a.CreatedAt)
		}
		return strings.Compare(b.ID, a.ID)
	})
	return cards, nil
}

// TasksByRuling lists repository's cards citing design ruling ruling,
// oldest first, whatever their status, as the SQL store does.
func (s *accBatchTasks) TasksByRuling(_ context.Context, repository, ruling string) ([]factoryd.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var cards []factoryd.Task
	for _, bt := range s.tasks {
		if bt.Task.Repository == repository && bt.Task.ShipsRuling == ruling {
			cards = append(cards, bt.Task)
		}
	}
	slices.SortFunc(cards, func(a, b factoryd.Task) int {
		if !a.CreatedAt.Equal(b.CreatedAt) {
			return a.CreatedAt.Compare(b.CreatedAt)
		}
		return strings.Compare(a.ID, b.ID)
	})
	return cards, nil
}

func (s *accBatchTasks) TaskByIssue(_ context.Context, repository string, issue int64) (factoryd.Task, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.tasks {
		if t.Repository == repository && t.IssueNumber == issue {
			return t.Task, true, nil
		}
	}
	return factoryd.Task{}, false, nil
}

// BoardTasks lists repository's open cards, as the store does, in its
// order: a chat task is none.
func (s *accBatchTasks) BoardTasks(_ context.Context, repository string) ([]factoryd.BoardTask, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := slices.DeleteFunc(slices.Clone(s.tasks), func(t factoryd.BoardTask) bool {
		return t.Repository != repository || t.Kind == factoryd.KindChat || factoryd.Final(t.Status)
	})
	factoryd.SortBoardTasks(out)
	return out, nil
}

// ProjectImageParks: no card waits for an image here.
func (s *accBatchTasks) ProjectImageParks(context.Context, string) ([]factoryd.ImagePark, error) {
	return nil, nil
}

func (s *accBatchTasks) FinishedTasks(_ context.Context, q factoryd.FinishedQuery) ([]factoryd.BoardTask, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	page, rest := factoryd.FinishedPage(s.tasks, q)
	return page, rest, nil
}

func (s *accBatchTasks) BoardTask(_ context.Context, id string) (factoryd.BoardTask, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.tasks, func(t factoryd.BoardTask) bool { return t.ID == id })
	if i < 0 {
		return factoryd.BoardTask{}, false, nil
	}
	return s.tasks[i], true, nil
}

func (s *accBatchTasks) PlanRevision(_ context.Context, id string, n int) (factoryd.PlanRevision, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	revs := s.plans[id]
	for i := len(revs) - 1; i >= 0; i-- {
		if n == 0 || revs[i].Revision == n {
			return revs[i], true, nil
		}
	}
	return factoryd.PlanRevision{}, false, nil
}

func (s *accBatchTasks) PlanQuestions(_ context.Context, id string, revision int) ([]factoryd.PlanQuestion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.questions[fmt.Sprintf("%s %d", id, revision)]), nil
}

func (s *accBatchTasks) PlanProofs(_ context.Context, id string) ([]factoryd.PlanProof, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.proofs[id]), nil
}

func (s *accBatchTasks) PlanCards(_ context.Context, _ string) ([]factoryd.Task, error) {
	return nil, nil
}

func (s *accBatchTasks) PlanDelivered(_ context.Context, _ string) (bool, factoryd.Task, error) {
	return true, factoryd.Task{}, nil
}

func (s *accBatchTasks) CriteriaVerdicts(_ context.Context, _ string) ([]factoryd.CriterionVerdict, error) {
	return nil, nil
}

func (s *accBatchTasks) Dependencies(_ context.Context, _ string) ([]factoryd.Dependency, error) {
	return nil, nil
}

func (s *accBatchTasks) Dependents(_ context.Context, _ string) ([]factoryd.Dependency, error) {
	return nil, nil
}

func (s *accBatchTasks) RollCarries(_ context.Context, _ string) ([]factoryd.Task, error) {
	return nil, nil
}

func (s *accBatchTasks) SetBrief(_ context.Context, _, _, _ string, _ bool) error   { return nil }
func (s *accBatchTasks) MarkChatFiled(context.Context, string, int64, string) error { return nil }
func (s *accBatchTasks) SetTaskAccent(_ context.Context, _, _ string) error         { return nil }
func (s *accBatchTasks) SetObjective(_ context.Context, _, _ string) error          { return nil }
func (s *accBatchTasks) RaiseTaskBudget(_ context.Context, _ string, _ float64) (float64, float64, error) {
	return 0, 0, nil
}
func (s *accBatchTasks) AddTaskDeps(_ context.Context, _ string, _ []string) error {
	return nil
}
func (s *accBatchTasks) RemoveTaskDeps(_ context.Context, _ string, _ []string) error {
	return nil
}

func (s *accBatchTasks) answerBatch(id string, revision int, answers []factoryd.PlanAnswer, by string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := fmt.Sprintf("%s %d", id, revision)
	qs := s.questions[key]
	for _, a := range answers {
		if a.Idx < 1 || a.Idx > len(qs) {
			return factoryd.ErrNotFound
		}
		if qs[a.Idx-1].Answered() {
			return factoryd.ErrAnswered
		}
	}
	for _, a := range answers {
		qs[a.Idx-1].Answer, qs[a.Idx-1].Decision, qs[a.Idx-1].AnsweredBy = a.Text, a.Decision, by
	}
	s.questions[key] = qs
	return nil
}

func (s *accBatchTasks) answeredByIndex(idx int) (string, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := s.questions[fmt.Sprintf("%s %d", planTask, planRev)][idx-1]
	return q.Answer, q.AnsweredBy
}

func (s *accBatchTasks) openCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, q := range s.questions[fmt.Sprintf("%s %d", planTask, planRev)] {
		if !q.Answered() {
			n++
		}
	}
	return n
}

func (*accBatchTasks) CountQueue(context.Context, string) (int, error) { return 0, nil }
func (*accBatchTasks) IntakeRefusals(context.Context, string, int64) ([]factoryd.IntakeRefusal, error) {
	return nil, nil
}

func (*accBatchTasks) RoadmapHolder(context.Context, string, int, int64) (factoryd.Task, bool, error) {
	return factoryd.Task{}, false, nil
}

// accBatchApprovals are the approval_requests rows in memory;
// ResolveApprovals is factoryd.PGStore.ResolveApprovals on them.
type accBatchApprovals struct {
	mu   sync.Mutex
	rows []factoryd.ApprovalRequest
}

func (f *accBatchApprovals) ApprovalRequests(_ context.Context, status string) ([]factoryd.ApprovalRequest, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []factoryd.ApprovalRequest
	for _, r := range f.rows {
		if r.Status == status {
			out = append(out, r)
		}
	}
	return out, nil
}

func (f *accBatchApprovals) DecideApproval(_ context.Context, id int64, kind, status, by, note string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, r := range f.rows {
		if r.ID == id && r.Kind == kind && r.Status == "pending" {
			f.rows[i].Status, f.rows[i].DecidedBy, f.rows[i].DecisionNote = status, by, note
			now := time.Now()
			f.rows[i].DecidedAt = &now
			return nil
		}
	}
	return factoryd.ErrNotFound
}

func (f *accBatchApprovals) ResolveApprovals(_ context.Context, taskID, kind, status, by, note string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	var hit bool
	for i, r := range f.rows {
		if r.TaskID == taskID && r.Kind == kind && r.Status == "pending" {
			f.rows[i].Status, f.rows[i].DecidedBy, f.rows[i].DecisionNote = status, by, note
			hit = true
		}
	}
	if !hit {
		return factoryd.ErrNotFound
	}
	return nil
}

func (f *accBatchApprovals) row(id int64) factoryd.ApprovalRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.rows {
		if r.ID == id {
			return r
		}
	}
	return factoryd.ApprovalRequest{}
}

// accBatchStore is factoryd's Store seam for the plan business logic: the
// fixture's task rows, plan questions and approval requests.
type accBatchStore struct {
	tasks     *accBatchTasks
	approvals *accBatchApprovals
}

func (s *accBatchStore) Task(ctx context.Context, id string) (factoryd.Task, bool, error) {
	return s.tasks.Task(ctx, id)
}

func (s *accBatchStore) SetAdmitted(ctx context.Context, id string) error {
	return s.tasks.SetAdmitted(ctx, id)
}

func (s *accBatchStore) SetNodeWait(context.Context, string, string) error {
	panic("unused")
}

func (s *accBatchStore) SetQueueReason(context.Context, string, string, time.Time) error {
	panic("unused")
}

func (s *accBatchStore) SetCardHold(context.Context, string, factoryd.CardHold) (bool, error) {
	panic("unused")
}

func (s *accBatchStore) EndCardHold(context.Context, string, string) (bool, error) { panic("unused") }
func (s *accBatchStore) HeldOn(context.Context, string) ([]factoryd.Task, error)   { panic("unused") }

func (s *accBatchStore) SlotHolders(context.Context) ([]factoryd.Task, error) { return nil, nil }

func (s *accBatchStore) CountAdmitted(ctx context.Context, repository string) (int, error) {
	return s.tasks.CountAdmitted(ctx, repository)
}

func (s *accBatchStore) SetResumeWait(context.Context, string, string, time.Time) (bool, error) {
	panic("unused")
}

func (s *accBatchStore) ResumeWaiters(context.Context, string) ([]factoryd.Task, error) {
	return nil, nil
}

func (s *accBatchStore) ListQueuedByRepository(ctx context.Context, repository string) ([]factoryd.Task, error) {
	return s.tasks.ListQueuedByRepository(ctx, repository)
}

func (s *accBatchStore) PlanRevision(ctx context.Context, id string, n int) (factoryd.PlanRevision, bool, error) {
	return s.tasks.PlanRevision(ctx, id, n)
}

func (s *accBatchStore) PlanQuestions(ctx context.Context, id string, revision int) ([]factoryd.PlanQuestion, error) {
	return s.tasks.PlanQuestions(ctx, id, revision)
}

func (s *accBatchStore) OpenPlanQuestions(ctx context.Context, id string, revision int) (int, error) {
	qs, err := s.tasks.PlanQuestions(ctx, id, revision)
	n := 0
	for _, q := range qs {
		if q.Answer == "" {
			n++
		}
	}
	return n, err
}

func (s *accBatchStore) ConfirmationIndex(context.Context, string, int) (int, bool, error) {
	return 0, false, nil
}

func (s *accBatchStore) PutPlanProofs(context.Context, string, int, []factoryd.PlanProof) (bool, error) {
	return false, nil
}

func (s *accBatchStore) PlanProofs(ctx context.Context, id string) ([]factoryd.PlanProof, error) {
	return s.tasks.PlanProofs(ctx, id)
}

func (s *accBatchStore) UndecidedProofs(context.Context, string, int) (int, error) {
	return 0, nil
}

func (s *accBatchStore) DecidePlanProof(context.Context, string, int, int, string) error {
	return nil
}

func (s *accBatchStore) SweepPlanProofs(context.Context, string) error { return nil }

func (s *accBatchStore) FilePlanProofs(context.Context, string, []factoryd.PlanProof) error {
	return nil
}

func (s *accBatchStore) StorePlanProofs(context.Context, string) error { return nil }

func (s *accBatchStore) DropPlanProof(context.Context, string, int) (bool, error) { return false, nil }

func (s *accBatchStore) JudgePlanProofs(context.Context, string, []factoryd.PlanProof) error {
	return nil
}

func (s *accBatchStore) OpenPlanProof(context.Context, string, int) (bool, error) { return false, nil }

func (s *accBatchStore) PlansOwedProofs(context.Context) ([]string, error) { return nil, nil }

func (s *accBatchStore) PastReverts(context.Context, string) ([]string, error) {
	return nil, nil
}

func (s *accBatchStore) AnswerPlanQuestions(ctx context.Context, id string, revision int, answers []factoryd.PlanAnswer, by string) error {
	return s.tasks.answerBatch(id, revision, answers, by)
}

func (s *accBatchStore) ApprovalRequests(ctx context.Context, status string) ([]factoryd.ApprovalRequest, error) {
	return s.approvals.ApprovalRequests(ctx, status)
}

func (s *accBatchStore) ResolveApprovals(ctx context.Context, taskID, kind, status, by, note string) error {
	return s.approvals.ResolveApprovals(ctx, taskID, kind, status, by, note)
}

// The rest of factoryd's Store: the fixture plan flow touches none of it.
func (s *accBatchStore) CreateTask(ctx context.Context, t factoryd.Task) error { panic("unused") }
func (s *accBatchStore) CardBrief(context.Context, string) (factoryd.CardBrief, error) {
	panic("unused")
}
func (s *accBatchStore) SessionBriefs(context.Context, string) ([]factoryd.SessionBrief, error) {
	panic("unused")
}
func (s *accBatchStore) TransitionTask(ctx context.Context, id string, from []string, to string) error {
	panic("unused")
}
func (s *accBatchStore) CloseTask(ctx context.Context, id string, from []string, final, reason string) error {
	panic("unused")
}
func (s *accBatchStore) EndClosed(ctx context.Context, id string, from []string, reason string) error {
	panic("unused")
}
func (s *accBatchStore) MarkStarted(ctx context.Context, id string) error { panic("unused") }
func (s *accBatchStore) ListTasksByStatus(ctx context.Context, status string) ([]factoryd.Task, error) {
	panic("unused")
}
func (s *accBatchStore) FreezeCards(ctx context.Context, status string) ([]factoryd.Task, error) {
	panic("unused")
}
func (s *accBatchStore) RecentlyFinishedTasks(ctx context.Context, within time.Duration) ([]string, error) {
	panic("unused")
}
func (s *accBatchStore) SettleSpend(ctx context.Context, id string, reported float64) (bool, error) {
	panic("unused")
}
func (s *accBatchStore) UnsettledTasks(ctx context.Context, olderThan time.Duration) ([]string, error) {
	panic("unused")
}
func (s *accBatchStore) SettleSpendFinal(ctx context.Context, id string, reported float64) (bool, error) {
	panic("unused")
}
func (s *accBatchStore) RecordRefusal(ctx context.Context, repository string, issue int64, key, reason, bodySHA string) error {
	panic("unused")
}
func (s *accBatchStore) IntakeRefusals(ctx context.Context, repository string, issue int64) ([]factoryd.IntakeRefusal, error) {
	panic("unused")
}
func (s *accBatchStore) TaskByIssue(ctx context.Context, repository string, issueNumber int64) (factoryd.Task, bool, error) {
	panic("unused")
}
func (s *accBatchStore) TaskCallTotals(_ context.Context, _ string) (factoryd.TaskCallTotals, error) {
	return factoryd.TaskCallTotals{}, nil
}

func (s *accBatchStore) TaskByPR(ctx context.Context, repository string, pr int64) (factoryd.Task, bool, error) {
	return s.tasks.TaskByPR(ctx, repository, pr)
}
func (s *accBatchStore) TasksByPR(ctx context.Context, repository string, pr int64) ([]factoryd.Task, error) {
	return s.tasks.TasksByPR(ctx, repository, pr)
}
func (s *accBatchStore) TasksByRuling(ctx context.Context, repository, ruling string) ([]factoryd.Task, error) {
	return s.tasks.TasksByRuling(ctx, repository, ruling)
}
func (s *accBatchStore) SetQuestionInfo(ctx context.Context, taskID string, commentID int64, info string) error {
	panic("unused")
}
func (s *accBatchStore) SetQuestionProposal(ctx context.Context, taskID string, caseID int64, recommendation, by string, preselected map[string]any) error {
	panic("unused")
}
func (s *accBatchStore) InsertIntakeEvent(ctx context.Context, e factoryd.IntakeEvent) (int64, error) {
	panic("unused")
}
func (s *accBatchStore) DeleteIntakeEvent(ctx context.Context, id int64) error {
	panic("unused")
}
func (s *accBatchStore) ConfirmFactoryClose(ctx context.Context, taskID string, issue int64) error {
	panic("unused")
}
func (s *accBatchStore) UnconfirmedFactoryCloses(ctx context.Context, olderThan time.Duration, limit int) ([]factoryd.IntakeEvent, error) {
	panic("unused")
}
func (s *accBatchStore) ReleaseHandover(ctx context.Context, taskID string) error {
	panic("unused")
}
func (s *accBatchStore) IntakeEvents(ctx context.Context, taskID string) ([]factoryd.IntakeEvent, error) {
	panic("unused")
}
func (s *accBatchStore) AskAnchors(ctx context.Context, taskID string) ([]factoryd.AskAnchor, error) {
	panic("unused")
}
func (s *accBatchStore) TouchedByPerson(ctx context.Context, taskID string, bots ...string) (bool, error) {
	panic("unused")
}
func (s *accBatchStore) SetSignalled(ctx context.Context, id int64, signalled bool) (bool, error) {
	panic("unused")
}
func (s *accBatchStore) UnaddressedChangeRequests(ctx context.Context, taskID string) ([]factoryd.IntakeEvent, error) {
	panic("unused")
}
func (s *accBatchStore) SetTaskPR(ctx context.Context, id string, number int64) error {
	panic("unused")
}
func (s *accBatchStore) SetAgentSummary(ctx context.Context, id, summary string) error {
	panic("unused")
}
func (s *accBatchStore) SetAgentRepro(ctx context.Context, id string, repro answers.ReproAnswer) error {
	panic("unused")
}
func (s *accBatchStore) CapRefusal(ctx context.Context, taskID string, since time.Time) (*factoryd.CapRefusal, error) {
	panic("unused")
}
func (s *accBatchStore) ProviderRefusal(ctx context.Context, taskID string, since time.Time) (decision, reason string, ok bool, err error) {
	panic("unused")
}
func (s *accBatchStore) ModelAnswered(ctx context.Context, taskID string, since time.Time) (bool, error) {
	panic("unused")
}
func (s *accBatchStore) CheckinSpent(context.Context, string) (float64, error) {
	panic("unused")
}
func (s *accBatchStore) SpendAndCallsBetween(context.Context, string, time.Time, time.Time) (factoryd.CallWindow, error) {
	panic("unused")
}
func (s *accBatchStore) NewestCallAt(context.Context, string) (time.Time, error) {
	panic("unused")
}
func (s *accBatchStore) TaskSpendSince(context.Context, string, time.Time) (float64, error) {
	panic("unused")
}
func (s *accBatchStore) TaskEvents(context.Context, string, int) ([]factoryd.Event, error) {
	panic("unused")
}
func (s *accBatchStore) TaskEventsOfKind(context.Context, string, string, int) ([]factoryd.Event, error) {
	panic("unused")
}
func (s *accBatchStore) Dependencies(context.Context, string) ([]factoryd.Dependency, error) {
	panic("unused")
}
func (s *accBatchStore) BoardTasks(context.Context, string) ([]factoryd.BoardTask, error) {
	panic("unused")
}
func (s *accBatchStore) OpenPlans(context.Context, string) ([]factoryd.Task, error) {
	panic("unused")
}
func (s *accBatchStore) Enforced(context.Context, time.Time) (policy.Enforced, error) {
	panic("unused")
}
func (s *accBatchStore) NewestCapReset(context.Context, string, string, time.Time) (*policy.CapReset, error) {
	panic("unused")
}
func (s *accBatchStore) Free(ctx context.Context, r policy.HoldRequest) (policy.TaskFree, policy.Free, error) {
	panic("unused")
}
func (s *accBatchStore) CalibrateEstimate(ctx context.Context, r policy.HoldRequest) (policy.HoldRequest, int, error) {
	panic("unused")
}
func (s *accBatchStore) Opening(ctx context.Context, taskID, ref string) (policy.Opening, error) {
	panic("unused")
}
func (s *accBatchStore) SetTaskModelAlias(ctx context.Context, id, alias string) error {
	panic("unused")
}
func (s *accBatchStore) PauseQueue(ctx context.Context, p factoryd.QueuePause) (bool, error) {
	panic("unused")
}
func (s *accBatchStore) QueuePause(ctx context.Context, project string) (factoryd.QueuePause, bool, error) {
	return factoryd.QueuePause{}, false, nil
}
func (s *accBatchStore) SetQueuePauseRevert(ctx context.Context, project, taskID string) error {
	panic("unused")
}
func (s *accBatchStore) ChainHeadRow(ctx context.Context, repository string) (string, string, bool, error) {
	panic("unused")
}
func (s *accBatchStore) ClearQueuePause(ctx context.Context, project string) error { panic("unused") }
func (s *accBatchStore) PutLiveSession(ctx context.Context, l factoryd.LiveSession) error {
	panic("unused")
}
func (s *accBatchStore) SetLiveSessionLines(ctx context.Context, taskID string, lines int) error {
	panic("unused")
}
func (s *accBatchStore) SetLiveSessionDeadline(ctx context.Context, taskID, owner string, deadline time.Time, added time.Duration, budget float64) error {
	panic("unused")
}
func (s *accBatchStore) SetLiveSessionPod(ctx context.Context, taskID, owner, uid, node, boot string, running, deadline time.Time) error {
	panic("unused")
}
func (s *accBatchStore) SetLiveSessionStopping(ctx context.Context, taskID, owner string, at time.Time) error {
	panic("unused")
}
func (s *accBatchStore) LiveSession(ctx context.Context, taskID string) (factoryd.LiveSession, bool, error) {
	return factoryd.LiveSession{}, false, nil
}
func (s *accBatchStore) DeleteLiveSession(ctx context.Context, taskID string) error { return nil }
func (s *accBatchStore) ReleaseLiveSession(ctx context.Context, taskID, owner string) (bool, error) {
	return true, nil
}
func (s *accBatchStore) TakeLiveSession(ctx context.Context, taskID, from, to string) (bool, error) {
	return true, nil
}
func (s *accBatchStore) CreateHumanCard(context.Context, factoryd.Task, factoryd.HumanAsk) (factoryd.Task, bool, error) {
	panic("unused")
}
func (s *accBatchStore) StandingQuestion(context.Context, string, string) (factoryd.Task, bool, error) {
	panic("unused")
}
func (s *accBatchStore) AddAskLine(context.Context, string, string, string) error {
	panic("unused")
}
func (s *accBatchStore) SwitchToPlan(ctx context.Context, id string, capabilities []string) (bool, error) {
	panic("unused")
}
func (s *accBatchStore) ProjectByRepository(ctx context.Context, repository string) (factoryd.Project, bool, error) {
	panic("unused")
}
func (s *accBatchStore) SetTaskUsage(ctx context.Context, id string, u factoryd.TaskUsage) error {
	panic("unused")
}
func (s *accBatchStore) ResetTaskUsage(ctx context.Context, id string) error {
	panic("unused")
}
func (s *accBatchStore) SetTaskProofLines(ctx context.Context, id string, lines int) error {
	panic("unused")
}
func (s *accBatchStore) SetTaskSizeBudget(ctx context.Context, id, size string, heldCents int64, eur float64) error {
	panic("unused")
}
func (s *accBatchStore) DeliverySeen(ctx context.Context, id string) (bool, error) { panic("unused") }
func (s *accBatchStore) RecordDelivery(ctx context.Context, id string) error       { panic("unused") }
func (s *accBatchStore) PruneDeliveries(ctx context.Context, age time.Duration) error {
	panic("unused")
}
func (s *accBatchStore) Record(ctx context.Context, e factoryd.Event) (int64, error) {
	panic("unused")
}
func (s *accBatchStore) AlertByFingerprint(ctx context.Context, kind, fingerprint string) (factoryd.Alert, bool, error) {
	panic("unused")
}
func (s *accBatchStore) OpenCase(ctx context.Context, c factoryd.Case) (factoryd.Case, bool, error) {
	panic("unused")
}
func (s *accBatchStore) AppendCaseStep(ctx context.Context, st factoryd.CaseStep) (int64, error) {
	panic("unused")
}
func (s *accBatchStore) EndCaseStep(ctx context.Context, st factoryd.CaseStep) error {
	panic("unused")
}
func (s *accBatchStore) EnsureChatTask(ctx context.Context, name, repository string, budget float64, at time.Time) (factoryd.Task, error) {
	panic("unused")
}
func (s *accBatchStore) ToHuman(ctx context.Context, id int64) error {
	panic("unused")
}
func (s *accBatchStore) StartRung1Step(ctx context.Context, taskID string, limit int, st factoryd.CaseStep) (int64, bool, error) {
	panic("unused")
}
func (s *accBatchStore) AppendCaseProblem(ctx context.Context, id int64, suffix string) error {
	panic("unused")
}
func (s *accBatchStore) SetCaseFact(ctx context.Context, id int64, key, value string) error {
	panic("unused")
}
func (s *accBatchStore) SetCaseFacts(ctx context.Context, id int64, facts map[string]any) error {
	panic("unused")
}
func (s *accBatchStore) SetCaseWake(ctx context.Context, id int64, rung int, on []string, at *time.Time) error {
	panic("unused")
}
func (s *accBatchStore) StartRungStep(ctx context.Context, st factoryd.CaseStep) (int64, error) {
	panic("unused")
}
func (s *accBatchStore) PendingCaseSignals(ctx context.Context, at time.Time, limit int) ([]factoryd.PendingSignal, error) {
	panic("unused")
}
func (s *accBatchStore) SettleCaseSignal(ctx context.Context, caseID int64, name string, done bool) error {
	panic("unused")
}
func (s *accBatchStore) DueCases(ctx context.Context, now time.Time, limit int) ([]factoryd.Case, error) {
	panic("unused")
}
func (s *accBatchStore) ExpireSteps(ctx context.Context, now time.Time) ([]factoryd.CaseStep, error) {
	panic("unused")
}

func (s *accBatchStore) WaitCaseStep(ctx context.Context, id int64, found string) error {
	panic("unused")
}

func (s *accBatchStore) ProviderWaits(ctx context.Context) ([]factoryd.WaitingStep, error) {
	panic("unused")
}

func (s *accBatchStore) RearmCaseSteps(ctx context.Context, ids []int64, due time.Time) ([]int64, error) {
	panic("unused")
}

func (s *accBatchStore) ProviderOutageCards(ctx context.Context) ([]factoryd.Task, error) {
	panic("unused")
}
func (s *accBatchStore) MonitorEvents(ctx context.Context, after int64, kinds []string, limit int) ([]factoryd.Event, error) {
	panic("unused")
}
func (s *accBatchStore) SetMonitorCursor(ctx context.Context, eventID int64) error {
	panic("unused")
}
func (s *accBatchStore) FlaggedEnds(ctx context.Context) ([]string, error) {
	panic("unused")
}
func (s *accBatchStore) ResolveCase(ctx context.Context, id int64, r factoryd.CaseResolution, d *factoryd.CaseDraw, st *factoryd.CaseStep, _ *factoryd.TaskSignal) error {
	panic("unused")
}
func (s *accBatchStore) WithdrawCase(ctx context.Context, id int64, reason string) error {
	panic("unused")
}
func (s *accBatchStore) CaseByID(ctx context.Context, id int64) (factoryd.Case, error) {
	panic("unused")
}
func (s *accBatchStore) OpenCasesOf(ctx context.Context, taskID string) ([]factoryd.Case, error) {
	panic("unused")
}
func (s *accBatchStore) NewestAskCase(ctx context.Context, taskID string) (factoryd.Case, error) {
	panic("unused")
}
func (s *accBatchStore) ModelAnsweredSince(context.Context, string, time.Time) (time.Time, error) {
	panic("unused")
}
func (s *accBatchStore) SessionsStartedSince(context.Context, time.Time) (int, error) {
	panic("unused")
}
func (s *accBatchStore) PlatformDeaths(context.Context, time.Time) ([]factoryd.PodDeath, error) {
	panic("unused")
}
func (s *accBatchStore) CasesOf(ctx context.Context, taskID string) ([]factoryd.Case, error) {
	panic("unused")
}
func (s *accBatchStore) SetCaseFace(context.Context, int64, map[string]any) error {
	return nil
}

func (s *accBatchStore) CaseSteps(ctx context.Context, caseID int64) ([]factoryd.CaseStep, error) {
	panic("unused")
}
func (s *accBatchStore) OpenCasesIn(ctx context.Context, repository string) ([]factoryd.Case, error) {
	panic("unused")
}
func (s *accBatchStore) ReconcileCases(ctx context.Context, repository string) (factoryd.CaseHealReport, error) {
	panic("unused")
}
func (s *accBatchStore) InsertSession(ctx context.Context, sess factoryd.Session) error {
	panic("unused")
}
func (s *accBatchStore) Session(ctx context.Context, id string) (factoryd.Session, bool, error) {
	panic("unused")
}
func (s *accBatchStore) RecentSessions(ctx context.Context, taskID string, before time.Time, n int) ([]factoryd.Session, error) {
	panic("unused")
}
func (s *accBatchStore) UpdateSession(ctx context.Context, id string, findings []string, restartState []byte) error {
	panic("unused")
}
func (s *accBatchStore) SetTaskRisk(ctx context.Context, id, class string) error { panic("unused") }
func (s *accBatchStore) SetTaskAlertFingerprint(ctx context.Context, id, fingerprint string) error {
	panic("unused")
}
func (s *accBatchStore) SetTaskImage(ctx context.Context, id, digest string, egress []string) error {
	panic("unused")
}
func (s *accBatchStore) SetTaskImageName(ctx context.Context, id, image string) error {
	panic("unused")
}
func (s *accBatchStore) SetObjective(ctx context.Context, id, objective string) error {
	panic("unused")
}
func (s *accBatchStore) ImagePark(ctx context.Context, task string) (factoryd.ImagePark, bool, error) {
	return factoryd.ImagePark{}, false, nil
}
func (s *accBatchStore) ParkImage(ctx context.Context, p factoryd.ImagePark, waits bool) (factoryd.ImagePark, error) {
	panic("unused")
}
func (s *accBatchStore) OpenToolCard(ctx context.Context, repository, target string) (factoryd.Task, bool, error) {
	panic("unused")
}
func (s *accBatchStore) SetTaskMergeCommit(ctx context.Context, id, commit string) error {
	panic("unused")
}
func (s *accBatchStore) PutMergeReceipt(context.Context, string, factoryd.MergeReceipt) (bool, error) {
	panic("unused")
}
func (s *accBatchStore) MergeReceipt(context.Context, string) (factoryd.MergeReceipt, bool, error) {
	panic("unused")
}
func (s *accBatchStore) OpenApproval(ctx context.Context, a factoryd.ApprovalRequest) (int64, error) {
	panic("unused")
}
func (s *accBatchStore) DecideApproval(ctx context.Context, id int64, kind, status, by, note string) error {
	panic("unused")
}
func (s *accBatchStore) UndecideApproval(ctx context.Context, id int64, reason string) error {
	panic("unused")
}
func (s *accBatchStore) ReopenApproval(ctx context.Context, taskID, kind, note string) error {
	panic("unused")
}
func (s *accBatchStore) NewestApproval(ctx context.Context, taskID, kind string) (factoryd.ApprovalRequest, bool, error) {
	panic("unused")
}
func (s *accBatchStore) SetGate(ctx context.Context, id, gate string, since time.Time) error {
	panic("unused")
}
func (s *accBatchStore) InsertAlert(ctx context.Context, a factoryd.Alert) (int64, error) {
	panic("unused")
}
func (s *accBatchStore) ResolveAlert(ctx context.Context, id int64, kind, verdict, by string, detail map[string]any) error {
	panic("unused")
}
func (s *accBatchStore) JudgeOpenTaskAlerts(ctx context.Context, taskID, verdict, by string) error {
	panic("unused")
}
func (s *accBatchStore) JudgeTaskAlerts(ctx context.Context, taskID, kind, verdict, by string) error {
	panic("unused")
}
func (s *accBatchStore) ScreeningLetRun(ctx context.Context, taskID string) (bool, error) {
	panic("unused")
}
func (s *accBatchStore) OpenReportTask(ctx context.Context, t factoryd.Task) (factoryd.Task, error) {
	panic("unused")
}
func (s *accBatchStore) ReportOf(ctx context.Context, parent, source string) (factoryd.Task, bool, error) {
	panic("unused")
}
func (s *accBatchStore) TasksByParent(ctx context.Context, id string) ([]factoryd.Task, error) {
	panic("unused")
}
func (s *accBatchStore) PlanCards(ctx context.Context, plan string) ([]factoryd.Task, error) {
	panic("unused")
}

func (s *accBatchStore) OpenGroups(context.Context) (map[string][]factoryd.Group, error) {
	panic("unused")
}

func (s *accBatchStore) PlanClosed(context.Context, string) (time.Time, bool, error) {
	panic("unused")
}

func (s *accBatchStore) PlanClosesToFinish(context.Context) (map[string]string, error) {
	panic("unused")
}

func (s *accBatchStore) PlanMerged(context.Context, string) (bool, error) {
	panic("unused")
}

func (s *accBatchStore) PlansBetweenRounds(context.Context) ([]string, error) {
	panic("unused")
}

func (s *accBatchStore) Release(context.Context, string) (factoryd.Release, error) {
	panic("unused")
}

func (s *accBatchStore) Releases(context.Context) ([]factoryd.Release, error) {
	panic("unused")
}

func (s *accBatchStore) RecordReleaseAsk(context.Context, string, string, bool, time.Time) error {
	panic("unused")
}

func (s *accBatchStore) PutReleaseHold(context.Context, string, time.Time, time.Time, time.Time, time.Time) (bool, error) {
	panic("unused")
}

func (s *accBatchStore) SetDeployNow(context.Context, string, string, time.Time, factoryd.Event) error {
	panic("unused")
}

func (s *accBatchStore) ClearDeployNow(context.Context, string, string) error {
	panic("unused")
}

func (s *accBatchStore) EndReleaseHold(context.Context, string, factoryd.Event) error {
	panic("unused")
}

func (s *accBatchStore) ClearToldHeld(context.Context, string, string) error {
	panic("unused")
}

func (s *accBatchStore) FixesMergedSince(context.Context, string, time.Time) ([]factoryd.Task, error) {
	panic("unused")
}

func (s *accBatchStore) SetTaskPlanRevision(context.Context, string, int) error {
	panic("unused")
}

func (s *accBatchStore) UpdatePlanCardBrief(context.Context, string, factoryd.Task) error {
	panic("unused")
}

func (s *accBatchStore) PutCriteriaVerdicts(context.Context, string, string, string, []factoryd.CriterionVerdict) error {
	panic("unused")
}

func (s *accBatchStore) ClosePlanWithWaivers(context.Context, string, string, func(context.Context) (factoryd.PlanClose, error)) error {
	panic("unused")
}

func (s *accBatchStore) DeleteVerdictsButApprover(context.Context, string, string) error {
	panic("unused")
}

func (s *accBatchStore) CriteriaVerdicts(context.Context, string) ([]factoryd.CriterionVerdict, error) {
	panic("unused")
}

func (s *accBatchStore) CriteriaVerdictTasks(context.Context) ([]string, error) { panic("unused") }

func (s *accBatchStore) PlansAwaitingCriteria(context.Context) ([]string, error) { panic("unused") }

func (s *accBatchStore) PutGateVerdicts(context.Context, string, string, string, []factoryd.CriterionVerdict, []string) error {
	panic("unused")
}

func (s *accBatchStore) PlanCatches(context.Context, string) ([]factoryd.PlanCatch, error) {
	panic("unused")
}
func (s *accBatchStore) AddTaskDeps(ctx context.Context, id string, dependsOn []string) error {
	panic("unused")
}
func (s *accBatchStore) RemoveTaskDeps(ctx context.Context, id string, dependsOn []string) error {
	panic("unused")
}
func (s *accBatchStore) OpenDependencies(ctx context.Context, id string) ([]factoryd.Dependency, error) {
	panic("unused")
}
func (s *accBatchStore) WaitingDependents(ctx context.Context, id string) ([]string, error) {
	panic("unused")
}
func (s *accBatchStore) Dependents(ctx context.Context, id string) ([]factoryd.Dependency, error) {
	panic("unused")
}
func (s *accBatchStore) ReplaceCard(ctx context.Context, id, status string, t factoryd.Task) (bool, error) {
	panic("unused")
}
func (s *accBatchStore) CreateSuccessor(ctx context.Context, id string, t factoryd.Task) error {
	panic("unused")
}
func (s *accBatchStore) MoveDependents(ctx context.Context, from, to string) ([]string, error) {
	panic("unused")
}
func (s *accBatchStore) FundCard(ctx context.Context, id string, eur, ceiling float64, e factoryd.Event) (float64, float64, error) {
	panic("unused")
}
func (s *accBatchStore) PoolDrawn(ctx context.Context, repository string, month time.Time) (policy.Draw, error) {
	panic("unused")
}
func (s *accBatchStore) CardDrawn(ctx context.Context, taskID string) (policy.Draw, error) {
	panic("unused")
}
func (s *accBatchStore) DrawCard(ctx context.Context, taskID string, d factoryd.CaseDraw) (bool, error) {
	panic("unused")
}
func (s *accBatchStore) AddPlanRevision(ctx context.Context, id string, plan json.RawMessage, sha string) (int, error) {
	panic("unused")
}
func (s *accBatchStore) SetPlanDraft(ctx context.Context, id string, plan json.RawMessage, findings []string) error {
	panic("unused")
}
func (s *accBatchStore) DeletePlanDraft(ctx context.Context, id string) error {
	panic("unused")
}
func (s *accBatchStore) PlanDraft(ctx context.Context, id string) (factoryd.PlanDraft, bool, error) {
	panic("unused")
}
func (s *accBatchStore) PutPlanQuestions(ctx context.Context, id string, revision int, qs []factoryd.PlanQuestion) (bool, error) {
	panic("unused")
}
func (s *accBatchStore) PutPlanConfirmation(ctx context.Context, id string, revision int, q factoryd.PlanQuestion) (int, bool, error) {
	panic("unused")
}
func (s *accBatchStore) PlanConfirmed(ctx context.Context, id string) (int, bool, error) {
	panic("unused")
}
func (s *accBatchStore) PutPlanCatches(ctx context.Context, id string, revision int, kind, finder string, details []string) (bool, error) {
	panic("unused")
}

// AnswerPlanQuestion is factoryd.PGStore.AnswerPlanQuestion on the fixture's // rows: an unknown number answers ErrNotFound, an answered one ErrAnswered.
func (s *accBatchStore) AnswerPlanQuestion(ctx context.Context, id string, revision, idx int, decision, answer, by string) error {
	return s.tasks.answerBatch(id, revision, []factoryd.PlanAnswer{{Idx: idx, Text: answer, Decision: decision}}, by)
}
func (s *accBatchStore) CreatePlanCard(ctx context.Context, t factoryd.Task) (factoryd.Task, error) {
	panic("unused")
}
func (s *accBatchStore) SetTaskIssue(ctx context.Context, id string, issue int64) error {
	panic("unused")
}
func (s *accBatchStore) UncommittedRolls(ctx context.Context, taskID string) ([]factoryd.RollRequest, error) {
	panic("unused")
}
func (s *accBatchStore) TaskRolls(ctx context.Context, taskID string) ([]factoryd.RollRequest, error) {
	panic("unused")
}
func (s *accBatchStore) ForgetRollRequest(ctx context.Context, sha string) error {
	panic("unused")
}
func (s *accBatchStore) MarkRollsCommitted(ctx context.Context, taskID string, shas []string, head string) error {
	panic("unused")
}
func (s *accBatchStore) RollHead(ctx context.Context, taskID string) (string, error) { panic("unused") }
func (s *accBatchStore) RebaseRolls(ctx context.Context, taskID, head string) (bool, error) {
	panic("unused")
}
func (s *accBatchStore) SetTaskSHA(ctx context.Context, id, sha string) error { panic("unused") }
func (s *accBatchStore) EnterQueue(ctx context.Context, project, taskID string) (factoryd.QueueSpot, error) {
	panic("unused")
}
func (s *accBatchStore) MergeQueuePlaces(ctx context.Context) (map[string]factoryd.QueuePlace, error) {
	panic("unused")
}
func (s *accBatchStore) QueueHead(ctx context.Context, project string) (string, bool, error) {
	panic("unused")
}
func (s *accBatchStore) LeaveQueue(ctx context.Context, taskID string) (project string, left bool, err error) {
	panic("unused")
}
func (s *accBatchStore) WaitingQueueHeads(ctx context.Context) ([]string, error) { panic("unused") }
func (s *accBatchStore) RoutineRunOfTask(ctx context.Context, taskID string) (factoryd.RoutineRun, bool, error) {
	panic("unused")
}
func (s *accBatchStore) EndRoutineRun(ctx context.Context, project, routine string, run int, outcome, note, taskID string, issue int64, costEUR float64) error {
	panic("unused")
}
func (s *accBatchStore) SetBumpLoopRun(context.Context, string, string, int, string, string) error {
	panic("unused")
}
func (s *accBatchStore) BumpRunsInFlight(context.Context) ([]factoryd.RoutineRun, error) {
	panic("unused")
}
func (*accBatchStore) MonthSpend(context.Context, time.Time) (factoryd.MonthSpend, error) {
	return factoryd.MonthSpend{}, nil
}

func (*accBatchStore) ProjectMonthSpend(context.Context, string, time.Time) (factoryd.ProjectSpend, error) {
	return factoryd.ProjectSpend{}, nil
}

func (*accBatchStore) CountQueue(context.Context, string) (int, error) { return 0, nil }

func (*accBatchStore) PassedOver(context.Context, factoryd.Task, time.Time) (int64, error) {
	return 0, nil
}

// accBatchPolicies serves the fixture tree as the version in force.
type accBatchPolicies struct{ tree policy.Tree }

func (p accBatchPolicies) CurrentPolicy(context.Context) (policy.Version, bool, error) {
	return policy.Version{ID: 12, Commit: "c12", Tree: p.tree, LoadedAt: time.Now(), ActivatedAt: time.Now()}, true, nil
}

// accBatchChat is the chat store in memory: one conversation, its messages
// and proposals, on the fixture's task rows.
type accBatchChat struct {
	mu        sync.Mutex
	msgs      []factoryd.ChatMessage
	atts      []factoryd.ChatAttachment
	proposals []accBatchProposal
	openQ     map[string]openQuestion
	tasks     *accBatchTasks
}

type accBatchProposal struct {
	factoryd.ChatProposal
	used time.Time
}

func (f *accBatchChat) EnsureChatTask(_ context.Context, name, repository string, budget float64, at time.Time) (factoryd.Task, error) {
	id := factoryd.ChatTaskID(name, at)
	f.tasks.mu.Lock()
	defer f.tasks.mu.Unlock()
	for i := range f.tasks.tasks {
		if f.tasks.tasks[i].ID == id {
			f.tasks.tasks[i].BudgetEUR = max(f.tasks.tasks[i].BudgetEUR, budget)
			return f.tasks.tasks[i].Task, nil
		}
	}
	t := factoryd.Task{ID: id, Kind: factoryd.KindChat, Status: "running", BudgetEUR: budget, Repository: repository}
	f.tasks.tasks = append(f.tasks.tasks, factoryd.BoardTask{Task: t})
	return t, nil
}

func (f *accBatchChat) AddAsk(ctx context.Context, repository, login string, m factoryd.ChatMessage, _ factoryd.PokeDelivery) (int64, error) {
	return f.AddChatMessage(ctx, repository, login, m)
}

func (f *accBatchChat) AddChatMessage(_ context.Context, _, _ string, m factoryd.ChatMessage) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m.ID = f.nextID()
	m.At = time.Now()
	m.Conversation = 1
	f.msgs = append(f.msgs, m)
	if q := factoryd.OpenedQuestion(m); q != "" {
		f.openQ = putOpenQ(f.openQ, repository, login, m.Conversation, q, false)
	}
	return m.ID, nil
}

func (f *accBatchChat) ChatOpenQuestion(_ context.Context, repository, login string, conversation int64) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	q, passed := openQOf(f.openQ, repository, login, conversation)
	return q, passed, nil
}

func (f *accBatchChat) PutChatQuestion(_ context.Context, repository, login string, conversation int64, question string, carried bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.openQ = putOpenQ(f.openQ, repository, login, conversation, question, carried)
	return nil
}

// nextID is one past the highest message id; f.mu held.
func (f *accBatchChat) nextID() int64 {
	var n int64
	for _, m := range f.msgs {
		n = max(n, m.ID)
	}
	return n + 1
}

func (f *accBatchChat) Conversation(_ context.Context, _, _ string, n int64) (factoryd.ChatConversation, bool, error) {
	return factoryd.ChatConversation{Number: n, State: factoryd.ThreadActive, Current: true}, true, nil
}

func (f *accBatchChat) OpenConversation(context.Context, string, string, int64) error { return nil }

func (f *accBatchChat) RenameConversation(context.Context, string, string, int64, string) (bool, error) {
	return true, nil
}

func (f *accBatchChat) ModelTitle(context.Context, string, string, int64, string, string) (bool, error) {
	return true, nil
}

func (f *accBatchChat) MarkSeen(context.Context, string, string, int64) error { return nil }

func (f *accBatchChat) MarkCleared(context.Context, string, string, int64) error { return nil }

func (f *accBatchChat) EnsureInbox(context.Context, string, string) (int64, error) { return 0, nil }

func (f *accBatchChat) EnsureCardThread(context.Context, string, string, string) (int64, error) {
	return 0, nil
}

func (f *accBatchChat) CardThreadFor(context.Context, string, string) (string, int64, bool, error) {
	return "", 0, false, nil
}

func (f *accBatchChat) CardThreads(context.Context, string, []string) (map[string]factoryd.CardThread, error) {
	return map[string]factoryd.CardThread{}, nil
}

func (f *accBatchChat) ArchiveConversation(context.Context, string, string, int64, bool) (bool, error) {
	return true, nil
}

func (f *accBatchChat) SetChatIntake(context.Context, string, bool, string, time.Time) error {
	return nil
}

func (f *accBatchChat) ChatIntakeClosed(context.Context, string) (bool, error) {
	return false, nil
}

func (f *accBatchChat) ChatIntake(context.Context, string) (factoryd.IntakeRow, bool, error) {
	return factoryd.IntakeRow{}, false, nil
}

func (f *accBatchChat) AbandonChatMessage(context.Context, string, string, int64, int64) ([]int64, error) {
	return nil, nil
}
func (f *accBatchChat) DeleteConversation(context.Context, string, string, int64) (int64, []int64, error) {
	return 0, nil, nil
}

func (f *accBatchChat) StartQueued(_ context.Context, _, _ string, id int64) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := slices.IndexFunc(f.msgs, func(m factoryd.ChatMessage) bool { return m.ID == id && m.Queued })
	if i < 0 {
		return 0, nil
	}
	m := f.msgs[i]
	f.msgs = slices.Delete(f.msgs, i, i+1)
	m.ID, m.Queued, m.At = f.nextID(), false, time.Now()
	f.msgs = append(f.msgs, m)
	return m.ID, nil
}

func (f *accBatchChat) RequeueChatMessage(_ context.Context, _, _ string, id int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if i := slices.IndexFunc(f.msgs, func(m factoryd.ChatMessage) bool { return m.ID == id }); i >= 0 {
		f.msgs[i].Queued = true
	}
	return nil
}

func (f *accBatchChat) ChatMessages(_ context.Context, _, _ string, _ int64, limit int) ([]factoryd.ChatMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	all := slices.Clone(f.msgs)
	if limit > 0 && len(all) > limit {
		all = all[len(all)-limit:]
	}
	return all, nil
}

func (f *accBatchChat) ChatMessagesAfter(_ context.Context, _, _ string, _, after int64, limit int) ([]factoryd.ChatMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []factoryd.ChatMessage
	for _, m := range f.msgs {
		if m.ID > after && len(out) < limit {
			out = append(out, m)
		}
	}
	return out, nil
}

func (f *accBatchChat) AddChatAttachment(_ context.Context, _, _ string, a factoryd.ChatAttachment) (factoryd.ChatAttachment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	a.ID, a.At = f.nextID(), time.Now()
	f.atts = append(f.atts, a)
	return a, nil
}

func (f *accBatchChat) ChatAttachments(_ context.Context, _, _ string, conversation int64) ([]factoryd.ChatAttachment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []factoryd.ChatAttachment
	for _, a := range f.atts {
		if a.Conversation == conversation {
			out = append(out, a)
		}
	}
	return out, nil
}

func (f *accBatchChat) ChatAttachmentByID(_ context.Context, _ string, id int64) (factoryd.ChatAttachment, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := slices.IndexFunc(f.atts, func(a factoryd.ChatAttachment) bool { return a.ID == id })
	if i < 0 {
		return factoryd.ChatAttachment{}, false, nil
	}
	return f.atts[i], true, nil
}

func (f *accBatchChat) CurrentConversation(context.Context, string, string) (int64, error) {
	return 1, nil
}

func (f *accBatchChat) NewConversation(context.Context, string, string) (int64, error) { return 1, nil }

func (f *accBatchChat) SideConversation(context.Context, string, string, string) (int64, error) {
	return 2, nil
}

func (f *accBatchChat) Conversations(context.Context, string, string) ([]factoryd.ChatConversation, error) {
	return nil, nil
}

func (f *accBatchChat) ProjectConversations(context.Context, string) ([]factoryd.ChatConversation, error) {
	return nil, nil
}

func (f *accBatchChat) AddChatWatch(context.Context, string, string, int64, string) error { return nil }

func (f *accBatchChat) RemoveChatWatch(context.Context, string, string, string) (bool, error) {
	return true, nil
}

func (f *accBatchChat) AddChatTimer(context.Context, string, string, int64, time.Time, string, string, string) error {
	return nil
}

func (f *accBatchChat) DropHumanTimers(context.Context, string, string, int64) error {
	return nil
}

func (f *accBatchChat) ChatAsks(context.Context, string, string) ([]factoryd.ChatAsk, error) {
	return nil, nil
}

func (f *accBatchChat) ProposalStates(_ context.Context, _, _ string, tokens []string, now time.Time) ([]factoryd.ProposalState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]factoryd.ProposalState, len(tokens))
	for i, token := range tokens {
		out[i] = factoryd.ProposalState{Token: token, State: "expired"}
		for _, p := range f.proposals {
			if p.Token != token || now.After(p.ExpiresAt) {
				continue
			}
			state := "pending"
			if !p.used.IsZero() {
				state = "used"
			}
			out[i] = factoryd.ProposalState{Token: token, State: state}
		}
	}
	return out, nil
}

func (f *accBatchChat) TaskSpendSince(context.Context, string, time.Time) (float64, error) {
	return 0, nil
}

// BudgetStoppedThreads finds none: the rig stores its rows without their
// owners.
func (f *accBatchChat) BudgetStoppedThreads(context.Context, string) ([]factoryd.ChatConversation, error) {
	return nil, nil
}

func (f *accBatchChat) ProjectMonthSpend(context.Context, string, time.Time) (factoryd.ProjectSpend, error) {
	return factoryd.ProjectSpend{}, nil
}

func (f *accBatchChat) PutProposal(_ context.Context, p factoryd.ChatProposal) error {
	if (p.Kind == "ask") != p.ExpiresAt.IsZero() {
		return factoryd.ErrProposalExpiry
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.proposals = append(f.proposals, accBatchProposal{ChatProposal: p})
	return nil
}

func (f *accBatchChat) ReadProposal(_ context.Context, kind, token, repository, login string, now time.Time) (factoryd.ChatProposal, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range f.proposals {
		if p.Kind != kind || p.Token != token || p.Repository != repository {
			continue
		}
		switch {
		case p.Login != login:
			return factoryd.ChatProposal{}, factoryd.ErrOthersProposal
		case !p.used.IsZero():
			return factoryd.ChatProposal{}, factoryd.ErrUsedProposal
		case !p.ExpiresAt.IsZero() && now.After(p.ExpiresAt):
			return factoryd.ChatProposal{}, factoryd.ErrNoProposal
		}
		return p.ChatProposal, nil
	}
	return factoryd.ChatProposal{}, factoryd.ErrNoProposal
}

func (f *accBatchChat) TakeProposal(_ context.Context, kind, token, repository, login string, now time.Time) (factoryd.ChatProposal, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, p := range f.proposals {
		if p.Kind != kind || p.Token != token || p.Repository != repository || !p.used.IsZero() || !p.ExpiresAt.IsZero() && now.After(p.ExpiresAt) {
			continue
		}
		if p.Login != login {
			return factoryd.ChatProposal{}, factoryd.ErrOthersProposal
		}
		p.used = now
		f.proposals[i] = p
		return p.ChatProposal, nil
	}
	return factoryd.ChatProposal{}, factoryd.ErrNoProposal
}

func (f *accBatchChat) LiveAskBinds(_ context.Context, repository, login string, conversation int64, now time.Time) ([]factoryd.ChatProposal, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rows := threadRows(f.msgs, conversation)
	var binds []factoryd.ChatProposal
	for _, p := range f.proposals {
		if p.Repository == repository && p.Login == login && p.Conversation == conversation && askLive(rows, p.ChatProposal, p.used, now) {
			binds = append(binds, p.ChatProposal)
		}
	}
	return binds, nil
}

func (f *accBatchChat) OpenChatAsks(context.Context, string, string) ([]factoryd.ChatMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return openAsks(f.msgs), nil
}

func (f *accBatchChat) PurgeProposals(_ context.Context, before time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := len(f.proposals)
	f.proposals = slices.DeleteFunc(f.proposals, func(p accBatchProposal) bool {
		return !p.ExpiresAt.IsZero() && p.ExpiresAt.Before(before) && (p.used.IsZero() || p.Kind == "undo") || askDead(f.msgs, p.ChatProposal)
	})
	return int64(n - len(f.proposals)), nil
}

// batchWorkflows is factoryd's Workflows seam: it records each signal the
// answers send to the plan's workflow.
type batchWorkflows struct{ rig *batchRig }

func (w batchWorkflows) Start(context.Context, string) error { return nil }

func (w batchWorkflows) StartRoutineRun(context.Context, factoryd.RoutineRunInput) error { return nil }

func (w batchWorkflows) Signal(_ context.Context, taskID, signal string, sig factoryd.TaskSignal) error {
	w.rig.noteSignal(fmt.Sprintf("%s %s %d %d by %s", signal, taskID, sig.Revision, sig.Index, sig.Author))
	return nil
}

func (w batchWorkflows) Reopen(_ context.Context, taskID, signal string, sig factoryd.TaskSignal) error {
	w.rig.noteSignal(fmt.Sprintf("reopen %s %s by %s", taskID, signal, sig.Author))
	return nil
}

// batchForgejo is the sign-in's provider and the issue tracker: it hands
// out tokens, says who the bearer is, and records every comment body
// posted on an issue.
type batchForgejo struct {
	mu        sync.Mutex
	t         *testing.T
	challenge string
	tokenN    int
	commentN  int64
	comments  []string
}

func (f *batchForgejo) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path == "/login/oauth/access_token" {
		if err := r.ParseForm(); err != nil {
			f.t.Errorf("token form: %v", err)
		}
		if r.PostForm.Get("grant_type") == "authorization_code" {
			sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
			if base64.RawURLEncoding.EncodeToString(sum[:]) != f.challenge {
				http.Error(w, `{"error":"failed PKCE code challenge"}`, http.StatusBadRequest)
				return
			}
		}
		f.tokenN++
		json.NewEncoder(w).Encode(map[string]any{"access_token": fmt.Sprintf("access-%d", f.tokenN),
			"refresh_token": fmt.Sprintf("refresh-%d", f.tokenN), "token_type": "bearer", "expires_in": 3600})
		return
	}
	if r.Method == http.MethodGet && r.URL.Path == "/api/v1/user" {
		json.NewEncoder(w).Encode(map[string]any{"login": "sebastian"})
		return
	}
	if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/issues/506/comments") {
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			f.t.Errorf("decode comment: %v", err)
		}
		f.comments = append(f.comments, body["body"])
		f.commentN++
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{"id": f.commentN})
		return
	}
	http.Error(w, "no such call: "+r.URL.Path, http.StatusNotFound)
}

func (f *batchForgejo) postedComments() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.comments)
}

// batchRig is the console over the fixture plan with the production
// business logic wired: console.New rejects a Config whose plan seams are
// nil, so the rig wraps factoryd's own AnswerPlanQuestions (and siblings)
// over the fixture store — the same functions cmd/factoryd wires — and
// records each workflow signal the answers send. Its policy tree carries
// chat.confirm [], so the agent's answer call runs at once inside the
// member's turn: one message, one turn.
type batchRig struct {
	c       *console.Console
	srv     *httptest.Server
	tasks   *accBatchTasks
	apprs   *accBatchApprovals
	evs     *acceptEvents
	gw      *gateway
	fg      *batchForgejo
	mu      sync.Mutex
	signals []string
	ck      *http.Cookie
	csrf    string
}

func (r *batchRig) noteSignal(s string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.signals = append(r.signals, s)
}

func (r *batchRig) approvalRow(id int64) factoryd.ApprovalRequest { return r.apprs.row(id) }

func (r *batchRig) eventRows(kind string) []factoryd.Event {
	r.evs.mu.Lock()
	defer r.evs.mu.Unlock()
	var out []factoryd.Event
	for _, e := range r.evs.rows {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

// batchPolicyTree is the configuration tree the rig enforces: the code
// project with an empty confirm list, so a write tool call runs at once.
func batchPolicyTree(t *testing.T) policy.Tree {
	t.Helper()
	files := map[string][]byte{
		policy.FilePolicy: []byte(policy.Header(policy.FilePolicy) + "\n" + `version: 1
budget: {task_default_eur: 2, task_max_eur: 5, day_eur: 20, month_eur: 50}
limits: {sessions: 3, agent_time: 10m, supervisor_calls: 3, supervisor_timeout: 6m, stronger_after: 1}
classes:
  coder: {session: code, models: [small], tools: {}, review_model: big, supervisor_model: supervisor}
  planner: {session: plan, models: [plan-cheap], tools: {}, supervisor_model: supervisor}
prices:
  max_output_tokens: {small: 24576, plan-cheap: 24576, big: 18432, supervisor: 18432, operator: 4096, pulse: 2048}
approvers: [sebastian]
risk:
  classes: [{name: normal, outcome: requires_approval}]
  rules: []
  default: normal
envelope_default: {monthly_eur: 10, server_types: [cx23], max_count: 2, max_lease_hours: 4, volume_max_gb: 20}
chat: {confirm: []}
`),
		policy.ProjectFile(accBatchProject): []byte(policy.Header(policy.ProjectFile(accBatchProject)) + "\n" + `repository: sf/code
merge_rule: human
objects: seed
agents: coder
process: maintenance
tokens: {read: forgejo-ci-registrar, actions: forgejo-ci-registrar, merge: forgejo-merge}
`),
		policy.ProcessFile("maintenance"): []byte(policy.Header(policy.ProcessFile("maintenance")) + "\n" + `tracks:
  direct: {class: coder}
  plan: {class: planner, plan: {max_cards: 8, min_cards: 2, foundation: true, integration: true}}
dependencies: {wait_until: done, on_failed: human}
merge: {queue: project}
stages:
  - {name: checks, on_findings: agent, enabled: true}
  - {name: policy, on_findings: fail, enabled: true}
  - {name: approval, on_findings: human, enabled: true}
  - {name: merge, on_findings: human, enabled: true}
`),
	}
	tree, err := policy.ParseTree(files)
	if err != nil {
		t.Fatalf("the fixture tree: %v", err)
	}
	return tree
}

const accBatchProject = "ai-software-factory-code"

func newBatchRig(t *testing.T) *batchRig {
	t.Helper()
	tree := batchPolicyTree(t)
	tasks := newAccBatchTasks()
	apprs := &accBatchApprovals{rows: []factoryd.ApprovalRequest{
		{ID: planApprID, Kind: factoryd.ApprovalPlan, TaskID: planTask, Project: "sf/code", Status: "pending",
			Spec: json.RawMessage(fmt.Sprintf(`{"revision":%d,"sha256":%q}`, planRev, planSHA))},
	}}
	evs := &acceptEvents{bus: factoryd.NewEventBus()}
	store := &accBatchStore{tasks: tasks, approvals: apprs}
	fg := &batchForgejo{t: t}
	fgsrv := httptest.NewServer(http.HandlerFunc(fg.serve))
	t.Cleanup(fgsrv.Close)
	gw := &gateway{t: t}
	gwsrv := httptest.NewServer(gw)
	t.Cleanup(gwsrv.Close)
	r := &batchRig{tasks: tasks, apprs: apprs, evs: evs, gw: gw, fg: fg}
	wf := batchWorkflows{rig: r}
	cfg := console.Config{
		PublicURL: "https://console.example", ForgejoURL: fgsrv.URL, ForgejoPublicURL: "https://git.example",
		ClientID: "cid", ClientSecret: "csecret", SessionKey: []byte("0123456789abcdef0123456789abcdef"),
		Sessions: newAcceptSessions(), Tasks: tasks, Timelines: acceptObjects{},
		Policies: accBatchPolicies{tree: tree}, Costs: &acceptLedger{},
		Writers: func(context.Context) (string, map[string][]string, error) {
			return "sf/code", map[string][]string{"sf/code": {"sebastian"}}, nil
		},
		Writes: func(_ context.Context, repository, user string) (bool, error) {
			return repository == "sf/code" && user == "sebastian", nil
		},
		Approvals: apprs, Resources: &acceptResources{}, Alerts: &acceptAlerts{},
		Projects: &acceptProjects{rows: []factoryd.Project{{Name: accBatchProject, Repository: "sf/code",
			MergeRule: "human", Objects: policy.ObjectsSeed, Agents: "coder", File: true, Process: "maintenance",
			Tracks: tree.Processes["maintenance"].Tracks}}},
		Events: evs, Bus: evs.bus, Chat: &accBatchChat{tasks: tasks},
		Operator: &factoryd.OperatorModel{GatewayURL: gwsrv.URL, Token: "gw-token"},
		AnswerPlan: func(ctx context.Context, taskID string, revision, idx int, decision, answer, by string) error {
			return factoryd.AnswerPlan(ctx, store, wf, taskID, revision, idx, decision, answer, by)
		},
		AnswerPlanQuestions: func(ctx context.Context, taskID string, revision int, answers []factoryd.PlanAnswer, by string) error {
			return factoryd.AnswerPlanQuestions(ctx, store, wf, taskID, revision, answers, by)
		},
	}
	cardReads(&cfg, nil, tasks)
	c, err := console.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	r.c = c
	r.srv = httptest.NewServer(c)
	t.Cleanup(r.srv.Close)
	r.login(t)
	return r
}

// login runs the console's own sign-in as the provider answers it: /login,
// the callback with the code, and the session cookie and CSRF token of the
// project's writer who logs in.
func (r *batchRig) login(t *testing.T) {
	t.Helper()
	rec := r.get("/login")
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("/login = %d", rec.Code)
	}
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	r.fg.mu.Lock()
	r.fg.challenge = loc.Query().Get("code_challenge")
	r.fg.mu.Unlock()
	cb := r.get("/auth/callback?code=the-code&state="+url.QueryEscape(loc.Query().Get("state")),
		cookieOf(rec, "__Host-console-login"))
	ck := cookieOf(cb, "__Host-console")
	if ck == nil || cb.Code != http.StatusSeeOther {
		t.Fatalf("the callback = %d, session cookie set: %v", cb.Code, ck != nil)
	}
	page := r.get("/", ck)
	if page.Code != http.StatusOK {
		t.Fatalf("the board after the login = %d: %s", page.Code, page.Body)
	}
	m := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindSubmatch(page.Body.Bytes())
	if m == nil {
		t.Fatalf("no csrf token on the board page")
	}
	r.ck, r.csrf = ck, string(m[1])
}

func (r *batchRig) get(path string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	req, err := http.NewRequest(http.MethodGet, r.srv.URL+path, nil)
	if err != nil {
		panic(err)
	}
	for _, ck := range cookies {
		req.AddCookie(ck)
	}
	rec := httptest.NewRecorder()
	r.srv.Config.Handler.ServeHTTP(rec, req)
	return rec
}

// postChat sends one chat message as the member and reads back the
// stream's events as "event data".
func (r *batchRig) postChat(message string) (int, []string) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	w.WriteField("message", message)
	w.WriteField("csrf", r.csrf)
	w.Close()
	req, err := http.NewRequest(http.MethodPost, r.srv.URL+"/projects/"+accBatchProject+"/chat", &buf)
	if err != nil {
		panic(err)
	}
	req.Header.Set("Content-Type", w.FormDataContentType())
	req.AddCookie(r.ck)
	resp, err := r.srv.Client().Do(req)
	if err != nil {
		panic(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		panic(err)
	}
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		return resp.StatusCode, []string{strings.TrimSpace(string(body))}
	}
	var events []string
	for _, msg := range strings.Split(strings.TrimSuffix(string(body), "\n\n"), "\n\n") {
		lines := strings.Split(msg, "\n")
		data := ""
		if len(lines) > 1 {
			data = strings.TrimPrefix(lines[1], "data: ")
		}
		events = append(events, strings.TrimPrefix(lines[0], "event: ")+" "+data)
	}
	return resp.StatusCode, events
}

// TestOneMessageAnswersAllPlanQuestionsInOneTurn is plan #506's acceptance
// item (card batch-answer-acceptance, 3 of 3): the member's one message
// answering the plan's three questions produces exactly one answer tool
// call carrying all three answers, all three answers are stored, all
// three comments are posted on the issue, and the plan's approval
// resolves as superseded.
func TestOneMessageAnswersAllPlanQuestionsInOneTurn(t *testing.T) {
	r := newBatchRig(t)
	r.gw.replies = [][]string{
		{fetchCall(1, "answer", `{"task_id":"t-p","revision":3,"answers":[{"question":1,"text":"60 seconds"},{"question":2,"text":"in the runner"},{"question":3,"text":"keep it"}]}`)},
		{say("All three answers are in.")},
	}
	code, events := r.postChat("Q1: 60 seconds. Q2: in the runner. Q3: keep it.")
	if code != http.StatusOK {
		t.Fatalf("chat = %d: %v", code, events)
	}

	// 1. exactly one answer tool call carried all three answers: one turn.
	n := 0
	for _, e := range events {
		if !strings.HasPrefix(e, "tool ") || !strings.Contains(e, `"name":"answer"`) || strings.Contains(e, `,"name":"`+console.ToolSchemaName+`"`) {
			continue
		}
		n++
		var payload struct {
			Name      string `json:"name"`
			Arguments struct {
				TaskID   string `json:"task_id"`
				Revision int    `json:"revision"`
				Answers  []struct {
					Question int    `json:"question"`
					Text     string `json:"text"`
				} `json:"answers"`
			} `json:"arguments"`
			Result string `json:"result"`
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(e, "tool ")), &payload); err != nil {
			t.Fatalf("the tool event %q: %v", e, err)
		}
		in := payload.Arguments
		if in.TaskID != planTask || in.Revision != planRev || len(in.Answers) != 3 {
			t.Fatalf("the answer call = %+v, want %s revision %d with 3 answers", in, planTask, planRev)
		}
		for _, a := range in.Answers {
			if planWantAnswers[a.Question] != a.Text {
				t.Errorf("the call's answer %d = %q, want %q", a.Question, a.Text, planWantAnswers[a.Question])
			}
		}
		if !strings.Contains(payload.Result, "Answered") {
			t.Fatalf("the one answer call did not apply: %s", payload.Result)
		}
	}
	if n != 1 {
		t.Fatalf("%d answer tool calls, want exactly one (one turn):\n%s", n, strings.Join(events, "\n"))
	}

	// 2. all three answers are stored, as the member's, and none stays open.
	for idx, want := range planWantAnswers {
		got, by := r.tasks.answeredByIndex(idx)
		if got != want {
			t.Errorf("question %d stored %q, want %q", idx, got, want)
		}
		if by != "sebastian" {
			t.Errorf("question %d answered by %q, want sebastian", idx, by)
		}
	}
	if open := r.tasks.openCount(); open != 0 {
		t.Fatalf("%d questions of revision %d stay open, want 0", open, planRev)
	}

	// 3. all three comments are posted on the plan's issue as the member's,
	// in the production format of factoryd.PlanAnswerComment: "Answer N: <text>".
	comments := r.fg.postedComments()
	for idx, want := range planWantAnswers {
		comment := fmt.Sprintf("Answer %d: %s", idx, want)
		if !slices.Contains(comments, comment) {
			t.Errorf("the issue holds no comment %q; it holds %v", comment, comments)
		}
	}

	// 4. the plan's approval resolved as superseded: the planner revises
	// revision 3 with the answers. Production resolves it with status
	// 'denied' and a decision note starting 'superseded'
	// (factoryd.AnswerPlanQuestions), so both are asserted.
	row := r.approvalRow(planApprID)
	if row.Status != "denied" {
		t.Fatalf("the plan approval = %q, want denied (resolved as superseded)", row.Status)
	}
	if !strings.HasPrefix(row.DecisionNote, "superseded") {
		t.Fatalf("the plan approval's note = %q, want it to start with 'superseded'", row.DecisionNote)
	}
	if row.DecidedBy != factoryd.FactoryDecider {
		t.Fatalf("the plan approval decided by %q, want %q", row.DecidedBy, factoryd.FactoryDecider)
	}

	// 5. the flow's spine: three plan_question_answered event rows, and the
	// plan's workflow signalled once per answer — never one call per
	// question across turns.
	evRows := r.eventRows(factoryd.EventPlanQuestionAnswered)
	if len(evRows) != 3 {
		t.Fatalf("%d plan_question_answered events, want 3: %+v", len(evRows), evRows)
	}
	for _, e := range evRows {
		if e.TaskID != planTask || e.IssueNumber != planIssue || e.Actor != "sebastian" || e.Via != factoryd.ViaChat {
			t.Errorf("the event row = %+v, want %s #%d by sebastian via chat", e, planTask, planIssue)
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	signalled := 0
	for _, s := range r.signals {
		if strings.HasPrefix(s, factoryd.SignalPlanAnswered+" ") {
			signalled++
		}
	}
	if signalled != 3 {
		t.Fatalf("%d plan_answered signals, want one per answer: %v", signalled, r.signals)
	}
}

func (f *accBatchChat) SaveSummary(context.Context, string, string, int64, factoryd.ThreadSummary) error {
	return nil
}

func (f *accBatchChat) ThreadTokens(context.Context, string, time.Time) (int, error) { return 0, nil }

func (f *accBatchChat) ThreadTotals(context.Context, string) (int, float64, error) { return 0, 0, nil }

func (s *accBatchStore) OverHoldCall(ctx context.Context, taskID string, since time.Time) (*factoryd.OverHoldCall, error) {
	panic("unused")
}

func (s *accBatchStore) BudgetRefused(ctx context.Context, taskID string, since time.Time) (bool, error) {
	panic("unused")
}

func (s *accBatchStore) PauseQueueForRevert(context.Context, factoryd.QueuePause) (bool, error) {
	return false, nil
}

func (s *accBatchStore) PlanQueuePauses(context.Context) ([]factoryd.QueuePause, error) {
	return nil, nil
}

func (s *accBatchStore) MarkReverted(context.Context, string, time.Time) (bool, error) {
	return false, nil
}

func (s *accBatchStore) ClearRevertPause(context.Context, string, string) error {
	return nil
}

func (s *accBatchTasks) PlanClosed(context.Context, string) (time.Time, bool, error) {
	return time.Time{}, false, nil
}

func (s *accBatchTasks) PlanMerged(context.Context, string) (bool, error) { return false, nil }

func (w batchWorkflows) Terminate(context.Context, string, string, string) error { return nil }

func (w batchWorkflows) Alive(context.Context, string) (bool, error) { return true, nil }
func (w batchWorkflows) ExecutionStatus(context.Context, string, string) (string, error) {
	return factoryd.ExecutionRunning, nil
}
func (w batchWorkflows) RunningRuns(context.Context) ([]factoryd.RunningRun, error) { return nil, nil }
