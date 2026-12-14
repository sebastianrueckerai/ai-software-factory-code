package factoryd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/telemetry"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// SourceMonthCap is the source of the human-lane task filed when the month
// cap is reached.
const SourceMonthCap = "month_cap"

// monthCapReached and projectCapReached open the escalation of a card
// stopped at the month cap or at its project's, DayCapReached the day
// cap's.
const (
	monthCapReached   = "the month cap is reached"
	projectCapReached = "the project's month cap is reached"
	DayCapReached     = "the day cap is reached"
)

// monthCapResumes, projectCapResumes and dayCapResumes open the reason of a
// card the cap stopped, whose wait ends on its own (capWaitReason).
const (
	monthCapResumes   = monthCapReached + ": the card resumes on its own"
	projectCapResumes = projectCapReached + ": the card resumes on its own"
	dayCapResumes     = DayCapReached + ": the card resumes on its own"
)

// capOpenings is, by the refusal's decision, the opening of the reasons of
// a card stopped at the cap (waiting for a human, and resuming on its own),
// the kind of its case, its period, its name and the cap a human resets
// (policy.ResetCap).
var capOpenings = map[string]struct {
	waits, resumes string
	kind           CaseKind
	period, name   string
	cap            string
}{
	policy.RefusedDayCap:     {DayCapReached, dayCapResumes, CaseDayCap, "day", "day cap", policy.CapDay},
	policy.RefusedMonthCap:   {monthCapReached, monthCapResumes, CaseMonthCap, "month", "month cap", policy.CapMonth},
	policy.RefusedProjectCap: {projectCapReached, projectCapResumes, CaseProjectCap, "month", "project's month cap", policy.CapProject},
}

// capGateway says the gateway refused a session's call at the cap
// decision; it opens the second line of the reason.
func capGateway(decision string) string {
	return "the gateway refused this task's spend (" + decision + ")"
}

// capFloor says the attempt's floor refused the attempt at the cap
// decision before it started; it opens the second line of the reason.
func capFloor(decision string) string {
	return "the attempt's floor refused the attempt before it started (" + decision + ")"
}

// capStop is the stop of a card the cap of decision stopped with reason and
// only a human ends.
func capStop(decision, reason string) Stop {
	return Stop{Reason: reason, Kind: capKind(decision)}
}

// FactCapResumes is the fact of a case whose stop waits on a cap that
// resumes on its own: the cap's decision.
const FactCapResumes = "cap_resumes"

// capWaitStop is the stop of a card a cap of decision stopped, whose wait
// ends on its own when the cap's period turns (CapWaitReason).
func capWaitStop(decision, reason string) Stop {
	return Stop{Reason: reason, Kind: capKind(decision), Facts: map[string]any{FactCapResumes: decision}}
}

// capKind is the kind of the case of a card the cap of decision stopped,
// other for a decision no cap names.
func capKind(decision string) CaseKind {
	return cmp.Or(capOpenings[decision].kind, CaseOther)
}

// capRefused is the escalation reason of a session the gateway refused at
// a month cap, which waits for a human: the reason of a run from before
// the cap resumes on its own.
func capRefused(r policy.Refusal) string {
	return capOpenings[r.Decision].waits + ": " + capGateway(r.Decision) + ": " + r.Reason
}

// CapRefusal is the gateway's refusal of a model call of a task's session
// at the day's, the month's or the project's cap, when its audit row was
// written, and whether the gateway allowed a model call of the session's
// agent before.
type CapRefusal struct {
	policy.Refusal
	At      time.Time
	Allowed bool `json:",omitempty"`
}

// dayTurn is when the UTC day of at ends: the day cap counts the ledger's
// UTC day (budget.day_eur), so it resets then.
func dayTurn(at time.Time) time.Time {
	y, m, d := at.UTC().Date()
	return time.Date(y, m, d+1, 0, 0, 0, 0, time.UTC)
}

