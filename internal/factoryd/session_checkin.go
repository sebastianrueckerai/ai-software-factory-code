package factoryd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

// The check-in at a gate return (the escalation ladder's plan D): one model
// conversation under its own alias judges every finding before the next
// session is bought — confirmed, dropped against checkable evidence, or
// remarked — hands the next session a note at the top of its brief, and
// stops the pod when only a human can act. This file is the vocabulary, the
// two deterministic guards, and the conversation runner with its gateway
// client.

// CheckInGate is the check-in's moment at a gate return: findings came back
// from a round and the next session is not bought yet. Plan E adds the
// in-session and dead-session moments on the same machinery.
const CheckInGate = "gate"

// CheckInSession is the check-in's moment inside a running session: a
// detector tripped and the session's next step is the decision.
const CheckInSession = "session"

// CheckInDead is the check-in's moment before a fresh session: the session
// before it ended without a result and its handover is still unwritten.
const CheckInDead = "dead"

// The check-in's verdict on one finding.
const (
	CheckConfirmed = "confirmed"
	CheckDropped   = "dropped"
	CheckRemark    = "remark"
)

// The check-in's decision vocabulary is the rungs' one action list
// (Offered): the session hands a note to the next session (handover), a
// card that can be cut has the planner cut its rest (replan), a moment
// that cannot act hands up (RungHandUp), and the gate drops every finding
// and verifies the head again (ActReverify). Handover and replan keep the
// check-in's own constants of those values; the hand-up and the reverify
// are the rungs' own constants.
const (
	CheckHandover = "handover"
	CheckReplan   = "replan"
)

// The reason kinds of a human ask: only a human can act.
const (
	CheckGoalConflict = "goal_conflict"
	CheckSpend        = "spend_above_policy"
	CheckPolicyClass  = "change_needs_human_approval"
	CheckAccess       = "access_factory_lacks"
)

// The reason kinds of a check-in that failed: the factory's own failure,
// not a stop only a human can act on. Its cap on time or calls, or an
// answer it could not give in a readable shape.
const (
	CheckTimeCap    = "checkin_time_cap"
	CheckCallCap    = "checkin_call_cap"
	CheckUnreadable = "checkin_unreadable"
)

// checkinFailedKind says kind is a check-in that failed.
func checkinFailedKind(kind string) bool {
	return kind == CheckTimeCap || kind == CheckCallCap || kind == CheckUnreadable
}

// stopFamily is the kind the repeat guard compares: a stop recorded before
// the failures had kinds of their own carries spend on a cap and no kind on
// an unreadable answer.
func stopFamily(kind string) string {
	switch kind {
	case CheckTimeCap, CheckCallCap:
		return CheckSpend
	case CheckUnreadable:
		return ""
	}
	return kind
}

// checkinSpendKind says kind is a check-in stop on the card's spend or on a
// cap of the check-in itself, whose answer buys the session: a
// run recorded before the caps had kinds of their own carries CheckSpend
// on them.
func checkinSpendKind(kind string) bool {
	return kind == CheckSpend || kind == CheckTimeCap || kind == CheckCallCap
}

// CheckFinding is one finding the check-in judges: its text exactly as the
// review, the session's stop lines or a change request raised it, where it
// came from, and how many earlier check-ins confirmed or dropped it. Its
// place in the ask is its stable short id (findingKey), which the statement
// names beside the text and the answer echoes instead of the wording.
type CheckFinding struct {
	Text           string `json:"text"`
	Source         string `json:"source"`
	PriorConfirmed int    `json:"prior_confirmed,omitempty"`
	PriorDropped   int    `json:"prior_dropped,omitempty"`
	// Group is the id of the earlier finding this one already counts under
	// (see PriorFinding); "" when it counts under none.
	Group string `json:"group,omitempty"`
}

// PriorFinding is an earlier finding the check-ins judged, with every
// verdict given on it and on the findings they named as repeats of it. Its
// id is the finding id (findingID) of its first wording.
type PriorFinding struct {
	ID        string `json:"id"`
	Text      string `json:"text"`
	Confirmed int    `json:"confirmed,omitempty"`
	Dropped   int    `json:"dropped,omitempty"`
}

// CheckVerdict is the check-in's verdict on one finding, keyed by its text
// on the review beside the adjudications. Evidence is what a drop stands
// on, as code read it, and Why the sentence the check-in gave with it;
// Round is the round of the review the verdict rode.
type CheckVerdict struct {
	State    string `json:"state"`
	Evidence string `json:"evidence,omitempty"`
	Why      string `json:"why,omitempty"`
	Round    int    `json:"round,omitempty"`
	// Repeats is the id of the earlier finding (PriorFinding) the check-in
	// named this one a repeat of.
	Repeats string `json:"repeats,omitempty"`
}

// CheckInAsk is what the workflow hands the session's activity: the moment
// the check-in runs at, the findings to judge, and the review and the gates
// that raised them. ParentSession is the session whose record the check-in
// reads: its pod copy sits at /workspace/.factory/sessions/<ParentSession>.jsonl.
type CheckInAsk struct {
	Moment        string
	ParentSession string
	Findings      []CheckFinding
	// Priors are the earlier findings a finding may name as repeated.
	Priors   []PriorFinding `json:",omitempty"`
	Review   *Review
	Gates    *GateResults
	Trip     *TripReport `json:",omitempty"`
	Messages []string    `json:",omitempty"`
	Stop     string      `json:",omitempty"`
	// Replan: the session's card can be cut (cuttable), so the decision
	// replan is offered
	Replan bool `json:",omitempty"`
	// Close: code measures that the session changed nothing and its card
	// can close (closeOffered), so the decision close is offered
	Close bool `json:",omitempty"`
	// PR is the card's pull request and its gate facts (checkinPRFacts):
	// nil when the card holds none. The statement names them, and the
	// standing rule that the gate's trigger stays owed even on a
	// changeless round.
	PR        *CheckInPRFacts `json:",omitempty"`
	Pace      *Pace           `json:"-"`
	CostState *CostState      `json:"-"`
	// Conflict is Forgejo's refusal to merge main into the head the
	// session starts on (standingConflict): while it stands no reverify is
	// offered, which would take the head into the same refusal.
	Conflict string `json:"-"`
}

// Pace is how far the card has come against what it has: its changed lines
// against the bound, its spend against the budget, and its time. Lines < 0
// means not measured.
type Pace struct {
	Lines, BoundLines                            int
	SpentEUR, BudgetEUR                          float64
	ReserveEUR                                   float64 // the gate reserve a session's room holds out
	SpentMinutes, LeftMinutes, Attempt, Sessions int
}

// Line is the pace as the statement's one sentence.
func (p Pace) Line() string {
	lines := "changed lines are not measured at this moment"
	if p.Lines >= 0 {
		lines = fmt.Sprintf("%d changed lines so far against its bound of %d", p.Lines, p.BoundLines)
	}
	return fmt.Sprintf("Pace of the card: %s; %s EUR spent, %s left; %d minutes of agent time spent, %d left; session %d of %d.",
		lines, textutil.EUR(p.SpentEUR), textutil.EUR(max(0, policy.SessionHeadroom(p.BudgetEUR-p.SpentEUR, p.ReserveEUR))), p.SpentMinutes, max(0, p.LeftMinutes), p.Attempt, p.Sessions)
}

