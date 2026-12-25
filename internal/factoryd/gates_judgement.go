package factoryd

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"go.temporal.io/sdk/activity"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// GateArtifact is a judgement or human criterion's artifact as the gate's
// newest run wrote it, with the test that wrote it and how that test ended
// (a gateresults.Proof* word).
type GateArtifact struct {
	Criterion string `json:"criterion"`
	Name      string `json:"name"`
	Head      string `json:"head"`
	Test      string `json:"test"`
	Suite     string `json:"suite"`
	Outcome   string `json:"outcome"`
	Content   string `json:"content"`
}

// ArtifactKey is the object a card's artifact of criterion lives in: "sessions/<taskID>/artifacts/<criterion>.json".
func ArtifactKey(taskID, criterion string) string {
	return "sessions/" + taskID + "/artifacts/" + criterion + ".json"
}

// promptHash is the first 12 hex of the sha256 of a criterion's pinned prompt.
func promptHash(prompt string) string {
	sum := sha256.Sum256([]byte(prompt))
	return hex.EncodeToString(sum[:])[:12]
}

// judgementFacts are a judgement criterion's pinned prompt.
type judgementFacts struct{ Prompt string }

// judgementText is the criterion's pinned prompt.
func judgementText(f judgementFacts) (string, error) { return f.Prompt, nil }

// pinnedPrompt is the prompt c's artifact is judged on: a judgement
// criterion's pinned one, a human one's claim with its evidence line
// (artifactClaim), which no planner pins.
func pinnedPrompt(c plans.PlanCriterion) string {
	if c.Kind == plans.CriterionHuman {
		return artifactClaim(c)
	}
	return c.Prompt
}

// JudgementCall is the one call over a with c's pinned prompt
// (pinnedPrompt): the artifact and how its test ended as its input, no
// tool.
func JudgementCall(c plans.PlanCriterion, a GateArtifact) (ReviewCall, error) {
	p, err := prompts.Build("judgement", judgementFacts{pinnedPrompt(c)})
	if err != nil {
		return ReviewCall{}, err
	}
	return ReviewCall{Label: "criterion " + c.ID, Prompt: p,
		Input: func() any {
			return struct {
				Artifact string `json:"artifact"`
				Test     string `json:"test"`
				Suite    string `json:"suite"`
				Outcome  string `json:"outcome"`
				Content  string `json:"content"`
			}{a.Name, a.Test, a.Suite, a.Outcome, a.Content}
		}}, nil
}

// judge reads the result of c's judgement call over a on model, named by
// the alias that answered it: the row, none when the call or its answer
// gave no verdict, and the judgement line's detail but its cost, whose
// reason says why.
func judge(c plans.PlanCriterion, a GateArtifact, model string, res callResult) (gateresults.CriterionVerdict, map[string]any) {
	hash := promptHash(pinnedPrompt(c))
	model = answeredBy(policy.PurposeReview, model, res.Model)
	detail := map[string]any{"criterion": c.ID, "artifact": a.Name, "model": model, "prompt_hash": hash, "verdict": "", "reason": ""}
	var answer JudgementAnswer
	err := res.Err
	if err == nil {
		err = json.Unmarshal([]byte(res.Content), &answer)
	}
	var reason string
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		reason = "timed out"
	case err != nil:
		reason = err.Error()
	default:
		reason = strings.TrimSpace(answer.Reason)
		detail["verdict"], detail["reason"] = answer.Verdict, reason
		return gateresults.CriterionVerdict{Criterion: c.ID, Verdict: answer.Verdict, Kind: c.Kind,
			Evidence: fmt.Sprintf("%s (model %s, prompt %s)", reason, policy.AliasOf(model), hash)}, detail
	}
	detail["reason"] = textutil.Truncate(reason, gateresults.MaxReviewFinding)
	return gateresults.CriterionVerdict{}, detail
}

// judgeArtifacts stores each artifact on home, the integration card,
// judges each one the review model judges at autonomy
// (plans.ModelJudges) through CallAll, the review's
// fan-out, each call cut at the supervisor timeout or a minute before the
// activity's deadline, and writes each row there, met or unmet. A call
// that gave no verdict is no builder's to fix: it deletes every row of
// the criterion but the approver's, so neither an earlier head's nor an
// older review's row stands and the gate has not settled it, and its
// line is the card's. It returns the findings of the
// unmet ones, the card's lines and the count of the met ones. Each line's
// cost is an even share of the task's spend booked while the calls ran,
// unknown when the ledger cannot be read. A retry calls again: a second
// line and a second spend, and the row written over the first.
func (r *gates) judgeArtifacts(ctx context.Context, t kernel.Task, writer, home string, p plans.Plan, artifacts []GateArtifact, autonomy string) (findings, card []string, met int, err error) {
	var judged []plans.PlanCriterion
	var of []GateArtifact
	var calls []ReviewCall
	for _, a := range artifacts {
		b, err := json.Marshal(a)
		if err != nil {
			return nil, nil, 0, err
		}
		if err := r.objects.Put(ctx, ArtifactKey(home, a.Criterion), b); err != nil {
			return nil, nil, 0, fmt.Errorf("store the artifact of %s: %w", a.Criterion, err)
		}
		if i := slices.IndexFunc(p.Criteria, func(c plans.PlanCriterion) bool { return c.ID == a.Criterion }); i >= 0 && plans.ModelJudges(p.Criteria[i].Kind, autonomy) {
			call, err := JudgementCall(p.Criteria[i], a)
			if err != nil {
				return nil, nil, 0, err
			}
			judged, of, calls = append(judged, p.Criteria[i]), append(of, a), append(calls, call)
		}
	}
	if len(calls) == 0 {
		return nil, nil, 0, nil
	}
	var end time.Time
	if activity.IsActivity(ctx) {
		end = activity.GetInfo(ctx).Deadline
	}
	model := r.callModel(t, policy.PurposeReview)
	before := time.Now()
	results, err := r.CallAll(ctx, t.ID, model, r.cfg.Policy().Document.Limits.SupervisorTimeout, end, calls)
	if err != nil {
		return nil, nil, 0, err
	}
	var cost any
	if spent, err := r.store.TaskSpendSince(ctx, t.ID, before); err != nil {
		log.Printf("task %s: the judgement calls' spend: %v", t.ID, err)
	} else {
		cost = spent / float64(len(calls))
	}
	for i, c := range judged {
		row, detail := judge(c, of[i], model, results[i])
		detail["cost"] = cost
		r.record(ctx, t.ID, "judgement", detail)
		at := textutil.ShortSHA(of[i].Head)
		if row.Verdict == "" {
			if err := r.store.PutGateVerdicts(ctx, writer, home, CriteriaSourceJudgement, nil, []string{c.ID}); err != nil {
				return nil, nil, 0, err
			}
			card = append(card, fmt.Sprintf("criterion %s: the judgement over %s at %s gave no verdict: %s", c.ID, of[i].Name, at, detail["reason"]))
			continue
		}
		if err := r.store.PutGateVerdicts(ctx, writer, home, CriteriaSourceJudgement, []gateresults.CriterionVerdict{row}, nil); err != nil {
			return nil, nil, 0, err
		}
		if row.Verdict == "met" {
			met++
		} else {
			findings = append(findings, fmt.Sprintf("criterion %s: the judgement over %s at %s is unmet: %s", c.ID, of[i].Name, at, detail["reason"]))
		}
	}
	return findings, card, met, nil
}
