package codehealth

import (
	"context"
	"fmt"
	"path"
	"strings"
	"time"
)

const (
	// StatsWindow is the span before now that the tool's numbers cover.
	StatsWindow = 28 * 24 * time.Hour
	detailLines = 60
)

// The texts of the code_stats tool on both surfaces, the gateway's and the
// chat's.
const (
	ToolAbout   = "Statistics about one file or directory on this repository's main branch: how often it changes, what its cards cost, which alerts it caused and which files change with it. Call it before you decide where a change goes or how large a card is."
	PathAbout   = `File or directory, relative to the repository root. "." is the whole repository.`
	DetailAbout = "true returns every stored number. The default is a short summary of what stands out."
)

// Refusal is a request that names a path or a repository with no stored
// history: its text names the state and the fitting action.
type Refusal string

func (r Refusal) Error() string { return string(r) }

// Stats is the text of the code_stats tool for one file or directory of
// the repository ("." or "" is the whole repository): the summary names
// the numbers in which the path is in the project's top ten, detail gives
// every number and the stored measurements of the newest measured commit.
func (s *Store) Stats(ctx context.Context, repository, target string, detail bool, now time.Time) (string, error) {
	has, err := s.HasChanges(ctx, repository)
	if err != nil {
		return "", err
	}
	if !has {
		return "", Refusal(fmt.Sprintf("no history is stored for %s yet: the code review routine has not run.", repository))
	}
	p := path.Clean(strings.TrimSpace(target))
	root := p == "."
	if root {
		p = ""
	}
	var isFile, isDir bool
	var newest time.Time
	if err := s.db.QueryRowContext(ctx, `SELECT
		EXISTS (SELECT 1 FROM code_changes WHERE repository = $1 AND path = $2),
		EXISTS (SELECT 1 FROM code_changes WHERE repository = $1 AND starts_with(path, $2 || '/')),
		(SELECT max(committed_at) FROM code_changes WHERE repository = $1)`, repository, p).Scan(&isFile, &isDir, &newest); err != nil {
		return "", err
	}
	if !root && !isFile && !isDir {
		return "", Refusal(fmt.Sprintf("no file or directory %q in the stored history of %s (main up to %s). Give a path relative to the repository root.",
			p, repository, newest.UTC().Format("2006-01-02")))
	}
	isFile = isFile && !root
	from, to := now.Add(-StatsWindow), now
	var changes, commits int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*), count(DISTINCT commit) FROM code_changes
		WHERE repository = $1 AND committed_at >= $2 AND committed_at < $3 AND ($4 = '' OR path = $4 OR starts_with(path, $4 || '/'))`,
		repository, from, to, p).Scan(&changes, &commits); err != nil {
		return "", err
	}
	name := p
	if root {
		name = "."
	}
	first := fmt.Sprintf("%s: %d changes in %d commits in 28 days", name, changes, commits)
	rep := &report{detail: detail}
	if isFile {
		n, err := s.Length(ctx, repository, p)
		if err != nil {
			return "", err
		}
		first += fmt.Sprintf(", length %d lines", n)
		if err := s.fileLines(ctx, repository, p, from, to, rep); err != nil {
			return "", err
		}
	}
	if !root {
		dir := p
		if d := path.Dir(p); isFile && d != "." {
			dir = d
		} else if isFile {
			dir = ""
		}
		if err := s.dirLines(ctx, repository, dir, from, to, rep); err != nil {
			return "", err
		}
	}
	if !detail {
		if len(rep.lines) == 0 {
			rep.lines = append(rep.lines, "nothing stands out here")
		}
		return strings.Join(append(append([]string{first}, rep.lines...), "detail: true gives every number"), "\n"), nil
	}
	lines := append([]string{first}, rep.lines...)
	rows, err := s.db.QueryContext(ctx, `SELECT metric, value, unit FROM code_numbers
		WHERE repository = $1 AND path = $2 AND commit = `+newestMeasurement+`
		ORDER BY metric`, repository, map[bool]string{true: ProjectPath, false: p}[root])
	if err != nil {
		return "", err
	}
	defer rows.Close()
	for rows.Next() {
		var metric, unit string
		var v float64
		if err := rows.Scan(&metric, &v, &unit); err != nil {
			return "", err
		}
		lines = append(lines, strings.TrimSpace(fmt.Sprintf("%s: %g %s", metric, v, unit)))
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if root {
		counts, err := s.RefusalsByRule(ctx, repository, from, to)
		if err != nil {
			return "", err
		}
		for _, c := range counts {
			lines = append(lines, fmt.Sprintf("%s: refused %d cards in 28 days", c.Rule, c.Cards))
		}
	}
	if len(lines) > detailLines {
		left := len(lines) - detailLines
		lines = append(lines[:detailLines], fmt.Sprintf("%d more lines left out", left))
	}
	return strings.Join(lines, "\n"), nil
}

// report collects the lines of the numbers: the summary keeps a line only
// when its rank is in the top ten, the detail keeps its long form always.
type report struct {
	detail bool
	lines  []string
}

func (r *report) number(rank int, short, long string) {
	if r.detail {
		r.lines = append(r.lines, long)
	} else if rank > 0 && rank <= topN {
		r.lines = append(r.lines, short)
	}
}

func rankOf(list []Entry, name string) (Entry, int) {
	for i, e := range list {
		if e.Name == name {
			return e, i + 1
		}
	}
	return Entry{}, 0
}

// fileLines are the numbers of one file: its hotspot rank and the files
// that change with it.
func (s *Store) fileLines(ctx context.Context, repository, file string, from, to time.Time, rep *report) error {
	hot, err := s.hotspots(ctx, repository, from, to, allRows)
	if err != nil {
		return err
	}
	if e, r := rankOf(hot, file); r > 0 {
		rep.number(r, fmt.Sprintf("hotspot rank %d of %d", r, len(hot)), fmt.Sprintf("hotspot rank %d of %d: %.0f", r, len(hot), e.Value))
	} else {
		rep.number(0, "", "hotspot: none in 28 days")
	}
	pairs, err := s.together(ctx, repository, from, to, allRows)
	if err != nil {
		return err
	}
	shown := 0
	for i, pr := range pairs {
		other := pr.A
		switch file {
		case pr.A:
			other = pr.B
		case pr.B:
		default:
			continue
		}
		if !rep.detail && (i >= topN || shown == 3) {
			continue
		}
		shown++
		rep.lines = append(rep.lines, fmt.Sprintf("changes together with %s in %d of %.0f commits", other, pr.Shared, float64(pr.Shared)/pr.Share))
	}
	if rep.detail && shown == 0 {
		rep.lines = append(rep.lines, "changes together: none")
	}
	return nil
}

// dirLines are the numbers of a directory: the alerts and reverts, the
// cost and the failed checks of the cards whose commit changed it most.
func (s *Store) dirLines(ctx context.Context, repository, dir string, from, to time.Time, rep *report) error {
	alerts, err := s.alertsReverts(ctx, repository, from, to, allRows)
	if err != nil {
		return err
	}
	costs, err := s.costByDir(ctx, repository, from, to, allRows)
	if err != nil {
		return err
	}
	failed, err := s.failedByDir(ctx, repository, from, to, allRows)
	if err != nil {
		return err
	}
	tot, err := s.Totals(ctx, repository, from, to)
	if err != nil {
		return err
	}
	project := "none"
	if tot.HasCost {
		project = fmt.Sprintf("%.2f EUR", tot.MedianCost)
	}
	count := func(label string, list []Entry) {
		e, r := rankOf(list, dir)
		if r == 0 {
			rep.number(0, "", fmt.Sprintf("%s: 0 in this directory", label))
			return
		}
		rep.number(r, fmt.Sprintf("%s: %.0f in this directory (rank %d)", label, e.Value, r),
			fmt.Sprintf("%s: %.0f in this directory (rank %d of %d)", label, e.Value, r, len(list)))
	}
	count("alerts and reverts", alerts)
	if e, r := rankOf(costs, dir); r > 0 {
		rep.number(r, fmt.Sprintf("cost: median %.2f EUR per card in this directory, project median %s", e.Value, project),
			fmt.Sprintf("cost: median %.2f EUR per card in this directory (rank %d of %d), project median %s", e.Value, r, len(costs), project))
	} else {
		rep.number(0, "", fmt.Sprintf("cost: fewer than %d cards in this directory, project median %s", costMinCards, project))
	}
	count("failed checks", failed)
	return nil
}
