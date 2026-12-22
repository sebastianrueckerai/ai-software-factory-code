package factoryd

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// ArchitectAuditAnswer is the architect's one call of audit at a plan's end.
type ArchitectAuditAnswer struct {
	Rules  string                 `json:"rules" desc:"what the structure rules must protect now, after this plan: the rules that were off, changed, added or removed where the plan changed what they protect"`
	Record ArchitectRecord        `json:"record" desc:"the record for the decision log"`
	Rework []ArchitectAuditRework `json:"rework,omitempty" desc:"cards for code the plan left in a bad state, at most five, none when the state is good"`
}

// ArchitectAuditRework is one card of rework the audit asks for.
type ArchitectAuditRework struct {
	Title string `json:"title"`
	Brief string `json:"brief"`
}

// auditMost is the most rework cards an audit asks for.
const auditMost = 5

func init() {
	prompts.RegisterAnswer[ArchitectAuditAnswer]("architect-audit")
}

// Faults are the faults of a that its schema does not name: a record
// title that gives no file name and more than five rework cards.
func (a ArchitectAuditAnswer) Faults(any) []prompts.Fault {
	var out []prompts.Fault
	if t := strings.TrimSpace(a.Record.Title); t != "" && !decisionName.MatchString(path.Base(codehealth.DecisionPath(codehealth.Decision{Number: 1, Title: t}))) {
		out = append(out, prompts.Fault{Line: fmt.Sprintf("record.title: %q gives the record no file name: use Latin letters or digits", a.Record.Title)})
	}
	if n := len(a.Rework); n > auditMost {
		out = append(out, prompts.Fault{Line: fmt.Sprintf("rework: %d given, at most %d", n, auditMost)})
	}
	return out
}

// ArchitectAuditCheck is the faults of args as the arguments of audit: its
// schema's and the answer's own.
func ArchitectAuditCheck(args []byte) []string {
	tool, _ := auditAnswerTool()
	_, faults, _ := check(tool, reflect.TypeFor[ArchitectAuditAnswer](), nil, args, false)
	var out []string
	for _, f := range faults {
		out = append(out, f.Line)
	}
	return out
}

func auditAnswerTool() (prompts.Tool, error) {
	p, err := prompts.Build("architect-audit", nil)
	if err != nil {
		return prompts.Tool{}, err
	}
	tool, _ := p.Answer()
	return tool, nil
}

// ArchitectAudit is the audit's answer tool.
const ArchitectAudit = "audit"

// ArchitectAuditTools are the tools the architect audits with, and audit, the one
// that ends its conversation, last.
func ArchitectAuditTools() []CheckinTool {
	all := ArchitectTools()
	audit, _ := auditAnswerTool()
	return append(all[:len(all)-1:len(all)-1], CheckinTool{Name: ArchitectAudit, Description: "Give your audit. Call it one time.", Parameters: audit.Parameters})
}

// ArchitectAuditCard is one card of the plan as the audit reads it: its title, its
// state and its pull request's changed files.
type ArchitectAuditCard struct {
	Title, State string
	Files        []ArchitectFile
	// MoreFiles are the changed files past the most a line names.
	MoreFiles int
}

// ArchitectAuditMaterial is what the audit's first request carries.
type ArchitectAuditMaterial struct {
	Plan      ArchitectPlan
	Cards     []ArchitectAuditCard
	MoreCards int
	RuleFile  string
	Decisions []string
	// Elsewhere are the rules of the plan that another plan holds off on
	// main, so the check does not run them yet.
	Elsewhere []string
}

// The most of each part the audit's first request carries.
const (
	auditOutcome   = 150
	auditCards     = 60
	auditFiles     = 20
	auditRuleBytes = 8 << 10
	auditCardBytes = 24 << 10
	// auditLastLine is the room the part Cards keeps for its last line.
	auditLastLine = 32
)

