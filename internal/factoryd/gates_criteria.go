package factoryd

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// The criteria gate (the spec-intake concept, piece 4): on the plan's
// integration card and on a delta card, at the approval, it runs the
// plan's invariant criteria, its test criteria's proofs and its hold-outs
// against the head, writes each criterion's gate verdict row on the
// integration card and reports every one not met as a finding. A stored
// proof's run is its one blind try: green meets its criterion and the
// proof stays stored; any other outcome, or a flag from its run at main
// when it was filed, opens it, and its finding hands the builder its code and its
// output. An opened proof runs from the repository. A carried test
// criterion (kind test naming its suite and its test's name) with no
// proof row runs its named test from the tree as an opened proof does:
// a suite that holds no test of its name is a builder finding naming
// the missing test, never a held row or a prover wait. A test or
// judgement criterion whose proof is not stored yet makes no run: its
// row is unmet and says why, and no finding; while the plan's prover may
// still store any criterion's proof, the gate asks the human to wait. A
// test or judgement criterion the store left without a proof came after
// the prover filed: its line is the human's card's and its row unmet, and
// it never opens. A judgement or human criterion's proof runs as a
// test criterion's and writes an artifact, which the gate stores for the
// console: one model call judges a judgement criterion's, the human
// settles a human one. A proof that wrote no artifact has no verdict and
// opens. A judgement criterion the builder left without a verdict is an
// unmet row; one a failed call or a pod that never reached it left
// without one has no row, so the gate has not settled it and runs again
// on the next press, and its line is the card's.

// CriteriaResult is GateCriteria's verdict: Skipped names why the gate did
// not run (no plan filed, or a card of the plan that is neither its
// integration card nor a delta card); Findings are the criteria not met
// and the proofs opened, for the builder; Card are the lines no session
// can settle, a criterion the prover never proved and a plan without
// criteria, for the human's card; Escalate is the start escalation of a
// sandbox that could not start, or proofsNotStored, whose answer runs the
// gate again.
type CriteriaResult struct {
	Skipped  string   `json:",omitempty"`
	Findings []string `json:",omitempty"`
	Escalate string   `json:",omitempty"`
	// Holdouts is read by the workflow; the gate leaves it empty, since
	// no audit settles a hold-out.
	Holdouts []HoldoutGateResult `json:",omitempty"`
	Stand    *CriteriaStand      `json:",omitempty"` // the plan's criteria after this run's rows; nil when the gate skipped or the plan names no criteria
	Card     []string            `json:",omitempty"`
	// Pending: an invariant's required checks were still running, so it
	// holds no row and a later run reads them again.
	Pending bool `json:",omitempty"`
}

// maxProofMessage caps a proof's message on the timeline.
const maxProofMessage = 4 << 10

// proofsNotStored is the gate's ask while the plan's prover may still
// store a criterion's proof.
const proofsNotStored = "The plan's prover stored no proof yet. Once it does, answer to run the criteria gate again."

// The states of a gate run of a proof.
const (
	proofBlind = "blind" // a stored proof's run: its blind try
	proofOpen  = "open"  // an opened proof's run, from the repository
)

// The outcome words of an opening that are no proof* word.
const (
	proofFlagged    = "flagged"     // no run: a stored proof its run at main flagged
	proofNoArtifact = "no artifact" // a judgement or human proof's run that wrote no artifact under its name
)

// criterionRun is one run of the gate: a criterion of the plan, or a
// hold-out.
type criterionRun struct {
	id, kind    string             // id: the criterion's, or holdoutEntry(idx) for a hold-out
	suite, name string             // name "" runs the whole suite
	file        *harness.ProofFile // a stored proof's file, written into the tree first
	held        string             // the line of a criterion the gate cannot run: an unmet row
	late        bool               // held for want of a proof the store left out: a finding too
	stored      *PlanProof         // the row the run proves; nil for an invariant and a held run
	checks      bool               // an invariant: no pod run, the head's required checks are its verdict; suite stays for the line
}

// state is proofBlind for a stored proof, proofOpen for an opened one,
// "" for any other run.
func (c criterionRun) state() string {
	if c.stored == nil {
		return ""
	}
	switch c.stored.State {
	case ProofStored:
		return proofBlind
	case ProofOpened:
		return proofOpen
	}
	return ""
}

// label is "criterion <id>", or "hold-out <ID>" for a hold-out.
func (c criterionRun) label() string {
	if c.holdout() {
		return "hold-out " + c.stored.ID
	}
	return "criterion " + c.id
}

func (c criterionRun) holdout() bool { return c.stored != nil && c.stored.Origin == ProofOriginHoldout }

// flagged: a stored proof its run at main flagged when it was filed,
// which has no blind try.
func (c criterionRun) flagged() bool { return c.state() == proofBlind && c.stored.Flag != "" }

