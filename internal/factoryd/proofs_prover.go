package factoryd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.temporal.io/sdk/activity"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// The prover (blind proofs): once a plan's foundation card is done, or
// at confirmation for a plan without one, the criteria sweep opens one
// prover task, a report task of the plan at main's head. Its session reads
// the plan's store (proverBrief), writes one test per proof the plan owes
// (proofsOwed) and files each through file_proofs, which checks each entry
// on its own and files it: once the plan owes the session nothing more,
// the session ends. Once the session has ended, the prover's run runs each
// filed test at main in one runner pod (RunFiledProofs): a test of kind
// test must fail there, and one that passes proves nothing. A test that
// fits is stored on its own; one that does not goes back to the prover's
// next session with its output, and its last run stores it flagged, so it
// opens at the gate without a blind try. The code lives in plan_proofs,
// the prover's sandbox and the runner's memory alone.

// maxRuns bounds the runs at main of one proof for one plan revision: its
// last stores the test with its result.
const maxRuns = 3

// proofFile is a test file name the project's tools run.
var proofFile = regexp.MustCompile(`(_test\.go|\.(test|spec)\.(ts|tsx|js|mjs))$`)

// proofName admits a test's name: check test puts it into go test's -run
// pattern unescaped, so letters, digits, _ and the / of a subtest alone.
var proofName = regexp.MustCompile(`^[A-Za-z0-9_/]+$`)

// FiledProof is one entry of a file_proofs call.
type FiledProof struct {
	Criterion string `json:"criterion"`
	Path      string `json:"path"`
	Suite     string `json:"suite"`
	Name      string `json:"name"`
	Code      string `json:"code"`
	Artifact  string `json:"artifact,omitempty"`
}

// ProofsFiled is a filing's answer: its number, every finding that refused
// an entry, the proofs it filed, the plan's proofs it still owes, in the
// brief's ids, and how many of the plan's proofs are stored.
type ProofsFiled struct {
	Filing   int      `json:"filing"`
	Findings []string `json:"findings"`
	Filed    []string `json:"filed,omitempty"`
	Owed     []string `json:"owed,omitempty"`
	Stored   int      `json:"stored,omitempty"`
	// Gated: the findings refused the filing before its proofs were
	// read, each with its own way on.
	Gated bool `json:"gated,omitempty"`
}

// proofDue is a proof the prover owes: a criterion of kind test, judgement
// or human, or a hold-out (kind test, holdout its idx; 0 for a criterion).
type proofDue struct {
	id, kind string
	holdout  int
}

// logged is how the plan's timeline names d: a hold-out by its entry id
// alone.
func (d proofDue) logged() string {
	if d.holdout > 0 {
		return holdoutEntry(d.holdout)
	}
	return d.id
}

// proofsDue: p's criteria of kind judgement and human, and the kind test
// criteria that name no suite or no test's name (filed before a kind test
// criterion named them), in plan order, then the hold-out rows okayed,
// filed, stored or opened, in idx order, each by its id in the prover's
// brief (briefID). A kind test criterion that names its suite and its
// test's name is carried by a card of the plan: the gate runs its test
// from the tree, so the prover owes it nothing.
func proofsDue(p plans.Plan, rows []gateresults.PlanProof) []proofDue {
	var due []proofDue
	for _, c := range p.Criteria {
		if c.Kind == plans.CriterionTest && c.Suite != "" && c.Name != "" {
			continue
		}
		if c.Kind == plans.CriterionTest || c.Kind == plans.CriterionJudgement || c.Kind == plans.CriterionHuman {
			due = append(due, proofDue{id: c.ID, kind: c.Kind})
		}
	}
	for _, pp := range rows {
		if pp.Origin == gateresults.ProofOriginHoldout && slices.Contains([]string{gateresults.ProofOkayed, gateresults.ProofFiled, gateresults.ProofStored, gateresults.ProofOpened}, pp.State) {
			due = append(due, proofDue{id: briefID(p, pp), kind: plans.CriterionTest, holdout: pp.Idx})
		}
	}
	return due
}

// rowOf is the index of due proof d's row among rows, whatever its state,
// -1 for none.
func rowOf(rows []gateresults.PlanProof, d proofDue) int {
	return slices.IndexFunc(rows, func(pp gateresults.PlanProof) bool {
		if d.holdout > 0 {
			return pp.Origin == gateresults.ProofOriginHoldout && pp.Idx == d.holdout
		}
		return pp.Origin == gateresults.ProofOriginCriterion && pp.Criterion == d.id
	})
}

// proofsOwed are the proofs plan p owes on rows (proofsDue) that hold no
// standing proof (standing), in due order: the one list the prover's guide
// lists, file_proofs takes, the run at main runs and the criteria gate
// waits for. A standing proof is done and never filed again.
func proofsOwed(p plans.Plan, rows []gateresults.PlanProof) []proofDue {
	return slices.DeleteFunc(proofsDue(p, rows), func(d proofDue) bool {
		i := rowOf(rows, d)
		return i >= 0 && standing(p, d, rows[i])
	})
}

// standing says pp, the row of due proof d of plan p, is d's proof: stored
// or opened, and a criterion's of the claim, inputs and expected numbers
// p holds now, the definition the row keeps, so a replan that changes them
// owes a new proof.
func standing(p plans.Plan, d proofDue, pp gateresults.PlanProof) bool {
	if pp.State != gateresults.ProofStored && pp.State != gateresults.ProofOpened {
		return false
	}
	if d.holdout > 0 {
		return true
	}
	i := slices.IndexFunc(p.Criteria, func(c plans.PlanCriterion) bool { return c.ID == d.id })
	return i >= 0 && pp.Claim == p.Criteria[i].Claim && pp.Inputs == p.Criteria[i].Inputs && pp.Expected == p.Criteria[i].Expected
}

// filedOf are the rows of owed's proofs that hold a filed test, in owed
// order, with the proof each is of.
func filedOf(owed []proofDue, rows []gateresults.PlanProof) (dues []proofDue, filed []gateresults.PlanProof) {
	for _, d := range owed {
		if i := rowOf(rows, d); i >= 0 && rows[i].State == gateresults.ProofFiled {
			dues, filed = append(dues, d), append(filed, rows[i])
		}
	}
	return dues, filed
}

// decided says filed row pp of proof d is the store's: its run at main
// fits d's kind, or the run flagged it.
func decided(d proofDue, pp gateresults.PlanProof) bool {
	return pp.Result != "" && (pp.Flag != "" || atMain{pp.Result, pp.Output}.fits(d.kind))
}

// pending says filed row pp of proof d owes the prover nothing more: it
// waits for its run at main, or its run decided it (decided).
func pending(d proofDue, pp gateresults.PlanProof) bool {
	return pp.Result == "" || decided(d, pp)
}

// stillOwed are the proofs of owed whose row is not pending: never filed,
// or filed and sent back by its run at main.
func stillOwed(owed []proofDue, rows []gateresults.PlanProof) []proofDue {
	return slices.DeleteFunc(slices.Clone(owed), func(d proofDue) bool {
		i := rowOf(rows, d)
		return i >= 0 && rows[i].State == gateresults.ProofFiled && pending(d, rows[i])
	})
}

// dueIDs are ds by their ids in the brief.
func dueIDs(ds []proofDue) []string {
	var out []string
	for _, d := range ds {
		out = append(out, d.id)
	}
	return out
}

// briefID is hold-out h's id in the prover's brief and filing: its own,
// or its entry id once a criterion of p holds the same, since the planner
// may give a later criterion that id.
func briefID(p plans.Plan, h gateresults.PlanProof) string {
	if slices.ContainsFunc(p.Criteria, func(c plans.PlanCriterion) bool { return c.ID == h.ID }) {
		return holdoutEntry(h.Idx)
	}
	return h.ID
}

