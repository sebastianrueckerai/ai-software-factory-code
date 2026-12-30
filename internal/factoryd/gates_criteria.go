package factoryd

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// The criteria gate (the spec-intake concept, piece 4): on any other plan
// card, at the approval, it runs the tests of the criteria the card
// carries as their last carrier and holds the merge on each that does not
// pass (carriedGate). On the plan's
// integration card and on a delta card, at the approval, it runs the
// plan's invariant criteria, its test criteria's proofs and its hold-outs
// against the head, writes each criterion's gate verdict row on the
// integration card and reports every one not met as a finding. A stored
// proof's run is its one blind try: green meets its criterion and the
// proof stays stored; any other outcome, a test that does not build at
// the head included, or a stored proof with no blind try (noTry), opens it, and
// its finding hands the builder its code and its output. An opened proof runs from the repository. A carried test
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
// settles a human one. A red run of a criterion the model judges is a
// red test criterion's, and no call judges it. A proof that wrote no artifact has no verdict and
// opens. A judgement criterion the builder left without a verdict is an
// unmet row; one a failed call or a pod that never reached it left
// without one has no row, so the gate has not settled it and runs again
// on the next press, and its line is the card's.

// maxProofMessage caps a proof's message on the timeline.
const maxProofMessage = 4 << 10

// proverTests names owed of the wanted tests a plan's prover writes: the
// extra promises' and those of its criteria no card's builder tests.
func proverTests(owed, wanted int) string {
	return fmt.Sprintf("%d of the %s the prover writes", owed, textutil.Plural(wanted, "test", "tests"))
}

// proofsNotStored is the gate's ask while the plan's prover may still
// store the owed of the plan's wanted proofs: prover is the open one, ""
// none opened yet.
func proofsNotStored(prover string, owed, wanted int) string {
	const again = " Answer once it has stored them or ended."
	of := proverTests(owed, wanted)
	if prover == "" {
		return "The plan's prover has not started, and the plan owes " + of + ".\nIt starts once the plan's foundation card, if the plan names one, is done." + again
	}
	return "The plan's prover " + prover + " owes " + of + ".\nIt is queued, running or waiting for an answer on its own card." + again
}

// The states of a gate run of a proof.
const (
	proofBlind = "blind" // a stored proof's run: its blind try
	proofOpen  = "open"  // an opened proof's run, from the repository
)

// The outcome words of an opening that are no proof* word.
const (
	proofBroken = "broken" // no run: a stored proof with no blind try (criterionRun.noTry)
)

// criterionRun is one run of the gate: a criterion of the plan, or a
// hold-out.
type criterionRun struct {
	id, kind    string                 // id: the criterion's, or holdoutEntry(idx) for a hold-out
	suite, name string                 // name "" runs the whole suite
	file        *harness.ProofFile     // a stored proof's file, written into the tree first
	held        string                 // the line of a criterion the gate cannot run: an unmet row
	late        bool                   // held for want of a proof no prover will store: a card line too
	stored      *gateresults.PlanProof // the row the run proves, a held hold-out's row; nil for an invariant and a held criterion
	checks      bool                   // an invariant: no pod run, the head's required checks are its verdict; suite stays for the line
	model       bool                   // the review model judges its artifact (plans.ModelJudges)
}

// state is proofBlind for a stored proof, proofOpen for an opened one,
// "" for any other run.
func (c criterionRun) state() string {
	if c.stored == nil {
		return ""
	}
	switch c.stored.State {
	case gateresults.ProofStored:
		return proofBlind
	case gateresults.ProofOpened:
		return proofOpen
	}
	return ""
}

// label is "criterion <id>", or "extra promise holdout <idx>" for a
// hold-out (cases.HoldoutName).
func (c criterionRun) label() string {
	if c.holdout() {
		return "extra promise " + cases.HoldoutName(c.stored.Idx)
	}
	return "criterion " + c.id
}

func (c criterionRun) holdout() bool {
	return c.stored != nil && c.stored.Origin == gateresults.ProofOriginHoldout
}

// noTry is why stored proof c has no blind try, "" when it has one: the
// proof judgment found its test broken (cannot_pass with broken_test), or
// its test passed at main and the judgment found it asserts nothing, or
// could not be had (the gate waits while it may come, proofsPending).
func (c criterionRun) noTry() string {
	pp := c.stored
	switch {
	case c.state() != proofBlind:
		return ""
	case pp.Judgment == gateresults.JudgmentCannotPass && pp.Blocker == gateresults.BlockerBrokenTest:
		return "the review model judged its test broken"
	case pp.PassedAtMain() && pp.Asserts == gateresults.AssertsNothing:
		return "its test passed at main, and the review model judged that it would pass whatever the code did"
	case pp.PassedAtMain() && pp.Asserts == "":
		return "its test passed at main, and the review model could not judge whether it proves its claim"
	}
	return ""
}

// gateRuns are the runs the gate makes for p's criteria on its proof
// rows, in plan order, then the stored and opened hold-outs in idx order:
// an invariant makes no pod run: its verdict is the head's required
// checks, whose check job tests the packages the diff reaches; any other criterion and
// a hold-out run their stored proof blind with its file (one with no blind try, noTry,
// makes no run and opens), or their opened one by suite and name from the
// tree. A carried test criterion (kind test naming its suite and its
// test's name) with no stored or opened row runs from the tree as an
// opened proof does, and never a held row; any other test criterion and
// a judgement one without a standing proof (standing: stored or opened,
// of the definition the plan holds now), a human one the review model
// judges at autonomy too, and a kept hold-out with none, is held; a human
// one an approver judges makes no run. Why a held one holds no proof is
// the gate's to say (proofsPending).
func gateRuns(p plans.Plan, proofs []gateresults.PlanProof, autonomy string) []criterionRun {
	runnable := func(pp gateresults.PlanProof) bool {
		return pp.State == gateresults.ProofStored || pp.State == gateresults.ProofOpened
	}
	proofRun := func(id, kind string, pp gateresults.PlanProof) criterionRun {
		e := storedProof(pp)
		return criterionRun{id: id, kind: kind, suite: e.Suite, name: e.Name, file: e.File, stored: &pp, model: plans.ModelJudges(kind, autonomy)}
	}
	var runs []criterionRun
	for _, c := range p.Criteria {
		if c.Kind == plans.CriterionInvariant {
			runs = append(runs, criterionRun{id: c.ID, kind: c.Kind, suite: goPackage(c.Suite), checks: true})
			continue
		}
		i := slices.IndexFunc(proofs, func(pp gateresults.PlanProof) bool {
			return pp.Origin == gateresults.ProofOriginCriterion && pp.Criterion == c.ID && standing(p, proofDue{id: c.ID, kind: c.Kind}, pp)
		})
		switch {
		case i >= 0:
			runs = append(runs, proofRun(c.ID, c.Kind, proofs[i]))
		case plans.ApproverJudges(c.Kind, autonomy):
		case c.Kind == plans.CriterionTest && c.Suite != "" && c.Name != "":
			runs = append(runs, criterionRun{id: c.ID, kind: c.Kind, suite: goPackage(c.Suite), name: c.Name})
		default:
			runs = append(runs, criterionRun{id: c.ID, kind: c.Kind, held: "criterion " + c.ID + ": no stored proof", model: plans.ModelJudges(c.Kind, autonomy)})
		}
	}
	for _, pp := range proofs {
		switch {
		case pp.Origin != gateresults.ProofOriginHoldout:
		case runnable(pp):
			runs = append(runs, proofRun(holdoutEntry(pp.Idx), plans.CriterionTest, pp))
		case pp.State == gateresults.ProofOkayed || pp.State == gateresults.ProofFiled:
			held := pp
			runs = append(runs, criterionRun{id: holdoutEntry(pp.Idx), kind: plans.CriterionTest, held: "extra promise " + cases.HoldoutName(pp.Idx) + ": no stored test", stored: &held})
		}
	}
	return runs
}

