package factoryd

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
)

// AnalysisFact is the fact that names the rule whose repetition the case of a
// human card looks for the cause of. Such a card has no alert of its own, so no
// clear ends it.
const AnalysisFact = "analysis"

// SaidDoneFact is the fact that holds a case's story as it stood after a human
// said "I did it" and the alert still fired.
const SaidDoneFact = "said_done"

// AnalysisTask is the task of an agent's card that looks for the cause of a
// rule's repetition, after its facts.
const AnalysisTask = "Find the cause. Read the cluster with `kubectl get`, `kubectl describe` and `kubectl logs`. Then make the change that removes the cause, in this card. " +
	"If no change in a repository removes it, call `escalate` with one question that a human answers with yes or no. The question names the quantity and the cost in EUR."

// EndsWhenFact is the fact of an event's card that names what ends it, as the
// end of "The factory closes the card by itself when".
const EndsWhenFact = "ends_when"

// maxSameCause bounds the cards that an alert's case offers as its cause.
const maxSameCause = 10

// alertCases are the store's reads and writes of an alert's case.
type alertCases interface {
	SleepCase(ctx context.Context, id int64, taskID string, until time.Time, waited bool) error
	AlertWaited(ctx context.Context, taskID string) (bool, error)
	FaultCards(ctx context.Context, repositories []string, not string, limit int) ([]kernel.Task, error)
	MoveAlerts(ctx context.Context, from string, to kernel.Task, same bool, by string) (bool, error)
}

// alertCard says human card t stands for a fault whose choices code builds each
// time somebody reads them: an alert, its analysis, or the platform's deaths.
func alertCard(t kernel.Task) bool {
	return t.Kind == "human" && (t.Source == kernel.SourceAlert || t.Source == kernel.SourcePlatformDeaths)
}

// notice is a card that only tells a human a state that code measures: until is
// the fact that ends the card, and keys are its choices.
type notice struct {
	until string
	keys  []string
}

// notices are the notices by their card's source. None has a choice that only
// ends it: the fact does.
var notices = map[string]notice{
	kernel.SourceMonthCap:       {"the month ends or the limit no longer stops model calls", []string{cases.KeyPark}},
	kernel.SourceFreezeCard:     {"the provider's limit resets and the model class answers again", []string{cases.ActRetry + "/" + cases.VariantThaw, cases.KeyPark}},
	kernel.SourceProviderOutage: {"the model provider answers the project agent again", []string{cases.KeyPark}},
	kernel.SourceChatBudget:     {"the chat's budget rises or the month ends", []string{cases.AnswerFundChat, cases.KeyPark}},
}

// NoticeChoices are the choices of a notice's card of source.
func NoticeChoices(source string) []cases.QuestionChoice {
	return cases.Choices(notices[source].keys...)
}

// liveChoices says code builds human card t's choices each time somebody reads
// them, past those its ask stored.
func liveChoices(t kernel.Task) bool { return t.Kind == "human" && liveSource(t.Source) }

// liveSource says code builds the choices of a human card of source, and a bare
// close of its issue decides nothing that the card asks.
func liveSource(source string) bool {
	return source == kernel.SourceAlert || source == kernel.SourcePlatformDeaths || notices[source].until != ""
}

// BareClose is what the factory says on the issue of human card t that somebody
// closed with no answer on the card, "" where such a close ends the card: a
// notice ends by its fact, and the platform's deaths need a reason.
func BareClose(t kernel.Task) string {
	const stays = "A close of this issue does not end the card, so the factory opened the issue again. "
	switch n := notices[t.Source]; {
	case t.Kind != "human":
		return ""
	case n.until != "":
		return stays + "The factory ends the card when " + n.until + "."
	case t.Source == kernel.SourcePlatformDeaths:
		return stays + "To end it, take \u201cEnd the card\u201d on the card in the console and write your reason."
	}
	return ""
}

// alertChoice is one choice of an alert's case: says is its line in the project
// agent's statement.
type alertChoice struct {
	cases.QuestionChoice
	says string
}