// monthTurn is when the UTC month of at ends: the month and the project
// caps count the ledger's UTC month (policy.MonthSpentSQL).
func monthTurn(at time.Time) time.Time {
	y, m, _ := at.UTC().Date()
	return time.Date(y, m+1, 1, 0, 0, 0, 0, time.UTC)
}

// CapTurn is when the cap decision refused resets on its own after at.
func CapTurn(decision string, at time.Time) time.Time {
	if decision == policy.RefusedDayCap {
		return dayTurn(at)
	}
	return monthTurn(at)
}

// projectFile matches the path of a project's file in the factory's
// configuration, as a state names it: a project's name holds lower-case
// letters, digits and hyphens.
var projectFile = regexp.MustCompile(`projects/[a-z0-9-]+\.yaml`)

// capWaitReason is the reason of a card by (capGateway, capFloor) refused
// at the cap decision, which resets at until: its first line is the card's
// question row (escalationQuestion), with the actions; the second names by
// and its state.
func CapWaitReason(decision, by, state string, until time.Time) string {
	var count, cap, file string
	switch decision {
	case policy.RefusedDayCap:
		count, cap, file = "the day's count", "the day cap", "policy.yaml"
	case policy.RefusedMonthCap:
		count, cap, file = "the month's count", "the month cap", "policy.yaml"
	default:
		// the project's words are short: the question row with the file
		// stays within 300 characters
		count, cap, file = "its count", "it", cmp.Or(projectFile.FindString(state), "the project's file")
	}
	o := capOpenings[decision]
	return fmt.Sprintf("%s once a session fits under the cap, at the latest when the UTC %s turns at %s. "+
		"Reset %s in the console's status panel, or raise %s in %s, to resume it sooner, or close the card.\n%s: %s", o.resumes, o.period, kernel.Moment{At: until, Layout: kernel.LayoutRFC3339}.Words(), count, cap, file, by, state)
}

// capWaitOf is the wait on a cap the task's last ask holds (askAnchorsOf,
// newest last): the words of the ask's case, a stop that waits on a cap
// which resumes on its own (capWaitStop), the turn of the cap's period and
// the cap's decision; none when it asks otherwise.
func capWaitOf(asks []AskAnchor, cases []Case) (reason string, until time.Time, decision string) {
	if len(asks) == 0 {
		return "", time.Time{}, ""
	}
	last := asks[len(asks)-1]
	i := slices.IndexFunc(cases, func(c Case) bool { return c.ID == last.CaseID })
	if i < 0 {
		return "", time.Time{}, ""
	}
	c := cases[i]
	if d := factString(c, FactCapResumes); d != "" {
		return askBody(c), CapTurn(d, last.Asked), d
	}
	return "", time.Time{}, ""
}

// MonthSpend is the UTC calendar month's variable spend: Month as
// YYYY-MM, EUR booked in the ledger since the month's newest reset (Reset,
// nil without one) and AllEUR in the whole month, and Refusal the reason
// of the newest refused_month_cap of a model call since, made at RefusedAt
// ("" for none): the gateway's headroom, or LiteLLM's proxy-wide budget.
type MonthSpend struct {
	Month     string
	EUR       float64
	AllEUR    float64
	Refusal   string
	RefusedAt time.Time
	Reset     *policy.CapReset
}

// whole is the month's whole spend: EUR, the count, unless a reset
// started it.
func (m MonthSpend) whole() float64 {
	if m.Reset == nil {
		return m.EUR
	}
	return m.AllEUR
}

