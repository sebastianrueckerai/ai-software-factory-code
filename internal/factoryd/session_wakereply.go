package factoryd

import (
	"context"
	"fmt"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// The outcomes of a wake reply's read. Handled and nothing end the case;
// ask and tell go to the human, and the first read passes them to the second.
const (
	ReplyHandled = "handled"
	ReplyAsk     = "ask"
	ReplyTell    = "tell"
	ReplyNothing = "nothing"
)

// ReplyOutcomes are the outcomes of a read, in the order the reader is told.
func ReplyOutcomes() []string { return []string{ReplyHandled, ReplyAsk, ReplyTell, ReplyNothing} }

// OpenWakeReply opens the case of a wake turn's tell or ask on the chat's
// task and starts its first read, a rung 2 step the wake's own decision
// ends (ReadWakeReply). key is the wake's row, so a wake opens one case. It
// answers the case id, 0 when the wake has a case already or the judgment
// budget is spent.
func (r *session) OpenWakeReply(ctx context.Context, taskID, key, text string) (int64, error) {
	t, _, err := r.Task(ctx, taskID)
	if err != nil {
		return 0, err
	}
	c, opened, err := r.store.OpenCase(ctx, cases.Case{TaskID: t.ID, Repository: t.Repository, Kind: casekinds.CaseWakeReply, StateKey: key,
		Problem: textutil.Truncate(r.scrub(text), 2000)})
	if err != nil || !opened {
		return 0, err
	}
	if spent, err := r.judgmentSpent(ctx, t, c, policy.Big); err != nil || spent != nil {
		if err == nil {
			err = r.store.WithdrawCase(ctx, c.ID, "the judgment budget is spent")
		}
		return 0, err
	}
	return c.ID, r.startRead(ctx, t, c.ID)
}

func (r *session) startRead(ctx context.Context, t kernel.Task, caseID int64) error {
	due := time.Now().Add(r.cfg.Policy().WaitsOf(t.Repository).RungAnswer)
	_, err := r.store.StartRungStep(ctx, cases.CaseStep{CaseID: caseID, Rung: 2, Actor: kernel.ChatUser, Outcome: cases.StepInProgress, DueAt: &due})
	return err
}

// WakeReplyRead is the number of the read of case id in progress: 2, the
// read on premium after the wake's own decision. 0 when no read is in
// progress.
func (r *session) WakeReplyRead(ctx context.Context, caseID int64) (int, error) {
	steps, err := r.store.CaseSteps(ctx, caseID)
	if err != nil {
		return 0, err
	}
	if _, ok := InProgress(steps, 2); !ok {
		return 0, nil
	}
	return countRung(steps, 2), nil
}

// OpenWakeReads are the wake reply cases whose read is in progress within its
// due, oldest first, as store reads the open cases: the reads a factoryd that
// stopped left unfinished.
func (r *session) OpenWakeReads(ctx context.Context, store interface {
	OpenCasesOfKinds(ctx context.Context, kinds ...casekinds.CaseKind) ([]cases.Case, error)
}) ([]cases.Case, error) {
	open, err := store.OpenCasesOfKinds(ctx, casekinds.CaseWakeReply)
	if err != nil {
		return nil, err
	}
	var reads []cases.Case
	for _, c := range open {
		steps, err := r.store.CaseSteps(ctx, c.ID)
		if err != nil {
			return nil, err
		}
		if st, ok := InProgress(steps, 2); ok && st.DueAt != nil && st.DueAt.After(time.Now()) {
			reads = append(reads, c)
		}
	}
	return reads, nil
}

// WakeReplyFirstRead is what the first read of case id found, for the second.
func (r *session) WakeReplyFirstRead(ctx context.Context, caseID int64) (cases.CaseStep, error) {
	steps, err := r.store.CaseSteps(ctx, caseID)
	if err != nil {
		return cases.CaseStep{}, err
	}
	for _, s := range steps {
		if s.Rung == 2 && s.Outcome == cases.StepHandedUp {
			return s, nil
		}
	}
	return cases.CaseStep{}, kernel.ErrNotFound
}

func countRung(steps []cases.CaseStep, rung int) int {
	n := 0
	for _, s := range steps {
		if s.Rung == rung {
			n++
		}
	}
	return n
}

// ReadWakeReply ends the read in progress on wake reply case id with its
// outcome, found (its text) and args (what an ask or tell carries). A first
// read whose outcome goes to the human starts the second read, on premium,
// and says true; any other end resolves the case.
func (r *session) ReadWakeReply(ctx context.Context, caseID int64, outcome, found string, args map[string]any) (second bool, err error) {
	c, err := r.store.CaseByID(ctx, caseID)
	if err != nil {
		return false, err
	}
	steps, err := r.store.CaseSteps(ctx, caseID)
	if err != nil {
		return false, err
	}
	own, ok := InProgress(steps, 2)
	if !ok || c.Kind != casekinds.CaseWakeReply {
		return false, agentRefused(fmt.Sprintf("case %d has no read in progress.", caseID))
	}
	found = textutil.Truncate(r.scrub(found), 1200)
	toHuman := outcome == ReplyAsk || outcome == ReplyTell
	if toHuman && countRung(steps, 2) == 1 {
		did := []cases.CaseAction{{Action: outcome, Args: r.scrubArgs(args), Result: resultRecommended}}
		if err := r.store.EndCaseStep(ctx, cases.CaseStep{ID: own.ID, Outcome: cases.StepHandedUp, Found: found, Did: did, Decision: outcome}); err != nil {
			return false, err
		}
		t, _, err := r.Task(ctx, c.TaskID)
		if err != nil {
			return false, err
		}
		return true, r.startRead(ctx, t, c.ID)
	}
	if err := r.store.EndCaseStep(ctx, cases.CaseStep{ID: own.ID, Outcome: cases.StepResolved, Found: found, Decision: outcome}); err != nil {
		return false, err
	}
	return false, r.store.ResolveCase(ctx, c.ID, cases.CaseResolution{By: kernel.ChatUser, Rung: 2, Action: outcome, Reason: textutil.Truncate(found, 200)}, nil, nil, nil)
}
