package cardfaces

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// HoldoutRow is an extra promise of a plan's round: its proof, its index
// among the round's from 1, and whether the plan's confirmation waits for
// its answer.
type HoldoutRow struct {
	gateresults.PlanProof
	Index   int
	Decides bool
}

// ErrRequestSpec is a request whose spec does not read, which names no
// rows to read.
var ErrRequestSpec = errors.New("the request's spec does not read")

// RequestAnswers says request a is the body of case c: a merge request of
// the merge case that names it, a resource request of its case of the
// resource kind (the export's shape, as the store opens no case of its own
// for one), a criteria request of the criteria case that names it, a
// plan's of a question or the confirmation of its revision, or of one that
// names no revision. The case names the request by its id however its
// facts decode the number.
func RequestAnswers(a kernel.ApprovalRequest, c cases.Case) bool {
	id, named := c.Facts["approval"]
	raw, _ := json.Marshal(id)
	mine := string(raw) == fmt.Sprint(a.ID)
	switch c.Kind {
	case casekinds.CaseMergeApproval:
		return a.Kind == kernel.ApprovalMerge && mine
	case casekinds.CaseKind(kernel.ApprovalResource):
		return a.Kind == kernel.ApprovalResource && (!named || mine)
	case casekinds.CasePlanCriteria:
		return (a.Kind == kernel.ApprovalCriteria || a.Kind == kernel.ApprovalCriteriaRerun) && mine
	case casekinds.CasePlanQuestion, casekinds.CasePlanConfirmation:
		var spec plans.PlanSpec
		revision := PlanCaseRevision(c)
		return a.Kind == kernel.ApprovalPlan && json.Unmarshal(a.Spec, &spec) == nil && spec.Revision == revision
	}
	return false
}

// HealedLeft is the story's last line of a merge whose checks healed.
const HealedLeft = "The checks healed after a re-run."

// ShowsCases says card t shows its cases at the human, cases: an open
// card shows them all, a finished one only for a plan's wait, its
// criteria, a held plan, its issue left open after its end or a helper's
// case.
func ShowsCases(t kernel.Task, ofCard []cases.Case) bool {
	return slices.ContainsFunc(ofCard, func(o cases.Case) bool {
		return !kernel.Final(t.Status) || cases.PlanWaitCase(o, t) || o.Kind == casekinds.CasePlanCriteria || o.Kind == casekinds.CasePlanHeld || endedCardCase(o, t) || o.TaskID != t.ID
	})
}

// CardCases are the cases at the human among live that card shows, its
// own and those of its live helpers, in reading order: by id, a plan's in
// the plan's order (OrderPlanCases); none when it shows none (ShowsCases).
func CardCases(card BoardTask, live []cases.Case) []cases.Case {
	var out []cases.Case
	for _, c := range live {
		if c.Status == cases.CaseAtHuman && (c.TaskID == card.ID || slices.ContainsFunc(card.Helpers, func(h BoardTask) bool { return h.ID == c.TaskID })) {
			out = append(out, c)
		}
	}
	if !ShowsCases(card.Task, out) {
		return nil
	}
	slices.SortFunc(out, func(a, b cases.Case) int { return cmp.Compare(a.ID, b.ID) })
	OrderPlanCases(out)
	return out
}

// PlanCaseRevision is plan case c's revision: its facts', else the one its
// state key names after "@r", 0 for neither.
func PlanCaseRevision(c cases.Case) int {
	if revision := FactInt(c, "revision"); revision > 0 {
		return revision
	}
	_, head, _ := strings.Cut(c.StateKey, "@")
	revision, _ := strconv.Atoi(strings.TrimPrefix(head, "r"))
	return max(revision, 0)
}

// OrderPlanCases puts a plan's cases, which sit in the list where its
// newest case does, in reading order: the newest revision first, its
// questions by index, then its confirmation.
func OrderPlanCases(list []cases.Case) {
	var at []int
	var plan []cases.Case
	for i, c := range list {
		if PlanCase(c) {
			at, plan = append(at, i), append(plan, c)
		}
	}
	confirmation := func(c cases.Case) int {
		if c.Kind == casekinds.CasePlanConfirmation {
			return 1
		}
		return 0
	}
	slices.SortStableFunc(plan, func(a, b cases.Case) int {
		return cmp.Or(cmp.Compare(PlanCaseRevision(b), PlanCaseRevision(a)), cmp.Compare(confirmation(a), confirmation(b)),
			cmp.Compare(FactInt(a, "index"), FactInt(b, "index")))
	})
	for j, i := range at {
		list[i] = plan[j]
	}
}

