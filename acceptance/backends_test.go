package acceptance

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// stubForgejo is demo-app's repository as Forgejo answers it: issues filed
// and labelled, comments posted, the task branch and its pull request. The
// card's workflow reads its state through the same server the intake filed
// on, so no step of the chain is stubbed away.
type stubForgejo struct {
	mu       sync.Mutex
	base     string // the httptest server's URL; set by server
	issues   []string
	num      int64
	labels   map[int64][]string
	comments []stubComment
	tokens   []factoryd.TokenRef
}

// stubComment is one posted comment, the bot its author.
type stubComment struct {
	id   int64
	body string
}

func (f *stubForgejo) baseURL() string { return f.base }

func (f *stubForgejo) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		repo := "/api/v1/repos/demo-app/demo-app"
		fork := "/api/v1/repos/factory-agent/demo-app"
		var n, m int64
		switch {
		case r.Method == http.MethodGet && r.URL.Path == repo:
			io.WriteString(w, `{"default_branch":"main"}`)
		case r.Method == http.MethodGet && r.URL.Path == repo+"/branches/main":
			io.WriteString(w, `{"commit":{"id":"sha-demo-main"}}`)
		case r.Method == http.MethodGet && r.URL.Path == repo+"/issues":
			io.WriteString(w, `[]`)
		case r.Method == http.MethodPost && r.URL.Path == repo+"/issues":
			var in struct{ Title, Body string }
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			f.num++
			f.issues = append(f.issues, in.Title+"\n\n"+in.Body)
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"number":%d,"html_url":"https://git.example/demo-app/demo-app/issues/%d"}`, f.num, f.num)
		case r.Method == http.MethodPut && fmtScan(r.URL.Path, repo+"/issues/%d/labels", &n):
			var in struct{ Labels []string }
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if f.labels == nil {
				f.labels = map[int64][]string{}
			}
			f.labels[n] = in.Labels
			io.WriteString(w, `[]`)
		case r.Method == http.MethodGet && fmtScan(r.URL.Path, repo+"/issues/%d/labels", &n):
			out := []map[string]string{}
			for _, l := range f.labels[n] {
				out = append(out, map[string]string{"name": l})
			}
			if err := json.NewEncoder(w).Encode(out); err != nil {
				t.Errorf("labels answer: %v", err)
			}
		case r.Method == http.MethodPost && fmtScan(r.URL.Path, repo+"/issues/%d/comments", &n):
			var in struct{ Body string }
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			id := int64(len(f.comments) + 1)
			f.comments = append(f.comments, stubComment{id: id, body: in.Body})
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"id":%d}`, id)
		case r.Method == http.MethodGet && fmtScan(r.URL.Path, repo+"/issues/%d/comments", &n):
			out := []map[string]any{}
			for _, c := range f.comments {
				out = append(out, map[string]any{"id": c.id, "body": c.body, "user": map[string]string{"login": "factory-agent"}})
			}
			if err := json.NewEncoder(w).Encode(out); err != nil {
				t.Errorf("comments answer: %v", err)
			}
		case r.Method == http.MethodPatch && fmtScan2(r.URL.Path, repo+"/issues/%d/comments/%d", &n, &m):
			var in struct{ Body string }
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			for i, c := range f.comments {
				if c.id == m {
					f.comments[i].body = in.Body
				}
			}
			io.WriteString(w, `{}`)
		case r.Method == http.MethodGet && fmtScan(r.URL.Path, repo+"/issues/%d", &n):
			io.WriteString(w, `{"state":"open"}`)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, fork+"/branches/"):
			io.WriteString(w, `{"commit":{"id":"c-branch"}}`)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, fork+"/git/commits/"):
			io.WriteString(w, `{"commit":{"message":"factory task t: add it\n","committer":{"email":"factory-agent@factory.local"}},"parents":[]}`)
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, fork+"/branches/"):
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == repo+"/pulls":
			io.WriteString(w, `[]`)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, repo+"/pulls/"):
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/users/factory-agent/tokens"):
			list, _ := json.Marshal(f.tokens)
			w.Write(list) // #nosec G104 -- a test stub's answer
		case r.Method == http.MethodDelete && fmtScan(r.URL.Path, "/api/v1/users/factory-agent/tokens/%d", &n):
			f.tokens = slices.DeleteFunc(f.tokens, func(tok factoryd.TokenRef) bool { return tok.ID == n })
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected forgejo call %s %s", r.Method, r.URL.Path)
			http.Error(w, "unexpected", http.StatusTeapot)
		}
	}))
	f.base = srv.URL
	return srv
}

func fmtScan(path, format string, n *int64) bool {
	c, err := fmt.Sscanf(path, format, n)
	return err == nil && c == 1 && fmt.Sprintf(format, *n) == path
}

// fmtScan2 is fmtScan for a path with two numbers.
func fmtScan2(path, format string, n, m *int64) bool {
	c, err := fmt.Sscanf(path, format, n, m)
	return err == nil && c == 2 && fmt.Sprintf(format, *n, *m) == path
}

// stubObjects is the timeline's object store in memory.
type stubObjects struct {
	mu   sync.Mutex
	data map[string][]byte
}

func (o *stubObjects) Put(_ context.Context, key string, body []byte) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.data == nil {
		o.data = map[string][]byte{}
	}
	o.data[key] = slices.Clone(body)
	return nil
}

func (o *stubObjects) Get(_ context.Context, key string) ([]byte, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.data[key]), nil
}

func (o *stubObjects) Delete(_ context.Context, key string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.data, key)
	return nil
}

// acceptanceStore is the task and alert rows behind both the intake and
// the card's workflow: the same Store interface the shipped PGStore
// answers, so every activity runs its real code.
type acceptanceStore struct {
	mu     sync.Mutex
	tasks  map[string]factoryd.Task
	alerts []factoryd.Alert
	events []factoryd.IntakeEvent
	// confirmedCloses are the factory_closed rows ConfirmFactoryClose marked, by task and issue.
	confirmedCloses map[[2]any]bool
	sessions        []factoryd.Session
	queue           []string // the merge queue, oldest first
	deps            map[string][]string
	approvals       []factoryd.ApprovalRequest
	// receipts are the stored merge receipts by task id (roadmap 66)
	receipts map[string]factoryd.MergeReceipt
}

func newAcceptanceStore() *acceptanceStore {
	return &acceptanceStore{tasks: map[string]factoryd.Task{}, deps: map[string][]string{}, receipts: map[string]factoryd.MergeReceipt{}}
}

func (s *acceptanceStore) CreateTask(_ context.Context, t factoryd.Task) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t.Kind == "" {
		t.Kind = "agent"
	}
	if t.CreatedAt.IsZero() {
		t.CreatedAt = time.Now()
	}
	if t.Kind == "agent" && t.Gate == "" {
		t.Gate, t.GateSince = factoryd.GateIntake, &t.CreatedAt
	}
	s.tasks[t.ID] = t
	return nil
}

func (s *acceptanceStore) Task(_ context.Context, id string) (factoryd.Task, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tasks[id]
	return t, ok, nil
}

func (s *acceptanceStore) TransitionTask(_ context.Context, id string, from []string, to string) error {
	if to == "closed" {
		return fmt.Errorf("task %s: a card ends closed through EndClosed, which stores why it closed", id)
	}
	return s.transition(id, from, to, "")
}

// EndClosed moves task id to closed and stores reason, as PGStore.EndClosed
// does.
func (s *acceptanceStore) EndClosed(_ context.Context, id string, from []string, reason string) error {
	return s.transition(id, from, "closed", reason)
}

