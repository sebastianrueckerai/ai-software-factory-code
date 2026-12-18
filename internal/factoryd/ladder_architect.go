package factoryd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"path"
	"reflect"
	"regexp"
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
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

// The answers of the architect's decide tool; keep and change are actions
// of an option a human picks too, beside close.
const (
	ArchitectKeep    = "keep"
	ArchitectChange  = "change"
	ArchitectPropose = "propose"
	ArchitectAsk     = "ask"
)

// The bounds code holds the architect's answer to.
const (
	architectAdviceWords   = 150
	architectQuestionWords = 40
	architectLabelChars    = 40
	architectFewest        = 2
	architectMost          = 4
)

// ArchitectAnswer is the architect's one call of decide.
type ArchitectAnswer struct {
	Answer      string            `json:"answer" enum:"keep,change,propose,ask"`
	Advice      string            `json:"advice,omitempty" desc:"keep: where the code belongs so that the rule holds, packages and files, at most 150 words"`
	Spec        string            `json:"spec,omitempty" desc:"change: the spec of the change"`
	Record      ArchitectRecord   `json:"record,omitempty" desc:"change: the record for the decision log"`
	Question    string            `json:"question,omitempty" desc:"propose and ask: one sentence, at most 40 words"`
	Situation   string            `json:"situation,omitempty"`
	Numbers     string            `json:"numbers,omitempty" desc:"the numbers that matter, or none"`
	Options     []ArchitectOption `json:"options,omitempty" desc:"two to four"`
	Recommended int               `json:"recommended,omitempty" desc:"the number of the option you recommend, counted from 1"`
	Reason      string            `json:"reason,omitempty" desc:"why you recommend it"`
	Missing     string            `json:"missing,omitempty" desc:"without a recommendation: the information that is missing for one"`
}

// ArchitectRecord is the part of a decision record the architect writes.
type ArchitectRecord struct {
	Title     string `json:"title"`
	Situation string `json:"situation"`
	Decision  string `json:"decision"`
	Rules     string `json:"rules,omitempty"`
}

// ArchitectOption is one option a human may pick, with the payload of its
// action.
type ArchitectOption struct {
	Label  string          `json:"label" desc:"at most 40 characters"`
	What   string          `json:"what" desc:"what the factory does after it"`
	Cost   string          `json:"cost"`
	Risk   string          `json:"risk"`
	Action string          `json:"action" enum:"keep,change,close"`
	Advice string          `json:"advice,omitempty" desc:"keep: as the answer keep"`
	Spec   string          `json:"spec,omitempty" desc:"change: as the answer change"`
	Record ArchitectRecord `json:"record,omitempty" desc:"change: as the answer change"`
}

func init() {
	prompts.RegisterAnswer[ArchitectAnswer]("architect")
}

// Faults are the parts of a that its answer needs and lacks, or that break
// a bound, one line each.
func (a ArchitectAnswer) Faults(any) []string {
	switch a.Answer {
	case ArchitectKeep:
		return adviceFaults("advice", a.Advice)
	case ArchitectChange:
		return changeFaults("", a.Spec, a.Record)
	case ArchitectPropose, ArchitectAsk:
		return a.cardFaults()
	}
	return nil
}

func (a ArchitectAnswer) cardFaults() []string {
	var out []string
	switch q := strings.TrimSpace(a.Question); {
	case q == "":
		out = append(out, "question: missing: give the question to the human in one sentence")
	case len(strings.Fields(q)) > architectQuestionWords:
		out = append(out, fmt.Sprintf("question: %d words, at most %d", len(strings.Fields(q)), architectQuestionWords))
	case len(brief.SentenceBreaks(q)) > 0:
		out = append(out, "question: more than one sentence, give one")
	}
	if strings.TrimSpace(a.Situation) == "" {
		out = append(out, "situation: missing: say the rule, the card and why you cannot decide alone")
	}
	if strings.TrimSpace(a.Numbers) == "" {
		out = append(out, "numbers: missing: give the numbers that matter, or the text none")
	}
	if n := len(a.Options); n < architectFewest || n > architectMost {
		out = append(out, fmt.Sprintf("options: %d given, give %d to %d", n, architectFewest, architectMost))
	}
	for i, o := range a.Options {
		at := fmt.Sprintf("options[%d].", i)
		if n := len([]rune(strings.TrimSpace(o.Label))); n > architectLabelChars {
			out = append(out, fmt.Sprintf("%slabel: %d characters, at most %d", at, n, architectLabelChars))
		}
		if slices.ContainsFunc(a.Options[:i], func(p ArchitectOption) bool {
			return strings.EqualFold(strings.TrimSpace(p.Label), strings.TrimSpace(o.Label))
		}) {
			out = append(out, fmt.Sprintf("%slabel: %q is the label of an earlier option, give each option its own", at, o.Label))
		}
		switch o.Action {
		case ArchitectKeep:
			out = append(out, adviceFaults(at+"advice", o.Advice)...)
		case ArchitectChange:
			out = append(out, changeFaults(at, o.Spec, o.Record)...)
		}
	}
	switch {
	case a.Recommended != 0 && (a.Recommended < 1 || a.Recommended > len(a.Options)):
		out = append(out, fmt.Sprintf("recommended: %d names no option, give a number from 1 to %d", a.Recommended, len(a.Options)))
	case a.Recommended != 0 && strings.TrimSpace(a.Reason) == "":
		out = append(out, "reason: missing: say why you recommend the option")
	case a.Recommended == 0 && strings.TrimSpace(a.Missing) == "":
		out = append(out, "recommended: missing: give the option you recommend with its reason, or the information that is missing for a recommendation")
	}
	return out
}