// proofFinding is one refusal of a filing: text the prover reads, and
// logged, the same for the plan's timeline, where a hold-out is its entry
// id alone and none of its test's path, suite or name shows.
type proofFinding struct{ text, logged string }

// holdoutWords tells an entry of proofs whose test shares a path, a suite
// or a name with a hold-out's entry: the timeline logs it without them.
func holdoutWords(due []proofDue, proofs []FiledProof) func(FiledProof) bool {
	words := map[string]bool{}
	for _, e := range proofs {
		if slices.ContainsFunc(due, func(d proofDue) bool { return d.holdout > 0 && d.id == e.Criterion }) {
			words["path "+path.Clean(e.Path)], words["suite "+e.Suite], words["name "+e.Name] = true, true, true
		}
	}
	return func(e FiledProof) bool {
		return words["path "+path.Clean(e.Path)] || words["suite "+e.Suite] || words["name "+e.Name]
	}
}

// takenPaths are the paths of the tests rows hold for due's proofs, by the
// proof each is of: a filing's test may not land on another proof's.
func takenPaths(due []proofDue, rows []gateresults.PlanProof) map[string]proofDue {
	taken := map[string]proofDue{}
	for _, d := range due {
		if i := rowOf(rows, d); i >= 0 && rows[i].Path != "" {
			taken[path.Clean(rows[i].Path)] = d
		}
	}
	return taken
}

// checkProofs checks each entry of a filing on its own against the plan's
// due proofs, owed those not stored, and taken (takenPaths): accepted are
// the entries that pass, each refused one has its findings, and an entry
// left out refuses nothing.
func checkProofs(due, owed []proofDue, taken map[string]proofDue, proofs []FiledProof) (accepted []FiledProof, out []proofFinding) {
	byID := map[string]proofDue{}
	for _, d := range due {
		if _, ok := byID[d.id]; !ok {
			byID[d.id] = d
		}
	}
	quote := func(s string) string { return strconv.Quote(textutil.Truncate(s, 200)) }
	shares := holdoutWords(due, proofs)
	filed := map[string]bool{}
	paths := maps.Clone(taken)
	for _, e := range proofs {
		d, ok := byID[e.Criterion]
		if !ok {
			out = append(out, proofFinding{fmt.Sprintf("file_proofs: %s is no criterion or extra promise of this plan", textutil.Truncate(e.Criterion, 64)),
				"file_proofs: an entry names no criterion or extra promise of this plan"})
			continue
		}
		if filed[d.id] {
			out = append(out, proofFinding{"file_proofs: " + d.id + " is filed twice", "file_proofs: " + d.logged() + " is filed twice"})
			continue
		}
		filed[d.id] = true
		if !slices.ContainsFunc(owed, func(o proofDue) bool { return o.id == d.id }) {
			out = append(out, proofFinding{"file_proofs: " + d.id + ": its proof is stored, so the plan owes none of it: leave it out",
				"file_proofs: " + d.logged() + ": its proof is stored"})
			continue
		}
		before := len(out)
		masked := shares(e)
		// refuse records a finding on this entry: detail for the prover,
		// public, the same less the test's own words, for the log of an
		// entry that is a hold-out or shares a word with one
		refuse := func(detail, public string) {
			f := proofFinding{text: "file_proofs: " + d.id + ": " + detail}
			f.logged = f.text
			if masked {
				f.logged = "file_proofs: " + d.logged() + ": " + public
			}
			out = append(out, f)
		}
		const inside = "a relative path inside the repository"
		p := path.Clean(e.Path)
		first, _, _ := strings.Cut(p, "/")
		_, workflows := kernel.WorkflowDir(first)
		switch other, taken := paths[p]; {
		case path.IsAbs(p) || strings.HasPrefix(p, "../"):
			refuse("path "+quote(e.Path)+": "+inside, "path: "+inside)
		case workflows:
			refuse("path "+quote(e.Path)+": closed to agents, the template owns it", "path: closed to agents, the template owns it")
		case !proofFile.MatchString(p):
			const test = "a test file the project's tools run, its name ending in _test.go, .test.ts or .spec.ts"
			refuse("path "+quote(e.Path)+": "+test, "path: "+test)
		case taken && other.id != d.id:
			f := proofFinding{text: fmt.Sprintf("file_proofs: %s: path %s is %s's too", d.id, quote(e.Path), other.id)}
			f.logged = f.text
			if masked || other.holdout > 0 {
				f.logged = fmt.Sprintf("file_proofs: %s: path is %s's too", d.logged(), other.logged())
			}
			out = append(out, f)
		default:
			paths[p] = d
		}
		if !suitePath.MatchString(e.Suite) || slices.Contains(strings.Split(e.Suite, "/"), "..") {
			refuse("suite "+quote(e.Suite)+": a package path such as ./proofs/"+d.id, "suite: a package path inside the repository")
		}
		switch {
		case e.Name == "":
			refuse("name is empty", "name is empty")
		case !proofName.MatchString(e.Name):
			const name = "a test's name of letters, digits, _ and the / of a subtest, such as TestSizeBound or TestSizeBound/over"
			refuse("name "+quote(e.Name)+": "+name, "name: "+name)
		}
		switch {
		case strings.TrimSpace(e.Code) == "":
			refuse("path "+quote(e.Path)+" holds no readable file in your workspace: write the test there, then file again",
				"path holds no readable file in the workspace: write the test there, then file again")
		case len(e.Code) > policy.MaxProofCode:
			size := fmt.Sprintf("the file is over %d bytes: split its test", policy.MaxProofCode)
			refuse("path "+quote(e.Path)+": "+size, "path: "+size)
		}
		switch {
		case d.kind == plans.CriterionTest && e.Artifact != "":
			refuse("a test of kind test writes no artifact", "a test of kind test writes no artifact")
		case d.kind != plans.CriterionTest && !artifactOf(d.id, e.Artifact):
			why := fmt.Sprintf("a %s criterion names the file its test writes under CHECK_ARTIFACTS: %s or %s.<ext>", d.kind, d.id, d.id)
			refuse(why, why)
		}
		if len(out) == before {
			accepted = append(accepted, e)
		}
	}
	return accepted, out
}

// artifactOf tells whether name is criterion id's artifact: id, or id with
// one extension of letters and digits.
func artifactOf(id, name string) bool {
	if name == id {
		return true
	}
	ext, ok := strings.CutPrefix(name, id+".")
	return ok && ext != "" && !strings.ContainsFunc(ext, func(r rune) bool {
		return !('a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9')
	})
}

