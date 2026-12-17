package factoryd

import (
	"cmp"
	"context"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
)

// FactAbout is the fact of a chat escalation's ask row, and so of its
// case, that names the task id of the card or plan the ask is about.
const FactAbout = "about"

// Refaced is human card t once its live ask says q, with the facts that
// ask's case takes: the card's title and why line are q's ask and why, as
// HumanCardText files them, and its text stays as it was filed, so the
// ask's moments are q's and the card's own, which that text names.
func Refaced(t kernel.Task, q cases.HumanQuestion) (kernel.Task, map[string]any) {
	_, body, _ := strings.Cut(t.Objective, "\n\n")
	t.Objective, t.Why = alerts.IssueObjective(askTitle(q), body), q.Why
	said := slices.Clone(q.Moments)
	for _, m := range t.Moments {
		said.Say(m.At, m.Layout)
	}
	return t, map[string]any{"ask": q.Ask, "question": cases.AskQuestion(q.Ask), "why": q.Why, "happened": q.Happened, "moments": said}
}

// Question choice values a question's buttons post: close ends the card
// with the human's note, done says the human did the card's work, noted
// that the human read the notice, go resumes the card, and park and keep
// waiting record the answer and leave the card waiting on its human, no
// comment posted, because a posted comment would start the attempt the
// human declined to start.
const (
	AnswerClose       = "close"
	AnswerKeepWaiting = "keep_waiting"
)

// The caps an escalation names.
const (
	CapSession = "session"
	CapTime    = "time"
)

// AskCap is the cap the ask of a case of kind stops at, "" for none: the
// agent time's (an agent's cap, or a planner's), else a session's.
func AskCap(kind casekinds.CaseKind) string {
	switch kind {
	case casekinds.CaseAgentTimeCap:
		return CapTime
	case casekinds.CaseSessionCap:
		return CapSession
	}
	return ""
}

// factWaitsOn is the fact of a card's case that waits on the human card
// whose task id it holds (waitOnAsk).
const factWaitsOn = "waits_on"

// askRecheck is how often rung 0 reads again the ask a held case waits on.
const askRecheck = time.Minute

// waitOnAsk is rung 0's hold of case c, a stop on which its card would ask
// a human: while a human card the chat filed about the card or its plan
// asks a human (openAskAbout), the card asks no second time. It waits on
// that card as on a dependency: in waiting-deps with its edge to it, on
// the issues too, holding no slot, and the case keeps a wake at rung 0.
// Once that card's ask ended, the edge goes and rung 0 resumes the card,
// the answer its note (askEnd), within the case's hold, so a resume Act
// refuses hands the case up with why. A card that does not run takes no
// wait.
func (r *ladder) waitOnAsk(ctx context.Context, c cases.Case) (bool, error) {
	t, repo, err := r.task(ctx, c.TaskID)
	if err != nil {
		return false, err
	}
	hold := func() (bool, error) {
		until := time.Now().Add(askRecheck)
		return true, r.store.SetCaseWake(ctx, c.ID, 0, c.WakeOn, &until)
	}
	if id, _ := c.Facts[factWaitsOn].(string); id != "" {
		h, _, err := r.task(ctx, id)
		if err != nil {
			return false, err
		}
		note, over, err := r.askEnd(ctx, h)
		switch {
		case err != nil:
			return false, err
		case !over:
			return hold()
		}
		if err := r.store.RemoveTaskDeps(ctx, t.ID, []string{h.ID}); err != nil {
			return false, err
		}
		if err := r.store.SetCaseFact(ctx, c.ID, factWaitsOn, ""); err != nil {
			return false, err
		}
		if err := r.forgejo.SetIssueDependency(ctx, repo, t.IssueNumber, h.IssueNumber, true); err != nil {
			log.Printf("task %s: issue #%d no longer on #%d: %s", t.ID, t.IssueNumber, h.IssueNumber, MaskedErr(err))
		}
		r.record(ctx, t.ID, "dependencies_done", gateresults.GateEnd(t, gateresults.GateDependencies, map[string]any{"case": c.ID}))
		if _, err := r.Act(ctx, ActInput{TaskID: t.ID, CaseID: c.ID, By: kernel.FactoryDecider, Via: kernel.ViaFactoryd, Rung: 0,
			Res: cases.Resolution{Action: cases.ActResume, Note: note}}); err != nil {
			return false, fmt.Errorf("%s, and the factory's resume was refused: %w", note, err)
		}
		return true, nil
	}
	if t.Status != "running" {
		return false, nil
	}
	h, ok, err := r.openAskAbout(ctx, t)
	if err != nil || !ok {
		return false, err
	}
	if err := r.store.TransitionTask(ctx, t.ID, []string{"running"}, "waiting-deps"); err != nil {
		return false, err
	}
	if err := r.store.AddTaskDeps(ctx, t.ID, []string{h.ID}); err != nil {
		return false, err
	}
	if err := r.store.SetCaseFact(ctx, c.ID, factWaitsOn, h.ID); err != nil {
		return false, err
	}
	if err := r.store.SetGate(ctx, t.ID, gateresults.GateDependencies, time.Now()); err != nil {
		return false, err
	}
	forge.MirrorTaskState(ctx, r.forgejo, t, "waiting-deps")
	if err := r.forgejo.SetIssueDependency(ctx, repo, t.IssueNumber, h.IssueNumber, false); err != nil {
		log.Printf("task %s: issue #%d on #%d: %s", t.ID, t.IssueNumber, h.IssueNumber, MaskedErr(err))
	}
	r.record(ctx, t.ID, "dependencies_wait", map[string]any{"on": []int64{h.IssueNumber}, "case": c.ID})
	pullQueued(ctx, r.store, r.cfg.Workflows, t.Repository)
	return hold()
}