func adviceFaults(field, advice string) []string {
	switch n := len(strings.Fields(advice)); {
	case n == 0:
		return []string{field + ": missing: tell the working agent where its code belongs so that the rule holds"}
	case n > architectAdviceWords:
		return []string{fmt.Sprintf("%s: %d words, at most %d", field, n, architectAdviceWords)}
	}
	return nil
}

func changeFaults(at, spec string, rec ArchitectRecord) []string {
	var out []string
	if strings.TrimSpace(spec) == "" {
		out = append(out, at+"spec: missing: write the spec of the change")
	}
	switch {
	case rec == (ArchitectRecord{}):
		out = append(out, at+"record: missing: give the record for the decision log with its title, situation and decision")
	case strings.TrimSpace(rec.Title) != "" && !decisionName.MatchString(path.Base(codehealth.DecisionPath(codehealth.Decision{Number: 1, Title: rec.Title}))):
		out = append(out, fmt.Sprintf("%srecord.title: %q gives the record no file name: use Latin letters or digits", at, rec.Title))
	}
	return out
}

// ArchitectCheck is the faults of args as the arguments of decide: its
// schema's and the answer's own.
func ArchitectCheck(args []byte) []string {
	tool, _ := architectAnswerTool()
	_, faults, _ := check(tool, reflect.TypeFor[ArchitectAnswer](), nil, args, false)
	var out []string
	for _, f := range faults {
		out = append(out, f.Line)
	}
	return out
}

func architectAnswerTool() (prompts.Tool, error) {
	p, err := prompts.Build("architect", nil)
	if err != nil {
		return prompts.Tool{}, err
	}
	tool, _ := p.Answer()
	return tool, nil
}

// The tools of the architect's conversation.
const (
	ArchitectDecide   = "decide"
	architectReadFile = "read_file"
	architectListDir  = "list_dir"
	architectStats    = "code_stats"
	architectDecision = "decision"
	architectLines    = 200
	architectEntries  = 200
	// the bytes of the lines one read_file gives
	architectReadBytes = 24 << 10
)

// ArchitectTools are the tools the architect reads with, and decide, the
// one that ends its conversation, last.
func ArchitectTools() []CheckinTool {
	str := func(desc string) map[string]any {
		s := map[string]any{"type": "string"}
		if desc != "" {
			s["description"] = desc
		}
		return s
	}
	object := func(props map[string]any, required ...string) map[string]any {
		return map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false}
	}
	decide, _ := architectAnswerTool()
	return []CheckinTool{
		{Name: architectReadFile, Description: "Read a file of this repository.",
			Parameters: object(map[string]any{"path": str(""), "from_line": map[string]any{"type": "integer"}}, "path")},
		{Name: architectListDir, Description: "List a folder of this repository.",
			Parameters: object(map[string]any{"path": str("")}, "path")},
		{Name: architectStats, Description: codehealth.ToolAbout,
			Parameters: object(map[string]any{"path": str(codehealth.PathAbout), "detail": map[string]any{"type": "boolean", "description": codehealth.DetailAbout}}, "path")},
		{Name: architectDecision, Description: "Read one record of the decision log by its number.",
			Parameters: object(map[string]any{"number": map[string]any{"type": "integer"}}, "number")},
		{Name: ArchitectDecide, Description: "Give your decision. Call it one time.", Parameters: decide.Parameters},
	}
}

// ArchitectFile is one file the card's pull request changes.
type ArchitectFile struct {
	Path           string
	Added, Deleted int
}

