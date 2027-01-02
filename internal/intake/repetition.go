package intake

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// RepetitionPass files one analysis card for each rule whose firings of the
// last alerts.RepeatWindow pass the bound (alerts.Repeat.Passes), an event's
// for each of its causes by itself. A rule has one open at most: another cause
// of it that passes meanwhile stands on that card by name, and a later firing
// with its count alone. Once a card ended, its cause's firings count from that
// end; where a human's answer closed it, with no change, the next card waits for
// twice the count that filed it.
func (in *AlertIntake) RepetitionPass(ctx context.Context, now time.Time) error {
	in.mu.Lock()
	defer in.mu.Unlock()
	firings, err := in.Store.FiringsSince(ctx, now.Add(-alerts.RepeatWindow))
	if err != nil {
		return err
	}
	type group struct{ repository, rule, cause string }
	of := map[group][]alerts.Firing{}
	var order []group
	for _, f := range firings {
		g := group{f.Repository, f.Rule, f.Cause}
		if of[g] == nil {
			order = append(order, g)
		}
		of[g] = append(of[g], f)
	}
	var errs []error
	for _, g := range order {
		if err := in.repeated(ctx, of[g], now); err != nil {
			errs = append(errs, fmt.Errorf("the repetition of the alert %q on %s: %w", g.rule, g.repository, err))
		}
	}
	return errors.Join(errs...)
}

// repeated is RepetitionPass on firings, those of one rule, or of one cause of
// an event's rule.
func (in *AlertIntake) repeated(ctx context.Context, firings []alerts.Firing, now time.Time) error {
	newest := firings[len(firings)-1]
	from, seen, lives := now.Add(-alerts.RepeatWindow), alerts.Repeat{}, false
	last, err := in.Store.RuleAnalysis(ctx, newest.Repository, newest.Rule, newest.Cause)
	if err != nil {
		return err
	}
	if last.Status == "closed" {
		if lives, err = in.answeredByHuman(ctx, last); err != nil {
			return err
		}
	}
	switch {
	case last.ID == "":
	case !kernel.Final(last.Status):
		count := alerts.CountRepeat(firings, from, now)
		if newest.Event || last.Kind != "human" {
			return nil
		}
		return in.recount(ctx, last, newest.Rule, count)
	case lives:
		then, err := in.Store.FiringsSince(ctx, last.CreatedAt.Add(-alerts.RepeatWindow))
		if err != nil {
			return err
		}
		then = slices.DeleteFunc(then, func(f alerts.Firing) bool {
			return f.Repository != newest.Repository || f.Rule != newest.Rule || f.Cause != newest.Cause
		})
		seen = alerts.CountRepeat(then, last.CreatedAt.Add(-alerts.RepeatWindow), last.CreatedAt)
	case last.FinishedAt != nil && last.FinishedAt.After(from):
		from = *last.FinishedAt
	}
	count := alerts.CountRepeat(firings, from, now)
	if !count.Passes(seen) {
		return nil
	}
	if newest.Cause != "" {
		open, err := in.Store.RuleAnalysis(ctx, newest.Repository, newest.Rule, "")
		if err != nil {
			return err
		}
		if open.ID != "" && !kernel.Final(open.Status) {
			if open.IssueNumber != 0 {
				// the comment first: a failed one leaves the cause for the next pass
				if err := in.comment(ctx, open, fmt.Sprintf("The alert \u201c%s\u201d also fired in %s in 7 days for this cause: %s.", newest.Rule,
					textutil.Plural(count.Episodes, "episode", "episodes"), causeName(newest.Cause)), fmt.Sprintf("cause %x", sha256.Sum256([]byte(newest.Cause)))); err != nil {
					return err
				}
			}
			return in.Store.SetFiringAnalysis(ctx, newest.ID, open.ID)
		}
	}
	return in.fileAnalysis(ctx, newest, count, now)
}

// recount writes count on open human analysis card t of rule.
func (in *AlertIntake) recount(ctx context.Context, t kernel.Task, rule string, count alerts.Repeat) error {
	c, err := in.Store.NewestAskCase(ctx, t.ID)
	if err != nil || c.ID == 0 {
		return err
	}
	q := AnalysisQuestion(rule, count, "")
	// the card that this rule's analysis joined tells its own story
	if cases.FactString(c, factoryd.AnalysisFact) != textutil.OneLine(rule) || cases.FactString(c, "happened") == q.Happened {
		return nil
	}
	p, ok, err := in.Store.ProjectByRepository(ctx, t.Repository)
	if err != nil || !ok {
		return err
	}
	return in.alertOnCard(ctx, t, p, q)
}

// AnalysisQuestion is the human card of a rule that count says keeps firing;
// body is its text.
func AnalysisQuestion(rule string, count alerts.Repeat, body string) cases.HumanQuestion {
	return cases.HumanQuestion{Ask: "Find out why the alert \u201c" + rule + "\u201d keeps firing",
		Why:      "It fires often or for a long time, so its cause is still there.",
		Info:     body,
		Happened: fmt.Sprintf("It fired in %s in 7 days, %s in total.", textutil.Plural(count.Episodes, "episode", "episodes"), textutil.Plural(count.Minutes, "minute", "minutes")),
		Choices:  cases.Choices(cases.KeyPark)}
}