// ArchitectAuditStatement is the audit's material, each part under its label line.
func ArchitectAuditStatement(m ArchitectAuditMaterial) string {
	var cards []string
	size, left := 0, m.MoreCards
	for i, c := range m.Cards {
		var files []string
		for _, f := range c.Files {
			files = append(files, fmt.Sprintf("%s +%d -%d", f.Path, f.Added, f.Deleted))
		}
		if c.MoreFiles > 0 {
			files = append(files, fmt.Sprintf("and %d more files", c.MoreFiles))
		}
		line := fmt.Sprintf("%s: %s: %s", strings.TrimSpace(c.Title), c.State, cmp.Or(strings.Join(files, ", "), "no changed files"))
		if size += len(line) + 1; size > auditCardBytes-auditLastLine {
			left += len(m.Cards) - i
			break
		}
		cards = append(cards, line)
	}
	if left > 0 {
		cards = append(cards, fmt.Sprintf("and %d more cards", left))
	}
	parts := []string{
		m.Plan.part(auditOutcome),
		"Cards:\n" + cmp.Or(strings.Join(cards, "\n"), "none"),
		"Rule file:\n" + cmp.Or(strings.TrimSpace(m.RuleFile), "none"),
		"Decisions:\n" + cmp.Or(strings.Join(m.Decisions, "\n"), "none"),
	}
	return strings.Join(parts, "\n\n")
}

// ArchitectAuditOutcome is how the audit's conversation ended: its answer, or
// Found, why none came.
type ArchitectAuditOutcome struct {
	Answer  *ArchitectAuditAnswer
	Found   string
	CostEUR float64
	Read    []cases.CaseRead
}

// ArchitectAuditConverse is the architect's audit of the plan that card
// t switches its rules on again for, on material m: the audit's system
// text, the material, the tools answered by tools, and audit, whose
// arguments code checks, on the alias of the purpose architect under the
// check-in's caps, booked to the card.
func (r *ladder) ArchitectAuditConverse(ctx context.Context, chat checkinChat, t kernel.Task, m ArchitectAuditMaterial, tools podTools) ArchitectAuditOutcome {
	system, err := prompts.Build("architect-audit", nil)
	if err != nil {
		return ArchitectAuditOutcome{Found: "the audit's prompt: " + err.Error()}
	}
	if chat == nil {
		return ArchitectAuditOutcome{Found: "the factory has no model client for the architect"}
	}
	limits := r.cfg.Policy().Document.Limits
	all := ArchitectAuditTools()
	var parsed ArchitectAuditAnswer
	end := converse(ctx, chat, tools, t.ID, r.callModel(t, policy.PurposeArchitect), conversation{
		System:    system,
		Statement: ArchitectAuditStatement(m),
		Evidence:  all[:len(all)-1],
		Answer:    all[len(all)-1],
		Parse: func(text string) error {
			if faults := ArchitectAuditCheck([]byte(text)); len(faults) > 0 {
				return fmt.Errorf("call %s again with each line below fixed and the rest as it was:\n%s", ArchitectAudit, strings.Join(faults, "\n"))
			}
			parsed = ArchitectAuditAnswer{}
			return json.Unmarshal([]byte(text), &parsed)
		},
		CallCap:       limits.CheckinCallCap(),
		TimeCap:       limits.CheckinTimeCap(),
		Scrub:         r.scrub,
		RepairPastCap: true,
		DueOwnLine:    true,
	})
	out := ArchitectAuditOutcome{CostEUR: end.CostEUR}
	for _, c := range end.Evidence {
		out.Read = append(out.Read, cases.CaseRead{Tool: c.Name, Args: r.scrub(c.Args), Bytes: c.ResultBytes})
	}
	switch end.Kind {
	case convAnswered:
		out.Answer = &parsed
	case convTimeCap:
		out.Found = "the architect's time cap ended its audit before an answer" + refusedText(end.Refusals)
	case convCallCap:
		out.Found = fmt.Sprintf("the architect's call cap of %d calls ended its audit before an answer", limits.CheckinCallCap()) + refusedText(end.Refusals)
	case convRefused:
		out.Found = "the model provider refused the architect's call: " + end.Detail
	case convUnreadable:
		out.Found = "the architect's audits were refused twice: " + strings.Join(end.Refusals, " / ")
	}
	return out
}

// ArchitectAuditKey is the state key of the audit card's architecture
// case.
const ArchitectAuditKey = "audit"