// ArchitectMaterial is what the architect's first request carries of one
// case.
type ArchitectMaterial struct {
	Rule     string
	Refusals []string
	Title    string
	Brief    string
	// Files are the pull request's changed files; none without one.
	Files     []ArchitectFile
	RuleCards int
	// Decisions are the decision log's lines, newest last.
	Decisions []string
	// Stats are the summaries of code_stats for the changed files'
	// directories.
	Stats []string
}

// The most of each part the first request carries.
const (
	architectTexts     = 3
	architectBrief     = 300
	architectFiles     = 40
	architectDecisions = 50
	architectDirs      = 5
)

// ArchitectStatement is the case material of the first request, each part
// under its label line.
func ArchitectStatement(m ArchitectMaterial) string {
	var change []string
	for _, f := range m.Files {
		change = append(change, fmt.Sprintf("%s +%d -%d", f.Path, f.Added, f.Deleted))
	}
	if len(m.Files) == 0 {
		change = []string{"the card has no pull request yet"}
	}
	parts := []string{
		"Rule:\n" + strings.Join(append([]string{m.Rule}, m.Refusals...), "\n"),
		"Card:\n" + strings.TrimSpace(m.Title+"\n\n"+m.Brief),
		"Change:\n" + strings.Join(change, "\n"),
		fmt.Sprintf("Refusals:\nthis rule refused %d cards in 28 days", m.RuleCards),
		"Decisions:\n" + cmp.Or(strings.Join(m.Decisions, "\n"), "none"),
		"Statistics:\n" + cmp.Or(strings.Join(m.Stats, "\n\n"), "none"),
	}
	return strings.Join(parts, "\n\n")
}

var wordRun = regexp.MustCompile(`\S+`)

// firstWords is s up to the end of its nth word.
func firstWords(s string, n int) string {
	loc := wordRun.FindAllStringIndex(s, n+1)
	if len(loc) <= n {
		return strings.TrimSpace(s)
	}
	return strings.TrimSpace(s[:loc[n-1][1]])
}

// ArchitectOutcome is how the architect's conversation ended: its answer,
// or Found, why none came.
type ArchitectOutcome struct {
	Answer  *ArchitectAnswer
	Found   string
	CostEUR float64
	Read    []cases.CaseRead
}

// ArchitectConverse is the architect's conversation on card t's case of
// material m: the architect's prompt, the material, the tools answered by
// tools, and decide, whose arguments code checks, on the alias of the
// purpose architect under the check-in's caps, booked to the card.
func (r *ladder) ArchitectConverse(ctx context.Context, chat checkinChat, t kernel.Task, m ArchitectMaterial, tools podTools) ArchitectOutcome {
	system, err := prompts.Build("architect", nil)
	if err != nil {
		return ArchitectOutcome{Found: "the architect's prompt: " + err.Error()}
	}
	if chat == nil {
		return ArchitectOutcome{Found: "the factory has no model client for the architect"}
	}
	limits := r.cfg.Policy().Document.Limits
	all := ArchitectTools()
	var parsed ArchitectAnswer
	end := converse(ctx, chat, tools, t.ID, r.callModel(t, policy.PurposeArchitect), conversation{
		System:    system,
		Statement: ArchitectStatement(m),
		Evidence:  all[:len(all)-1],
		Answer:    all[len(all)-1],
		Parse: func(text string) error {
			if faults := ArchitectCheck([]byte(text)); len(faults) > 0 {
				return fmt.Errorf("call %s again with each line below fixed and the rest as it was:\n%s", ArchitectDecide, strings.Join(faults, "\n"))
			}
			parsed = ArchitectAnswer{}
			return json.Unmarshal([]byte(text), &parsed)
		},
		CallCap:       limits.CheckinCallCap(),
		TimeCap:       limits.CheckinTimeCap(),
		Scrub:         r.scrub,
		RepairPastCap: true,
		DueOwnLine:    true,
	})
	out := ArchitectOutcome{CostEUR: end.CostEUR}
	for _, c := range end.Evidence {
		out.Read = append(out.Read, cases.CaseRead{Tool: c.Name, Args: r.scrub(c.Args), Bytes: c.ResultBytes})
	}
	switch end.Kind {
	case convAnswered:
		out.Answer = &parsed
	case convTimeCap:
		out.Found = "the architect's time cap ended its conversation before a decision" + refusedText(end.Refusals)
	case convCallCap:
		out.Found = fmt.Sprintf("the architect's call cap of %d calls ended its conversation before a decision", limits.CheckinCallCap()) + refusedText(end.Refusals)
	case convRefused:
		out.Found = "the model provider refused the architect's call: " + end.Detail
	case convUnreadable:
		out.Found = "the architect's decisions were refused twice: " + strings.Join(end.Refusals, " / ")
	}
	return out
}