// transition moves task id from one of from to to, with reason as its
// closing reason when it ends closed.
func (s *acceptanceStore) transition(id string, from []string, to, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tasks[id]
	if !ok || !slices.Contains(from, t.Status) {
		return fmt.Errorf("task %s: %w (not in %v, cannot move to %s)", id, factoryd.ErrNotFound, from, to)
	}
	t.Status = to
	if factoryd.Final(to) {
		now := time.Now()
		t.FinishedAt, t.Gate, t.GateSince = &now, "", nil
	}
	if to == "closed" {
		t.ClosingReason = reason
	}
	s.tasks[id] = t
	return nil
}

func (s *acceptanceStore) CloseTask(ctx context.Context, id string, from []string, final, reason string) error {
	if err := s.TransitionTask(ctx, id, from, "closing"); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.tasks[id]
	t.ClosingFinal, t.ClosingReason = final, reason
	s.tasks[id] = t
	return nil
}

func (s *acceptanceStore) MarkStarted(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tasks[id]
	if !ok || !slices.Contains([]string{"queued", "waiting-deps", "running", "in-review", "waiting-human", "waiting-poster"}, t.Status) {
		return fmt.Errorf("task %s: %w", id, factoryd.ErrNotFound)
	}
	t.Status = "running"
	s.tasks[id] = t
	return nil
}

func (s *acceptanceStore) SetAdmitted(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tasks[id]
	if !ok {
		return fmt.Errorf("task %s: %w", id, factoryd.ErrNotFound)
	}
	if t.AdmittedAt == nil {
		now := time.Now()
		t.AdmittedAt, t.QueueReason, t.QueueSince = &now, "", nil
		s.tasks[id] = t
	}
	return nil
}

func (s *acceptanceStore) SetNodeWait(context.Context, string, string) error { return nil }

func (s *acceptanceStore) SetQueueReason(_ context.Context, id, reason string, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tasks[id]
	if !ok || t.AdmittedAt != nil || t.QueueReason == reason {
		return nil
	}
	if !strings.HasPrefix(t.QueueReason, factoryd.WorkBoundReason) || !strings.HasPrefix(reason, factoryd.WorkBoundReason) {
		t.QueueSince = &now
	}
	t.QueueReason = reason
	s.tasks[id] = t
	return nil
}

func (s *acceptanceStore) SlotHolders(context.Context) ([]factoryd.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []factoryd.Task
	for _, t := range s.tasks {
		if factoryd.HoldsSlot(t) {
			out = append(out, t)
		}
	}
	return out, nil
}