// RungsAsk is ask as page of a request's case reads it: the rungs' view,
// and with recommended their recommendation, without the face the ask
// stored, which the request's rows write anew. A recommendation that names
// one promise stands on that promise's page alone.
func RungsAsk(ask cases.CaseAsk, page cases.Case, recommended bool) cases.CaseAsk {
	out := cases.CaseAsk{At: ask.At, Analysis: ask.Analysis, Detail: map[string]any{}}
	keys := []string{"info"}
	if recommended {
		keys = append(keys, "recommendation", "recommended_by", "preselected")
	}
	for _, k := range keys {
		if v, ok := ask.Detail[k]; ok {
			out.Detail[k] = v
		}
	}
	if pre, ok := out.Detail["preselected"].(map[string]any); ok {
		args, _ := pre["args"].(map[string]any)
		criterion, _ := args["criterion"].(string)
		if p, on := PromiseOn(page); criterion != "" && (!on || p.ID != criterion) {
			delete(out.Detail, "preselected")
		}
	}
	return out
}

// endedCardCase says case c is a flag on ended card t about what the card
// left: the issue it left open (issue_open_after_end), or a promise of a
// done plan without a test its cards can make pass (DonePlanFlags). It
// stands beside the card at rest.
func endedCardCase(c cases.Case, t kernel.Task) bool {
	flag, _ := c.Facts["flag"].(string)
	return kernel.Final(t.Status) && c.Kind == casekinds.CaseMonitorFlag && (flag == "issue_open_after_end" || slices.Contains(cases.DonePlanFlags, flag))
}

// BoardDigest is a project's board as a few lines at At: its live cards
// with their flags, the queue with what holds each card, the work slots,
// the open plans by their cards' statuses, and the caps.
type BoardDigest struct {
	At    time.Time
	Cards []BoardDigestCard   // live cards: not done, failed or closed, and not in the queue
	Queue []BoardDigestQueued // queued cards no slot took yet, in filing order
	Slots BoardDigestSlots
	// Nodes are the cluster's nodes that take work, with no Placer none;
	// NodesUnread says they could not be read
	Nodes       []BoardDigestNode
	NodesUnread bool
	Plans       []BoardDigestPlan
	Caps        []BoardDigestCap
}

// BoardDigestNode is a node's memory in bytes, all of it that pods may ask
// for and what is left Free, and the sessions and checks of every project
// that hold it.
type BoardDigestNode struct {
	Name             string
	Memory, Free     int64
	Sessions, Checks int
}

// BoardDigestCard is a live card: its status and gate, the time since its
// newest status event, whether it holds a work slot, and its digest's
// flags. Blind and Criteria count its plan's criteria a blind gate row
// met, of all the plan's, for an integration card. Unreadable is why its
// digest could not be read, "" when it could.
type BoardDigestCard struct {
	Issue           int
	Status, Gate    string
	Age             time.Duration
	SlotHeld        bool
	Flags           []carddigest.DigestFlag
	Unreadable      string
	Blind, Criteria int
	Wait            string // its wait for a node's room (sessionfacts.NodeWaitReason), "" for none
}

// BoardDigestQueued is a queued card, by issue and task id (the one name
// a card without an issue has), and what holds it: a human's hold, its
// line and the time since it was put, else the reason admit last refused
// it ("waits on #N", "project month cap", "work bound H of B" with H the
// slots held then) and Age, the time since the first refusal with that
// reason. A card admit never refused is "no issue" while it has none,
// else "next", with no age.
type BoardDigestQueued struct {
	Issue  int
	TaskID string
	Reason string
	Age    time.Duration
}

// BoardDigestSlots are the work slots the project's cards hold, and its
// work_in_progress.
type BoardDigestSlots struct{ Held, Bound int }

// BoardDigestPlan is an open plan: its issue, its name, its cards by
// status, its proofs stored or opened of those its prover owes, and its
// live prover's status, "" when none runs. Unreadable says its newest
// revision does not decode.
type BoardDigestPlan struct {
	Issue                      int
	Name                       string
	Children                   map[string]int
	ProofsStored, ProofsWanted int
	Prover                     string
	Unreadable                 bool
}

// BoardDigestCap is a cap by name, the spend it counts and its size, and
// the reset its count starts at, nil without one.
type BoardDigestCap struct {
	Name             string
	SpentEUR, CapEUR float64
	Hit              bool
	Reset            *policy.CapReset
}