// alertChoices are the choices of alertCard t on case c as its state is now:
// those the project agent takes, and those a human takes.
func (r *ladder) alertChoices(ctx context.Context, t kernel.Task, c cases.Case) (takes, humans []alertChoice, err error) {
	series, err := r.store.CardAlerts(ctx, t.ID)
	if err != nil {
		return nil, nil, err
	}
	analysis := c.Facts[AnalysisFact] != nil
	own, other := r.changeProjects(t.Repository)
	var goes []alertChoice
	if len(series) == 0 || !strings.HasPrefix(series[0].Fingerprint, alerts.ProjectPrefix) {
		tree := r.cfg.Policy().Tree
		targets := slices.DeleteFunc([]string{own, other}, func(name string) bool { return name == "" || tree.Projects[name].Agents == policy.AgentsNone })
		for _, name := range targets {
			value, label := cases.AnswerGo, "Have the factory do it"
			if name != own {
				value = cases.GoTo(name)
			}
			if len(targets) > 1 || name != own {
				label += " in " + tree.Projects[name].Repository
			}
			goes = append(goes, alertChoice{cases.QuestionChoice{Value: value, Label: label}, "a change in " + tree.Projects[name].Repository})
		}
	}
	var same []alertChoice
	if t.Source == kernel.SourceAlert {
		repositories := []string{t.Repository}
		if other != "" {
			repositories = append(repositories, r.cfg.Policy().Tree.Projects[other].Repository)
		}
		cards, err := r.alertCases.FaultCards(ctx, repositories, t.ID, maxSameCause)
		if err != nil {
			return nil, nil, err
		}
		for _, k := range cards {
			name := fmt.Sprintf("card #%d", k.IssueNumber)
			if k.Repository != t.Repository {
				name += " of " + k.Repository
			}
			same = append(same, alertChoice{cases.QuestionChoice{Value: cases.SameAs(k.ID), Label: "Same cause as " + name},
				fmt.Sprintf("this alert has the cause of %s, \"%s\"", name, textutil.OneLine(r.scrub(brief.CardTitle(k))))})
		}
	}
	takes = append(slices.Clone(same), goes...)
	humans = slices.Clone(goes)
	choice := func(keys ...string) {
		for _, k := range cases.Choices(keys...) {
			humans = append(humans, alertChoice{QuestionChoice: k})
		}
	}
	if !analysis && t.Source == kernel.SourceAlert {
		choice(cases.ActClose + "/" + cases.VariantDone)
	}
	choice(cases.KeyPark)
	humans = append(humans, same...)
	choice(cases.ActClose)
	wait, err := r.waitOffered(ctx, t, c, series)
	if err != nil {
		return nil, nil, err
	}
	if wait > 0 {
		takes = append(takes, alertChoice{cases.QuestionChoice{Value: cases.AnswerWait, Label: "Wait for the clear"},
			fmt.Sprintf("the factory asks you again in %d minutes if the alert still fires", int(wait.Minutes()))})
	}
	return takes, humans, nil
}

// waitOffered is how long the wait of card t's alert lasts, 0 where its case
// offers none: its rule has none, nothing fires, or this card or a firing that
// still stands took one.
func (r *ladder) waitOffered(ctx context.Context, t kernel.Task, c cases.Case, series []alerts.Alert) (time.Duration, error) {
	if !clears(series) || alerts.Wait(series[0].Source) == 0 {
		return 0, nil
	}
	steps, err := r.store.CaseSteps(ctx, c.ID)
	if err != nil || slices.ContainsFunc(steps, waitStep) {
		return 0, err
	}
	waited, err := r.alertCases.AlertWaited(ctx, t.ID)
	if err != nil || waited {
		return 0, err
	}
	return alerts.Wait(series[0].Source), nil
}

// waitStep says step s of rung 2 chose to wait for the alert's clear: it judged
// nothing, so its case comes back to rung 2.
func waitStep(s cases.CaseStep) bool { return s.Rung == 2 && s.Decision == cases.AnswerWait }