// FileProofs is the file_proofs tool's hand-over: one filing of the
// running prover of a plan, each entry checked on its own against the
// proofs the plan owes (checkProofs). Each entry that passes is its
// proof's row in state filed, with its test's code and no result yet,
// which a later entry of the same proof replaces; a refused entry changes
// no row, and a stored row is never filed again. The answer names what
// the call filed and what the plan still owes (stillOwed); once it owes
// nothing the session ends, and the filed tests run at main
// (RunFiledProofs). Each call is a proofs_filed event on the plan, and a
// refusal costs the prover nothing but the call.
func (r *proofs) FileProofs(ctx context.Context, taskID string, proofs []FiledProof) (ProofsFiled, error) {
	t, _, err := r.Task(ctx, taskID)
	if err != nil {
		return ProofsFiled{}, err
	}
	switch {
	case t.Source != kernel.SourceProver:
		return ProofsFiled{Findings: []string{"file_proofs: the task is no plan's prover"}, Gated: true}, nil
	case t.Status != "running":
		return ProofsFiled{Findings: []string{"file_proofs: the task is " + t.Status + ", not running: end the session"}, Gated: true}, nil
	}
	if ended, err := r.planEnded(ctx, t.Parent); err != nil || ended != "" {
		if ended != "" {
			return ProofsFiled{Findings: []string{"file_proofs: " + ended + ", so no proof of it is filed: end the session"}, Gated: true}, err
		}
		return ProofsFiled{}, err
	}
	p, revision, err := planOfStore(ctx, r.store, t.Parent, t.ID)
	if err != nil {
		return ProofsFiled{}, err
	}
	rows, err := r.store.PlanProofs(ctx, t.Parent)
	if err != nil {
		return ProofsFiled{}, err
	}
	calls, _, err := r.filings(ctx, t, revision)
	if err != nil {
		return ProofsFiled{}, err
	}
	due := proofsDue(p, rows)
	owed := proofsOwed(p, rows)
	res := ProofsFiled{Filing: calls + 1, Stored: len(due) - len(owed)}
	accepted, found := checkProofs(due, owed, takenPaths(due, rows), proofs)
	if len(accepted) > 0 {
		if err := r.store.FilePlanProofs(ctx, t.Parent, filedRows(p, revision, owed, accepted)); err != nil {
			return ProofsFiled{}, err
		}
		if rows, err = r.store.PlanProofs(ctx, t.Parent); err != nil {
			return ProofsFiled{}, err
		}
	}
	r.timeline.RecordEvent(ctx, t.Parent, kernel.EventProofsFiled, filingDetail(t.ID, res.Filing, due, proofs, nil, found))
	for _, f := range found {
		res.Findings = append(res.Findings, f.text)
	}
	for _, e := range accepted {
		res.Filed = append(res.Filed, e.Criterion)
	}
	res.Owed = dueIDs(stillOwed(owed, rows))
	return res, nil
}

// RunFiledProofs runs prover taskID's filed tests at main once its session
// has ended: the rows of owed proofs filed with no result yet, in one
// runner pod of the prover's own sandbox (runAtMain), on the room the
// workflow's wait step held (roomWaited), as a session's pod takes it
// (roomFor). A run that ran no test counts nothing and answers NotStarted. Else each test's run decides
// on it (judgeAtMain), the rows keep their results, and the run counts, a
// proofs_filed event with its number. Each proof whose result fits, and
// each at its own last run (maxRuns), flagged when it does not fit, is
// stored on its own (storeProofs), whatever the others' results; once the
// plan owes nothing more the review model judges the stored proofs. While
// a proof is still owed the run clears the prover's summary and answers
// Again, so the prover's next session reads the store and the findings
// (proverBrief). A retry reads the results the rows hold. A plan that
// ended runs nothing.
func (r *proofs) RunFiledProofs(ctx context.Context, taskID string, roomWaited bool) (activityio.FiledRun, error) {
	if roomWaited {
		ctx = context.WithValue(ctx, roomWaitedKey{}, true)
	}
	defer beatUntilDone(ctx, "the prover's filing at main")()
	t, repo, err := r.Task(ctx, taskID)
	if err != nil {
		return activityio.FiledRun{}, err
	}
	plan, _, err := r.Task(ctx, t.Parent)
	if err != nil {
		return activityio.FiledRun{}, err
	}
	if ended, err := r.planEnded(ctx, plan.ID); err != nil || ended != "" {
		if ended != "" {
			r.record(ctx, t.ID, "proofs_not_stored", map[string]any{"reason": ended})
		}
		return activityio.FiledRun{}, err
	}
	p, revision, err := planOfStore(ctx, r.store, plan.ID, t.ID)
	if err != nil {
		return activityio.FiledRun{}, err
	}
	rows, err := r.store.PlanProofs(ctx, plan.ID)
	if err != nil {
		return activityio.FiledRun{}, err
	}
	dues, filed := filedOf(proofsOwed(p, rows), rows)
	var runDues []proofDue
	var toRun []gateresults.PlanProof
	for i, pp := range filed {
		if pp.Result == "" {
			runDues, toRun = append(runDues, dues[i]), append(toRun, pp)
		}
	}
	if len(toRun) > 0 {
		filing, runs, err := r.filings(ctx, t, revision)
		if err != nil {
			return activityio.FiledRun{}, err
		}
		ran, notRun, err := r.runAtMain(ctx, t, repo, runDues, toRun)
		if err != nil {
			return activityio.FiledRun{}, err
		}
		if notRun != "" {
			r.record(ctx, t.ID, "proofs_not_run", map[string]any{"commit": t.SHA, "why": notRun})
			return activityio.FiledRun{NotStarted: notRun}, nil
		}
		found := judgeAtMain(runDues, toRun, ran, textutil.ShortSHA(t.SHA), func(i int) bool { return runs.of(runDues[i])+1 >= maxRuns })
		if err := r.store.FilePlanProofs(ctx, plan.ID, toRun); err != nil {
			return activityio.FiledRun{}, err
		}
		detail := filingDetail(t.ID, filing, runDues, proofsOf(runDues, toRun), toRun, found)
		detail["run"], detail["revision"] = runs.all+1, revision
		r.timeline.RecordEvent(ctx, plan.ID, kernel.EventProofsFiled, detail)
	}
	owes, err := r.storeProofs(ctx, t, plan)
	if err != nil || owes {
		if err == nil {
			err = r.store.SetAgentSummary(ctx, t.ID, "")
		}
		return activityio.FiledRun{Again: owes}, err
	}
	return activityio.FiledRun{}, r.judgeProofs(ctx, plan)
}

// sentBack are the rows of filed, of the proofs dues, that their run at
// main sent back to the prover, a result that does not fit its kind and
// no flag, with their proofs and their findings at commit at.
func sentBack(dues []proofDue, filed []gateresults.PlanProof, at string) (ds []proofDue, back []gateresults.PlanProof, found []proofFinding) {
	var ran []atMain
	for i, pp := range filed {
		if pp.Result != "" && !decided(dues[i], pp) {
			ds, back, ran = append(ds, dues[i]), append(back, pp), append(ran, atMain{pp.Result, pp.Output})
		}
	}
	return ds, back, judgeAtMain(ds, slices.Clone(back), ran, at, func(int) bool { return false })
}

// proofsOf are filed's rows, in due order, as the entries of a file_proofs
// call.
func proofsOf(due []proofDue, filed []gateresults.PlanProof) []FiledProof {
	out := make([]FiledProof, len(filed))
	for i, pp := range filed {
		out[i] = FiledProof{Criterion: due[i].id, Path: pp.Path, Suite: pp.Suite, Name: pp.Name, Code: pp.Code, Artifact: pp.Artifact}
	}
	return out
}

// atMain is a filed proof's run at main: result, a proof* outcome or
// gateresults.ProofNoArtifact, and output, what the run showed (proofOutput).
type atMain struct{ result, output string }

// readAtMain is a run at main of a proof of kind: gateresults.ProofTimedOut when its
// time ran out, its own timeout's or the run's budget's (ProofRun.TimedOut),
// else its outcome o, or gateresults.ProofNoArtifact for a judgement's or a human's
// test that ran to a verdict and wrote no artifact.
func readAtMain(kind string, o proofOutcome, run harness.ProofRun, artifact string) atMain {
	if run.TimedOut {
		return atMain{gateresults.ProofTimedOut, textutil.Tail(run.Output, maxProofMessage)}
	}
	if _, wrote := run.Artifacts[artifact]; kind != plans.CriterionTest && !wrote && (o.Outcome == gateresults.ProofFailed || o.Outcome == gateresults.ProofPassed) {
		o.Outcome = gateresults.ProofNoArtifact
	}
	return atMain{o.Outcome, proofOutput(o, run.Output)}
}

