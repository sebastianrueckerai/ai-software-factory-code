package factoryd

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

func (s *fakeStore) RollRequestSeen(ctx context.Context, sha string) (bool, error) {
	return slices.ContainsFunc(s.rolls, func(r RollRequest) bool { return r.SHA == sha }), nil
}

func (s *fakeStore) RollRuns(ctx context.Context, repository string) (first, carried int64, err error) {
	for _, r := range s.rolls {
		if r.Repository != repository {
			continue
		}
		if first == 0 || r.RunID < first {
			first = r.RunID
		}
		if r.State == RollOpened || r.State == RollMerged {
			carried = max(carried, r.RunID)
		}
	}
	return first, carried, nil
}

func (s *fakeStore) OpenRollTask(ctx context.Context, repository string) (Task, bool, error) {
	var open RollRequest
	for _, r := range s.rolls {
		if t, ok := s.tasks[r.TaskID]; ok && r.Repository == repository && r.State == RollOpened && !Final(t.Status) && r.RunID > open.RunID {
			open = r
		}
	}
	if open.TaskID == "" {
		return Task{}, false, nil
	}
	return s.tasks[open.TaskID], true, nil
}

func (s *fakeStore) InsertRollRequest(ctx context.Context, r RollRequest) error {
	if i := slices.IndexFunc(s.rolls, func(o RollRequest) bool { return o.SHA == r.SHA }); i >= 0 {
		if s.rolls[i].State != RollFailed {
			return fmt.Errorf("roll request %s exists", r.SHA)
		}
		r.FailedTasks = append(slices.Clone(s.rolls[i].FailedTasks), s.rolls[i].TaskID)
		s.rolls[i] = r
		delete(s.rollSettled, r.SHA)
		return nil
	}
	s.rolls = append(s.rolls, r)
	return nil
}

// RetryableRoll mirrors the store's read.
func (s *fakeStore) RetryableRoll(ctx context.Context, repository string, backoff time.Duration, bound int) (string, bool, error) {
	var newest RollRequest
	merged := int64(0)
	for _, r := range s.rolls {
		if r.Repository != repository {
			continue
		}
		if r.State == RollOpened {
			return "", false, nil
		}
		if r.State == RollMerged {
			merged = max(merged, r.RunID)
		}
		if r.RunID > newest.RunID {
			newest = r
		}
	}
	at, settled := s.rollSettled[newest.SHA]
	if newest.State != RollFailed || !settled || s.rollNow().Sub(at) < backoff {
		return "", false, nil
	}
	failures := 0
	for _, r := range s.rolls {
		if r.Repository == repository && r.State == RollFailed && r.RunID > merged {
			failures += 1 + len(r.FailedTasks)
		}
	}
	if failures >= bound {
		return "", false, nil
	}
	return newest.SHA, true, nil
}

// ForgetRollRequest mirrors the store's: a retry's request goes back to
// the failed attempt it overwrote.
func (s *fakeStore) ForgetRollRequest(ctx context.Context, sha string) error {
	i := slices.IndexFunc(s.rolls, func(r RollRequest) bool { return r.SHA == sha })
	if i < 0 {
		return nil
	}
	r := &s.rolls[i]
	if n := len(r.FailedTasks); n > 0 {
		r.State, r.TaskID, r.FailedTasks, r.Committed, r.Head = RollFailed, r.FailedTasks[n-1], r.FailedTasks[:n-1], false, ""
		if s.rollSettled == nil {
			s.rollSettled = map[string]time.Time{}
		}
		s.rollSettled[sha] = s.rollNow()
		return nil
	}
	return s.DeleteRollRequest(ctx, sha)
}

func (s *fakeStore) DeleteRollRequest(ctx context.Context, sha string) error {
	s.rolls = slices.DeleteFunc(s.rolls, func(r RollRequest) bool { return r.SHA == sha })
	return nil
}

// SettleRollRequests settles the fake's open requests the way the store
// does: a done task's committed request merged, its never-committed ones
// forgotten, any other ended task's request failed, a request without its
// task forgotten, a failed settle ending its commit's Deploy now window.
// It returns what it settled.
func (s *fakeStore) SettleRollRequests(ctx context.Context) ([]RollRequest, error) {
	var settled []RollRequest
	var gone []string
	for _, r := range s.rolls {
		if r.State != RollOpened {
			continue
		}
		t, ok := s.tasks[r.TaskID]
		if !ok || (t.Status == "done" && !r.Committed) {
			gone = append(gone, r.SHA)
			continue
		}
		if !slices.Contains(FinalStatuses, t.Status) {
			continue
		}
		if t.Status == "done" {
			r.State = RollMerged
		} else {
			r.State = RollFailed
		}
		s.UpdateRollRequest(ctx, r)
		if s.rollSettled == nil {
			s.rollSettled = map[string]time.Time{}
		}
		s.rollSettled[r.SHA] = s.rollNow()
		settled = append(settled, r)
	}
	for _, sha := range gone {
		s.ForgetRollRequest(ctx, sha)
	}
	for _, r := range settled {
		if r.State == RollFailed {
			s.ClearDeployNow(ctx, r.Repository, r.SHA)
		}
	}
	return settled, nil
}

func (s *fakeStore) rollNow() time.Time {
	if s.rollClock != nil {
		return s.rollClock()
	}
	return time.Now()
}