// architectTools answers the architect's reads through the forge: a file
// or a folder at ref, the card's head or main, and the decision log on
// main.
type architectTools struct {
	r           *ladder
	repo        kernel.Repo
	ref, onWhat string
}

func (p architectTools) Tool(ctx context.Context, name string, args map[string]any) (string, bool, error) {
	readCut := false
	text, err := func() (string, error) {
		where, _ := args["path"].(string)
		where = strings.TrimPrefix(path.Clean("/"+strings.TrimSpace(where)), "/")
		switch name {
		case architectReadFile:
			text, cut, err := p.readFile(ctx, where, argInt(args["from_line"]))
			readCut = cut
			return text, err
		case architectListDir:
			return p.listDir(ctx, where)
		case architectStats:
			if p.r.cfg.Health == nil {
				return "", errors.New("the code statistics are not stored in this factory")
			}
			detail, _ := args["detail"].(bool)
			return p.r.cfg.Health.Stats(ctx, p.repo.String(), cmp.Or(where, "."), detail, time.Now())
		case architectDecision:
			return p.decision(ctx, argInt(args["number"]))
		}
		return "", fmt.Errorf("%s is no tool of the architect", name)
	}()
	if err != nil {
		return "", false, err
	}
	out, cut := worker.CutToolOutput(p.r.scrub(text))
	return out, cut || readCut, nil
}

// readFile gives up to 200 lines of file from line from, at most 24 KiB of
// them. A line that alone passes 24 KiB is cut, and cut says so.
func (p architectTools) readFile(ctx context.Context, file string, from int) (string, bool, error) {
	b, err := p.r.forgejo.FileAt(ctx, p.repo.Owner, p.repo.Name, p.ref, file)
	if errors.Is(err, kernel.ErrNotFound) {
		return "", false, fmt.Errorf("no file %s on %s: list its folder with %s", file, p.onWhat, architectListDir)
	}
	if err != nil {
		return "", false, err
	}
	lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	from = max(from, 1)
	if from > len(lines) {
		return "", false, fmt.Errorf("%s has %d lines on %s, so from_line %d is past its end", file, len(lines), p.onWhat, from)
	}
	var body strings.Builder
	to, cut := from, false
	for ; to <= min(from+architectLines-1, len(lines)); to++ {
		line := lines[to-1]
		if body.Len()+len(line) > architectReadBytes {
			if to > from {
				break
			}
			line, cut = textutil.Truncate(line, architectReadBytes), true
		}
		fmt.Fprintf(&body, "%d\t%s\n", to, line)
	}
	to--
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s on %s, lines %d to %d of %d:\n%s", file, p.onWhat, from, to, len(lines), body.String())
	if cut {
		fmt.Fprintf(&sb, "line %d is cut at %d bytes\n", to, architectReadBytes)
	}
	if to < len(lines) {
		fmt.Fprintf(&sb, "more: call %s with from_line %d\n", architectReadFile, to+1)
	}
	return sb.String(), cut, nil
}