// heldFor is held run c's line once no proof of it will come, for why
// (proofsPending): a card line for the human beside its unmet row.
func heldFor(c criterionRun, why string) criterionRun {
	c.held, c.late = "Criterion "+c.id+" has no stored proof: "+why+".", true
	if c.holdout() {
		c.held = "Extra promise " + cases.HoldoutName(c.stored.Idx) + " has no stored test: " + why + "."
	}
	return c
}

// storedProof is a proof row as a runner entry: its criterion's id, or
// holdoutEntry(Idx) for a hold-out; its suite through goPackage; its file
// for every state but opened, whose test the tree holds.
func storedProof(pp gateresults.PlanProof) harness.Proof {
	e := harness.Proof{ID: pp.Criterion, Suite: goPackage(pp.Suite), Name: pp.Name}
	if pp.Origin == gateresults.ProofOriginHoldout {
		e.ID = holdoutEntry(pp.Idx)
	}
	if pp.State != gateresults.ProofOpened {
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
	output    string                  // the check's output as the worker sent it; an opening keeps its tail
	ran       bool                    // check test started for it: a blind proof it never started had no try
	absent    bool                    // an opened proof whose path holds no file at the head: no run
	changed   string                  // an opened proof whose file at the head is not the plan's test: the two contents (changedContents)
	artifacts map[string][]byte       // the run's files under CHECK_ARTIFACTS
	dropped   []string                // the artifacts its line had no room for
	checks    activityio.ChecksResult // an invariant's: the required checks of checked
	checked   string                  // the head whose checks were read
	suite     string                  // the directory the run used when its test moved from the criterion's
	declared  []string                // the directories that declare the test, two or more, when the criterion's does not
}

// openedProof is a proof this run opens.
type openedProof struct {
	run     criterionRun
	outcome string // a proof* word, gateresults.ProofNoArtifact, or proofBroken
	output  string // the report's message for failed and skipped, else the check's output tail; "" when broken; at most maxProofMessage
	text    string // "The criterion: ..." or "The extra promise: ...", the claim with its inputs and expected numbers
}

// gateReport is criteriaReport's reading of one gate.
type gateReport struct {
	findings  []string
	card      []string // the lines no session can settle: the late runs', and a judgement run the pod never reached
	unreached []string // the judgement criteria the pod never reached, and the invariants whose checks are still running: their rows but the approver's go
	pending   bool     // an invariant's checks are still running
	lines     []string // the criteria's, then the opened hold-outs'
	met       int      // the criteria met
	proofs    []gateresults.GateProof
	opened    []openedProof
	holdouts  []map[string]any // the blind hold-outs that stay stored, by entry id, each with its holdoutDryVerdict
	artifacts []GateArtifact   // the judgement and human criteria's artifacts this run wrote, in plan order
	// noVerdict are the unmet rows of the judgement criteria held, or run
	// with nothing left for the judgement to read, each saying why
	noVerdict []gateresults.CriterionVerdict
}

// proofOutcome is what one proof's run showed: an outcome and its evidence.
type proofOutcome struct{ Outcome, Message string }

// notFound says the suite's runner ran and held no test of the name: a
// message is what failed in its place, as the suite's build or the run.
func (o proofOutcome) notFound() bool {
	return o.Outcome == gateresults.ProofMissing && o.Message == ""
}

// entryMessage is outcome o's message for its timeline entry: of a test
// not found, the last line its run said, which may tell why.
func entryMessage(o proofOutcome, output string) string {
	if o.notFound() {
		return shortenEvidence(strings.Join(LastLines(output, 1), ""))
	}
	return textutil.Truncate(o.Message, maxProofMessage)
}

// criteriaReport judges the runs of plan p at head by their results:
// findings for the builder, lines for the comment, entries for the
// timeline, the proofs it opens. A run without a result reported nothing:
// a gate that runs and reports nothing does not pass. A held run is its
// line alone, unmet and no finding: the builder cannot act on it; a late
// one is a card line too, for the human. A stored proof that passed its
// blind try meets its criterion; one whose try the runner never made is
// its line; any other outcome, and a proof with no blind try (noTry), opens it. A run of a
// criterion the review model judges that did not pass is such a red run,
// whatever it wrote, so the judgement reads a green test's artifact alone. A judgement or human
// proof's run that wrote its artifact as text is an artifact for the
// judgement or the human and keeps its output off every surface; one
// that wrote no artifact opens, whatever its report says, and one whose
// artifact did not fit the run's line is a finding and stays stored. A
// criterion the review model judges (criterionRun.model) held, or run with
// nothing left for the judgement to read, is an unmet row, so it counts as
// judged and no earlier head's row stands; one the pod never reached is a
// card line, and its rows but the approver's go (unreached). A blind hold-out that
// stays stored, green or never tried, is no line, no entry and no
// finding: its verdict alone, on the hold-outs.
func criteriaReport(p plans.Plan, head string, runs []criterionRun, results map[string]gateResult) gateReport {
	rep := gateReport{proofs: make([]gateresults.GateProof, 0, len(runs)), holdouts: []map[string]any{}}
	for _, c := range runs {
		g := gateresults.GateProof{ID: c.id, Kind: c.kind, Suite: c.suite, Name: c.name, Line: c.held, State: c.state()}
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
		case c.noTry() != "":
			g.Line = c.label() + ": " + c.noTry() + ", so it had no blind try"
			open(proofBroken, "")
		case c.checks:
			at := res.checked[:min(8, len(res.checked))]
			switch res.checks.State {
			case activityio.ChecksSuccess:
				g.Outcome, g.Met, g.Line = gateresults.ProofPassed, true, c.label()+": the required checks passed on "+at
			case activityio.ChecksPending:
				line := c.label() + ": the required checks are still running on " + at
				rep.card, rep.lines, rep.unreached, rep.pending = append(rep.card, line), append(rep.lines, line), append(rep.unreached, c.id), true
				continue
			default:
				header := c.label() + ": the required checks are not green on " + at
				g.Outcome, g.Line = gateresults.ProofFailed, header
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
			g.NotRun = true
			g.Line = fmt.Sprintf("%s: its open proof is not at %s in %s", c.label(), c.stored.Path, textutil.ShortSHA(head))
			rep.findings = append(rep.findings, g.Line+": commit the test below there.\n"+c.name+" in "+c.suite+":\n"+gateresults.Fenced(c.stored.Code))
		default:
			if !ok {
				res.outcome = proofOutcome{gateresults.ProofNoReport, "the run reported nothing"}
			}
			o := res.outcome
			g.Outcome, g.Met, g.Line = o.Outcome, o.Outcome == gateresults.ProofPassed, criterionLine(c, res)
			g.NotRun, g.NotFound = !res.ran, o.notFound()
			g.Message, g.Changed, g.Contents = entryMessage(o, res.output), res.changed != "", res.changed
			blind := c.state() == proofBlind
			output := proofOutput(o, res.output)
			red := c.model && res.ran && o.Outcome != gateresults.ProofPassed
			switch {
			case !red && (c.kind == plans.CriterionJudgement || c.kind == plans.CriterionHuman):
				name, at := c.stored.Artifact, textutil.ShortSHA(head)
				content, wrote := res.artifacts[name]
				g.Met = false
				switch {
				case wrote && (!utf8.Valid(content) || bytes.IndexByte(content, 0) >= 0):
					g.Message, g.Line = "", c.label()+": its artifact "+name+" is not text: no verdict"
					rep.findings = append(rep.findings, g.Line)
				case wrote:
					g.Message, g.Line, g.Artifact = "", c.label()+": "+c.name+" in "+c.suite+" wrote "+name, name
					rep.artifacts = append(rep.artifacts, GateArtifact{Criterion: c.id, Name: name, Head: head,
						Test: c.name, Suite: cmp.Or(res.suite, c.suite), Outcome: o.Outcome, Content: string(content)})
				case slices.Contains(res.dropped, name):
					g.Message, g.Line = "", c.label()+": artifact "+name+" was too large for the run's line"
					rep.findings = append(rep.findings, g.Line)
				case !res.ran && c.model:
					rep.card, rep.unreached = append(rep.card, g.Line), append(rep.unreached, c.id)
				case !res.ran:
					rep.findings = append(rep.findings, g.Line)
				case blind:
					g.Line = c.label() + ": its blind proof wrote no artifact $CHECK_ARTIFACTS/" + name + " at " + at
					open(gateresults.ProofNoArtifact, output)
				default:
					g.Line = c.label() + ": its open proof wrote no artifact $CHECK_ARTIFACTS/" + name + " at " + at
					rep.findings = append(rep.findings, g.Line)
				}
			case blind && c.holdout() && (g.Met || !res.ran):
				rep.holdouts = append(rep.holdouts, map[string]any{"id": c.id, "verdict": holdoutDryVerdict(o)})
				continue
			case g.Met:
			case blind && res.ran:
				open(o.Outcome, output)
			case g.NotFound && c.stored == nil:
				rep.findings = append(rep.findings, carriedFinding(p, c, g.Line, o, res.output))
			default:
				rep.findings = append(rep.findings, g.Line)
			}
		}
		if c.model && g.Artifact == "" && !slices.Contains(rep.unreached, c.id) {
			why := c.held
			if why == "" {
				why = strings.TrimSuffix(strings.TrimPrefix(g.Line, c.label()+": "), ": no verdict")
			}
			rep.noVerdict = append(rep.noVerdict, gateresults.CriterionVerdict{Criterion: c.id, Verdict: "unmet", Evidence: "no verdict: " + why, Kind: c.kind})
		}
		if g.Met && !g.Holdout {
			rep.met++
		}
		rep.lines = append(rep.lines, g.Line)
		rep.proofs = append(rep.proofs, g)
	}
	return rep
}

// carriedFinding is the builder's finding for carried criterion run c of p
// that did not pass, on its line: what to do, the claim, and the run's
// output. A test the runner did not find may be one it never can, which no
// session repairs.
func carriedFinding(p plans.Plan, c criterionRun, line string, o proofOutcome, output string) string {
	fix := fmt.Sprintf("This card carries the criterion: write its test %s in %s to the criterion's inputs and expected numbers and make it pass, "+
		"or raise the question on the card when the criterion cannot hold.", c.name, c.suite)
	if o.notFound() {
		fix = fmt.Sprintf("The runner of this suite found no test of that name. Write a test with exactly the name %s where the runner of %s finds it, "+
			"to the criterion's inputs and expected numbers, and make it pass. If that runner can never find such a name there, the criterion is at fault and not your work: "+
			"say so with `%s`, and the card's judge can send the plan back to the planner.", c.name, c.suite, policy.ToolEscalate)
	}
	finding := line + ". " + fix + "\n" + claimText(p, c)
	if out := proofOutput(o, output); out != "" {
		finding += "\nIts output:\n" + gateresults.Fenced(out)
	}
	return finding
}

// claimText is run c's claim with its inputs and expected numbers: its
// criterion's in p, or its hold-out's; a judgement or human criterion's
// with what its artifact must show.
func claimText(p plans.Plan, c criterionRun) string {
	what, claim, inputs, expected := "criterion", "", "", ""
	if c.holdout() {
		what, claim, inputs, expected = "extra promise", c.stored.Claim, c.stored.Inputs, c.stored.Expected
	} else if i := slices.IndexFunc(p.Criteria, func(pc plans.PlanCriterion) bool { return pc.ID == c.id }); i >= 0 {
		pc := p.Criteria[i]
		if pc.Kind == plans.CriterionJudgement || pc.Kind == plans.CriterionHuman {
			return artifactClaim(pc)
		}
		claim, inputs, expected = pc.Claim, pc.Inputs, pc.Expected
	}
	return fmt.Sprintf("The %s: %s. Inputs: %s. Expected: %s.", what,
		strings.TrimSuffix(claim, "."), strings.TrimSuffix(inputs, "."), strings.TrimSuffix(expected, "."))
}

// artifactClaim is judgement or human criterion pc's claim with what its
// inputs say the artifact must show, or with what its evidence says the
// human who approves it sees.
func artifactClaim(pc plans.PlanCriterion) string {
	claim := strings.TrimSuffix(pc.Claim, ".")
	if pc.Kind == plans.CriterionHuman {
		return fmt.Sprintf("The criterion: %s. The plan says a human sees: %s.", claim, strings.TrimSuffix(pc.Evidence, "."))
	}
	return fmt.Sprintf("The criterion: %s. The artifact must show: %s.", claim, strings.TrimSuffix(pc.Inputs, "."))
}

// openedFinding is the builder's finding for a proof that opens at head:
// why, where to commit its test and what to do, its claim, its code and
// the output of its run.
func openedFinding(o openedProof, head string) string {
	at := textutil.ShortSHA(head)
	why := map[string]string{
		gateresults.ProofFailed:     "its blind proof ran red at " + at,
		gateresults.ProofMissing:    "its blind proof ran no test of its name at " + at,
		gateresults.ProofSkipped:    "its blind proof skipped at " + at,
		gateresults.ProofNoReport:   "its blind proof wrote no report at " + at,
		gateresults.ProofNoArtifact: "its blind proof wrote no artifact $CHECK_ARTIFACTS/" + o.run.stored.Artifact + " at " + at,
		proofBroken:                 o.run.noTry() + ", so it had no blind try",
	}[o.outcome]
	fix := " and make it pass: fix the implementation, or the test where it is wrong, or raise the question on the card when the criterion cannot hold.\n"
	if o.outcome == proofBroken {
		fix = ". The test is what to fix first: make it fail on code that breaks its claim, then make the implementation pass it, " +
			"or raise the question on the card when the criterion cannot hold.\n"
		if pp := o.run.stored; pp.JudgmentReason != "" {
			fix += "The review model found: " + textutil.Sentence(pp.JudgmentReason) + "\n"
			if pp.Recommendation != "" {
				fix += "It recommends: " + textutil.Sentence(pp.Recommendation) + "\n"
			}
		}
	}
	s := o.run.label() + ": " + why + ". It is open now. Commit the test below at " + o.run.stored.Path + fix +
		o.text + "\n" + o.run.name + " in " + o.run.suite + ":\n" + gateresults.Fenced(o.run.stored.Code)
	if o.output != "" {
		s += "\nIts output:\n" + gateresults.Fenced(o.output)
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
	case gateresults.ProofPassed:
		s += " passed"
	case gateresults.ProofFailed:
		s += " failed"
	case gateresults.ProofMissing:
		s = "no test " + what
		if r.name == "" {
			s = what + " ran no tests"
		}
	case gateresults.ProofSkipped:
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
	case o.Outcome == gateresults.ProofPassed:
		s += " (" + ev + ")"
	default:
		s += ": " + ev
	}
	return r.label() + ": " + s
}

// gateRows are the gate's verdict rows, one per criterion of kind test
// and invariant: met for one that passed, unmet for any other, its line
// the evidence, after its state when it has one.
func gateRows(proofs []gateresults.GateProof) []gateresults.CriterionVerdict {
	rows := make([]gateresults.CriterionVerdict, 0, len(proofs))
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
		rows = append(rows, gateresults.CriterionVerdict{Criterion: g.ID, Verdict: verdict, Evidence: evidence, Kind: g.Kind})
	}
	return rows
}

