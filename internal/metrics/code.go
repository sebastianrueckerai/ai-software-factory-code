package metrics

import (
	"context"
	"slices"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
)

// Code is the numbers of the project's history of changes and of its
// cards; a project with no stored change leaves it empty.
type Code struct {
	Has           bool               `json:"has"`
	Churn         []codehealth.Entry `json:"churn"`
	Hotspots      []codehealth.Entry `json:"hotspots"`
	Together      []codehealth.Pair  `json:"together"`
	AlertsReverts []codehealth.Entry `json:"alerts_reverts"`
	// DefectsPer100 is alerts fixed plus reverts per 100 merged cards.
	DefectsPer100 Figure             `json:"defects_per_100"`
	CostByDir     []codehealth.Entry `json:"cost_by_dir"`
	CostMedian    Figure             `json:"cost_median"`
	FailedByDir   []codehealth.Entry `json:"failed_by_dir"`
	FailedPerCard Figure             `json:"failed_per_card"`
	// Refusals are the structure rules refused in the window, the rule that
	// hit most cards first.
	Refusals []codehealth.RuleCount `json:"refusals"`
	Growth   Figure                 `json:"growth"`
	// Numbers are the project-wide rows of the newest measurement; Prev is
	// the last value 28 days before the window's end, Weeks the last value
	// at the end of each of the seven weeks.
	Numbers []codehealth.Series `json:"numbers"`
}

// Hide is the section as the page shows it with the names hidden, and the
// set of those names for the rows the factory computes: churn, hotspots,
// together, alerts_reverts, alerts_reverts_by_dir, cost, cost_by_dir,
// failed_checks, failed_checks_by_dir, refusals and growth. A measured
// number of a hidden name is gone from the section. What is stored does not
// change.
func (c Code) Hide(names []string) (Code, map[string]bool) {
	hidden := make(map[string]bool, len(names))
	for _, n := range names {
		hidden[n] = true
	}
	c.Numbers = slices.DeleteFunc(slices.Clone(c.Numbers), func(n codehealth.Series) bool { return hidden[n.Metric] })
	return c, hidden
}

// metricCode reads the seven numbers over the window and the measured ones. Each project value
// is read for the window, the window before it and the seven weeks; growth
// is a per-week figure, the last week against the one before.
func metricCode(ctx context.Context, db *codehealth.Store, repo string, w metricWindow) (Code, error) {
	var c Code
	var err error
	if c.Has, err = db.HasChanges(ctx, repo); err != nil || !c.Has {
		return c, err
	}
	if c.Churn, err = db.Churn(ctx, repo, w.From, w.To); err != nil {
		return c, err
	}
	if c.Hotspots, err = db.Hotspots(ctx, repo, w.From, w.To); err != nil {
		return c, err
	}
	if c.Together, err = db.Together(ctx, repo, w.From, w.To); err != nil {
		return c, err
	}
	if c.AlertsReverts, err = db.AlertsReverts(ctx, repo, w.From, w.To); err != nil {
		return c, err
	}
	if c.CostByDir, err = db.CostByDir(ctx, repo, w.From, w.To); err != nil {
		return c, err
	}
	if c.FailedByDir, err = db.FailedChecksByDir(ctx, repo, w.From, w.To); err != nil {
		return c, err
	}
	if c.Refusals, err = db.RefusalsByRule(ctx, repo, w.From, w.To); err != nil {
		return c, err
	}
	var ends [7]time.Time
	for k := range ends {
		ends[k] = w.SparkFrom.AddDate(0, 0, 7*(k+1))
	}
	if c.Numbers, err = db.Numbers(ctx, repo, ends); err != nil {
		return c, err
	}
	for i := range c.Numbers {
		c.Numbers[i].Prev = c.Numbers[i].Weeks[2]
	}
	// spans: the window, the one before it, then the seven weeks
	spans := [][2]time.Time{{w.From, w.To}, {w.PrevFrom, w.PrevTo}}
	for k := range 7 {
		from := w.SparkFrom.AddDate(0, 0, 7*k)
		spans = append(spans, [2]time.Time{from, from.AddDate(0, 0, 7)})
	}
	totals := make([]codehealth.Totals, len(spans))
	for i, s := range spans {
		if totals[i], err = db.Totals(ctx, repo, s[0], s[1]); err != nil {
			return c, err
		}
		if i >= 2 {
			if c.Growth.Weeks[i-2], err = db.Growth(ctx, repo, s[0], s[1]); err != nil {
				return c, err
			}
		}
	}
	figure := func(read func(codehealth.Totals) (float64, bool)) Figure {
		var f Figure
		f.Value, f.Has = read(totals[0])
		f.Prev, f.PrevHas = read(totals[1])
		for k := range f.Weeks {
			f.Weeks[k], _ = read(totals[2+k])
		}
		return f
	}
	perCard := func(n func(codehealth.Totals) int, scale float64) func(codehealth.Totals) (float64, bool) {
		return func(t codehealth.Totals) (float64, bool) {
			v, ok := metricRatio(float64(n(t)), float64(t.Cards))
			return v * scale, ok
		}
	}
	c.DefectsPer100 = figure(perCard(func(t codehealth.Totals) int { return t.Defects }, 100))
	c.FailedPerCard = figure(perCard(func(t codehealth.Totals) int { return t.Failed }, 1))
	c.CostMedian = figure(func(t codehealth.Totals) (float64, bool) { return t.MedianCost, t.HasCost })
	c.Growth.Has, c.Growth.PrevHas = true, true
	c.Growth.Value, c.Growth.Prev = c.Growth.Weeks[6], c.Growth.Weeks[5]
	return c, nil
}