// fits tells whether a is the state a proof of kind shows at main before
// the feature is built: a test of kind test fails, a judgement's or a
// human's test runs to a verdict and writes its artifact.
func (a atMain) fits(kind string) bool {
	return a.result == gateresults.ProofFailed || kind != plans.CriterionTest && a.result == gateresults.ProofPassed
}

// proofOutput is what a proof's run shows of itself: the report's message
// for a test that failed or was skipped, else the tail of the check's
// output, or the message, which says why the run reported nothing, when
// there is none; at most maxProofMessage.
func proofOutput(o proofOutcome, output string) string {
	if o.Outcome == gateresults.ProofFailed || o.Outcome == gateresults.ProofSkipped || strings.TrimSpace(output) == "" {
		return textutil.Truncate(o.Message, maxProofMessage)
	}
	return textutil.Tail(output, maxProofMessage)
}

// runAtMain runs filed, a filing's rows in due order, in one runner pod of
// prover t's own sandbox after its session, pinned to the node that holds
// its room (roomFor), as the gate runs a card's proofs (runAt): the pod fetches main's head and checks out t.SHA, the
// commit the session read, and its worker runs within proofsBudget. It
// answers each row's run in filed's order, or notRun, why no test ran: the
// sandbox or the runner pod did not start, or the platform ended the pod
// before it reported every test.
func (r *proofs) runAtMain(ctx context.Context, t kernel.Task, repo kernel.Repo, due []proofDue, filed []gateresults.PlanProof) (ran []atMain, notRun string, err error) {
	head, err := r.forgejo.DefaultBranchHeadSHA(ctx, repo.Owner, repo.Name, "")
	if err != nil {
		return nil, "", fmt.Errorf("main's head: %w", err)
	}
	entries := make([]harness.Proof, len(filed))
	for i, pp := range filed {
		entries[i] = storedProof(pp)
	}
	var node string
	if r.Placer != nil {
		var release func()
		node, release, err = r.roomFor(ctx, t, r.agentNamespace(t.ID)+"/"+runnerPodPrefix+"room-"+t.ID, PodNeedOf(r.runnerPodSpec(t, repo, "", head, t.SHA, nil)),
			"the filing's run at main", activity.GetWorkerStopChannel(ctx))
		if err != nil {
			return nil, "", err
		}
		defer release()
	}
	var (
		runs     map[string]harness.ProofRun
		outcomes map[string]proofOutcome
	)
	done, err := r.reproSandbox(ctx, &t, repo)
	if err == nil {
		runs, outcomes, err = r.runProofs(ctx, t, repo, "", head, t.SHA, node, entries, proofsBudget)
		done()
	}
	var (
		refused *podRefused
		pending *podPending
		start   *sessionfacts.StartFailure
		ended   *proofsEnded
	)
	switch {
	case ctx.Err() != nil:
		return nil, "", ctx.Err()
	case errors.As(err, &refused):
		log.Printf("task %s: the filing's run at main: %v", t.ID, err)
		return nil, "the cluster refused to create the runner pod (the namespace's quota or its permissions)", nil
	case errors.As(err, &pending) && pending.on != "":
		return nil, fmt.Sprintf("the runner pod waited %s to start and did not start: %s", pending.after, pending.on), nil
	case errors.As(err, &pending):
		return nil, fmt.Sprintf("the runner pod waited %s to start and did not start", pending.after), nil
	case errors.As(err, &start):
		return nil, "the runner pod ran no test (" + start.Text + ")", nil
	case errors.As(err, &ended) && ended.cause != "":
		return nil, fmt.Sprintf("the platform ended the runner pod (%s) before it reported every test (%d of %d unreported)", ended.cause, len(ended.unreached), ended.of), nil
	case errors.As(err, &ended):
		return nil, fmt.Sprintf("the runner pod ended before it reported every test (%d of %d unreported)", len(ended.unreached), ended.of), nil
	case err != nil:
		return nil, "", err
	}
	ran = make([]atMain, len(filed))
	for i, e := range entries {
		ran[i] = readAtMain(due[i].kind, outcomes[e.ID], runs[e.ID], filed[i].Artifact)
	}
	return ran, "", nil
}

// resultMeans says what each result of a run at main means.
var resultMeans = map[string]string{
	gateresults.ProofFailed:     "the test failed",
	gateresults.ProofPassed:     "the test passed",
	gateresults.ProofMissing:    "the report holds no test of that name, as when the package does not build",
	gateresults.ProofSkipped:    "the test skipped itself",
	gateresults.ProofNoReport:   "the run wrote no report",
	gateresults.ProofNoArtifact: "the test wrote no artifact under CHECK_ARTIFACTS",
	gateresults.ProofTimedOut:   "the run ran out of time before the test ended",
}

// judgeAtMain sets each of filed's rows, in due order, to its run at main
// ran at commit at and answers the findings. A proof's last run (last)
// finds nothing: it flags the row when its run does not fit its kind
// (atMain.fits). Before it, a test of kind test that passed proves
// nothing, and any other run that does not fit is unclear: it goes back
// to the prover with its output. A finding on the timeline names the proof
// and its result alone, a hold-out by its entry id.
func judgeAtMain(due []proofDue, filed []gateresults.PlanProof, ran []atMain, at string, last func(i int) bool) []proofFinding {
	var out []proofFinding
	for i, d := range due {
		pp, a := &filed[i], ran[i]
		pp.Result, pp.Output = a.result, a.output
		switch {
		case a.fits(d.kind):
		case last(i):
			pp.Flag = ProofFlagUnrunnable
		case d.kind == plans.CriterionTest && a.result == gateresults.ProofPassed:
			out = append(out, proofFinding{
				text: fmt.Sprintf("%s: %s passed at main %s, so it proves nothing. A proof of kind test must fail at main, where the feature is not built yet. "+
					"Change the test so that it fails until the feature is built.", d.id, pp.Name, at),
				logged: fmt.Sprintf("%s: passed at main %s", d.logged(), at)})
		default:
			need := "A proof of kind test must fail at main."
			if d.kind != plans.CriterionTest {
				need = fmt.Sprintf("A proof of kind %s must run to a verdict at main and write its artifact %s.", d.kind, pp.Artifact)
			}
			out = append(out, proofFinding{
				text: fmt.Sprintf("%s: the run of %s at main %s has the result %q: %s. %s Its output:\n%s\n"+
					"If the test is wrong, correct it. If it is right, file it unchanged.", d.id, pp.Name, at, a.result, resultMeans[a.result], need, gateresults.Fenced(a.output)),
				logged: fmt.Sprintf("%s: %s at main %s", d.logged(), a.result, at)})
		}
	}
	return out
}

// proverEvents bounds the plan's events a filing count reads, newest
// first: far more than a plan records.
const proverEvents = 1000

// proverRuns are a prover's runs at main for one plan revision: all of
// them, and each proof's by its id on the timeline (proofDue.logged).
type proverRuns struct {
	all   int
	proof map[string]int
}

// of is the runs at main of proof d.
func (n proverRuns) of(d proofDue) int { return n.proof[d.logged()] }