// openAskAbout is the oldest human card the chat filed about card t, about
// its plan or about another card of its plan, whose ask waits on a human.
func (r *ladder) openAskAbout(ctx context.Context, t kernel.Task) (kernel.Task, bool, error) {
	plan := ""
	switch {
	case kernel.IsPlanCard(t):
		plan = t.Parent
	case t.Track == policy.TrackPlan:
		plan = t.ID
	}
	inRepo, err := r.store.OpenCasesIn(ctx, t.Repository)
	if err != nil {
		return kernel.Task{}, false, err
	}
	for _, c := range inRepo {
		about, _ := c.Facts[FactAbout].(string)
		if c.Kind != casekinds.CaseHumanCard || c.Status != cases.CaseAtHuman || about == "" {
			continue
		}
		same := about == t.ID || plan != "" && about == plan
		if !same && plan != "" {
			a, ok, err := r.store.Task(ctx, about)
			if err != nil {
				return kernel.Task{}, false, err
			}
			same = ok && kernel.IsPlanCard(a) && a.Parent == plan
		}
		if !same {
			continue
		}
		h, ok, err := r.store.Task(ctx, c.TaskID)
		if err != nil {
			return kernel.Task{}, false, err
		}
		if ok && h.Source == kernel.SourceChat && h.Status == "waiting-human" {
			return h, true, nil
		}
	}
	return kernel.Task{}, false, nil
}

// askEnd says whether the ask of human card h ended, and the note a card
// that waited on it goes on with: who answered it and their words, or that
// it ended with no answer.
func (r *ladder) askEnd(ctx context.Context, h kernel.Task) (note string, over bool, err error) {
	ofTask, err := r.store.CasesOf(ctx, h.ID)
	if err != nil {
		return "", false, err
	}
	var ask cases.Case
	for _, c := range ofTask {
		if c.Kind == casekinds.CaseHumanCard && c.ID > ask.ID {
			ask = c
		}
	}
	if (ask.Status == cases.CaseOpen || ask.Status == cases.CaseAtHuman) && !kernel.Final(h.Status) {
		return "", false, nil
	}
	name := fmt.Sprintf("#%d “%s”", h.IssueNumber, brief.CardTitle(h))
	if res := ask.Resolution; res != nil {
		if words := cmp.Or(strings.TrimSpace(res.Reason), cases.LabelOf(res.Action)); words != "" {
			return fmt.Sprintf("%s answered %s, which this card waited on: %s", cases.DeciderWords(res.By), name, words), true, nil
		}
	}
	return name + ", which this card waited on, ended with no answer.", true, nil
}