// CheckInOutcome is the check-in's answer: the decision, the reason and its
// kind when only a human can act, the handover note for the next session's
// brief, the verdicts by finding text, the remarks that blocked nothing,
// and the conversation's own record.
type CheckInOutcome struct {
	Decision   string
	ReasonKind string
	// Cap is the time a check-in stopped at had (its time cap), 0 for any
	// other stop.
	Cap      time.Duration `json:"cap,omitempty"`
	Reason   string
	Guidance string `json:",omitempty"`
	Handover string
	Verdicts map[string]CheckVerdict
	Remarks  []string       `json:",omitempty"`
	Record   *CheckInRecord `json:",omitempty"`
	// Findings and Review are the work state a stop carries when no
	// judgment ran: the ask's findings and the last review verdict, so a
	// fabricated stop names the work, not the spend alone
	Findings []CheckFinding `json:",omitempty"`
	Review   *Review        `json:",omitempty"`
}

// CheckInRecord is one check-in's record for the timeline: the model under
// its alias, the session and the parent session whose record it read, the
// moment, the sizes of the statement and the tail, every call with its
// result size, and the cost and duration of the whole conversation.
type CheckInRecord struct {
	Model          string        `json:"model"`
	Session        string        `json:"session"`
	ParentSession  string        `json:"parent_session"`
	Moment         string        `json:"moment"`
	StatementBytes int           `json:"statement_bytes"`
	TailBytes      int           `json:"tail_bytes"`
	Calls          []CheckCall   `json:"calls,omitempty"`
	ToolCalls      int           `json:"tool_calls"`
	Decision       string        `json:"decision"`
	ReasonKind     string        `json:"reason_kind"`
	Reason         string        `json:"reason"`
	Guidance       string        `json:"guidance,omitempty"`
	CostEUR        float64       `json:"cost_eur"`
	Duration       time.Duration `json:"duration"`
}

// CheckCall is one call of the check-in's conversation, a model call or a
// tool's execution, with the size of what came back.
type CheckCall struct {
	Name        string        `json:"name"`
	Args        string        `json:"args,omitempty"`
	ResultBytes int           `json:"result_bytes"`
	Duration    time.Duration `json:"duration"`
}

// applyVerdictGuards carries the two guards no prompt holds. A finding
// dropped again after an earlier drop, and a finding confirmed as many
// times as sessions grants fresh sessions, go to the hand-up. The first
// upgrade wins, and its reason names it. ok says the verdicts stand.
func applyVerdictGuards(findings []CheckFinding, verdicts map[string]CheckVerdict, sessions int) (human string, ok bool) {
	for _, f := range findings {
		v, answered := verdicts[f.Text]
		if !answered || human != "" {
			continue
		}
		switch {
		case v.State == CheckDropped && f.PriorDropped > 0:
			human = "re-raised after a drop"
		case v.State == CheckConfirmed && f.PriorConfirmed >= sessions:
			human = fmt.Sprintf("confirmed %d times", f.PriorConfirmed)
		}
	}
	return human, human == ""
}

// CheckinStatement builds the check-in's opening statement: the trip or
// the stop, the handover note's bound and the decisions the answer tool's
// schema does not describe, the findings with their history, the review
// and the gates that raised them, the parent session's tail, and the
// budget left.
func CheckinStatement(ask *CheckInAsk, tail []byte, callsLeft int, eurLeft float64, handoverCap int) string {
	var b strings.Builder
	switch ask.Moment {
	case CheckInSession:
		if ask.Trip.Detector == TripCheckIn {
			fmt.Fprintf(&b, "The factory paused session %s for a scheduled check. No detector found trouble.\n", ask.ParentSession)
		} else {
			fmt.Fprintf(&b, "The factory paused session %s. The detector %s found: %s.\n", ask.ParentSession, ask.Trip.Detector, ask.Trip.Detail)
		}
		fmt.Fprintf(&b, "The field `handover` holds at most %d characters.\n", handoverCap)
		if ask.Replan {
			b.WriteString("replan: the session stops, its work is pushed and kept, and the planner cuts the card's remaining work into smaller cards, the first of which lands what the branch holds. guidance may name the parts.\n")
		}
		if ask.Close {
			b.WriteString("close: the session changed no file. Decide close when the card needs no change, because its fault is gone or its work is already on main. The session stops, and the card ends closed. Write the evidence in `reason`.\n")
		}
		if len(ask.Messages) > 0 {
			b.WriteString("Guidance delivered to the agent this session:\n")
			for _, m := range ask.Messages {
				fmt.Fprintf(&b, "- %s\n", m)
			}
		}
		if ask.Trip.Stuck != "" {
			// the kind only: the trip's detail can quote the agent's call
			if k := ask.Trip.Detector; k == TripFlipFlop || k == TripChurn {
				fmt.Fprintf(&b, "Stuck rule: after a message, the %s detector tripped.\n", k)
			} else {
				fmt.Fprintf(&b, "Stuck rule: after the message, the %s detector tripped with no file written since.\n", k)
			}
			if ask.Trip.Climbs {
				b.WriteString("- on this trip a handover moves the work to the stronger model, with your note as its next instruction.\n")
			} else {
				b.WriteString("- on this trip a handover ends the session, and the next session starts from your note.\n")
			}
		}
		if ask.Trip.Detector == TripSize {
			b.WriteString("The size trip asks: will the rest of the card fit its bound, budget and time? Answer continue if it will, with guidance if the agent should wrap up.")
			if ask.Replan {
				b.WriteString(" Answer replan if it will not.")
			}
			b.WriteString("\n")
		}
		if ask.Trip.Detector == TripAgentCut {
			b.WriteString("The agent asks to cut the card. Answer replan if the cut holds. Answer continue, with its guidance, if the card should finish as one card.\n")
		}
		if ask.Trip.Detector == TripAgentClose {
			if ask.Close {
				b.WriteString("The agent asks to close the card. Answer close if the record and the repository show that the card needs no change. Answer continue, with its guidance, if the card needs a change.\n")
			} else {
				b.WriteString("The agent asks to close the card, but the session changed files, so the card cannot close. Answer continue, with its guidance.\n")
			}
		}
		b.WriteString("The agent's report per finding is the last message in its record: what it fixed, disputed or left open.\n\n")
	case CheckInDead:
		fmt.Fprintf(&b, "Session %s ended without a result: %s.\n", ask.ParentSession, ask.Stop)
		fmt.Fprintf(&b, "The field `handover` holds at most %d characters. The agent's report per finding is the last message in its record.\n\n", handoverCap)
	default:
		fmt.Fprintf(&b, "The field `handover` holds at most %d characters.\n", handoverCap)
		if slices.Contains(askDecisions(ask), ActReverify) {
			b.WriteString("reverify: every finding drops and the head is verified again.\n")
		}
		b.WriteString("\n")
		if ask.Conflict != "" {
			fmt.Fprintf(&b, "The pull request does not merge into main: %s.\n\n", ask.Conflict)
		}

		b.WriteString("Findings:\n")
		for i, f := range ask.Findings {
			fmt.Fprintf(&b, "%s: %s (from %s)\n", findingKey(i), f.Text, f.Source)
			switch {
			case f.PriorConfirmed == 1:
				b.WriteString("   confirmed once before\n")
			case f.PriorConfirmed > 1:
				fmt.Fprintf(&b, "   confirmed %d times before\n", f.PriorConfirmed)
			}
			if f.PriorDropped > 0 {
				b.WriteString("   dropped before: keep it dropped only against new evidence\n")
			}
		}
		b.WriteString("\n")

		if len(ask.Priors) > 0 {
			b.WriteString("Earlier findings, judged before:\n")
			for _, p := range ask.Priors {
				fmt.Fprintf(&b, "%s: %s (confirmed %d, dropped %d)\n", p.ID, p.Text, p.Confirmed, p.Dropped)
			}
			b.WriteString("\n")
		}

		if ask.Review != nil {
			fmt.Fprintf(&b, "The review that raised them (verdict %s):\n%s\n\n", ask.Review.Verdict, ask.Review.Summary)
		}
		if ask.Gates != nil {
			g := ask.Gates
			b.WriteString("The gates:\n")
			fmt.Fprintf(&b, "- risk class %s is %s", g.Policy.Class, g.Policy.Outcome)
			if g.Policy.MergeRule != "" {
				fmt.Fprintf(&b, " (merge rule %s)", g.Policy.MergeRule)
			}
			b.WriteString("\n")
			if g.Reproduction.Ran {
				fmt.Fprintf(&b, "- reproduction %q exited %d at the head\n", g.Reproduction.Command, g.Reproduction.Exit)
			} else {
				b.WriteString("- no reproduction command\n")
			}
			if g.ChecksPassed {
				b.WriteString("- checks green\n\n")
			} else {
				b.WriteString("- checks not green\n\n")
			}
		}
	}
	if ask.Pace != nil {
		b.WriteString(ask.Pace.Line() + "\n\n")
	}
	if ask.CostState != nil {
		fmt.Fprintf(&b, "Cost and state: %s\n\n", ask.CostState.Line())
	}
	if ask.PR != nil {
		if ask.PR.GateTrigger {
			fmt.Fprintf(&b, "The card's pull request #%d: its checks are %s, and it is the plan's criteria-gate trigger: its merge press runs the plan's criteria gate on its head.\n",
				ask.PR.Number, checksWord(ask.PR.Checks))
			b.WriteString("Closing this card without its pull request leaves the plan's criteria to the gate's run on main once every card of the plan has ended, without this pull request's work.\n\n")
		} else {
			fmt.Fprintf(&b, "The card's pull request #%d: its checks are %s, and it is not the plan's criteria-gate trigger.\n\n",
				ask.PR.Number, checksWord(ask.PR.Checks))
		}
	}
	if len(tail) > 0 {
		// the session moment tails the live session's own record, which no
		// push copied into the pod; the other moments' parents sit there
		if ask.Moment == CheckInSession {
			fmt.Fprintf(&b, "The live session's record so far, its tail:\n<<<SESSION-TAIL>>>\n%s\nSESSION-TAIL>>>\n\n", tail)
		} else {
			fmt.Fprintf(&b, "The parent session's whole record sits at /workspace/.factory/sessions/%s.jsonl; its tail:\n<<<SESSION-TAIL>>>\n%s\nSESSION-TAIL>>>\n\n", ask.ParentSession, tail)
		}
	} else {
		b.WriteString("The parent session's record is absent.\n\n")
	}
	fmt.Fprintf(&b, "calls left %d, %s EUR left in the project's judgment budget this month", callsLeft, textutil.EUR(eurLeft))
	return b.String()
}

