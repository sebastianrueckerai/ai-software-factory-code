package factoryd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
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
// filed test at main in one runner pod (RunFiledProofs) and stores it with
// its result, whatever that is: main may lack the code a card of the
// stage adds, or hold what the foundation card built, so a result there
// is a fact for the proof judgment and the gate, never a reason to send
// the test back. What the prover can correct, the filing measures on the
// filed file. The code lives in plan_proofs, the prover's sandbox and the
// runner's memory alone.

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

// stillOwed are the proofs of owed whose row holds no filed test.
func stillOwed(owed []proofDue, rows []gateresults.PlanProof) []proofDue {
	return slices.DeleteFunc(slices.Clone(owed), func(d proofDue) bool {
		i := rowOf(rows, d)
		return i >= 0 && rows[i].State == gateresults.ProofFiled
	})
}

// oldLabels are the stored proofs of plan id, p at revision, that no
// session owes a new test and whose cannot_pass label a judgment of an
// earlier revision settled (oldLabel), with the proof each is of: main and
// the cards may have moved since, so the test runs again before the label
// counts in revision.
func (r *proofs) oldLabels(ctx context.Context, id string, p plans.Plan, rows []gateresults.PlanProof, revision int) (dues []proofDue, old []gateresults.PlanProof, err error) {
	labelled := func(pp gateresults.PlanProof) bool {
		return pp.State == gateresults.ProofStored && pp.Judgment == gateresults.JudgmentCannotPass
	}
	if !slices.ContainsFunc(rows, labelled) {
		return nil, nil, nil
	}
	events, err := r.store.TaskEvents(ctx, id, proverEvents)
	if err != nil {
		return nil, nil, err
	}
	settled, ran := proofRevisions(events)
	for _, d := range proofsDue(p, rows) {
		if i := rowOf(rows, d); i >= 0 && labelled(rows[i]) && standing(p, d, rows[i]) && oldLabel(rows[i], settled, ran, revision) {
			dues, old = append(dues, d), append(old, rows[i])
		}
	}
	return dues, old, nil
}