func (s *acceptanceStore) CountAdmitted(_ context.Context, repository string) (int, error) {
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

func (s *acceptanceStore) SetResumeWait(context.Context, string, string, time.Time) (bool, error) {
	panic("unused")
}

func (s *acceptanceStore) ResumeWaiters(context.Context, string) ([]factoryd.Task, error) {
	return nil, nil
}

func (s *acceptanceStore) ListQueuedByRepository(_ context.Context, repository string) ([]factoryd.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []factoryd.Task
	for _, t := range s.tasks {
		if t.Repository == repository && t.Kind == "agent" && !t.Unbound() && t.Status == "queued" {
			out = append(out, t)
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

func (s *acceptanceStore) ListTasksByStatus(_ context.Context, status string) ([]factoryd.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []factoryd.Task
	for _, t := range s.tasks {
		if t.Status == status {
			out = append(out, t)
		}
	}
	return out, nil
}

func (s *acceptanceStore) FreezeCards(_ context.Context, status string) ([]factoryd.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []factoryd.Task
	for _, t := range s.tasks {
		if t.Source == factoryd.SourceFreezeCard && t.Status == status {
			out = append(out, t)
		}
	}
	slices.SortFunc(out, func(a, b factoryd.Task) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

func (s *acceptanceStore) RecentlyFinishedTasks(context.Context, time.Duration) ([]string, error) {
	return nil, nil
}

func (s *acceptanceStore) SettleSpend(_ context.Context, id string, reported float64) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tasks[id]
	if !ok {
		return false, fmt.Errorf("task %s: not found", id)
	}
	changed := reported > t.SpentEUR
	t.SpentEUR = max(t.SpentEUR, reported)
	s.tasks[id] = t
	return changed, nil
}

func (s *acceptanceStore) UnsettledTasks(context.Context, time.Duration) ([]string, error) {
	return nil, nil
}

func (s *acceptanceStore) SettleSpendFinal(_ context.Context, id string, reported float64) (bool, error) {
	return s.SettleSpend(context.Background(), id, reported)
}

func (s *acceptanceStore) TaskCallTotals(_ context.Context, _ string) (factoryd.TaskCallTotals, error) {
	return factoryd.TaskCallTotals{}, nil
}

func (s *acceptanceStore) TaskByPR(_ context.Context, repository string, number int64) (factoryd.Task, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.tasks {
		if t.Repository == repository && t.PRNumber == number && number != 0 {
			return t, true, nil
		}
	}
	return factoryd.Task{}, false, nil
}

// TasksByPR lists every card linked to number on repository, newest first,
// as the SQL store does: a webhook on a factory pull request picks the
// open card among them.
func (s *acceptanceStore) TasksByPR(_ context.Context, repository string, number int64) ([]factoryd.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var cards []factoryd.Task
	for _, t := range s.tasks {
		if t.Repository == repository && t.PRNumber == number && number != 0 {
			cards = append(cards, t)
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

// TasksByRuling lists repository's cards citing design ruling ruling on
// their Ships line, oldest first, whatever their status, as the SQL
// store does: the review gate unions their stated clauses.
func (s *acceptanceStore) TasksByRuling(_ context.Context, repository, ruling string) ([]factoryd.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var cards []factoryd.Task
	for _, t := range s.tasks {
		if t.Repository == repository && t.ShipsRuling == ruling {
			cards = append(cards, t)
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

func (s *acceptanceStore) RecordRefusal(context.Context, string, int64, string, string, string) error {
	return nil
}

func (s *acceptanceStore) IntakeRefusals(context.Context, string, int64) ([]factoryd.IntakeRefusal, error) {
	return nil, nil
}

// TaskByIssue mirrors PGStore.TaskByIssue: the live card first, the
// newest one among the rest.
func (s *acceptanceStore) TaskByIssue(_ context.Context, repository string, issueNumber int64) (factoryd.Task, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var held []factoryd.Task
	for _, t := range s.tasks {
		if t.Repository == repository && t.IssueNumber == issueNumber && issueNumber != 0 {
			held = append(held, t)
		}
	}
	slices.SortFunc(held, func(a, b factoryd.Task) int {
		if da, db := factoryd.Final(a.Status), factoryd.Final(b.Status); da != db {
			if da {
				return 1
			}
			return -1
		}
		return cmp.Or(b.CreatedAt.Compare(a.CreatedAt), strings.Compare(b.ID, a.ID))
	})
	if len(held) == 0 {
		return factoryd.Task{}, false, nil
	}
	return held[0], true, nil
}

func (s *acceptanceStore) SetQuestionInfo(context.Context, string, int64, string) error {
	return nil
}

func (s *acceptanceStore) SetQuestionProposal(context.Context, string, int64, string, string, map[string]any) error {
	return nil
}

func (s *acceptanceStore) InsertIntakeEvent(_ context.Context, e factoryd.IntakeEvent) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if slices.ContainsFunc(s.events, func(have factoryd.IntakeEvent) bool {
		return (e.DeliveryID != "" && have.DeliveryID == e.DeliveryID) ||
			(e.CommentID != 0 && have.TaskID == e.TaskID && have.Kind == e.Kind && have.CommentID == e.CommentID) ||
			(e.Kind == factoryd.IntakeHandover && have.TaskID == e.TaskID && have.Kind == factoryd.IntakeHandover)
	}) {
		return 0, nil
	}
	e.ID = 1
	if n := len(s.events); n > 0 {
		e.ID = s.events[n-1].ID + 1
	}
	if e.CreatedAt.IsZero() {
		e.CreatedAt = time.Now()
	}
	s.events = append(s.events, e)
	return e.ID, nil
}

func (s *acceptanceStore) DeleteIntakeEvent(_ context.Context, id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = slices.DeleteFunc(s.events, func(e factoryd.IntakeEvent) bool { return e.ID == id })
	return nil
}

func (s *acceptanceStore) ConfirmFactoryClose(_ context.Context, taskID string, issue int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !slices.ContainsFunc(s.events, func(e factoryd.IntakeEvent) bool {
		return e.TaskID == taskID && e.Kind == factoryd.IntakeFactoryClosed && e.CommentID == issue
	}) {
		return nil
	}
	if s.confirmedCloses == nil {
		s.confirmedCloses = map[[2]any]bool{}
	}
	s.confirmedCloses[[2]any{taskID, issue}] = true
	return nil
}

func (s *acceptanceStore) UnconfirmedFactoryCloses(_ context.Context, olderThan time.Duration, limit int) ([]factoryd.IntakeEvent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []factoryd.IntakeEvent
	for _, e := range s.events {
		if e.Kind == factoryd.IntakeFactoryClosed && !s.confirmedCloses[[2]any{e.TaskID, e.CommentID}] && (e.CommentID == 0 || time.Since(e.CreatedAt) > olderThan) && len(out) < limit {
			out = append(out, e)
		}
	}
	return out, nil
}

func (s *acceptanceStore) ReleaseHandover(_ context.Context, taskID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = slices.DeleteFunc(s.events, func(e factoryd.IntakeEvent) bool {
		return e.TaskID == taskID && e.Kind == factoryd.IntakeHandover
	})
	return nil
}

func (s *acceptanceStore) TouchedByPerson(_ context.Context, taskID string, bots ...string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.events {
		if e.TaskID == taskID && e.Author != factoryd.FactoryDecider && !slices.Contains(bots, e.Author) {
			return true, nil
		}
	}
	return false, nil
}

func (s *acceptanceStore) IntakeEvents(_ context.Context, taskID string) ([]factoryd.IntakeEvent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []factoryd.IntakeEvent
	for _, e := range s.events {
		if e.TaskID == taskID {
			out = append(out, e)
		}
	}
	return out, nil
}

func (s *acceptanceStore) AskAnchors(context.Context, string) ([]factoryd.AskAnchor, error) {
	return nil, nil
}

func (s *acceptanceStore) SetSignalled(_ context.Context, id int64, signalled bool) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, e := range s.events {
		if e.ID == id {
			s.events[i].Signalled = signalled
			return true, nil
		}
	}
	return false, nil
}

func (s *acceptanceStore) UnaddressedChangeRequests(_ context.Context, taskID string) ([]factoryd.IntakeEvent, error) {
	return nil, nil
}

func (s *acceptanceStore) SetTaskPR(_ context.Context, id string, number int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.tasks[id]
	t.PRNumber = number
	s.tasks[id] = t
	return nil
}

func (s *acceptanceStore) SetAgentSummary(_ context.Context, id, summary string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.tasks[id]
	t.AgentSummary = summary
	s.tasks[id] = t
	return nil
}

func (s *acceptanceStore) SetAgentRepro(_ context.Context, id string, repro answers.ReproAnswer) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.tasks[id]
	t.AgentRepro = repro
	s.tasks[id] = t
	return nil
}

func (s *acceptanceStore) CapRefusal(context.Context, string, time.Time) (*factoryd.CapRefusal, error) {
	return nil, nil
}

func (s *acceptanceStore) ProviderRefusal(context.Context, string, time.Time) (string, string, bool, error) {
	return "", "", false, nil
}

func (s *acceptanceStore) ModelAnswered(context.Context, string, time.Time) (bool, error) {
	return false, nil
}

func (s *acceptanceStore) CheckinSpent(context.Context, string) (float64, error) {
	return 0, nil
}

func (s *acceptanceStore) SpendAndCallsBetween(context.Context, string, time.Time, time.Time) (factoryd.CallWindow, error) {
	return factoryd.CallWindow{}, nil
}

func (s *acceptanceStore) NewestCallAt(context.Context, string) (time.Time, error) {
	return time.Time{}, nil
}

func (s *acceptanceStore) TaskSpendSince(context.Context, string, time.Time) (float64, error) {
	return 0, nil
}

// BoardTasks, OpenPlans and Enforced: the acceptance store reads no board.
func (s *acceptanceStore) BoardTasks(context.Context, string) ([]factoryd.BoardTask, error) {
	return nil, nil
}

func (s *acceptanceStore) OpenPlans(context.Context, string) ([]factoryd.Task, error) {
	return nil, nil
}

func (s *acceptanceStore) Enforced(context.Context, time.Time) (policy.Enforced, error) {
	return policy.Enforced{}, nil
}

// NewestCapReset: the acceptance store keeps no resets.
func (s *acceptanceStore) NewestCapReset(context.Context, string, string, time.Time) (*policy.CapReset, error) {
	return nil, nil
}

// TaskEvents: the acceptance store keeps no event rows.
func (s *acceptanceStore) TaskEvents(context.Context, string, int) ([]factoryd.Event, error) {
	return nil, nil
}

// TaskEventsOfKind: the acceptance store keeps no event rows.
func (s *acceptanceStore) TaskEventsOfKind(context.Context, string, string, int) ([]factoryd.Event, error) {
	return nil, nil
}

func (s *acceptanceStore) Free(_ context.Context, r policy.HoldRequest) (policy.TaskFree, policy.Free, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.tasks[r.TaskID]
	own, inf := policy.TaskFree{Status: t.Status, Budget: t.BudgetEUR, Spent: t.SpentEUR}, math.Inf(1)
	return own, policy.Free{Task: policy.SessionHeadroom(own.Free(), r.ReserveEUR), Day: inf, Month: r.MonthEUR, Project: inf, Reserve: r.ReserveEUR, Spent: t.SpentEUR}, nil
}

func (s *acceptanceStore) CalibrateEstimate(_ context.Context, r policy.HoldRequest) (policy.HoldRequest, int, error) {
	return r, 0, nil
}

func (s *acceptanceStore) Opening(context.Context, string, string) (policy.Opening, error) {
	return policy.Opening{}, nil
}

func (s *acceptanceStore) SetTaskModelAlias(context.Context, string, string) error { return nil }

func (s *acceptanceStore) PauseQueue(context.Context, factoryd.QueuePause) (bool, error) {
	return true, nil
}

func (s *acceptanceStore) QueuePause(context.Context, string) (factoryd.QueuePause, bool, error) {
	return factoryd.QueuePause{}, false, nil
}

func (s *acceptanceStore) SetQueuePauseRevert(context.Context, string, string) error { return nil }

func (s *acceptanceStore) ChainHeadRow(context.Context, string) (string, string, bool, error) {
	return "", "", false, nil
}

func (s *acceptanceStore) ClearQueuePause(context.Context, string) error { return nil }

func (s *acceptanceStore) PutLiveSession(context.Context, factoryd.LiveSession) error { return nil }

func (s *acceptanceStore) SetLiveSessionLines(context.Context, string, int) error { return nil }

func (s *acceptanceStore) SetLiveSessionDeadline(context.Context, string, string, time.Time, time.Duration, float64) error {
	return nil
}

func (s *acceptanceStore) SetLiveSessionPod(context.Context, string, string, string, string, string, time.Time, time.Time) error {
	return nil
}

func (s *acceptanceStore) SetLiveSessionStopping(context.Context, string, string, time.Time) error {
	return nil
}

func (s *acceptanceStore) LiveSession(context.Context, string) (factoryd.LiveSession, bool, error) {
	return factoryd.LiveSession{}, false, nil
}

func (s *acceptanceStore) DeleteLiveSession(context.Context, string) error { return nil }
func (s *acceptanceStore) ReleaseLiveSession(context.Context, string, string) (bool, error) {
	return true, nil
}
func (s *acceptanceStore) TakeLiveSession(context.Context, string, string, string) (bool, error) {
	return true, nil
}

// CreateHumanCard writes the card, in the status its source files in, and
// records its ask, as the store's one transaction does: an ask that is not
// recorded leaves no card.
// StandingQuestion is repository's human card still waiting whose
// objective holds marker, as PGStore.StandingQuestion reads it.
func (s *acceptanceStore) StandingQuestion(ctx context.Context, repository, marker string) (factoryd.Task, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.tasks {
		if t.Repository == repository && t.Kind == "human" && (t.Status == "waiting-agent" || t.Status == "waiting-human") && strings.Contains(t.Objective, marker) {
			return t, true, nil
		}
	}
	return factoryd.Task{}, false, nil
}

func (s *acceptanceStore) CreateHumanCard(ctx context.Context, t factoryd.Task, ask factoryd.HumanAsk) (factoryd.Task, bool, error) {
	t.Kind, t.Status = "human", factoryd.HumanCardStatus(t.Source)
	s.mu.Lock()
	have, ok := s.tasks[t.ID]
	s.mu.Unlock()
	if ok && (have.Kind != "agent" || have.Status != "queued") {
		return have, false, nil
	}
	if _, err := s.Record(ctx, ask.Event(t)); err != nil {
		return factoryd.Task{}, false, err
	}
	if ok {
		s.mu.Lock()
		have.Kind, have.Status = "human", t.Status
		s.tasks[t.ID] = have
		s.mu.Unlock()
		return t, true, nil
	}
	return t, true, s.CreateTask(ctx, t)
}

func (s *acceptanceStore) SwitchToPlan(context.Context, string, []string) (bool, error) {
	return false, nil
}

func (s *acceptanceStore) ProjectByRepository(context.Context, string) (factoryd.Project, bool, error) {
	return factoryd.Project{}, false, nil
}

// SetTaskUsage keeps the console's raises and the proof lines, as the
// store does.
func (s *acceptanceStore) SetTaskUsage(_ context.Context, id string, u factoryd.TaskUsage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.tasks[id]
	u.RaisedSessions, u.RaisedTime, u.ProofLines = t.Usage.RaisedSessions, t.Usage.RaisedTime, t.Usage.ProofLines
	t.Usage = u
	s.tasks[id] = t
	return nil
}

func (s *acceptanceStore) ResetTaskUsage(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.tasks[id]
	t.Usage = factoryd.TaskUsage{}
	s.tasks[id] = t
	return nil
}

func (s *acceptanceStore) SetTaskProofLines(_ context.Context, id string, lines int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.tasks[id]
	t.Usage.ProofLines = lines
	s.tasks[id] = t
	return nil
}

func (s *acceptanceStore) SetTaskSizeBudget(_ context.Context, id, size string, heldCents int64, eur float64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.tasks[id]
	if t.Size == size {
		return nil
	}
	t.Size = size
	if factoryd.Cents(t.BudgetEUR) == heldCents {
		t.BudgetEUR = eur
	}
	s.tasks[id] = t
	return nil
}

func (s *acceptanceStore) DeliverySeen(context.Context, string) (bool, error) { return false, nil }

func (s *acceptanceStore) RecordDelivery(context.Context, string) error { return nil }

func (s *acceptanceStore) PruneDeliveries(context.Context, time.Duration) error { return nil }

func (s *acceptanceStore) InsertSession(_ context.Context, ssn factoryd.Session) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions = append(s.sessions, ssn)
	return nil
}

func (s *acceptanceStore) Session(context.Context, string) (factoryd.Session, bool, error) {
	return factoryd.Session{}, false, nil
}

func (s *acceptanceStore) RecentSessions(context.Context, string, time.Time, int) ([]factoryd.Session, error) {
	return nil, nil
}

func (s *acceptanceStore) UpdateSession(context.Context, string, []string, []byte) error { return nil }

func (s *acceptanceStore) SetTaskRisk(_ context.Context, id, class string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.tasks[id]
	t.RiskClass = class
	s.tasks[id] = t
	return nil
}

func (s *acceptanceStore) SetTaskAlertFingerprint(_ context.Context, id, fingerprint string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.tasks[id]
	t.AlertFingerprint = fingerprint
	s.tasks[id] = t
	return nil
}

func (s *acceptanceStore) SetTaskImage(_ context.Context, id, digest string, egress []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.tasks[id]
	t.ImageDigest, t.ImageEgress = digest, egress
	s.tasks[id] = t
	return nil
}

func (s *acceptanceStore) SetTaskImageName(_ context.Context, id, image string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.tasks[id]
	t.Image = image
	s.tasks[id] = t
	return nil
}

func (s *acceptanceStore) SetObjective(_ context.Context, id, objective string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.tasks[id]
	t.Objective = objective
	s.tasks[id] = t
	return nil
}

func (s *acceptanceStore) ImagePark(context.Context, string) (factoryd.ImagePark, bool, error) {
	return factoryd.ImagePark{}, false, nil
}

func (s *acceptanceStore) ParkImage(context.Context, factoryd.ImagePark, bool) (factoryd.ImagePark, error) {
	panic("unused")
}

func (s *acceptanceStore) OpenToolCard(context.Context, string, string) (factoryd.Task, bool, error) {
	panic("unused")
}

func (s *acceptanceStore) SetTaskMergeCommit(_ context.Context, id, commit string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.tasks[id]
	t.MergeCommit = commit
	s.tasks[id] = t
	return nil
}

func (s *acceptanceStore) PutMergeReceipt(_ context.Context, taskID string, receipt factoryd.MergeReceipt) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.receipts[taskID]; ok {
		return false, nil
	}
	s.receipts[taskID] = receipt
	return true, nil
}

func (s *acceptanceStore) MergeReceipt(_ context.Context, taskID string) (factoryd.MergeReceipt, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.receipts[taskID]
	return r, ok, nil
}

func (s *acceptanceStore) OpenApproval(_ context.Context, a factoryd.ApprovalRequest) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a.ID = int64(len(s.approvals) + 1)
	s.approvals = append(s.approvals, a)
	return a.ID, nil
}

func (s *acceptanceStore) ResolveApprovals(_ context.Context, taskID, kind, status, by, note string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, a := range s.approvals {
		if a.TaskID == taskID && (kind == "" || a.Kind == kind) && a.Status == "pending" {
			s.approvals[i].Status, s.approvals[i].DecidedBy, s.approvals[i].DecisionNote = status, by, note
		}
	}
	return nil
}

func (s *acceptanceStore) DecideApproval(context.Context, int64, string, string, string, string) error {
	return nil
}

func (s *acceptanceStore) UndecideApproval(context.Context, int64, string) error { return nil }

func (s *acceptanceStore) ReopenApproval(context.Context, string, string, string) error { return nil }

func (s *acceptanceStore) ApprovalRequests(context.Context, string) ([]factoryd.ApprovalRequest, error) {
	return nil, nil
}

func (s *acceptanceStore) NewestApproval(context.Context, string, string) (factoryd.ApprovalRequest, bool, error) {
	return factoryd.ApprovalRequest{}, false, nil
}

func (s *acceptanceStore) SetGate(_ context.Context, id, gate string, since time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tasks[id]
	if !ok || factoryd.Final(t.Status) {
		return nil
	}
	t.Gate, t.GateSince = gate, &since
	s.tasks[id] = t
	return nil
}

func (s *acceptanceStore) InsertAlert(_ context.Context, a factoryd.Alert) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a.ID = int64(len(s.alerts) + 1)
	s.alerts = append(s.alerts, a)
	return a.ID, nil
}

func (s *acceptanceStore) AlertByFingerprint(_ context.Context, kind, fingerprint string) (factoryd.Alert, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.alerts) - 1; i >= 0; i-- {
		if a := s.alerts[i]; a.Kind == kind && a.Fingerprint == fingerprint {
			return a, true, nil
		}
	}
	return factoryd.Alert{}, false, nil
}

func (s *acceptanceStore) NewestAlertRows(_ context.Context, kind, namespace string) ([]factoryd.Alert, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	newest := map[string]int{}
	for i, a := range s.alerts {
		if a.Kind == kind && a.Fingerprint != "" {
			newest[a.Fingerprint] = i
		}
	}
	var out []factoryd.Alert
	for i, a := range s.alerts {
		if a.Kind == kind && a.Fingerprint != "" && newest[a.Fingerprint] == i && (namespace == "" || a.Detail["namespace"] == namespace) {
			out = append(out, a)
		}
	}
	return out, nil
}

func (s *acceptanceStore) MergeAlertDetail(_ context.Context, id int64, detail map[string]any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, a := range s.alerts {
		if a.ID == id {
			if a.Detail == nil {
				a.Detail = map[string]any{}
			}
			for k, v := range detail {
				a.Detail[k] = v
			}
			s.alerts[i] = a
			return nil
		}
	}
	return nil
}

func (s *acceptanceStore) SetAskFace(_ context.Context, t factoryd.Task, _ int64, _, _ map[string]any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.tasks[t.ID]
	if !ok {
		return fmt.Errorf("task %s: %w", t.ID, factoryd.ErrNotFound)
	}
	cur.Objective, cur.Why = t.Objective, t.Why
	s.tasks[t.ID] = cur
	return nil
}

func (s *acceptanceStore) CloseClearedCard(ctx context.Context, alertID int64, taskID, reason string) error {
	s.mu.Lock()
	t, ok := s.tasks[taskID]
	open := slices.ContainsFunc(s.alerts, func(a factoryd.Alert) bool {
		return a.ID == alertID && a.Kind == factoryd.AlertSigNoz && a.Verdict == ""
	})
	s.mu.Unlock()
	waits := []string{"waiting-agent", "waiting-human"}
	if !ok || !slices.Contains(waits, t.Status) || !open {
		return fmt.Errorf("task %s or alert %d: %w", taskID, alertID, factoryd.ErrNotFound)
	}
	if err := s.ResolveAlert(ctx, alertID, factoryd.AlertSigNoz, factoryd.VerdictUnjudged, factoryd.FactoryDecider, map[string]any{"closed": "cleared"}); err != nil {
		return err
	}
	return s.EndClosed(ctx, taskID, waits, reason)
}

func (s *acceptanceStore) ResolveAlert(_ context.Context, id int64, kind, verdict, by string, detail map[string]any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, a := range s.alerts {
		if a.ID == id && a.Kind == kind && a.Verdict == "" {
			now := time.Now()
			a.Verdict, a.ResolvedBy, a.ResolvedAt = verdict, by, &now
			if a.Detail == nil {
				a.Detail = map[string]any{}
			}
			for k, v := range detail {
				a.Detail[k] = v
			}
			s.alerts[i] = a
		}
	}
	return nil
}

func (s *acceptanceStore) JudgeOpenTaskAlerts(_ context.Context, taskID, verdict, by string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, a := range s.alerts {
		if a.TaskID == taskID && a.Verdict == "" {
			now := time.Now()
			s.alerts[i].Verdict, s.alerts[i].ResolvedBy, s.alerts[i].ResolvedAt = verdict, by, &now
		}
	}
	return nil
}

func (s *acceptanceStore) JudgeTaskAlerts(_ context.Context, taskID, kind, verdict, by string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, a := range s.alerts {
		if a.TaskID == taskID && a.Kind == kind && a.Verdict == "" {
			now := time.Now()
			s.alerts[i].Verdict, s.alerts[i].ResolvedBy, s.alerts[i].ResolvedAt = verdict, by, &now
		}
	}
	return nil
}

func (s *acceptanceStore) ScreeningLetRun(_ context.Context, taskID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.ContainsFunc(s.alerts, func(a factoryd.Alert) bool {
		return a.TaskID == taskID && a.Kind == factoryd.AlertScreening && a.Verdict == factoryd.VerdictNoise
	}), nil
}

func (s *acceptanceStore) OpenReportTask(_ context.Context, t factoryd.Task) (factoryd.Task, error) {
	have, ok, _ := s.ReportOf(context.Background(), t.Parent, t.Source)
	if ok {
		return have, nil
	}
	return t, s.CreateTask(context.Background(), t)
}

func (s *acceptanceStore) TasksByParent(_ context.Context, id string) ([]factoryd.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []factoryd.Task
	for _, t := range s.tasks {
		if t.Parent == id {
			out = append(out, t)
		}
	}
	return out, nil
}

func (s *acceptanceStore) ReportOf(_ context.Context, parent, source string) (factoryd.Task, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.tasks {
		if t.Parent == parent && t.Source == source {
			return t, true, nil
		}
	}
	return factoryd.Task{}, false, nil
}

func (s *acceptanceStore) PlanCards(context.Context, string) ([]factoryd.Task, error) {
	return nil, nil
}

func (s *acceptanceStore) PlanDelivered(context.Context, string) (bool, factoryd.Task, error) {
	return true, factoryd.Task{}, nil
}

func (s *acceptanceStore) OpenGroups(context.Context) (map[string][]factoryd.Group, error) {
	return nil, nil
}

func (s *acceptanceStore) PlanClosed(context.Context, string) (time.Time, bool, error) {
	return time.Time{}, false, nil
}

func (s *acceptanceStore) PlanClosesToFinish(context.Context) (map[string]string, error) {
	return nil, nil
}

func (s *acceptanceStore) PlanMerged(context.Context, string) (bool, error) {
	return false, nil
}

func (s *acceptanceStore) PlansBetweenRounds(context.Context) ([]string, error) {
	return nil, nil
}

func (s *acceptanceStore) Release(_ context.Context, repository string) (factoryd.Release, error) {
	return factoryd.Release{Repository: repository}, nil
}

func (s *acceptanceStore) Releases(context.Context) ([]factoryd.Release, error) {
	return nil, nil
}

func (s *acceptanceStore) RecordReleaseAsk(context.Context, string, string, bool, time.Time) error {
	return nil
}

func (s *acceptanceStore) PutReleaseHold(context.Context, string, time.Time, time.Time, time.Time, time.Time) (bool, error) {
	return true, nil
}

func (s *acceptanceStore) SetDeployNow(context.Context, string, string, time.Time, factoryd.Event) error {
	return nil
}

func (s *acceptanceStore) ClearDeployNow(context.Context, string, string) error {
	return nil
}

func (s *acceptanceStore) EndReleaseHold(context.Context, string, factoryd.Event) error {
	return nil
}

func (s *acceptanceStore) ClearToldHeld(context.Context, string, string) error {
	return nil
}

func (s *acceptanceStore) FixesMergedSince(context.Context, string, time.Time) ([]factoryd.Task, error) {
	return nil, nil
}

func (s *acceptanceStore) SetTaskPlanRevision(context.Context, string, int) error {
	return nil
}

func (s *acceptanceStore) UpdatePlanCardBrief(context.Context, string, factoryd.Task) error {
	return nil
}

func (s *acceptanceStore) PutCriteriaVerdicts(context.Context, string, string, string, []factoryd.CriterionVerdict) error {
	return nil
}

func (s *acceptanceStore) ClosePlanWithWaivers(context.Context, string, string, func(context.Context) (factoryd.PlanClose, error)) error {
	return nil
}

func (s *acceptanceStore) DeleteVerdictsButApprover(context.Context, string, string) error {
	return nil
}

func (s *acceptanceStore) CriteriaVerdicts(context.Context, string) ([]factoryd.CriterionVerdict, error) {
	return nil, nil
}

func (s *acceptanceStore) CriteriaVerdictTasks(context.Context) ([]string, error) { return nil, nil }

func (s *acceptanceStore) PlansAwaitingCriteria(context.Context) ([]string, error) { return nil, nil }

func (s *acceptanceStore) PutGateVerdicts(context.Context, string, string, string, []factoryd.CriterionVerdict, []string) error {
	return nil
}

func (s *acceptanceStore) PlanCatches(context.Context, string) ([]factoryd.PlanCatch, error) {
	return nil, nil
}

func (s *acceptanceStore) AddTaskDeps(_ context.Context, id string, dependsOn []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deps[id] = append(s.deps[id], dependsOn...)
	return nil
}

func (s *acceptanceStore) RemoveTaskDeps(_ context.Context, id string, dependsOn []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deps[id] = slices.DeleteFunc(s.deps[id], func(d string) bool { return slices.Contains(dependsOn, d) })
	return nil
}

func (s *acceptanceStore) OpenDependencies(_ context.Context, id string) ([]factoryd.Dependency, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []factoryd.Dependency
	for _, d := range s.deps[id] {
		if t := s.tasks[d]; t.Status != "done" {
			out = append(out, factoryd.Dependency{TaskID: d, Issue: t.IssueNumber, Key: t.PlanKey, Status: t.Status})
		}
	}
	return out, nil
}

func (s *acceptanceStore) Dependencies(_ context.Context, id string) ([]factoryd.Dependency, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []factoryd.Dependency
	for _, d := range s.deps[id] {
		t := s.tasks[d]
		out = append(out, factoryd.Dependency{TaskID: d, Issue: t.IssueNumber, Key: t.PlanKey, Status: t.Status})
	}
	done := func(d factoryd.Dependency) int {
		if d.Status == "done" {
			return 1
		}
		return 0
	}
	slices.SortFunc(out, func(a, b factoryd.Dependency) int {
		return cmp.Or(cmp.Compare(done(a), done(b)), cmp.Compare(a.Issue, b.Issue), strings.Compare(a.TaskID, b.TaskID))
	})
	return out, nil
}

func (s *acceptanceStore) WaitingDependents(context.Context, string) ([]string, error) {
	return nil, nil
}

func (s *acceptanceStore) Dependents(ctx context.Context, id string) ([]factoryd.Dependency, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []factoryd.Dependency
	for task, deps := range s.deps {
		if t, ok := s.tasks[task]; ok && slices.Contains(deps, id) {
			out = append(out, factoryd.Dependency{TaskID: task, Issue: t.IssueNumber, Key: t.PlanKey, Status: t.Status})
		}
	}
	return out, nil
}

func (s *acceptanceStore) ReplaceCard(context.Context, string, string, factoryd.Task) (bool, error) {
	return false, nil
}

func (s *acceptanceStore) CreateSuccessor(ctx context.Context, id string, t factoryd.Task) error {
	if err := s.CreateTask(ctx, t); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deps[t.ID] = slices.Clone(s.deps[id])
	for _, deps := range s.deps {
		for i, d := range deps {
			if d == id {
				deps[i] = t.ID
			}
		}
	}
	return nil
}

func (s *acceptanceStore) MoveDependents(_ context.Context, from, to string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var moved []string
	for id, deps := range s.deps {
		if t := s.tasks[id]; t.Source == factoryd.SourcePlan && t.Parent == to && slices.Contains(deps, from) {
			s.deps[id] = append(slices.DeleteFunc(deps, func(d string) bool { return d == from || d == to }), to)
			moved = append(moved, id)
		}
	}
	slices.Sort(moved)
	return moved, nil
}

func (s *acceptanceStore) FundCard(_ context.Context, id string, eur, ceiling float64, _ factoryd.Event) (float64, float64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tasks[id]
	if !ok {
		return 0, 0, factoryd.ErrNotFound
	}
	if bound := cmp.Or(t.CeilingEUR, ceiling); bound > 0 && factoryd.Cents(t.BudgetEUR)+factoryd.Cents(eur) > factoryd.Cents(bound) {
		return 0, 0, &factoryd.CardCapError{Budget: t.BudgetEUR}
	}
	from := t.BudgetEUR
	t.BudgetEUR += eur
	s.tasks[id] = t
	return from, t.BudgetEUR, nil
}

// extendCard raises card id's caps by d, as PGStore's drawCase does.
func (s *acceptanceStore) extendCard(id string, d policy.Draw, runGrants bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tasks[id]
	if !ok {
		return factoryd.ErrNotFound
	}
	t.BudgetEUR += d.EUR
	if !runGrants {
		t.Usage.RaisedSessions += d.Sessions
		t.Usage.RaisedTime += d.AgentTime
	}
	s.tasks[id] = t
	return nil
}

// PoolDrawn and CardDrawn: this store keeps no event rows, so nothing is
// drawn.
func (s *acceptanceStore) PoolDrawn(context.Context, string, time.Time) (policy.Draw, error) {
	return policy.Draw{}, nil
}

func (s *acceptanceStore) CardDrawn(context.Context, string) (policy.Draw, error) {
	return policy.Draw{}, nil
}

// DrawCard raises the ceiling, extends and funds the card in turn: this
// store keeps no event rows, so no identity, and weighs no pool. Every
// draw it takes counts as written.
func (s *acceptanceStore) DrawCard(ctx context.Context, id string, d factoryd.CaseDraw) (bool, error) {
	if d.Raise != 0 {
		s.mu.Lock()
		t, ok := s.tasks[id]
		if ok {
			t.CeilingEUR = cmp.Or(t.CeilingEUR, d.PolicyCeiling) + d.Raise
			s.tasks[id] = t
		}
		s.mu.Unlock()
		if !ok {
			return false, factoryd.ErrNotFound
		}
	}
	if !d.Extend.IsZero() {
		if err := s.extendCard(id, d.Extend, d.RunGrants); err != nil {
			return false, err
		}
	}
	if d.FundEUR > 0 {
		if _, _, err := s.FundCard(ctx, id, d.FundEUR, d.PolicyCeiling, d.Event); err != nil {
			return false, err
		}
	}
	return true, nil
}

func (s *acceptanceStore) AddPlanRevision(context.Context, string, json.RawMessage, string) (int, error) {
	return 0, nil
}

func (s *acceptanceStore) SetPlanDraft(context.Context, string, json.RawMessage, []string) error {
	return nil
}

func (s *acceptanceStore) DeletePlanDraft(context.Context, string) error {
	return nil
}

func (s *acceptanceStore) PlanDraft(context.Context, string) (factoryd.PlanDraft, bool, error) {
	return factoryd.PlanDraft{}, false, nil
}

func (s *acceptanceStore) CodeMemory(context.Context, string) (factoryd.CodeMemory, bool, error) {
	return factoryd.CodeMemory{}, false, nil
}

func (s *acceptanceStore) SetCodeMemory(context.Context, string, factoryd.CodeMemory) error {
	return nil
}

func (s *acceptanceStore) AddPlace(context.Context, string, answers.Place) (bool, error) {
	return false, nil
}

func (s *acceptanceStore) PlanRevision(context.Context, string, int) (factoryd.PlanRevision, bool, error) {
	return factoryd.PlanRevision{}, false, nil
}

func (s *acceptanceStore) PutPlanQuestions(context.Context, string, int, []factoryd.PlanQuestion) (bool, error) {
	return false, nil
}

func (s *acceptanceStore) PutPlanConfirmation(context.Context, string, int, factoryd.PlanQuestion) (int, bool, error) {
	return 0, false, nil
}

func (s *acceptanceStore) PlanConfirmed(context.Context, string) (int, bool, error) {
	return 0, false, nil
}

func (s *acceptanceStore) PutPlanCatches(context.Context, string, int, string, string, []string) (bool, error) {
	return false, nil
}

func (s *acceptanceStore) PlanQuestions(context.Context, string, int) ([]factoryd.PlanQuestion, error) {
	return nil, nil
}

func (s *acceptanceStore) AnswerPlanQuestion(context.Context, string, int, int, string, string, string) error {
	return nil
}

func (s *acceptanceStore) AnswerPlanQuestions(context.Context, string, int, []factoryd.PlanAnswer, string) error {
	return nil
}

func (s *acceptanceStore) OpenPlanQuestions(context.Context, string, int) (int, error) { return 0, nil }

func (s *acceptanceStore) ConfirmationIndex(context.Context, string, int) (int, bool, error) {
	return 0, false, nil
}

func (s *acceptanceStore) PutPlanProofs(context.Context, string, int, []factoryd.PlanProof) (bool, error) {
	return false, nil
}

func (s *acceptanceStore) PlanProofs(context.Context, string) ([]factoryd.PlanProof, error) {
	return nil, nil
}

func (s *acceptanceStore) UndecidedProofs(context.Context, string, int) (int, error) {
	return 0, nil
}

func (s *acceptanceStore) DecidePlanProof(context.Context, string, int, int, string) error {
	return nil
}

func (s *acceptanceStore) SweepPlanProofs(context.Context, string) error { return nil }

func (s *acceptanceStore) FilePlanProofs(context.Context, string, []factoryd.PlanProof) error {
	return nil
}

func (s *acceptanceStore) StorePlanProofs(context.Context, string) error { return nil }

func (s *acceptanceStore) DropPlanProof(context.Context, string, int) (bool, error) {
	return false, nil
}

func (s *acceptanceStore) JudgePlanProofs(context.Context, string, []factoryd.PlanProof) error {
	return nil
}

func (s *acceptanceStore) OpenPlanProof(context.Context, string, int) (bool, error) {
	return false, nil
}

func (s *acceptanceStore) PlansOwedProofs(context.Context) ([]string, error) { return nil, nil }

func (s *acceptanceStore) PastReverts(context.Context, string) ([]string, error) {
	return nil, nil
}

func (s *acceptanceStore) CreatePlanCard(_ context.Context, t factoryd.Task) (factoryd.Task, error) {
	return t, s.CreateTask(context.Background(), t)
}

func (s *acceptanceStore) SetTaskIssue(_ context.Context, id string, issue int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.tasks[id]
	t.IssueNumber = issue
	s.tasks[id] = t
	return nil
}

func (s *acceptanceStore) UncommittedRolls(context.Context, string) ([]factoryd.RollRequest, error) {
	return nil, nil
}

func (s *acceptanceStore) TaskRolls(context.Context, string) ([]factoryd.RollRequest, error) {
	return nil, nil
}

func (s *acceptanceStore) ForgetRollRequest(context.Context, string) error {
	return nil
}

func (s *acceptanceStore) MarkRollsCommitted(context.Context, string, []string, string) error {
	return nil
}

func (s *acceptanceStore) RollHead(context.Context, string) (string, error) { return "", nil }

func (s *acceptanceStore) RebaseRolls(context.Context, string, string) (bool, error) {
	return false, nil
}

func (s *acceptanceStore) SetTaskSHA(_ context.Context, id, sha string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.tasks[id]
	t.SHA = sha
	s.tasks[id] = t
	return nil
}

func (s *acceptanceStore) EnterQueue(_ context.Context, project, taskID string) (factoryd.QueueSpot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.Index(s.queue, taskID)
	spot := factoryd.QueueSpot{New: i < 0, EnteredAt: time.Now()}
	if i < 0 {
		s.queue = append(s.queue, taskID)
		i = len(s.queue) - 1
	}
	spot.Ahead = i
	return spot, nil
}

func (s *acceptanceStore) QueueHead(context.Context, string) (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.queue) == 0 {
		return "", false, nil
	}
	return s.queue[0], true, nil
}

func (s *acceptanceStore) LeaveQueue(_ context.Context, taskID string) (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.Index(s.queue, taskID)
	if i < 0 {
		return "", false, nil
	}
	s.queue = slices.Delete(s.queue, i, i+1)
	return "demo-app/demo-app", true, nil
}

func (s *acceptanceStore) MergeQueuePlaces(context.Context) (map[string]factoryd.QueuePlace, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]factoryd.QueuePlace{}
	for i, id := range s.queue {
		out[id] = factoryd.QueuePlace{Ahead: i, HeadTask: s.queue[0], HeadIssue: s.tasks[s.queue[0]].IssueNumber}
	}
	return out, nil
}

func (s *acceptanceStore) WaitingQueueHeads(context.Context) ([]string, error) { return nil, nil }

func (s *acceptanceStore) MonthSpend(context.Context, time.Time) (factoryd.MonthSpend, error) {
	return factoryd.MonthSpend{}, nil
}

func (s *acceptanceStore) Record(_ context.Context, e factoryd.Event) (int64, error) {
	return s.InsertIntakeEvent(context.Background(), factoryd.IntakeEvent{TaskID: e.TaskID, Kind: e.Kind, Author: e.Actor, CreatedAt: time.Now()})
}

// read-back helpers the acceptance assertions use

func (s *acceptanceStore) taskByID(id string) (factoryd.Task, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tasks[id]
	return t, ok
}

func (s *acceptanceStore) statusOf(id string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tasks[id].Status
}

func (s *acceptanceStore) alertRowByFingerprint(fp string) factoryd.Alert {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range s.alerts {
		if a.Fingerprint == fp {
			return a
		}
	}
	return factoryd.Alert{}
}

func (s *acceptanceStore) ProjectMonthSpend(context.Context, string, time.Time) (factoryd.ProjectSpend, error) {
	return factoryd.ProjectSpend{}, nil
}

func (s *acceptanceStore) ModelAnsweredSince(context.Context, string, time.Time) (time.Time, error) {
	return time.Time{}, nil
}

func (s *acceptanceStore) SessionsStartedSince(context.Context, time.Time) (int, error) {
	return 0, nil
}

func (s *acceptanceStore) PlatformDeaths(context.Context, time.Time) ([]factoryd.PodDeath, error) {
	return nil, nil
}

func (s *acceptanceStore) CountQueue(context.Context, string) (int, error) { return 0, nil }

func (*acceptanceStore) PassedOver(context.Context, factoryd.Task, time.Time) (int64, error) {
	return 0, nil
}

// The holds: no acceptance run holds a card.
func (s *acceptanceStore) SetCardHold(context.Context, string, factoryd.CardHold) (bool, error) {
	return false, nil
}

func (s *acceptanceStore) EndCardHold(context.Context, string, string) (bool, error) {
	return false, nil
}

func (s *acceptanceStore) HeldOn(context.Context, string) ([]factoryd.Task, error) {
	return nil, nil
}

// The provider's outage waits no step and files no card in the acceptance flows.
func (s *acceptanceStore) WaitCaseStep(context.Context, int64, string) error { return nil }

func (s *acceptanceStore) ProviderWaits(context.Context) ([]factoryd.WaitingStep, error) {
	return nil, nil
}

func (s *acceptanceStore) RearmCaseSteps(context.Context, []int64, time.Time) ([]int64, error) {
	return nil, nil
}

func (s *acceptanceStore) ProviderOutageCards(context.Context) ([]factoryd.Task, error) {
	return nil, nil
}

var _ factoryd.Store = (*acceptanceStore)(nil)

func (s *acceptanceStore) CardBrief(ctx context.Context, taskID string) (factoryd.CardBrief, error) {
	return factoryd.ReadCardBrief(ctx, s, taskID)
}

// SessionBriefs: the acceptance flows run no session pod.
func (s *acceptanceStore) SessionBriefs(context.Context, string) ([]factoryd.SessionBrief, error) {
	return nil, nil
}

// The cases: nothing here opens one.
func (s *acceptanceStore) OpenCase(context.Context, factoryd.Case) (factoryd.Case, bool, error) {
	return factoryd.Case{}, false, nil
}

func (s *acceptanceStore) AppendCaseStep(context.Context, factoryd.CaseStep) (int64, error) {
	return 0, nil
}

func (s *acceptanceStore) EndCaseStep(context.Context, factoryd.CaseStep) error {
	return nil
}

func (s *acceptanceStore) EnsureChatTask(context.Context, string, string, float64, time.Time) (factoryd.Task, error) {
	return factoryd.Task{}, nil
}

func (s *acceptanceStore) ToHuman(context.Context, int64) error { return nil }

func (s *acceptanceStore) StartRung1Step(context.Context, string, int, factoryd.CaseStep) (int64, bool, error) {
	return 0, false, nil
}

func (s *acceptanceStore) AppendCaseProblem(context.Context, int64, string) error { return nil }

func (s *acceptanceStore) SetCaseFact(context.Context, int64, string, string) error {
	return nil
}

func (s *acceptanceStore) SetCaseFacts(context.Context, int64, map[string]any) error { return nil }

func (s *acceptanceStore) SetCaseWake(context.Context, int64, int, []string, *time.Time) error {
	return nil
}

func (s *acceptanceStore) DueCases(context.Context, time.Time, int) ([]factoryd.Case, error) {
	return nil, nil
}

func (s *acceptanceStore) ExpireSteps(context.Context, time.Time) ([]factoryd.CaseStep, error) {
	return nil, nil
}

func (s *acceptanceStore) MonitorEvents(context.Context, int64, []string, int) ([]factoryd.Event, error) {
	return nil, nil
}

func (s *acceptanceStore) SetMonitorCursor(context.Context, int64) error { return nil }

func (s *acceptanceStore) FlaggedEnds(context.Context) ([]string, error) { return nil, nil }

func (s *acceptanceStore) ResolveCase(context.Context, int64, factoryd.CaseResolution, *factoryd.CaseDraw, *factoryd.CaseStep, *factoryd.TaskSignal) error {
	return nil
}

func (s *acceptanceStore) SetCaseFace(context.Context, int64, map[string]any) error {
	return nil
}

// AddAskLine: the acceptance store keeps no ask's detail.
func (s *acceptanceStore) AddAskLine(context.Context, string, string, string) error { return nil }

func (s *acceptanceStore) WithdrawCase(context.Context, int64, string) error { return nil }

func (s *acceptanceStore) StartRungStep(context.Context, factoryd.CaseStep) (int64, error) {
	return 0, nil
}

func (s *acceptanceStore) PendingCaseSignals(context.Context, time.Time, int) ([]factoryd.PendingSignal, error) {
	return nil, nil
}

func (s *acceptanceStore) SettleCaseSignal(context.Context, int64, string, bool) error { return nil }

func (s *acceptanceStore) CaseByID(context.Context, int64) (factoryd.Case, error) {
	return factoryd.Case{}, nil
}

func (s *acceptanceStore) OpenCasesOf(context.Context, string) ([]factoryd.Case, error) {
	return nil, nil
}

func (s *acceptanceStore) NewestAskCase(context.Context, string) (factoryd.Case, error) {
	return factoryd.Case{}, nil
}

func (s *acceptanceStore) CasesOf(context.Context, string) ([]factoryd.Case, error) {
	return nil, nil
}

func (s *acceptanceStore) CaseSteps(context.Context, int64) ([]factoryd.CaseStep, error) {
	return nil, nil
}

func (s *acceptanceStore) OpenCasesIn(context.Context, string) ([]factoryd.Case, error) {
	return nil, nil
}

func (s *acceptanceStore) ReconcileCases(context.Context, string) (factoryd.CaseHealReport, error) {
	return factoryd.CaseHealReport{}, nil
}

// RoutineRunOfTask: no routine files a card here.
func (s *acceptanceStore) RoutineRunOfTask(context.Context, string) (factoryd.RoutineRun, bool, error) {
	return factoryd.RoutineRun{}, false, nil
}

func (s *acceptanceStore) EndRoutineRun(context.Context, string, string, int, string, string, string, int64, float64) error {
	return nil
}

func (s *acceptanceStore) SetBumpLoopRun(context.Context, string, string, int, string, string) error {
	return nil
}

func (s *acceptanceStore) BumpRunsInFlight(context.Context) ([]factoryd.RoutineRun, error) {
	return nil, nil
}

func (s *acceptanceStore) OverHoldCall(context.Context, string, time.Time) (*factoryd.OverHoldCall, error) {
	return nil, nil
}

func (s *acceptanceStore) BudgetRefused(context.Context, string, time.Time) (bool, error) {
	return false, nil
}

func (s *acceptanceStore) PauseQueueForRevert(context.Context, factoryd.QueuePause) (bool, error) {
	return false, nil
}

func (s *acceptanceStore) PlanQueuePauses(context.Context) ([]factoryd.QueuePause, error) {
	return nil, nil
}

func (s *acceptanceStore) MarkReverted(context.Context, string, time.Time) (bool, error) {
	return false, nil
}

func (s *acceptanceStore) ClearRevertPause(context.Context, string, string) error {
	return nil
}