// cutHandover keeps at most cap runes of the handover note, cut on a rune
// boundary: a note over the cap is cut, never dropped.
func cutHandover(s string, cap int) string {
	r := []rune(s)
	if len(r) <= cap {
		return s
	}
	return string(r[:cap])
}

// The factoryd side of the check-in's own waits and caps, mirroring the
// worker's (cmd/agent-worker/checkin.go): how long a brief or record
// delivery retries while the worker's endpoint is still coming up, and one
// workspace tool's bound with the transport's slack.
const (
	checkinBriefWait   = 10 * time.Minute
	checkinToolTimeout = harness.CheckinToolTimeout + time.Minute
)

// CutTail keeps the record's last n bytes, advanced past the partial line
// the cut lands in, so the tail starts where a line does.
func CutTail(b []byte, n int) []byte {
	if len(b) <= n {
		return b
	}
	cut := len(b) - n
	if i := bytes.IndexByte(b[cut:], '\n'); i >= 0 {
		cut += i + 1
	}
	return b[cut:]
}

// argInt reads a tool argument the model answered as a JSON number.
func argInt(a any) int {
	f, _ := a.(float64)
	return int(f)
}

// checkinChat is the check-in's model: one call of the alias on the task's
// account. The production client is CheckinGateway; tests script answers.
type checkinChat interface {
	Call(ctx context.Context, taskID, alias string, in CheckinRequest) (CheckinResponse, error)
}

// podTools runs one tool of the check-in in the session's pod: the output,
// whether it was cut, and an error the conversation shows the model.
type podTools interface {
	Tool(ctx context.Context, name string, args map[string]any) (string, bool, error)
}

// CheckinRequest is one call of the check-in's conversation: the system
// persona, the conversation so far as the user turn, the tools, and
// tool_choice when the call forces one of them.
type CheckinRequest struct {
	System     string
	Input      string
	Tools      []CheckinTool
	ToolChoice any
}

// CheckinResponse is the model's answer: its text, or the one tool call it
// wants answered next, and the call's estimated cost.
type CheckinResponse struct {
	Text     string
	ToolName string
	ToolArgs map[string]any
	// ToolErr and ToolRaw are the parse error and the raw text of a tool
	// call whose arguments were not one JSON object; the loop scrubs them
	// before the model or the record sees them.
	ToolErr, ToolRaw string
	UsageEUR         float64
	// Cut is the output limit an answer stopped at (finish_reason
	// length), as the gateway named it; 0 for an answer that ended.
	Cut int
}

// CheckinTool is one tool the check-in may call, in the OpenAI form.
type CheckinTool = OperatorTool

// momentDecisions is one moment's closed decision vocabulary, derived the
// way the rungs' decisionEnum is: the names of the actions the moment
// offers — from the rungs' one action list (Offered) — plus hand_up. The
// session moment offers continue (with its guidance) and a handover,
// replan while the ask offers it; the gate a handover and the reverify
// that drops every finding; the dead one a handover alone.
func momentDecisions(moment string, replan bool) []string {
	var offered []string
	switch moment {
	case CheckInSession:
		offered = []string{ActContinue, CheckHandover}
		if replan {
			offered = append(offered, CheckReplan)
		}
	case CheckInDead:
		offered = []string{CheckHandover}
	default:
		offered = []string{CheckHandover, ActReverify}
	}
	return append(offered, RungHandUp)
}

// askDecisions are the decisions ask offers: its moment's, without the
// reverify while a merge conflict stands on the head, as the action table
// refuses it (conflictRefusal), and with close where code measures that
// the session changed nothing (Close).
func askDecisions(ask *CheckInAsk) []string {
	out := momentDecisions(ask.Moment, ask.Replan)
	if ask.Close && ask.Moment == CheckInSession {
		out = slices.Insert(out, len(out)-1, ActClose)
	}
	if ask.Conflict != "" {
		out = slices.DeleteFunc(out, func(d string) bool { return d == ActReverify })
	}
	return out
}

// checkReasonKinds are the moments' closed reason-kind vocabulary: the
// shapes of a stop only a human can act on. A hand_up names one of them,
// and any other decision answers "", which the enum holds.
var checkReasonKinds = []string{"", CheckGoalConflict, CheckSpend, CheckPolicyClass, CheckAccess}

// reasonKindMeanings say what each reason kind holds, as the code that
// reads it acts on it: a goal conflict and missing access go to a human
// with no rung's decision (humanOnlyReasons), a spend's answer buys the
// next session (checkinSpendKind), and a change of a guarded class opens
// the policy-class case (CaseKindOf).
var reasonKindMeanings = map[string]string{
	CheckGoalConflict: "the goal contradicts the plan.",
	CheckSpend:        "the next session costs more than the card may spend.",
	CheckPolicyClass:  "the change touches a human-only path.",
	CheckAccess:       "the factory lacks needed access.",
}