// gateRuns are the runs the gate makes for p's criteria on its proof
// rows, in plan order, then the stored and opened hold-outs in idx order:
// an invariant makes no pod run: its verdict is the head's required
// checks, whose check job tests the packages the diff reaches; any other criterion and
// a hold-out run their stored proof blind with its file (a flagged one
// makes no run and opens), or their opened one by suite and name from the
// tree. A carried test criterion (kind test naming its suite and its
// test's name) with no stored or opened row runs from the tree as an
// opened proof does, and never a held row; a kind test criterion without
// them (filed before a kind test criterion named them) and a judgement
// one without a stored or opened row is held, late when the store
// happened without it; a human one makes no run.
func gateRuns(p plans.Plan, proofs []PlanProof) []criterionRun {
	runnable := func(pp PlanProof) bool { return pp.State == ProofStored || pp.State == ProofOpened }
	proofRun := func(id, kind string, pp PlanProof) criterionRun {
		e := storedProof(pp)
		return criterionRun{id: id, kind: kind, suite: e.Suite, name: e.Name, file: e.File, stored: &pp}
	}
	stored := slices.ContainsFunc(proofs, runnable)
	var runs []criterionRun
	for _, c := range p.Criteria {
		if c.Kind == plans.CriterionInvariant {
			runs = append(runs, criterionRun{id: c.ID, kind: c.Kind, suite: goPackage(c.Suite), checks: true})
			continue
		}
		i := slices.IndexFunc(proofs, func(pp PlanProof) bool {
			return pp.Origin == ProofOriginCriterion && pp.Criterion == c.ID && runnable(pp)
		})
		switch {
		case i >= 0:
			runs = append(runs, proofRun(c.ID, c.Kind, proofs[i]))
		case c.Kind == plans.CriterionHuman:
		case c.Kind == plans.CriterionTest && c.Suite != "" && c.Name != "":
			runs = append(runs, criterionRun{id: c.ID, kind: c.Kind, suite: goPackage(c.Suite), name: c.Name})
		case stored:
			runs = append(runs, criterionRun{id: c.ID, kind: c.Kind, held: "Criterion " + c.ID + " has no stored proof: the prover filed before a later revision added it.", late: true})
		default:
			runs = append(runs, criterionRun{id: c.ID, kind: c.Kind, held: "criterion " + c.ID + ": no stored proof yet"})
		}
	}
	for _, pp := range proofs {
		if pp.Origin == ProofOriginHoldout && runnable(pp) {
			runs = append(runs, proofRun(holdoutEntry(pp.Idx), plans.CriterionTest, pp))
		}
	}
	return runs
}

// storedProof is a proof row as a runner entry: its criterion's id, or
// holdoutEntry(Idx) for a hold-out; its suite through goPackage; its file
// for every state but opened, whose test the tree holds.
func storedProof(pp PlanProof) harness.Proof {
	e := harness.Proof{ID: pp.Criterion, Suite: goPackage(pp.Suite), Name: pp.Name}
	if pp.Origin == ProofOriginHoldout {
		e.ID = holdoutEntry(pp.Idx)
	}
	if pp.State != ProofOpened {
		e.File = &harness.ProofFile{Path: pp.Path, Content: pp.Code}
	}
	return e
}

// goPackage reads a criterion's package as a directory of the repository:
// go test reads a bare path as a standard library package, and a leading
// dash as a flag.
func goPackage(p string) string {
	first, _, _ := strings.Cut(p, "/")
	if strings.HasPrefix(p, "-") || (first != "" && !strings.Contains(first, ".")) {
		return "./" + p
	}
	return p
}

// proof is the run's entry in the runner's list.
func (c criterionRun) proof() harness.Proof {
	return harness.Proof{ID: c.id, Suite: c.suite, Name: c.name, File: c.file}
}

// gateProof is one run as the gate_criteria timeline line records it: a
// criterion's, or an opened hold-out's by its own id.
type gateProof struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Suite   string `json:"suite,omitempty"`
	Name    string `json:"name,omitempty"`
	Outcome string `json:"outcome"` // a proof* constant; "" for a run with no outcome
	Met     bool   `json:"met"`
	Line    string `json:"line"`
	Message string `json:"message,omitempty"` // at most maxProofMessage
	State   string `json:"state,omitempty"`   // proofBlind or proofOpen
	Path    string `json:"path,omitempty"`    // a proof's file
	Holdout bool   `json:"holdout,omitempty"` // an opened hold-out, by its own id
	Changed bool   `json:"changed,omitempty"` // an opened proof whose file at the head is not its original
	// Artifact is a judgement or human proof's artifact, by name, when
	// its run wrote it as text
	Artifact string `json:"artifact,omitempty"`
}