func (s *fakeStore) UpdateRollRequest(ctx context.Context, r RollRequest) {
	for i, old := range s.rolls {
		if old.SHA == r.SHA {
			s.rolls[i] = r
			return
		}
	}
}

// FailedRolls mirrors the store's read: the failures since repository's
// newest merged roll, oldest first.
func (s *fakeStore) FailedRolls(ctx context.Context, repository string) ([]RollRequest, error) {
	merged := int64(0)
	for _, r := range s.rolls {
		if r.Repository == repository && r.State == RollMerged && r.RunID > merged {
			merged = r.RunID
		}
	}
	var out []RollRequest
	for _, r := range s.rolls {
		if r.Repository == repository && r.State == RollFailed && r.RunID > merged {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b RollRequest) int { return cmp.Compare(a.RunID, b.RunID) })
	return out, nil
}

// RollRetirees mirrors the store's read.
func (s *fakeStore) RollRetirees(ctx context.Context, repository string) (Task, []Task, error) {
	var m RollRequest
	for _, r := range s.rolls {
		if r.Repository == repository && r.State == RollMerged && r.RunID > m.RunID {
			m = r
		}
	}
	roll, ok := s.tasks[m.TaskID]
	if !ok {
		return Task{}, nil, nil
	}
	newer := func(id string) bool {
		return slices.ContainsFunc(s.rolls, func(r RollRequest) bool {
			return r.Repository == repository && r.RunID > m.RunID && (r.TaskID == id || slices.Contains(r.FailedTasks, id))
		})
	}
	older := func(id string) bool {
		return slices.ContainsFunc(s.rolls, func(r RollRequest) bool { return r.TaskID == id && r.State == RollRefused && r.RunID < m.RunID })
	}
	var cards []Task
	for _, t := range s.tasks {
		events, _ := s.IntakeEvents(ctx, t.ID)
		waits := slices.Contains(humanCardWaits, t.Status)
		if t.Repository == repository && !botCloseRecorded(events, t) &&
			(t.Source == SourceRoll && t.Status == "failed" && t.CreatedAt.Before(roll.CreatedAt) && !newer(t.ID) ||
				t.Source == SourceRollFailed && waits && t.CreatedAt.Before(s.rollSettled[m.SHA]) ||
				t.Source == SourceRollRefused && waits && older(t.ID)) {
			cards = append(cards, t)
		}
	}
	slices.SortFunc(cards, func(a, b Task) int { return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ID, b.ID)) })
	return roll, cards, nil
}

func (s *fakeStore) StandingQuestion(ctx context.Context, repository, marker string) (Task, bool, error) {
	for _, t := range s.tasks {
		if t.Repository == repository && t.Kind == "human" && slices.Contains(humanCardWaits, t.Status) && strings.Contains(t.Objective, marker) {
			return t, true, nil
		}
	}
	return Task{}, false, nil
}

// TaskRolls are task's roll requests, oldest first, as the store reads them.
func (s *fakeStore) TaskRolls(ctx context.Context, taskID string) ([]RollRequest, error) {
	var out []RollRequest
	for _, r := range s.rolls {
		if r.TaskID == taskID {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b RollRequest) int { return int(a.RunID - b.RunID) })
	return out, nil
}

func (s *fakeStore) UncommittedRolls(ctx context.Context, taskID string) ([]RollRequest, error) {
	reqs, err := s.TaskRolls(ctx, taskID)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(reqs, func(r RollRequest) bool { return r.Committed }), nil
}

func (s *fakeStore) MarkRollsCommitted(ctx context.Context, taskID string, shas []string, head string) error {
	for i, r := range s.rolls {
		if r.TaskID == taskID && slices.Contains(shas, r.SHA) {
			s.rolls[i].Committed, s.rolls[i].Head = true, head
		}
	}
	return nil
}

func (s *fakeStore) RollHead(ctx context.Context, taskID string) (string, error) {
	var last RollRequest
	for _, r := range s.rolls {
		if r.TaskID == taskID && r.Committed && r.RunID > last.RunID {
			last = r
		}
	}
	return last.Head, nil
}

func (s *fakeStore) RebaseRolls(ctx context.Context, taskID, head string) (bool, error) {
	recorded := slices.ContainsFunc(s.rolls, func(r RollRequest) bool {
		return r.TaskID == taskID && r.Committed && r.Head == head
	})
	if recorded {
		for i, r := range s.rolls {
			if r.TaskID == taskID && r.Committed && r.Head != head {
				s.rolls[i].Committed, s.rolls[i].Head = false, ""
			}
		}
	}
	return recorded, nil
}

func (s *fakeStore) RollTaskPRs(ctx context.Context, repository string) ([]int64, error) {
	var out []int64
	for _, t := range s.tasks {
		if t.Source == SourceRoll && t.Repository == repository && t.PRNumber != 0 {
			out = append(out, t.PRNumber)
		}
	}
	return out, nil
}

func (s *fakeStore) SetTaskSHA(ctx context.Context, id, sha string) error {
	t, ok := s.tasks[id]
	if !ok {
		return fmt.Errorf("task %s: %w", id, kernel.ErrNotFound)
	}
	t.SHA = sha
	s.tasks[id] = t
	return nil
}