// checkVerdicts is the closed verdict vocabulary of a finding's verdict.
var checkVerdicts = []string{CheckConfirmed, CheckDropped, CheckRemark}

// enumCheck refuses value unless the closed enum of holds it, naming the
// kind, the value and the allowed values. It closes the moments' answers
// (parseCheckinAnswer).
func enumCheck(kind, value string, of []string) error {
	if slices.Contains(of, value) {
		return nil
	}
	allowed := slices.DeleteFunc(slices.Clone(of), func(v string) bool { return v == "" })
	return fmt.Errorf("unknown %s %q; allowed: %s", kind, value, strings.Join(allowed, ", "))
}

// CheckinAnswerTool is the answer tool's name: every check-in call posts
// it beside the evidence tools, and the last call forces it with
// tool_choice, so the answer arrives as its arguments against a schema.
const CheckinAnswerTool = "answer"

// ForcedToolChoice is tool_choice in its named-function form: the call
// answers through the named tool and through nothing else.
func ForcedToolChoice(name string) map[string]any {
	return map[string]any{"type": "function", "function": map[string]any{"name": name}}
}

// The moments' answer tools, derived from their answer types: a session
// or a dead session's moment answers a sessionAnswer, a gate's the whole
// checkinAnswer with its findings.
var (
	sessionAnswerTool = prompts.AnswerTool(reflect.TypeFor[sessionAnswer]())
	gateAnswerTool    = prompts.AnswerTool(reflect.TypeFor[checkinAnswer]())
)

// momentAnswerSchema is the moments' answer schema on the moment's own
// vocabulary: the decision and the reason kind closed enums, the verdicts
// closed where findings are judged and repeats closed to the earlier
// findings' ids, absent with none.
func momentAnswerSchema(ask *CheckInAsk) map[string]any {
	decisions := askDecisions(ask)
	tool := gateAnswerTool
	if ask.Moment == CheckInSession || ask.Moment == CheckInDead {
		tool = sessionAnswerTool
	}
	tool = tool.WithEnum("decision", decisions).WithEnum("reason_kind", checkReasonKinds)
	if ask.Moment == CheckInGate {
		ids := make([]string, len(ask.Priors))
		for i, p := range ask.Priors {
			ids[i] = p.ID
		}
		tool = tool.WithEnum("findings.verdict", checkVerdicts).WithEnum("findings.repeats", ids)
	}
	var meanings []string
	for _, d := range decisions {
		if m, ok := decisionMeanings[d]; ok {
			meanings = append(meanings, d+": "+m)
		}
	}
	props := tool.Parameters["properties"].(map[string]any)
	props["decision"].(map[string]any)["description"] = strings.Join(meanings, " ")
	kinds := []string{"On hand_up only."}
	for _, k := range checkReasonKinds[1:] {
		kinds = append(kinds, k+": "+reasonKindMeanings[k])
	}
	props["reason_kind"].(map[string]any)["description"] = strings.Join(kinds, " ")
	return tool.Parameters
}

// decisionMeanings describes the decisions the statement does not: the
// answer's description names only the decisions its check-in offers.
var decisionMeanings = map[string]string{
	ActContinue:   "the session runs on, and the agent takes your guidance as its next instruction.",
	CheckHandover: "the session stops and the next one starts from your note.",
	RungHandUp:    "only a human can act.",
}

// MomentAnswerTool is the answer tool the check-in's calls post.
func MomentAnswerTool(ask *CheckInAsk) CheckinTool {
	return CheckinTool{Name: CheckinAnswerTool, Description: "the check-in's final answer, one JSON object as this tool's arguments",
		Parameters: momentAnswerSchema(ask)}
}

// CheckinTools is the tool list the statement names: the transcript and the
// card factoryd answers, the workspace through the pod.
var CheckinTools = []CheckinTool{
	{Name: "transcript_search", Description: "search the session's record for lines holding a text, exact and case-sensitive",
		Parameters: toolSchema(map[string]any{"query": toolArg("the text to find")}, "query")},
	{Name: "transcript_read", Description: "read a span of the session's record by event number",
		Parameters: toolSchema(map[string]any{"from": map[string]any{"type": "integer"}, "to": map[string]any{"type": "integer"}}, "from", "to")},
	{Name: "card_facts", Description: "the card's steps and flags, then its budget, spend, attempt and sessions, and the head of the work-in-progress push when one landed", Parameters: toolSchema(nil)},
	{Name: "card_step", Description: "one step of the card in full, by the number its line starts with",
		Parameters: toolSchema(map[string]any{"step": map[string]any{"type": "integer", "minimum": 1, "description": "the step's number"}}, "step")},
	{Name: "gates", Description: "the gates' full results", Parameters: toolSchema(nil)},
	{Name: "read_file", Description: "read a file of the repository by its path, as grep prints it",
		Parameters: toolSchema(map[string]any{"path": toolArg("the file's path in the repository, or absolute under /workspace")}, "path")},
	{Name: "grep", Description: "git grep the repository at a ref for a fixed string as a whole word, no regex, under a first line naming the commit of each ref it searched",
		Parameters: toolSchema(map[string]any{"pattern": toolArg("the fixed string"), "ref": toolArg("head or main"), "path": toolArg("a path prefix")}, "pattern")},
	{Name: "git_log", Description: "the workspace's history; only -n, --oneline and -- <path> are allowed",
		Parameters: toolSchema(map[string]any{"args": toolArg("the arguments as one string")}, "args")},
	{Name: "cluster_facts", Description: "what the cluster did to a session of this card (session, default the one you check) or the platform's incidents of a window (since, until, RFC 3339, at most 24 hours)",
		Parameters: toolSchema(map[string]any{"session": toolArg("a session's ID of this card"), "since": toolArg("the window's start, RFC 3339"), "until": toolArg("the window's end, RFC 3339")})},
}

// toolShape lists the named tool's parameters, the required ones marked.
func toolShape(tools []CheckinTool, name string) string {
	for _, t := range tools {
		if t.Name != name {
			continue
		}
		params, _ := t.Parameters.(map[string]any)
		props, _ := params["properties"].(map[string]any)
		required, _ := params["required"].([]string)
		names := slices.Sorted(maps.Keys(props))
		for i, n := range names {
			if slices.Contains(required, n) {
				names[i] = n + " (required)"
			}
		}
		if len(names) == 0 {
			return "no parameters"
		}
		return strings.Join(names, ", ")
	}
	return "see the tool list"
}

func toolArg(description string) map[string]any {
	return map[string]any{"type": "string", "description": description}
}

func toolSchema(props map[string]any, required ...string) map[string]any {
	s := map[string]any{"type": "object"}
	if len(props) > 0 {
		s["properties"] = props
	}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

// checkinAnswerFinding is one finding's verdict as the model answers it:
// named by the finding's id when it echoes one, with the text beside it,
// its verdict, and the id of an earlier finding it repeats.
type checkinAnswerFinding struct {
	ID      string `json:"id,omitempty" desc:"the finding's id in the findings list, f1 on down"`
	Text    string `json:"text,omitempty"`
	Repeats string `json:"repeats,omitempty" desc:"the id of an earlier finding that this one repeats in other words"`
	verdictCitation
}

// sessionAnswer is a session or a dead session's moment's final answer.
type sessionAnswer struct {
	Decision   string `json:"decision"`
	Guidance   string `json:"guidance,omitempty" desc:"on continue, the exact instruction the agent takes next. Without it, the session runs on as it is. On replan, the parts of the cut."`
	ReasonKind string `json:"reason_kind,omitempty"`
	Reason     string `json:"reason,omitempty" desc:"why you decided, in one sentence. A hand_up and a replan need it. A human reads it on a hand_up, the planner on a replan, and the agent on a continue after its cut request."`
	Handover   string `json:"handover,omitempty" desc:"the note the next session starts from. A handover needs it."`
}

// checkinAnswer is the final answer's JSON shape: a gate's moment judges
// the findings beside it.
type checkinAnswer struct {
	sessionAnswer
	Findings []checkinAnswerFinding `json:"findings,omitempty"`
}

// findingKey is one finding's stable short id: its place in the ask, f1 on
// down. The statement names it beside the text and the answer echoes it, so
// a verdict never turns on a long finding's wording.
func findingKey(i int) string { return fmt.Sprintf("f%d", i+1) }

// foldFindingText folds a finding's text for the parser's last resort: case
// and every run of whitespace and punctuation become one space, so a
// verdict that re-punctuates or re-spaces the finding still names it. A
// reworded finding still needs its id.
func foldFindingText(s string) string {
	return strings.Join(strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}), " ")
}