// shortenEvidence keeps a proof's message readable on a card: one line,
// at most 200 bytes.
func shortenEvidence(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= 200 {
		return s
	}
	n := 200
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "..."
}

// gateResult is what the gate read for one run, by its id.
type gateResult struct {
	outcome   proofOutcome
	output    string            // the check's output as the worker sent it; an opening keeps its tail
	ran       bool              // check test started for it: a blind proof it never started had no try
	absent    bool              // an opened proof whose path holds no file at the head: no run
	changed   bool              // an opened proof whose file at the head is not its code
	artifacts map[string][]byte // the run's files under CHECK_ARTIFACTS
	dropped   []string          // the artifacts its line had no room for
	checks    ChecksResult      // an invariant's: the required checks of checked
	checked   string            // the head whose checks were read
	suite     string            // the directory the run used when its test moved from the criterion's
	declared  []string          // the directories that declare the test, two or more, when the criterion's does not
}

// openedProof is a proof this run opens.
type openedProof struct {
	run     criterionRun
	outcome string // a proof* word, proofNoArtifact, or proofFlagged
	output  string // the report's message for failed and skipped, else the check's output tail; "" when flagged; at most maxProofMessage
	text    string // "The criterion: ..." or "The hold-out: ...", the claim with its inputs and expected numbers
}

// gateReport is criteriaReport's reading of one gate.
type gateReport struct {
	findings  []string
	card      []string // the lines no session can settle: the late runs', and a judgement run the pod never reached
	unreached []string // the judgement criteria the pod never reached, and the invariants whose checks are still running: their rows but the approver's go
	pending   bool     // an invariant's checks are still running
	lines     []string // the criteria's, then the opened hold-outs'
	met       int      // the criteria met
	proofs    []gateProof
	opened    []openedProof
	holdouts  []map[string]any // the blind hold-outs that stay stored, by entry id, each with its holdoutDryVerdict
	artifacts []GateArtifact   // the judgement and human criteria's artifacts this run wrote, in plan order
	// noVerdict are the unmet rows of the judgement criteria held, or run
	// with nothing left for the judgement to read, each saying why
	noVerdict []CriterionVerdict
}