// auditOpening opens the stop of an audit card's case.
const auditOpening = "The plan "

// ArchitectAuditReason is the stop of the audit of plan title, which held rules
// off: the statement a human reads when the architect gives no audit.
func ArchitectAuditReason(title string, rules []string) string {
	return fmt.Sprintf("%s%q ended, and these structure rules are off for it: %s.", auditOpening, title, cmp.Or(strings.Join(rules, ", "), "none"))
}

// IsAuditCard reports whether t is the card of the architect's audit at
// a plan's end: the architect's direct card below the plan's root.
func IsAuditCard(t kernel.Task) bool {
	return t.Source == kernel.SourceArchitect && t.Track == policy.TrackDirect && t.Parent != ""
}

// auditOf is the audit card whose work card t does: the audit card itself,
// or the card that a successor or a retry carries its work on in, its
// chain walked from the audit card below t's parent. false for any other
// card.
func auditOf(ctx context.Context, store interface {
	Task(ctx context.Context, id string) (kernel.Task, bool, error)
	TasksByParent(ctx context.Context, id string) ([]kernel.Task, error)
}, t kernel.Task) (kernel.Task, bool, error) {
	if IsAuditCard(t) {
		return t, true, nil
	}
	if t.Parent == "" || t.PlanKey != "" {
		return kernel.Task{}, false, nil
	}
	children, err := store.TasksByParent(ctx, t.Parent)
	if err != nil {
		return kernel.Task{}, false, err
	}
	for _, a := range children {
		if !IsAuditCard(a) {
			continue
		}
		end, err := chainEnd(ctx, store, a, t.ID)
		if err != nil {
			return kernel.Task{}, false, err
		}
		if end.ID == t.ID {
			return a, true, nil
		}
	}
	return kernel.Task{}, false, nil
}

// chainEnd is the card that carries card k's work on now, its successors
// and replacements walked, or the card stop when the walk meets it.
func chainEnd(ctx context.Context, store interface {
	Task(ctx context.Context, id string) (kernel.Task, bool, error)
}, k kernel.Task, stop string) (kernel.Task, error) {
	seen := map[string]bool{}
	for k.ID != stop && !seen[k.ID] {
		seen[k.ID] = true
		next, ok, err := store.Task(ctx, activityio.SuccessorID(k.ID))
		if err == nil && !ok {
			next, ok, err = store.Task(ctx, plans.RetryID(k.ID))
		}
		if err != nil || !ok {
			return k, err
		}
		k = next
	}
	return k, nil
}

// auditStop is the stop of audit card t's case before its first session,
// false once it has one.
func (r *ladder) auditStop(ctx context.Context, t kernel.Task) (cases.Stop, bool, error) {
	ofCard, err := r.store.CasesOf(ctx, t.ID)
	if err != nil {
		return cases.Stop{}, false, err
	}
	for _, c := range ofCard {
		if c.Kind == casekinds.CaseArchitecture && c.StateKey == ArchitectAuditKey {
			return cases.Stop{}, false, nil
		}
	}
	root, _, err := r.Task(ctx, t.Parent)
	if err != nil {
		return cases.Stop{}, false, err
	}
	p, err := r.architectPlan(ctx, root)
	if err != nil {
		return cases.Stop{}, false, err
	}
	return cases.Stop{Kind: casekinds.CaseArchitecture, Reason: ArchitectAuditReason(p.Title, p.RulesOff)}, true, nil
}