// maxShellTimeoutMS is the shell tool's timeout ceiling in milliseconds:
// no command the guides or the check-in's guidance prescribe may ask for
// more.
const maxShellTimeoutMS = 600000

// clampShellTimeouts folds a guidance's named shell timeouts to the tool's
// 600000 ms ceiling: a guidance that says more than the tool can run
// steers no one, so the guard holds it where the answer lands, whatever
// the model wrote.
var shellTimeoutRe = regexp.MustCompile(`(\d{4,})\s*(ms|milliseconds?)`)

func clampShellTimeouts(guidance string) string {
	return shellTimeoutRe.ReplaceAllStringFunc(guidance, func(m string) string {
		groups := shellTimeoutRe.FindStringSubmatch(m)
		n, err := strconv.Atoi(groups[1])
		if err != nil || n <= maxShellTimeoutMS {
			return m
		}
		return strconv.Itoa(maxShellTimeoutMS) + " " + groups[2]
	})
}

// parseCheckinAnswer reads the model's final answer against the ask: the
// moment's decisions, the reason kinds and every verdict held to their
// closed enums, each refusal naming what broke; at the session moment a
// continue's guidance when it is what steers (a guidance the answer
// carries but leaves blank), a handover's note and a replan's reason
// (replan only where the ask offers it), and at the gate a verdict for
// every finding the ask named, by its id, by its text exactly, or by its
// text with whitespace and punctuation folded, none for a finding it did
// not. Every verdict lands keyed by the ask's own text, whatever wording
// the answer carried.
func parseCheckinAnswer(text string, ask *CheckInAsk) (checkinAnswer, error) {
	var a checkinAnswer
	if err := json.Unmarshal([]byte(text), &a); err != nil {
		return a, fmt.Errorf("not one JSON object: %v", err)
	}
	if err := enumCheck("decision", a.Decision, askDecisions(ask)); err != nil {
		return a, err
	}
	if err := enumCheck("reason_kind", a.ReasonKind, checkReasonKinds); err != nil {
		return a, err
	}
	switch {
	case a.Decision == RungHandUp && a.ReasonKind == "":
		return a, fmt.Errorf("a hand_up needs its `reason_kind`: %s", strings.Join(checkReasonKinds[1:], ", "))
	case a.Decision == RungHandUp && strings.TrimSpace(a.Reason) == "":
		return a, fmt.Errorf("a hand_up needs its `reason`: why only a human can act, in one sentence for a human")
	case a.Decision == CheckHandover && strings.TrimSpace(a.Handover) == "":
		// a note-less handover is the shape of a refused call (checkinLive)
		return a, fmt.Errorf("a handover needs the note to the next session")
	}
	if ask.Moment == CheckInSession {
		var fields struct {
			Guidance *string `json:"guidance"`
		}
		// the same text parsed above, so this cannot fail; a shadow struct
		// tells a blank guidance from an absent one
		_ = json.Unmarshal([]byte(text), &fields)
		if a.Decision == ActContinue && fields.Guidance != nil && strings.TrimSpace(a.Guidance) == "" {
			return a, fmt.Errorf("a continue that steers needs its guidance")
		}
		a.Guidance = clampShellTimeouts(a.Guidance)
		if a.Decision == CheckReplan && strings.TrimSpace(a.Reason) == "" {
			return a, fmt.Errorf("a replan needs its reason")
		}
		if a.Decision == ActClose && strings.TrimSpace(a.Reason) == "" {
			return a, fmt.Errorf("a close needs its reason")
		}
	}
	byID := make(map[string]string, len(ask.Findings))
	byText := make(map[string]bool, len(ask.Findings))
	byFold := make(map[string]string, len(ask.Findings))
	for i, f := range ask.Findings {
		byID[findingKey(i)] = f.Text
		byText[f.Text] = true
		folded := foldFindingText(f.Text)
		if _, dup := byFold[folded]; !dup {
			byFold[folded] = f.Text
		}
	}
	seen := make(map[string]bool, len(a.Findings))
	for i := range a.Findings {
		answered := a.Findings[i]
		canonical, known := byID[strings.ToLower(strings.TrimSpace(answered.ID))]
		if !known && byText[answered.Text] {
			canonical, known = answered.Text, true
		}
		if !known {
			canonical, known = byFold[foldFindingText(answered.Text)]
		}
		if !known {
			name := answered.Text
			if name == "" {
				name = answered.ID
			}
			return a, fmt.Errorf("unknown finding %q", name)
		}
		if err := enumCheck("verdict", answered.Verdict, checkVerdicts); err != nil {
			return a, err
		}
		key := findingKey(slices.IndexFunc(ask.Findings, func(f CheckFinding) bool { return f.Text == canonical }))
		if fault := verdictFault(&answered.verdictCitation); fault != "" {
			return a, fmt.Errorf("finding %s: %s", key, fault)
		}
		a.Findings[i].verdictCitation = answered.verdictCitation
		if repeats := strings.ToLower(strings.TrimSpace(answered.Repeats)); repeats != "" {
			if !slices.ContainsFunc(ask.Priors, func(p PriorFinding) bool { return p.ID == repeats }) {
				return a, fmt.Errorf("unknown repeats %q; %s", answered.Repeats, priorIDs(ask.Priors))
			}
			a.Findings[i].Repeats = repeats
		}
		a.Findings[i].Text = canonical
		seen[canonical] = true
	}
	for _, f := range ask.Findings {
		if !seen[f.Text] {
			return a, fmt.Errorf("no verdict for %q", f.Text)
		}
	}
	return a, nil
}

// policyClassFault checks at the call a hand_up whose reason kind is
// change_needs_human_approval: the card's change touches a path of a risk
// class the policy reserves for a human, the policy's classes being data
// (policy.Risk.HumanClasses). A change that touches none, or paths code
// could not read, refuses the kind and names the other reason kinds.
func (r *session) policyClassFault(ctx context.Context, tools podTools, a *checkinAnswer) error {
	if a.Decision != RungHandUp || a.ReasonKind != CheckPolicyClass {
		return nil
	}
	other := textutil.AndList([]string{CheckGoalConflict, CheckSpend, CheckAccess})
	out, _, err := tools.Tool(ctx, worker.EvidencePathsTool, nil)
	if err != nil {
		return fmt.Errorf("`reason_kind` %s could not be checked: %v. Name what else only a human can act on: %s, or answer another decision.", CheckPolicyClass, err, other)
	}
	var paths []string
	for _, p := range strings.Split(out, "\n") {
		if p = strings.TrimSpace(p); p != "" {
			paths = append(paths, p)
		}
	}
	if len(r.cfg.Policy().Document.Risk.HumanPaths(paths)) == 0 {
		return fmt.Errorf("`reason_kind` %s: the card's change touches no path of a class the policy reserves for a human. Name what else only a human can act on: %s, or answer another decision.", CheckPolicyClass, other)
	}
	return nil
}

