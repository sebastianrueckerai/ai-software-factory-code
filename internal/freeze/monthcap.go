package freeze

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/telemetry"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// MonthBook is what the month alarm reads and keeps.
type MonthBook interface {
	CreateTask(ctx context.Context, t kernel.Task) error
	CreateHumanCard(ctx context.Context, t kernel.Task, ask cases.HumanAsk) (kernel.Task, bool, error)
	InsertIntakeEvent(ctx context.Context, e kernel.IntakeEvent) (int64, error)
	MonthSpend(ctx context.Context, at time.Time) (factoryd.MonthSpend, error)
	ModelAnsweredSince(ctx context.Context, alias string, since time.Time) (time.Time, error)
	InsertAlert(ctx context.Context, a alerts.Alert) (int64, error)
	AlertByFingerprint(ctx context.Context, kind, fingerprint string) (alerts.Alert, bool, error)
	SetAlertTask(ctx context.Context, id int64, taskID string, detail map[string]any) error
	// AlertByTask is the newest alert of kind linked to task taskID.
	AlertByTask(ctx context.Context, kind, taskID string) (alerts.Alert, bool, error)
	ListTasksByStatus(ctx context.Context, status string) ([]kernel.Task, error)
	TransitionTask(ctx context.Context, id string, from []string, to string) error
	IntakeEvents(ctx context.Context, taskID string) ([]kernel.IntakeEvent, error)
	ConfirmFactoryClose(ctx context.Context, taskID string, issue int64) error
	factoryd.ProjectLookup
	factoryd.TaskReader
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
	Config  *forge.ConfigTree
	Current func() policy.Version
	// Timeline records the card's card_created; nil records none.
	Timeline *factoryd.Timeline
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
		row, ok, err := a.Store.AlertByFingerprint(ctx, alerts.AlertMonthCap, fp)
		if err != nil {
			return errors.Join(err, closeErr)
		}
		if !ok {
			detail := map[string]any{"month": m.Month, "spent_eur": m.EUR, "cap_eur": limit, "refusal": m.Refusal, "policy_version": v.ID}
			if row.ID, err = a.Store.InsertAlert(ctx, alerts.Alert{Kind: alerts.AlertMonthCap, Source: strconv.Itoa(pct), Fingerprint: fp,
				Verdict: alerts.VerdictReal, ResolvedBy: "factoryd", Detail: detail}); err != nil {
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
func (a *MonthAlarm) closeLifted(ctx context.Context, v policy.Version, m factoryd.MonthSpend, limit float64, now time.Time) error {
	open, err := a.Store.ListTasksByStatus(ctx, "waiting-human")
	if err != nil {
		return err
	}
	var errs []error
	for _, t := range open {
		if t.Source != kernel.SourceMonthCap {
			continue
		}
		row, ok, err := a.Store.AlertByTask(ctx, alerts.AlertMonthCap, t.ID)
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
		case month == m.Month && m.Reset != nil && !strings.HasSuffix(row.Fingerprint, resetMark(m.Reset)) && !factoryd.OuterGuardRefused(refusal, spent, capEUR):
			msg = fmt.Sprintf("%s reset the month's count at %s, so the cap card closes.", m.Reset.Login, said.Say(m.Reset.At, carddigest.ResetLayout(m.Reset.At, now)))
		case month == m.Month && factoryd.OuterGuardRefused(refusal, spent, capEUR):
			at, err := a.Store.ModelAnsweredSince(ctx, "", t.CreatedAt)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if at.IsZero() {
				continue
			}
			msg = fmt.Sprintf("LiteLLM's outer guard lets model calls through again: one answered at %s, so the cap card closes.", said.Say(at, carddigest.ResetLayout(at, now)))
		default:
			continue
		}
		if err := a.Timeline.WithdrawAsk(ctx, t, msg, said); err != nil {
			errs = append(errs, err)
			continue
		}
		if err := factoryd.CloseIssueAsFactory(ctx, a.Store, a.Forgejo, t, msg); err != nil {
			errs = append(errs, err)
			continue
		}
		moved, err := closeRow(ctx, a.Store, t.ID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if moved {
			factoryd.CountOutcome(ctx, a.Metrics, a.Store, t, "done")
		}
		log.Printf("month cap: %s closed issue #%d of task %s", msg, t.IssueNumber, t.ID)
	}
	return errors.Join(errs...)
}

// file opens the cap's human-lane issue and links it to alert id.
func (a *MonthAlarm) file(ctx context.Context, v policy.Version, m factoryd.MonthSpend, id int64, now time.Time) error {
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
	if factoryd.OuterGuardRefused(m.Refusal, m.EUR, limit) {
		link = fmt.Sprintf("%s/%s/src/commit/%s/k8s/platform/litellm/helmrelease.yaml", a.Forgejo.PublicURL, a.Repo, v.Commit)
	}
	card, err := factoryd.FilingID(ctx, a.Store, "month cap", strconv.FormatInt(id, 10))
	if err != nil {
		return err
	}
	t := kernel.Task{ID: card, Kind: "human", RiskClass: "standard", SHA: v.Commit, Source: kernel.SourceMonthCap, Author: a.Forgejo.BotUser}
	t, number, err := factoryd.FileHumanTask(ctx, a.Store, a.Forgejo, a.Timeline, a.Repo, factoryd.MonthCapCardQuestion(limit, m, link, now), nil, t, "")
	if err != nil {
		return err
	}
	return a.Store.SetAlertTask(ctx, id, t.ID, map[string]any{"issue": number})
}

// CapWaits wakes the cards waiting on a cap when a policy version loads
// or a human resets a cap's count.
type CapWaits struct {
	Store interface {
		OpenCasesOfKinds(ctx context.Context, kinds ...casekinds.CaseKind) ([]cases.Case, error)
	}
	// Signal delivers the policy_loaded signal to a task's workflow.
	Signal func(ctx context.Context, taskID string) error
}

// Wake signals every card that has not ended and holds a live cap wait's
// case, whichever rung holds the case, once, for why, what it runs for, which its log line
// opens with. It signals them all even when one fails, and returns the
// failures.
func (c *CapWaits) Wake(ctx context.Context, why string) error {
	waits, err := c.Store.OpenCasesOfKinds(ctx, slices.Collect(maps.Values(cases.CapWaitKinds))...)
	if err != nil {
		return fmt.Errorf("list the cap waits: %w", err)
	}
	var errs []error
	woken := 0
	seen := map[string]bool{}
	for _, cs := range waits {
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

// closeRow moves human card id's row from waiting-human to done and
// reports whether this call moved it; a row no longer waiting is closed
// already. After CloseIssueAsFactory the webhook of that close,
// factoryd's own, ends the human card too (finishHumanTask) and may come
// first, its outcome counted there.
func closeRow(ctx context.Context, store interface {
	TransitionTask(ctx context.Context, id string, from []string, to string) error
}, id string) (bool, error) {
	err := store.TransitionTask(ctx, id, []string{"waiting-human"}, "done")
	if errors.Is(err, kernel.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}
