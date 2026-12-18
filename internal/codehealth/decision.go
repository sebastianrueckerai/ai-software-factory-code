package codehealth

import (
	"errors"
	"fmt"
	"regexp"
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

// DecisionFile is the record's text. A record with no number yet, 0,
// shows NNNN for the card that adds it to fill.
func DecisionFile(d Decision) string {
	by := "a human"
	if d.DecidedBy == "architect" {
		by = "the architect"
	}
	rules := d.Rules
	if rules == "" {
		rules = "No rule changed."
	}
	number := "NNNN"
	if d.Number > 0 {
		number = fmt.Sprintf("%04d", d.Number)
	}
	return fmt.Sprintf("# %s. %s\n\nDate: %s\nDecided by: %s\nCase: %s\n\n## Situation\n\n%s\n\n## Decision\n\n%s\n\n## Rules\n\n%s\n",
		number, d.Title, d.Date.Format(time.DateOnly), by, cmpOr(d.Case, "none"), d.Situation, d.Decision, rules)
}

func cmpOr(s, or string) string {
	if s == "" {
		return or
	}
	return s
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
	}
	return nil
}
