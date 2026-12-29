package cases

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// AgentAsk is an agent's escalate (Kind AskEscalation: the
// question, why, and what the agent would do, and the answers
// it offers as Choices), request_info (AskInfo: the question
// for the issue's author, what it tried, what it needs),
// request_tool (AskTool: the tool the sandbox lacks and what for) or
// request_cut (AskCut: why the card is too big, and the Parts it
// proposes) or request_close (AskClose: why the card needs no change, and
// the Evidence) or revert_card (AskRevert: the merged Card whose work comes
// off main, and why).
type AgentAsk struct {
	Kind           string   `json:"kind"`
	Question       string   `json:"question"`
	Reason         string   `json:"reason"`
	Recommendation string   `json:"recommendation"`
	Choices        []string `json:"choices,omitempty"`
	// Choice is the number from 1 of the choice the agent recommends, 0
	// for none.
	Choice int      `json:"choice,omitempty"`
	Tried  string   `json:"tried"`
	Needs  string   `json:"needs"`
	Tool   string   `json:"tool,omitempty"`
	Need   string   `json:"need,omitempty"`
	Parts  []string `json:"parts,omitempty"`
	// Evidence is what shows that the card needs no change (AskClose).
	Evidence string `json:"evidence,omitempty"`
	// Card is the number of the merged card to revert (AskRevert), and Merge
	// the commit that merged it, which factoryd sets.
	Card  int64  `json:"card,omitempty"`
	Merge string `json:"-"`
	// Unchecked names the fields that still broke the door's rules on the
	// last try and pass as written (AdmitAsk): the question, or a request
	// for information's needs. No agent sets it.
	Unchecked []string `json:"-"`
}

// Facts are the typed facts of an escalation or a request for
// information, nil for every other kind.
func (a AgentAsk) Facts() *casekinds.AskFacts {
	switch a.Kind {
	case AskEscalation:
		return &casekinds.AskFacts{Question: a.Question, Why: a.Reason, Recommendation: a.Recommendation, Choice: a.Choice, Unchecked: a.Unchecked}
	case AskInfo:
		return &casekinds.AskFacts{Question: a.Question, Tried: a.Tried, Needs: a.Needs, Unchecked: a.Unchecked}
	}
	return nil
}

// Validate checks the fields of its kind, as the gateway does.
func (a AgentAsk) Validate() error {
	switch a.Kind {
	case AskTool:
		if n, m := utf8.RuneCountInString(a.Tool), utf8.RuneCountInString(a.Need); n == 0 || n > maxTool || m == 0 || m > maxNeed ||
			strings.ContainsFunc(a.Tool+a.Need, unicode.IsControl) {
			return fmt.Errorf("tool (1 to %d characters) and need (1 to %d characters) are required, each on one line without control characters", maxTool, maxNeed)
		}
		return nil
	case AskCut:
		if refusal := policy.CutAskRefusal(a.Reason, a.Parts); refusal != "" {
			return errors.New(refusal)
		}
		return nil
	case AskClose:
		if refusal := policy.CloseAskRefusal(a.Reason, a.Evidence); refusal != "" {
			return errors.New(refusal)
		}
		return nil
	case AskRevert:
		if refusal := policy.RevertAskRefusal(a.Card, a.Reason); refusal != "" {
			return errors.New(refusal)
		}
		return nil
	}
	fields := map[string]int{"question": len(a.Question)}
	switch a.Kind {
	case AskEscalation:
		fields["reason"], fields["recommendation"] = len(a.Reason), len(a.Recommendation)
	case AskInfo:
		fields["tried"], fields["needs"] = len(a.Tried), len(a.Needs)
	default:
		return fmt.Errorf("kind %q: want %s, %s, %s, %s, %s or %s", a.Kind, AskEscalation, AskInfo, AskTool, AskCut, AskClose, AskRevert)
	}
	for name, n := range fields {
		limit := maxEscalationText
		if name == "recommendation" {
			limit = maxRecommendation
		}
		if n == 0 || n > limit {
			return fmt.Errorf("pass %s, at most %d bytes", name, limit)
		}
	}
	if faults := GroundsFaults(a.Recommendation); len(faults) > 0 {
		return fmt.Errorf("recommendation: %s", strings.Join(faults, " "))
	}
	return nil
}

// reason is the ask as the workflow carries it: an escalation's question
// (its facts ride beside it, facts), the information request's text for
// the issue's author, a tool request as a run from before the tool park
// asks a human, or a person's replan's or a human's hold's own reason.
// Stop is the stop an agent's ask a is: its reason, the kind of its case
// (the agent's escalation, or its request for information) and the typed
// facts of its question.
func (a AgentAsk) Stop() Stop {
	kind := casekinds.CaseAgentEscalate
	if a.Kind == AskInfo {
		kind = casekinds.CaseAgentRequestInfo
	}
	return Stop{Reason: a.ReasonText(), Kind: kind, Asked: a.Facts()}
}

func (a AgentAsk) ReasonText() string {
	switch a.Kind {
	case AskReplan, AskHold, AskRevert:
		return a.Reason
	case AskInfo:
		return InfoRequestReason(a.Question, a.Tried, a.Needs)
	case AskTool:
		return sessionfacts.AgentAsks + "a sandbox with " + a.Tool + "\nWhy: " + a.Need
	}
	return sessionfacts.AgentAsks + a.Question
}

// FactAsked is the case fact that holds its AskFacts.
const FactAsked = "asked"

