package codehealth

import (
	"cmp"
	"context"
	"fmt"
	"math"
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
	ToolAbout   = "Code health numbers of a file or folder on main, from static analysis and the git history: size, complexity, how often it changes, what its cards cost, the alerts and failed checks it caused. For decisions about the code's structure."
	PathAbout   = `File or folder, relative to the repository root. "." is the whole repository.`
	DetailAbout = "true: every number. Default: only the numbers where this path is among the project's 10 worst."
)

// Refusal is a request that names a path or a repository with no stored
// history: its text names the state and the fitting action.
type Refusal string

func (r Refusal) Error() string { return string(r) }

// Stats is the text of the code_stats tool for one file or directory of
// the repository ("." or "" is the whole repository): the summary names
// the numbers in which the path is in the project's top ten, detail gives
// every number that has data and the stored measurements of the newest
// measured commit.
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
	if err := s.db.QueryRowContext(ctx, `WITH RECURSIVE `+named+` SELECT
		EXISTS (SELECT 1 FROM named WHERE path = $2),
		EXISTS (SELECT 1 FROM named WHERE starts_with(path, $2 || '/')),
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
	if err := s.db.QueryRowContext(ctx, `WITH RECURSIVE `+named+` SELECT count(*), count(DISTINCT commit) FROM named
		WHERE committed_at >= $2 AND committed_at < $3 AND ($4 = '' OR path = $4 OR starts_with(path, $4 || '/'))`,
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
		first = fmt.Sprintf("%s: %d lines, %d changes in %d commits in 28 days", name, n, changes, commits)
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
		if err := s.dirLines(ctx, repository, dir, isFile, from, to, rep); err != nil {
			return "", err
		}
	}
	lines := append([]string{first}, rep.lines...)
	if !detail {
		if len(rep.lines) == 0 {
			lines = append(lines, fmt.Sprintf("no number here is among the project's %d worst", topN))
		}
		return strings.Join(lines, "\n"), nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT metric, value, unit FROM code_numbers
		WHERE repository = $1 AND path = $2 AND commit = `+newestMeasurement+`
		ORDER BY unit, metric`, repository, map[bool]string{true: ProjectPath, false: p}[root])
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var unit string
	var group []string
	flush := func() {
		if len(group) > 0 {
			line := strings.Join(group, ", ")
			if unit != "" {
				line = unit + ": " + line
			}
			lines = append(lines, line)
		}
		group = nil
	}
	for rows.Next() {
		var metric, u string
		var v float64
		if err := rows.Scan(&metric, &v, &u); err != nil {
			return "", err
		}
		if u != unit {
			flush()
			unit = u
		}
		group = append(group, fmt.Sprintf("%s %g", metric, v))
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	flush()
	if root {
		counts, err := s.RefusalsByRule(ctx, repository, from, to)
		if err != nil {
			return "", err
		}
		var rules []string
		for _, c := range counts {
			rules = append(rules, fmt.Sprintf("%s %d", c.Rule, c.Cards))
		}
		if len(rules) > 0 {
			lines = append(lines, "refused cards in 28 days: "+strings.Join(rules, ", "))
		}
	}
	if len(lines) > detailLines {
		left := len(lines) - detailLines
		lines = append(lines[:detailLines], fmt.Sprintf("%d more lines left out", left))
	}
	return strings.Join(lines, "\n"), nil
}

// report collects the lines of the numbers: the summary keeps a line only
// when its rank is in the project's top ten, the detail keeps its long form
// always.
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

// group adds a heading and its lines, and nothing when no line is left.
func (r *report) group(heading, indent string, lines []string) {
	if len(lines) == 0 {
		return
	}
	if heading != "" {
		r.lines = append(r.lines, heading)
	}
	for _, l := range lines {
		r.lines = append(r.lines, indent+l)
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
// that change with it. The shares count against the commits of the file
// with the fewer; a line names its own count where it differs from the
// heading's.
func (s *Store) fileLines(ctx context.Context, repository, file string, from, to time.Time, rep *report) error {
	hot, err := s.hotspots(ctx, repository, from, to, allRows)
	if err != nil {
		return err
	}
	if _, r := rankOf(hot, file); r > 0 {
		line := fmt.Sprintf("hotspot rank %d of %d", r, len(hot))
		rep.number(r, line, line)
	}
	pairs, err := s.together(ctx, repository, from, to, allRows)
	if err != nil {
		return err
	}
	var heading int
	var lines []string
	for i, pr := range pairs {
		other := pr.A
		switch file {
		case pr.A:
			other = pr.B
		case pr.B:
		default:
			continue
		}
		if !rep.detail && (i >= topN || len(lines) == 3) {
			continue
		}
		of := int(math.Round(float64(pr.Shared) / pr.Share))
		if len(lines) == 0 {
			heading = of
		}
		line := fmt.Sprintf("%s %d", other, pr.Shared)
		if of != heading {
			line += fmt.Sprintf(" of %d", of)
		}
		lines = append(lines, line)
	}
	rep.group(fmt.Sprintf("changes together with, in shared of %d commits:", heading), "  ", lines)
	return nil
}

// dirLines are the numbers of a directory: the alerts and reverts, the
// cost and the failed checks of the cards whose commit changed it most. A
// file's directory gets a heading and an indent.
func (s *Store) dirLines(ctx context.Context, repository, dir string, ofFile bool, from, to time.Time, rep *report) error {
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
	project := ""
	if tot.HasCost {
		project = fmt.Sprintf(", project %.2f", tot.MedianCost)
	}
	sub := &report{detail: rep.detail}
	count := func(label string, list []Entry) {
		if e, r := rankOf(list, dir); r > 0 {
			sub.number(r, fmt.Sprintf("%s %.0f (rank %d)", label, e.Value, r), fmt.Sprintf("%s %.0f (rank %d of %d)", label, e.Value, r, len(list)))
		}
	}
	count("alerts and reverts", alerts)
	if e, r := rankOf(costs, dir); r > 0 {
		sub.number(r, fmt.Sprintf("cost median %.2f EUR per card (rank %d)%s", e.Value, r, project),
			fmt.Sprintf("cost median %.2f EUR per card (rank %d of %d)%s", e.Value, r, len(costs), project))
	}
	count("failed checks", failed)
	if ofFile {
		rep.group("directory "+cmp.Or(dir, ".")+":", "  ", sub.lines)
	} else {
		rep.group("", "", sub.lines)
	}
	return nil
}