// MonthBook is what the month alarm reads and keeps.
type MonthBook interface {
	CreateTask(ctx context.Context, t kernel.Task) error
	CreateHumanCard(ctx context.Context, t kernel.Task, ask HumanAsk) (kernel.Task, bool, error)
	TaskByIssue(ctx context.Context, repository string, issueNumber int64) (kernel.Task, bool, error)
	InsertIntakeEvent(ctx context.Context, e IntakeEvent) (int64, error)
	MonthSpend(ctx context.Context, at time.Time) (MonthSpend, error)
	ModelAnsweredSince(ctx context.Context, alias string, since time.Time) (time.Time, error)
	InsertAlert(ctx context.Context, a Alert) (int64, error)
	AlertByFingerprint(ctx context.Context, kind, fingerprint string) (Alert, bool, error)
	SetAlertTask(ctx context.Context, id int64, taskID string, detail map[string]any) error
	// AlertByTask is the newest alert of kind linked to task taskID.
	AlertByTask(ctx context.Context, kind, taskID string) (Alert, bool, error)
	ListTasksByStatus(ctx context.Context, status string) ([]kernel.Task, error)
	TransitionTask(ctx context.Context, id string, from []string, to string) error
	IntakeEvents(ctx context.Context, taskID string) ([]IntakeEvent, error)
	ConfirmFactoryClose(ctx context.Context, taskID string, issue int64) error
	projectLookup
	taskReader
}

// MonthAlarm raises the month's spend against budget.month_eur (item 64 a):
// an alert at 50 and at 80 percent once per UTC month, and at the cap an
// alert and a human-lane issue on the configuration repository that names
// the spend and links the month_eur line, once per cap in force. It closes
// the cap's issue when a raise lifts the cap above the spend, or the month
// ends.
type MonthAlarm struct {
	Store   MonthBook
	Forgejo *forge.Forgejo
	// Repo holds the tree in directory Dir, read through Config.
	Repo    kernel.Repo
	Dir     string
	Config  *ForgejoConfig
	Current func() policy.Version
	// Timeline records the card's card_created; nil records none.
	Timeline *Timeline
	// Metrics counts the outcome of the cards the alarm closes; nil counts none.
	Metrics *telemetry.Metrics
	// Scrub masks credentials in the refusal the card and the alert show; nil
	// masks the generic shapes only.
	Scrub *redact.Scrubber
}

// Loop checks every interval until ctx ends.
func (a *MonthAlarm) Loop(ctx context.Context, every time.Duration) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if err := a.Check(ctx); err != nil {
				log.Printf("month cap: %v", err)
			}
		}
	}
}

// Check raises every threshold the month has passed and has no alert for;
// the cap counts as reached at a model call it refused too, since a call is
// refused before the ledger meets the cap, but only a call refused once the
// gateway enforced the version in force (gateway.PolicyTTL after it
// activated). A cap of 0 stops all spend by design and raises nothing.
func (a *MonthAlarm) Check(ctx context.Context) error {
	v, now := a.Current(), time.Now()
	limit := v.Document.Budget.MonthEUR
	m, err := a.Store.MonthSpend(ctx, now)
	if err != nil {
		return err
	}
	m.Refusal = a.Scrub.String(m.Refusal)
	closeErr := a.closeLifted(ctx, v, m, limit, now)
	if limit <= 0 {
		return closeErr
	}
	refused := m.Refusal != "" && !m.RefusedAt.Before(v.ActivatedAt.Add(gateway.PolicyTTL))
	for _, pct := range []int{50, 80, 100} {
		if m.EUR < limit*float64(pct)/100 && !(pct == 100 && refused) {
			continue
		}
		fp := m.Month + "/" + strconv.Itoa(pct)
		if pct == 100 {
			fp += "/" + strconv.FormatFloat(limit, 'f', -1, 64)
		}
		fp += resetMark(m.Reset)
		row, ok, err := a.Store.AlertByFingerprint(ctx, AlertMonthCap, fp)
		if err != nil {
			return errors.Join(err, closeErr)
		}
		if !ok {
			detail := map[string]any{"month": m.Month, "spent_eur": m.EUR, "cap_eur": limit, "refusal": m.Refusal, "policy_version": v.ID}
			if row.ID, err = a.Store.InsertAlert(ctx, Alert{Kind: AlertMonthCap, Source: strconv.Itoa(pct), Fingerprint: fp,
				Verdict: VerdictReal, ResolvedBy: "factoryd", Detail: detail}); err != nil {
				return errors.Join(err, closeErr)
			}
			log.Printf("month cap: %s spent %s EUR of %s EUR, %d percent alert", m.Month, textutil.EUR(m.EUR), textutil.EUR(limit), pct)
		}
		if pct == 100 && row.TaskID == "" && row.ID != 0 {
			if err := a.file(ctx, v, m, row.ID, now); err != nil {
				return errors.Join(err, closeErr)
			}
		}
	}
	return closeErr
}

