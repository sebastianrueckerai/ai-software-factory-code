package factoryd

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/doclinks"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

type briefDocsKey struct{}

// BotRefs resolves a brief's references in repo as the bot: #N is
// issue or pull request N of repo, and a document link a file of docs,
// the project's document repository, with the heading the renderer gives
// that id. A project with no document repository holds no documents, so
// its links pass. err keeps the first read that failed.
type BotRefs struct {
	ctx        context.Context
	f          *forge.Forgejo
	repo, docs kernel.Repo
	err        error
	tree       []string
	facts      brief.TextFacts
	task       string
}

// NewBotRefs is BotRefs for repo, whose documents docs holds: a project
// without a document repository holds none.
func NewBotRefs(ctx context.Context, forgejo *forge.Forgejo, repo, docs kernel.Repo) *BotRefs {
	return &BotRefs{ctx: ctx, f: forgejo, repo: repo, docs: docs}
}

// SeveralAsks asks the label step; a brief with no facts asks none.
func (r *BotRefs) SeveralAsks(text string) bool {
	if r.facts == nil {
		return false
	}
	several, err := r.facts.TextFact(r.ctx, r.task, policy.PurposeSeveralAsks, text)
	r.fail(err)
	return several
}

func (r *BotRefs) Issue(n int) (string, string, bool) {
	title, state, ok, err := r.f.Issue(r.ctx, r.repo.Owner, r.repo.Name, int64(n))
	r.fail(err)
	return title, state, ok
}

func (r *BotRefs) Files(path string) []string {
	if r.docs == (kernel.Repo{}) {
		return []string{path}
	}
	if r.tree == nil {
		entries, err := r.f.TreeEntries(r.ctx, r.docs.Owner, r.docs.Name, "HEAD")
		if err != nil {
			r.fail(fmt.Errorf("the documents of %s: %w", r.docs, err))
			return []string{path}
		}
		r.tree = make([]string, 0, len(entries))
		for _, e := range entries {
			r.tree = append(r.tree, e.Path)
		}
	}
	return doclinks.Resolve(path, r.tree)
}

func (r *BotRefs) Heading(file, id string) bool {
	if r.docs == (kernel.Repo{}) {
		return true
	}
	content, _, err := r.f.FileContent(r.ctx, r.docs.Owner, r.docs.Name, "", file)
	if err != nil {
		r.fail(fmt.Errorf("the document %s of %s: %w", file, r.docs, err))
		return true
	}
	return slices.Contains(doclinks.HeadingIDs(string(content)), id)
}

func (r *BotRefs) Err() error { return r.err }

func (r *BotRefs) fail(err error) {
	if r.err == nil {
		r.err = err
	}
}

// AgentCardStore is the store side of every agent card's filing.
type AgentCardStore interface {
	Task(ctx context.Context, id string) (kernel.Task, bool, error)
	CreateTask(ctx context.Context, t kernel.Task) error
}

// FilingID is the id of the card that parts, the facts of one filing, are
// due: the same for each run until that card has ended, and then the next.
// A run after one that died files under the same id, by which it finds the
// issue the dead one left (fileOnIssue) or the card it filed (FileTask).
func FilingID(ctx context.Context, store interface {
	Task(ctx context.Context, id string) (kernel.Task, bool, error)
}, parts ...string) (string, error) {
	for n := 0; ; n++ {
		sum := sha256.Sum256([]byte(strings.Join(append(slices.Clone(parts), strconv.Itoa(n)), "\x00")))
		id := "t-" + hex.EncodeToString(sum[:6])
		if t, ok, err := store.Task(ctx, id); err != nil || !ok || !kernel.Final(t.Status) {
			return id, err
		}
	}
}

