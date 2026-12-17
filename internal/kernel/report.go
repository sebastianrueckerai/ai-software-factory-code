package kernel

import "slices"

var ReportSources = []string{SourceScreening, SourceSizing, SourceProver}

// IsReport tells a report task by its source: a plan's cards
// have a parent too and are no report. The report flow, the analytics
// and the runner's RunState ask it; it folds Source alone, no row read.
// A report task is a step of its parent's life: the board shows it on
// its parent, never as a card.
func IsReport(t Task) bool { return slices.Contains(ReportSources, t.Source) }