func (p architectTools) listDir(ctx context.Context, dir string) (string, error) {
	entries, err := p.r.forgejo.DirEntries(ctx, p.repo.Owner, p.repo.Name, p.ref, dir)
	if errors.Is(err, kernel.ErrNotFound) {
		return "", fmt.Errorf("no folder %s on %s", cmp.Or(dir, "."), p.onWhat)
	}
	if err != nil {
		return "", err
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s on %s, %d entries:\n", cmp.Or(dir, "."), p.onWhat, len(entries))
	for i, e := range entries {
		if i == architectEntries {
			fmt.Fprintf(&sb, "and %d more\n", len(entries)-i)
			break
		}
		// the path from the root, which the scrubber reads as a path and
		// keeps, where it masks a long name with digits as a key
		name := path.Join(dir, e.Name)
		if e.Dir {
			name += "/"
		}
		sb.WriteString(name + "\n")
	}
	return sb.String(), nil
}

func (p architectTools) decision(ctx context.Context, number int) (string, error) {
	names, err := p.r.decisionNames(ctx, p.repo)
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(names, func(n string) bool { return strings.HasPrefix(n, fmt.Sprintf("%04d-", number)) })
	if i < 0 {
		return "", fmt.Errorf("no record %04d in %s on %s", number, architectDecisionsDir, kernel.MainBranch)
	}
	b, err := p.r.forgejo.FileAt(ctx, p.repo.Owner, p.repo.Name, kernel.MainBranch, architectDecisionsDir+"/"+names[i])
	return string(b), err
}

const architectDecisionsDir = "architecture/decisions"

var decisionName = regexp.MustCompile(`^(\d{4})-([a-z0-9-]+)\.md$`)

// decisionNames are the file names of repo's decision log on main, by
// number: none for a log with no folder.
func (r *ladder) decisionNames(ctx context.Context, repo kernel.Repo) ([]string, error) {
	entries, err := r.forgejo.DirEntries(ctx, repo.Owner, repo.Name, kernel.MainBranch, architectDecisionsDir)
	if errors.Is(err, kernel.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if !e.Dir && decisionName.MatchString(e.Name) {
			out = append(out, e.Name)
		}
	}
	slices.Sort(out)
	return out, nil
}

// decisionLine is a record's line in the first request: its number and
// the title its name's slug says.
func decisionLine(name string) string {
	m := decisionName.FindStringSubmatch(name)
	return m[1] + " " + textutil.Capitalize(strings.ReplaceAll(m[2], "-", " "))
}

// ArchitectReason is the stop of the case of rule, which refused the card n
// times with texts: its first word is the rule.
func ArchitectReason(rule string, n int, texts []string) string {
	return fmt.Sprintf("%s refused this card %d times.\n\n%s", rule, n, strings.Join(texts, "\n"))
}

// architectRule is the rule an architecture case's reason names.
func architectRule(reason string) string {
	rule, _, _ := strings.Cut(reason, " ")
	return rule
}

// ArchitectStop is the stop of the case that card t's next session waits
// on: the first rule of its stored refusals that the project's architect
// decides, that refused the card more often than its corrections allow,
// and whose case the card never opened. false for none.
func (r *ladder) ArchitectStop(ctx context.Context, t kernel.Task) (cases.Stop, bool, error) {
	_, project, ok := r.cfg.Policy().ProjectOf(t.Repository)
	h := r.cfg.Health
	if !ok || project.Architect == nil || h == nil {
		return cases.Stop{}, false, nil
	}
	rules, err := h.TaskRules(ctx, t.ID)
	if err != nil || len(rules) == 0 {
		return cases.Stop{}, false, err
	}
	ofCard, err := r.store.CasesOf(ctx, t.ID)
	if err != nil {
		return cases.Stop{}, false, err
	}
	for _, rule := range rules {
		if !slices.ContainsFunc(project.Architect.Rules, func(glob string) bool { ok, _ := path.Match(glob, rule); return ok }) ||
			slices.ContainsFunc(ofCard, func(c cases.Case) bool { return c.Kind == casekinds.CaseArchitecture && c.StateKey == rule }) {
			continue
		}
		n, err := h.RefusalCount(ctx, t.ID, rule)
		if err != nil {
			return cases.Stop{}, false, err
		}
		if n < project.Architect.AttemptCount()+1 {
			continue
		}
		texts, err := h.RefusalTexts(ctx, t.ID, rule, architectTexts)
		if err != nil {
			return cases.Stop{}, false, err
		}
		return cases.Stop{Kind: casekinds.CaseArchitecture, Reason: ArchitectReason(rule, n, texts)}, true, nil
	}
	return cases.Stop{}, false, nil
}

// startArchitect starts the architect on case c as rung 1's step, once: a
// case that holds a step of rung 1 starts none.
func (r *ladder) startArchitect(ctx context.Context, t kernel.Task, c cases.Case) (bool, error) {
	steps, err := r.store.CaseSteps(ctx, c.ID)
	if err != nil || slices.ContainsFunc(steps, func(s cases.CaseStep) bool { return s.Rung == 1 }) {
		return false, err
	}
	due := time.Now().Add(r.cfg.Policy().WaitsOf(t.Repository).RungAnswer)
	id, err := r.store.StartRungStep(ctx, cases.CaseStep{CaseID: c.ID, Rung: 1, Actor: kernel.ArchitectDecider, Outcome: cases.StepInProgress, DueAt: &due})
	if err != nil {
		return false, err
	}
	r.rungs.Add(1)
	go func() {
		defer r.rungs.Done()
		r.architect(context.WithoutCancel(ctx), c.ID, id)
	}()
	return true, nil
}

// architect runs the architect's conversation on case caseID, whose step
// stepID is in progress, and carries out its answer: keep and change
// through Act, propose and ask to the human with the options as the
// face's answers. Whatever gives no decision hands the case up to the
// human.
func (r *ladder) architect(ctx context.Context, caseID, stepID int64) {
	c, err := r.store.CaseByID(ctx, caseID)
	if err != nil || c.Status != cases.CaseOpen {
		return
	}
	t, repo, err := r.Task(ctx, c.TaskID)
	if err != nil {
		log.Printf("case %d: the architect reads its card: %v", caseID, r.scrub(err.Error()))
		return
	}
	defer func() {
		if p := recover(); p != nil {
			r.rungUp(ctx, t, c, cases.CaseFacts{}, stepID, RungOutcome{}, "", "", "the architect stopped on an internal error: "+r.scrub(fmt.Sprint(p)), nil)
		}
	}()
	f := cases.FactsOf(c)
	tools := architectTools{r: r, repo: repo, ref: kernel.MainBranch, onWhat: kernel.MainBranch}
	if f.Head != "" {
		tools.ref, tools.onWhat = f.Head, "the card's head "+textutil.ShortSHA(f.Head)
	}
	m, err := r.architectMaterial(ctx, t, repo, c, f)
	if err != nil {
		r.rungUp(ctx, t, c, f, stepID, RungOutcome{}, "", "", "the architect could not read its case: "+r.scrub(err.Error()), nil)
		return
	}
	out := r.ArchitectConverse(ctx, r.Architect, t, m, tools)
	rung := RungOutcome{CostEUR: out.CostEUR, Read: out.Read}
	a := out.Answer
	if a == nil {
		r.rungUp(ctx, t, c, f, stepID, rung, "", "", out.Found, nil)
		return
	}
	in := ActInput{TaskID: t.ID, CaseID: c.ID, By: kernel.ArchitectDecider, Via: kernel.ViaFactoryd, Rung: 1, Read: kernel.NonNil(out.Read), CostEUR: out.CostEUR}
	switch a.Answer {
	case ArchitectKeep:
		in.Res = cases.Resolution{Action: cases.ActContinue, Note: architectAdvice(a.Advice)}
		in.Found = "the rule holds for this card"
	case ArchitectChange:
		in.Res, in.Work = r.architectChange(t, c, kernel.ArchitectDecider, a.Spec, a.Record)
		in.Found = "the architecture changes: " + a.Record.Title
	default:
		if err := r.store.SetCaseFacts(ctx, c.ID, architectFace(*a)); err != nil {
			r.rungUp(ctx, t, c, f, stepID, rung, "", "", "the architect's question could not be stored: "+r.scrub(err.Error()), nil)
			return
		}
		r.rungUp(ctx, t, c, f, stepID, rung, "", "", "", nil)
		return
	}
	_, err = r.Act(ctx, in)
	var ended ErrCaseEnded
	if err != nil && !errors.As(err, &ended) && !errors.Is(err, kernel.ErrNotFound) {
		r.rungUp(ctx, t, c, f, stepID, rung, "", "", "the architect's decision "+a.Answer+" could not be carried out: "+r.scrub(err.Error()), nil)
	}
}

// architectAdvice is the note a keep gives the card's next session.
func architectAdvice(advice string) string {
	return "Advice from the architect: " + strings.TrimSpace(advice)
}

// architectMaterial reads the material of card t's case c of a rule: the
// stored refusals, the card, its pull request's files, the rule's cards in
// 28 days, the decision log and the statistics of the changed directories.
func (r *ladder) architectMaterial(ctx context.Context, t kernel.Task, repo kernel.Repo, c cases.Case, f cases.CaseFacts) (ArchitectMaterial, error) {
	h := r.cfg.Health
	if h == nil {
		return ArchitectMaterial{}, errors.New("the factory stores no refusals of structure rules")
	}
	m := ArchitectMaterial{Rule: c.StateKey, Title: brief.CardTitle(t)}
	_, body, _ := strings.Cut(t.Objective, "\n\n")
	m.Brief = firstWords(body, architectBrief)
	var err error
	if m.Refusals, err = h.RefusalTexts(ctx, t.ID, m.Rule, architectTexts); err != nil {
		return m, err
	}
	pr := cmp.Or(f.PR, t.PRNumber)
	if pr != 0 {
		files, err := r.forgejo.PullRequestFiles(ctx, repo.Owner, repo.Name, pr)
		if err != nil {
			return m, err
		}
		for _, pf := range files[:min(len(files), architectFiles)] {
			m.Files = append(m.Files, ArchitectFile{Path: pf.Filename, Added: pf.Additions, Deleted: pf.Deletions})
		}
	}
	now := time.Now()
	counts, err := h.RefusalsByRule(ctx, t.Repository, now.Add(-codehealth.StatsWindow), now)
	if err != nil {
		return m, err
	}
	if i := slices.IndexFunc(counts, func(rc codehealth.RuleCount) bool { return rc.Rule == m.Rule }); i >= 0 {
		m.RuleCards = counts[i].Cards
	}
	names, err := r.decisionNames(ctx, repo)
	if err != nil {
		return m, err
	}
	for _, n := range names[max(0, len(names)-architectDecisions):] {
		m.Decisions = append(m.Decisions, decisionLine(n))
	}
	var dirs []string
	for _, f := range m.Files {
		if d := path.Dir(f.Path); !slices.Contains(dirs, d) && len(dirs) < architectDirs {
			dirs = append(dirs, d)
		}
	}
	for _, d := range dirs {
		s, err := h.Stats(ctx, t.Repository, d, false, now)
		var no codehealth.Refusal
		if errors.As(err, &no) {
			s = string(no)
		} else if err != nil {
			return m, err
		}
		m.Stats = append(m.Stats, strings.TrimSpace(s))
	}
	return m, nil
}

// architectChange is the resolution of a change decided by by on card t's
// case c: the card closes, replaced by the plan its work files, whose spec
// is spec with rec as the log's next record.
func (r *ladder) architectChange(t kernel.Task, c cases.Case, by, spec string, rec ArchitectRecord) (cases.Resolution, func(context.Context) (int64, error)) {
	title := "Architecture: " + strings.TrimSpace(rec.Title)
	res := cases.Resolution{Action: cases.ActClose, Note: fmt.Sprintf("Replaced by the architect's plan %q.", title)}
	return res, func(ctx context.Context) (int64, error) {
		return 0, r.fileArchitectPlan(ctx, t, c, by, title, spec, rec)
	}
}

// fileArchitectPlan files the plan card of a change of the architecture:
// the spec, the record the plan's first card adds, and the replaced card
// as its last card, with a line for the human's inbox.
func (r *ladder) fileArchitectPlan(ctx context.Context, t kernel.Task, c cases.Case, by, title, spec string, rec ArchitectRecord) error {
	repo, err := kernel.SplitRepo(t.Repository)
	if err != nil {
		return err
	}
	names, err := r.decisionNames(ctx, repo)
	if err != nil {
		return err
	}
	number := 1
	if len(names) > 0 {
		last, _ := strconv.Atoi(names[len(names)-1][:4])
		number = last + 1
	}
	d := codehealth.Decision{Number: number, Title: strings.TrimSpace(rec.Title), Date: time.Now().UTC(), DecidedBy: by, Case: strconv.FormatInt(c.ID, 10),
		Situation: strings.TrimSpace(rec.Situation), Decision: strings.TrimSpace(rec.Decision), Rules: strings.TrimSpace(rec.Rules)}
	if err := d.Validate(); err != nil {
		return err
	}
	p, ok, err := r.store.ProjectByRepository(ctx, t.Repository)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("no project has the repository %s", t.Repository)
	}
	_, body, _ := strings.Cut(t.Objective, "\n\n")
	text := ArchitectPlanSpec(spec, c.StateKey, d, brief.CardTitle(t), body)
	b := brief.Text{Title: title, Body: text}
	plan, _, err := FilePlanTask(ctx, r.store, r.forgejo, r.cfg.Workflows, r.timeline, p, b, kernel.Task{
		ID: kernel.NewTaskID(), RiskClass: "standard", Source: kernel.SourceArchitect, Objective: alerts.IssueObjective(title, text),
		BudgetEUR: policy.CardBudget(r.cfg.Policy().Document.Budget, p.Budget, policy.TrackPlan, 0)})
	if err != nil {
		return err
	}
	r.timeline.RecordRow(ctx, plan.ID, kernel.EventCardFiled, kernel.ArchitectDecider, kernel.ViaFactoryd, map[string]any{
		"by": by, "poke": "The architect started a change of the architecture: " + d.Title + "."})
	return nil
}