// FileTask files task t of brief b the way the API, the alert intake, the
// roller and the configuration loader do (task 42): the issue on repo
// first, as the bot, labelled labels and its state, then the task row
// linked to it.
// An agent task's goes through FileAgentTask; a human card is filed with
// its ask by FileHumanCard alone. No row exists without its issue, and no
// issue stands open without its row: a row the store refuses closes the
// issue filed for it, best effort. A card of t's id that stands is answered
// with its issue: an earlier run filed it.
func FileTask(ctx context.Context, store AgentCardStore, forgejo *forge.Forgejo, repo kernel.Repo, b brief.Text, labels []string, t kernel.Task) (kernel.Task, forge.IssueRef, error) {
	if t.Kind == "human" {
		return kernel.Task{}, forge.IssueRef{}, fmt.Errorf("task %s is a human card: FileHumanCard files it with its ask", t.ID)
	}
	if have, ok, err := store.Task(ctx, t.ID); err != nil || ok {
		return have, forge.IssueRef{Number: have.IssueNumber}, err
	}
	return fileOnIssue(ctx, forgejo, repo, b, labels, t, 0, func(t kernel.Task) (kernel.Task, error) { return t, store.CreateTask(ctx, t) })
}

// FileHumanCard is FileTask for human card t: it has no workflow, and its
// row lands with ask's row, in one transaction. A card that waits for its
// case's face (HumanCardStatus) is filed with no issue, ask carrying the
// labels its face files the issue with. One that asks at once gets its
// issue now: the bot's open issue of b's title that no task row holds is
// taken on instead of a new one, for a filing whose row the store refused
// left it open on purpose, so the retry, which has a new task id, finds it.
// A card of t's id that stands already refuses the filing by name, and the
// issue filed or taken on for it is closed with a comment naming that card.
// The card takes the ask's moments its objective names.
func FileHumanCard(ctx context.Context, store HumanCardStore, forgejo *forge.Forgejo, repo kernel.Repo, b brief.Text, labels []string, t kernel.Task, ask cases.HumanAsk) (kernel.Task, forge.IssueRef, error) {
	t.Kind, t.Status = "human", cases.HumanCardStatus(t.Source)
	for _, m := range ask.Q.Moments {
		t.Moments.Say(m.At, m.Layout)
	}
	if t.Status == "waiting-agent" {
		if err := admitFiling(ctx, forgejo, repo, &t, b); err != nil {
			return kernel.Task{}, forge.IssueRef{}, err
		}
		t.Repository, ask.Labels = repo.String(), labels
		got, created, err := store.CreateHumanCard(ctx, t, ask)
		if err == nil && !created {
			err = fmt.Errorf("card %s stands already (%s), so this second filing of it is refused: its case asks", cases.CardLogName(got), got.Status)
		}
		return got, forge.IssueRef{}, err
	}
	reuse, err := strandedIssue(ctx, store, forgejo, repo, b.Title)
	if err != nil {
		return kernel.Task{}, forge.IssueRef{}, err
	}
	return fileOnIssue(ctx, forgejo, repo, b, labels, t, reuse, func(t kernel.Task) (kernel.Task, error) {
		got, created, err := store.CreateHumanCard(ctx, t, ask)
		if err != nil || created {
			return got, err
		}
		return kernel.Task{}, cardStands(ctx, forgejo, repo, got, t.IssueNumber)
	})
}

// strandedIssue is the number of the bot's open issue of title on repo
// that no task row holds, 0 for none. An issue a task holds is that
// card's, such as an earlier routine run's still open.
func strandedIssue(ctx context.Context, store HumanCardStore, forgejo *forge.Forgejo, repo kernel.Repo, title string) (int64, error) {
	open, more, err := forgejo.SearchOpenIssues(ctx, repo.Owner, repo.Name, title)
	if err != nil {
		return 0, fmt.Errorf("search %s's open issues for a stranded one titled %q: %w; the card is not filed, so file it again", repo, title, err)
	}
	var number int64
	for _, is := range open {
		if is.Title != title || is.Poster.UserName != forgejo.BotUser {
			continue
		}
		if _, held, err := store.TaskByIssue(ctx, repo.String(), is.Index); err != nil {
			return 0, err
		} else if !held {
			number = is.Index
		}
	}
	if number == 0 && more {
		log.Printf("the search of %s for %q read %d issues in its first %d pages without the exact title; a new issue is filed", repo, title, len(open), forge.SearchPages)
	}
	return number, nil
}