// criteriaReport judges the runs of plan p at head by their results:
// findings for the builder, lines for the comment, entries for the
// timeline, the proofs it opens. A run without a result reported nothing:
// a gate that runs and reports nothing does not pass. A held run is its
// line alone, unmet and no finding: the builder cannot act on it; a late
// one is a card line too, for the human. A stored proof that passed its
// blind try meets its criterion; one whose try the runner never made is
// its line; any other outcome, and a flag, opens it. A judgement or human
// proof's run that wrote its artifact as text is an artifact for the
// judgement or the human and keeps its output off every surface; one
// that wrote no artifact opens, whatever its report says, and one whose
// artifact did not fit the run's line is a finding and stays stored. A
// judgement criterion held, or run with nothing left for the judgement to
// read, is an unmet row, so it counts as judged and no earlier head's row
// stands; one the pod never reached is a card line, and its rows but the
// approver's go (unreached). A blind hold-out that
// stays stored, green or never tried, is no line, no entry and no
// finding: its verdict alone, on the hold-outs.
func criteriaReport(p plans.Plan, head string, runs []criterionRun, results map[string]gateResult) gateReport {
	rep := gateReport{proofs: make([]gateProof, 0, len(runs)), holdouts: []map[string]any{}}
	for _, c := range runs {
		g := gateProof{ID: c.id, Kind: c.kind, Suite: c.suite, Name: c.name, Line: c.held, State: c.state()}
		if c.stored != nil {
			g.Path = c.stored.Path
		}
		if c.holdout() {
			g.ID, g.Holdout = c.stored.ID, true
		}
		open := func(outcome, output string) {
			o := openedProof{run: c, outcome: outcome, output: output, text: claimText(p, c)}
			rep.opened = append(rep.opened, o)
			rep.findings = append(rep.findings, openedFinding(o, head))
		}
		res, ok := results[c.id]
		switch {
		case c.held != "":
			if c.late {
				rep.card = append(rep.card, c.held)
			}
		case c.flagged():
			g.Line = c.label() + ": its proof was flagged " + c.stored.Flag + " by its run at main, so it had no blind try"
			open(proofFlagged, "")
		case c.checks:
			at := res.checked[:min(8, len(res.checked))]
			switch res.checks.State {
			case ChecksSuccess:
				g.Outcome, g.Met, g.Line = proofPassed, true, c.label()+": the required checks passed on "+at
			case ChecksPending:
				line := c.label() + ": the required checks are still running on " + at
				rep.card, rep.lines, rep.unreached, rep.pending = append(rep.card, line), append(rep.lines, line), append(rep.unreached, c.id), true
				continue
			default:
				header := c.label() + ": the required checks are not green on " + at
				g.Outcome, g.Line = ProofFailed, header
				finding := header
				if len(res.checks.Findings) > 0 {
					var names []string
					for _, f := range res.checks.Findings {
						names = append(names, strings.SplitN(f, "\n", 2)[0])
					}
					g.Line += ": " + shortenEvidence(strings.Join(names, "; "))
					finding += ":\n" + strings.Join(res.checks.Findings, "\n")
				}
				rep.findings = append(rep.findings, finding)
			}
		case res.absent:
			g.Line = fmt.Sprintf("%s: its open proof is not at %s in %s", c.label(), c.stored.Path, textutil.ShortSHA(head))
			rep.findings = append(rep.findings, g.Line+": commit the test below there.\n"+c.name+" in "+c.suite+":\n"+fenced(c.stored.Code))
		default:
			if !ok {
				res.outcome = proofOutcome{proofNoReport, "the run reported nothing"}
			}
			o := res.outcome
			g.Outcome, g.Met, g.Line = o.Outcome, o.Outcome == proofPassed, criterionLine(c, res)
			g.Message, g.Changed = textutil.Truncate(o.Message, maxProofMessage), res.changed
			blind := c.state() == proofBlind
			output := proofOutput(o, res.output)
			switch {
			case c.kind == plans.CriterionJudgement || c.kind == plans.CriterionHuman:
				name, at := c.stored.Artifact, textutil.ShortSHA(head)
				content, wrote := res.artifacts[name]
				g.Met = false
				switch {
				case wrote && (!utf8.Valid(content) || bytes.IndexByte(content, 0) >= 0):
					g.Message, g.Line = "", c.label()+": its artifact "+name+" is not text: no verdict"
					rep.findings = append(rep.findings, g.Line)
				case wrote:
					g.Message, g.Line, g.Artifact = "", c.label()+": "+c.name+" in "+c.suite+" wrote "+name, name
					rep.artifacts = append(rep.artifacts, GateArtifact{Criterion: c.id, Name: name, Head: head, Content: string(content)})
				case slices.Contains(res.dropped, name):
					g.Message, g.Line = "", c.label()+": artifact "+name+" was too large for the run's line"
					rep.findings = append(rep.findings, g.Line)
				case !res.ran && c.kind == plans.CriterionJudgement:
					rep.card, rep.unreached = append(rep.card, g.Line), append(rep.unreached, c.id)
				case !res.ran:
					rep.findings = append(rep.findings, g.Line)
				case blind:
					g.Line = c.label() + ": its blind proof wrote no artifact " + name + " at " + at
					open(proofNoArtifact, output)
				default:
					g.Line = c.label() + ": its open proof wrote no artifact " + name + " at " + at
					rep.findings = append(rep.findings, g.Line)
				}
			case blind && c.holdout() && (g.Met || !res.ran):
				rep.holdouts = append(rep.holdouts, map[string]any{"id": c.id, "verdict": holdoutDryVerdict(o)})
				continue
			case g.Met:
			case blind && res.ran:
				open(o.Outcome, output)
			default:
				rep.findings = append(rep.findings, g.Line)
			}
		}
		if c.kind == plans.CriterionJudgement && g.Artifact == "" && !slices.Contains(rep.unreached, c.id) {
			why := c.held
			if why == "" {
				why = strings.TrimSuffix(strings.TrimPrefix(g.Line, c.label()+": "), ": no verdict")
			}
			rep.noVerdict = append(rep.noVerdict, CriterionVerdict{Criterion: c.id, Verdict: "unmet", Evidence: "no verdict: " + why, Kind: c.kind})
		}
		if g.Met && !g.Holdout {
			rep.met++
		}
		rep.lines = append(rep.lines, g.Line)
		rep.proofs = append(rep.proofs, g)
	}
	return rep
}

// claimText is run c's claim with its inputs and expected numbers: its
// criterion's in p, or its hold-out's; a judgement or human criterion's
// with what its artifact shows.
func claimText(p plans.Plan, c criterionRun) string {
	what, claim, inputs, expected := "criterion", "", "", ""
	if c.holdout() {
		what, claim, inputs, expected = "hold-out", c.stored.Claim, c.stored.Inputs, c.stored.Expected
	} else if i := slices.IndexFunc(p.Criteria, func(pc plans.PlanCriterion) bool { return pc.ID == c.id }); i >= 0 {
		pc := p.Criteria[i]
		if pc.Kind == plans.CriterionJudgement || pc.Kind == plans.CriterionHuman {
			// a judgement criterion names what its artifact shows in its
			// inputs, a human one in its evidence
			return fmt.Sprintf("The criterion: %s. The artifact shows: %s.", strings.TrimSuffix(pc.Claim, "."), strings.TrimSuffix(cmp.Or(pc.Inputs, pc.Evidence), "."))
		}
		claim, inputs, expected = pc.Claim, pc.Inputs, pc.Expected
	}
	return fmt.Sprintf("The %s: %s. Inputs: %s. Expected: %s.", what,
		strings.TrimSuffix(claim, "."), strings.TrimSuffix(inputs, "."), strings.TrimSuffix(expected, "."))
}

