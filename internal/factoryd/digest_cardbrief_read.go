package factoryd

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// ReadPlanBrief is plan's own plan as a brief names it, for the plan's
// card: its cards with none of them its own; nil while it holds no
// revision.
func ReadPlanBrief(ctx context.Context, s BriefReads, plan kernel.Task) (*BriefPlan, error) {
	rev, ok, err := s.PlanRevision(ctx, plan.ID, 0)
	if err != nil || !ok {
		return nil, err
	}
	p, err := revisionPlan(rev)
	if err != nil {
		return nil, err
	}
	return planOfBrief(ctx, s, plan, plan, p, rev.Revision, &CardBrief{})
}

// PlanCardOf is card t's card in the plan its parent chain reaches, and
// that plan; ok false for a card that is none of a plan's cards.
func PlanCardOf(ctx context.Context, s interface {
	Task(ctx context.Context, id string) (kernel.Task, bool, error)
	PlanRevision(ctx context.Context, id string, n int) (plans.PlanRevision, bool, error)
}, t kernel.Task) (c plans.PlanCard, p plans.Plan, ok bool, err error) {
	if _, p, _, err = cardPlan(ctx, s, t); err != nil {
		return plans.PlanCard{}, plans.Plan{}, false, err
	}
	i := slices.IndexFunc(p.Cards, func(c plans.PlanCard) bool { return c.Key == t.PlanKey })
	if t.PlanKey == "" || i < 0 {
		return plans.PlanCard{}, p, false, nil
	}
	return p.Cards[i], p, true, nil
}

// CardBriefHandler is POST /internal/brief, the gateway's read of a
// session's card text for GET /worker/brief: {"text"}, the AgentText of
// the brief of the body's task_id.
func CardBriefHandler(store interface {
	CardBrief(ctx context.Context, taskID string) (CardBrief, error)
}) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			TaskID string `json:"task_id"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil || in.TaskID == "" {
			http.Error(w, "the body names no task_id", http.StatusBadRequest)
			return
		}
		b, err := store.CardBrief(r.Context(), in.TaskID)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			http.Error(w, err.Error(), http.StatusNotFound)
		case err != nil:
			http.Error(w, err.Error(), http.StatusInternalServerError)
		default:
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]string{"text": b.AgentText()}) // #nosec G104 -- best-effort response write
		}
	}
}