// ArchitectPlanSpec is the spec of the plan that changes the architecture:
// the architect's spec, the rule the plan switches off, the record d the
// plan's first card adds, and the replaced card, title and brief, as its
// last card.
func ArchitectPlanSpec(spec, rule string, d codehealth.Decision, title, brief string) string {
	return strings.TrimSpace(spec) + "\n\n" + architectRuleLine + rule + ".\n\nDecision record. The first card of this plan adds the file " + codehealth.DecisionPath(d) +
		" with exactly this content:\n\n```\n" + codehealth.DecisionFile(d) + "```\n\nLast card of this plan: " +
		strings.TrimSuffix(strings.TrimSpace(title), ".") + ".\n\n" + strings.TrimSpace(brief)
}

// architectRuleLine opens the line of an architect's plan spec that names
// the rule the plan switches off.
const architectRuleLine = "Structure rule this plan switches off: "

var architectRuleIn = regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(architectRuleLine) + `(structure/[a-z0-9-]+)\.$`)

// ArchitectRuleOf is the rule that the spec of t, the root of an
// architect's plan, switches off: "" for any other card.
func ArchitectRuleOf(t kernel.Task) string {
	if t.Source != kernel.SourceArchitect || t.Track != policy.TrackPlan {
		return ""
	}
	if m := architectRuleIn.FindStringSubmatch(t.Objective); m != nil {
		return m[1]
	}
	return ""
}