// openedFinding is the builder's finding for a proof that opens at head:
// why, where to commit its test and what to do, its claim, its code and
// the output of its run.
func openedFinding(o openedProof, head string) string {
	at := textutil.ShortSHA(head)
	why := map[string]string{
		ProofFailed:     "its blind proof ran red at " + at,
		ProofMissing:    "its blind proof ran no test of its name at " + at,
		proofSkipped:    "its blind proof skipped at " + at,
		proofNoReport:   "its blind proof wrote no report at " + at,
		proofNoArtifact: "its blind proof wrote no artifact " + o.run.stored.Artifact + " at " + at,
		proofFlagged:    "its proof was flagged " + o.run.stored.Flag + " by its run at main, so it had no blind try",
	}[o.outcome]
	s := o.run.label() + ": " + why + ". It is open now. Commit the test below at " + o.run.stored.Path + " and make it pass: " +
		"fix the implementation, or the test where it is wrong, or raise the question on the card when the criterion cannot hold.\n" +
		o.text + "\n" + o.run.name + " in " + o.run.suite + ":\n" + fenced(o.run.stored.Code)
	if o.output != "" {
		s += "\nIts output:\n" + fenced(o.output)
	}
	return s
}

// criterionLine is a run's line for the comment and the card: a run
// whose test moved names the directory it ran in and the criterion's, a
// run whose test two other directories declare names them.
func criterionLine(r criterionRun, res gateResult) string {
	o := res.outcome
	what := r.name + " in " + cmp.Or(res.suite, r.suite)
	if r.name == "" {
		what = "suite " + r.suite
	}
	s := what
	switch o.Outcome {
	case proofPassed:
		s += " passed"
	case ProofFailed:
		s += " failed"
	case ProofMissing:
		s = "no test " + what
		if r.name == "" {
			s = what + " ran no tests"
		}
	case proofSkipped:
		s += " skipped"
		if r.name == "" {
			s += " every test"
		}
	}
	switch {
	case res.suite != "":
		s += " (the criterion names " + r.suite + ")"
	case len(res.declared) > 0:
		s += " (declared in " + strings.Join(res.declared, ", ") + ")"
	}
	switch ev := shortenEvidence(o.Message); {
	case ev == "":
	case o.Outcome == proofPassed:
		s += " (" + ev + ")"
	default:
		s += ": " + ev
	}
	return r.label() + ": " + s
}

// GateEvidence is the evidence of criterion id's row in its parts, as
// gateRows and criterionLine write it: its state, blind or open ("" for
// none), and its line without the state and the "criterion <id>: " it
// leads with. A row of another writer is its line whole.
func GateEvidence(id, evidence string) (state, line string) {
	line = evidence
	for _, s := range []string{proofBlind, proofOpen} {
		if rest, ok := strings.CutPrefix(line, s+": "); ok {
			state, line = s, rest
			break
		}
	}
	return state, strings.TrimPrefix(line, "criterion "+id+": ")
}

// gateRows are the gate's verdict rows, one per criterion of kind test
// and invariant: met for one that passed, unmet for any other, its line
// the evidence, after its state when it has one.
func gateRows(proofs []gateProof) []CriterionVerdict {
	rows := make([]CriterionVerdict, 0, len(proofs))
	for _, g := range proofs {
		if g.Holdout || (g.Kind != plans.CriterionTest && g.Kind != plans.CriterionInvariant) {
			continue
		}
		verdict, evidence := "unmet", g.Line
		if g.Met {
			verdict = "met"
		}
		if g.State != "" {
			evidence = g.State + ": " + g.Line
		}
		rows = append(rows, CriterionVerdict{Criterion: g.ID, Verdict: verdict, Evidence: evidence, Kind: g.Kind})
	}
	return rows
}

// CriteriaCard says whether the card of key answers plan p's criteria:
// p's integration card, or a delta card, whose key p does not hold.
func CriteriaCard(p plans.Plan, key string) bool {
	i := slices.IndexFunc(p.Cards, func(c plans.PlanCard) bool { return c.Key == key })
	return i < 0 || p.Cards[i].Role == kernel.RoleIntegration
}