// cardStands refuses a second filing of human card got, which stands, on
// issue: when issue is not the card's own, it says so there in words and
// closes it, the card keeping its issue; an issue the card holds is left
// as it is.
func cardStands(ctx context.Context, forgejo *forge.Forgejo, repo kernel.Repo, got kernel.Task, issue int64) error {
	if got.IssueNumber == issue {
		return fmt.Errorf("card %s stands already (#%d, %s), so this second filing of it is refused: the card's ask is on #%d",
			got.ID, got.IssueNumber, got.Status, got.IssueNumber)
	}
	why := fmt.Sprintf("card %s stands already (#%d, %s), so this second filing of it is refused and its issue #%d closed: the card's ask is on #%d",
		got.ID, got.IssueNumber, got.Status, issue, got.IssueNumber)
	said := fmt.Sprintf("This card stands already as #%d, so this second filing of it is refused and this issue is closed. The card's ask is on #%d.", got.IssueNumber, got.IssueNumber)
	if _, err := forgejo.CreateIssueComment(ctx, repo.Owner, repo.Name, issue, said); err != nil {
		log.Printf("task %s: comment on the duplicate issue #%d of %s: %v", got.ID, issue, repo, err)
	}
	if err := forgejo.CloseIssue(ctx, repo.Owner, repo.Name, issue); err != nil {
		log.Printf("task %s: issue #%d of %s stands without its card: close it: %v", got.ID, issue, repo, err)
	}
	return errors.New(why)
}

// fileOnIssue files t's issue on repo as the bot, labelled labels and t's
// state, then stores t's row linked to it through store; reuse, when set,
// is an open issue taken on instead. An agent card's issue carries the
// card's id in its hidden last line, and a filing of that id after one that
// died before its row takes that issue on. Brief b, the issue's title and body
// with the card's why line and summary, passes the filing door first, on
// the writer's try ctx carries, and the issue mirrors it (IssueText); a
// card filed without an objective takes the brief's title and text. A
// row store refuses closes the issue
// filed for it, best effort, unless t is a human card: its issue stays open
// for the retry to take on, and a human closes what no retry takes.
func fileOnIssue(ctx context.Context, forgejo *forge.Forgejo, repo kernel.Repo, b brief.Text, labels []string, t kernel.Task, reuse int64, store func(kernel.Task) (kernel.Task, error)) (kernel.Task, forge.IssueRef, error) {
	if err := admitFiling(ctx, forgejo, repo, &t, b); err != nil {
		return kernel.Task{}, forge.IssueRef{}, err
	}
	ref, text := forge.IssueRef{Number: reuse}, brief.IssueText(b)
	if t.Kind != "human" {
		mark := "card " + t.ID
		text = forge.Marked(text, mark)
		// with no search words Forgejo lists from its database, newest first
		open, _, err := forgejo.SearchOpenIssues(ctx, repo.Owner, repo.Name, "")
		if err != nil {
			return kernel.Task{}, forge.IssueRef{}, fmt.Errorf("the open issues of %s: %w", repo, err)
		}
		if i := slices.IndexFunc(open, func(is forge.WebhookIssue) bool {
			return is.Poster.UserName == forgejo.BotUser && strings.HasSuffix(is.Body, forge.Marked("", mark))
		}); i >= 0 {
			ref.Number = open[i].Index
		}
	}
	if ref.Number == 0 {
		var err error
		if ref, err = forgejo.CreateIssue(ctx, repo.Owner, repo.Name, b.Title, text); err != nil {
			return kernel.Task{}, forge.IssueRef{}, fmt.Errorf("create issue: %w", err)
		}
	}
	if err := forgejo.ReplaceIssueLabels(ctx, repo.Owner, repo.Name, ref.Number, append(slices.Clone(labels), "state/"+t.Status)); err != nil {
		log.Printf("task %s: label issue %d: %v", t.ID, ref.Number, err)
	}
	t.Repository, t.IssueNumber = repo.String(), ref.Number
	got, err := store(t)
	if err != nil {
		if t.Kind != "human" {
			if cerr := forgejo.CloseIssue(ctx, repo.Owner, repo.Name, ref.Number); cerr != nil {
				log.Printf("task %s: issue #%d of %s stands without its card: close it: %v", t.ID, ref.Number, repo, cerr)
			}
		}
		return kernel.Task{}, forge.IssueRef{}, err
	}
	return got, ref, nil
}

