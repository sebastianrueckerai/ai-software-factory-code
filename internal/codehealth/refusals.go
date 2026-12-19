package codehealth

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// StructureRefusal is one refusal of a structure rule, as the rule program
// prints it: a line that starts with the rule's name and a colon, and the
// lines of its places, each indented by two spaces.
type StructureRefusal struct{ Rule, Text string }

const refusalTextMax = 500

var (
	ansiCodes   = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)
	logStamp    = regexp.MustCompile(`^\d{4}-\d\d-\d\dT[\d:.]+Z\s`)
	refusalLine = regexp.MustCompile(`^(structure/[a-z0-9-]+): `)
)

// StructureRefusals are the refusals in a command's or a CI job's output,
// once for each distinct refusal, in the order they appear. Colour codes
// and the timestamp of a CI log line do not count.
func StructureRefusals(output string) []StructureRefusal {
	var out []StructureRefusal
	seen := map[string]bool{}
	var rule string
	var text []string
	flush := func() {
		if t := strings.Join(text, "\n"); rule != "" && !seen[t] {
			seen[t] = true
			out = append(out, StructureRefusal{Rule: rule, Text: cutBytes(t, refusalTextMax)})
		}
		rule, text = "", nil
	}
	for _, line := range strings.Split(ansiCodes.ReplaceAllString(output, ""), "\n") {
		line = strings.TrimRight(logStamp.ReplaceAllString(line, ""), "\r")
		if rule != "" && strings.HasPrefix(line, "  ") {
			text = append(text, line)
			continue
		}
		flush()
		if m := refusalLine.FindStringSubmatch(line); m != nil {
			rule, text = m[1], []string{line}
		}
	}
	flush()
	return out
}

// RefusalLines are the distinct lines of the refusals texts in the order
// they come: a rule's line once, and each place once.
func RefusalLines(texts []string) []string {
	var out []string
	for _, t := range texts {
		for _, line := range strings.Split(t, "\n") {
			if !slices.Contains(out, line) {
				out = append(out, line)
			}
		}
	}
	return out
}

func cutBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// SessionRefusals are the refusals that stand at a session's end: those of
// its last check. A refusal that the agent corrected before a later check
// is not one.
type SessionRefusals struct{ found []StructureRefusal }

// Check takes the output of one check run and whether it failed.
func (s *SessionRefusals) Check(output string, failed bool) {
	s.found = nil
	if !failed {
		return
	}
	rules := map[string]bool{}
	for _, r := range StructureRefusals(output) {
		if !rules[r.Rule] {
			rules[r.Rule] = true
			s.found = append(s.found, r)
		}
	}
}

// Refusals are the refusals of the last check, the first line of each rule.
func (s *SessionRefusals) Refusals() []StructureRefusal { return s.found }

// AddRefusals stores refusals of a task. With a commit (source "ci") a rule
// already stored for the task at that commit is not stored again.
func (s *Store) AddRefusals(ctx context.Context, taskID, repository, source, commit string, at time.Time, refusals []StructureRefusal) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, r := range refusals {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO structure_refusals (task_id, repository, rule, source, commit, seen_at, text)
			 SELECT $1, $2, $3, $4, $5, $6, $7
			 WHERE $5 = '' OR NOT EXISTS (SELECT 1 FROM structure_refusals WHERE task_id = $1 AND rule = $3 AND source = $4 AND commit = $5)`,
			taskID, repository, r.Rule, source, commit, at, r.Text); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// RefusalCount is how many attempts of the task ended with the rule
// refused. A session stores one row when its last check refused, and CI one
// row for each commit it refused, so one attempt can show in both: the
// larger of the two counts is the attempts.
func (s *Store) RefusalCount(ctx context.Context, taskID, rule string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(max(n), 0) FROM (
		SELECT count(*) AS n FROM structure_refusals WHERE task_id = $1 AND rule = $2 GROUP BY source) by_source`, taskID, rule).Scan(&n)
	return n, err
}

// RuleCount is the cards and the refusals of one rule in a window.
type RuleCount struct {
	Rule     string `json:"rule"`
	Cards    int    `json:"cards"`
	Refusals int    `json:"refusals"`
}

// RefusalsByRule counts the refusals seen in [from, to) of the repository's
// cards for each rule, the rule that hit most cards first.
func (s *Store) RefusalsByRule(ctx context.Context, repository string, from, to time.Time) ([]RuleCount, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT rule, count(DISTINCT task_id), count(*) FROM structure_refusals
		WHERE repository = $1 AND seen_at >= $2 AND seen_at < $3
		GROUP BY rule ORDER BY 2 DESC, 3 DESC, rule`, repository, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RuleCount
	for rows.Next() {
		var c RuleCount
		if err := rows.Scan(&c.Rule, &c.Cards, &c.Refusals); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// TaskRules are the rules the task's stored refusals name, the first met
// first.
func (s *Store) TaskRules(ctx context.Context, taskID string) ([]string, error) {
	return s.texts(ctx, `SELECT rule FROM structure_refusals WHERE task_id = $1 GROUP BY rule ORDER BY min(id)`, taskID)
}

// RefusalTexts are the distinct texts of the task's refusals of the rule,
// at most n, the newest n in the order they were met.
func (s *Store) RefusalTexts(ctx context.Context, taskID, rule string, n int) ([]string, error) {
	return s.texts(ctx, `SELECT text FROM (SELECT text, max(id) AS last FROM structure_refusals WHERE task_id = $1 AND rule = $2
		GROUP BY text ORDER BY last DESC LIMIT $3) r ORDER BY last`, taskID, rule, n)
}

func (s *Store) texts(ctx context.Context, query string, args ...any) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