// Render is the board digest as text: a head line, one line per live
// card, then the queue, the nodes, the open plans with the proofs they owe and their
// live prover, and the caps.
func (b BoardDigest) Render() string {
	var s strings.Builder
	fmt.Fprintf(&s, "cards %d live · slots %d of %d · queue %d\n", len(b.Cards)+len(b.Queue), b.Slots.Held, b.Slots.Bound, len(b.Queue))
	for _, c := range b.Cards {
		if c.Unreadable != "" {
			fmt.Fprintf(&s, "%-6s %-21s digest unreadable: %s\n", fmt.Sprintf("#%d", c.Issue), carddigest.StatusText(c.Status, c.Gate), c.Unreadable)
			continue
		}
		slot, flags := "", ""
		if c.SlotHeld {
			slot = "slot"
		}
		if len(c.Flags) > 0 {
			flags = "flags " + carddigest.FlagsText(c.Flags)
		}
		age := fmt.Sprintf("%dh%02dm", int(c.Age/time.Hour), int(c.Age%time.Hour/time.Minute))
		line := fmt.Sprintf("%-6s %-21s %-7s  %-4s", fmt.Sprintf("#%d", c.Issue), carddigest.StatusText(c.Status, c.Gate), age, slot)
		if c.Criteria > 0 {
			line += fmt.Sprintf("  blind %d of %d", c.Blind, c.Criteria)
		}
		line += "  " + flags
		if c.Wait != "" {
			line = strings.TrimRight(line, " ") + "  " + c.Wait
		}
		s.WriteString(strings.TrimRight(line, " ") + "\n")
	}
	if len(b.Queue) > 0 {
		s.WriteString("queue:\n")
	}
	for _, q := range b.Queue {
		card := fmt.Sprintf("#%d", q.Issue)
		if q.Issue == 0 {
			card += " " + q.TaskID
		}
		why := q.Reason
		if age := q.Age.Truncate(time.Minute); age > 0 {
			if strings.HasSuffix(why, ".") {
				why += " It has waited " + textutil.DurationText(age) + "."
			} else {
				why += " for " + textutil.DurationText(age)
			}
		}
		fmt.Fprintf(&s, "%-5s  %s\n", card, why)
	}
	if len(b.Nodes) > 0 {
		s.WriteString("nodes, with the sessions and checks of every project:\n")
	}
	if b.NodesUnread {
		s.WriteString("nodes: they cannot be read now, so no new session starts until they can\n")
	}
	for _, n := range b.Nodes {
		gi := func(b int64) string { return fmt.Sprintf("%.1fGi", float64(b)/(1<<30)) }
		fmt.Fprintf(&s, "%s  memory: pods ask for %s of %s, %s free · %s · %s\n", n.Name, gi(n.Memory-n.Free), gi(n.Memory), gi(n.Free),
			textutil.Plural(n.Sessions, "session", "sessions"), textutil.Plural(n.Checks, "check", "checks"))
	}
	if len(b.Plans) > 0 {
		s.WriteString("plans:\n")
	}
	for _, p := range b.Plans {
		name := strings.TrimSpace(fmt.Sprintf("#%d %s", p.Issue, p.Name))
		if p.Unreadable {
			fmt.Fprintf(&s, "%s  unreadable\n", name)
			continue
		}
		var counts []string
		for _, status := range planStatusOrder {
			if n := p.Children[status]; n > 0 {
				counts = append(counts, fmt.Sprintf("%s %d", status, n))
			}
		}
		line := cmp.Or(strings.Join(counts, " · "), "no cards")
		if p.ProofsWanted > 0 {
			line += fmt.Sprintf(" · proofs %d of %d stored", p.ProofsStored, p.ProofsWanted)
		}
		if p.Prover != "" {
			line += " · prover " + p.Prover
		}
		fmt.Fprintf(&s, "%s  %s\n", name, line)
	}
	caps := make([]string, len(b.Caps))
	for i, c := range b.Caps {
		caps[i] = fmt.Sprintf("%s %s of %s EUR", c.Name, textutil.EUR(c.SpentEUR), textutil.EUR(c.CapEUR))
		if c.Hit {
			caps[i] += " (hit)"
		}
		if c.Reset != nil {
			caps[i] += " (" + CapResetWords(*c.Reset, b.At) + ")"
		}
	}
	s.WriteString("caps:\n" + strings.Join(caps, " · ") + "\n")
	return s.String()
}

// CapResetWords says reset r as of now: its time in UTC (resetStamp), who
// pressed it and the count it ended.
func CapResetWords(r policy.CapReset, now time.Time) string {
	return fmt.Sprintf("reset %s by %s, %s EUR before", resetStamp(r.At, now), r.Login, textutil.EUR(r.BeforeEUR))
}

// resetStamp is the time in UTC of a reset pressed at at, dated when that
// was on another UTC day than now's.
func resetStamp(at, now time.Time) string {
	return kernel.Moment{At: at, Layout: carddigest.ResetLayout(at, now)}.Words()
}