// resetMark ends the fingerprint of an alert under month reset r: each
// count has its own alerts, and a hit after a reset files its own card,
// as one after a raise does. "" for none.
func resetMark(r *policy.CapReset) string {
	if r == nil {
		return ""
	}
	return "/reset-" + strconv.FormatInt(r.ID, 10)
}

// closeLifted closes every open cap card whose month has ended, and those of
// this month whose cap a raise lifted above the card's or whose alert came
// before the month's newest reset, unless LiteLLM's outer guard filed it:
// the guard counts the whole month, which no reset moves, so its card
// closes once a model call of any class answers after it. A card that
// fails to close does not stop the others; the failures are joined.
func (a *MonthAlarm) closeLifted(ctx context.Context, v policy.Version, m MonthSpend, limit float64, now time.Time) error {
	open, err := a.Store.ListTasksByStatus(ctx, "waiting-human")
	if err != nil {
		return err
	}
	var errs []error
	for _, t := range open {
		if t.Source != SourceMonthCap {
			continue
		}
		row, ok, err := a.Store.AlertByTask(ctx, AlertMonthCap, t.ID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !ok {
			continue
		}
		month, _ := row.Detail["month"].(string)
		capEUR, _ := row.Detail["cap_eur"].(float64)
		spent, _ := row.Detail["spent_eur"].(float64)
		refusal, _ := row.Detail["refusal"].(string)
		var msg string
		var said kernel.Moments
		switch {
		case month < m.Month:
			msg = fmt.Sprintf("The UTC month %s ended, so the cap card closes.", month)
		case month == m.Month && limit > capEUR:
			msg = fmt.Sprintf("The month cap is %s EUR in policy version %d, so the cap card closes.", textutil.EUR(limit), v.ID)
		case month == m.Month && m.Reset != nil && !strings.HasSuffix(row.Fingerprint, resetMark(m.Reset)) && !outerGuardRefused(refusal, spent, capEUR):
			msg = fmt.Sprintf("%s reset the month's count at %s, so the cap card closes.", m.Reset.Login, said.Say(m.Reset.At, resetLayout(m.Reset.At, now)))
		case month == m.Month && outerGuardRefused(refusal, spent, capEUR):
			at, err := a.Store.ModelAnsweredSince(ctx, "", t.CreatedAt)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if at.IsZero() {
				continue
			}
			msg = fmt.Sprintf("LiteLLM's outer guard lets model calls through again: one answered at %s, so the cap card closes.", said.Say(at, resetLayout(at, now)))
		default:
			continue
		}
		if err := a.Timeline.WithdrawAsk(ctx, t, msg, said); err != nil {
			errs = append(errs, err)
			continue
		}
		if err := closeIssueAsFactory(ctx, a.Store, a.Forgejo, t, msg); err != nil {
			errs = append(errs, err)
			continue
		}
		moved, err := closeRow(ctx, a.Store, t.ID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if moved {
			countOutcome(ctx, a.Metrics, a.Store, t, "done")
		}
		log.Printf("month cap: %s closed issue #%d of task %s", msg, t.IssueNumber, t.ID)
	}
	return errors.Join(errs...)
}

// file opens the cap's human-lane issue and links it to alert id.
func (a *MonthAlarm) file(ctx context.Context, v policy.Version, m MonthSpend, id int64, now time.Time) error {
	b, err := a.Config.File(ctx, v.Commit, policy.FilePolicy)
	if err != nil {
		return err
	}
	line := 0
	for i, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "month_eur:") {
			line = i + 1
		}
	}
	if line == 0 {
		return fmt.Errorf("%s at %s has no month_eur line", policy.FilePolicy, v.Commit)
	}
	limit := v.Document.Budget.MonthEUR
	link := fmt.Sprintf("%s/%s/src/commit/%s/%s/%s#L%d", a.Forgejo.PublicURL, a.Repo, v.Commit, a.Dir, policy.FilePolicy, line)
	if outerGuardRefused(m.Refusal, m.EUR, limit) {
		link = fmt.Sprintf("%s/%s/src/commit/%s/k8s/platform/litellm/helmrelease.yaml", a.Forgejo.PublicURL, a.Repo, v.Commit)
	}
	t := kernel.Task{ID: kernel.NewTaskID(), Kind: "human", RiskClass: "standard", SHA: v.Commit, Source: SourceMonthCap, Author: a.Forgejo.BotUser}
	t, number, err := fileHumanTask(ctx, a.Store, a.Forgejo, a.Timeline, a.Repo, MonthCapCardQuestion(limit, m, link, now), nil, t, "")
	if err != nil {
		return err
	}
	return a.Store.SetAlertTask(ctx, id, t.ID, map[string]any{"issue": number})
}