// priorIDs names the ids a finding may repeat, for the refusal of an id
// that is none of them.
func priorIDs(priors []PriorFinding) string {
	if len(priors) == 0 {
		return "there are no earlier findings, so leave repeats out"
	}
	ids := make([]string, len(priors))
	for i, p := range priors {
		ids[i] = p.ID
	}
	return "earlier findings you may name: " + strings.Join(ids, ", ")
}

// RunCheckin drives the check-in's conversation: the statement opens it,
// each model call is executed as the tool it asks for until a final answer
// arrives, and the guards turn that into the outcome. A provider that
// refuses every call ends it as a handover with no note and no verdicts —
// the round runs as if no check-in existed. An answer the runner cannot
// read gets one repair round and then fails the check-in
// (checkin_unreadable). Every call posts the answer tool beside the
// evidence tools; the last call posts only it and forces it with
// tool_choice, so the answer arrives as its arguments against the moment's
// schema. A call of the answer tool is the answer, parsed wherever it
// comes; any other tool asked for on the last call is the call cap's stop
// (checkin_call_cap).
// The last call comes at the call cap or once an evidence call as long as
// the longest so far would not end before the answer is due, whichever is
// first, and an evidence call still running when the answer is due is
// cut. An answer call the cap cuts fails it at its time cap
// (checkin_time_cap). Every call lands in the record.
func (r *session) RunCheckin(ctx context.Context, taskID, alias string, ask *CheckInAsk, parent []byte, chat checkinChat, tools podTools, callsLeft int, eurLeft float64, sessions, handoverCap int, timeCap time.Duration) CheckInOutcome {
	start := time.Now()
	rec := &CheckInRecord{Model: alias, ParentSession: ask.ParentSession, Moment: ask.Moment, TailBytes: len(parent)}
	defer func() { rec.Duration = time.Since(start) }()
	var parsed checkinAnswer
	stop := func(kind, reason string) CheckInOutcome {
		rec.Decision, rec.ReasonKind, rec.Reason = RungHandUp, kind, reason
		return CheckInOutcome{Decision: RungHandUp, ReasonKind: kind, Reason: reason, Record: rec}
	}
	system, err := prompts.Build(CheckinPromptStep(ask.Moment), nil)
	if err != nil {
		return stop(CheckUnreadable, "check-in prompt: "+err.Error())
	}
	end := converse(ctx, chat, tools, taskID, alias, conversation{
		System:    system,
		Statement: CheckinStatement(ask, parent, callsLeft, eurLeft, handoverCap),
		Evidence:  CheckinTools,
		Answer:    MomentAnswerTool(ask),
		Parse: func(text string) error {
			a, err := parseCheckinAnswer(text, ask)
			for i := range a.Findings {
				if err == nil {
					key := "finding " + findingKey(slices.IndexFunc(ask.Findings, func(f CheckFinding) bool { return f.Text == a.Findings[i].Text }))
					err = citeVerdict(ctx, tools, r.scrub, key, &a.Findings[i].verdictCitation)
				}
			}
			if err == nil {
				err = r.policyClassFault(ctx, tools, &a)
			}
			parsed = a
			return err
		},
		CallCap:       callsLeft,
		TimeCap:       timeCap,
		Scrub:         r.scrub,
		RepairPastCap: true,
	})
	rec.StatementBytes = end.StatementBytes
	rec.Calls = end.Calls
	rec.ToolCalls = end.ToolCalls
	rec.CostEUR = end.CostEUR
	switch end.Kind {
	case convTimeCap:
		out := stop(CheckTimeCap, CheckinTimeCapStop(timeCap))
		out.Cap = timeCap
		return out
	case convCallCap:
		return stop(CheckCallCap, checkinCapStop(checkinCallCapStop, fmt.Sprintf("%d calls", callsLeft)))
	case convRefused:
		rec.Decision = CheckHandover
		if at, frozen := ProviderLimitUntil(end.Err); frozen {
			// the class is frozen: the check-in did not run, and the
			// record says so instead of the refusal's own words, so no
			// flag rises on a known block
			rec.Reason = CheckinFrozenReason + at.UTC().Format("15:04") + " UTC"
		} else {
			rec.Reason = CheckinRefusedReason + end.Detail
		}
		return CheckInOutcome{Decision: CheckHandover, Record: rec}
	case convUnreadable:
		return stop(CheckUnreadable, "check-in answer unreadable: "+end.Detail)
	}
	return checkinOutcome(rec, ask, parsed, handoverCap, sessions)
}

// CheckinRefusedReason opens the reason of a check-in whose every call the
// provider refused.
const CheckinRefusedReason = "check-in calls refused: "

// CheckinFrozenReason opens the reason of a check-in the class's freeze
// stopped before its first call: the record names the reset instead of the
// refusal's words, and the digest raises no flag on it (checkinStep marks
// only a CheckinRefusedReason refused).
const CheckinFrozenReason = "not run, the class is frozen until "

// conversation is one forced-call conversation: the persona, the
// statement that opens it, the evidence tools every call posts beside the
// answer tool, the parser of the answer's arguments, and the caps.
type conversation struct {
	System    prompts.Prompt
	Statement string
	Evidence  []CheckinTool
	Answer    CheckinTool
	Parse     func(text string) error
	CallCap   int
	TimeCap   time.Duration
	Scrub     func(string) string
	// RepairPastCap gives a refusal of the forced last call its one repair
	// call past the call cap.
	RepairPastCap bool
	// DueOwnLine puts the calls left and the answer's due time on a line of
	// their own after the statement, which then ends at its own sentence.
	DueOwnLine bool
}

type convKind int

const (
	convAnswered convKind = iota
	convTimeCap
	convCallCap
	convRefused
	convUnreadable
)

// convEnd is how a conversation ended. Detail is the scrubbed text of the
// last refusal or parse error, Refusals every parse error in order, and
// Evidence the evidence calls among Calls. Err is the last Call's own
// error, unscrubbed, when the end is a refusal: it carries the refusal's
// chain, whose named limit's reset the frozen record reads.
type convEnd struct {
	Kind           convKind
	Detail         string
	Err            error
	Refusals       []string
	Calls          []CheckCall
	Evidence       []CheckCall
	ToolCalls      int
	CostEUR        float64
	StatementBytes int
}