// fileAnalysis files the analysis card of firing f's rule, which passed the
// bound with count: an agent's where the project runs agents, else a human
// card that the project agent judges first.
func (in *AlertIntake) fileAnalysis(ctx context.Context, f alerts.Firing, count alerts.Repeat, now time.Time) error {
	p, ok, err := in.Store.ProjectByRepository(ctx, f.Repository)
	if err != nil || !ok || !p.Active() {
		return err
	}
	cards, err := in.Store.RuleCards(ctx, f.Repository, f.Rule, now.Add(-alerts.RepeatWindow))
	if err != nil {
		return err
	}
	repo := p.Repo()
	sha, err := in.Forgejo.DefaultBranchHeadSHA(ctx, repo.Owner, repo.Name, "")
	if err != nil {
		return fmt.Errorf("base sha: %w", err)
	}
	body := analysisFacts(f, count, cards)
	if f.Cause != "" {
		body += "\n\nThe cause that fired: " + causeName(f.Cause) + "."
	}
	q := AnalysisQuestion(f.Rule, count, body)
	id, err := factoryd.FilingID(ctx, in.Store, "alert analysis", f.Repository, f.Rule)
	if err != nil {
		return err
	}
	t := kernel.Task{ID: id, RiskClass: "standard", BudgetEUR: policy.CardBudget(in.Budget(), p.Budget, policy.TrackDirect, 0),
		SHA: sha, ReproBase: sha, Source: kernel.SourceAlert, Author: in.Forgejo.BotUser}
	// the firing names the card first: a name with no card counts as none, so a
	// failure on either side files one card
	if err := in.Store.SetFiringAnalysis(ctx, f.ID, t.ID); err != nil {
		return err
	}
	if p.Agents == policy.AgentsNone {
		t, err = factoryd.EscalateToHumanWith(ctx, in.Store, in.Forgejo, repo, q, "factoryd", t, map[string]any{factoryd.AnalysisFact: textutil.OneLine(f.Rule)}, "bug")
	} else {
		b := brief.Text{Title: q.Ask, Why: q.Why, Body: body + "\n\n" + factoryd.AnalysisTask,
			Summary: "The agent finds the cause in the cluster and makes the change that removes it. Where no change in a repository can, it asks a human one question."}
		t, _, err = factoryd.FileAgentTask(ctx, in.Store, in.Forgejo, in.Workflows, in.Timeline, p, b, []string{"bug"}, t)
	}
	if err != nil {
		return err
	}
	log.Printf("alert repetition: %q on %s: analysis card %s", f.Rule, f.Repository, cases.CardLogName(t))
	return nil
}

// causeName is an event's cause as a text names it: its object in its
// namespace, else its labels.
func causeName(cause string) string {
	var l map[string]string
	_ = json.Unmarshal([]byte(cause), &l) // firingOf wrote it
	if name := l["k8s.object.name"]; name != "" {
		return fmt.Sprintf("`%s` in `%s`", textutil.OneLine(name), textutil.OneLine(namespaceOf(l)))
	}
	var parts []string
	for _, k := range slices.Sorted(maps.Keys(l)) {
		parts = append(parts, textutil.OneLine(k)+"="+textutil.OneLine(l[k]))
	}
	return strings.Join(parts, " ")
}

// analysisSpans and analysisCards bound the firings and the cards that an
// analysis card's text lists, the newest.
const (
	analysisSpans = 20
	analysisCards = 20
)

// analysisFacts are the facts that every analysis card starts with.
func analysisFacts(f alerts.Firing, count alerts.Repeat, cards []string) string {
	const at = "2006-01-02 15:04"
	var times []string
	for _, s := range count.Spans[max(0, len(count.Spans)-analysisSpans):] {
		span := s.From.UTC().Format(at)
		if s.To.Sub(s.From) >= time.Minute {
			span += " to " + s.To.UTC().Format("15:04")
			if s.To.UTC().Format(time.DateOnly) != s.From.UTC().Format(time.DateOnly) {
				span = s.From.UTC().Format(at) + " to " + s.To.UTC().Format(at)
			}
		}
		times = append(times, span+" UTC")
	}
	earlier := "none"
	if len(cards) > 0 {
		earlier = strings.Join(cards[max(0, len(cards)-analysisCards):], ", ")
	}
	total := ", " + textutil.Plural(count.Minutes, "minute", "minutes") + " in total"
	if f.Event {
		total = "" // an event lasts no time
	}
	return fmt.Sprintf("The alert \"%s\" fired in %s in 7 days%s. An episode is one firing, or several less than an hour apart. The firings: %s. Cards that this alert got in these 7 days: %s.",
		f.Rule, textutil.Plural(count.Episodes, "episode", "episodes"), total, strings.Join(times, ", "), earlier)
}
