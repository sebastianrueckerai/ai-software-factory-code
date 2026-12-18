package codehealth

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Decision is one record of a decision about the architecture, a file
// under architecture/decisions/ of a project's repository.
type Decision struct {
	Number                     int
	Title                      string
	Date                       time.Time
	DecidedBy                  string // "architect" or "human"
	Case                       string // the case id, "" for none
	Situation, Decision, Rules string
	Replaces                   int // the number of the record this one replaces, 0 for none
}

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

// DecisionPath is the record's path in the repository.
func DecisionPath(d Decision) string {
	slug := strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(d.Title), "-"), "-")
	if len(slug) > 60 {
		slug = strings.TrimRight(slug[:60], "-")
	}
	return fmt.Sprintf("architecture/decisions/%04d-%s.md", d.Number, slug)
}

// DecisionFile is the record's text.
func DecisionFile(d Decision) string {
	by := "a human"
	if d.DecidedBy == "architect" {
		by = "the architect"
	}
	replaces := "none"
	if d.Replaces > 0 {
		replaces = fmt.Sprintf("%04d", d.Replaces)
	}
	rules := d.Rules
	if rules == "" {
		rules = "No rule changed."
	}
	return fmt.Sprintf("# %04d. %s\n\nDate: %s\nDecided by: %s\nCase: %s\nReplaces: %s\n\n## Situation\n\n%s\n\n## Decision\n\n%s\n\n## Rules\n\n%s\n",
		d.Number, d.Title, d.Date.Format(time.DateOnly), by, cmpOr(d.Case, "none"), replaces, d.Situation, d.Decision, rules)
}

func cmpOr(s, or string) string {
	if s == "" {
		return or
	}
	return s
}

// ParseDecisionHead reads the number, title and date of a record from its
// file name and its first lines. ok is false when they do not agree or do
// not parse.
func ParseDecisionHead(name, firstLines string) (number int, title string, date time.Time, ok bool) {
	if len(name) < 5 || name[4] != '-' {
		return 0, "", time.Time{}, false
	}
	number, err := strconv.Atoi(name[:4])
	if err != nil {
		return 0, "", time.Time{}, false
	}
	lines := strings.Split(firstLines, "\n")
	title, found := strings.CutPrefix(lines[0], fmt.Sprintf("# %04d. ", number))
	if !found || strings.TrimSpace(title) == "" {
		return 0, "", time.Time{}, false
	}
	for _, l := range lines[1:] {
		if v, found := strings.CutPrefix(l, "Date: "); found {
			date, err = time.Parse(time.DateOnly, v)
			return number, title, date, err == nil
		}
	}
	return 0, "", time.Time{}, false
}

// Validate refuses a record that cannot be written.
func (d Decision) Validate() error {
	switch {
	case d.Number < 1:
		return fmt.Errorf("decision number %d: want 1 or more", d.Number)
	case strings.TrimSpace(d.Title) == "":
		return errors.New("decision has no title")
	case strings.TrimSpace(d.Situation) == "":
		return errors.New("decision has no situation")
	case strings.TrimSpace(d.Decision) == "":
		return errors.New("decision has no decision text")
	case d.DecidedBy != "architect" && d.DecidedBy != "human":
		return fmt.Errorf("decision decided by %q: want architect or human", d.DecidedBy)
	case d.Replaces < 0 || d.Replaces >= d.Number:
		return fmt.Errorf("decision %d replaces %d: want a record before it, or 0 for none", d.Number, d.Replaces)
	}
	return nil
}