// fileHumanTask files human task t on repo from question q through
// FileHumanCard, the ask its title, labelled human and labels, asked by
// t's source. number is the issue's, filed or taken on (FileHumanCard), 0
// for a card that waits for its face. The card records card_created and
// its ask on tl, decider its poke's decider line ("" for none).
func fileHumanTask(ctx context.Context, store humanCardStore, forgejo *forge.Forgejo, tl *Timeline, repo kernel.Repo, q HumanQuestion, labels []string, t kernel.Task, decider string) (kernel.Task, int64, error) {
	b := HumanCardText(q, "", false)
	t.Objective = IssueObjective(b.Title, b.Body)
	ask := HumanAsk{Q: q, By: t.Source, Asker: t.Source, Via: ViaFactoryd, Decider: decider}
	t, ref, err := FileHumanCard(ctx, store, forgejo, repo, b, append([]string{"human"}, labels...), t, ask)
	if err != nil {
		return kernel.Task{}, 0, err
	}
	tl.recordEvent(ctx, t.ID, EventCardCreated, map[string]any{"by": cmp.Or(t.Author, forgejo.BotUser), "issue": ref.Number, "budget_eur": t.BudgetEUR})
	return t, ref.Number, nil
}

// CapWaits wakes the cards waiting on a cap when a policy version loads
// or a human resets a cap's count.
type CapWaits struct {
	Store interface {
		OpenCasesOfKinds(ctx context.Context, kinds ...CaseKind) ([]Case, error)
	}
	// Signal delivers the policy_loaded signal to a task's workflow.
	Signal func(ctx context.Context, taskID string) error
}

// Wake signals every card that has not ended and holds a live cap wait's
// case, whichever rung holds the case, once, for why, what it runs for, which its log line
// opens with. It signals them all even when one fails, and returns the
// failures.
func (c *CapWaits) Wake(ctx context.Context, why string) error {
	cases, err := c.Store.OpenCasesOfKinds(ctx, slices.Collect(maps.Values(capWaitKinds))...)
	if err != nil {
		return fmt.Errorf("list the cap waits: %w", err)
	}
	var errs []error
	woken := 0
	seen := map[string]bool{}
	for _, cs := range cases {
		if seen[cs.TaskID] {
			continue
		}
		seen[cs.TaskID] = true
		if err := c.Signal(ctx, cs.TaskID); err != nil {
			errs = append(errs, fmt.Errorf("task %s: %w", cs.TaskID, err))
			continue
		}
		woken++
	}
	log.Printf("%s, %d cap waits woken", why, woken)
	return errors.Join(errs...)
}

// outerGuardRefused reports whether refusal is LiteLLM's outer guard firing
// while the ledger eur is below the cap limit.
func outerGuardRefused(refusal string, eur, limit float64) bool {
	return strings.HasPrefix(refusal, gateway.ProxyBudgetRefusal) && eur < limit
}
