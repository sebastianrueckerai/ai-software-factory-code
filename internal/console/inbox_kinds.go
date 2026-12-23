package console

import (
	"cmp"
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/messenger"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// inboxRow is a row of a thread as the inbox renders it: the row, the
// cards a note to the agent names, and the agent's rows that answer it.
type inboxRow struct {
	m     messenger.ChatMessage
	cards []kernel.Task
	reply []messenger.ChatMessage
	// live: the note's turn runs or waits its place
	live bool
}

// inboxView is what the panel shows of a row in place of its words: the
// one quiet line of a note to the agent with its reply, or the opening of
// a long message above its fold; "" for the row as written.
type inboxView struct{ Line, Short string }

// inboxKind is the inbox's rule for the rows of one birth kind: a row for
// the human shows its words, a note to the agent folds with its reply.
type inboxKind struct {
	ForHuman bool
	Render   func(inboxRow) inboxView
}

// inboxKinds hold a rule for every birth kind the factory writes
// (factoryd.BirthKinds).
var inboxKinds = func() map[string]inboxKind {
	k := map[string]inboxKind{
		factoryd.WakeAsk:        {Render: lookedAt},
		kernel.EventCaseClimbed: {Render: lookedAt},
		factoryd.WakeCard:       {Render: lookedAt},
		factoryd.WakeTimer:      {Render: lookedAt},
		factoryd.WakeRefill: {Render: func(r inboxRow) inboxView {
			return inboxView{Line: agentDid(r, deed{"read the roadmap for new cards", "reading the roadmap for new cards", "the roadmap"})}
		}},
	}
	for _, birth := range []string{kernel.EventQuestionAsked, kernel.EventQuestionWithdrawn,
		kernel.EventTaskEnded, kernel.EventAllChildrenDone, kernel.EventAutonomyChanged, kernel.EventCardFiled,
		kernel.EventCardRetried, kernel.EventSessionGranted, kernel.EventChatBudgetSpent, kernel.EventPullRequestMerged, kernel.EventCardHoldStranded} {
		k[birth] = inboxKind{ForHuman: true, Render: func(r inboxRow) inboxView { return inboxView{Short: opening(r.m.Content, inboxMax)} }}
	}
	// a routine's report is a notice: its first line, the list below a fold
	k[kernel.EventRoutineRan] = inboxKind{ForHuman: true, Render: func(r inboxRow) inboxView {
		if first, rest, ok := strings.Cut(r.m.Content, "\n"); ok && strings.TrimSpace(rest) != "" {
			return inboxView{Short: cmp.Or(opening(first, lineMax), strings.TrimSpace(first))}
		}
		return inboxView{Short: opening(r.m.Content, lineMax)}
	}}
	return k
}()

const (
	// inboxMax bounds a message above its fold, lineMax the one line of a
	// note to the agent, in runes.
	inboxMax = 280
	lineMax  = 160
	// agentFold is the length past which the agent's own message folds.
	agentFold = 600
)

// lookedAt is the line of a wake on the cards it names (agentDid); cards
// that do not fit the line are counted.
func lookedAt(r inboxRow) inboxView {
	var names []string
	for _, t := range r.cards {
		names = append(names, cmp.Or(cases.CardName(t, 0), "a card"))
	}
	what := "the factory's news"
	switch n := len(names); {
	case n == 1:
		what = names[0]
	case n == 2:
		what = names[0] + " and " + names[1]
	case n > 2:
		what = names[0] + " and " + strconv.Itoa(n-1) + " more cards"
	}
	line := agentDid(r, deed{"looked at " + what, "looking at " + what, what})
	if n := len(r.cards); utf8.RuneCountInString(line) > lineMax && n > 1 {
		what = strconv.Itoa(n) + " cards"
		line = agentDid(r, deed{"looked at " + what, "looking at " + what, what})
	}
	return inboxView{Line: line}
}

// deed is what a wake's turn does, as its line words it: done, under way,
// and what it is about.
type deed struct{ did, doing, on string }

// agentDid is wake r's line: what the agent's reply means for the human
// first, as the chat's form leads, then what the agent did. A note whose
// turn runs or waits its place is under way, whatever it said so far; a
// turn that ended without a word, or failed before it asked the human,
// looked at nothing, its error behind the line.
func agentDid(r inboxRow, d deed) string {
	if r.live {
		return "The agent is " + d.doing + "."
	}
	reply := r.reply
	lead, who := outcome(reply), "The agent"
	if lead == "" {
		switch {
		case len(reply) == 0:
			return "The agent's turn on " + d.on + " ended without a word: nothing was looked at."
		case slices.ContainsFunc(reply, func(m messenger.ChatMessage) bool {
			return m.Role == "assistant" && m.Kind == "" && strings.HasPrefix(m.Content, turnFailed)
		}):
			return "The agent's turn on " + d.on + " failed: nothing was looked at."
		}
		lead = messenger.NothingForYou
	}
	if strings.HasPrefix(lead, who) {
		who = "It"
	}
	return lead + " " + who + " " + d.did + "."
}

// outcome is what the agent's reply means for the human: an ask of its
// own comes below, a card it filed or handed to the human comes as its own
// message; "" for none.
func outcome(reply []messenger.ChatMessage) string {
	for _, m := range reply {
		if m.Kind == messenger.MessageAsk {
			return "The agent asks you below."
		}
		for _, c := range m.ToolCalls {
			if c.Status == 0 && (c.Name == "escalate" || c.Name == "attach_analysis" && strings.HasPrefix(c.Result, handedUp)) {
				return "The agent asks you on a card."
			}
		}
	}
	return ""
}

// opening is the start of text a fold shows, at most max runes cut at a
// space, "" for a text that fits.
func opening(text string, max int) string {
	if utf8.RuneCountInString(text) <= max {
		return ""
	}
	cut := []rune(text)[:max]
	if i := strings.LastIndexAny(string(cut), " \n"); i > 0 {
		return strings.TrimRight(string(cut)[:i], " \n")
	}
	return string(cut)
}

// askedForReport says the human's words ask for a report, which their
// answer gives whole.
var askedForReport = regexp.MustCompile(`(?i)\breports?\b`)

// inboxViews sets on msgs, a thread oldest first, what the panel shows of
// each row: a row not for the human folds with the agent's reply to it
// into one line, a factory row past inboxMax and an answer of the agent
// past agentFold show their opening above a fold, unless the human's last
// words asked for a report.
func (t *turn) inboxViews(ctx context.Context, msgs []messenger.ChatMessage) {
	cards := map[string]kernel.Task{}
	card := func(id string) (kernel.Task, bool) {
		if c, ok := cards[id]; ok {
			return c, c.ID != ""
		}
		c, _, err := t.c.cfg.Tasks.Task(ctx, id)
		if err != nil {
			c = kernel.Task{}
		}
		cards[id] = c
		return c, c.ID != ""
	}
	report, working := false, t.c.turns.working(t.key())
	for i, m := range msgs {
		if messenger.HumanSaid(m) {
			report = askedForReport.MatchString(m.Content)
			continue
		}
		rule, ok := inboxKinds[m.BirthKind]
		switch {
		case ok && !rule.ForHuman:
			// the thread's turn in flight is its newest note's
			r := inboxRow{m: m, live: m.Queued || working && !slices.ContainsFunc(msgs[i+1:], func(n messenger.ChatMessage) bool { return n.Role == "user" })}
			for _, id := range m.Cards {
				if c, ok := card(id); ok {
					r.cards = append(r.cards, c)
				}
			}
			for _, n := range msgs[i+1:] {
				if n.Role == "user" || factoryRow(n) {
					break
				}
				r.reply = append(r.reply, n)
			}
			msgs[i].Line = rule.Render(r).Line
		case ok:
			msgs[i].Short = rule.Render(inboxRow{m: m}).Short
		case m.Role == "assistant" && m.Kind == "" && !report && utf8.RuneCountInString(m.Content) > agentFold:
			msgs[i].Short = opening(m.Content, inboxMax)
		}
	}
}

// factoryRow says m is a row the factory wrote itself, which the panel
// renders as its own whatever its role.
func factoryRow(m messenger.ChatMessage) bool {
	switch m.Kind {
	case messenger.MessagePoke, messenger.MessageEscalation, messenger.MessageBudget, messenger.MessageStop, messenger.MessageRefusal:
		return true
	}
	return false
}