// architectOptions is the fact of a case's architect answer, whose options
// the human picks from.
const architectAnswerFact = "architect_answer"

// architectFace are the facts the face of an architect's propose or ask
// reads: the question, the rest of its text, the options as the face's
// answers with the recommended one first, and the answer whose payloads a
// pick carries out.
func architectFace(a ArchitectAnswer) map[string]any {
	order := make([]int, 0, len(a.Options))
	if a.Recommended > 0 {
		order = append(order, a.Recommended-1)
	}
	for i := range a.Options {
		if i != a.Recommended-1 {
			order = append(order, i)
		}
	}
	offers := make([]cases.QuestionChoice, len(order))
	for k, i := range order {
		offers[k] = cases.QuestionChoice{Value: architectValue(i), Label: strings.TrimSpace(a.Options[i].Label)}
	}
	_, details, _ := strings.Cut(ArchitectText(a), "\n\n")
	return map[string]any{"ask": strings.TrimSpace(a.Question), "details": details, "offers": offers, architectAnswerFact: a}
}

func architectValue(i int) string { return "option_" + strconv.Itoa(i+1) }

// ArchitectText is the text of an architect's propose or ask as the human
// reads it: the question, the situation, the numbers, each option and the
// recommendation or what is missing for one.
func ArchitectText(a ArchitectAnswer) string {
	parts := []string{strings.TrimSpace(a.Question), "Situation: " + strings.TrimSpace(a.Situation), "Numbers: " + strings.TrimSpace(a.Numbers)}
	for i, o := range a.Options {
		parts = append(parts, fmt.Sprintf("%d. %s\nWhat happens: %s\nCost: %s\nRisk: %s", i+1, strings.TrimSpace(o.Label),
			strings.TrimSpace(o.What), strings.TrimSpace(o.Cost), strings.TrimSpace(o.Risk)))
	}
	if a.Recommended > 0 {
		parts = append(parts, fmt.Sprintf("Recommendation: option %d, %s. %s", a.Recommended, strings.TrimSpace(a.Options[a.Recommended-1].Label), strings.TrimSpace(a.Reason)))
	} else {
		parts = append(parts, "No recommendation: "+strings.TrimSpace(a.Missing))
	}
	return strings.Join(parts, "\n\n")
}

