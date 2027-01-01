package factoryd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// ChatAnswer is the direct transport's typed call: alias on p through the
// answer ladder, forcing the answer tool p's profile names, whose
// arguments decode into T, the type the step registered. by is who
// answered: its deployment and its alias.
func ChatAnswer[T any](ctx context.Context, m *SupervisorModel, taskID, alias string, timeout time.Duration, p prompts.Prompt, input any) (out T, by answered, err error) {
	tool, ok := p.Answer()
	switch {
	case !ok:
		return out, by, fmt.Errorf("step %s: its profile names no answer type", p.Step())
	case p.AnswerType() != reflect.TypeFor[T]():
		return out, by, fmt.Errorf("step %s answers %s, not %s", p.Step(), p.AnswerType(), reflect.TypeFor[T]())
	}
	return answerWith[T](ctx, m, taskID, alias, timeout, p, tool, input)
}

// answerWith is ChatAnswer's ladder forcing tool, the answer decoded into
// T.
func answerWith[T any](ctx context.Context, m *SupervisorModel, taskID, alias string, timeout time.Duration, p prompts.Prompt, tool prompts.Tool, input any) (out T, by answered, err error) {
	a, err := m.answer(ctx, taskID, alias, timeout, p, tool, reflect.TypeFor[T](), input)
	if err != nil {
		return out, answered{}, err
	}
	return out, a, json.Unmarshal([]byte(a.Content), &out)
}

// answeredBy is the alias of answers, the aliases that answered a step's
// calls on alias under purpose, highest on its ladder: alias when none
// climbed.
func answeredBy(purpose, alias string, answers ...string) string {
	ladder, at := policy.AnswerLadder(purpose, alias), 0
	for _, a := range answers {
		at = max(at, slices.Index(ladder, a))
	}
	return ladder[at]
}

// AnswerRepairStore is the store side of an answer repair card: its
// filing, the standing card of its step it dedupes on, and the line that
// names a further card on it.
type AnswerRepairStore interface {
	HumanCardStore
	StandingQuestion(ctx context.Context, repository, marker string) (kernel.Task, bool, error)
	AddAskLine(ctx context.Context, taskID, source, line string) error
}

// FileAnswerRepair files the repair card of err, when it is rung 4's
// *BadAnswerError, for the step that ran for card t: the card names the
// step, t, the last refusal and fallback, what the step does without the
// answer. One card of the step stands on t's repository while it waits,
// so a fault that misses on every call files once. Another miss adds a
// line naming its card to the standing card's ask, once per card and
// without its refusal; a repeat of the filed miss adds none. A failed
// filing is logged: the step goes on with its fallback either way. The return is the line a step's record names
// the card in, "" for any other err.
func FileAnswerRepair(ctx context.Context, store AnswerRepairStore, t kernel.Task, err error, fallback string) string {
	var bad *BadAnswerError
	if !errors.As(err, &bad) {
		return ""
	}
	const asks = "a human card asks for the step's repair"
	q := AnswerRepairQuestion(bad.step, cases.ShownName(t), bad.refusal, fallback)
	standing, held, err := store.StandingQuestion(ctx, t.Repository, q.Ask)
	if err != nil {
		log.Printf("task %s: the standing repair card of step %s: %v", t.ID, bad.step, err)
		return "the step's repair card could not be filed: " + err.Error()
	}
	if held {
		if !strings.Contains(standing.Objective, q.Info) {
			if err := store.AddAskLine(ctx, standing.ID, kernel.SourceAnswerRepair, q.Happened); err != nil {
				log.Printf("task %s: name it on the repair card %s of step %s: %v", t.ID, standing.ID, bad.step, err)
			}
		}
		return asks
	}
	b := HumanCardText(q, "factoryd", kernel.SourceAnswerRepair)
	card := kernel.Task{ID: kernel.NewTaskID(), RiskClass: "standard", Source: kernel.SourceAnswerRepair, Objective: alerts.IssueObjective(b.Title, b.Body)}
	ctx = brief.WithoutTry(ctx)
	if _, _, err := FileHumanCard(ctx, store, nil, kernel.Project{Repository: t.Repository}.Repo(), b, []string{"human"}, card,
		cases.HumanAsk{Q: q, By: "factoryd", Asker: kernel.SourceAnswerRepair, Via: kernel.ViaFactoryd}); err != nil {
		log.Printf("task %s: file the repair card of step %s: %v", t.ID, bad.step, err)
		return "the step's repair card could not be filed: " + err.Error()
	}
	return asks
}

// AnswerRepairQuestion is the card of step's typed answer for card that no
// rung of its answer ladder gave in the step's shape: refusal is the last
// refusal's lines, fallback what the step does without the answer.
func AnswerRepairQuestion(step, card string, refusal []string, fallback string) cases.HumanQuestion {
	b := cases.SourceBriefs[kernel.SourceAnswerRepair](cases.BriefFacts{Name: step})
	return cases.HumanQuestion{
		Ask: b.Title,
		Why: b.Why,
		Info: fmt.Sprintf("Step %s answered for card %s, and no rung of its answer ladder gave an answer of the step's shape. "+
			"The last refusal:\n\n%s\n\nMeanwhile %s. Fix the step's prompt, its answer type or the model map, then close this card.",
			step, card, gateresults.Fenced(strings.Join(refusal, "\n")), fallback),
		Choices:  HumanDoneChoices,
		Happened: fmt.Sprintf("Step %s gave no answer of its shape for card %s.", step, card),
		Waits:    "Nothing waits on this card: " + fallback + ".",
		Check:    "Closes the card. The step's next miss files a new one.",
	}
}