// admitFiling passes brief b of card t on repo through the filing door, on
// the writer's try ctx carries; a card filed without an objective takes
// the brief's title and text. The card keeps the moments its objective
// names.
func admitFiling(ctx context.Context, forgejo *forge.Forgejo, repo kernel.Repo, t *kernel.Task, b brief.Text) error {
	try, writer := brief.WriterTry(ctx)
	var refs brief.RefResolver
	if writer {
		docs, _ := ctx.Value(briefDocsKey{}).(kernel.Repo)
		refs = NewBotRefs(ctx, forgejo, repo, docs)
	}
	if err := brief.AdmitTask(t, b, refs, try); err != nil {
		return err
	}
	t.Objective = cmp.Or(t.Objective, alerts.IssueObjective(b.Title, b.Body))
	t.Moments = t.Moments.In(t.Objective)
	return nil
}

// FileAgentTask files agent task t on project p's repository through
// FileTask, queued on the direct track by plans.FileEntry, and starts it under
// the work bound (a failed start is logged and healed by the next
// HealPass). tl records the card's events.
func FileAgentTask(ctx context.Context, store AgentCardStore, forgejo *forge.Forgejo, workflows Workflows, tl *Timeline, p kernel.Project, b brief.Text, labels []string, t kernel.Task) (kernel.Task, forge.IssueRef, error) {
	t, err := plans.FileEntry(p, t)
	if err != nil {
		return kernel.Task{}, forge.IssueRef{}, err
	}
	return fileStarted(ctx, store, forgejo, workflows, tl, p, b, labels, t)
}

// FilePlanTask files agent task t on project p's repository as
// FileAgentTask does, queued on the plan track with its class, labelled
// plan: the planner makes the card's plan.
func FilePlanTask(ctx context.Context, store AgentCardStore, forgejo *forge.Forgejo, workflows Workflows, tl *Timeline, p kernel.Project, b brief.Text, t kernel.Task) (kernel.Task, forge.IssueRef, error) {
	class, ok := plans.TrackClass(p, policy.TrackPlan)
	if !ok {
		return kernel.Task{}, forge.IssueRef{}, fmt.Errorf("project %s follows no process with a plan track", p.Name)
	}
	t.Kind, t.Status, t.Track, t.Process, t.RequiredCapabilities = "agent", "queued", policy.TrackPlan, p.Process, []string{class}
	return fileStarted(ctx, store, forgejo, workflows, tl, p, b, []string{LabelPlan}, t)
}

// fileStarted files entered agent task t as FileTask does, records its
// filing and starts its workflow.
func fileStarted(ctx context.Context, store AgentCardStore, forgejo *forge.Forgejo, workflows Workflows, tl *Timeline, p kernel.Project, b brief.Text, labels []string, t kernel.Task) (kernel.Task, forge.IssueRef, error) {
	t, ref, err := FileTask(ctx, store, forgejo, p.Repo(), b, labels, t)
	if err != nil {
		return kernel.Task{}, forge.IssueRef{}, err
	}
	tl.cardCreated(ctx, t, forgejo.BotUser)
	if err := workflows.Start(ctx, t.ID); err != nil {
		log.Printf("task %s: start workflow: %v", t.ID, err)
	}
	return t, ref, nil
}