// clears says the alert of series fires and a clear ends it: no event.
func clears(series []alerts.Alert) bool {
	return slices.ContainsFunc(series, func(a alerts.Alert) bool { _, firing := FiringSince(a); return firing && !a.Event() })
}

// changeProjects are the projects whose repositories can hold the change that
// ends a fault on repository: its own, and for one of the factory's own two
// projects, its configuration's and its code's, the other.
func (r *ladder) changeProjects(repository string) (own, other string) {
	tree := r.cfg.Policy().Tree
	own, _, _ = tree.ProjectOf(repository)
	config, _, _ := tree.ProjectOf(r.cfg.ConfigRepo.String())
	code := ""
	for name, p := range tree.Projects {
		if r.cfg.FactoryNamespace != "" && slices.Contains(p.Namespaces, r.cfg.FactoryNamespace) {
			code = name
		}
	}
	switch own {
	case "":
	case config:
		other = code
	case code:
		other = config
	}
	return own, other
}

// choicesOn are the choices of human card t's case c, those rung 2 takes and
// those a human alone takes: an alertCard's as its state is now, a notice's by
// its source, any other's as its ask stores them.
func (r *ladder) choicesOn(ctx context.Context, t kernel.Task, c cases.Case) (takes, humans []cases.QuestionChoice, err error) {
	if !alertCard(t) {
		takes, humans = r.splitChoices(ctx, t, c, r.askOffers(ctx, t, c))
		return takes, humans, nil
	}
	agents, all, err := r.alertChoices(ctx, t, c)
	for _, a := range agents {
		takes = append(takes, a.QuestionChoice)
	}
	for _, h := range all {
		if !slices.ContainsFunc(agents, func(a alertChoice) bool { return a.Value == h.Value }) {
			humans = append(humans, h.QuestionChoice)
		}
	}
	return takes, humans, err
}

// askOffers are the choices of case c of card t, no alertCard: a notice's by its
// source, any other's as its ask stores them.
func (r *ladder) askOffers(ctx context.Context, t kernel.Task, c cases.Case) []cases.QuestionChoice {
	if liveChoices(t) {
		return NoticeChoices(t.Source)
	}
	ask, _ := r.CaseAsk(ctx, c)
	return cases.AskOffers(ask.Detail)
}

// withOffers is case c of card t with the choices for a human that its face
// shows, where code builds them (liveChoices).
func (r *ladder) withOffers(ctx context.Context, t kernel.Task, c cases.Case) (cases.Case, error) {
	if !liveChoices(t) {
		return c, nil
	}
	offers := NoticeChoices(t.Source)
	if alertCard(t) {
		_, humans, err := r.alertChoices(ctx, t, c)
		if err != nil {
			return c, err
		}
		for _, h := range humans {
			offers = append(offers, h.QuestionChoice)
		}
	}
	facts := map[string]any{"offers": offers}
	for k, v := range c.Facts {
		if k != "offers" {
			facts[k] = v
		}
	}
	c.Facts = facts
	return c, nil
}

// alertEnd is how a wake ends case id of alert card task, at the end of its statement.
func alertEnd(task string, id int64) string {
	return strings.NewReplacer("{task}", task, "{id}", strconv.FormatInt(id, 10), "'", "`").Replace(`Find the cause of the alert. Then end case {id} with one call.
1. Call 'inspect' on what the alert names: the object, its events and its log.
2. Compare the cause with the cards among the choices.
3. Make the one call that fits. Each call takes 'task_id' {task} and 'case_id' {id}.
   - A card among the choices has the same cause: call 'answer' with that choice. In 'text', name the fact that shows it.
   - A change in a repository removes the cause: call 'answer' with the 'go' choice of that repository. In 'files', list the files to change. In 'text', write the cause and the change. An agent works from your text alone.
   - 'wait' is among the choices, and what you read shows that the cause ends by itself: call 'answer' with 'wait'. In 'text', name the fact that shows it.
   - Anything else: call 'hand_up'. In 'found', write the cause and what you read. In 'recommendation', write the action that removes the cause, or that no action removes it now.
`)
}