// auditMaterial reads what the audit of plan root receives: the plan, its
// cards with their pull requests' files, the rule file on main and the
// decision log.
func (r *ladder) auditMaterial(ctx context.Context, root kernel.Task, repo kernel.Repo) (ArchitectAuditMaterial, error) {
	var m ArchitectAuditMaterial
	var err error
	if m.Plan, err = r.architectPlan(ctx, root); err != nil {
		return m, err
	}
	cards, err := PlanWaits(ctx, r.store, root.ID)
	if err != nil {
		return m, err
	}
	if len(cards) > auditCards {
		m.MoreCards, cards = len(cards)-auditCards, cards[:auditCards]
	}
	for _, k := range cards {
		c := ArchitectAuditCard{Title: brief.CardTitle(k), State: k.Status}
		if k.PRNumber != 0 {
			files, err := r.forgejo.PullRequestFiles(ctx, repo.Owner, repo.Name, k.PRNumber)
			if err != nil {
				return m, err
			}
			if len(files) > auditFiles {
				c.MoreFiles, files = len(files)-auditFiles, files[:auditFiles]
			}
			for _, f := range files {
				c.Files = append(c.Files, ArchitectFile{Path: f.Filename, Added: f.Additions, Deleted: f.Deletions})
			}
		}
		m.Cards = append(m.Cards, c)
	}
	if file := RulesFileOf(r.cfg.Policy(), root.Repository); file != "" {
		b, err := r.forgejo.FileAt(ctx, repo.Owner, repo.Name, kernel.MainBranch, file)
		if err != nil && !errors.Is(err, kernel.ErrNotFound) {
			return m, err
		}
		m.RuleFile = textutil.Truncate(string(b), auditRuleBytes)
		if m.Elsewhere, err = heldElsewhere(b, root.ID, m.Plan.RulesOff); err != nil {
			return m, err
		}
	}
	names, err := r.decisionNames(ctx, repo)
	if err != nil {
		return m, err
	}
	for _, n := range names[max(0, len(names)-architectDecisions):] {
		m.Decisions = append(m.Decisions, decisionLine(n))
	}
	return m, nil
}

// architectAudit runs the architect's audit on audit card t's case c,
// whose step stepID is in progress, and carries out its answer: the card's
// brief becomes the work that switches the plan's rules on again, one
// card is filed for each rework, and the card goes on. Whatever gives no
// audit hands the case up to the human.
func (r *ladder) architectAudit(ctx context.Context, t kernel.Task, repo kernel.Repo, c cases.Case, stepID int64) {
	f := cases.FactsOf(c)
	root, _, err := r.Task(ctx, t.Parent)
	var m ArchitectAuditMaterial
	if err == nil {
		m, err = r.auditMaterial(ctx, root, repo)
	}
	if err != nil {
		r.rungUp(ctx, t, c, f, stepID, RungOutcome{}, "", "", "the architect could not read the plan it audits: "+r.scrub(err.Error()), nil)
		return
	}
	out := r.ArchitectAuditConverse(ctx, r.Architect, t, m, architectTools{r: r, repo: repo, ref: kernel.MainBranch, onWhat: kernel.MainBranch, root: root.ID,
		project: r.projectOf(t.Repository)})
	rung := RungOutcome{CostEUR: out.CostEUR, Read: out.Read}
	if out.Answer == nil {
		r.rungUp(ctx, t, c, f, stepID, rung, "", "", out.Found, nil)
		return
	}
	a := *out.Answer
	d := codehealth.Decision{Title: strings.TrimSpace(a.Record.Title), Date: time.Now().UTC(), DecidedBy: kernel.ArchitectDecider, Case: strconv.FormatInt(c.ID, 10),
		Situation: strings.TrimSpace(a.Record.Situation), Decision: strings.TrimSpace(a.Record.Decision), Rules: strings.TrimSpace(a.Record.Rules)}
	text := ArchitectAuditBrief(m.Plan.Title, RulesFileOf(r.cfg.Policy(), t.Repository), root.ID, a.Rules, d, m.Elsewhere)
	in := ActInput{TaskID: t.ID, CaseID: c.ID, By: kernel.ArchitectDecider, Via: kernel.ViaFactoryd, Rung: 1, Read: kernel.NonNil(out.Read), CostEUR: out.CostEUR,
		Res:   cases.Resolution{Action: cases.ActContinue, Note: "The architect's audit is this card's brief now: switch the plan's structure rules on again as it says."},
		Found: fmt.Sprintf("the architect audited the plan %q: %s", m.Plan.Title, d.Title),
		Work: func(ctx context.Context) (int64, error) {
			title, _, _ := strings.Cut(t.Objective, "\n\n")
			if err := r.store.SetObjective(ctx, t.ID, title+"\n\n"+text); err != nil {
				return 0, err
			}
			return 0, r.fileRework(ctx, t, c, a.Rework)
		}}
	_, err = r.Act(ctx, in)
	var ended ErrCaseEnded
	if err != nil && !errors.As(err, &ended) && !errors.Is(err, kernel.ErrNotFound) {
		r.rungUp(ctx, t, c, f, stepID, rung, "", "", "the architect's audit could not be carried out: "+r.scrub(err.Error()), nil)
	}
}