// FileFactoryPRTask files a card for pull request prNumber, which factoryd
// opened outside any card's workflow (a GitHub sync, a schema copy, a
// template update, a revert) through FileAgentTask, its row inserted with
// the pull request linked: no card of these sources exists without it.
// Its run finds the pull request recorded and verifies it instead of
// opening one. t.Source names the kind (FactoryPRSources); plans.FileEntry gives
// such a card the direct track's class and no process, and the work bound
// leaves it out like a roll, so the workflow starts at once and moves
// running before its verify reaches in-review.
// It runs no session, and its budget is its model gates': budget's task
// default, at most p's card maximum and the task maximum (CardBudget).
// On a project without agents no workflow runs: the card is a human card
// through FileHumanTask, linked to the pull request, whose question asks a
// human to merge it or close it, on the card or in Forgejo, and names
// refusal, why factoryd did not merge it itself ("" where it never does).
func FileFactoryPRTask(ctx context.Context, store interface {
	AgentCardStore
	CreateHumanCard(ctx context.Context, t kernel.Task, ask cases.HumanAsk) (kernel.Task, bool, error)
	TaskByIssue(ctx context.Context, repository string, issueNumber int64) (kernel.Task, bool, error)
}, forgejo *forge.Forgejo, workflows Workflows, tl *Timeline, budget policy.Budget, p kernel.Project, b brief.Text, labels []string, t kernel.Task, prNumber int64, refusal string) (kernel.Task, forge.IssueRef, error) {
	if prNumber == 0 {
		return kernel.Task{}, forge.IssueRef{}, fmt.Errorf("a %s card needs its pull request", t.Source)
	}
	t.PRNumber = prNumber
	if p.Agents == policy.AgentsNone {
		t.Kind, t.RiskClass, t.Author = "human", "standard", cmp.Or(t.Author, forgejo.BotUser)
		url := fmt.Sprintf("%s/%s/pulls/%d", forgejo.PublicURL, p.Repository, prNumber)
		t, number, err := FileHumanTask(ctx, store, forgejo, tl, p.Repo(), FactoryPRQuestion(b, prNumber, url, refusal), labels, t, "")
		return t, forge.IssueRef{Number: number}, err
	}
	t.BudgetEUR = policy.CardBudget(budget, p.Budget, policy.TrackDirect, 0)
	return FileAgentTask(ctx, store, forgejo, workflows, tl, p, b, labels, t)
}

// FileHumanTask files human task t on repo from question q through
// FileHumanCard, the ask its title, labelled human and labels, asked by
// t's source. number is the issue's, filed or taken on (FileHumanCard), 0
// for a card that waits for its face. The card records card_created and
// its ask on tl, decider its poke's decider line ("" for none).
func FileHumanTask(ctx context.Context, store HumanCardStore, forgejo *forge.Forgejo, tl *Timeline, repo kernel.Repo, q cases.HumanQuestion, labels []string, t kernel.Task, decider string) (kernel.Task, int64, error) {
	b := HumanCardText(q, "", false)
	t.Objective = alerts.IssueObjective(b.Title, b.Body)
	ask := cases.HumanAsk{Q: q, By: t.Source, Asker: t.Source, Via: kernel.ViaFactoryd, Decider: decider}
	t, ref, err := FileHumanCard(ctx, store, forgejo, repo, b, append([]string{"human"}, labels...), t, ask)
	if err != nil {
		return kernel.Task{}, 0, err
	}
	tl.RecordEvent(ctx, t.ID, kernel.EventCardCreated, map[string]any{"by": cmp.Or(t.Author, forgejo.BotUser), "issue": ref.Number, "budget_eur": t.BudgetEUR})
	return t, ref.Number, nil
}