// filings reads prover t's proofs_filed events: calls, its file_proofs
// calls, and its runs at main for plan revision.
func (r *proofs) filings(ctx context.Context, t kernel.Task, revision int) (calls int, runs proverRuns, err error) {
	events, err := r.store.TaskEvents(ctx, t.Parent, proverEvents)
	if err != nil {
		return 0, proverRuns{}, err
	}
	runs.proof = map[string]int{}
	for _, e := range events {
		if e.Kind != kernel.EventProofsFiled || e.Detail["prover"] != t.ID {
			continue
		}
		if _, ran := e.Detail["run"]; !ran {
			calls++
			continue
		}
		if detailNumber(e.Detail["revision"]) != revision {
			continue
		}
		runs.all++
		entries, _ := e.Detail["proofs"].([]any)
		for _, entry := range entries {
			if m, ok := entry.(map[string]any); ok {
				if id, ok := m["criterion"].(string); ok {
					runs.proof[id]++
				}
			}
		}
	}
	return calls, runs, nil
}

// detailNumber is an event detail's number: an int as recorded, a
// float64 as read back from the row's JSON.
func detailNumber(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case float64:
		return int(n)
	}
	return 0
}

// planEnded is why plan id takes no proof any more, "" while it does: its
// close (plan_closed) or a person's close of it.
func (r *proofs) planEnded(ctx context.Context, id string) (string, error) {
	plan, _, err := r.Task(ctx, id)
	if err != nil {
		return "", err
	}
	if _, closed, err := r.store.PlanClosed(ctx, id); err != nil || closed || plan.Status == "closed" {
		if closed || plan.Status == "closed" {
			return "plan " + id + " is closed", err
		}
		return "", err
	}
	return "", nil
}

// proverSummary is prover t's summary in factoryd's own words, never the
// model's: the tests it filed that its run at main has yet to store, and
// how many of the plan's proofs are stored, that it filed none, or that
// its plan ended.
func (r *proofs) proverSummary(ctx context.Context, t kernel.Task) (string, error) {
	if ended, err := r.planEnded(ctx, t.Parent); err != nil || ended != "" {
		if ended != "" {
			return ended + ": no proof of it is stored", nil
		}
		return "", err
	}
	s, err := r.planProofState(ctx, t.Parent)
	if err != nil {
		return "", err
	}
	dues, filed := filedOf(proofsOwed(s.plan, s.rows), s.rows)
	n := 0
	for i, pp := range filed {
		if pending(dues[i], pp) {
			n++
		}
	}
	stored := fmt.Sprintf("%d of the plan's %s stored", s.stored, textutil.Plural(s.wanted, "proof", "proofs"))
	switch {
	case n > 0:
		return "filed " + textutil.Plural(n, "proof", "proofs") + " for the run at main, " + stored, nil
	case s.stored > 0:
		return stored, nil
	}
	return "the prover filed no proofs", nil
}

// proverSessionDue tells whether prover t runs a session in this attempt
// of its activity: none for a plan that ended (planEnded), whose prover
// ends in factoryd's words, none while a filing is the run's to run at
// main or to store (filingDue), nor on a retry the time no longer holds
// (sessionDue), why that retry runs none.
func (r *proofs) proverSessionDue(ctx context.Context, t kernel.Task) (due bool, why string, err error) {
	if ended, err := r.planEnded(ctx, t.Parent); err != nil || ended != "" {
		return false, "", err
	}
	if due, err := r.filingDue(ctx, t.Parent); err != nil || due {
		return false, "", err
	}
	info := activity.GetInfo(ctx)
	due, why = sessionDue(info.Attempt, info.Deadline)
	return due, why, nil
}

// sessionDue: a first attempt runs its session, and so does a retry with
// minReportTime left before deadline once the grace is kept; why names
// the times of a retry that runs none.
func sessionDue(attempt int32, deadline time.Time) (due bool, why string) {
	left := time.Until(deadline) - activityio.SessionGrace
	if attempt <= 1 || left >= minReportTime {
		return true, ""
	}
	return false, fmt.Sprintf("a retry of the prover's activity had %s left, under the %s a session needs, so no session ran",
		max(left, 0).Round(time.Second), minReportTime)
}

// filingDue says plan id holds a filed test of an owed proof that the
// prover's run is to run at main or to store (RunFiledProofs): it has not
// run yet, or its run decided it (pending).
func (r *proofs) filingDue(ctx context.Context, id string) (bool, error) {
	s, err := r.planProofState(ctx, id)
	if err != nil {
		return false, err
	}
	return dueFiling(s.plan, s.rows), nil
}

// dueFiling is filingDue on plan p's rows.
func dueFiling(p plans.Plan, rows []gateresults.PlanProof) bool {
	dues, filed := filedOf(proofsOwed(p, rows), rows)
	for i, pp := range filed {
		if pending(dues[i], pp) {
			return true
		}
	}
	return false
}

// proverLastMessage is why a prover's run ended whose session ended on a
// last message of its own.
const proverLastMessage = "the session ended with its last message and filed no tests"

// proverOwes is how prover t's run ended short, why the reason its session
// ended: nil while a filing of it is the run's to run at main or to store
// (filingDue), once its plan ended or when the plan owes no proof its rows
// do not hold stored.
func (r *proofs) proverOwes(ctx context.Context, t kernel.Task, why string) (*activityio.Unproved, error) {
	if ended, err := r.planEnded(ctx, t.Parent); err != nil || ended != "" {
		return nil, err
	}
	s, err := r.planProofState(ctx, t.Parent)
	if err != nil || s.stored >= s.wanted {
		return nil, err
	}
	if dueFiling(s.plan, s.rows) {
		return nil, nil
	}
	return &activityio.Unproved{Why: textutil.Truncate(why, activityio.MaxCardLine), Owed: s.wanted, Stored: s.stored}, nil
}

// proverAsks is the Unproved of prover t that escalated beside a filing
// the run is to run at main or to store: the case its question opens
// counts the plan's proofs stored, and the answer's run runs the filing.
// nil once the plan ended: its question no longer asks.
func (r *proofs) proverAsks(ctx context.Context, t kernel.Task) (*activityio.Unproved, error) {
	if ended, err := r.planEnded(ctx, t.Parent); err != nil || ended != "" {
		return nil, err
	}
	s, err := r.planProofState(ctx, t.Parent)
	if err != nil {
		return nil, err
	}
	return &activityio.Unproved{Owed: s.wanted, Stored: s.stored}, nil
}

// filedRows are the rows of the accepted entries proofs, in due order: a
// criterion's with its claim, inputs and expected numbers in revision, a
// hold-out's by its idx; every path cleaned.
func filedRows(p plans.Plan, revision int, due []proofDue, proofs []FiledProof) []gateresults.PlanProof {
	byID := map[string]FiledProof{}
	for _, e := range proofs {
		byID[e.Criterion] = e
	}
	out := make([]gateresults.PlanProof, 0, len(proofs))
	for _, d := range due {
		e, ok := byID[d.id]
		if !ok {
			continue
		}
		pp := gateresults.PlanProof{State: gateresults.ProofFiled, Path: path.Clean(e.Path), Suite: e.Suite, Name: e.Name, Code: e.Code, Artifact: e.Artifact}
		if d.holdout > 0 {
			pp.Idx, pp.ID, pp.Origin = d.holdout, d.id, gateresults.ProofOriginHoldout
		} else {
			pp.Round, pp.ID, pp.Criterion, pp.Origin = revision, d.id, d.id, gateresults.ProofOriginCriterion
			if i := slices.IndexFunc(p.Criteria, func(c plans.PlanCriterion) bool { return c.ID == d.id }); i >= 0 {
				pp.Claim, pp.Inputs, pp.Expected = p.Criteria[i].Claim, p.Criteria[i].Inputs, p.Criteria[i].Expected
			}
		}
		out = append(out, pp)
	}
	return out
}