// ArchitectAuditBrief is the brief the audit card of plan title runs on: switch
// its rules on again in file, where root holds them off, write the
// architect's rules into the file, change the rule program for a kind of
// rule the file cannot state, add the record d with its number for the
// card to fill, and run the check, which does not run the rules elsewhere
// that another plan holds off.
func ArchitectAuditBrief(title, file, root, rules string, d codehealth.Decision, elsewhere []string) string {
	d.Number = 0
	parts := []string{
		fmt.Sprintf("Switch the structure rules of the plan %q on again.", title),
		fmt.Sprintf("In %s, remove %s from every list under \"off\", and remove a key whose list is then empty.", file, root),
		"Write these rules into " + file + ": change, add or remove rules so that the file states them, and give each new rule the number of the decision record below as its record:\n\n" + strings.TrimSpace(rules),
		"Where the architect asks for a kind of rule that the rule file cannot state, change the rule program in .forgejo/layers so that it can, with its tests.",
		"Add the decision record as a new file in architecture/decisions/ with the next free number at your branch's head and this content:\n\n" + gateresults.Fenced(codehealth.DecisionFile(d)),
		"Run the check. It runs the rules that were off. Where a rule refuses code, fit the rule file to the architect's text. Change code only for a break of what that text protects.",
	}
	var held []string
	for _, rule := range elsewhere {
		held = append(held, rule+" stays off for another plan. The check does not run it yet.")
	}
	if len(held) > 0 {
		parts = append(parts, strings.Join(held, "\n"))
	}
	return strings.Join(parts, "\n\n")
}

// heldElsewhere are the keys of rule file b's off that a plan other than
// root holds, among rules or covering them: a rule of rules, or all.
// rules holding all makes every such key count.
func heldElsewhere(b []byte, root string, rules []string) ([]string, error) {
	if len(bytes.TrimSpace(b)) == 0 {
		return nil, nil
	}
	off, err := codehealth.RulesOff(b)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, rule := range slices.Sorted(maps.Keys(off)) {
		other := slices.ContainsFunc(off[rule], func(k string) bool { return k != root })
		if other && (rule == plans.RulesAll || slices.Contains(rules, rule) || slices.Contains(rules, plans.RulesAll)) {
			out = append(out, rule)
		}
	}
	return out, nil
}

// reworkID is the id of rework card i of the audit case caseID.
func reworkID(caseID int64, i int) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s %d %d", kernel.SourceRework, caseID, i)))
	return "t-" + hex.EncodeToString(sum[:6])
}

// fileRework files one agent card for each rework of audit card t's case
// c, titled Rework: and its title, with its brief; a retry files none
// twice.
func (r *ladder) fileRework(ctx context.Context, t kernel.Task, c cases.Case, rework []ArchitectAuditRework) error {
	if len(rework) == 0 {
		return nil
	}
	p, ok, err := r.store.ProjectByRepository(ctx, t.Repository)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("no project has the repository %s", t.Repository)
	}
	for i, w := range rework {
		id := reworkID(c.ID, i)
		if _, ok, err := r.store.Task(ctx, id); err != nil || ok {
			if err != nil {
				return err
			}
			continue
		}
		b := brief.Text{Title: "Rework: " + strings.TrimSpace(w.Title), Body: strings.TrimSpace(w.Brief)}
		if _, _, err := FileAgentTask(ctx, r.store, r.forgejo, r.cfg.Workflows, r.timeline, p, b, nil, kernel.Task{
			ID: id, RiskClass: "standard", Source: kernel.SourceRework, Objective: alerts.IssueObjective(b.Title, b.Body),
			BudgetEUR: policy.CardBudget(r.cfg.Policy().Document.Budget, p.Budget, policy.TrackDirect, 0)}); err != nil {
			return err
		}
	}
	return nil
}
