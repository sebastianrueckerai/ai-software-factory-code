package cardfaces

import (
	"regexp"
	"strings"
)

// Quoted is a writer's text as a quote in markup, so a reader tells it
// from the factory's words.
func Quoted(s string) string {
	return "> " + strings.ReplaceAll(strings.TrimSpace(s), "\n", "\n> ")
}

// quotedLead are the leads of a story line that quotes a writer's words.
var quotedLead = regexp.MustCompile(`^(The agent asks(, unchecked)?: |(?:The |)[A-Z][\w -]*'s (?:view|reason)(, unchecked)?: )`)

// QuotedLine splits a story line that quotes a writer into its lead and
// the words.
func QuotedLine(line string) (lead, words string, ok bool) {
	m := quotedLead.FindString(line)
	if m == "" {
		return "", "", false
	}
	return m, line[len(m):], true
}
