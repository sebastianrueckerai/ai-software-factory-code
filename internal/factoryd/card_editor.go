package factoryd

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/sanitize"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// The card editor writes the text a human reads on a card that needs a
// human: a headline, a summary, one effect sentence for each choice and a
// detail, from the case's typed facts and the texts of the steps before it.
// It is one model call through the model gateway on the policy's brief
// model, bounded by supervisor_timeout, booked on the project's chat task:
// the judgment budget pays, never the card. The editor is a pass over the
// cases at the human whose edit is missing or older than their ask, so
// filing never blocks on it: a failed call marks the case, the card shows
// the face code composed, and the failure is visible in telemetry
// (EventEditFailed).

// editBatch bounds the cases one pass takes.
const editBatch = 20

// EditTerminal prefixes an edit_error a terminal failure wrote: no retry
// can fix it, so a pass takes the case no more.
const EditTerminal = "terminal: "

// CardEdit is the card editor's text of a case. Effects holds the effect
// sentence of each choice by the choice's value. AskAt is the time of the
// ask the editor read: a newer ask makes the edit stale.
type CardEdit struct {
	Headline string            `json:"headline"`
	Summary  string            `json:"summary"`
	Effects  map[string]string `json:"effects,omitempty"`
	Detail   string            `json:"detail,omitempty"`
	AskAt    time.Time         `json:"ask_at,omitzero"`
}

// EditStore is what the card editor reads and writes.
type EditStore interface {
	Task(ctx context.Context, id string) (kernel.Task, bool, error)
	// UneditedCases are the live at_human cases whose edit is missing or
	// older than their newest ask, oldest first, at most perRepo of each
	// repository: a case a failure once marked retries, unless the failure
	// was terminal.
	UneditedCases(ctx context.Context, perRepo int) ([]Case, error)
	SetCaseEdit(ctx context.Context, id int64, e CardEdit) error
	SetCaseEditError(ctx context.Context, id int64, e string) error
	// SetCaseWake sets the case's wake, as Store.SetCaseWake does: the
	// wake the freeze holds an edit to.
	SetCaseWake(ctx context.Context, id int64, rung int, on []string, at *time.Time) error
	CaseSteps(ctx context.Context, caseID int64) ([]CaseStep, error)
	// CaseAskOf is case c's newest ask with the project agent's newest
	// analysis of it, as the board reads them (CaseDesk).
	CaseAskOf(ctx context.Context, c Case) (CaseAsk, error)
	// EnsureChatTask is the project's chat task of the month, the judgment
	// budget.
	EnsureChatTask(ctx context.Context, name, repository string, budget float64, at time.Time) (kernel.Task, error)
	Record(ctx context.Context, e kernel.Event) (int64, error)
	// the repair card of an edit no rung gave (FileAnswerRepair)
	AnswerRepairStore
}

// CardEditor writes the edits of the cases at the human. CardDigest is the
// card's life (Runner.CardDigest), which each edit reads; Scrub masks every
// text built from an error or a card, a fresh scrubber when nil.
type CardEditor struct {
	Store      EditStore
	Model      *SupervisorModel
	Current    func() policy.Version
	CardDigest func(ctx context.Context, taskID string) (CardDigest, error)
	Scrub      *redact.Scrubber
	Clock      func() time.Time
	// spent holds the projects whose chat task refused a call for want of
	// money, by repository.
	spent map[string]spentAt
}

func (b *CardEditor) scrub(s string) string {
	if b.Scrub == nil {
		return redact.New().String(s)
	}
	return b.Scrub.String(s)
}

func (b *CardEditor) now() time.Time {
	if b.Clock == nil {
		return time.Now()
	}
	return b.Clock()
}

// errJudgmentSpent marks a case whose project's chat task has no money
// left: the pass makes no call for it and takes it up again once the
// budget has room.
var errJudgmentSpent = errors.New("judgment budget spent")

// passBills are the chat tasks one pass read, by repository, each read
// once.
type passBills map[string]struct {
	task kernel.Task
	err  error
}