// CriteriaCard says whether the card of key answers plan p's criteria:
// the integration card of the stage p cuts, or a delta card, whose key p
// does not hold.
func CriteriaCard(p plans.Plan, key string) bool {
	return !slices.ContainsFunc(p.Cards, func(c plans.PlanCard) bool { return c.Key == key }) || stageIntegration(p, key)
}

// stageIntegration tells whether key is the integration card of the stage
// p cuts, the home of the plan's verdict rows; an earlier stage's keeps
// its own.
func stageIntegration(p plans.Plan, key string) bool {
	return slices.ContainsFunc(p.Cards, func(c plans.PlanCard) bool {
		return c.Key == key && c.Role == kernel.RoleIntegration && c.Stage == p.Stage
	})
}

// openedProofs are the proofs in state opened of p, t's plan, when t is its integration card or a delta card; nil for any other task.
func (r *gates) openedProofs(ctx context.Context, t kernel.Task, p plans.Plan) ([]gateresults.PlanProof, error) {
	if !kernel.IsPlanCard(t) || !CriteriaCard(p, t.PlanKey) {
		return nil, nil
	}
	rows, err := r.store.PlanProofs(ctx, t.Parent)
	return slices.DeleteFunc(rows, func(pp gateresults.PlanProof) bool { return pp.State != gateresults.ProofOpened }), err
}