// StatementEnds says the statement of a case of kind on card t tells itself how
// the turn ends the case.
func StatementEnds(t kernel.Task, kind casekinds.CaseKind) bool {
	return alertCard(t) && cases.ChoiceKind(kind)
}

// alertStatement is the part of rung 2's statement on card t's case c that says
// what an alert's case is, its choices and how it ends.
func (r *ladder) alertStatement(ctx context.Context, t kernel.Task, c cases.Case) (string, error) {
	takes, _, err := r.alertChoices(ctx, t, c)
	if err != nil {
		return "", err
	}
	when := cases.FactString(c, EndsWhenFact)
	if when == "" {
		series, err := r.store.CardAlerts(ctx, t.ID)
		if err != nil {
			return "", err
		}
		if clears(series) {
			when = "the alert clears"
		}
	}
	var b strings.Builder
	switch {
	case c.Facts[AnalysisFact] != nil:
		fmt.Fprintf(&b, "Case %d asks who removes the cause of an alert that keeps firing.", c.ID)
	case t.Source == kernel.SourcePlatformDeaths:
		fmt.Fprintf(&b, "Case %d asks what to do about the pods that the platform ended.", c.ID)
	default:
		fmt.Fprintf(&b, "A case is one question about a card. Case %d asks what to do about the alert of this card. An alert says that a measured value left its bounds or that a job failed.", c.ID)
	}
	if when != "" {
		fmt.Fprintf(&b, " The factory closes the card by itself when %s. That has not happened yet.", when)
	}
	b.WriteString("\n\nChoices:\n")
	for _, a := range takes {
		fmt.Fprintf(&b, "- `%s`: %s\n", a.Value, a.says)
	}
	if len(takes) == 0 {
		b.WriteString("- none\n")
	}
	return b.String() + "\n" + alertEnd(t.ID, c.ID), nil
}

// alertChoiceRefusal is why rung may not answer alertCard t's case c with
// choice: "" when it may. offers are the choices that rung takes.
func (r *ladder) alertChoiceRefusal(ctx context.Context, t kernel.Task, c cases.Case, in ActInput, takes, humans []cases.QuestionChoice) (string, error) {
	choice := in.Res.Action
	answer, target := cases.ChoiceTarget(choice)
	offers := takes
	if in.Rung == 3 {
		offers = humans
		for _, o := range takes {
			if o.Value != cases.AnswerWait {
				offers = append(slices.Clone(offers), o)
			}
		}
	}
	offered := slices.ContainsFunc(offers, func(o cases.QuestionChoice) bool { return o.Value == choice })
	values := make([]string, len(offers))
	for i, o := range offers {
		values[i] = "`" + o.Value + "`"
		if in.Via == kernel.ViaButton {
			values[i] = o.Label
		}
	}
	list := "none"
	if len(values) > 0 {
		list = strings.Join(values, ", ")
	}
	switch {
	case in.Rung == 2 && choice == cases.ActClose:
		return fmt.Sprintf("Only a human can end card %s.", cases.ShownName(t)) + r.passUp(t, c, choice, in.Chat), nil
	case choice == cases.ActClose:
		if strings.TrimSpace(in.Res.Note) != "" {
			return "", nil
		}
		series, err := r.store.CardAlerts(ctx, t.ID)
		why := "The end of this card needs your reason."
		if clears(series) {
			why = "The alert still fires, so the end of this card needs your reason."
		}
		return why + " Write it in the note, then press \u201cEnd the card\u201d again.", err
	case !offered && answer == cases.AnswerSame && target != "":
		k, ok, err := r.store.Task(ctx, target)
		if err != nil {
			return "", err
		}
		if ok && kernel.Final(k.Status) && k.FinishedAt != nil {
			at := k.FinishedAt.UTC().Format(kernel.LayoutStamp) + " UTC"
			if in.Via == kernel.ViaButton {
				return fmt.Sprintf("Card #%d ended at %s. Take another choice: %s.", k.IssueNumber, at, list), nil
			}
			return fmt.Sprintf("Card #%d ended at %s. Take another choice: %s. Or call `hand_up`.", k.IssueNumber, at, list), nil
		}
	case !offered && choice == cases.AnswerWait:
		return fmt.Sprintf("`wait` is not among the choices of this case: %s. Take one of them, or call `hand_up`.", list), nil
	case offered && in.Rung == 2 && (answer == cases.AnswerGo || answer == cases.AnswerSame || answer == cases.AnswerWait):
		return r.groundsRefusal(in, answer, offers), nil
	}
	return "", nil
}