// architectAnswerOf is the architect's answer case c stores, false for
// none.
func architectAnswerOf(c cases.Case) (ArchitectAnswer, bool) {
	var a ArchitectAnswer
	b, err := json.Marshal(c.Facts[architectAnswerFact])
	if err != nil || json.Unmarshal(b, &a) != nil || len(a.Options) == 0 {
		return a, false
	}
	return a, true
}

// architectOptionOf is the option of case c's architect answer that value
// names, false for none.
func architectOptionOf(c cases.Case, value string) (ArchitectOption, bool) {
	a, ok := architectAnswerOf(c)
	if !ok {
		return ArchitectOption{}, false
	}
	for i, o := range a.Options {
		if architectValue(i) == value {
			return o, true
		}
	}
	return ArchitectOption{}, false
}

// architectOption is a human's pick of an option on card t's case c of
// the architect as the answer its action makes, with its prepared payload:
// keep the architect's advice, change the plan a human decided, close the
// card. Act writes the answer's comment. Any other answer stays as it is.
func (r *ladder) architectOption(t kernel.Task, c cases.Case, in ActInput) ActInput {
	o, ok := architectOptionOf(c, in.Res.Action)
	if !ok {
		return in
	}
	in.Post = nil
	switch o.Action {
	case ArchitectKeep:
		in.Res = cases.Resolution{Action: cases.ActContinue, Note: architectAdvice(o.Advice)}
	case ArchitectChange:
		in.Res, in.Work = r.architectChange(t, c, "human", o.Spec, o.Record)
	default:
		in.Res = cases.Resolution{Action: cases.ActClose, Note: "Closed by a human's decision in the architect's case."}
	}
	return in
}

// ArchitectOptionAnswer is the face's answer of the option of case c's
// architect answer that value names, false for none.
func ArchitectOptionAnswer(c cases.Case, value, label string) (cases.Answer, bool) {
	o, ok := architectOptionOf(c, value)
	if !ok {
		return cases.Answer{}, false
	}
	return cases.Answer{Action: value, Label: label, Effect: strings.TrimSpace(o.What), Value: value}, true
}