// EscalateToHuman files an escalation on repo as the bot: a human-lane
// card whose question carries its five parts (the question format), and
// its question_asked row. card gives the card its source and commit. A
// SourceChat card is the chat agent's ask, by the human whose chat asked,
// in Needs you at once; any other source is factoryd's own, by the part
// of it that asks, and waits for its case's face (HumanCardStatus).
func EscalateToHuman(ctx context.Context, store HumanCardStore, forgejo *forge.Forgejo, repo kernel.Repo, q cases.HumanQuestion, by string, card kernel.Task, labels ...string) (kernel.Task, error) {
	return EscalateToHumanWith(ctx, store, forgejo, repo, q, by, card, nil, labels...)
}

// EscalateToHumanWith is EscalateToHuman with facts, which the ask's
// question_asked row carries beside its own keys and which the ask's case
// holds as its facts.
func EscalateToHumanWith(ctx context.Context, store HumanCardStore, forgejo *forge.Forgejo, repo kernel.Repo, q cases.HumanQuestion, by string, card kernel.Task, facts map[string]any, labels ...string) (kernel.Task, error) {
	via, asker := kernel.ViaChat, "agent"
	if card.Source != kernel.SourceChat {
		via, asker = kernel.ViaFactoryd, card.Source
	}
	b := HumanCardText(q, by, card.Source == kernel.SourceChat)
	t := card
	t.ID, t.RiskClass, t.Objective, t.Author = cmp.Or(card.ID, kernel.NewTaskID()), "standard", alerts.IssueObjective(b.Title, b.Body), forgejo.BotUser
	t, _, err := FileHumanCard(ctx, store, forgejo, repo, b, append([]string{"human"}, labels...), t, cases.HumanAsk{Q: q, By: by, Asker: asker, Via: via, Facts: facts})
	return t, err
}

// HumanCardStore is the store side of every human card's filing: the card's
// row and its ask row land in one transaction (CreateHumanCard).
type HumanCardStore interface {
	CreateHumanCard(ctx context.Context, t kernel.Task, ask cases.HumanAsk) (kernel.Task, bool, error)
	TaskByIssue(ctx context.Context, repository string, issueNumber int64) (kernel.Task, bool, error)
}

// HumanCardText is the brief of the human card that asks q: the ask on
// one line as its title, the question's why as its why line, and as its
// text the question's other parts and the footer naming who asks: the
// project agent in by's chat when chat is set, else the factory.
func HumanCardText(q cases.HumanQuestion, by string, chat bool) brief.Text {
	footer := "The factory asks. Answer on the card in the console or in the chat's inbox, or close this issue once decided."
	if chat {
		footer = fmt.Sprintf("The project agent asked in %s's chat. Answer in the chat's inbox, or close this issue once decided.", by)
	}
	return brief.Text{Title: AskTitle(q), Why: q.Why, Body: questionBody(q, footer)}
}

// AskTitle is the ask on one line.
func AskTitle(q cases.HumanQuestion) string {
	return textutil.OneLine(q.Ask)
}

// questionBody is a human card's text: the question's parts in order but
// its why, which the issue's mirror leads with, then footer.
func questionBody(q cases.HumanQuestion, footer string) string {
	var b strings.Builder
	b.WriteString(gateresults.Fenced(q.Ask))
	b.WriteString("\n\nInfo: " + q.Info)
	if q.Recommendation != "" {
		b.WriteString("\n\nRecommendation: " + q.Recommendation)
	}
	if q.Act != "" {
		b.WriteString("\n\nAct:\n\n" + gateresults.Fenced(q.Act))
	}
	if len(q.Choices) > 0 {
		b.WriteString("\n\nChoices:\n")
		for _, c := range q.Choices {
			fmt.Fprintf(&b, "- %s\n", c.Label)
		}
	}
	return b.String() + "\n" + footer + "\n\nFiled by the factory."
}

// DependencyEdges are the Forgejo calls that read and remove an issue's
// dependencies: Forgejo itself, or a human's session.
type DependencyEdges interface {
	IssueDependencies(ctx context.Context, owner, repo string, number int64) ([]forge.IssueDependency, error)
	RemoveIssueDependency(ctx context.Context, repo kernel.Repo, number int64, dep forge.IssueDependency) error
}