// groundsRefusal is why the project agent's answer, one of offers, lacks what
// code can check of it: a look at the cluster in its turn, its words, and for a
// go the files that the change touches.
func (r *ladder) groundsRefusal(in ActInput, answer string, offers []cases.QuestionChoice) string {
	if !slices.ContainsFunc(in.Read, func(c cases.CaseRead) bool { return c.Tool == policy.ToolInspect }) {
		return "You read nothing of the cluster in this turn. Call `inspect` on what the alert names, then call `answer` again."
	}
	if strings.TrimSpace(in.Res.Note) == "" || slices.ContainsFunc(offers, func(o cases.QuestionChoice) bool { return o.Value == in.Res.Action && in.Res.Note == o.Label }) {
		if answer == cases.AnswerGo {
			return "`text` is empty. Write the cause and the change, then call `answer` again."
		}
		return "`text` is empty. Name the fact that shows the cause, then call `answer` again."
	}
	if answer != cases.AnswerGo {
		return ""
	}
	files := ChoiceFiles(in.Res)
	if len(files) == 0 {
		return "`files` is empty. List the files to change, then call `answer` again."
	}
	for _, path := range files {
		switch {
		case !fs.ValidPath(path) || path == "." || strings.TrimSpace(path) != path || strings.HasPrefix(path, "- ") || strings.ContainsAny(path, "`'\"*\\\n\t"):
			return fmt.Sprintf("%q in `files` is no path. Write each file as its path from the root of the repository, such as deploy/app.yaml, then call `answer` again.", path)
		case r.closedToAgents(path):
			return fmt.Sprintf("File %s is closed to agents. Call `hand_up` with the cause and the change.", path)
		}
	}
	return ""
}

// noticeRefusal is why human card t, a notice, does not take choice, none of
// offers: a fact ends it.
func noticeRefusal(t kernel.Task, offers []cases.QuestionChoice) string {
	return fmt.Sprintf("The factory ends card %s when %s, so no answer ends it. Take one of its choices: %s.", cases.ShownName(t), notices[t.Source].until, choiceList(offers))
}

// ChoiceFiles are the files that the answer res of go names.
func ChoiceFiles(res cases.Resolution) []string {
	var files []string
	if b, err := json.Marshal(res.Args["files"]); err == nil {
		_ = json.Unmarshal(b, &files) // another shape names no file
	}
	return files
}

// closedToAgents says the policy lets no agent change path.
func (r *ladder) closedToAgents(path string) bool {
	risk := r.cfg.Policy().Document.Risk
	return risk.Classify([]string{path}).Class.Outcome == policy.OutcomeForbidden || len(risk.ArchitectPaths([]string{path})) > 0
}

// sleeps is how long answer res puts card t's case to sleep, 0 for one that
// does not: the project agent's wait, and a human's "I did it" on an alert that
// still has to clear.
func (r *ladder) sleeps(ctx context.Context, t kernel.Task, res cases.Resolution) (time.Duration, error) {
	if t.Source != kernel.SourceAlert || t.Kind != "human" || res.Action != cases.AnswerWait && res.Action != cases.AnswerDone {
		return 0, nil
	}
	series, err := r.store.CardAlerts(ctx, t.ID)
	if err != nil || !clears(series) {
		return 0, err
	}
	if res.Action == cases.AnswerWait {
		return alerts.Wait(series[0].Source), nil
	}
	return alerts.DoneWait(series[0].Source), nil
}