// openedProofs are the proofs in state opened of p, t's plan, when t is its integration card or a delta card; nil for any other task.
func (r *gates) openedProofs(ctx context.Context, t kernel.Task, p plans.Plan) ([]PlanProof, error) {
	if !kernel.IsPlanCard(t) || !CriteriaCard(p, t.PlanKey) {
		return nil, nil
	}
	rows, err := r.store.PlanProofs(ctx, t.Parent)
	return slices.DeleteFunc(rows, func(pp PlanProof) bool { return pp.State != ProofOpened }), err
}

// codeLines is the lines of code as a diff counts them: a last line
// without its newline counts too.
func codeLines(code string) int {
	n := strings.Count(code, "\n")
	if code != "" && !strings.HasSuffix(code, "\n") {
		n++
	}
	return n
}

// proofAtHead reads path at commit: present false when the path holds no
// file.
func (r *gates) proofAtHead(ctx context.Context, repo kernel.Repo, commit, path string) (content []byte, present bool, err error) {
	content, err = r.forgejo.FileAt(ctx, repo.Owner, repo.Name, commit, path)
	switch {
	case errors.Is(err, kube.ErrForgejoNotFound):
		return nil, false, nil
	case errors.Is(err, forge.ErrAnswerTooLong):
		// cut at Forgejo's answer bound, past any proof's code: it differs
		return content, true, nil
	}
	return content, err == nil, err
}

