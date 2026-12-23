package factoryd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path"
	"reflect"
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
// prover task, a report task of the plan at main's head. Its session
// writes one test per criterion of kind test, judgement and human and per
// okayed hold-out and files the set through file_proofs, which checks the
// set's shape and stores it: the filing is the session's answer, and the
// session ends. Once the session has ended, the prover's run runs each
// test at main in one runner pod (RunFiledProofs): a test of kind test
// must fail there, and one that passes proves nothing. A run that does
// not fit goes back to the prover's next session with its output, and the
// last run stores it flagged, so it opens at the gate without a blind
// try. The code lives in plan_proofs, the prover's sandbox and the
// runner's memory alone.

// maxRuns bounds the runs at main of a prover's filings for one plan
// revision: the last stores every test with its result.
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

// ProofsFiled is a filing's answer: its number and every finding that
// refused it.
type ProofsFiled struct {
	Filing   int      `json:"filing"`
	Findings []string `json:"findings"`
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

func checkProofs(due []proofDue, proofs []FiledProof) []proofFinding {
	var out []proofFinding
	owed := map[string]proofDue{}
	for _, d := range due {
		if _, ok := owed[d.id]; !ok {
			owed[d.id] = d
		}
	}
	quote := func(s string) string { return strconv.Quote(textutil.Truncate(s, 200)) }
	shares := holdoutWords(due, proofs)
	filed := map[string]bool{}
	paths := map[string]proofDue{}
	for _, e := range proofs {
		d, ok := owed[e.Criterion]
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
		case taken:
			f := proofFinding{text: fmt.Sprintf("file_proofs: %s: path %s is %s's too", d.id, quote(e.Path), other.id)}
			f.logged = f.text
			if masked {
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
	}
	for _, d := range due {
		if !filed[d.id] {
			filed[d.id] = true
			out = append(out, proofFinding{"file_proofs: no proof for " + d.id, "file_proofs: no proof for " + d.logged()})
		}
	}
	return out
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
// running prover of a plan, its shape checked against the proofs it owes.
// A filing of the right shape is the plan's rows in state filed, each
// with its test's code and no result yet, which the next one replaces: it
// is the session's answer, and it runs at main once the session has ended
// (RunFiledProofs). Each call, stored or refused, is a proofs_filed event
// on the plan, and a refusal costs the prover nothing but the call.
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
	calls, _, _, err := r.filings(ctx, t, revision)
	if err != nil {
		return ProofsFiled{}, err
	}
	due := proofsDue(p, rows)
	res := ProofsFiled{Filing: calls + 1}
	found := checkProofs(due, proofs)
	if len(found) == 0 {
		if err := r.store.FilePlanProofs(ctx, t.Parent, filedRows(p, revision, due, proofs)); err != nil {
			return ProofsFiled{}, err
		}
	}
	r.timeline.RecordEvent(ctx, t.Parent, kernel.EventProofsFiled, filingDetail(t.ID, res.Filing, due, proofs, nil, found))
	for _, f := range found {
		res.Findings = append(res.Findings, f.text)
	}
	return res, nil
}

// RunFiledProofs runs prover taskID's filing at main once its session has
// ended: the plan's rows filed for every proof it owes (filedSet), in one
// runner pod of the prover's own sandbox (runAtMain), on the room the
// workflow's wait step held (roomWaited), as a session's pod takes it
// (roomFor). A run that ran no test counts nothing and answers NotStarted. Else each test's run decides
// on it (judgeAtMain), the rows keep their results, and the run counts, a
// proofs_filed event with its number. A filing whose results fit, and the
// last run's (maxRuns), which flags each misfit, is stored and judged by
// the review model; any other clears the prover's summary and answers
// Again, so the prover's next session reads the findings (proverBrief). A
// retry reads the results the rows hold. A plan that ended, or one with no
// filing, runs nothing.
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
	due := proofsDue(p, rows)
	filed, waits := filedSet(due, rows)
	if filed == nil {
		return activityio.FiledRun{}, nil
	}
	at := textutil.ShortSHA(t.SHA)
	if waits {
		_, filing, runs, err := r.filings(ctx, t, revision)
		if err != nil {
			return activityio.FiledRun{}, err
		}
		ran, notRun, err := r.runAtMain(ctx, t, repo, due, filed)
		if err != nil {
			return activityio.FiledRun{}, err
		}
		if notRun != "" {
			r.record(ctx, t.ID, "proofs_not_run", map[string]any{"commit": t.SHA, "why": notRun})
			return activityio.FiledRun{NotStarted: notRun}, nil
		}
		found := judgeAtMain(due, filed, ran, at, runs+1 >= maxRuns)
		if err := r.store.FilePlanProofs(ctx, plan.ID, filed); err != nil {
			return activityio.FiledRun{}, err
		}
		detail := filingDetail(t.ID, filing, due, proofsOf(due, filed), filed, found)
		detail["run"], detail["revision"] = runs+1, revision
		r.timeline.RecordEvent(ctx, plan.ID, kernel.EventProofsFiled, detail)
	}
	if len(ranFindings(due, filed, at)) > 0 {
		return activityio.FiledRun{Again: true}, r.store.SetAgentSummary(ctx, t.ID, "")
	}
	if err := r.storeProofs(ctx, t, plan); err != nil {
		return activityio.FiledRun{}, err
	}
	return activityio.FiledRun{}, r.judgeProofs(ctx, plan)
}

// filedSet is the filing among rows of the proofs due, in due order: the
// row filed for each, nil unless every one has one. waits says none of
// them has run at main yet.
func filedSet(due []proofDue, rows []gateresults.PlanProof) (filed []gateresults.PlanProof, waits bool) {
	waits = true
	for _, d := range due {
		i := slices.IndexFunc(rows, func(pp gateresults.PlanProof) bool {
			if pp.State != gateresults.ProofFiled {
				return false
			}
			if d.holdout > 0 {
				return pp.Origin == gateresults.ProofOriginHoldout && pp.Idx == d.holdout
			}
			return pp.Origin == gateresults.ProofOriginCriterion && pp.Criterion == d.id
		})
		if i < 0 {
			return nil, false
		}
		filed = append(filed, rows[i])
		waits = waits && rows[i].Result == ""
	}
	return filed, waits && len(filed) > 0
}

// ranFindings are the findings of filed's run at main at commit at, read
// from its rows' results: none for a run that fit, or for the last run,
// whose misfits carry their flag.
func ranFindings(due []proofDue, filed []gateresults.PlanProof, at string) []proofFinding {
	ran := make([]atMain, len(filed))
	for i, pp := range filed {
		ran[i] = atMain{pp.Result, pp.Output}
	}
	last := slices.ContainsFunc(filed, func(pp gateresults.PlanProof) bool { return pp.Flag != "" })
	return judgeAtMain(due, slices.Clone(filed), ran, at, last)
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
// ran at commit at and answers the findings. The last run finds nothing:
// it stores every row, flagged when its run does not fit its kind
// (atMain.fits). Before it, a test of kind test that passed proves
// nothing, and any other run that does not fit is unclear: it goes back
// to the prover with its output. A finding on the timeline names the proof
// and its result alone, a hold-out by its entry id.
func judgeAtMain(due []proofDue, filed []gateresults.PlanProof, ran []atMain, at string, last bool) []proofFinding {
	var out []proofFinding
	for i, d := range due {
		pp, a := &filed[i], ran[i]
		pp.Result, pp.Output = a.result, a.output
		switch {
		case a.fits(d.kind):
		case last:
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

// filings reads prover t's proofs_filed events: calls, its file_proofs
// calls; stored, the number of its last call whose filing was stored, 0
// for none; runs, the runs at main of its filings for plan revision.
func (r *proofs) filings(ctx context.Context, t kernel.Task, revision int) (calls, stored, runs int, err error) {
	events, err := r.store.TaskEvents(ctx, t.Parent, proverEvents)
	if err != nil {
		return 0, 0, 0, err
	}
	for _, e := range events {
		if e.Kind != kernel.EventProofsFiled || e.Detail["prover"] != t.ID {
			continue
		}
		if _, ran := e.Detail["run"]; ran {
			if detailNumber(e.Detail["revision"]) == revision {
				runs++
			}
			continue
		}
		calls++
		if refusals := reflect.ValueOf(e.Detail["refusals"]); refusals.Kind() == reflect.Slice && refusals.Len() == 0 {
			stored = max(stored, detailNumber(e.Detail["filing"]))
		}
	}
	return calls, stored, runs, nil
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
// model's: how many proofs its last stored filing holds and that filing's
// number, that it filed none, or that its plan ended.
func (r *proofs) proverSummary(ctx context.Context, t kernel.Task) (string, error) {
	if ended, err := r.planEnded(ctx, t.Parent); err != nil || ended != "" {
		if ended != "" {
			return ended + ": no proof of it is stored", nil
		}
		return "", err
	}
	rows, err := r.store.PlanProofs(ctx, t.Parent)
	if err != nil {
		return "", err
	}
	n := 0
	for _, pp := range rows {
		if pp.State == gateresults.ProofFiled {
			n++
		}
	}
	if n == 0 {
		return "the prover filed no proofs", nil
	}
	_, stored, _, err := r.filings(ctx, t, 0)
	if err != nil {
		return "", err
	}
	summary := "filed " + textutil.Plural(n, "proof", "proofs")
	if stored > 0 {
		summary += fmt.Sprintf(", filing %d", stored)
	}
	return summary, nil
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

// filingDue says plan id holds a filing of every proof it owes (filedSet)
// that the prover's run is to run at main or to store (RunFiledProofs):
// it has not run yet, or its run found nothing, as a filing that ran in
// its session before the run moved after it did.
func (r *proofs) filingDue(ctx context.Context, id string) (bool, error) {
	s, err := r.planProofState(ctx, id)
	if err != nil {
		return false, err
	}
	return dueFiling(proofsDue(s.plan, s.rows), s.rows), nil
}

// dueFiling is filingDue on a plan's due proofs and rows.
func dueFiling(due []proofDue, rows []gateresults.PlanProof) bool {
	filed, waits := filedSet(due, rows)
	return filed != nil && (waits || len(ranFindings(due, filed, "")) == 0)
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
	if dueFiling(proofsDue(s.plan, s.rows), s.rows) {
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

// filedRows are an accepted filing's rows in due order: a criterion's
// with its claim, inputs and expected numbers in revision, a hold-out's by
// its idx; every path cleaned.
func filedRows(p plans.Plan, revision int, due []proofDue, proofs []FiledProof) []gateresults.PlanProof {
	byID := map[string]FiledProof{}
	for _, e := range proofs {
		byID[e.Criterion] = e
	}
	out := make([]gateresults.PlanProof, 0, len(due))
	for _, d := range due {
		e := byID[d.id]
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
// A stored filing is the prover's answer, and its session ends before
// the tool's answer reaches it (endFiled).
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
		if err == nil && len(res.Findings) == 0 {
			r.endFiled(req.Context(), in.TaskID, fmt.Sprintf("file_proofs stored filing %d for its run at main", res.Filing))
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

// ProverGuide is the prover's brief: the spec, one line per proof the
// filing owes (proofsDue: a criterion no card carries, and each extra
// promise), and the foundation's contracts when the plan has a foundation
// card. A judgement's prompt stays out: the model that judges the artifact
// reads it, not the test's writer.
func ProverGuide(p plans.Plan, holdouts []gateresults.PlanProof, foundation *plans.PlanCard) string {
	var b strings.Builder
	if spec := specBlock(p); spec != "" {
		b.WriteString(spec + "\n\n")
	}
	b.WriteString("The criteria and extra promises to prove:\n")
	for _, d := range proofsDue(p, holdouts) {
		if d.holdout > 0 {
			h := holdouts[slices.IndexFunc(holdouts, func(h gateresults.PlanProof) bool { return h.Idx == d.holdout })]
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

// proverBrief is plan's prover guide: its filed plan, its okayed and filed
// hold-outs and its first foundation card. When the last run at main of
// prover's filing did not fit (ranFindings), the guide opens with its
// findings, and files are the filing's tests, which the session's clone
// gets back at their paths.
func (r *proofs) proverBrief(ctx context.Context, plan, prover kernel.Task) (guide string, files []harness.ProofFile, err error) {
	p, revision, err := planOfStore(ctx, r.store, plan.ID, plan.ID)
	if err != nil {
		return "", nil, err
	}
	rows, err := r.store.PlanProofs(ctx, plan.ID)
	if err != nil {
		return "", nil, err
	}
	var holdouts []gateresults.PlanProof
	for _, pp := range rows {
		if pp.Origin == gateresults.ProofOriginHoldout && (pp.State == gateresults.ProofOkayed || pp.State == gateresults.ProofFiled) {
			holdouts = append(holdouts, pp)
		}
	}
	var foundation *plans.PlanCard
	if i := slices.IndexFunc(p.Cards, func(c plans.PlanCard) bool { return c.Role == kernel.RoleFoundation }); i >= 0 {
		foundation = &p.Cards[i]
	}
	guide = ProverGuide(p, holdouts, foundation)
	due := proofsDue(p, rows)
	filed, waits := filedSet(due, rows)
	if filed == nil || waits {
		return guide, nil, nil
	}
	at := textutil.ShortSHA(prover.SHA)
	found := ranFindings(due, filed, at)
	if len(found) == 0 {
		return guide, nil, nil
	}
	_, _, runs, err := r.filings(ctx, prover, revision)
	if err != nil {
		return "", nil, err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Run %d of %d of your filing at main %s gave results their kinds do not allow:\n", runs, maxRuns, at)
	for _, f := range found {
		b.WriteString("- " + f.text + "\n")
	}
	paths := make([]string, len(filed))
	for i, pp := range filed {
		paths[i] = pp.Path
		files = append(files, harness.ProofFile{Path: pp.Path, Content: pp.Code})
	}
	fmt.Fprintf(&b, "Your filed tests are back in your clone at their paths: %s. Correct each test a finding names, then file the whole set again.", textutil.AndList(paths))
	if runs+1 >= maxRuns {
		b.WriteString(" The next run is the last: it stores every test with its result, and flags each whose result its kind does not allow.")
	}
	return b.String() + "\n\n" + guide, files, nil
}

// storeProofs stores prover t's filing once its run at main stands, once
// per plan: plan's filed rows, each with its run at main, move to stored. The rows
// say whether the store ran: a plan with stored rows and none filed stores
// nothing again, whether or not its event landed. Else a plan closed
// meanwhile stores nothing, its line on the prover's timeline saying so,
// and no row filed stores nothing.
func (r *proofs) storeProofs(ctx context.Context, t kernel.Task, plan kernel.Task) error {
	rows, err := r.store.PlanProofs(ctx, plan.ID)
	if err != nil {
		return err
	}
	var filed []gateresults.PlanProof
	stored := false
	for _, pp := range rows {
		switch pp.State {
		case gateresults.ProofFiled:
			filed = append(filed, pp)
		case gateresults.ProofStored, gateresults.ProofOpened:
			stored = true
		}
	}
	if len(filed) == 0 && stored {
		return nil
	}
	if ended, err := r.planEnded(ctx, plan.ID); err != nil || ended != "" {
		if ended != "" {
			r.record(ctx, t.ID, "proofs_not_stored", map[string]any{"reason": ended})
		}
		return err
	}
	if len(filed) == 0 {
		return nil
	}
	if err := r.store.StorePlanProofs(ctx, plan.ID); err != nil {
		return err
	}
	ids := make([]string, len(filed))
	flagged := []map[string]any{}
	for i, pp := range filed {
		ids[i] = storedProof(pp).ID
		if pp.Flag != "" {
			flagged = append(flagged, map[string]any{"criterion": ids[i], "flag": pp.Flag})
		}
	}
	r.timeline.RecordEvent(ctx, plan.ID, kernel.EventProofsStored, map[string]any{"prover": t.ID, "commit": t.SHA, "stored": ids, "flagged": flagged})
	return nil
}

// proverPass is the pass over the open plans whose cards are filed
// (PlansOwedProofs), the one place that finishes a plan's proofs. For each
// plan it judges the stored proofs that carry no judgment yet, so a
// judgment the prover's activity lost, by its deadline, a provider
// refusal or an answer the ladder refused, runs here (judgeProofs), and it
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
		if slices.ContainsFunc(s.rows, unjudgedProof) {
			if err := r.judgeProofs(ctx, plan); err != nil {
				log.Printf("prover pass: plan %s: the judgment of its proofs: %v", id, err)
			}
		}
		prover, open, err := r.store.ReportOf(ctx, id, kernel.SourceProver)
		owed := false
		switch {
		case err != nil:
			log.Printf("prover pass: plan %s: its prover: %v", id, err)
			continue
		case open && !kernel.Final(prover.Status):
			continue // its prover runs
		case open && !proverAgain(prover, s):
			// while the plan owes proofs its prover runs or asks: an ended
			// one with no open case runs again, once for its revision, and
			// its run's own opening asks once its money cannot pay a session
			asks, err := r.store.OpenCasesOf(ctx, prover.ID)
			if err != nil {
				log.Printf("prover pass: plan %s: the cases of its prover: %v", id, err)
				continue
			}
			if !proverOwedSilent(prover, s, len(asks) > 0) {
				continue
			}
			tl, err := r.timeline.Objects.Get(ctx, "sessions/"+id+"/timeline.jsonl")
			if err != nil {
				log.Printf("prover pass: plan %s: its timeline: %v", id, err)
				continue
			}
			if ranOwed(tl, prover, s.revision) {
				continue // the plan's proofs_missing flag asks
			}
			owed = true
		}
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
	for _, d := range due {
		if slices.ContainsFunc(rows, func(pp gateresults.PlanProof) bool {
			of := pp.Origin == gateresults.ProofOriginCriterion && pp.Criterion == d.id
			if d.holdout > 0 {
				of = pp.Origin == gateresults.ProofOriginHoldout && pp.Idx == d.holdout
			}
			return of && (pp.State == gateresults.ProofStored || pp.State == gateresults.ProofOpened)
		}) {
			stored++
		}
	}
	return stored, len(due)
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