// inRepair counts the proofs plan p owes on rows whose test went back to
// the prover.
func inRepair(p plans.Plan, rows []gateresults.PlanProof) int {
	n := 0
	for _, d := range proofsOwed(p, rows) {
		if i := rowOf(rows, d); i >= 0 && rows[i].InRepair() {
			n++
		}
	}
	return n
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
		placed := false
		switch other, taken := paths[p]; {
		case path.IsAbs(p) || strings.HasPrefix(p, "../"):
			refuse("path "+quote(e.Path)+": "+inside, "path: "+inside)
		case workflows:
			refuse("path "+quote(e.Path)+": closed to agents, the template owns it", "path: closed to agents, the template owns it")
		case !proofFile.MatchString(p):
			const test = "a test file the project's tools run, its name ending in _test.go, .test.ts or .spec.ts"
			refuse("path "+quote(e.Path)+": "+test, "path: "+test)
		case !slices.Contains(strings.Split(path.Dir(p), "/"), proofsDir):
			refuse("path "+quote(e.Path)+": a file in a "+proofsDir+" directory, such as "+proofsDir+"/"+d.id+"/"+path.Base(p), "path: a file in a "+proofsDir+" directory")
		case taken && other.id != d.id:
			f := proofFinding{text: fmt.Sprintf("file_proofs: %s: path %s is %s's too", d.id, quote(e.Path), other.id)}
			f.logged = f.text
			if masked || other.holdout > 0 {
				f.logged = fmt.Sprintf("file_proofs: %s: path is %s's too", d.logged(), other.logged())
			}
			out = append(out, f)
		default:
			paths[p], placed = d, true
		}
		switch {
		case !suitePath.MatchString(e.Suite) || slices.Contains(strings.Split(e.Suite, "/"), ".."):
			refuse("suite "+quote(e.Suite)+": a package path such as ./proofs/"+d.id, "suite: a package path inside the repository")
		case placed && !holds(path.Clean(e.Suite), p):
			refuse(fmt.Sprintf("suite %s does not hold path %s: name its directory, ./%s", quote(e.Suite), quote(e.Path), path.Dir(p)), "suite: does not hold its path")
		}
		named := false
		switch {
		case e.Name == "":
			refuse("name is empty", "name is empty")
		case !proofName.MatchString(e.Name):
			const name = "a test's name of letters, digits, _ and the / of a subtest, such as TestSizeBound or TestSizeBound/over"
			refuse("name "+quote(e.Name)+": "+name, "name: "+name)
		default:
			named = true
		}
		switch {
		case strings.TrimSpace(e.Code) == "":
			refuse("path "+quote(e.Path)+" holds no readable file in your workspace: write the test there, then file again",
				"path holds no readable file in the workspace: write the test there, then file again")
		case len(e.Code) > policy.MaxProofCode:
			size := fmt.Sprintf("the file is over %d bytes: split its test", policy.MaxProofCode)
			refuse("path "+quote(e.Path)+": "+size, "path: "+size)
		case placed && named && strings.HasSuffix(p, "_test.go"):
			if why, public := goTestFault(p, e.Code, e.Name); why != "" {
				refuse("path "+quote(e.Path)+" "+why, public)
			}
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

// holds tells whether suite, a cleaned package path, holds the test file
// at p: a Go test file sits in the package's own directory, any other in
// it or below it.
func holds(suite, p string) bool {
	dir := path.Dir(p)
	if strings.HasSuffix(p, "_test.go") {
		return dir == suite
	}
	return suite == "." || dir == suite || strings.HasPrefix(dir, suite+"/")
}

// goTestFault is why Go test file code at p cannot run test name, and the
// same without the test's words; "" when it can: the file does not parse,
// or declares no test (goTest) of the name's top-level test, the part
// before a subtest's /.
func goTestFault(p, code, name string) (why, public string) {
	f, err := parser.ParseFile(token.NewFileSet(), p, code, parser.SkipObjectResolution)
	if err != nil {
		why = "does not parse as Go: " + err.Error()
		var list scanner.ErrorList
		if errors.As(err, &list) && len(list) > 0 {
			why = fmt.Sprintf("does not parse as Go: line %d: %s", list[0].Pos.Line, list[0].Msg)
		}
		return why, "path: the file does not parse as Go"
	}
	top, _, _ := strings.Cut(name, "/")
	testing := ""
	for _, imp := range f.Imports {
		if imp.Path.Value == `"testing"` {
			testing = "testing"
			if imp.Name != nil {
				testing = imp.Name.Name
			}
		}
	}
	for _, decl := range f.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == top && goTest(fn.Type, testing) {
			return "", ""
		}
	}
	return "declares no func " + top + "(t *testing.T): name a test the file declares, or declare it", "name: the file declares no test of that name"
}

// goTest says ft is a Go test's signature, with testing the name the file
// imports the package testing by: one parameter of type *testing.T, no
// result, no type parameter.
func goTest(ft *ast.FuncType, testing string) bool {
	if testing == "" || ft.TypeParams != nil || ft.Results != nil || len(ft.Params.List) != 1 || len(ft.Params.List[0].Names) > 1 {
		return false
	}
	star, ok := ft.Params.List[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	sel, ok := star.X.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == testing && sel.Sel.Name == "T"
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
// (roomFor). The same pod runs each stored test with an old label again as
// it is stored (oldLabels), and its row takes the new result and loses the
// label (RerunPlanProofs), so the judgment that follows judges it anew. A
// prover opened for an earlier revision leaves those to its next run, as
// its commit may be older than this revision. A run that ran no test
// counts nothing and answers NotStarted.
// Else each row keeps its test's result and output, the run counts, a
// proofs_filed event with its number, and every filed row is stored
// (storeProofs); once the plan owes nothing more the review model judges
// the stored proofs. While a proof is still owed, one no session filed or
// one the judgment sent back, the run clears the prover's summary and
// answers Again, so the prover's next session reads the store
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
	fresh := len(toRun)
	if t.PlanRevision >= revision {
		oldDues, old, err := r.oldLabels(ctx, plan.ID, p, rows, revision)
		if err != nil {
			return activityio.FiledRun{}, err
		}
		runDues, toRun = append(runDues, oldDues...), append(toRun, old...)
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
		for i := range toRun {
			toRun[i].Result, toRun[i].Output = ran[i].result, ran[i].output
		}
		if err := r.store.FilePlanProofs(ctx, plan.ID, toRun[:fresh]); err != nil {
			return activityio.FiledRun{}, err
		}
		if err := r.rows.RerunPlanProofs(ctx, plan.ID, toRun[fresh:]); err != nil {
			return activityio.FiledRun{}, err
		}
		detail := filingDetail(t.ID, filing, runDues, proofsOf(runDues, toRun), toRun, nil)
		detail["run"], detail["revision"] = runs+1, revision
		r.timeline.RecordEvent(ctx, plan.ID, kernel.EventProofsFiled, detail)
	}
	owes, err := r.storeProofs(ctx, t, plan)
	if err == nil && !owes {
		owes, err = r.judgeProofs(ctx, plan)
	}
	if err != nil || owes {
		if err == nil {
			err = r.store.SetAgentSummary(ctx, t.ID, "")
		}
		return activityio.FiledRun{Again: owes}, err
	}
	return activityio.FiledRun{}, nil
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
// its room (roomFor), as the gate runs a card's proofs (runAt): the pod fetches the head of the plan's
// work (workBranch) and checks out t.SHA, the
// commit the session read, and its worker runs within proofsBudget. It
// answers each row's run in filed's order, or notRun, why no test ran: the
// sandbox or the runner pod did not start, or the platform ended the pod
// before it reported every test.
func (r *proofs) runAtMain(ctx context.Context, t kernel.Task, repo kernel.Repo, due []proofDue, filed []gateresults.PlanProof) (ran []atMain, notRun string, err error) {
	branch, err := workBranch(ctx, r.store, t.Parent)
	if err != nil {
		return nil, "", err
	}
	head, err := r.forgejo.BranchHeadSHA(ctx, repo.Owner, repo.Name, branch)
	if err != nil {
		return nil, "", fmt.Errorf("%s's head: %w", branch, err)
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

// proverEvents bounds the plan's events a filing count reads, newest
// first: far more than a plan records.
const proverEvents = 1000

// filings reads prover t's proofs_filed events: calls, its file_proofs
// calls, and runs, its runs at main for plan revision.
func (r *proofs) filings(ctx context.Context, t kernel.Task, revision int) (calls, runs int, err error) {
	events, err := r.store.TaskEvents(ctx, t.Parent, proverEvents)
	if err != nil {
		return 0, 0, err
	}
	for _, e := range events {
		if e.Kind != kernel.EventProofsFiled || e.Detail["prover"] != t.ID {
			continue
		}
		if _, ran := e.Detail["run"]; !ran {
			calls++
			continue
		}
		if detailNumber(e.Detail["revision"]) == revision {
			runs++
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
	_, filed := filedOf(proofsOwed(s.plan, s.rows), s.rows)
	n := len(filed)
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
// ends in factoryd's words, none while a test is the run's to run at
// main or to store (dueFiling), none when the plan owes no proof, nor on a
// retry the time no longer holds (sessionDue), why that retry runs none.
func (r *proofs) proverSessionDue(ctx context.Context, t kernel.Task) (due bool, why string, err error) {
	if ended, err := r.planEnded(ctx, t.Parent); err != nil || ended != "" {
		return false, "", err
	}
	s, err := r.planProofState(ctx, t.Parent)
	if err != nil || dueFiling(s) || s.stored >= s.wanted {
		return false, "", err
	}
	// a session an earlier attempt left running goes on, however little
	// time is left
	if _, running, err := r.store.LiveSession(ctx, t.ID); err != nil || running {
		return running, "", err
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

// filingDue says plan id holds a test that the prover's run is to run at
// main (dueFiling, RunFiledProofs).
func (r *proofs) filingDue(ctx context.Context, id string) (bool, error) {
	s, err := r.planProofState(ctx, id)
	if err != nil {
		return false, err
	}
	return dueFiling(s), nil
}

// dueFiling says plan state s holds a filed test of an owed proof, or,
// once the plan owes none, a stored test with an old label.
func dueFiling(s proofState) bool {
	_, filed := filedOf(proofsOwed(s.plan, s.rows), s.rows)
	return len(filed) > 0 || s.stored >= s.wanted && s.old > 0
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
	if dueFiling(s) {
		return nil, nil
	}
	return &activityio.Unproved{Why: textutil.Truncate(why, activityio.MaxCardLine), Owed: s.wanted, Stored: s.stored, Repairing: inRepair(s.plan, s.rows)}, nil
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
	return &activityio.Unproved{Owed: s.wanted, Stored: s.stored, Repairing: inRepair(s.plan, s.rows)}, nil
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
// stored), each test that went back to it (InRepair) with its code, which
// the prover's clone of main lacks, the judgment's reason and
// recommendation, and the note of the ask's answer that sent it, and the
// foundation's contracts when the plan has a foundation card. A
// judgement's prompt stays out: the model that judges the artifact reads
// it, not the test's writer.
func ProverGuide(p plans.Plan, rows []gateresults.PlanProof, foundation *plans.PlanCard) string {
	var b strings.Builder
	if spec := specBlock(p); spec != "" {
		b.WriteString(spec + "\n\n")
	}
	b.WriteString("The criteria and extra promises to prove:\n")
	owed := proofsOwed(p, rows)
	for _, d := range owed {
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
	var judged, asked strings.Builder
	for _, d := range owed {
		i := rowOf(rows, d)
		if i < 0 || !rows[i].InRepair() {
			continue
		}
		pp, w := rows[i], &judged
		if pp.ReturnNote != "" {
			w = &asked
		}
		code, fence := strings.TrimRight(pp.Code, "\n"), "```"
		for strings.Contains(code, fence) {
			fence += "`"
		}
		fmt.Fprintf(w, "- %s: Its test, at %s, read:\n%s\n%s\n%s\n", d.id, pp.Path, fence, code, fence)
		if pp.Judgment != "" {
			fmt.Fprintf(w, "The review model found: %s\n", textutil.Sentence(pp.JudgmentReason))
		}
		if pp.Recommendation != "" && pp.ReturnNote == "" {
			fmt.Fprintf(w, "It recommends: %s\n", textutil.Sentence(pp.Recommendation))
		}
		if pp.ReturnNote != "" {
			fmt.Fprintf(w, "The note: %s\n", pp.ReturnNote)
		}
	}
	if judged.Len() > 0 {
		b.WriteString("\nThe review model sent these filed tests back:\n" + judged.String())
	}
	if asked.Len() > 0 {
		b.WriteString("\nThese filed tests came back to you with a note:\n" + asked.String())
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
// with what the store holds (storeState), then the guide of the proofs
// owed (ProverGuide) and the plan's first foundation card.
func (r *proofs) proverBrief(ctx context.Context, plan kernel.Task) (string, error) {
	p, _, err := planOfStore(ctx, r.store, plan.ID, plan.ID)
	if err != nil {
		return "", err
	}
	rows, err := r.store.PlanProofs(ctx, plan.ID)
	if err != nil {
		return "", err
	}
	var foundation *plans.PlanCard
	if i := slices.IndexFunc(p.Cards, func(c plans.PlanCard) bool { return c.Role == kernel.RoleFoundation }); i >= 0 {
		foundation = &p.Cards[i]
	}
	return storeState(proofsDue(p, rows), proofsOwed(p, rows)) + "\n\n" + ProverGuide(p, rows, foundation), nil
}

// storeProofs stores each filed row of an owed proof of plan that holds
// its run's result, whatever the other rows hold, and says
// whether the plan still owes a proof (stillOwed). A plan closed meanwhile
// stores nothing, its line on the prover's timeline saying so.
func (r *proofs) storeProofs(ctx context.Context, t kernel.Task, plan kernel.Task) (owes bool, err error) {
	s, err := r.planProofState(ctx, plan.ID)
	if err != nil {
		return false, err
	}
	owed := proofsOwed(s.plan, s.rows)
	owes = len(stillOwed(owed, s.rows)) > 0
	_, filed := filedOf(owed, s.rows)
	store := slices.DeleteFunc(filed, func(pp gateresults.PlanProof) bool { return pp.Result == "" })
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
	for i, pp := range store {
		idxs[i], ids[i] = pp.Idx, storedProof(pp).ID
	}
	if err := r.store.StorePlanProofs(ctx, plan.ID, idxs); err != nil {
		return false, err
	}
	r.timeline.RecordEvent(ctx, plan.ID, kernel.EventProofsStored, map[string]any{"prover": t.ID, "commit": t.SHA, "stored": ids})
	return owes, nil
}

// proverPass is the pass over the open plans whose cards are filed
// (PlansOwedProofs), the one place that finishes a plan's proofs. For each
// plan that owes no proof, or whose prover ended, it judges the stored
// proofs that carry no judgment yet, unless a run of its prover is due or
// under way, which judges them itself (RunFiledProofs), so a judgment the
// prover's activity lost, by its deadline, a provider refusal or an answer the ladder
// refused, runs here (judgeProofs), and it
// opens the plan's prover for the proofs the plan still owes: the first
// time once its foundation card is done, or at once for a plan without
// one, again once that judgment sent a test back to an ended prover, and
// again after a replan that left a criterion without a proof or a stored
// test with an old label (oldLabels), whose run then needs no session,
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
		if slices.ContainsFunc(s.rows, unjudgedProof) && (!open || kernel.Final(prover.Status) && !again || strings.HasPrefix(prover.Status, "waiting") && s.stored >= s.wanted) {
			sent, err := r.judgeProofs(ctx, plan)
			if err != nil {
				log.Printf("prover pass: plan %s: the judgment of its proofs: %v", id, err)
			}
			again = again || sent && open && kernel.Final(prover.Status)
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
		branch, err := workBranch(ctx, r.store, id)
		if err != nil {
			log.Printf("prover pass: plan %s: %v", id, err)
			continue
		}
		head, err := r.forgejo.BranchHeadSHA(ctx, repo.Owner, repo.Name, branch)
		if err != nil {
			log.Printf("prover pass: plan %s: %s's head: %v", id, branch, err)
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
// (proverOwedSilent), once for each revision (ranOwed), and once more for
// each send-back of a test it still owes (sentSince), as the answer on a
// plan's ask makes. Else it ended for good while the plan owes what it
// owes: the criteria gate reads it so.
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
	return !ranOwed(tl, prover, s.revision) || slices.ContainsFunc(s.rows, gateresults.PlanProof.InRepair) && sentSince(tl, prover), nil
}

// sentSince says plan timeline tl sent a test back to the prover
// (proofs_sent_back) after prover's last run again (prover_again).
func sentSince(tl []byte, prover kernel.Task) bool {
	lines := bytes.Split(tl, []byte("\n"))
	for _, line := range slices.Backward(lines) {
		var m map[string]any
		switch {
		case json.Unmarshal(line, &m) != nil:
		case m["step"] == alerts.StepEvent && m["event"] == kernel.EventProofsSentBack:
			return true
		case m["step"] == "prover_again" && m["prover"] == prover.ID:
			return false
		}
	}
	return false
}

// unjudgedProof says proof pp is stored with no judgment of the review
// model, or, a test that passed at main, with no answer of what it
// asserts: a row judged before that question had its field is judged
// again.
func unjudgedProof(pp gateresults.PlanProof) bool {
	return pp.State == gateresults.ProofStored && (pp.Judgment == "" || pp.PassedAtMain() && pp.Asserts == "")
}

// proverAgain says plan state s needs its ended prover again: a proof it
// owes has no stored row, or a stored test has an old label, and the
// prover's last run was for an earlier revision, so a replan that added or
// changed a criterion gets its tests, one that keeps a labelled test gets
// it run again, and nothing else opens a second run.
func proverAgain(prover kernel.Task, s proofState) bool {
	return (s.stored < s.wanted || s.old > 0) && prover.PlanRevision < s.revision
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
// it has one, is merged or done.
func (r *proofs) proverDue(ctx context.Context, plan kernel.Task) (bool, error) {
	if plan.Status == "closed" {
		return false, nil
	}
	s, err := r.planProofState(ctx, plan.ID)
	if err != nil || s.wanted == 0 {
		return false, err
	}
	card, named, err := r.foundationCard(ctx, plan.ID, s.plan)
	return !named || card.Status == "merged" || card.Status == "done", err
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
	old            int // the stored tests with an old label (oldLabels)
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
	_, old, err := r.oldLabels(ctx, id, s.plan, s.rows, s.revision)
	s.old = len(old)
	return s, err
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