// GateCriteria runs the plan's criteria against the pull request head, or
// main's head when pr is 0, in a fresh sandbox with no agent: one runner
// pod runs every gate run that is
// not held, flagged or absent at the head, the hold-outs last, through the
// tree's check test. An invariant criterion runs no pod: HeadChecks reads
// the required checks of checked, or of commit when checked is empty,
// once; success meets the criterion, failure or a timeout leaves it unmet
// with the checks as findings, and pending leaves it no row and a card
// line. A plan card that is neither the integration card
// nor a delta card: not run, the timeline says why. A read of the proof
// rows, or of an opened proof's file, that fails is the activity's error,
// so it runs again. A plan that names no criteria names no proof: that is
// a card line, for the human. While proofsPending, the gate runs nothing,
// writes the held rows and asks proofsNotStored. The rows land on the
// plan's integration card; each proof the gate opens is a proof_opened
// event on the card and on the plan, once per head, before its row turns
// opened. The artifacts the run wrote are stored on the integration card,
// and each judgement criterion's is judged (judgeArtifacts) before the
// comment on the pull request, which main's head has none of; the stand
// is read from that card's rows after them. The
// namespace and the token go when it ends, however it ends.
func (r *gates) GateCriteria(ctx context.Context, taskID string, pr int64, commit, checked string) (CriteriaResult, error) {
	// the namespace wait, the image pull and the tests take minutes
	defer beatUntilDone(ctx, "criteria")()
	t, repo, err := r.task(ctx, taskID)
	if err != nil {
		return CriteriaResult{}, err
	}
	if !kernel.IsPlanCard(t) {
		r.record(ctx, t.ID, "gate_criteria", gateEnd(t, GateCriteria, map[string]any{"pr": pr, "commit": commit, "skipped": "no plan filed"}))
		return CriteriaResult{Skipped: "no plan filed"}, nil
	}
	p, _, err := planOfStore(ctx, r.store, t.Parent, t.ID)
	if err != nil {
		return CriteriaResult{}, err
	}
	if !CriteriaCard(p, t.PlanKey) {
		const skipped = "not the plan's integration card or a delta card"
		r.record(ctx, t.ID, "gate_criteria", gateEnd(t, GateCriteria, map[string]any{"pr": pr, "commit": commit, "skipped": skipped}))
		return CriteriaResult{Skipped: skipped}, nil
	}
	home, err := IntegrationCard(ctx, r.store, t.Parent, p)
	if err != nil {
		return CriteriaResult{}, err
	}
	rows, err := r.store.PlanProofs(ctx, t.Parent)
	if err != nil {
		return CriteriaResult{}, err
	}
	writer := ""
	if pr != 0 {
		writer = t.ID
	}
	waits, err := r.proofsPending(ctx, t, rows, p)
	if err != nil {
		return CriteriaResult{}, err
	}
	// the hold-outs run after the criteria, so no criterion's run sees a
	// hold-out's file; a green one's verdict reaches the timeline line
	// alone, by entry id
	runs := gateRuns(p, rows)
	if waits {
		// no proof is stored: the held rows stand, and the answer runs the whole gate
		var held []criterionRun
		for _, c := range runs {
			if c.held != "" {
				held = append(held, c)
			}
		}
		rep := criteriaReport(p, commit, held, nil)
		if err := r.store.PutGateVerdicts(ctx, writer, home.ID, CriteriaSourceGate, gateRows(rep.proofs), nil); err != nil {
			return CriteriaResult{}, err
		}
		if err := r.store.PutGateVerdicts(ctx, writer, home.ID, CriteriaSourceJudgement, rep.noVerdict, nil); err != nil {
			return CriteriaResult{}, err
		}
		r.record(ctx, t.ID, "gate_criteria", gateEnd(t, GateCriteria, map[string]any{"pr": pr, "commit": commit, "proofs": rep.proofs, "escalate": proofsNotStored}))
		return CriteriaResult{Escalate: proofsNotStored}, nil
	}
	results := map[string]gateResult{}
	var entries []harness.Proof
	var checks *gateResult
	for _, c := range runs {
		switch {
		case c.held != "" || c.flagged():
			continue
		case c.checks:
			if checks == nil {
				head := cmp.Or(checked, commit)
				res, err := r.HeadChecks(ctx, taskID, head)
				if err != nil {
					return CriteriaResult{}, err
				}
				checks = &gateResult{checks: res, checked: head}
			}
			results[c.id] = *checks
			continue
		case c.state() == proofOpen:
			content, present, err := r.proofAtHead(ctx, repo, commit, c.stored.Path)
			if err != nil {
				return CriteriaResult{}, fmt.Errorf("read %s at the head: %w", c.stored.Path, err)
			}
			if !present {
				results[c.id] = gateResult{absent: true}
				continue
			}
			results[c.id] = gateResult{changed: string(content) != c.stored.Code}
		}
		entries = append(entries, c.proof())
	}
	if len(entries) > 0 {
		// a sandbox that cannot start is the start escalation, as a
		// reproduction's is
		cannotStart := func(err error) (CriteriaResult, error) {
			var f *sessionfacts.StartFailure
			if !errors.As(err, &f) {
				return CriteriaResult{}, err
			}
			r.record(ctx, t.ID, "gate_criteria", gateEnd(t, GateCriteria, map[string]any{"pr": pr, "commit": commit, "start_failed": f.Text}))
			return CriteriaResult{Escalate: f.Escalation(sessionfacts.ThenCriteria)}, nil
		}
		done, err := r.reproSandbox(ctx, &t, repo)
		if err != nil {
			return cannotStart(err)
		}
		defer done()
		ref := ""
		if pr != 0 {
			ref = pullRef(pr)
		}
		ran, outcomes, err := r.runProofs(ctx, t, repo, ref, commit, "", entries, proofsBudget)
		// a pod that ended early leaves the criteria it did not reach
		// unmet; a hold-out it did not reach is no verdict, so the
		// activity fails and runs again
		var ended *proofsEnded
		if errors.As(err, &ended) && !slices.ContainsFunc(runs, func(c criterionRun) bool { return c.holdout() && slices.Contains(ended.unreached, c.id) }) {
			err = nil
		}
		if err != nil {
			return cannotStart(err)
		}
		for _, e := range entries {
			run, ok := ran[e.ID]
			g := results[e.ID]
			g.outcome, g.output, g.ran, g.artifacts, g.dropped = outcomes[e.ID], run.Output, ok && run.Started, run.Artifacts, run.Dropped
			g.suite, g.declared = run.Suite, run.Declared
			results[e.ID] = g
		}
	}
	rep := criteriaReport(p, commit, runs, results)
	if len(p.Criteria) == 0 {
		rep.card = append(rep.card, "criteria gate: the plan names no criteria")
	}
	opened := make([]string, 0, len(rep.opened))
	for _, o := range rep.opened {
		opened = append(opened, cmp.Or(o.run.stored.Criterion, o.run.stored.ID))
	}
	if err := r.store.PutGateVerdicts(ctx, writer, home.ID, CriteriaSourceGate, gateRows(rep.proofs), nil); err != nil {
		return CriteriaResult{}, err
	}
	if err := r.store.PutGateVerdicts(ctx, writer, home.ID, CriteriaSourceJudgement, rep.noVerdict, rep.unreached); err != nil {
		return CriteriaResult{}, err
	}
	for _, o := range rep.opened {
		if err := r.openProof(ctx, t, commit, o); err != nil {
			return CriteriaResult{}, err
		}
	}
	judged, unjudged, met, err := r.judgeArtifacts(ctx, t, writer, home.ID, p, rep.artifacts)
	if err != nil {
		return CriteriaResult{}, err
	}
	rep.findings, rep.card = append(rep.findings, judged...), append(rep.card, unjudged...)
	stand, err := r.criteriaStand(ctx, home.ID, p)
	if err != nil {
		return CriteriaResult{}, err
	}
	all := slices.Concat(rep.findings, rep.card)
	of := 0
	for _, c := range p.Criteria {
		if gateJudged(c.Kind) {
			of++
		}
	}
	switch {
	case pr == 0:
	case slices.ContainsFunc(runs, func(c criterionRun) bool { return c.held == "" }):
		r.commentOnce(ctx, t, repo, pr, r.untrusted(t, criteriaComment(commit, rep.met+met, of, rep.lines)))
	case len(all) > 0:
		// nothing ran: an empty plan
		r.commentOnce(ctx, t, repo, pr, r.untrusted(t, fmt.Sprintf("The criteria gate on %s: no criterion ran.\n\n%s",
			commit, fenced(strings.Join(all, "\n")))))
	}
	r.record(ctx, t.ID, "gate_criteria", gateEnd(t, GateCriteria, map[string]any{"pr": pr, "commit": commit,
		"proofs": rep.proofs, "holdouts": rep.holdouts, "opened": opened, "findings": all}))
	if pr != 0 {
		// an invariant read another head's checks: the record names no head
		judged := commit
		if checks != nil && checks.checked != commit {
			judged = ""
		}
		r.timeline.RecordRow(ctx, t.ID, kernel.EventCriteriaJudged, kernel.FactoryDecider, kernel.ViaFactoryd, map[string]any{"pr": pr, "head": judged})
	}
	return CriteriaResult{Findings: rep.findings, Card: rep.card, Stand: stand, Pending: rep.pending}, nil
}