// spentAt is a chat task and what it had left when its budget turned a
// call away.
type spentAt struct {
	id   string
	left float64
}

func leftOf(t kernel.Task) float64 { return t.BudgetEUR - t.EnforcedSpent() }

// bill is repository's judgment budget, errJudgmentSpent when it has no
// money left, or when it has no more than when a call was refused for want
// of it: the project's calls wait until the budget grows or the month turns.
func (b *CardEditor) bill(ctx context.Context, bills passBills, repository string) (kernel.Task, error) {
	got, ok := bills[repository]
	if !ok {
		got.task, got.err = JudgmentTaskOf(ctx, b.Store, b.Current(), repository, b.now())
		if got.err == nil {
			mark, marked := b.spent[repository]
			switch {
			case leftOf(got.task) <= 0:
				got.err = errJudgmentSpent
				b.remember(repository, got.task)
			case marked && mark.id == got.task.ID && leftOf(got.task) <= mark.left:
				got.err = errJudgmentSpent
			default:
				delete(b.spent, repository)
			}
		}
		bills[repository] = got
	}
	return got.task, got.err
}

func (b *CardEditor) remember(repository string, t kernel.Task) {
	if b.spent == nil {
		b.spent = map[string]spentAt{}
	}
	b.spent[repository] = spentAt{t.ID, leftOf(t)}
}

// refused notes that the gateway turned a call of repository's judgment
// budget away for want of money: the pass makes no more for it until the
// budget grows.
func (b *CardEditor) refused(bills passBills, repository string, bill kernel.Task, err error) {
	var refusal *policy.Refusal
	if errors.As(err, &refusal) && refusal.Decision == policy.RefusedBudget {
		b.remember(repository, bill)
		got := bills[repository]
		got.err = errJudgmentSpent
		bills[repository] = got
	}
}

// Loop edits cards every interval until ctx ends.
func (b *CardEditor) Loop(ctx context.Context, every time.Duration) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if err := b.Pass(ctx); err != nil {
				log.Printf("card editor: %v", err)
			}
		}
	}
}

// Pass edits every unedited case at the human, oldest first. Each project
// has an equal share of a pass's cases, so one project's cases never starve
// another's.
func (b *CardEditor) Pass(ctx context.Context) error {
	share := max(1, editBatch/max(len(b.Current().Projects), 1))
	cases, err := b.Store.UneditedCases(ctx, share)
	if err != nil {
		return err
	}
	bills := passBills{}
	for _, c := range cases {
		if err := b.edit(ctx, c, bills); err != nil {
			return err
		}
	}
	return nil
}

// edit files the edit of c: the one model call on the judgment budget, the
// checks of the answer, and the case; a failed call marks the case and
// records the failure, never an error for the pass.
func (b *CardEditor) edit(ctx context.Context, c Case, bills passBills) error {
	t, ok, err := b.Store.Task(ctx, c.TaskID)
	if err != nil || !ok {
		return err
	}
	bill, err := b.bill(ctx, bills, t.Repository)
	if err == nil {
		var e CardEdit
		if e, err = b.Ask(ctx, c, t, bill); err == nil {
			return b.Store.SetCaseEdit(ctx, c.ID, e)
		}
		if at, frozen := ProviderLimitUntil(err); frozen {
			return b.frozen(ctx, t, c, at)
		}
		b.refused(bills, t.Repository, bill, err)
	}
	return b.failed(ctx, t, c, err, map[string]any{"case": c.ID})
}