// droppedOpened are the tests, with their code, of p's extra promises dropped
// after t's criteria gate opened them (a proof_opened event of t names
// each by its id and its path), whoever dropped them: t's branch may hold
// those files, which the checks still run, and t's next session has the
// worker remove them. A path a row that is not dropped still holds is no
// dropped test. nil when t is neither p's integration card nor a delta
// card.
func (r *gates) droppedOpened(ctx context.Context, t kernel.Task, p plans.Plan) ([]harness.ProofFile, error) {
	if !kernel.IsPlanCard(t) || !CriteriaCard(p, t.PlanKey) {
		return nil, nil
	}
	rows, err := r.store.PlanProofs(ctx, t.Parent)
	if err != nil {
		return nil, err
	}
	held := map[string]bool{}
	for _, pp := range rows {
		if pp.State != gateresults.ProofDropped {
			held[pp.Path] = true
		}
	}
	var dropped []harness.ProofFile
	for _, pp := range rows {
		if pp.Origin != gateresults.ProofOriginHoldout || pp.State != gateresults.ProofDropped || pp.Path == "" || held[pp.Path] {
			continue
		}
		opened, err := r.timeline.hasEvent(ctx, t.ID, kernel.EventProofOpened, map[string]string{"criterion": cmp.Or(pp.Criterion, pp.ID), "path": pp.Path})
		if err != nil {
			return nil, err
		}
		if opened {
			dropped = append(dropped, harness.ProofFile{Path: pp.Path, Content: pp.Code})
			held[pp.Path] = true
		}
	}
	return dropped, nil
}

// changedContents are the contents of a proof's test in the plan
// (PlanTest) and of its file at the head as GateProof.Contents records
// them, "" when they are the same.
func changedContents(test string, head []byte) string {
	if string(head) == test {
		return ""
	}
	hash := func(b []byte) string { sum := sha256.Sum256(b); return hex.EncodeToString(sum[:6]) }
	return hash([]byte(test)) + ".." + hash(head)
}