// converse drives a conversation: the statement opens it, each evidence
// call the model makes is executed through tools (a tool it was not posted
// is refused, naming the posted ones) until the answer tool's call
// arrives, and the answer is parsed. An answer the parser refuses gets one
// repair round, then ends the conversation unreadable; a refusal on the
// last call ends it at once unless RepairPastCap gives it one repair call
// past the call cap. Every call posts the answer tool beside the evidence
// tools; the last call posts only it and forces it with tool_choice. Any
// other tool asked for on the last call is the call cap's end. The last
// call comes at the call cap or once an evidence call as long as the
// longest so far would not end before the answer is due, whichever is
// first, and an evidence call still running when the answer is due is cut.
// A call the time cap cuts ends it at the time cap. A provider that refuses
// a call ends it refused. Every call lands in the result.
func converse(ctx context.Context, chat checkinChat, tools podTools, taskID, alias string, c conversation) convEnd {
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, c.TimeCap)
	defer cancel()
	var end convEnd
	var longest time.Duration
	due := func() time.Time { return start.Add(CheckinAnswerDue(c.TimeCap, longest)) }
	dueLine := func() string {
		if c.DueOwnLine {
			return DueOwnLine(c.CallCap, time.Until(due()))
		}
		return CheckinDueLine(time.Until(due()))
	}
	conv := c.Statement + dueLine()
	end.StatementBytes = len(conv)
	finish := func(k convKind, detail string, errs ...error) convEnd {
		end.Kind, end.Detail = k, detail
		if len(errs) > 0 {
			end.Err = errs[0]
		}
		return end
	}

	calls, repairs := 0, 0
	told := false
	for {
		if time.Since(start) >= c.TimeCap {
			return finish(convTimeCap, "")
		}
		last := calls >= c.CallCap-1 || time.Until(due()) < longest
		if last && !told {
			told = true
			conv += "\n\nThis is your last call: answer now through the answer tool."
		}
		req := CheckinRequest{System: c.System.Text(), Input: conv}
		callCtx, cancelCall := ctx, context.CancelFunc(func() {})
		if last {
			req.Tools = []CheckinTool{c.Answer}
			req.ToolChoice = ForcedToolChoice(c.Answer.Name)
		} else {
			req.Tools = slices.Concat(c.Evidence, []CheckinTool{c.Answer})
			callCtx, cancelCall = context.WithDeadline(ctx, due())
		}
		calls++
		at := time.Now()
		resp, err := chat.Call(callCtx, taskID, alias, req)
		cancelCall()
		d := time.Since(at)
		longest = max(longest, d)
		end.Calls = append(end.Calls, CheckCall{Name: alias, ResultBytes: len(resp.Text), Duration: d})
		end.CostEUR += resp.UsageEUR
		if err != nil {
			if time.Since(start) >= c.TimeCap {
				return finish(convTimeCap, "")
			}
			if !last && ctx.Err() == nil && !time.Now().Before(due()) {
				continue // the evidence call ran into the answer's reserve
			}
			return finish(convRefused, textutil.OneLine(c.Scrub(err.Error())), err)
		}
		answer := resp.Text
		if resp.ToolName != "" && resp.Cut == 0 {
			if resp.ToolName != c.Answer.Name {
				if last {
					return finish(convCallCap, "")
				}
				args, _ := json.Marshal(resp.ToolArgs)
				at := time.Now()
				var out string
				var cut bool
				var terr error
				if !slices.ContainsFunc(c.Evidence, func(t CheckinTool) bool { return t.Name == resp.ToolName }) {
					terr = fmt.Errorf("%s is not a tool of this conversation; its tools are %s", c.Scrub(resp.ToolName), textutil.AndList(append(toolNames(c.Evidence), c.Answer.Name)))
				} else if resp.ToolErr != "" {
					excerpt := textutil.Truncate(c.Scrub(resp.ToolRaw), 200)
					args = []byte(excerpt)
					terr = fmt.Errorf("the arguments are not one JSON object (%s): %s; call %s again with one JSON object of its parameters: %s",
						c.Scrub(resp.ToolErr), excerpt, resp.ToolName, toolShape(c.Evidence, resp.ToolName))
				} else {
					out, cut, terr = tools.Tool(ctx, resp.ToolName, resp.ToolArgs)
				}
				d := time.Since(at)
				if terr != nil {
					out = "tool error: " + c.Scrub(terr.Error())
				} else if cut {
					out += "\n(output cut)"
				}
				call := CheckCall{Name: resp.ToolName, Args: textutil.Truncate(string(args), 512), ResultBytes: len(out), Duration: d}
				end.Calls = append(end.Calls, call)
				end.Evidence = append(end.Evidence, call)
				end.ToolCalls++
				conv += fmt.Sprintf("\n\ntool %s %s answered:\n%s\n(calls left %d, your answer due within %s)", resp.ToolName, args, out, c.CallCap-calls, max(0, time.Until(due())).Round(time.Second))
				continue
			}
			// the answer tool's arguments are the answer, parsed here and
			// never executed through the pod's tools
			args, _ := json.Marshal(resp.ToolArgs)
			answer = string(args)
		}
		var perr error
		if resp.Cut > 0 {
			perr = &cutAnswerError{resp.Cut}
		} else if perr = c.Parse(answer); perr == nil {
			return finish(convAnswered, "")
		}
		refusal := textutil.OneLine(c.Scrub(perr.Error()))
		end.Refusals = append(end.Refusals, refusal)
		if repairs == 1 || last && !c.RepairPastCap {
			return finish(convUnreadable, refusal)
		}
		repairs++
		conv += "\n\nYour last answer was unreadable: " + strings.TrimSuffix(c.Scrub(perr.Error()), ".") + ". Answer again through the answer tool."
	}
}

// scrub is s through the runner's scrubber, the generic rules alone when it
// has none.
func (r *runnerBase) scrub(s string) string {
	if r.Scrub == nil {
		return redact.New().String(s)
	}
	return r.Scrub.String(s)
}

// CheckinAnswerDue is how long after the check-in starts its answer call
// is due: the time cap less the answer's reserve, twice the longest call so
// far, at least policy.CheckinCallTime, at most half the cap. The answer
// call reads the whole record and runs up to 1.6 times the longest
// evidence call.
func CheckinAnswerDue(timeCap, longest time.Duration) time.Duration {
	return timeCap - min(timeCap/2, max(policy.CheckinCallTime, 2*longest))
}

// DueOwnLine is the line after a statement that ends at its own sentence:
// the calls left and the time left for the answer.
func DueOwnLine(calls int, left time.Duration) string {
	return fmt.Sprintf("\nCalls left %d; your answer is due within %s.", calls, max(0, left).Round(time.Second))
}

// CheckinDueLine closes the statement with the time left for the answer.
func CheckinDueLine(left time.Duration) string {
	return fmt.Sprintf(", your answer due within %s", left.Round(time.Second))
}

// checkinOutcome turns a readable final answer into the outcome: the
// verdicts and remarks as answered, the guards' upgrade to the hand-up
// first, a reverify with a finding left standing a handover, and the
// handover note cut at its cap.
func checkinOutcome(rec *CheckInRecord, ask *CheckInAsk, a checkinAnswer, handoverCap, sessions int) CheckInOutcome {
	verdicts := make(map[string]CheckVerdict, len(a.Findings))
	var remarks []string
	for _, f := range a.Findings {
		verdicts[f.Text] = CheckVerdict{State: f.Verdict, Evidence: f.cited, Why: f.Why, Repeats: f.Repeats}
		if f.Verdict == CheckRemark {
			remarks = append(remarks, f.Text)
		}
	}
	decision := a.Decision
	if human, _ := applyVerdictGuards(withNamedRepeats(ask, a), verdicts, sessions); human != "" && decision != RungHandUp {
		rec.Decision, rec.ReasonKind, rec.Reason = RungHandUp, "", human
		return CheckInOutcome{Decision: RungHandUp, Reason: human, Verdicts: verdicts, Remarks: remarks, Record: rec}
	}
	if decision == ActReverify {
		for _, v := range verdicts {
			if v.State != CheckDropped {
				decision = CheckHandover
				break
			}
		}
	}
	out := CheckInOutcome{Decision: decision, ReasonKind: a.ReasonKind, Reason: a.Reason, Guidance: a.Guidance, Verdicts: verdicts, Remarks: remarks, Record: rec}
	if decision == CheckHandover {
		out.Handover = cutHandover(a.Handover, handoverCap)
	}
	rec.Decision, rec.ReasonKind, rec.Reason, rec.Guidance = out.Decision, out.ReasonKind, out.Reason, out.Guidance
	if line := ask.PR.gateLine(); decision == CheckReplan && line != "" {
		// the record keeps the check-in's words, and the planner reads the
		// card's gate fact from code first
		out.Reason = line + " " + out.Reason
	}
	return out
}

