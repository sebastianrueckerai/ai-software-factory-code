package carddigest

import (
	"cmp"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// foldActor is s's actor as Folded compares it: a session's model
// without its attempt, which every session counts up.
func foldActor(s DigestStep) string {
	if s.Kind != "session" {
		return s.Actor
	}
	_, model, _ := strings.Cut(s.Actor, " ")
	return model
}

// LifeLine is one step of a card's life as a human reads it: when it
// came, what came of it, and the words a supervisor sent the session,
// which are the supervisor's.
type LifeLine struct {
	At          time.Time
	Text, Quote string
}

var (
	// lifeIDs are the finding ids after the word that leads them
	lifeIDs = regexp.MustCompile(`\b(findings|confirmed|dropped|remark)((?: [0-9a-f]{12})+)`)
	// lifeHead is a commit's hash, with the "at" that leads it
	lifeHead = regexp.MustCompile(` ?(?:\bat )?\b[0-9a-f]{7,40}\b:?`)
	// lifeKind is the kind of an ask that opens its line
	lifeKind = regexp.MustCompile(`^[a-z]+(?:_[a-z]+)+: `)
)

// lifeWriters are the kinds of steps whose outcome is a writer's words: a
// session's handover and a human's answer.
var lifeWriters = []string{"handover", "answer"}

// lifeLeads are the kinds of steps as a human reads them.
var lifeLeads = map[string]string{
	"filed": "Filed", "session": "Session", "review": "The model review", "checkin": "The check-in", "checks": "The checks",
	"audit": "The security audit", "proofs": "The proofs", "opened": "A proof", "ask": "It asked", "answer": "Answered",
	"granted": "Granted", "funded": "Money added", "ceiling": "The spend limit", "extended": "More allowed",
	"retried": "Tried again", "replanned": "Sent back to the planner", "replan": "Sent back to the planner",
	"cut": "Cut into cards", "dependency": "Made to wait", "status": "Status", "approval": "Asked to approve", "merged": "Merged",
	"ended": "Ended", "criteria": "The promises", "revision": "The plan", "handover": "Handed over", "judgement": "Judged",
	"sent_back": "Sent back to a session by the stage",
}

// lifeText is step s as a line of the card's life: its kind and who took
// it, its outcome with a count for its finding ids and no hash, the run's
// length and a session's cost and calls.
func lifeText(s DigestStep) string {
	words := func(w string) string { return strings.NewReplacer("_", " ", "-", " ").Replace(w) }
	lead := cmp.Or(lifeLeads[s.Kind], textutil.Capitalize(words(s.Kind)))
	switch {
	case s.Actor == "":
	case s.Kind == "session":
		attempt, model, _ := strings.Cut(s.Actor, " ")
		lead += " " + attempt + " on " + model
	case s.Kind == "checkin":
		lead += " at the " + words(s.Actor)
	default:
		lead += " by " + words(cases.DeciderWords(s.Actor))
	}
	outcome := lifeIDs.ReplaceAllStringFunc(s.Outcome, func(m string) string {
		g := lifeIDs.FindStringSubmatch(m)
		n := len(strings.Fields(g[2]))
		if g[1] == "findings" {
			return textutil.Plural(n, "finding", "findings")
		}
		return g[1] + " " + strconv.Itoa(n)
	})
	if s.State == string(activityio.OutcomePushed) {
		outcome = "pushed its work"
	}
	outcome = lifeHead.ReplaceAllStringFunc(outcome, func(m string) string {
		if strings.ContainsAny(m, "0123456789") {
			return ""
		}
		return m
	})
	outcome = strings.TrimSpace(lifeKind.ReplaceAllString(strings.TrimSpace(outcome), ""))
	if s.Count > 1 {
		outcome += fmt.Sprintf(", %d times", s.Count)
	}
	if s.Calls > 0 {
		outcome += fmt.Sprintf(", %s EUR in %s", textutil.EUR(s.CostEUR), textutil.Plural(s.Calls, "call", "calls"))
	}
	if outcome == "" {
		return lead + "."
	}
	return cases.EndSentence(lead + ": " + outcome)
}

// DigestLine is step s as one line of the digest: its number before the
// fold, the one CardStep takes, its UTC clock time, its kind with its actor, and
// its outcome, with the run's length and a session's cost and calls.
func DigestLine(s DigestStep) string {
	label := s.Kind
	switch {
	case s.Actor == "":
	case s.Kind == "session" || s.Kind == "checkin":
		label += " " + s.Actor
	default:
		label += " by " + s.Actor
	}
	outcome := s.Outcome
	if s.Count > 1 {
		outcome += fmt.Sprintf(" ×%d", s.Count)
	}
	if s.Calls > 0 {
		outcome += fmt.Sprintf(", %s EUR, %s", textutil.EUR(s.CostEUR), textutil.Plural(s.Calls, "call", "calls"))
	}
	return fmt.Sprintf(" %3d %s  %-22s → %s\n", s.N, ClockText(s.At), label, outcome)
}

// FlagsText is flags by name, each with its detail in brackets.
func FlagsText(flags []DigestFlag) string {
	out := make([]string, len(flags))
	for i, f := range flags {
		out[i] = f.Name
		if f.Detail != "" {
			out[i] += "(" + f.Detail + ")"
		}
	}
	return strings.Join(out, ", ")
}

// StatusText is a status and its gate as the digest prints them.
func StatusText(status, gate string) string {
	if gate == "" {
		return status
	}
	return status + ", " + gate
}

// ClockText is t as the UTC clock time hh:mm, the time an agent writes to
// a human without a sum of its own.
func ClockText(t time.Time) string {
	return t.UTC().Format("15:04")
}

// DayText is t's UTC date, the line that leads a day's steps.
func DayText(t time.Time) string {
	return t.UTC().Format("2006-01-02") + " UTC"
}