// openedRead bounds the proof_opened events PlanTest reads of a card.
const openedRead = 500

// PlanTest is the code opened proof pp holds card t's pull request to: its
// stored code when t's own gate opened it, else its file at the pull
// request's merge base, which an earlier card merged and which atBase
// reads; the stored code while the base holds none. So a change of the
// test is the pull request's that makes it, and no later one's.
func PlanTest(ctx context.Context, events interface {
	TaskEventsOfKind(ctx context.Context, id, kind string, limit int) ([]kernel.Event, error)
}, t kernel.Task, pp gateresults.PlanProof, atBase func(path string) ([]byte, bool, error)) (string, error) {
	opened, err := events.TaskEventsOfKind(ctx, t.ID, kernel.EventProofOpened, openedRead)
	if err != nil {
		return "", err
	}
	if slices.ContainsFunc(opened, func(e kernel.Event) bool {
		return e.Detail["criterion"] == cmp.Or(pp.Criterion, pp.ID) && e.Detail["path"] == pp.Path
	}) {
		return pp.Code, nil
	}
	content, present, err := atBase(pp.Path)
	if err != nil || !present {
		return pp.Code, err
	}
	return string(content), nil
}

// planTest is PlanTest on the merge base base, "" for one Forgejo does not
// name.
func (r *gates) planTest(ctx context.Context, t kernel.Task, repo kernel.Repo, base string, pp gateresults.PlanProof) (string, error) {
	test, err := PlanTest(ctx, r.store, t, pp, func(path string) ([]byte, bool, error) {
		if base == "" {
			return nil, false, nil
		}
		return r.proofAtHead(ctx, repo, base, path)
	})
	if err != nil {
		return "", fmt.Errorf("the plan's test %s at the merge base: %w", pp.Path, err)
	}
	return test, nil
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
// not held, without a blind try or absent at the head, the hold-outs last, through the
// tree's check test. An invariant criterion runs no pod: HeadChecks reads
// the required checks of checked, or of commit when checked is empty,
// once; success meets the criterion, failure or a timeout leaves it unmet
// with the checks as findings, and pending leaves it no row and a card
// line. A plan card that is neither the integration card
// nor a delta card runs the tests it carries (carriedGate). A read of the proof
// rows, or of an opened proof's file, that fails is the activity's error,
// so it runs again. A plan that names no criteria names no proof: that is
// a card line, for the human. While proofsPending asks, the gate runs
// nothing, writes the held rows and asks it. The rows land on the
// plan's integration card; each proof the gate opens is a proof_opened
// event on the card and on the plan, once per head, before its row turns
// opened. The artifacts the run wrote are stored on the integration card,
// and each judgement criterion's is judged (judgeArtifacts) before the
// comment on the pull request, which main's head has none of; the stand
// is read from that card's rows after them. The
// namespace and the token go when it ends, however it ends. With a place in
// line, line, its runner pod takes room as gateRoom says.
func (r *gates) GateCriteria(ctx context.Context, taskID string, pr int64, commit, checked string, line time.Time) (gateresults.CriteriaResult, error) {
	ctx, unclaim := r.gateRoomWaited(ctx, taskID, line)
	defer unclaim()
	// the namespace wait, the image pull and the tests take minutes
	defer beatUntilDone(ctx, "criteria")()
	t, repo, err := r.Task(ctx, taskID)
	if err != nil {
		return gateresults.CriteriaResult{}, err
	}
	if !kernel.IsPlanCard(t) {
		r.record(ctx, t.ID, "gate_criteria", gateresults.GateEnd(t, gateresults.GateCriteria, map[string]any{"pr": pr, "commit": commit, "skipped": "no plan filed"}))
		return gateresults.CriteriaResult{Skipped: "no plan filed"}, nil
	}
	p, _, err := planOfStore(ctx, r.store, t.Parent, t.ID)
	if err != nil {
		return gateresults.CriteriaResult{}, err
	}
	if !CriteriaCard(p, t.PlanKey) {
		return r.carriedGate(ctx, t, repo, p, pr, commit)
	}
	home, err := IntegrationCard(ctx, r.store, t.Parent, p)
	if err != nil {
		return gateresults.CriteriaResult{}, err
	}
	rows, err := r.store.PlanProofs(ctx, t.Parent)
	if err != nil {
		return gateresults.CriteriaResult{}, err
	}
	writer := ""
	if pr != 0 {
		writer = t.ID
	}
	waits, none, err := r.proofsPending(ctx, t, rows, p)
	if err != nil {
		return gateresults.CriteriaResult{}, err
	}
	// the hold-outs run after the criteria, so no criterion's run sees a
	// hold-out's file; a green one's verdict reaches the timeline line
	// alone, by entry id
	autonomy := r.autonomyOf(t)
	runs := gateRuns(p, rows, autonomy)
	if none != "" {
		for i, c := range runs {
			if c.held != "" {
				runs[i] = heldFor(c, none)
			}
		}
	}
	if waits != "" {
		// a proof is owed: the held rows stand, and the answer runs the whole gate
		var held []criterionRun
		for _, c := range runs {
			if c.held != "" {
				held = append(held, c)
			}
		}
		rep := criteriaReport(p, commit, held, nil)
		if err := r.store.PutGateVerdicts(ctx, writer, home.ID, CriteriaSourceGate, gateRows(rep.proofs), nil); err != nil {
			return gateresults.CriteriaResult{}, err
		}
		if err := r.store.PutGateVerdicts(ctx, writer, home.ID, CriteriaSourceJudgement, rep.noVerdict, nil); err != nil {
			return gateresults.CriteriaResult{}, err
		}
		r.record(ctx, t.ID, "gate_criteria", gateresults.GateEnd(t, gateresults.GateCriteria, map[string]any{"pr": pr, "commit": commit, "proofs": rep.proofs, "escalate": waits}))
		return gateresults.CriteriaResult{Escalate: waits}, nil
	}
	results := map[string]gateResult{}
	var entries []harness.Proof
	var checks *gateResult
	clock := &podClock{}
	var sandbox time.Duration
	base := ""
	if pr != 0 && slices.ContainsFunc(runs, func(c criterionRun) bool { return c.state() == proofOpen }) {
		st, err := r.forgejo.PullRequestState(ctx, repo.Owner, repo.Name, pr)
		if err != nil {
			return gateresults.CriteriaResult{}, err
		}
		base = st.MergeBase
	}
	for _, c := range runs {
		switch {
		case c.held != "" || c.noTry() != "":
			continue
		case c.checks:
			if checks == nil {
				head := cmp.Or(checked, commit)
				res, err := r.HeadChecks(ctx, taskID, head)
				if err != nil {
					return gateresults.CriteriaResult{}, err
				}
				checks = &gateResult{checks: res, checked: head}
			}
			results[c.id] = *checks
			continue
		case c.state() == proofOpen:
			if pr != 0 {
				if c.stored.Code, err = r.planTest(ctx, t, repo, base, *c.stored); err != nil {
					return gateresults.CriteriaResult{}, err
				}
			}
			content, present, err := r.proofAtHead(ctx, repo, commit, c.stored.Path)
			if err != nil {
				return gateresults.CriteriaResult{}, fmt.Errorf("read %s at the head: %w", c.stored.Path, err)
			}
			if !present {
				results[c.id] = gateResult{absent: true}
				continue
			}
			g := gateResult{}
			if pr != 0 {
				// a run at main's head judges no pull request's change
				g.changed = changedContents(c.stored.Code, content)
			}
			results[c.id] = g
		}
		entries = append(entries, c.proof())
	}
	if len(entries) > 0 {
		// a sandbox that cannot start is the start escalation, as a
		// reproduction's is
		cannotStart := func(err error) (gateresults.CriteriaResult, error) {
			return r.criteriaStartFailed(ctx, t, pr, commit, err)
		}
		began := time.Now()
		done, err := r.reproSandbox(ctx, &t, repo)
		if err != nil {
			return cannotStart(err)
		}
		defer done()
		sandbox = time.Since(began)
		ref := ""
		if pr != 0 {
			ref = pullRef(pr)
		}
		ran, outcomes, err := r.runProofs(context.WithValue(ctx, podClockKey{}, clock), t, repo, ref, commit, "", "", entries, proofsBudget)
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
		return gateresults.CriteriaResult{}, err
	}
	if err := r.store.PutGateVerdicts(ctx, writer, home.ID, CriteriaSourceJudgement, rep.noVerdict, rep.unreached); err != nil {
		return gateresults.CriteriaResult{}, err
	}
	for _, o := range rep.opened {
		if err := r.openProof(ctx, t, commit, o); err != nil {
			return gateresults.CriteriaResult{}, err
		}
	}
	judged, unjudged, met, err := r.judgeArtifacts(ctx, t, writer, home.ID, p, rep.artifacts, autonomy)
	if err != nil {
		return gateresults.CriteriaResult{}, err
	}
	rep.findings, rep.card = append(rep.findings, judged...), append(rep.card, unjudged...)
	stand, err := r.criteriaStand(ctx, home.ID, p, autonomy)
	if err != nil {
		return gateresults.CriteriaResult{}, err
	}
	all := slices.Concat(rep.findings, rep.card)
	of := 0
	for _, c := range p.Criteria {
		if gateJudged(c.Kind, autonomy) {
			of++
		}
	}
	switch {
	case pr == 0:
	case slices.ContainsFunc(runs, func(c criterionRun) bool { return c.held == "" }):
		r.commentOnce(ctx, t, repo, pr, r.untrusted(t, criteriaComment(commit, rep.met+met, of, len(p.Criteria), rep.lines)))
	case len(all) > 0:
		// nothing ran: an empty plan
		r.commentOnce(ctx, t, repo, pr, r.untrusted(t, fmt.Sprintf("The criteria gate on %s: no criterion ran.\n\n%s",
			commit, gateresults.Fenced(strings.Join(all, "\n")))))
	}
	detail := map[string]any{"pr": pr, "commit": commit, "proofs": rep.proofs, "holdouts": rep.holdouts, "opened": opened, "findings": all}
	if len(entries) > 0 {
		detail["sandbox_s"], detail["pod_start_s"], detail["proofs_s"] = int(sandbox.Seconds()), int(clock.start.Seconds()), int(clock.run.Seconds())
	}
	r.record(ctx, t.ID, "gate_criteria", gateresults.GateEnd(t, gateresults.GateCriteria, detail))
	if pr != 0 {
		// an invariant read another head's checks: the record names no head
		judged := commit
		if checks != nil && checks.checked != commit {
			judged = ""
		}
		r.timeline.RecordRow(ctx, t.ID, kernel.EventCriteriaJudged, kernel.FactoryDecider, kernel.ViaFactoryd, map[string]any{"pr": pr, "head": judged})
	}
	return gateresults.CriteriaResult{Findings: rep.findings, Card: rep.card, Stand: stand, Pending: rep.pending}, nil
}

// criteriaStartFailed is the gate's answer to err from its sandbox: a
// sandbox that cannot start is the start escalation, as a reproduction's
// is; any other error is the gate's.
func (r *gates) criteriaStartFailed(ctx context.Context, t kernel.Task, pr int64, commit string, err error) (gateresults.CriteriaResult, error) {
	var f *sessionfacts.StartFailure
	if !errors.As(err, &f) {
		return gateresults.CriteriaResult{}, err
	}
	r.record(ctx, t.ID, "gate_criteria", gateresults.GateEnd(t, gateresults.GateCriteria, map[string]any{"pr": pr, "commit": commit, "start_failed": f.Text}))
	return gateresults.CriteriaResult{Escalate: f.Escalation(sessionfacts.ThenCriteria)}, nil
}

// carriedGate is the criteria gate on plan card t that is not its stage's
// integration card: at commit it runs from the tree the test of each
// criterion of p that t carries and no other carrier still has to merge
// (dueTests), and each test that does not pass is a finding for the
// card's session, with its claim and its run's output. It writes no
// verdict row: the integration card's gate judges every criterion on the
// assembled feature.
func (r *gates) carriedGate(ctx context.Context, t kernel.Task, repo kernel.Repo, p plans.Plan, pr int64, commit string) (gateresults.CriteriaResult, error) {
	runs, err := r.carriedRuns(ctx, t, p)
	if err != nil {
		return gateresults.CriteriaResult{}, err
	}
	if len(runs) == 0 {
		const skipped = "the card carries no criterion's test that waits for it"
		r.record(ctx, t.ID, "gate_criteria", gateresults.GateEnd(t, gateresults.GateCriteria, map[string]any{"pr": pr, "commit": commit, "skipped": skipped}))
		return gateresults.CriteriaResult{Skipped: skipped}, nil
	}
	entries := make([]harness.Proof, 0, len(runs))
	for _, c := range runs {
		entries = append(entries, c.proof())
	}
	ref := ""
	if pr != 0 {
		ref = pullRef(pr)
	}
	ran, outcomes, err := r.runAt(ctx, t, repo, ref, commit, entries)
	if err != nil {
		return r.criteriaStartFailed(ctx, t, pr, commit, err)
	}
	var findings, carried []string
	proofs := make([]gateresults.GateProof, 0, len(runs))
	for _, c := range runs {
		carried = append(carried, c.id)
		run, o := ran[c.id], outcomes[c.id]
		g := gateresults.GateProof{ID: c.id, Kind: c.kind, Suite: c.suite, Name: c.name, Outcome: o.Outcome, NotRun: !run.Started, NotFound: o.notFound(),
			Met: o.Outcome == gateresults.ProofPassed, Line: criterionLine(c, gateResult{outcome: o, suite: run.Suite, declared: run.Declared}),
			Message: entryMessage(o, run.Output)}
		proofs = append(proofs, g)
		if !g.Met {
			findings = append(findings, carriedFinding(p, c, g.Line, o, run.Output))
		}
	}
	r.record(ctx, t.ID, "gate_criteria", gateresults.GateEnd(t, gateresults.GateCriteria, map[string]any{"pr": pr, "commit": commit, "proofs": proofs, "findings": findings}))
	return gateresults.CriteriaResult{Findings: findings, Carried: carried}, nil
}

// carriedRuns are the runs of the tests plan card t of p carries that are
// due now (dueTests), less those a stored proof or a held line answers.
func (r *gates) carriedRuns(ctx context.Context, t kernel.Task, p plans.Plan) ([]criterionRun, error) {
	cards, err := r.store.PlanCards(ctx, t.Parent)
	if err != nil {
		return nil, err
	}
	rows, err := r.store.PlanProofs(ctx, t.Parent)
	if err != nil {
		return nil, err
	}
	due := dueTests(p, t.PlanKey, cards)
	return slices.DeleteFunc(gateRuns(p, rows, r.autonomyOf(t)), func(c criterionRun) bool { return c.stored != nil || c.held != "" || !slices.Contains(due, c.id) }), nil
}

// CarriedDue are the ids of the criteria whose tests plan card taskID
// carries and that are due now (carriedRuns), none for an integration or
// a delta card or a card of no plan. The workflow reads it in the card's
// merge turn, where merges are one at a time: a test that came due since
// the card's criteria gate ran, as another carrier merged, runs before
// the merge.
func (r *gates) CarriedDue(ctx context.Context, taskID string) ([]string, error) {
	t, _, err := r.Task(ctx, taskID)
	if err != nil || !kernel.IsPlanCard(t) {
		return nil, err
	}
	p, _, err := planOfStore(ctx, r.store, t.Parent, t.ID)
	if err != nil || CriteriaCard(p, t.PlanKey) {
		return nil, err
	}
	runs, err := r.carriedRuns(ctx, t, p)
	var ids []string
	for _, c := range runs {
		ids = append(ids, c.id)
	}
	return ids, err
}

// dueTests are the ids of the kind test criteria of p that card key
// carries and that no other carrier still has to merge, in plan order: a
// carrier whose card, among the plan's cards, merged, or whose every card
// ended. One not filed yet still has to.
func dueTests(p plans.Plan, key string, cards []kernel.Task) []string {
	i := slices.IndexFunc(p.Cards, func(c plans.PlanCard) bool { return c.Key == key })
	if i < 0 {
		return nil
	}
	pending := func(other string) bool {
		mine := slices.DeleteFunc(slices.Clone(cards), func(k kernel.Task) bool { return k.PlanKey != other })
		return other != key && !slices.ContainsFunc(mine, func(k kernel.Task) bool { return k.MergeCommit != "" }) &&
			(len(mine) == 0 || slices.ContainsFunc(mine, func(k kernel.Task) bool { return !kernel.Final(k.Status) }))
	}
	var ids []string
	for _, k := range p.Criteria {
		if carries(p, p.Cards[i], k) && !slices.ContainsFunc(carriers(p, k), pending) {
			ids = append(ids, k.ID)
		}
	}
	return ids
}

// criteriaStand is how plan p's criteria stand on the rows of home, its
// integration card, at autonomy: Human the open ones with no row an
// approver judges; nil for a plan without criteria.
func (r *gates) criteriaStand(ctx context.Context, home string, p plans.Plan, autonomy string) (*gateresults.CriteriaStand, error) {
	if len(p.Criteria) == 0 {
		return nil, nil
	}
	rows, err := r.store.CriteriaVerdicts(ctx, home)
	if err != nil {
		return nil, err
	}
	s := &gateresults.CriteriaStand{}
	for _, c := range p.Criteria {
		s.IDs = append(s.IDs, c.ID)
	}
	for _, c := range openCriteria(p, rows) {
		s.Open = append(s.Open, c.ID)
		if _, ok := StandingRow(rows, c); !ok && plans.ApproverJudges(c.Kind, autonomy) {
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
	if o.outcome == proofBroken {
		detail["message"] = cmp.Or(pp.JudgmentReason, o.run.noTry())
	}
	if pp.Result != "" {
		detail["at_main"], detail["at_main_output"] = pp.Result, pp.Output
	}
	if o.run.holdout() {
		detail["holdout"] = pp.Claim + ": " + pp.Inputs + ": " + pp.Expected
	}
	for _, task := range []string{t.ID, t.Parent} {
		seen, err := r.timeline.hasEvent(ctx, task, kernel.EventProofOpened, map[string]string{"criterion": id, "head": head})
		if err != nil {
			return err
		}
		if !seen {
			r.timeline.RecordEvent(ctx, task, kernel.EventProofOpened, detail)
		}
	}
	_, err := r.store.OpenPlanProof(ctx, t.Parent, pp.Idx)
	return err
}

// proofsPending is the one read of whether card t's plan p holds the
// proofs its gate runs: while p owes a proof on rows (proofsOwed) that its
// prover may still store, ask is the gate's ask (proofsNotStored), and the
// gate waits. A prover may still store one while it is open and not
// final, or ended and the prover pass opens it again (proverReopens), or
// is not opened yet under a policy that can run one while the plan's
// foundation card, when it names one, has not ended other than done
// (proverDue opens none then). Once none can come, none says why, and the
// gate holds each owed proof unmet (heldFor). With nothing owed that may
// come, ask is the wait for the judgment of a stored test that passed at
// main (judgmentPending); both "" when nothing waits.
func (r *gates) proofsPending(ctx context.Context, t kernel.Task, rows []gateresults.PlanProof, p plans.Plan) (ask, none string, err error) {
	if ask, none, err = r.owedPending(ctx, t, rows, p); err != nil || ask != "" {
		return ask, none, err
	}
	ask, err = r.judgmentPending(ctx, t, rows)
	return ask, none, err
}

// judgmentPending is the gate's ask while a stored test of card t's plan
// that passed at main has no answer of what it asserts (unjudgedProof)
// and the judgment may still come (judgmentDue); "" once none waits, or
// once the judgment has ended, when such a test opens with no blind try
// (noTry).
func (r *gates) judgmentPending(ctx context.Context, t kernel.Task, rows []gateresults.PlanProof) (string, error) {
	var ids []string
	for _, pp := range rows {
		switch {
		case !pp.PassedAtMain() || !unjudgedProof(pp):
		case pp.Origin == gateresults.ProofOriginHoldout:
			ids = append(ids, cases.HoldoutName(pp.Idx))
		default:
			ids = append(ids, pp.Criterion)
		}
	}
	if len(ids) == 0 {
		return "", nil
	}
	plan, _, err := r.Task(ctx, t.Parent)
	if err != nil {
		return "", err
	}
	_, revision, err := planOfStore(ctx, r.store, plan.ID, t.ID)
	if err != nil {
		return "", err
	}
	if _, due, err := r.judgmentDue(ctx, plan, revision); err != nil || !due {
		return "", err
	}
	return "Tests of the plan that passed at main wait for the review model's judgment of whether each proves its claim: " + textutil.AndList(ids) + ".\n" +
		"The judgment runs within minutes; once it has ended without an answer, the gate opens each such test without a blind try. Answer once it has judged them.", nil
}

// owedPending is proofsPending's read of the proofs plan p owes.
func (r *gates) owedPending(ctx context.Context, t kernel.Task, rows []gateresults.PlanProof, p plans.Plan) (ask, none string, err error) {
	owed := len(proofsOwed(p, rows))
	if owed == 0 {
		return "", "", nil
	}
	if ended, err := r.planEnded(ctx, t.Parent); err != nil || ended != "" {
		return "", ended + ", so no prover writes its tests", err
	}
	wanted := len(proofsDue(p, rows))
	prover, ok, err := r.store.ReportOf(ctx, t.Parent, kernel.SourceProver)
	switch {
	case err != nil:
		return "", "", err
	case ok && kernel.Final(prover.Status):
		s, err := r.planProofState(ctx, t.Parent)
		if err != nil {
			return "", "", err
		}
		again, err := r.proverReopens(ctx, t.Parent, prover, s)
		if err != nil || again {
			return proofsNotStored(prover.ID, owed, wanted), "", err
		}
		return "", "the plan's prover " + prover.ID + " ended " + prover.Status + " without it; sending the plan back to the planner runs a prover again", nil
	case ok:
		return proofsNotStored(prover.ID, owed, wanted), "", nil
	}
	card, named, err := r.foundationCard(ctx, t.Parent, p)
	switch unfit := proverUnfit(r.cfg.Policy()); {
	case err != nil:
		return "", "", err
	case named && kernel.Final(card.Status) && card.Status != "done":
		return "", "the plan's foundation card " + card.ID + " ended " + card.Status + ", so no prover runs", nil
	case unfit != "":
		return "", unfit + ", so no prover runs", nil
	}
	return proofsNotStored("", owed, wanted), "", nil
}

// waitOnProofs is rung 0's hold of the case of a criteria gate's wait for
// its plan's proofs (proofsPending): the case of card t opened at the gate
// criteria on the ask its last gate_criteria record names. While the
// plan owes a proof its prover may still store, the case keeps a wake at
// rung 0, and its fact FactWaitsFor says what it waits for; once none
// will come, rung 0 takes the card's head through the gates again
// (reverify), so the gate runs again and holds what is still owed. Any
// other case is no hold of it.
func (r *gates) waitOnProofs(ctx context.Context, c cases.Case) (bool, error) {
	if stage, _ := c.Facts["stage"].(string); stage != gateresults.GateCriteria {
		return false, nil
	}
	tl, err := r.timeline.Objects.Get(ctx, "sessions/"+c.TaskID+"/timeline.jsonl")
	if err != nil {
		return false, err
	}
	asked, _ := alerts.LastStep(tl, "gate_criteria")["escalate"].(string)
	if face, _ := c.Facts["face"].(string); asked == "" || face != asked {
		return false, nil
	}
	t, _, err := r.Task(ctx, c.TaskID)
	if err != nil {
		return false, err
	}
	p, _, err := planOfStore(ctx, r.store, t.Parent, t.ID)
	if err != nil {
		return false, err
	}
	rows, err := r.store.PlanProofs(ctx, t.Parent)
	if err != nil {
		return false, err
	}
	ask, none, err := r.proofsPending(ctx, t, rows, p)
	if err != nil {
		return false, err
	}
	owed := len(proofsOwed(p, rows))
	of := proverTests(owed, len(proofsDue(p, rows)))
	if ask != "" {
		waits := "waits for " + of
		if owed == 0 || none != "" {
			waits = "waits for the review model's judgment of the tests the prover wrote"
		}
		if err := r.store.SetCaseFact(ctx, c.ID, cases.FactWaitsFor, waits); err != nil {
			return false, err
		}
		until := time.Now().Add(askRecheck)
		return true, r.store.SetCaseWake(ctx, c.ID, 0, c.WakeOn, &until)
	}
	note := "the tests the prover writes are stored, so the gate runs again"
	if owed > 0 {
		note = of + " will not be stored, so the gate runs again without them: " + none
	}
	_, err = r.Act(ctx, ActInput{TaskID: t.ID, CaseID: c.ID, By: kernel.FactoryDecider, Via: kernel.ViaFactoryd, Rung: 0,
		Res: cases.Resolution{Action: cases.ActReverify, Note: note}})
	return true, err
}

// criteriaComment is the gate's comment on the pull request: the head, how
// many of the gate's of criteria it met, the judgement's among them, that
// a human settles the others when of is less than the plan's all, and its
// lines.
func criteriaComment(commit string, met, of, all int, lines []string) string {
	human := ""
	if of < all {
		human = " A human settles the human criteria at the approval."
	}
	return fmt.Sprintf("The criteria gate on %s: %d of %d criteria met.%s\n\n%s",
		commit, met, of, human, gateresults.Fenced(strings.Join(lines, "\n")))
}

// holdoutDryVerdict judges one hold-out's outcome: red is a hold-out's
// shape (the test runs and fails), green already passes (a guard to
// keep), unrunnable is anything else (no such test, a build that fails, a
// skip, no report).
func holdoutDryVerdict(o proofOutcome) string {
	switch o.Outcome {
	case gateresults.ProofFailed:
		return "red"
	case gateresults.ProofPassed:
		return "green"
	}
	return "unrunnable"
}