// filingDetail is a filing's proofs_filed detail: each entry of a due
// criterion with its test's path, suite and name; a hold-out's, and a
// criterion's that shares a hold-out's path, suite or name, by its id
// alone, a hold-out by its entry id; an entry that names no criterion by
// nothing; each with its result at main (outcome) when filed holds the
// filing's rows run there; the refusals as the timeline names them. Never
// a test's code or output, and no word of the prover's but these.
func filingDetail(prover string, filing int, due []proofDue, proofs []FiledProof, filed []gateresults.PlanProof, found []proofFinding) map[string]any {
	short := func(s string) string { return textutil.Truncate(s, 200) }
	shares := holdoutWords(due, proofs)
	entries := make([]map[string]any, 0, len(proofs))
	for _, e := range proofs {
		entry := map[string]any{}
		i := slices.IndexFunc(due, func(d proofDue) bool { return d.id == e.Criterion })
		switch {
		case i < 0:
		case shares(e):
			entry["criterion"] = due[i].logged()
		default:
			entry["criterion"], entry["path"], entry["suite"], entry["name"] = e.Criterion, short(e.Path), short(e.Suite), short(e.Name)
		}
		if i >= 0 && i < len(filed) {
			entry["outcome"] = filed[i].Result
		}
		entries = append(entries, entry)
	}
	refusals := make([]string, 0, len(found))
	for _, f := range found {
		refusals = append(refusals, textutil.Truncate(f.logged, 500))
	}
	return map[string]any{"prover": prover, "filing": filing, "proofs": entries, "refusals": refusals}
}