// sleep carries out an answer that puts case c of card t to sleep for wait: it
// ends the rung's step own, hides the card and has the case-wake pass read the
// alert again then. The clear ends the card before.
func (r *ladder) sleep(ctx context.Context, t kernel.Task, c cases.Case, in ActInput, own int64, wait time.Duration) (ActResult, error) {
	step := cases.CaseStep{ID: own, CaseID: c.ID, Rung: in.Rung, Actor: in.By, Did: kernel.NonNil(in.Did), Decision: in.Res.Action, Grounds: in.Res.Note, Outcome: cases.StepResolved,
		Read: kernel.NonNil(in.Read), Found: in.Found, CostEUR: in.CostEUR}
	var err error
	if own != 0 {
		err = r.store.EndCaseStep(ctx, step)
	} else {
		_, err = r.store.AppendCaseStep(ctx, step)
	}
	if err != nil {
		return ActResult{}, err
	}
	if in.Res.Action == cases.AnswerDone {
		said := strings.TrimSpace(cases.FactString(c, "happened"))
		if said == "" || said != cases.FactString(c, SaidDoneFact) {
			said = strings.TrimSpace(said + " " + stillFires)
		}
		if err := r.store.SetCaseFacts(ctx, c.ID, map[string]any{"happened": said, SaidDoneFact: said}); err != nil {
			return ActResult{}, CaseEnded(err)
		}
	}
	until := time.Now().Add(wait)
	if err := r.alertCases.SleepCase(ctx, c.ID, t.ID, until, in.Res.Action == cases.AnswerWait); err != nil {
		return ActResult{}, CaseEnded(err)
	}
	if t.IssueNumber != 0 {
		forge.MirrorTaskState(ctx, r.forgejo, t, "waiting-agent")
	}
	if c, err = r.store.CaseByID(ctx, c.ID); err != nil {
		return ActResult{}, err
	}
	return ActResult{Case: c, Slept: true, Text: fmt.Sprintf("Card %s waits for its alert to clear until %s. The clear ends the card. If the alert still fires then, the factory asks again.",
		cases.ShownName(t), kernel.Moment{At: until, Layout: kernel.LayoutClock}.Words())}, nil
}

// stillFires ends the story of a card that came back after a human's "I did
// it".
const stillFires = "A human said that the work is done, and the alert still fires."

// joinCard puts the alerts of card t on card target, says so there with note,
// and answers why not when that card ended since the choice was offered. A
// second run finds the alerts moved and the comment posted.
func (r *ladder) joinCard(ctx context.Context, t kernel.Task, target, by, note string) error {
	k, ok, err := r.store.Task(ctx, target)
	if err != nil {
		return err
	}
	live := false
	if ok {
		if live, err = r.alertCases.MoveAlerts(ctx, t.ID, k, true, by); err != nil {
			return err
		}
	}
	if !live {
		return ErrActRefused(fmt.Sprintf("Card #%d ended. Read the choices of this case again and take another one.", k.IssueNumber))
	}
	repo, err := kernel.SplitRepo(k.Repository)
	if err != nil {
		return err
	}
	from := fmt.Sprintf("#%d", t.IssueNumber)
	switch {
	case t.IssueNumber == 0:
		from = "\u201c" + textutil.OneLine(brief.CardTitle(t)) + "\u201d"
	case t.Repository != k.Repository:
		from = t.Repository + from
	}
	_, err = r.forgejo.CommentMarked(ctx, repo.Owner, repo.Name, k.IssueNumber,
		r.untrusted(t, fmt.Sprintf("The alert of card %s joined this card as the same cause:\n\n%s", from, gateresults.Fenced(note))), "join "+t.ID)
	return err
}

// alertHandUp says case c of card t is an alert's: code makes its hand-up a
// human's at every autonomy, for the statement names it as the end of every
// cause that no card, no change and no wait ends.
func alertHandUp(t kernel.Task, c cases.Case) bool {
	return StatementEnds(t, c.Kind)
}