// Ask is the one model call: the case's facts and the texts before it,
// scrubbed, as the user message, the answer checked at the call
// (CardEditAnswer.Faults) and masked for the card.
func (b *CardEditor) Ask(ctx context.Context, c Case, t, bill kernel.Task) (CardEdit, error) {
	ask, err := b.Store.CaseAskOf(ctx, c)
	if err != nil {
		return CardEdit{}, err
	}
	face := CaseFace(c, t, ask)
	facts, err := b.EditFacts(ctx, c, t, face)
	if err != nil {
		return CardEdit{}, err
	}
	v := b.Current()
	t.RequiredCapabilities = v.Document.BriefClasses(t.RequiredCapabilities)
	_, refused := strings.CutPrefix(c.EditError, noEditMark)
	system, err := prompts.Build("card-editor", CardEditFacts{refused})
	if err != nil {
		return CardEdit{}, err
	}
	answer, _, err := ChatAnswer[CardEditAnswer](ForCard(ctx, t), b.Model, bill.ID, v.Document.FactoryModel(t.RequiredCapabilities, policy.PurposeBrief),
		v.Document.Limits.SupervisorTimeout, system, json.RawMessage(facts))
	var bad *BadAnswerError
	if errors.As(err, &bad) {
		FileAnswerRepair(ctx, b.Store, t, err, "the card shows the face code composed")
		return CardEdit{}, &NoEditError{bad.Error()}
	}
	if err != nil {
		return CardEdit{}, err
	}
	hosts := v.Document.LinkHosts
	out := func(s string) string { return sanitize.Outbound(b.scrub(strings.TrimSpace(s)), hosts) }
	e := CardEdit{Headline: out(answer.Headline), Summary: out(answer.Summary), Detail: out(answer.Detail), AskAt: ask.At}
	byLabel := map[string]string{}
	for _, f := range answer.Effects {
		byLabel[f.Choice] = f.Effect
	}
	for _, o := range face.Offers {
		if e.Effects == nil {
			e.Effects = map[string]string{}
		}
		e.Effects[o.Value] = out(byLabel[b.scrub(o.Label)])
	}
	return e, nil
}

// editText is one text a step before the editor wrote, under its writer.
type editText struct {
	Writer string `json:"writer"`
	Text   string `json:"text"`
}

// editChoice is one choice the card offers, with the effect line code
// wrote for it.
type editChoice struct {
	Label  string `json:"label"`
	Effect string `json:"effect,omitempty"`
}

