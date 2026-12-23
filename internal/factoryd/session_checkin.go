package factoryd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"go.temporal.io/sdk/temporal"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"

	"cmp"
	"errors"
	"io"
	"log"
	"net"
	"net/http"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

// The check-in at a gate return (the escalation ladder's plan D): one model
// conversation under its own alias judges every finding before the next
// session is bought — confirmed, dropped against checkable evidence, or
// remarked — hands the next session a note at the top of its brief, and
// stops the pod when only a human can act. This file is the vocabulary, the
// two deterministic guards, and the conversation runner with its gateway
// client.

// The check-in's decision vocabulary is the rungs' one action list
// (Offered): the session hands a note to the next session (handover), a
// card that can be cut has the planner cut its rest (replan), a moment
// that cannot act hands up (RungHandUp), and the gate drops every finding
// and verifies the head again (ActReverify). Handover and replan keep the
// check-in's own constants of those values; the hand-up and the reverify
// are the rungs' own constants.
const (
	CheckReplan = "replan"
)

// applyVerdictGuards carries the two guards no prompt holds. A finding
// dropped again after an earlier drop, and a finding confirmed as many
// times as sessions grants fresh sessions, go to the hand-up. The first
// upgrade wins, and its reason names it. ok says the verdicts stand.
func applyVerdictGuards(findings []sessionfacts.CheckFinding, verdicts map[string]sessionfacts.CheckVerdict, sessions int) (human string, ok bool) {
	for _, f := range findings {
		v, answered := verdicts[f.Text]
		if !answered || human != "" {
			continue
		}
		switch {
		case v.State == sessionfacts.CheckDropped && f.PriorDropped > 0:
			human = "re-raised after a drop"
		case v.State == sessionfacts.CheckConfirmed && f.PriorConfirmed >= sessions:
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
func CheckinStatement(ask *gateresults.CheckInAsk, tail []byte, callsLeft int, eurLeft float64, handoverCap int) string {
	var b strings.Builder
	switch ask.Moment {
	case sessionfacts.CheckInSession:
		if scheduled(ask) {
			fmt.Fprintf(&b, "The factory paused session %s for a scheduled check. No detector found trouble.\n", ask.ParentSession)
			b.WriteString("The scheduled check asks one question: is this session still working toward its card's goal?\n")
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
			if k := ask.Trip.Detector; k == sessionfacts.TripFlipFlop || k == sessionfacts.TripChurn {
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
		if ask.Trip.Detector == sessionfacts.TripAgentCut {
			b.WriteString("The agent asks to cut the card. Answer replan if the cut holds. Answer continue, with its guidance, if the card should finish as one card.\n")
		}
		if ask.Trip.Detector == sessionfacts.TripAgentClose {
			if ask.Close {
				b.WriteString("The agent asks to close the card. Answer close if the record and the repository show that the card needs no change. Answer continue, with its guidance, if the card needs a change.\n")
			} else {
				b.WriteString("The agent asks to close the card, but the session changed files, so the card cannot close. Answer continue, with its guidance.\n")
			}
		}
		b.WriteString("The agent's report per finding is the last message in its record: what it fixed, disputed or left open.\n\n")
	case sessionfacts.CheckInDead:
		fmt.Fprintf(&b, "Session %s ended without a result: %s.\n", ask.ParentSession, ask.Stop)
		fmt.Fprintf(&b, "The field `handover` holds at most %d characters. The agent's report per finding is the last message in its record.\n\n", handoverCap)
	default:
		fmt.Fprintf(&b, "The field `handover` holds at most %d characters.\n", handoverCap)
		if slices.Contains(askDecisions(ask), cases.ActReverify) {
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
		if ask.Moment == sessionfacts.CheckInSession {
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

// checkinLedger reads what the ledger booked for a card's check-ins, a
// call its caller cut among them: the store's policy part answers it.
type checkinLedger interface {
	CheckinSpent(ctx context.Context, card string, since time.Time) (float64, error)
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

// momentDecisions is one moment's closed decision vocabulary, derived the
// way the rungs' decisionEnum is: the names of the actions the moment
// offers — from the rungs' one action list (Offered) — plus hand_up. The
// session moment offers continue (with its guidance) and a handover,
// replan while the ask offers it; the gate a handover and the reverify
// that drops every finding; the dead one a handover alone.
func momentDecisions(moment string, replan bool) []string {
	var offered []string
	switch moment {
	case sessionfacts.CheckInSession:
		offered = []string{cases.ActContinue, sessionfacts.CheckHandover}
		if replan {
			offered = append(offered, CheckReplan)
		}
	case sessionfacts.CheckInDead:
		offered = []string{sessionfacts.CheckHandover}
	default:
		offered = []string{sessionfacts.CheckHandover, cases.ActReverify}
	}
	return append(offered, cases.RungHandUp)
}

// askDecisions are the decisions ask offers: its moment's, without the
// reverify while a merge conflict stands on the head, as the action table
// refuses it (conflictRefusal), and with close where code measures that
// the session changed nothing (Close).
func askDecisions(ask *gateresults.CheckInAsk) []string {
	out := momentDecisions(ask.Moment, ask.Replan)
	if ask.Close && ask.Moment == sessionfacts.CheckInSession {
		out = slices.Insert(out, len(out)-1, cases.ActClose)
	}
	if ask.Conflict != "" {
		out = slices.DeleteFunc(out, func(d string) bool { return d == cases.ActReverify })
	}
	return out
}

// checkReasonKinds are the moments' closed reason-kind vocabulary: the
// shapes of a stop only a human can act on. A hand_up names one of them,
// and any other decision answers "", which the enum holds.
var checkReasonKinds = []string{"", sessionfacts.CheckGoalConflict, sessionfacts.CheckSpend, sessionfacts.CheckPolicyClass, sessionfacts.CheckAccess}

// reasonKindMeanings say what each reason kind holds, as the code that
// reads it acts on it: a goal conflict and missing access go to a human
// with no rung's decision (humanOnlyReasons), a spend's answer buys the
// next session (checkinSpendKind), and a change of a guarded class opens
// the policy-class case (CaseKindOf).
var reasonKindMeanings = map[string]string{
	sessionfacts.CheckGoalConflict: "the goal contradicts the plan.",
	sessionfacts.CheckSpend:        "the next session costs more than the card may spend.",
	sessionfacts.CheckPolicyClass:  "the change touches a human-only path.",
	sessionfacts.CheckAccess:       "the factory lacks needed access.",
}

// checkVerdicts is the closed verdict vocabulary of a finding's verdict.
var checkVerdicts = []string{sessionfacts.CheckConfirmed, sessionfacts.CheckDropped, sessionfacts.CheckRemark}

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

// The moments' answer tools, derived from their answer types: a session
// or a dead session's moment answers a sessionAnswer, a gate's the whole
// checkinAnswer with its findings.
var (
	sessionAnswerTool   = prompts.AnswerTool(reflect.TypeFor[sessionAnswer]())
	scheduledAnswerTool = prompts.AnswerTool(reflect.TypeFor[scheduledAnswer]())
	gateAnswerTool      = prompts.AnswerTool(reflect.TypeFor[checkinAnswer]())
)

// momentAnswerSchema is the moments' answer schema on the moment's own
// vocabulary: the decision and the reason kind closed enums, the verdicts
// closed where findings are judged and repeats closed to the earlier
// findings' ids, absent with none.
func momentAnswerSchema(ask *gateresults.CheckInAsk) map[string]any {
	decisions := askDecisions(ask)
	tool := gateAnswerTool
	switch {
	case scheduled(ask):
		tool = scheduledAnswerTool.WithEnum("failure", failureKinds)
	case ask.Moment == sessionfacts.CheckInSession || ask.Moment == sessionfacts.CheckInDead:
		tool = sessionAnswerTool
	}
	tool = tool.WithEnum("decision", decisions).WithEnum("reason_kind", checkReasonKinds)
	if ask.Moment == sessionfacts.CheckInGate {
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
	if scheduled(ask) {
		failures := []string{"Every decision but continue names one."}
		for _, k := range failureKinds {
			failures = append(failures, k+": "+failureMeanings[k])
		}
		props["failure"].(map[string]any)["description"] = strings.Join(failures, " ")
	}
	return tool.Parameters
}

// decisionMeanings describes the decisions the statement does not: the
// answer's description names only the decisions its check-in offers.
var decisionMeanings = map[string]string{
	cases.ActContinue:          "the session runs on, and the agent takes your guidance as its next instruction.",
	sessionfacts.CheckHandover: "the session stops and the next one starts from your note.",
	cases.RungHandUp:           "only a human can act.",
}

// MomentAnswerTool is the answer tool the check-in's calls post.
func MomentAnswerTool(ask *gateresults.CheckInAsk) CheckinTool {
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

// namedFailure is what a scheduled check-in's stop stands on: the failure
// and the lines of the session's record that show it.
type namedFailure struct {
	Failure string `json:"failure,omitempty"`
	Steps   []int  `json:"steps,omitempty" desc:"the lines of this session's record that show the failure, by the numbers transcript_read shows, from 1. A number the record does not hold is refused."`
}

// scheduledAnswer is a scheduled check-in's final answer.
type scheduledAnswer struct {
	sessionAnswer
	namedFailure
}

// checkinAnswer is the final answer's JSON shape: a gate's moment judges
// the findings beside it. failure is what a scheduled check-in's stop
// named, decoded on its own.
type checkinAnswer struct {
	sessionAnswer
	Findings []checkinAnswerFinding `json:"findings,omitempty"`
	failure  namedFailure
}

// failureKinds are the failures a scheduled check-in may stop a session
// on: the ways a session stops working toward its card's goal that no
// detector measures.
var failureKinds = []string{"off_goal", "wrong_premise", "goal_met", "needs_human"}

// failureMeanings say what each failure kind holds.
var failureMeanings = map[string]string{
	"off_goal":      "the session works on something the card's goal does not ask for.",
	"wrong_premise": "the session builds on an assumption that the repository or the record contradicts.",
	"goal_met":      "the card's goal holds already, so the card needs no change.",
	"needs_human":   "the session cannot reach the goal without what only a human can give.",
}

// scheduled: ask is a scheduled check-in, which no detector started.
func scheduled(ask *gateresults.CheckInAsk) bool {
	return ask.Moment == sessionfacts.CheckInSession && ask.Trip != nil && ask.Trip.Detector == sessionfacts.TripCheckIn
}

// scheduledStopRefusal is the refusal of a scheduled check-in's stop that
// names no failure.
const scheduledStopRefusal = "a scheduled check-in stops a session only on a failure it names: answer continue, or name the failure in `failure` and the lines of this session's record that show it in `steps`"

// citeSteps reads each step a scheduled check-in's stop names in the
// session's record, refusing a line the record does not hold.
func citeSteps(ctx context.Context, tools podTools, steps []int) error {
	for _, n := range steps {
		if _, _, err := tools.Tool(ctx, answers.EvidenceRecordTool, map[string]any{"record": float64(n)}); err != nil {
			return fmt.Errorf("`steps` names %d: %v. Name lines of this session's record by the numbers transcript_read shows, or answer continue", n, err)
		}
	}
	return nil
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
func parseCheckinAnswer(text string, ask *gateresults.CheckInAsk) (checkinAnswer, error) {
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
	case a.Decision == cases.RungHandUp && a.ReasonKind == "":
		return a, fmt.Errorf("a hand_up needs its `reason_kind`: %s", strings.Join(checkReasonKinds[1:], ", "))
	case a.Decision == cases.RungHandUp && strings.TrimSpace(a.Reason) == "":
		return a, fmt.Errorf("a hand_up needs its `reason`: why only a human can act, in one sentence for a human")
	case a.Decision == sessionfacts.CheckHandover && strings.TrimSpace(a.Handover) == "":
		// a note-less handover is the shape of a refused call (checkinLive)
		return a, fmt.Errorf("a handover needs the note to the next session")
	}
	if ask.Moment == sessionfacts.CheckInSession {
		var fields struct {
			Guidance *string `json:"guidance"`
		}
		// the same text parsed above, so this cannot fail; a shadow struct
		// tells a blank guidance from an absent one
		_ = json.Unmarshal([]byte(text), &fields)
		if a.Decision == cases.ActContinue && fields.Guidance != nil && strings.TrimSpace(a.Guidance) == "" {
			return a, fmt.Errorf("a continue that steers needs its guidance")
		}
		a.Guidance = clampShellTimeouts(a.Guidance)
		if a.Decision == CheckReplan && strings.TrimSpace(a.Reason) == "" {
			return a, fmt.Errorf("a replan needs its reason")
		}
		if a.Decision == cases.ActClose && strings.TrimSpace(a.Reason) == "" {
			return a, fmt.Errorf("a close needs its reason")
		}
	}
	if scheduled(ask) && a.Decision != cases.ActContinue {
		_ = json.Unmarshal([]byte(text), &a.failure)
		if a.failure.Failure == "" || len(a.failure.Steps) == 0 {
			return a, errors.New(scheduledStopRefusal)
		}
		if err := enumCheck("failure", a.failure.Failure, failureKinds); err != nil {
			return a, err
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
		key := findingKey(slices.IndexFunc(ask.Findings, func(f sessionfacts.CheckFinding) bool { return f.Text == canonical }))
		if fault := verdictFault(&answered.verdictCitation); fault != "" {
			return a, fmt.Errorf("finding %s: %s", key, fault)
		}
		a.Findings[i].verdictCitation = answered.verdictCitation
		if repeats := strings.ToLower(strings.TrimSpace(answered.Repeats)); repeats != "" {
			if !slices.ContainsFunc(ask.Priors, func(p sessionfacts.PriorFinding) bool { return p.ID == repeats }) {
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
	if a.Decision != cases.RungHandUp || a.ReasonKind != sessionfacts.CheckPolicyClass {
		return nil
	}
	other := textutil.AndList([]string{sessionfacts.CheckGoalConflict, sessionfacts.CheckSpend, sessionfacts.CheckAccess})
	out, _, err := tools.Tool(ctx, answers.EvidencePathsTool, nil)
	if err != nil {
		return fmt.Errorf("`reason_kind` %s could not be checked: %v. Name what else only a human can act on: %s, or answer another decision.", sessionfacts.CheckPolicyClass, err, other)
	}
	var paths []string
	for _, p := range strings.Split(out, "\n") {
		if p = strings.TrimSpace(p); p != "" {
			paths = append(paths, p)
		}
	}
	if len(r.cfg.Policy().Document.Risk.HumanPaths(paths)) == 0 {
		return fmt.Errorf("`reason_kind` %s: the card's change touches no path of a class the policy reserves for a human. Name what else only a human can act on: %s, or answer another decision.", sessionfacts.CheckPolicyClass, other)
	}
	return nil
}

// priorIDs names the ids a finding may repeat, for the refusal of an id
// that is none of them.
func priorIDs(priors []sessionfacts.PriorFinding) string {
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
// evidence tools, the last call too, so every call's prefix is the same
// for the provider's cache, and the last call forces it with tool_choice,
// so the answer arrives as its arguments against the moment's schema. A
// call of the answer tool is the answer, parsed wherever it comes; another
// tool asked for on the last call runs nothing and gets the one repair
// call, and once more it is the call cap's stop (checkin_call_cap).
// The last call comes at the call cap or once an evidence call twice as
// long as the longest so far would leave less than the answer's reserve
// for such a call, whichever is first, and an evidence call is cut where
// the answer would keep less than the reserve evidenceDue gives it; one
// that spends its output limit is
// followed by the answer call. An answer call the cap cuts fails it at
// its time cap (checkin_time_cap). A scheduled check-in that fails this
// way continues, and one at a session's start hands over with no note and
// no verdicts, as a refused one does; each keeps its reason kind. Every
// call lands in the record.
func (r *session) RunCheckin(ctx context.Context, taskID, alias string, ask *gateresults.CheckInAsk, parent []byte, chat checkinChat, tools podTools, callsLeft int, eurLeft float64, sessions, handoverCap int, timeCap time.Duration) gateresults.CheckInOutcome {
	start := time.Now()
	rec := &sessionfacts.CheckInRecord{Model: alias, ParentSession: ask.ParentSession, Moment: ask.Moment, TailBytes: len(parent)}
	defer func() { rec.Duration = time.Since(start) }()
	var parsed checkinAnswer
	stop := func(kind, reason string) gateresults.CheckInOutcome {
		decision := cases.RungHandUp
		switch {
		case scheduled(ask):
			// a scheduled check-in that gave no answer named no failure:
			// the session runs on
			decision = cases.ActContinue
		case ask.Moment != sessionfacts.CheckInSession:
			// a start check-in that gave no answer judged nothing: the
			// session runs on the findings as the gates raised them
			decision = sessionfacts.CheckHandover
		}
		rec.Decision, rec.ReasonKind, rec.Reason = decision, kind, reason
		return gateresults.CheckInOutcome{Decision: decision, ReasonKind: kind, Reason: reason, Record: rec}
	}
	system, err := prompts.Build(CheckinPromptStep(ask.Moment), nil)
	if err != nil {
		return stop(sessionfacts.CheckUnreadable, "check-in prompt: "+err.Error())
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
					key := "finding " + findingKey(slices.IndexFunc(ask.Findings, func(f sessionfacts.CheckFinding) bool { return f.Text == a.Findings[i].Text }))
					err = citeVerdict(ctx, tools, r.scrub, key, &a.Findings[i].verdictCitation)
				}
			}
			if err == nil {
				err = citeSteps(ctx, tools, a.failure.Steps)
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
		out := stop(sessionfacts.CheckTimeCap, sessionfacts.CheckinTimeCapStop(timeCap))
		out.Cap = timeCap
		return out
	case convCallCap:
		return stop(sessionfacts.CheckCallCap, sessionfacts.CheckinCapStop(checkinCallCapStop, fmt.Sprintf("%d calls", callsLeft)))
	case convRefused:
		rec.Decision = sessionfacts.CheckHandover
		if at, frozen := ProviderLimitUntil(end.Err); frozen {
			// the class is frozen: the check-in did not run, and the
			// record says so instead of the refusal's own words, so no
			// flag rises on a known block
			rec.Reason = CheckinFrozenReason + at.UTC().Format("15:04") + " UTC"
		} else {
			rec.Reason = sessionfacts.CheckinRefusedReason + end.Detail
		}
		return gateresults.CheckInOutcome{Decision: sessionfacts.CheckHandover, Record: rec}
	case convUnreadable:
		return stop(sessionfacts.CheckUnreadable, "check-in answer unreadable: "+end.Detail)
	case convStopped:
		rec.Decision, rec.Reason = cases.RungHandUp, end.Detail
		return gateresults.CheckInOutcome{Decision: cases.RungHandUp, Reason: end.Detail, Record: rec}
	}
	return checkinOutcome(rec, ask, parsed, handoverCap, sessions)
}

// CheckinFrozenReason opens the reason of a check-in the class's freeze
// stopped before its first call: the record names the reset instead of the
// refusal's words, and the digest raises no flag on it (cardfaces.CheckinStep marks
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
	// convStopped: the stop ctx carries (WithCallStop) ended it before a
	// call, its Detail the stop's words
	convStopped
)

// callStopKey carries a conversation's stop in its context.
type callStopKey struct{}

// WithCallStop is ctx with stop, which a conversation asks before each
// call: words, and it ends there with them, "" and it calls. Its call in
// flight runs to its end, as a cancel would cut it and the provider bills
// a cut call whole.
func WithCallStop(ctx context.Context, stop func() string) context.Context {
	return context.WithValue(ctx, callStopKey{}, stop)
}

// callStopped is the words of ctx's stop, "" for none.
func callStopped(ctx context.Context) string {
	if stop, ok := ctx.Value(callStopKey{}).(func() string); ok {
		return stop()
	}
	return ""
}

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
	Calls          []sessionfacts.CheckCall
	Evidence       []sessionfacts.CheckCall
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
// tools, the last call too, which forces it with tool_choice. Another tool
// asked for on the last call runs nothing and gets the one repair call,
// and once more it is the call cap's end. The last
// call comes at the call cap or once an evidence call twice as long as
// the longest so far would leave less than the answer's reserve for such
// a call, whichever is first, and an evidence call is cut where the answer would keep less than
// the reserve evidenceDue gives it. An evidence call that spends its
// output limit makes the next call the last.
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
	told, answerNext := false, false
	for {
		if time.Since(start) >= c.TimeCap {
			return finish(convTimeCap, "")
		}
		if why := callStopped(ctx); why != "" {
			return finish(convStopped, why)
		}
		last := answerNext || calls >= c.CallCap-1 || time.Since(start)+2*longest >= CheckinAnswerDue(c.TimeCap, 2*longest)
		if last && !told {
			told = true
			conv += "\n\nThis is your last call: answer now through the answer tool."
		}
		req := CheckinRequest{System: c.System.Text(), Input: conv, Tools: slices.Concat(c.Evidence, []CheckinTool{c.Answer})}
		callCtx, cancelCall := ctx, context.CancelFunc(func() {})
		if last {
			req.ToolChoice = ForcedToolChoice(c.Answer.Name)
		} else {
			callCtx, cancelCall = context.WithDeadline(ctx, start.Add(evidenceDue(c.TimeCap, time.Since(start), longest)))
		}
		calls++
		at := time.Now()
		resp, err := chat.Call(callCtx, taskID, alias, req)
		cut := errors.Is(callCtx.Err(), context.DeadlineExceeded)
		cancelCall()
		d := time.Since(at)
		longest = max(longest, d)
		end.Calls = append(end.Calls, sessionfacts.CheckCall{Name: alias, ResultBytes: len(resp.Text), Duration: d})
		end.CostEUR += resp.UsageEUR
		if err != nil {
			if time.Since(start) >= c.TimeCap {
				return finish(convTimeCap, "")
			}
			if !last && ctx.Err() == nil && cut {
				continue // the evidence call ran into the answer's reserve
			}
			return finish(convRefused, textutil.OneLine(c.Scrub(err.Error())), err)
		}
		if resp.Cut > 0 && !last {
			// the evidence call spent its output limit: the answer is asked
			// next, as after a call the answer's reserve cut
			answerNext = true
			conv += fmt.Sprintf("\n\nYour last call used its whole output limit of %d tokens before it called a tool.", resp.Cut)
			continue
		}
		answer := resp.Text
		if resp.ToolName != "" && resp.Cut == 0 {
			if resp.ToolName != c.Answer.Name {
				// a provider may not honour the forced choice: an evidence
				// call on the last call runs nothing and gets the one repair
				if last && repairs == 0 {
					repairs++
					conv += fmt.Sprintf("\n\n%s was not run: this was your last call. Answer now through the answer tool.", c.Scrub(resp.ToolName))
					continue
				}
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
				call := sessionfacts.CheckCall{Name: resp.ToolName, Args: textutil.Truncate(string(args), 512), ResultBytes: len(out), Duration: d}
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

// CheckinAnswerDue is how long after the check-in starts its answer call
// is due: the time cap less the answer's reserve (answerReserve), none
// left when the reserve is the whole cap.
func CheckinAnswerDue(timeCap, longest time.Duration) time.Duration {
	return timeCap - min(timeCap, answerReserve(longest))
}

// answerReserve is the time the answer call and its one repair keep: each
// reads the whole record and runs up to twice the longest call so far, at
// least policy.CheckinCallTime.
func answerReserve(longest time.Duration) time.Duration {
	return 2 * max(policy.CheckinCallTime, 2*longest)
}

// evidenceDue is how long after the check-in starts an evidence call made
// at elapsed is cut: the answer's due as if that call were the longest and
// ran a fifth of the time left, so the answer and its repair keep twice
// that each, or twice the longest call so far each.
func evidenceDue(timeCap, elapsed, longest time.Duration) time.Duration {
	return CheckinAnswerDue(timeCap, max(longest, (timeCap-elapsed)/5))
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
func checkinOutcome(rec *sessionfacts.CheckInRecord, ask *gateresults.CheckInAsk, a checkinAnswer, handoverCap, sessions int) gateresults.CheckInOutcome {
	verdicts := make(map[string]sessionfacts.CheckVerdict, len(a.Findings))
	var remarks []string
	for _, f := range a.Findings {
		verdicts[f.Text] = sessionfacts.CheckVerdict{State: f.Verdict, Evidence: f.cited, Why: f.Why, Repeats: f.Repeats}
		if f.Verdict == sessionfacts.CheckRemark {
			remarks = append(remarks, f.Text)
		}
	}
	decision := a.Decision
	if human, _ := applyVerdictGuards(withNamedRepeats(ask, a), verdicts, sessions); human != "" && decision != cases.RungHandUp {
		rec.Decision, rec.ReasonKind, rec.Reason = cases.RungHandUp, "", human
		return gateresults.CheckInOutcome{Decision: cases.RungHandUp, Reason: human, Verdicts: verdicts, Remarks: remarks, Record: rec}
	}
	if decision == cases.ActReverify {
		for _, v := range verdicts {
			if v.State != sessionfacts.CheckDropped {
				decision = sessionfacts.CheckHandover
				break
			}
		}
	}
	out := gateresults.CheckInOutcome{Decision: decision, ReasonKind: a.ReasonKind, Reason: a.Reason, Guidance: a.Guidance, Verdicts: verdicts, Remarks: remarks, Record: rec}
	if decision == sessionfacts.CheckHandover {
		out.Handover = cutHandover(a.Handover, handoverCap)
	}
	rec.Decision, rec.ReasonKind, rec.Reason, rec.Guidance = out.Decision, out.ReasonKind, out.Reason, out.Guidance
	rec.Failure, rec.Steps = a.failure.Failure, a.failure.Steps
	if line := ask.PR.GateLine(); decision == CheckReplan && line != "" {
		// the record keeps the check-in's words, and the planner reads the
		// card's gate fact from code first
		out.Reason = line + " " + out.Reason
	}
	return out
}

// withNamedRepeats is the ask's findings with each repeat the answer named
// added to their priors: the earlier finding's verdicts count for the new
// wording, unless the finding already counts under it.
func withNamedRepeats(ask *gateresults.CheckInAsk, a checkinAnswer) []sessionfacts.CheckFinding {
	out := slices.Clone(ask.Findings)
	for _, af := range a.Findings {
		if af.Repeats == "" {
			continue
		}
		i := slices.IndexFunc(out, func(f sessionfacts.CheckFinding) bool { return f.Text == af.Text })
		j := slices.IndexFunc(ask.Priors, func(p sessionfacts.PriorFinding) bool { return p.ID == af.Repeats })
		if i < 0 || j < 0 || out[i].Group == af.Repeats {
			continue
		}
		out[i].PriorConfirmed += ask.Priors[j].Confirmed
		out[i].PriorDropped += ask.Priors[j].Dropped
	}
	return out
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
	"`record` is a line of the session's record by the number `transcript_read` shows, with `record`, or the first line that holds a text, with `text`. " +
	"`step` is a step of the card by the number `card_step` shows, with `step`. " +
	"`check` is a check's result at the head by the name a failed check's finding quotes, with `check`."

// evidenceVerbs say, per kind, what an evidence code cannot read fails
// to do.
var evidenceVerbs = map[string]string{
	answers.EvidenceLine:       "cites no line that the ref holds",
	answers.EvidenceAbsent:     "names a path the ref holds",
	answers.EvidenceTextAbsent: "names a text that a line holds",
	answers.EvidenceRecord:     "cites no line that the record holds",
	answers.EvidenceStep:       "cites no step that the card holds",
	answers.EvidenceCheck:      "cites no check that the head holds",
}

// evidenceCap bounds the text of an evidence a verdict keeps, in bytes.
const evidenceCap = 2000

// citeVerdict reads the evidence of one dropped verdict on the
// conversation's tools and keeps the text code read. Only a drop's
// evidence is read: a confirm and a remark need none. Evidence code
// cannot read refuses the answer, naming the finding and the fault, and
// naming the kinds of evidence there are.
func citeVerdict(ctx context.Context, tools podTools, scrub func(string) string, whose string, v *verdictCitation) error {
	if v.Verdict != sessionfacts.CheckDropped {
		return nil
	}
	cited, err := readEvidence(ctx, tools, scrub, v.Evidence)
	if err != nil {
		return fmt.Errorf("%s: %w", whose, err)
	}
	v.cited = cited
	return nil
}

// readEvidence reads e on the conversation's tools and keeps the text code
// read. Evidence code cannot read is an error that names the fault and the
// kinds of evidence there are.
func readEvidence(ctx context.Context, tools podTools, scrub func(string) string, e answers.CheckEvidence) (string, error) {
	name, args := e.Read()
	out, _, err := tools.Tool(ctx, name, args)
	if err != nil {
		return "", fmt.Errorf("`evidence` %s (%v). Cite evidence that a tool showed you. %s", evidenceVerbs[e.Kind], err, evidenceKindsText)
	}
	return textutil.Truncate(scrub(out), evidenceCap), nil
}

// verdictCitation is one finding's verdict as a model answers it, at the
// check-in's gate moment and at rung 1: the verdict, the evidence a
// dropped verdict stands on, and its why.
type verdictCitation struct {
	Verdict  string                `json:"verdict" desc:"confirmed: the finding is real and must be fixed. dropped: the evidence takes the finding out of the way, so give evidence and why. remark: a note on a finding that still stands, so give why and no evidence. The finding stays the next session's work."`
	Evidence answers.CheckEvidence `json:"evidence,omitempty" desc:"what a dropped verdict stands on, one kind whole. Code reads it at the call and keeps what it read. A confirmed verdict and a remark carry none."`
	Why      string                `json:"why,omitempty" desc:"one sentence. dropped: how the evidence takes the finding out of the way. remark: the note on the finding."`
	// cited is the evidence as code read it at the call
	cited string
}

// verdictFault is the fault of a finding's verdict, "" for none: a drop
// needs its evidence whole and its why, a remark its why and no
// evidence, and a confirm carries neither.
func verdictFault(v *verdictCitation) string {
	switch v.Verdict {
	case sessionfacts.CheckDropped:
		if v.Evidence.Zero() {
			return "a dropped verdict needs its `evidence`. " + evidenceKindsText
		}
		if fault := v.Evidence.Fault(); fault != "" {
			return fault + " " + evidenceKindsText
		}
		if !brief.WhyLine(v.Why) {
			return "a dropped verdict needs its `why`: one sentence that says how the evidence takes the finding out of the way."
		}
	case sessionfacts.CheckRemark:
		if !v.Evidence.Zero() {
			return "a remark is a note on a finding that still stands: it carries its `why` and no `evidence`."
		}
		if !brief.WhyLine(v.Why) {
			return "a remark needs its `why`: one sentence of note on the finding."
		}
	default:
		v.Evidence, v.Why = answers.CheckEvidence{}, ""
	}
	return ""
}

// CheckinPromptStep is the check-in's step at moment: checkin-gate,
// checkin-session or checkin-dead.
func CheckinPromptStep(moment string) string { return "checkin-" + moment }

// checkinCallCapStop is the reason a check-in gave no answer within its
// calls.
const checkinCallCapStop = "check-in call cap reached"

// checkinLive is the mid-session check-in: a detector tripped, and the
// check-in decides over the running session from the transcript it reads
// factoryd-side. Nothing is pushed to the pod — the coding agent needs no
// record of its own audit. wipHead is the interim push's head when one
// landed before the conversation (wippush.go), "" when none did; the
// ask's facts name it. d is the action for the trip switch; ck the
// conversation's outcome with its record (nil only under no alias); ride
// says the outcome stops the session and rides SessionResult.CheckIn.
func (r *session) checkinLive(ctx context.Context, t kernel.Task, s sessionSpec, ns, pod string, rec *SessionRecorder, trip *sessionfacts.Trip, messages []string, workerStop <-chan struct{}, deadline time.Time, started time.Time, wip wipOutcome) (d sessionfacts.Decision, ck *gateresults.CheckInOutcome, ride bool) {
	limits := s.policy.Limits
	// a handover's next session runs on the stronger rung, or on the
	// session_model of a plan or report class, which this session runs on
	climbs := r.cfg.Models.Stronger != "" && s.model != sessionfacts.SessionModel(s.policy, t, r.cfg.Models.Stronger)
	ask := gateresults.CheckInAsk{Moment: sessionfacts.CheckInSession, ParentSession: s.id,
		Trip: &sessionfacts.TripReport{Detector: trip.Kind, Detail: trip.Detail, Stuck: trip.Stuck, Climbs: climbs}, Messages: messages, Gates: s.lastGates,
		Replan: cuttable(t, s), Close: closeOffered(s) && s.landed.get() == "" && wip.head == "" && wip.unpushed == ""}
	if r.callModel(t, policy.PurposeCheckin) == "" {
		d := unjudged(trip, "no model under the check-in's purpose")
		log.Printf("task %s: no model under the check-in's purpose: %s over %s", t.ID, d.Action, trip.Kind)
		return d, nil, false
	}
	callTask, eurLeft, err := r.checkinMoney(ctx, t)
	if err != nil {
		log.Printf("task %s: the check-in's chat task: %s", t.ID, r.scrub(err.Error()))
		reason := sessionfacts.CheckinRefusedReason + r.scrub(err.Error())
		return unjudged(trip, reason), &gateresults.CheckInOutcome{Decision: sessionfacts.CheckHandover, Reason: reason, Findings: ask.Findings, Review: ask.Review,
			Record: &sessionfacts.CheckInRecord{Model: r.callModel(t, policy.PurposeCheckin), Session: s.id, ParentSession: s.id, Moment: sessionfacts.CheckInSession,
				Decision: sessionfacts.CheckHandover, Reason: reason}}, false
	}
	alias := r.callModel(t, policy.PurposeCheckin)
	if alias == "" {
		d := unjudged(trip, "no model under the check-in's purpose")
		log.Printf("task %s: no model under the check-in's purpose: %s over %s", t.ID, d.Action, trip.Kind)
		return d, nil, false
	}
	tr := rec.Transcript()
	pr, err := r.checkinPRFacts(ctx, t)
	if err != nil {
		log.Printf("task %s: the check-in's pull request facts: %s", t.ID, r.scrub(err.Error()))
		reason := sessionfacts.CheckinRefusedReason + r.scrub(err.Error())
		return unjudged(trip, reason), &gateresults.CheckInOutcome{Decision: sessionfacts.CheckHandover, Reason: reason, Findings: ask.Findings, Review: ask.Review,
			Record: &sessionfacts.CheckInRecord{Model: r.callModel(t, policy.PurposeCheckin), Session: s.id, ParentSession: s.id, Moment: sessionfacts.CheckInSession,
				Decision: sessionfacts.CheckHandover, Reason: reason}}, false
	}
	ask.PR = pr
	tools := &runnerTools{r: r, taskID: t.ID, ns: ns, pod: pod, token: s.messageToken, head: cmp.Or(wip.head, s.startRef), ask: &ask, parent: tr}
	out := r.judged(ctx, t, s, &ask, eurLeft, func(eurLeft float64) gateresults.CheckInOutcome {
		ask.Pace, ask.CostState = r.pace(ctx, t, s, started, deadline), r.costState(ctx, t, limits.GateReserve())
		row, now := r.cardNow(ctx, t, s)
		tools.facts = checkinFacts(row, now, wip)
		return r.RunCheckin(ForCard(ctx, t), callTask, alias, &ask, CutTail(tr, limits.CheckinTailBytes()), r.Checkin, tools,
			limits.CheckinCallCap(), eurLeft, limits.CheckinSessionCount(), limits.CheckinHandoverCap(), limits.CheckinTimeCap())
	})
	out.Record.Session = s.id
	switch out.Decision {
	case cases.ActContinue:
		// message folded into continue: a guidance the answer carries is
		// the exact instruction the agent takes next
		if strings.TrimSpace(out.Guidance) != "" {
			return sessionfacts.Decision{Action: sessionfacts.ActionMessage, Guidance: out.Guidance, Reason: out.Reason}, &out, false
		}
		return sessionfacts.Decision{Action: sessionfacts.ActionContinue, Reason: out.Reason}, &out, false
	case CheckReplan:
		return sessionfacts.Decision{Action: sessionfacts.ActionReplan, Reason: out.Reason, Guidance: out.Guidance}, &out, false
	case cases.ActClose:
		return sessionfacts.Decision{Action: sessionfacts.ActionClose, Reason: out.Reason}, &out, false
	case sessionfacts.CheckHandover:
		if out.Handover == "" && len(out.Verdicts) == 0 {
			// the refusal shape: the round runs as if no check-in existed
			return unjudged(trip, out.Reason), &out, false
		}
	}
	return sessionfacts.Decision{Action: sessionfacts.ActionEscalate, Reason: cmp.Or(out.Handover, out.Reason)}, &out, true
}

// unjudged is a trip's decision when the check-in gives no answer: the
// session runs on, but a stuck trip takes the stuck rule's climb.
func unjudged(trip *sessionfacts.Trip, reason string) sessionfacts.Decision {
	if trip.Stuck != "" {
		return sessionfacts.Decision{Action: sessionfacts.ActionRetryStronger, Reason: trip.Stuck}
	}
	return sessionfacts.Decision{Action: sessionfacts.ActionContinue, Reason: reason}
}

// checkinMoney is the task the moment's model calls book on and the money
// it may spend: the project's chat task of this month and its left money.
func (r *session) checkinMoney(ctx context.Context, t kernel.Task) (callTask string, eurLeft float64, err error) {
	chat, err := r.JudgmentTask(ctx, t)
	if err != nil {
		return "", 0, err
	}
	return chat.ID, chat.BudgetEUR - chat.EnforcedSpent(), nil
}

// checkinFacts is the small JSON of the card's facts the runner already
// holds; the check-in's card_facts answers it after the card's digest.
// wip, when an interim push landed before the conversation, names the
// head the session's work sits on and the files it holds with their
// changed lines.
func checkinFacts(t kernel.Task, s sessionSpec, wip wipOutcome) string {
	facts := map[string]any{"budget_eur": t.BudgetEUR, "spent_eur": t.EnforcedSpent(),
		"attempt": s.attempt, "sessions": s.sessions}
	if wip.head != "" {
		facts["wip_head"] = wip.head
		if len(wip.parts.list) > 0 {
			facts["wip_files"] = wip.parts.list
			if wip.parts.more > 0 {
				facts["wip_files_more"] = wip.parts.more
			}
		}
	}
	b, _ := json.Marshal(facts)
	return string(b)
}

// runnerTools is the check-in's tool set. The factoryd-side tools are
// answered locally — the parent record's lines, card taskID's digest, its
// steps and facts, the ask's gates, and the reads of a verdict's record,
// step and check evidence — and the workspace tools, the file evidence
// among them, are posted to the worker's /tool, every answer cut at the
// worker's own cap. head is the card's head the forge holds, where a
// check's result is read.
type runnerTools struct {
	r              *session
	taskID         string
	ns, pod, token string
	parent         []byte
	facts          string
	head           string
	ask            *gateresults.CheckInAsk
}

// record is the session's record the transcript tools and a record
// citation read.
func (p *runnerTools) record() []byte { return p.parent }

func (p *runnerTools) Tool(ctx context.Context, name string, args map[string]any) (string, bool, error) {
	switch name {
	case "transcript_search":
		query, _ := args["query"].(string)
		var found []string
		for _, line := range recordLines(p.record()) {
			if query != "" && strings.Contains(line, query) {
				found = append(found, line)
			}
		}
		if len(found) == 0 {
			return fmt.Sprintf("no line of the record holds %q (the match is exact and case-sensitive)", query), false, nil
		}
		out, cut := worker.CutToolOutput(strings.Join(found, "\n"))
		return out, cut, nil
	case "transcript_read":
		lines := recordLines(p.record())
		from, to := argInt(args["from"]), argInt(args["to"])
		if from < 1 {
			from = 1
		}
		if to > len(lines) {
			to = len(lines)
		}
		if from > to {
			return "", false, fmt.Errorf("the parent record holds %d lines", len(lines))
		}
		out, cut := worker.CutToolOutput(strings.Join(lines[from-1:to], "\n"))
		return out, cut, nil
	case "card_facts":
		d, err := p.r.CardDigest(ctx, p.taskID)
		out, cut := worker.CutToolOutput(cardfaces.DigestText(p.r.Scrub, d, err) + "\n" + p.facts)
		return out, cut, nil
	case "card_step":
		step, err := p.r.CardStep(ctx, p.taskID, argInt(args["step"]), "card_facts", func(session string, _ int) string {
			if session != p.ask.ParentSession {
				return ""
			}
			return "transcript_read (the parent session's record)"
		})
		if err != nil {
			return "", false, err
		}
		out, cut := worker.CutToolOutput(step)
		return out, cut, nil
	case "gates":
		if p.ask.Gates == nil {
			return "no gates for the round", false, nil
		}
		results := struct {
			*gateresults.GateResults
			ReviewDropped    []gateresults.Dropped      `json:"review_dropped,omitempty"`
			ReviewUnsettled  []string                   `json:"review_unsettled,omitempty"`
			ReviewUpheld     []string                   `json:"review_upheld,omitempty"`
			ReviewPending    []gateresults.PendingClaim `json:"review_pending,omitempty"`
			ReviewTurnedFrom string                     `json:"review_turned_from,omitempty"`
		}{GateResults: p.ask.Gates}
		if p.ask.Review != nil {
			results.ReviewDropped, results.ReviewUnsettled, results.ReviewUpheld = p.ask.Review.Dropped, p.ask.Review.Unsettled, p.ask.Review.Upheld
			results.ReviewPending, results.ReviewTurnedFrom = p.ask.Review.Pending, p.ask.Review.TurnedFrom
		}
		b, err := json.Marshal(results)
		if err != nil {
			return "", false, err
		}
		out, cut := worker.CutToolOutput(string(b))
		return out, cut, nil
	case answers.EvidenceRecordTool:
		n, line, err := recordLineOf(p.record(), args)
		if err != nil {
			return "", false, err
		}
		return recordEvidence(n, line), false, nil
	case answers.EvidenceStepTool:
		step, err := p.r.CardStep(ctx, p.taskID, argInt(args["step"]), "card_facts", func(session string, _ int) string {
			if session != p.ask.ParentSession {
				return ""
			}
			return "transcript_read (the parent session's record)"
		})
		if err != nil {
			return "", false, err
		}
		out, cut := worker.CutToolOutput(step)
		return out, cut, nil
	case answers.EvidenceCheckTool:
		check, _ := args["check"].(string)
		t, found, err := p.r.store.Task(ctx, p.taskID)
		if err != nil {
			return "", false, err
		}
		if !found {
			return "", false, fmt.Errorf("no task %s", p.taskID)
		}
		out, err := p.r.checkEvidence(ctx, t, p.head, check)
		return out, false, err
	case answers.EvidenceLineTool, answers.EvidenceAbsentTool, answers.EvidenceTextAbsentTool, answers.EvidencePathsTool:
		return p.post(ctx, name, args)
	case "cluster_facts":
		out, err := cardClusterFacts(ctx, p.r.clusterFacts(), p.taskID, p.ask.ParentSession, args, time.Now())
		if err != nil {
			return "", false, err
		}
		out, cut := worker.CutToolOutput(out)
		return out, cut, nil
	}
	return p.post(ctx, name, args)
}

// post runs a workspace tool in the pod: the worker's /tool answers with
// its output and cut flag, and a non-200 answer is an error whose text the
// model sees.
func (p *runnerTools) post(ctx context.Context, name string, args map[string]any) (string, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, checkinToolTimeout)
	defer cancel()
	body, err := json.Marshal(map[string]any{"name": name, "args": args})
	if err != nil {
		return "", false, err
	}
	ip, err := p.r.kube.PodIP(ctx, p.ns, p.pod)
	if err != nil {
		return "", false, fmt.Errorf("pod address: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, // #nosec G704 -- the host is the IP the cluster reports for the session's own pod and the port factoryd's config; an answer_finding filing reaches here with its request's context, which names no address
		"http://"+net.JoinHostPort(ip, strconv.Itoa(p.r.cfg.WorkerPort))+"/tool", bytes.NewReader(body))
	if err != nil {
		return "", false, err
	}
	req.Header.Set("Authorization", "Bearer "+p.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := workerReads.Do(req) // #nosec G704 -- the request built above
	if err != nil {
		return "", false, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return "", false, fmt.Errorf("tool %s: worker answered %d: %s", name, resp.StatusCode,
			textutil.Truncate(string(bytes.TrimSpace(raw)), 300))
	}
	var answer struct {
		Output string `json:"output"`
		Cut    bool   `json:"cut"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		return "", false, err
	}
	out, cut := worker.CutToolOutput(answer.Output)
	return out, cut || answer.Cut, nil
}

// recordDecision writes the check-in's decision into the session record,
// the timeline and, for a detector's trip, an alert the decision judged.
// The timeline step is the runner's only when the outcome does not ride —
// a riding outcome's step is the workflow's.
func (r *session) recordDecision(ctx context.Context, t kernel.Task, s sessionSpec, recorder *SessionRecorder, trip *sessionfacts.Trip, d sessionfacts.Decision, ck *gateresults.CheckInOutcome, ride bool, digest string) {
	refused := ck != nil && ck.Decision == sessionfacts.CheckHandover && ck.Handover == "" && len(ck.Verdicts) == 0
	called := ck != nil && !refused
	decision := string(d.Action)
	if called {
		decision = ck.Decision
	}
	detail := map[string]any{"detector": string(trip.Kind), "trip": trip.Detail, "digest": digest,
		"decision": decision, "guidance": d.Guidance, "reason": d.Reason, "called": called}
	if ck != nil && ck.Record != nil {
		detail["record"] = ck.Record
		detail["moment"] = ck.Record.Moment
		detail["parent_session"] = ck.Record.ParentSession
	}
	if _, err := recorder.Record(ctx, harness.Event{Time: time.Now(), Kind: harness.EventSupervisor, Detail: detail}); err != nil {
		log.Printf("task %s: record check-in decision: %v", t.ID, err)
	}
	if !ride && (ck != nil || trip.Decided != nil) {
		detail["session"] = s.id
		r.record(ctx, t.ID, "checkin", detail)
	}
	if trip.Kind == sessionfacts.TripAgentEscalation || trip.Kind == sessionfacts.TripAgentInfoRequest || trip.Kind == sessionfacts.TripAgentToolRequest || trip.Kind == sessionfacts.TripAgentCut || trip.Kind == sessionfacts.TripAgentClose || trip.Kind == sessionfacts.TripCheckIn || trip.Kind == sessionfacts.TripReplan || trip.Kind == sessionfacts.TripHold {
		return // the agent's ask (its case is its record; an information request has its alert), a person's replan, a human's hold, or no detector
	}
	a := alerts.Alert{Kind: alerts.AlertSupervisorTrip, Source: string(trip.Kind), TaskID: t.ID, Verdict: alerts.TripVerdict(d.Action), ResolvedBy: "checkin",
		Detail: map[string]any{"session": s.id, "action": string(d.Action), "diagnosis": cmp.Or(d.Reason, d.Guidance), "trip": trip.Detail, "called": called}}
	if _, err := r.store.InsertAlert(ctx, a); err != nil {
		log.Printf("task %s: record the check-in trip alert: %v", t.ID, err)
	}
}

// commentDecision puts a decision on the issue, with a note when the
// session's end superseded it. An escalation is commented too: a session
// that pushed during the call ends pushed, and then no Escalate follows.
func (r *session) commentDecision(ctx context.Context, t kernel.Task, s sessionSpec, trip *sessionfacts.Trip, d sessionfacts.Decision, digest, note string) {
	if t.IssueNumber == 0 {
		return
	}
	repo, err := kernel.SplitRepo(t.Repository)
	if err != nil {
		return
	}
	body := fmt.Sprintf("factoryd supervisor, session %s: **%s** after the %s detector tripped.\n\nDetector: %s\nProgress: %s",
		s.id, d.Action, trip.Kind, trip.Detail, digest)
	if d.Guidance != "" {
		body += "\nGuidance: " + d.Guidance
	}
	if d.Reason != "" && d.Reason != d.Guidance {
		body += "\nReason: " + d.Reason
	}
	if note != "" {
		body += "\n\n" + note
	}
	if _, err := r.forgejo.CreateIssueComment(ctx, repo.Owner, repo.Name, t.IssueNumber, r.untrusted(t, body)); err != nil {
		log.Printf("task %s: comment supervisor decision: %v", t.ID, err)
	}
}

// abandon snapshots the trip so the next session continues from it.
func (r *session) abandon(recorder *SessionRecorder, trip *sessionfacts.Trip) *sessionfacts.Trip {
	restart, _ := json.Marshal(map[string]string{"resume": "findings", "trip": string(trip.Kind)})
	if err := recorder.Snapshot(context.Background(), trip.Findings, restart); err != nil {
		log.Printf("snapshot trip: %v", err)
	}
	return trip
}

// awaitPodStart waits for the pod to leave Pending and returns the pod as
// it read it then. A container waiting on a cause no wait removes ends it
// with a *sessionfacts.StartFailure: at once, or, for a configuration error, once the
// same container has waited with it for configErrorGrace, since the kubelet's
// view of a secret written just before the pod can lag. factoryd stopping
// ends it with errWorkerStop (the retry creates the pod anew); a timeout is
// a *podPending, which says what the pod waits on. A pod pinned to node,
// where its room need was taken, that the scheduler refuses room there
// (RoomRefused) ends at once with roomRefused's error.
func (r *session) awaitPodStart(ctx context.Context, ns, podName string, timeout time.Duration, node string, need kube.PodNeed, workerStop <-chan struct{}) (kube.PodDiagnosis, error) {
	start := time.Now()
	deadline := start.Add(timeout)
	// configSince is when each container's configuration error began
	configSince := map[string]time.Time{}
	var last kube.PodDiagnosis
	for now := time.Now(); now.Before(deadline); now = time.Now() {
		d, err := r.kube.PodDiagnosis(ctx, ns, podName)
		if err == nil && d.Phase != "" && d.Phase != "Pending" {
			return d, nil
		}
		if err != nil && !errors.Is(err, kernel.ErrNotFound) {
			return kube.PodDiagnosis{}, err
		}
		if err == nil {
			last = d
		}
		if node != "" && RoomRefused(d, now) {
			return kube.PodDiagnosis{}, r.roomRefused(ctx, podName, node, need, WaitsOn(d), now.Sub(start))
		}
		for _, c := range d.Containers {
			step := startStep(c)
			if step == sessionfacts.StepContainerConfig {
				since, seen := configSince[c.Name]
				if !seen {
					configSince[c.Name] = now
				}
				if !seen || now.Sub(since) < configErrorGrace {
					continue
				}
			} else {
				delete(configSince, c.Name)
			}
			if step != "" {
				return kube.PodDiagnosis{}, &sessionfacts.StartFailure{Step: step, Text: "start failed: " + step + ": " + c.Waiting()}
			}
		}
		select {
		case <-ctx.Done():
			return kube.PodDiagnosis{}, ctx.Err()
		case <-workerStop:
			return kube.PodDiagnosis{}, errWorkerStop
		case <-time.After(min(r.startPoll, time.Until(deadline))):
		}
	}
	return kube.PodDiagnosis{}, &podPending{pod: podName, after: timeout, on: WaitsOn(last)}
}

// roomRefused is the end of the start of pod, which requests need, pinned
// to node, where the scheduler refuses it room (on, its words) after it
// waited after: the placer takes the refusal as a read of node
// (Placer.Refused), and an activity the workflow scheduled after its wait
// step fails with sessionfacts.ErrRoomLost, so the workflow waits for room
// again and counts no pod that never started. A run from before the wait
// step ends its session not started, a *podPending.
func (r *session) roomRefused(ctx context.Context, pod, node string, need kube.PodNeed, on string, after time.Duration) error {
	if r.Placer != nil {
		r.Placer.Refused(node, need, on)
	}
	if ctx.Value(roomWaitedKey{}) == nil {
		return &podPending{pod: pod, after: after.Round(time.Second), on: on}
	}
	return temporal.NewNonRetryableApplicationError(sessionfacts.NodeWaitReason+"the scheduler refused pod "+pod+" room on node "+node+": "+on, sessionfacts.ErrRoomLost, nil)
}

// podPending is a session whose pod never ran: still Pending when its
// start's wait ran out (on is what it waits on, WaitsOn: a node with the
// capacity it requests or a pull that has not failed for good), or not
// even awaited because the session's window was over by then (over). No
// container of it ran.
type podPending struct {
	pod   string
	after time.Duration
	on    string
	over  time.Duration
}

func (p *podPending) Error() string {
	if p.over > 0 {
		return fmt.Sprintf("pod %s was not started: the session's window ended %s before", p.pod, p.over.Round(time.Second))
	}
	why := fmt.Sprintf("pod %s still pending after %s", p.pod, p.after)
	if p.on != "" {
		why += ": " + p.on
	}
	return why
}