// criteriaStand is how plan p's criteria stand on the rows of home, its
// integration card; nil for a plan without criteria.
func (r *gates) criteriaStand(ctx context.Context, home string, p plans.Plan) (*CriteriaStand, error) {
	if len(p.Criteria) == 0 {
		return nil, nil
	}
	rows, err := r.store.CriteriaVerdicts(ctx, home)
	if err != nil {
		return nil, err
	}
	s := &CriteriaStand{}
	for _, c := range p.Criteria {
		s.IDs = append(s.IDs, c.ID)
	}
	for _, c := range openCriteria(p, rows) {
		s.Open = append(s.Open, c.ID)
		if _, ok := StandingRow(rows, c); !ok && c.Kind == plans.CriterionHuman {
			s.Human = append(s.Human, c.ID)
		}
	}
	return s, nil
}

// openProof records o's opening at head on card t and on its plan, unless
// the timeline holds it already, and then turns its row opened, whatever
// the store answers: a retry after a stop between the two records no
// second event. The detail carries the proof's run at main when the
// prover filed it, if its row kept one.
func (r *gates) openProof(ctx context.Context, t kernel.Task, head string, o openedProof) error {
	pp := o.run.stored
	id := cmp.Or(pp.Criterion, pp.ID)
	detail := map[string]any{"criterion": id, "head": head, "outcome": o.outcome, "message": o.output,
		"path": pp.Path, "suite": o.run.suite, "name": o.run.name, "code": pp.Code}
	if o.outcome == proofFlagged {
		detail["message"] = pp.Flag
	}
	if pp.Result != "" {
		detail["at_main"], detail["at_main_output"] = pp.Result, pp.Output
	}
	if o.run.holdout() {
		detail["holdout"] = pp.Claim + ": " + pp.Inputs + ": " + pp.Expected
	}
	for _, task := range []string{t.ID, t.Parent} {
		if !r.timeline.hasEvent(ctx, task, kernel.EventProofOpened, map[string]string{"criterion": id, "head": head}) {
			r.timeline.RecordEvent(ctx, task, kernel.EventProofOpened, detail)
		}
	}
	_, err := r.store.OpenPlanProof(ctx, t.Parent, pp.Idx)
	return err
}

// proofsPending tells whether card t's plan p owes a criterion's proof
// (proofsDue) its prover may still store: no store happened, and the
// prover is open and not final, or not opened yet under a policy that can
// run one while the plan's foundation card, when it names one, has not
// ended other than done (proverDue opens none then).
func (r *gates) proofsPending(ctx context.Context, t kernel.Task, rows []PlanProof, p plans.Plan) (bool, error) {
	if len(proofsDue(p, nil)) == 0 ||
		slices.ContainsFunc(rows, func(pp PlanProof) bool { return pp.State == ProofStored || pp.State == ProofOpened }) {
		return false, nil
	}
	prover, ok, err := r.store.ReportOf(ctx, t.Parent, kernel.SourceProver)
	if err != nil || ok {
		return ok && !kernel.Final(prover.Status), err
	}
	card, named, err := r.foundationCard(ctx, t.Parent, p)
	if err != nil || (named && kernel.Final(card.Status) && card.Status != "done") {
		return false, err
	}
	return proverUnfit(r.cfg.Policy()) == "", nil
}

// criteriaComment is the gate's comment on the pull request: the head, how
// many of the gate's of criteria it met, the judgement's among them, and
// its lines.
func criteriaComment(commit string, met, of int, lines []string) string {
	return fmt.Sprintf("The criteria gate on %s: %d of %d criteria met. A human settles the human criteria at the approval.\n\n%s",
		commit, met, of, fenced(strings.Join(lines, "\n")))
}