// EditFacts are case c's facts as the editor reads them, as scrubbed JSON:
// the card, the facts of the stop, the texts each step before wrote, the
// choices of face in their order, the open findings the card lists, the
// recommendation, and the refusal of the editor's last answer, if one was
// refused.
func (b *CardEditor) EditFacts(ctx context.Context, c Case, t kernel.Task, face Face) ([]byte, error) {
	steps, err := b.Store.CaseSteps(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	life, err := b.CardDigest(ctx, t.ID)
	if err != nil {
		return nil, fmt.Errorf("the card's life: %w", err)
	}
	var texts []editText
	add := func(writer, text string) {
		if text = strings.TrimSpace(text); text != "" {
			texts = append(texts, editText{writer, text})
		}
	}
	add("the question the card asks", face.Ask)
	add("the question's why", face.Why)
	for _, l := range []string{face.Story.Planned, face.Story.Happened, face.Story.Left, face.Story.View, face.Story.Reason} {
		if lead, words, ok := QuotedLine(l); ok {
			add(strings.TrimSuffix(strings.TrimSpace(lead), ":"), words)
		}
	}
	for _, s := range steps {
		add(s.Actor, strings.Join(nonEmpty(s.Found, s.Decision, s.Grounds, s.Outcome), "\n"))
	}
	add("what a human should know", face.Info)
	add("what a human does outside the factory", face.Act)
	var choices []editChoice
	for _, o := range face.Offers {
		choices = append(choices, editChoice{o.Label, o.Effect})
	}
	m := map[string]any{
		"card":    map[string]any{"title": brief.CardTitle(t), "why": t.Why, "brief": textutil.Truncate(t.Objective, 4000), "issue": t.IssueNumber},
		"stop":    map[string]any{"kind": KindWords(c), "problem": c.Problem, "facts": c.Facts, "money": c.Money, "life": life.Render()},
		"texts":   texts,
		"choices": choices,
	}
	if len(face.Findings) > 0 {
		m["open_findings"] = face.Findings
	}
	if i := offerIndex(face.Offers, face.Preselected); i >= 0 {
		m["recommendation"] = map[string]any{"choice": face.Offers[i].Label, "by": face.Source, "grounds": face.Recommendation}
	}
	if refusal, ok := strings.CutPrefix(c.EditError, noEditMark); ok {
		m["last_refusal"] = refusal
	}
	return b.scrubbedJSON(m)
}

func offerIndex(offers []AskOffer, value string) int {
	if value == "" {
		return -1
	}
	for i, o := range offers {
		if o.Value == value {
			return i
		}
	}
	return -1
}

func nonEmpty(ss ...string) []string {
	var out []string
	for _, s := range ss {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// scrubbedJSON is v as JSON with every string in it scrubbed as the text it
// is: the scrubber's word boundaries read the text, not its JSON escapes.
func (b *CardEditor) scrubbedJSON(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var tree any
	if err := json.Unmarshal(raw, &tree); err != nil {
		return nil, err
	}
	return json.Marshal(b.scrubStrings(tree))
}

func (b *CardEditor) scrubStrings(v any) any {
	switch x := v.(type) {
	case string:
		return b.scrub(x)
	case []any:
		for i := range x {
			x[i] = b.scrubStrings(x[i])
		}
	case map[string]any:
		for k, e := range x {
			x[k] = b.scrubStrings(e)
		}
	}
	return v
}

// CardEditFacts are what the editor's text depends on: whether the message
// carries the refusal of its last answer.
type CardEditFacts struct{ Refused bool }

// cardEditPrompt is the editor's facts: the line on its last refusal.
func cardEditPrompt(f CardEditFacts) (string, error) {
	if f.Refused {
		return "The field `last_refusal` names why the factory refused your last answer. Correct that.", nil
	}
	return "", nil
}

// noEditMark prefixes the edit_error of a case whose model answered no
// edit once.
const noEditMark = "no edit: "

// NoEditError is a model answer that holds no edit, one no rung of the
// answer ladder fixed.
type NoEditError struct{ answer string }

func (e *NoEditError) Error() string { return "the model's answer is no edit: " + e.answer }

// failed marks case c whose editor failed with err, once per mark, and
// records the failure for telemetry. A gateway refusal marks the case once
// per decision: its reason's figures move with every call. A terminal
// failure's mark carries its class, which the pass then skips: a failure
// no retry can fix. An answer that is no edit marks the case once and is
// retried on the next pass; a second one is terminal.
func (b *CardEditor) failed(ctx context.Context, t kernel.Task, c Case, err error, detail map[string]any) error {
	prev := c.EditError
	text := b.scrub(err.Error())
	var refusal *policy.Refusal
	var ne *NoEditError
	noEdit := errors.As(err, &ne)
	var frozen frozenError
	switch {
	case errors.Is(err, errJudgmentSpent):
		text = errJudgmentSpent.Error()
	case errors.As(err, &frozen):
		text = frozen.Error()
	case errors.As(err, &refusal) && refusal.Decision == policy.RefusedBudget:
		text = errJudgmentSpent.Error()
	case errors.As(err, &refusal):
		if strings.HasPrefix(prev, refusal.Decision+": ") {
			return nil
		}
		text = b.scrub(refusal.Decision + ": " + refusal.Reason)
	case noEdit && strings.HasPrefix(prev, noEditMark):
		text = EditTerminal + text
	case noEdit:
		text = noEditMark + text
	}
	if IsTerminal(err) {
		text = EditTerminal + text
	}
	text = textutil.Truncate(text, 500)
	if prev == text {
		return nil
	}
	log.Printf("card editor: %s: %s", t.ID, text)
	if err := b.Store.SetCaseEditError(context.WithoutCancel(ctx), c.ID, text); err != nil {
		return err
	}
	detail["error"] = text
	_, err = b.Store.Record(context.WithoutCancel(ctx), kernel.Event{Repository: t.Repository, TaskID: t.ID, Kind: kernel.EventEditFailed, At: b.now(),
		Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd, Detail: detail})
	return err
}

// frozenError is an edit call the class's freeze refused: the mark names
// the reset, so one freeze marks the case once and records one row. The
// refusal sets the case's wake (SetCaseWake) and the pass skips a case
// whose wake is in the future, so the edit waits at the case wake, and the
// case-wake pass wakes it then.
type frozenError struct{ at time.Time }

func (e frozenError) Error() string {
	return "the class is frozen until " + e.at.UTC().Format(time.RFC3339)
}

// frozen marks the case whose edit call the named refusal refused: the
// case's wake at the reset plus the margin, then the one edit_failed with
// the reset as BackoffS, the seconds from the event to it (the wait card's
// shape), so one freeze records one row.
func (b *CardEditor) frozen(ctx context.Context, t kernel.Task, c Case, at time.Time) error {
	wake := at.Add(FreezeWakeMargin)
	if err := b.Store.SetCaseWake(ctx, c.ID, c.OwnerRung, c.WakeOn, &wake); err != nil {
		return err
	}
	return b.failed(ctx, t, c, frozenError{at}, map[string]any{"case": c.ID, "backoff_s": at.Sub(b.now()).Seconds()})
}

// cardStore is the card part's store: its SQL on the base's pool.
type cardStore struct{ *storeBase }

func (s *cardStore) UneditedCases(ctx context.Context, perRepo int) ([]Case, error) {
	return s.QueryCases(ctx, `SELECT `+CasesColumns+` FROM (SELECT *, row_number() OVER (PARTITION BY repository ORDER BY id) AS n
		FROM cases c WHERE status = $1 AND (next_wake_at IS NULL OR next_wake_at <= now())
		AND (edit_error = '' OR edit_error NOT LIKE $2)
		AND (edit IS NULL OR (edit->>'ask_at')::timestamptz IS DISTINCT FROM (SELECT e.at FROM events e
			WHERE e.task_id = c.task_id AND e.kind = $4 AND e.detail->>'case_id' = c.id::text ORDER BY e.id DESC LIMIT 1))) c
		WHERE n <= $3 ORDER BY id`, CaseAtHuman, EditTerminal+"%", perRepo, kernel.EventQuestionAsked)
}

func (s *cardStore) SetCaseEdit(ctx context.Context, id int64, e CardEdit) error {
	raw, err := json.Marshal(e)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE cases SET edit = $2, edit_error = '' WHERE id = $1`, id, raw)
	return err
}

func (s *cardStore) SetCaseEditError(ctx context.Context, id int64, e string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE cases SET edit_error = $2 WHERE id = $1`, id, e)
	return err
}

func (s *cardStore) CaseAskOf(ctx context.Context, c Case) (CaseAsk, error) {
	var a CaseAsk
	var detail []byte
	err := s.db.QueryRowContext(ctx, `SELECT e.at, e.detail FROM events e
		WHERE e.task_id = $1 AND e.kind = $2 AND e.detail->>'case_id' = $3 ORDER BY e.id DESC LIMIT 1`,
		c.TaskID, kernel.EventQuestionAsked, strconv.FormatInt(c.ID, 10)).Scan(&a.At, &detail)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return CaseAsk{}, err
	default:
		if err := json.Unmarshal(detail, &a.Detail); err != nil {
			return CaseAsk{}, err
		}
	}
	err = s.db.QueryRowContext(ctx, `SELECT e.detail FROM events e
		WHERE e.task_id = $1 AND e.kind = $2 AND e.at >= $3 AND e.detail->>'case_id' = $4 ORDER BY e.id DESC LIMIT 1`,
		c.TaskID, kernel.EventAnalysisAttached, c.OpenedAt, strconv.FormatInt(c.ID, 10)).Scan(&detail)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return a, nil
	case err != nil:
		return CaseAsk{}, err
	}
	var analysis map[string]any
	if err := json.Unmarshal(detail, &analysis); err != nil {
		return CaseAsk{}, err
	}
	a.Analysis = AnalysisLine(analysis)
	return a, nil
}