// ProofsFileHandler answers POST /internal/proofs {"task_id", "proofs"}: 200 with ProofsFiled, findings included.
// A filing after which the plan owes the session nothing more is the
// prover's answer, and its session ends before the tool's answer reaches
// it (endFiled).
func ProofsFileHandler(r *Runner) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		var in struct {
			TaskID string       `json:"task_id"`
			Proofs []FiledProof `json:"proofs"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, req.Body, harness.MaxProofsList)).Decode(&in); err != nil {
			http.Error(w, "body: "+err.Error(), http.StatusBadRequest)
			return
		}
		if in.TaskID == "" {
			http.Error(w, "task_id is required", http.StatusBadRequest)
			return
		}
		res, err := r.FileProofs(req.Context(), in.TaskID, in.Proofs)
		if err == nil && !res.Gated && len(res.Owed) == 0 {
			r.endFiled(req.Context(), in.TaskID, fmt.Sprintf("file_proofs filed every proof the plan owes, filing %d, for the run at main", res.Filing))
		}
		if err != nil {
			status := http.StatusInternalServerError
			if activityio.IsTerminal(err) {
				status = http.StatusNotFound
			}
			http.Error(w, err.Error(), status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(res) // #nosec G104 -- best-effort response write, client disconnect is the only failure mode
	}
}

// ProverGuide is the prover's brief: the spec, one line per proof the plan
// owes on rows (proofsOwed: a criterion of kind judgement or human, or of
// kind test that no card carries, and each kept extra promise, none
// stored), and the foundation's contracts when the plan has a foundation
// card. A judgement's prompt stays out: the model that judges the artifact
// reads it, not the test's writer.
func ProverGuide(p plans.Plan, rows []gateresults.PlanProof, foundation *plans.PlanCard) string {
	var b strings.Builder
	if spec := specBlock(p); spec != "" {
		b.WriteString(spec + "\n\n")
	}
	b.WriteString("The criteria and extra promises to prove:\n")
	for _, d := range proofsOwed(p, rows) {
		if d.holdout > 0 {
			h := rows[rowOf(rows, d)]
			fmt.Fprintf(&b, "- %s (extra promise, kind test): %s Inputs: %s Expected: %s\n", d.id, textutil.Sentence(h.Claim), textutil.Sentence(h.Inputs), textutil.Sentence(h.Expected))
			continue
		}
		c := p.Criteria[slices.IndexFunc(p.Criteria, func(c plans.PlanCriterion) bool { return c.ID == d.id })]
		switch c.Kind {
		case plans.CriterionTest:
			fmt.Fprintf(&b, "- %s (test): %s Inputs: %s Expected: %s\n", c.ID, textutil.Sentence(c.Claim), textutil.Sentence(c.Inputs), textutil.Sentence(c.Expected))
		case plans.CriterionJudgement:
			fmt.Fprintf(&b, "- %s (judgement): %s The artifact shows: %s Write it to $CHECK_ARTIFACTS/%s.<ext>.\n", c.ID, textutil.Sentence(c.Claim), textutil.Sentence(c.Inputs), c.ID)
		case plans.CriterionHuman:
			fmt.Fprintf(&b, "- %s (human): %s The artifact shows: %s Write it to $CHECK_ARTIFACTS/%s.<ext>.\n", c.ID, textutil.Sentence(c.Claim), textutil.Sentence(c.Evidence), c.ID)
		}
	}
	if foundation != nil {
		fmt.Fprintf(&b, "\nThe foundation card %s is on main. Its brief named the contracts every card builds on; read them there:\n%s\n",
			foundation.Key, strings.TrimSpace(foundation.Brief))
	}
	if reach := stageReach(p); reach != "" {
		b.WriteString("\n" + reach)
	}
	return strings.TrimRight(b.String(), "\n")
}

// stageReach is what the head of the running stage's gate holds, for a
// plan of more than one stage: the cards cut so far with their directories
// and summaries, and the stages ahead, whose work no test may reach. ""
// for a plan of one stage.
func stageReach(p plans.Plan) string {
	list, i := stageList(p), stageIndex(p, p.Stage)
	if len(list) < 2 || i < 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "The plan runs in stages, and this is stage %d of %d, %s. Every test runs at that stage's integration card's gate, on main with the work of the cards below, so it must pass there and reach only what main and these cards build:\n",
		i+1, len(list), stageName(list[i]))
	for _, c := range p.Cards {
		fmt.Fprintf(&b, "- %s, in %s: %s\n", c.Key, strings.Join(c.Directories, ", "), textutil.Sentence(c.Summary))
	}
	if i+1 < len(list) {
		b.WriteString("The stages ahead build only after that gate, so no test reaches their work:\n")
		for _, s := range list[i+1:] {
			fmt.Fprintf(&b, "- %s: %s\n", stageName(s), textutil.Sentence(s.Summary))
		}
	}
	return b.String()
}

// stageName is stage s as a line names it: its id, and its title when it
// has one.
func stageName(s plans.Stage) string {
	if s.Title == "" {
		return stageCell(s.ID)
	}
	return stageCell(s.ID) + " (" + s.Title + ")"
}

// storeState is the plan's store as the prover's brief opens with it: the
// due proofs stored, by their ids, and how many it owes.
func storeState(due, owed []proofDue) string {
	stored := slices.DeleteFunc(slices.Clone(due), func(d proofDue) bool { return slices.Contains(owed, d) })
	if len(stored) == 0 {
		return fmt.Sprintf("The plan's store holds none of its %s yet: each is owed and listed below.", textutil.Plural(len(due), "proof", "proofs"))
	}
	return fmt.Sprintf("The plan's store holds %d of its %s: %s. It owes the %d listed below.", len(stored), textutil.Plural(len(due), "proof", "proofs"),
		textutil.AndList(dueIDs(stored)), len(owed))
}

// proverBrief is plan's prover guide, read from the plan's store: it opens
// with what the store holds (storeState), then, for each owed proof whose
// run at main sent its test back (sentBack), the finding and the proof's
// runs, and files are those tests, which the session's clone gets back at
// their paths; then the guide of the proofs owed (ProverGuide) and the
// plan's first foundation card.
func (r *proofs) proverBrief(ctx context.Context, plan, prover kernel.Task) (guide string, files []harness.ProofFile, err error) {
	p, revision, err := planOfStore(ctx, r.store, plan.ID, plan.ID)
	if err != nil {
		return "", nil, err
	}
	rows, err := r.store.PlanProofs(ctx, plan.ID)
	if err != nil {
		return "", nil, err
	}
	var foundation *plans.PlanCard
	if i := slices.IndexFunc(p.Cards, func(c plans.PlanCard) bool { return c.Role == kernel.RoleFoundation }); i >= 0 {
		foundation = &p.Cards[i]
	}
	due := proofsDue(p, rows)
	owed := proofsOwed(p, rows)
	var b strings.Builder
	b.WriteString(storeState(due, owed) + "\n\n")
	at := textutil.ShortSHA(prover.SHA)
	dues, filed := filedOf(owed, rows)
	ds, back, found := sentBack(dues, filed, at)
	if len(found) > 0 {
		_, runs, err := r.filings(ctx, prover, revision)
		if err != nil {
			return "", nil, err
		}
		fmt.Fprintf(&b, "These filed tests ran at main %s with results their kinds do not allow:\n", at)
		paths := make([]string, len(back))
		for i, f := range found {
			n := runs.of(ds[i])
			last := ""
			if n+1 >= maxRuns {
				last = ", and its next run is the last: it stores the test with its result, flagged when its kind does not allow it"
			}
			fmt.Fprintf(&b, "- Run %d of %d%s. %s\n", n, maxRuns, last, f.text)
			paths[i] = back[i].Path
			files = append(files, harness.ProofFile{Path: back[i].Path, Content: back[i].Code})
		}
		fmt.Fprintf(&b, "These tests are back in your clone at their paths: %s. Correct each test a finding names, then file it again.\n\n", textutil.AndList(paths))
	}
	return b.String() + ProverGuide(p, rows, foundation), files, nil
}

// storeProofs stores each filed row of an owed proof of plan whose run at
// main decided it (decided), whatever the other rows hold, and says
// whether the plan still owes a proof (stillOwed). A plan closed meanwhile
// stores nothing, its line on the prover's timeline saying so.
func (r *proofs) storeProofs(ctx context.Context, t kernel.Task, plan kernel.Task) (owes bool, err error) {
	s, err := r.planProofState(ctx, plan.ID)
	if err != nil {
		return false, err
	}
	owed := proofsOwed(s.plan, s.rows)
	owes = len(stillOwed(owed, s.rows)) > 0
	dues, filed := filedOf(owed, s.rows)
	var store []gateresults.PlanProof
	for i, pp := range filed {
		if decided(dues[i], pp) {
			store = append(store, pp)
		}
	}
	if len(store) == 0 {
		return owes, nil
	}
	if ended, err := r.planEnded(ctx, plan.ID); err != nil || ended != "" {
		if ended != "" {
			r.record(ctx, t.ID, "proofs_not_stored", map[string]any{"reason": ended})
		}
		return false, err
	}
	idxs := make([]int, len(store))
	ids := make([]string, len(store))
	flagged := []map[string]any{}
	for i, pp := range store {
		idxs[i], ids[i] = pp.Idx, storedProof(pp).ID
		if pp.Flag != "" {
			flagged = append(flagged, map[string]any{"criterion": ids[i], "flag": pp.Flag})
		}
	}
	if err := r.store.StorePlanProofs(ctx, plan.ID, idxs); err != nil {
		return false, err
	}
	r.timeline.RecordEvent(ctx, plan.ID, kernel.EventProofsStored, map[string]any{"prover": t.ID, "commit": t.SHA, "stored": ids, "flagged": flagged})
	return owes, nil
}

// proverPass is the pass over the open plans whose cards are filed
// (PlansOwedProofs), the one place that finishes a plan's proofs. For each
// plan that owes no proof, or whose prover ended, it judges the stored
// proofs that carry no judgment yet, so a judgment the prover's activity
// lost, by its deadline, a provider refusal or an answer the ladder
// refused, runs here (judgeProofs), and it
// opens the plan's prover for the proofs the plan still owes: the first
// time once its foundation card is done, or at once for a plan without
// one, and again after a replan that left a criterion without a proof,
// once for each revision (proverAgain), or once for each revision its
// prover ended with proofs still owed and no case open (proverOwedSilent,
// ranOwed). A plan the policy cannot serve,
// with no prover class of session report, waits, on a log line of its own
// that says why.
func (r *proofs) proverPass(ctx context.Context) {
	ids, err := r.store.PlansOwedProofs(ctx)
	if err != nil {
		log.Printf("prover pass: the plans owed proofs: %v", err)
		return
	}
	v := r.cfg.Policy()
	for _, id := range ids {
		plan, repo, err := r.Task(ctx, id)
		if err != nil {
			log.Printf("prover pass: plan %s: %v", id, err)
			continue
		}
		s, err := r.planProofState(ctx, id)
		if err != nil {
			log.Printf("prover pass: plan %s: %v", id, err)
			continue
		}
		prover, open, err := r.store.ReportOf(ctx, id, kernel.SourceProver)
		if err != nil {
			log.Printf("prover pass: plan %s: its prover: %v", id, err)
			continue
		}
		again := false
		if open && kernel.Final(prover.Status) {
			// while the plan owes proofs its prover runs or asks: an ended
			// one runs again on a replan, or with no open case once for its
			// revision, and its run's own opening asks once its money
			// cannot pay a session
			if again, err = r.proverReopens(ctx, id, prover, s); err != nil {
				log.Printf("prover pass: plan %s: whether its prover runs again: %v", id, err)
				continue
			}
		}
		if slices.ContainsFunc(s.rows, unjudgedProof) && (s.stored >= s.wanted || !open || kernel.Final(prover.Status) && !again) {
			if err := r.judgeProofs(ctx, plan); err != nil {
				log.Printf("prover pass: plan %s: the judgment of its proofs: %v", id, err)
			}
		}
		if open && !again {
			continue // its prover runs, asks, or ended for good
		}
		owed := open && !proverAgain(prover, s)
		if ready, err := r.proverDue(ctx, plan); err != nil || !ready {
			if err != nil {
				log.Printf("prover pass: plan %s: %v", id, err)
			}
			continue
		}
		if unfit := proverUnfit(v); unfit != "" {
			log.Printf("prover pass: plan %s waits for its prover: %s", id, unfit)
			continue
		}
		head, err := r.forgejo.DefaultBranchHeadSHA(ctx, repo.Owner, repo.Name, "")
		if err != nil {
			log.Printf("prover pass: plan %s: main's head: %v", id, err)
			continue
		}
		if open {
			if err := r.proveAgain(ctx, plan, prover, s.revision, head, owed); err != nil {
				log.Printf("prover pass: plan %s: its prover again for revision %d: %v", id, s.revision, err)
			}
			continue
		}
		t, err := openReport(ctx, r.store, r.cfg.Workflows, v.Document.Budget, plan, kernel.SourceProver, policy.ClassProver, head)
		if err != nil {
			log.Printf("prover pass: plan %s: %v", id, err)
			continue
		}
		if err := r.store.SetTaskPlanRevision(ctx, t.ID, s.revision); err != nil {
			log.Printf("prover pass: plan %s: the revision of its prover: %v", id, err)
		}
	}
}

// proverReopens says the prover pass opens ended prover task prover of
// plan id again on plan state s: a replan left a proof owed (proverAgain),
// or it ended done or failed owing proofs with no case open
// (proverOwedSilent), once for each revision (ranOwed). Else it ended for
// good while the plan owes what it owes: the criteria gate reads it so.
func (r *proofs) proverReopens(ctx context.Context, id string, prover kernel.Task, s proofState) (bool, error) {
	if proverAgain(prover, s) {
		return true, nil
	}
	asks, err := r.store.OpenCasesOf(ctx, prover.ID)
	if err != nil || !proverOwedSilent(prover, s, len(asks) > 0) {
		return false, err
	}
	tl, err := r.timeline.Objects.Get(ctx, "sessions/"+id+"/timeline.jsonl")
	if err != nil {
		return false, err
	}
	return !ranOwed(tl, prover, s.revision), nil
}

// unjudgedProof says proof pp is stored with no judgment of the review
// model.
func unjudgedProof(pp gateresults.PlanProof) bool {
	return pp.State == gateresults.ProofStored && pp.Judgment == ""
}

// proverAgain says plan state s needs its ended prover again: a proof it
// owes has no stored row, and the prover's last run was for an earlier
// revision, so a replan that added or changed a criterion gets its tests
// and nothing else opens a second run.
func proverAgain(prover kernel.Task, s proofState) bool {
	return s.stored < s.wanted && prover.PlanRevision < s.revision
}

// proverOwedSilent says ended prover task prover of plan state s is due
// again though no replan asks for it: it ended done or failed (a human's
// close stands) while the plan owes proofs, and no case of it is open
// (asked), whose answer it waits for instead.
func proverOwedSilent(prover kernel.Task, s proofState, asked bool) bool {
	return (prover.Status == "done" || prover.Status == "failed") && s.stored < s.wanted && !asked
}

// ranOwed says plan timeline tl's last prover_again ran prover again for
// revision with proofs owed and no case (proverOwedSilent): it runs so
// once per revision, and a run that ends that way again is the plan's
// proofs_missing flag's to ask about, never a reopen every pass.
func ranOwed(tl []byte, prover kernel.Task, revision int) bool {
	last := alerts.LastStep(tl, "prover_again")
	n, _ := last["revision"].(float64)
	return last != nil && last["prover"] == prover.ID && int(n) == revision && last["owed"] == true
}

// proveAgain runs plan's prover task again for revision at main's head:
// its counters go back to zero, as a replanned plan's own do, its revision
// records the round it runs for, so one replan opens one run, and the
// earlier run's summary goes, which RunReport reads as a session that ran.
// owed marks a run for proofs owed with no case (ranOwed).
func (r *proofs) proveAgain(ctx context.Context, plan, prover kernel.Task, revision int, head string, owed bool) error {
	if err := r.store.SetTaskPlanRevision(ctx, prover.ID, revision); err != nil {
		return err
	}
	if err := r.store.SetAgentSummary(ctx, prover.ID, ""); err != nil {
		return err
	}
	if err := r.store.TransitionTask(ctx, prover.ID, reopenFrom, "queued"); err != nil {
		return err
	}
	if err := r.store.ResetTaskUsage(ctx, prover.ID); err != nil {
		return err
	}
	if err := r.store.SetTaskSHA(ctx, prover.ID, head); err != nil {
		return err
	}
	detail := map[string]any{"prover": prover.ID, "revision": revision, "commit": head}
	if owed {
		detail["owed"] = true
	}
	r.record(ctx, plan.ID, "prover_again", detail)
	return r.cfg.Workflows.Reopen(ctx, prover.ID, "", activityio.TaskSignal{})
}

// proverDue tells whether plan owes proofs and its foundation card, when
// it has one, is done.
func (r *proofs) proverDue(ctx context.Context, plan kernel.Task) (bool, error) {
	if plan.Status == "closed" {
		return false, nil
	}
	s, err := r.planProofState(ctx, plan.ID)
	if err != nil || s.wanted == 0 {
		return false, err
	}
	card, named, err := r.foundationCard(ctx, plan.ID, s.plan)
	return !named || card.Status == "done", err
}

// foundationCard is the card of plan id's foundation key of the stage p
// cuts (PlanWaits); named tells whether the stage has one, and a card not
// filed yet is the zero Task.
func (r *proofs) foundationCard(ctx context.Context, id string, p plans.Plan) (card kernel.Task, named bool, err error) {
	keys := plans.CardsOf(stageCards(p), kernel.RoleFoundation)
	if len(keys) == 0 {
		return kernel.Task{}, false, nil
	}
	cards, err := PlanWaits(ctx, r.store, id)
	if i := slices.IndexFunc(cards, func(c kernel.Task) bool { return c.PlanKey == keys[0] }); i >= 0 {
		card = cards[i]
	}
	return card, true, err
}

// planProofCounts: wanted is len(proofsDue(p, rows)), stored the due
// proofs whose row is stored or opened.
func planProofCounts(p plans.Plan, rows []gateresults.PlanProof) (stored, wanted int) {
	due := proofsDue(p, rows)
	return len(due) - len(proofsOwed(p, rows)), len(due)
}

// proofState is a plan's newest revision, its proof rows and the plan's
// proofs by it (planProofCounts).
type proofState struct {
	plan           plans.Plan
	rows           []gateresults.PlanProof
	stored, wanted int
	// revision is the plan's newest revision, the round its proofs are owed
	// for.
	revision int
}

// errUnreadableRevision is a plan revision that does not decode.
var errUnreadableRevision = errors.New("unreadable")

// planProofState is plan task id's proofState; a plan with no revision
// owes none, and one whose revision does not decode is
// errUnreadableRevision.
func (r *proofs) planProofState(ctx context.Context, id string) (proofState, error) {
	rev, ok, err := r.store.PlanRevision(ctx, id, 0)
	if err != nil || !ok {
		return proofState{}, err
	}
	s := proofState{revision: rev.Revision}
	if err := json.Unmarshal(rev.Plan, &s.plan); err != nil {
		return proofState{}, fmt.Errorf("plan %s revision %d is %w: %w", id, rev.Revision, errUnreadableRevision, err)
	}
	if s.rows, err = r.store.PlanProofs(ctx, id); err != nil {
		return proofState{}, err
	}
	s.stored, s.wanted = planProofCounts(s.plan, s.rows)
	return s, nil
}

// proverUnfit is why v cannot run a prover: no prover class of session
// report; "" when it can.
func proverUnfit(v policy.Version) string {
	if c, ok := v.Document.Classes[policy.ClassProver]; !ok || c.Session != policy.SessionReport {
		return "the policy has no " + policy.ClassProver + " class of session report"
	}
	return ""
}

// routes are the gateway's hand-over of a prover's file_proofs.
func (r *proofs) routes() []Route {
	return []Route{{"POST /internal/proofs", BearerGateway, ProofsFileHandler(&Runner{runnerBase: r.runnerBase})}}
}

// checkEvidence is the result of the check named name at the card's head,
// as a verdict keeps it: its state and its description under the head's
// commit. A head that holds no check of that name is refused, naming the
// checks the head holds.
func (r *proofs) checkEvidence(ctx context.Context, t kernel.Task, head, name string) (string, error) {
	repo, err := kernel.SplitRepo(t.Repository)
	if err != nil {
		return "", err
	}
	cs, err := r.forgejo.CombinedStatus(ctx, repo.Owner, repo.Name, head)
	if err != nil {
		return "", err
	}
	var held []string
	for _, s := range cs.Statuses {
		held = append(held, s.Context)
		if strings.EqualFold(strings.TrimSpace(s.Context), strings.TrimSpace(name)) {
			line := fmt.Sprintf("check %q at %s: %s", s.Context, textutil.ShortSHA(head), s.State)
			if s.Description != "" {
				line += ", " + strings.TrimSuffix(s.Description, ".")
			}
			return line, nil
		}
	}
	return "", fmt.Errorf("the head %s holds no check named %q; its checks are %s", textutil.ShortSHA(head), name, textutil.AndList(held))
}

// minReportTime is the least time a prover's retry needs for a session.
const minReportTime = 10 * time.Minute