// withNamedRepeats is the ask's findings with each repeat the answer named
// added to their priors: the earlier finding's verdicts count for the new
// wording, unless the finding already counts under it.
func withNamedRepeats(ask *CheckInAsk, a checkinAnswer) []CheckFinding {
	out := slices.Clone(ask.Findings)
	for _, af := range a.Findings {
		if af.Repeats == "" {
			continue
		}
		i := slices.IndexFunc(out, func(f CheckFinding) bool { return f.Text == af.Text })
		j := slices.IndexFunc(ask.Priors, func(p PriorFinding) bool { return p.ID == af.Repeats })
		if i < 0 || j < 0 || out[i].Group == af.Repeats {
			continue
		}
		out[i].PriorConfirmed += ask.Priors[j].Confirmed
		out[i].PriorDropped += ask.Priors[j].Dropped
	}
	return out
}

// CheckinGateway is the production checkinChat: the gateway's chat
// completions under purpose checkin, unstreamed, the answer's first tool
// call read beside its text, or of an answer cut at its limit the limit
// alone. The cost is the response's own figure when the upstream echoes
// one — the ledger books the true cost.
type CheckinGateway struct {
	URL, Token string
	HTTP       *http.Client
}

func (g *CheckinGateway) Call(ctx context.Context, taskID, alias string, in CheckinRequest) (CheckinResponse, error) {
	body := map[string]any{
		"model":    alias,
		"messages": []map[string]string{{"role": "system", "content": in.System}, {"role": "user", "content": in.Input}},
		"stream":   false,
	}
	if len(in.Tools) > 0 {
		body["tools"] = in.Tools
	}
	if in.ToolChoice != nil {
		body["tool_choice"] = in.ToolChoice
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return CheckinResponse{}, err
	}
	out, _, err := postChat(ctx, g.HTTP, g.URL, g.Token, taskID, policy.PurposeCheckin, payload)
	if err != nil {
		return CheckinResponse{}, err
	}
	if out.cut() {
		return CheckinResponse{UsageEUR: out.Usage.Cost, Cut: out.limit(0)}, nil
	}
	msg := out.Choices[0].Message
	resp := CheckinResponse{Text: msg.Content, UsageEUR: out.Usage.Cost}
	if len(msg.ToolCalls) > 0 {
		resp.ToolName = msg.ToolCalls[0].Function.Name
		if args := msg.ToolCalls[0].Function.Arguments; args != "" {
			if err := json.Unmarshal([]byte(args), &resp.ToolArgs); err != nil {
				if resp.ToolName != CheckinAnswerTool {
					resp.ToolErr, resp.ToolRaw = err.Error(), args
					return resp, nil
				}
				// a malformed answer reaches the parser as text, so it gets
				// its repair round and then fails the check-in
				// (checkin_unreadable)
				resp.ToolName, resp.ToolArgs, resp.Text = "", nil, args
			}
		}
	}
	return resp, nil
}

// toolNames are the names of tools, in order.
func toolNames(tools []CheckinTool) []string {
	names := make([]string, len(tools))
	for i, t := range tools {
		names[i] = t.Name
	}
	return names
}

// What a verdict on a finding stands on, at the check-in's gate moment
// and at rung 1: the model cites one kind of evidence, code reads it at
// the call, and the verdict keeps the text code read. The verdicts are
// confirmed, dropped and remarked. A drop takes the finding out of the
// way, so it needs its evidence and its why. A remark is a note on a
// finding that still stands: it needs its why, carries no evidence, and
// unblocks nothing.

// evidenceKindsText names every kind of evidence with the fields it
// reads, for a refusal.
const evidenceKindsText = "The kinds of evidence: `line` is a line of a file at a ref, with `path`, `line` and `ref`. " +
	"`absent` is a path the ref lacks, with `path` and `ref`. " +
	"`text_absent` is a text that `grep` finds in no file at a ref, with `text`, `ref` and `path` for one file. " +
	"`record` is a line of the session's record by the number `transcript_read` shows, with `record`. " +
	"`step` is a step of the card by the number `card_step` shows, with `step`. " +
	"`check` is a check's result at the head by the name a failed check's finding quotes, with `check`."

// evidenceVerbs say, per kind, what an evidence code cannot read fails
// to do.
var evidenceVerbs = map[string]string{
	worker.EvidenceLine:       "cites no line that the ref holds",
	worker.EvidenceAbsent:     "names a path the ref holds",
	worker.EvidenceTextAbsent: "names a text that a line holds",
	worker.EvidenceRecord:     "cites no line that the record holds",
	worker.EvidenceStep:       "cites no step that the card holds",
	worker.EvidenceCheck:      "cites no check that the head holds",
}

// evidenceCap bounds the text of an evidence a verdict keeps, in bytes.
const evidenceCap = 2000

// citeVerdict reads the evidence of one dropped verdict on the
// conversation's tools and keeps the text code read. Only a drop's
// evidence is read: a confirm and a remark need none. Evidence code
// cannot read refuses the answer, naming the finding and the fault, and
// naming the kinds of evidence there are.
func citeVerdict(ctx context.Context, tools podTools, scrub func(string) string, whose string, v *verdictCitation) error {
	if v.Verdict != CheckDropped {
		return nil
	}
	name, args := v.Evidence.Read()
	out, _, err := tools.Tool(ctx, name, args)
	if err != nil {
		return fmt.Errorf("%s: `evidence` %s (%v). Cite evidence that a tool showed you. %s", whose, evidenceVerbs[v.Evidence.Kind], err, evidenceKindsText)
	}
	v.cited = textutil.Truncate(scrub(out), evidenceCap)
	return nil
}

// verdictCitation is one finding's verdict as a model answers it, at the
// check-in's gate moment and at rung 1: the verdict, the evidence a
// dropped verdict stands on, and its why.
type verdictCitation struct {
	Verdict  string               `json:"verdict" desc:"confirmed: the finding is real and must be fixed. dropped: the evidence takes the finding out of the way, so give evidence and why. remark: a note on a finding that still stands, so give why and no evidence. The finding stays the next session's work."`
	Evidence worker.CheckEvidence `json:"evidence,omitempty" desc:"what a dropped verdict stands on, one kind whole. Code reads it at the call and keeps what it read. A confirmed verdict and a remark carry none."`
	Why      string               `json:"why,omitempty" desc:"one sentence. dropped: how the evidence takes the finding out of the way. remark: the note on the finding."`
	// cited is the evidence as code read it at the call
	cited string
}

// verdictFault is the fault of a finding's verdict, "" for none: a drop
// needs its evidence whole and its why, a remark its why and no
// evidence, and a confirm carries neither.
func verdictFault(v *verdictCitation) string {
	switch v.Verdict {
	case CheckDropped:
		if v.Evidence.Zero() {
			return "a dropped verdict needs its `evidence`. " + evidenceKindsText
		}
		if fault := v.Evidence.Fault(); fault != "" {
			return fault + " " + evidenceKindsText
		}
		if !brief.WhyLine(v.Why) {
			return "a dropped verdict needs its `why`: one sentence that says how the evidence takes the finding out of the way."
		}
	case CheckRemark:
		if !v.Evidence.Zero() {
			return "a remark is a note on a finding that still stands: it carries its `why` and no `evidence`."
		}
		if !brief.WhyLine(v.Why) {
			return "a remark needs its `why`: one sentence of note on the finding."
		}
	default:
		v.Evidence, v.Why = worker.CheckEvidence{}, ""
	}
	return ""
}
