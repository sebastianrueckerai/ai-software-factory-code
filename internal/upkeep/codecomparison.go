package upkeep

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/messenger"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// reviewCard is the card a comparison filed, as the run records it.
type reviewCard struct {
	id    string
	issue int64
	name  string
	poke  string
}

// reviewComparison is the comparison stage of run rr: the examined numbers
// at the run's due time against their base (codehealth.Compare). While the
// routine's review card is open it files nothing. When a number is clearly
// worse it files one card, for a human or, with cleanup start, for an
// agent, and stores the values it examined as the base of the next
// comparison. On a repository with no stored review it adds what the rule
// would have filed in the past 52 weeks. It returns the report's lines and
// the card it filed, if any.
func (r *Jobs) reviewComparison(ctx context.Context, rr *routineRun) ([]string, *reviewCard, error) {
	if r.Health == nil {
		return nil, nil, activityio.TerminalError("project %s: the code-review pass runs over the code-health store, and this factoryd has none", rr.p.Name)
	}
	if _, card, open, err := r.Routines.OpenRoutineRun(ctx, rr.in.Project, rr.in.Routine, rr.run.Run); err != nil {
		return nil, nil, err
	} else if open {
		return []string{fmt.Sprintf("comparison: held, the review card %s is open", cases.ShownName(card))}, nil, nil
	}
	repo, now := rr.p.Repository, rr.in.Due
	factor := codehealth.DefaultFactor
	if rr.rt.Factor != nil {
		factor = *rr.rt.Factor
	}
	nums, failed, err := r.Health.Examined(ctx, repo, rr.rt.Starts)
	if err != nil {
		return nil, nil, err
	}
	last, reviewed, err := r.Health.LastReview(ctx, repo)
	if err != nil {
		return nil, nil, err
	}
	verdicts := codehealth.Compare(nums, now, factor, codehealth.Stored(last.Numbers))
	var examined, short int
	var worse []codehealth.Verdict
	for _, v := range verdicts {
		if v.HasBase {
			examined++
		}
		if v.Short() {
			short++
		}
		if v.Worse {
			worse = append(worse, v)
		}
	}
	var past []string
	if !reviewed && examined > 0 {
		for _, p := range codehealth.Replay(nums, now, factor) {
			past = append(past, p.UTC().Format("2006-01-02"))
		}
	}
	if err := failed(); err != nil {
		return nil, nil, fmt.Errorf("project %s: the numbers of the comparison: %w", rr.p.Name, err)
	}
	var lines []string
	var card *reviewCard
	switch {
	case examined == 0:
		return []string{"comparison: no change"}, nil, nil
	case len(worse) == 0:
		lines = []string{fmt.Sprintf("comparison: no number is clearly worse (%d examined, %d with too little history)", examined, short)}
	default:
		var line string
		if card, line, err = r.fileReview(ctx, rr, worse, verdicts, last, reviewed); err != nil {
			return nil, nil, err
		}
		lines = []string{line}
	}
	if !reviewed {
		line := "in the stored past this rule would have filed " + textutil.Plural(len(past), "card", "cards")
		if len(past) > 0 {
			line += ": " + strings.Join(past, ", ")
		}
		lines = append(lines, line)
	}
	return lines, card, nil
}

// fileReview files the review card of the numbers that got worse of
// verdicts and stores verdicts as the review that the next comparison
// starts from. A number's places are read between its base (the last
// review's time when the base came from it, else a month back) and now.
func (r *Jobs) fileReview(ctx context.Context, rr *routineRun, worse, verdicts []codehealth.Verdict, last codehealth.Review, reviewed bool) (*reviewCard, string, error) {
	repo, now := rr.p.Repository, rr.in.Due
	where := map[string][]string{}
	var dirs []string
	for _, v := range worse {
		var ds []string
		var err error
		if slices.Contains([]string{codehealth.AlertsRevertsName, codehealth.CostName, codehealth.FailedChecksName}, v.Name) {
			ds, err = r.Health.Carriers(ctx, repo, v.Name, now)
		} else {
			base := now.Add(-codehealth.MonthBack)
			if reviewed && slices.ContainsFunc(last.Numbers, func(n codehealth.Verdict) bool { return n.Name == v.Name }) {
				base = last.At
			}
			ds, err = r.Health.Rises(ctx, repo, v.Name, v.Better, base, now)
		}
		if err != nil {
			return nil, "", err
		}
		where[v.Name] = ds
		for _, d := range ds {
			if !slices.Contains(dirs, d) {
				dirs = append(dirs, d)
			}
		}
	}
	facts, err := r.Health.DirFacts(ctx, repo, dirs, now)
	if err != nil {
		return nil, "", err
	}
	unused, err := r.Health.Unused(ctx, repo, dirs, now)
	if err != nil {
		return nil, "", err
	}
	title, body := codehealth.ReviewTitle(len(worse)), codehealth.ReviewBody(worse, where, facts, unused)
	var card reviewCard
	what := "review card"
	if rr.rt.ReviewCleanup() == policy.CleanupStart {
		b := RoutineCard(rr.rt, body)
		b.Title = title
		t, number, err := r.agentCard(ctx, rr, "comparison", b)
		if err != nil {
			return nil, "", err
		}
		card, what = reviewCard{t.ID, number, cases.ShownName(t), rr.told(fmt.Sprintf("%s Filed #%d %q.", messenger.NothingForYou, number, title))}, "cleanup card"
	} else {
		q := factoryd.RoutineQuestion(rr.rt, body, rr.provenance, rr.p.Agents != policy.AgentsNone)
		q.Ask = title
		t, number, err := r.humanCard(ctx, rr, q)
		if err != nil {
			return nil, "", err
		}
		card = reviewCard{id: t.ID, issue: number, name: cases.ShownName(t)}
	}
	if err := r.Health.AddReview(ctx, repo, codehealth.Review{At: now, TaskID: card.id, Numbers: verdicts}); err != nil {
		return nil, "", err
	}
	return &card, fmt.Sprintf("comparison: %s clearly worse, %s %s filed", textutil.Plural(len(worse), "number", "numbers"), what, card.name), nil
}