// DropOpenDependencies removes the open issues issue number of repo depends
// on, which Forgejo refuses to close it over, and answers their numbers.
// The edges other issues hold on it stay. A repository with issue
// dependencies switched off answers 404: none.
func DropOpenDependencies(ctx context.Context, e DependencyEdges, repo kernel.Repo, number int64) ([]int64, error) {
	deps, err := e.IssueDependencies(ctx, repo.Owner, repo.Name, number)
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		return nil, err
	}
	var freed []int64
	for _, d := range deps {
		if d.State != "open" {
			continue
		}
		if err := e.RemoveIssueDependency(ctx, repo, number, d); err != nil {
			return nil, &DependencyRefusal{Dep: d, Err: err}
		}
		freed = append(freed, d.Number)
	}
	return freed, nil
}

// DependencyRefusal is the removal of dependency Dep that failed.
type DependencyRefusal struct {
	Dep forge.IssueDependency
	Err error
}

func (e *DependencyRefusal) Error() string {
	return fmt.Sprintf("remove its dependency on %s/%s#%d: %v", e.Dep.Repo.Owner, e.Dep.Repo.Name, e.Dep.Number, e.Err)
}

func (e *DependencyRefusal) Unwrap() error { return e.Err }

// NoLongerWaits is the close note's sentence naming the dependencies a close
// removed: "It no longer waits on #1659 and #1541."
func NoLongerWaits(numbers []int64) string {
	names := make([]string, len(numbers))
	for i, n := range numbers {
		names[i] = fmt.Sprintf("#%d", n)
	}
	return "It no longer waits on " + textutil.AndList(names) + "."
}

// CloseIssueAsFactory closes t's issue as the bot, the one way factoryd
// closes a card's issue. It first drops the issue's dependencies on open
// issues (an ending card waits on nothing, and Forgejo refuses the close
// while one stands; the store's edges order the cards, the issues only
// mirror them); a failed read or removal returns before anything is
// written. It records the close as its own with comment
// (IntakeFactoryClosed), the sentence naming what it dropped added to it, so
// an empty comment posts that sentence alone, then posts comment unless it
// is "", closes the issue and confirms the record. A later step that fails
// returns, the record left unconfirmed for the next call, the heal or, for a
// freeze card, its watcher; only a
// comment Forgejo refuses (ForgejoTerminal) is logged, and the close goes
// on. A call that finds the record posts the recorded comment, not its own,
// where the issue lacks it: one close, one comment, also for a card whose
// earlier close, off its issue since a reopen, said the same words
// (finishClose). The
// sentence names what this call dropped: a retry after a failed record or a
// partly done removal finds those edges gone and does not name them, and the
// issue's timeline in Forgejo shows each removal. A card with no issue gets
// the record alone, with no forge call.
func CloseIssueAsFactory(ctx context.Context, store interface {
	InsertIntakeEvent(context.Context, kernel.IntakeEvent) (int64, error)
	IntakeEvents(context.Context, string) ([]kernel.IntakeEvent, error)
	ConfirmFactoryClose(context.Context, string, int64) error
}, forgejo *forge.Forgejo, t kernel.Task, comment string) error {
	if t.IssueNumber == 0 {
		// a card with no issue, factoryd's own human card before its face:
		// the record alone, once, which the heal pass ends the card on
		events, err := store.IntakeEvents(ctx, t.ID)
		if err != nil || cases.BotCloseRecorded(events, t) {
			return err
		}
		_, err = store.InsertIntakeEvent(ctx, kernel.IntakeEvent{TaskID: t.ID, Kind: cases.IntakeFactoryClosed, Author: "factoryd", Body: comment})
		return err
	}
	repo, err := kernel.SplitRepo(t.Repository)
	if err != nil {
		return err
	}
	freed, err := DropOpenDependencies(ctx, forgejo, repo, t.IssueNumber)
	if err != nil {
		return err
	}
	if len(freed) > 0 {
		comment = strings.TrimSpace(comment + "\n\n" + NoLongerWaits(freed))
	}
	id, err := store.InsertIntakeEvent(ctx, kernel.IntakeEvent{TaskID: t.ID, Kind: cases.IntakeFactoryClosed, Author: "factoryd", CommentID: t.IssueNumber, Body: comment})
	if err != nil {
		return err
	}
	closes := 0
	if id == 0 {
		events, err := store.IntakeEvents(ctx, t.ID)
		if err != nil {
			return err
		}
		comment = ""
		if i := slices.IndexFunc(events, func(e kernel.IntakeEvent) bool {
			return e.Kind == cases.IntakeFactoryClosed && e.CommentID == t.IssueNumber
		}); i >= 0 {
			comment = events[i].Body
		}
		for _, e := range events {
			if e.Kind == cases.IntakeFactoryClosed && e.Body == comment {
				closes++
			}
		}
	}
	return finishClose(ctx, store, forgejo, t, comment, closes)
}