// AskedOf are case c's typed ask facts, ok false for a case stored
// without them.
func AskedOf(c Case) (casekinds.AskFacts, bool) {
	var a casekinds.AskFacts
	raw, ok := c.Facts[FactAsked]
	if !ok || raw == nil {
		return a, false
	}
	b, err := json.Marshal(raw)
	if err != nil || json.Unmarshal(b, &a) != nil {
		return a, false
	}
	return a, true
}

// AgentAsk kinds. AskReplan is a person's stop of the running session
// for the card's replan (Reason: the text for the planner), AskHold a
// human's stop of it for the card's hold; only factoryd sends them, so
// the endpoint refuses them.
const (
	AskEscalation = "escalation"
	AskInfo       = "info_request"
	AskTool       = "missing_tool"
	AskCut        = "cut"
	AskClose      = "close"
	AskRevert     = "revert"
	AskReplan     = "replan"
	AskHold       = "hold"
)

// maxTool and maxNeed bound a tool request's tool and need, in
// characters, as the gateway does.
const (
	maxTool = 80
	maxNeed = 600
)

// InfoRequestReason is the reason of the agent's request for information:
// its question to the issue's author, what it tried and what it needs.
func InfoRequestReason(question, tried, needs string) string {
	return sessionfacts.AgentAsksAuthor + question + "\nTried: " + tried + "\nNeeds: " + needs
}

// IntakeFactoryClosed records, before factoryd closes a task's issue as the
// bot (CommentID the issue number), that the close is its own: only such a
// bot close ends a task (review-task73 m8).
const IntakeFactoryClosed = "factory_closed"

// IntakeCloseAnswer records, before a close answer closes a card's issue
// or signals its run, why the answer closes it: Author the answerer, Body
// answerReason's words. The end at closed reads it (closedWhy), so an end
// the close drives ahead of the answer's own rows still says why.
const IntakeCloseAnswer = "close_answer"

// BotCloseRecorded reports whether events hold factoryd's record of
// closing t's issue itself.
func BotCloseRecorded(events []kernel.IntakeEvent, t kernel.Task) bool {
	return slices.ContainsFunc(events, func(e kernel.IntakeEvent) bool { return e.Kind == IntakeFactoryClosed && e.CommentID == t.IssueNumber })
}

// CloseComment bounds how far apart a comment and the close of its writer
// lie for the comment to come with the close, as Forgejo's Close with
// comment posts both.
const CloseComment = time.Minute

// oldCloseLead is the lead an older factoryd put on its close records:
// "factoryd: ", then "task <id> closed: " where it named the card.
var oldCloseLead = regexp.MustCompile(`^factoryd: (?:task \S+ closed: )?`)

// CloseBodyReason is why the factory's close record with body ended its
// card: the body's first sentence, an older record's lead taken off. A
// body that holds only the sentence a close adds on the dependencies it
// dropped (NoLongerWaits) says none.
func CloseBodyReason(body string) string {
	why := oldCloseLead.ReplaceAllString(LeadSentence(body), "")
	if strings.HasPrefix(why, "It no longer waits on ") {
		return ""
	}
	return why
}

// LeadSentence is the first sentence of text's first paragraph, on one
// line.
func LeadSentence(text string) string {
	first, _, _ := strings.Cut(strings.TrimSpace(text), "\n\n")
	return textutil.FirstSentence(textutil.OneLine(first))
}

// maxEscalationText bounds the question, the reason and an information
// request's fields, maxRecommendation the recommendation, as the gateway
// does.
const (
	maxEscalationText = 4000
	maxRecommendation = 2000
)

// DeciderWords is who decided as a human reads it: the factory, the
// check-in, the factory agent or the planner by name, a human by their
// login, "" for none.
func DeciderWords(actor string) string {
	switch actor {
	case kernel.FactoryDecider:
		return "the factory"
	case kernel.CheckinDecider:
		return "the check-in"
	case kernel.ArchitectDecider:
		return "the architect"
	case kernel.ChatUser:
		return "the factory agent"
	case plans.FinderPlanner:
		return "the planner"
	}
	return actor
}

// AskAnchor is one face of an ask case, a comment on the card's issue that
// the human's later comments answer, by the comments' ids. Each face of a case
// is an anchor, so a comment after the first face still answers the ask. It
// carries what the readers need of the ask: the question it put (the first
// line of its reason, as the live run tags the answers), its five parts, the stop's words, the answers the agent offered, when the face was
// put, and Withdrawn, the comment of the case's withdrawal, 0 while the ask
// stands.
type AskAnchor struct {
	CaseID    int64
	Comment   int64
	Question  string
	Shaped    *HumanQuestion // the five-part question of the ask row, nil on an ask no template shaped
	Body      string
	Choices   []string
	Asked     time.Time
	Withdrawn int64
	// Facts are the typed facts of the case's question, nil for a case
	// stored without them.
	Facts *casekinds.AskFacts
	Stop  Stop // the stop the case's face asked, as the case names it (StopOfCase)
}

// CaseQuestion is the question case c asks: an agent's typed question,
// else its stop's first line.
func CaseQuestion(c Case) string {
	if a, ok := AskedOf(c); ok && a.Question != "" {
		return a.Question
	}
	return EscalationQuestion(AskBody(c))
}

// AskBody is the stop's words a case's face asked: the face, else the
// reason, else the case's problem (FaceOf).
func AskBody(c Case) string {
	reason, _ := FaceOf(c)
	return reason
}