// finishClose is the Forgejo side of a close factoryd recorded: it posts
// comment unless it is "", closes the issue and confirms the record. The
// call that made the record passes closes 0 and posts a new comment. A
// later call passes how many closes the card recorded with these words,
// this one and those a reopen took off the issue, and posts the comment
// unless the issue holds that many (CommentTimes): each close has its own
// comment, and a call made again posts none twice. Only a comment Forgejo
// refuses (ForgejoTerminal) is logged, and the close goes on.
func finishClose(ctx context.Context, store interface {
	ConfirmFactoryClose(context.Context, string, int64) error
}, forgejo *forge.Forgejo, t kernel.Task, comment string, closes int) error {
	repo, err := kernel.SplitRepo(t.Repository)
	if err != nil {
		return err
	}
	switch {
	case comment == "":
	case closes == 0:
		_, err = forgejo.CreateIssueComment(ctx, repo.Owner, repo.Name, t.IssueNumber, comment)
	default:
		err = forgejo.CommentTimes(ctx, repo.Owner, repo.Name, t.IssueNumber, comment, closes)
	}
	if ForgejoTerminal(err) {
		log.Printf("task %s: issue #%d closes without its comment, which Forgejo refused: %v", t.ID, t.IssueNumber, err)
	} else if err != nil {
		return err
	}
	if err := forgejo.CloseIssue(ctx, repo.Owner, repo.Name, t.IssueNumber); err != nil {
		return err
	}
	return store.ConfirmFactoryClose(ctx, t.ID, t.IssueNumber)
}

// FactoryPRQuestion is the human card of pull request number at url, of
// brief b, which factoryd opened on a project without agents: no card's
// gates carry it, so a human merges it or closes it, on the card or in
// Forgejo, and either ends the card. refusal is why factoryd did not merge
// it itself, "" for a pull request it never merges.
func FactoryPRQuestion(b brief.Text, number int64, url, refusal string) cases.HumanQuestion {
	lead := "The factory opened the pull request, and the project runs no agents: no card's gates check it, so a human merges it. "
	if refusal != "" {
		lead = "The factory opened the pull request and did not merge it itself: " + refusal + ". A human merges it. "
	}
	return cases.HumanQuestion{
		Ask:      b.Title,
		Why:      b.Why,
		Info:     lead + "The pull request: " + url + "\n\nRead its change, then merge it or close it, on the card or in Forgejo: either ends this card.",
		Choices:  cases.Choices(cases.ActApproveMerge, cases.ActDenyMerge+"/reject"),
		Happened: fmt.Sprintf("The factory opened pull request #%d, and with no agents on the project, no gate checks it.", number),
	}
}

// ForgejoTerminal is a Forgejo answer no retry changes: a refusal or a 404.
func ForgejoTerminal(err error) bool {
	return errors.Is(err, kube.ErrRefused) || errors.Is(err, kube.ErrForgejoNotFound)
}
