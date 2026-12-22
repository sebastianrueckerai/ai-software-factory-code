package upkeep

import (
	"cmp"
	"context"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/messenger"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// routineLate is how long after its due a cron run may begin before it
// counts as missed: the factory was down at its time.
const routineLate = 10 * time.Minute

// RoutineRun is a routine's one activity (roadmap 267). It begins the
// run, applies a pending Skip once, the missed rule and the hold rule,
// files what the routine's kind asks for and records the outcome, whose
// event pokes the inbox by tell. A run that began earlier and has its
// outcome returns it. One an attempt left without its outcome goes on, so
// a retry files what that attempt did not.
func (r *Jobs) RoutineRun(ctx context.Context, in activityio.RoutineRunInput) (RoutineRunResult, error) {
	v := r.Policy()
	rt, ok := v.Routine(in.Project, in.Routine)
	if !ok {
		return RoutineRunResult{Outcome: "gone", Note: "the routine is no longer in the configuration"}, nil
	}
	loc, err := v.Document.Location()
	if err != nil {
		return RoutineRunResult{}, err
	}
	// policy.yaml's routines (project "") are passes over every project:
	// they file on no project and poke nobody
	var p kernel.Project
	if in.Project != "" {
		if p, ok, err = r.Routines.Project(ctx, in.Project); err != nil || !ok {
			return RoutineRunResult{}, cmp.Or(err, fmt.Errorf("routine %s/%s: no project %s in the store", in.Project, in.Routine, in.Project))
		}
	}
	// a Run now leaves a pending Skip once to the run it was set for
	run, began, err := r.Routines.BeginRoutineRun(ctx, kernel.RoutineRun{Project: in.Project, Routine: in.Routine, Due: in.Due, Trigger: in.Trigger},
		in.Trigger != TriggerRunNow && in.Trigger != TriggerScan)
	if err != nil {
		return RoutineRunResult{}, err
	}
	if !began && (!run.Ended.IsZero() || run.TaskID != "") {
		res := RoutineRunResult{Outcome: run.Outcome, Note: run.Note, TaskID: run.TaskID, Issue: run.Issue}
		if run.Ended.IsZero() && rt.Updates() {
			if res.Bump, err = r.bumpRunOf(ctx, rt, run, loc); err == nil && res.Bump != nil {
				err = r.loopHandover(ctx, in.Project, in.Routine, run.Run)
			}
		}
		return res, err
	}
	tell := rt.TellRule() == policy.TellInbox
	// end and filed record the outcome; poke is the inbox's words, "" for
	// none
	end := func(outcome, note, poke string) (RoutineRunResult, error) {
		if err := r.Routines.EndRoutineRun(ctx, in.Project, in.Routine, run.Run, outcome, note, "", 0, 0); err != nil {
			return RoutineRunResult{}, err
		}
		r.routineRan(ctx, p.Repository, in, rt.Words(), run.Run, outcome, note, "", 0, poke)
		return RoutineRunResult{Outcome: outcome, Note: note}, nil
	}
	filed := func(taskID string, issue int64, note, poke string) (RoutineRunResult, error) {
		if err := r.Routines.RoutineRunFiled(ctx, in.Project, in.Routine, run.Run, taskID, issue, note); err != nil {
			return RoutineRunResult{}, err
		}
		r.routineRan(ctx, p.Repository, in, rt.Words(), run.Run, "filed", note, taskID, issue, poke)
		return RoutineRunResult{Outcome: "filed", Note: note, TaskID: taskID, Issue: issue}, nil
	}

	if run.Outcome == "skipped" {
		return end("skipped", run.Note, "")
	}
	if in.Trigger == "cron" && rt.MissedRule() == policy.MissedSkip && run.Started.Sub(in.Due) > routineLate {
		return end("skipped", "missed: the factory was down at "+in.Due.In(loc).Format("Mon 15:04"), "")
	}
	// fold is a pull-request routine's, whose pass folds into its own open
	// pull request: a run in flight holds a later one
	if open, card, ok, err := r.Routines.OpenRoutineRun(ctx, in.Project, in.Routine, run.Run); err != nil {
		return RoutineRunResult{}, err
	} else if ok && rt.WhileOpenRule() == policy.WhileOpenHold {
		note := fmt.Sprintf("held: %s is still open", cases.ShownName(card))
		if kernel.Final(card.Status) {
			note = fmt.Sprintf("held: run %d still tries the units of %s alone", open.Run, cases.ShownName(card))
		}
		return end("held", note, "")
	}

	brief, _ := v.Brief(rt.Brief)
	rr := &routineRun{in: in, p: p, rt: rt, v: v, run: run, loc: loc, brief: strings.TrimSpace(brief),
		provenance: RoutineProvenanceLine(rt.Name, run.Run), tell: tell, end: end, filed: filed}
	files := rt.Files
	if files == policy.FilesHuman || files == policy.FilesAgent {
		st, err := r.Routines.RoutineState(ctx, in.Project, in.Routine)
		if err != nil {
			return RoutineRunResult{}, err
		}
		files = filesInForce(rt, st)
	}
	pass := r.passOf(files, rt.Pass)
	res, err := pass(ctx, rr)
	if res.Bump != nil {
		// the update pass filed its bump: the bump's loop goes on with the run
		err = r.loopHandover(ctx, in.Project, in.Routine, run.Run)
	}
	return res, err
}

// routineRun is a routine's run once it is open, with what every pass
// reads. end and filed record the outcome: the run's row, its event and
// the inbox's words.
type routineRun struct {
	in         activityio.RoutineRunInput
	p          kernel.Project
	rt         policy.Routine
	v          policy.Version
	run        kernel.RoutineRun
	loc        *time.Location
	brief      string
	provenance string
	tell       bool
	end        func(outcome, note, poke string) (RoutineRunResult, error)
	filed      func(taskID string, issue int64, note, poke string) (RoutineRunResult, error)
}

// told is the pass's words for the inbox, "" when the routine tells none.
func (rr *routineRun) told(text string) string {
	if !rr.tell {
		return ""
	}
	return text
}

// routinePass is one way a routine's run ends: it files what the
// routine's kind and pass ask for and answers the run's result.
type routinePass func(ctx context.Context, rr *routineRun) (RoutineRunResult, error)

// passKey names a pass by what the routine files and by its pass. A pass
// "" is what a kind files when its pass is none of the kind's own.
type passKey struct{ files, pass string }

// passOf is the pass of a run: the kind's pass by name, else what the kind
// files by default. What files no card and names no known kind is a
// report.
func (r *Jobs) passOf(files, pass string) routinePass {
	passes := r.passes()
	if p, ok := passes[passKey{files, pass}]; ok {
		return p
	}
	if p, ok := passes[passKey{files, ""}]; ok {
		return p
	}
	return passes[passKey{policy.FilesReport, ""}]
}

// passes are the routine passes by what a routine files and the pass it
// names: a kind's default pass has no name, and the report is the default
// of every kind passOf finds no pass for. The follow, the update, the
// scan and the code review answer the run's result; an update that filed
// its bump answers it with the bump, and the run hands the bump to its loop.
func (r *Jobs) passes() map[passKey]routinePass {
	return map[passKey]routinePass{
		{policy.FilesHuman, ""}:                      r.fileHumanCard,
		{policy.FilesAgent, ""}:                      r.fileAgentCard,
		{policy.FilesPullRequest, ""}:                r.templateRoutine,
		{policy.FilesPullRequest, policy.PassFollow}: r.followRoutine,
		{policy.FilesPullRequest, policy.PassUpdate}: r.updateRoutine,
		{policy.FilesReport, ""}:                     r.reportBrief,
		{policy.FilesReport, policy.PassLongWaits}:   r.reportLongWaits,
		{policy.FilesReport, policy.PassAgentdoc}:    r.reportAgentdoc,
		{policy.FilesReport, policy.PassScan}:        r.scanRoutine,
		{policy.FilesReport, policy.PassCodeReview}:  r.codeReviewRoutine,
	}
}

func (r *Jobs) fileHumanCard(ctx context.Context, rr *routineRun) (RoutineRunResult, error) {
	t, issue, err := r.humanCard(ctx, rr, factoryd.RoutineQuestion(rr.rt, rr.brief, rr.provenance, rr.p.Agents != policy.AgentsNone))
	if err != nil {
		return RoutineRunResult{}, err
	}
	// the card's question_asked row pokes the inbox under the routine's
	// decider line, tell quiet or not
	return rr.filed(t.ID, issue, "", "")
}

// humanCard files q as a human card of the routine's run.
func (r *Jobs) humanCard(ctx context.Context, rr *routineRun, q cases.HumanQuestion) (kernel.Task, int64, error) {
	return factoryd.FileHumanTask(ctx, r.Store, r.Forgejo, r.Timeline, rr.p.Repo(), q, []string{"routine"}, kernel.Task{ID: kernel.NewTaskID(), Kind: "human",
		RiskClass: "standard", Source: kernel.SourceRoutine, Author: r.Forgejo.BotUser}, messenger.RoutineDecider(rr.in.Routine, rr.run.Run, rr.rt.Words()))
}

func (r *Jobs) fileAgentCard(ctx context.Context, rr *routineRun) (RoutineRunResult, error) {
	t, number, err := r.agentCard(ctx, rr, RoutineCard(rr.rt, rr.brief))
	if err != nil {
		return RoutineRunResult{}, err
	}
	return rr.filed(t.ID, number, "", rr.told(fmt.Sprintf("%s Filed #%d %q.", messenger.NothingForYou, number, rr.rt.Title)))
}

// agentCard files b as an agent card of the routine's run.
func (r *Jobs) agentCard(ctx context.Context, rr *routineRun, b brief.Text) (kernel.Task, int64, error) {
	objective := alerts.IssueObjective(b.Title, b.Body)
	b.Body += "\n\n" + rr.provenance
	t, ref, err := factoryd.FileAgentTask(ctx, r.Store, r.Forgejo, r.Workflows, r.Timeline, rr.p, b, []string{"routine"},
		kernel.Task{ID: kernel.NewTaskID(), RiskClass: "standard", BudgetEUR: rr.v.Document.Budget.ClampBudget(0), Objective: objective, Source: kernel.SourceRoutine})
	return t, ref.Number, err
}

func (r *Jobs) templateRoutine(ctx context.Context, rr *routineRun) (RoutineRunResult, error) {
	cards, err := r.TemplatePass(ctx)
	if err != nil {
		return RoutineRunResult{}, err
	}
	if cards == 0 {
		return rr.end("no change", "", "")
	}
	note := fmt.Sprintf("%d cards", cards)
	if cards == 1 {
		note = "1 card"
	}
	return rr.end("filed", note, rr.told(messenger.NothingForYou+" "+rr.rt.Title+": "+note+"."))
}

func (r *Jobs) reportBrief(ctx context.Context, rr *routineRun) (RoutineRunResult, error) {
	return rr.end("reported", "", rr.told(strings.TrimSpace(rr.rt.Title+"\n\n"+rr.brief)))
}

func (r *Jobs) reportLongWaits(ctx context.Context, rr *routineRun) (RoutineRunResult, error) {
	list, note, err := r.longWaits(ctx, rr.p, rr.in, rr.run, rr.loc)
	if err != nil {
		return RoutineRunResult{}, err
	}
	if list == "" {
		return rr.end("no change", note, "")
	}
	return rr.end("reported", "", rr.told(strings.TrimSpace(rr.rt.Title+"\n\n"+list)))
}

func (r *Jobs) reportAgentdoc(ctx context.Context, rr *routineRun) (RoutineRunResult, error) {
	files, commit, err := r.agentdocPass(ctx, rr.p, rr.rt, rr.v)
	if err != nil {
		return RoutineRunResult{}, err
	}
	if files == 0 {
		return rr.end("no change", "the map and the card flow are current", "")
	}
	did := fmt.Sprintf("%s, commit %s", textutil.Plural(files, "file", "files"), textutil.ShortSHA(commit))
	return rr.end("reported", "regenerated "+did, rr.told(fmt.Sprintf("%s Regenerated the agent context map and the card flow: %s.", messenger.NothingForYou, did)))
}

// agentdocPass is a run of routine rt, a report routine of pass agentdoc,
// on project p under v: agentdoc in its pod over the code factoryd was
// built from, the project's document repository and v's configuration
// tree, then one commit of what the regeneration moved onto the document
// repository's default branch, as the docs writer. It returns the count of
// files the commit moved and its sha, 0 when the map and the card flow are
// current.
func (r *Jobs) agentdocPass(ctx context.Context, p kernel.Project, rt policy.Routine, v policy.Version) (int, string, error) {
	switch {
	case r.Upstream == nil || r.Config == nil:
		return 0, "", activityio.TerminalError("routine %s: the agentdoc pass runs in the upstream pod over the configuration tree, and this factoryd has neither", rt.Name)
	case r.DocsToken == "":
		return 0, "", activityio.TerminalError("routine %s: the agentdoc pass commits as the docs writer, and this factoryd has no FORGEJO_DOCS_TOKEN", rt.Name)
	}
	docs, err := factoryd.DocsOf(v.Tree, p.Repository)
	if err == nil && docs == (kernel.Repo{}) {
		err = fmt.Errorf("project %s names no document repository to commit into: set chat.doc_repo", p.Name)
	}
	if err != nil {
		return 0, "", activityio.TerminalError("routine %s: %v", rt.Name, err)
	}
	tree, err := r.Config.Files(ctx, v.Commit)
	if err != nil {
		return 0, "", fmt.Errorf("the configuration tree at %s: %w", v.Commit, err)
	}
	res, err := r.Upstream.Agentdoc(ctx, p.Repo(), docs, r.repoURL, tree)
	if err != nil || len(res.Files)+len(res.Gone) == 0 {
		return 0, "", err
	}
	f := r.Forgejo.As("", r.DocsToken)
	branch, err := f.RepoDefaultBranch(ctx, docs.Owner, docs.Name)
	if err != nil {
		return 0, "", err
	}
	files := map[string][]byte{}
	for path, text := range res.Files {
		files[path] = []byte(text)
	}
	// against the branch's head: a file it holds already is no change
	changes, err := f.FileChanges(ctx, docs, branch, files, res.Gone)
	if err != nil || len(changes) == 0 {
		return 0, "", err
	}
	commit, err := f.CommitFiles(ctx, docs.Owner, docs.Name, branch, "", forge.Attribution{Role: "routine"},
		"agents: the map and the card flow regenerate at code "+textutil.ShortSHA(r.Upstream.Commit), changes)
	if err != nil {
		return 0, "", fmt.Errorf("commit the regeneration into %s: %w", docs, err)
	}
	return len(changes), commit, nil
}

// longWait is how long a case waits at a human before the daily list
// names it.
const longWait = 24 * time.Hour

// longWaits is the list of the project's cards whose case has been at a
// human for more than longWait when run began, the oldest wait first, one
// line each. The list is "" with the note saying why when none waits that
// long or the routine reported already on run's day.
func (r *Jobs) longWaits(ctx context.Context, p kernel.Project, in activityio.RoutineRunInput, run kernel.RoutineRun, loc *time.Location) (list, note string, err error) {
	runs, err := r.Routines.RoutineRuns(ctx, in.Project, in.Routine, 10)
	if err != nil {
		return "", "", err
	}
	day := func(t time.Time) string { return t.In(loc).Format(time.DateOnly) }
	for _, o := range runs {
		if o.Run != run.Run && o.Outcome == "reported" && day(o.Started) == day(run.Started) {
			return "", "listed already today", nil
		}
	}
	inRepo, err := r.Store.OpenCasesIn(ctx, p.Repository)
	if err != nil {
		return "", "", err
	}
	type wait struct {
		since time.Time
		line  string
	}
	var waits []wait
	for _, c := range inRepo {
		if c.Status != cases.CaseAtHuman {
			continue
		}
		steps, err := r.Store.CaseSteps(ctx, c.ID)
		if err != nil {
			return "", "", err
		}
		var since time.Time
		for _, st := range steps {
			if st.Rung == 3 && (since.IsZero() || st.StartedAt.Before(since)) {
				since = st.StartedAt
			}
		}
		since = cmp.Or(since, c.OpenedAt)
		if !since.Before(run.Started.Add(-longWait)) {
			continue
		}
		t, _, err := r.Store.Task(ctx, c.TaskID)
		if err != nil {
			return "", "", err
		}
		waits = append(waits, wait{since, fmt.Sprintf("- %s %q · %s · since %s · waits for: %s", cases.CardIssueOrID(kernel.Event{TaskID: c.TaskID}, t), brief.CardTitle(t), in.Project,
			since.In(loc).Format("Mon 2 Jan 15:04"), textutil.Truncate(strings.Join(strings.Fields(c.Problem), " "), 160))})
	}
	slices.SortFunc(waits, func(a, b wait) int { return a.since.Compare(b.since) })
	lines := make([]string, len(waits))
	for i, w := range waits {
		lines[i] = w.line
	}
	return strings.Join(lines, "\n"), "no card has waited on a human for more than a day", nil
}

// RoutineProvenanceLine is the line that ends the body of the card run
// of routine name files.
func RoutineProvenanceLine(name string, run int) string {
	return fmt.Sprintf("%s%s · run %d", RoutineProvenance, name, run)
}

// RoutineCard is the brief of the agent card routine rt files with
// brief: the routine's brief (RoutineBrief), and as its text the
// brief.
func RoutineCard(rt policy.Routine, brief string) brief.Text {
	b := factoryd.RoutineBrief(rt)
	b.Body = strings.TrimSpace(brief)
	return b
}

// RoutineProvenance starts the line that ends the body of a routine's
// card: "filed by the factory · routine weekly-bump · run 15".
const RoutineProvenance = "filed by the factory · routine "

// filesInForce is the side routine rt's next run files on: its files,
// unless the live toggle set a side for a routine it toggles.
func filesInForce(rt policy.Routine, st RoutineState) string {
	switch {
	case st.NeedsMe == nil, !rt.Toggles():
		return rt.Files
	case *st.NeedsMe:
		return policy.FilesHuman
	default:
		return policy.FilesAgent
	}
}

// RoutineRunFailed records run in, whose activity or bump loop failed for
// good, as failed with note, the error's words, and files its failure card
// (failureCard): the run begins first when the failure came before it did,
// leaving a pending Skip once to the next run. A run that ended, or filed a
// routine card, which ends it, stays as it is; one that took its outcome
// when it began, a skip, ends with it and files no card.
func (r *Jobs) RoutineRunFailed(ctx context.Context, in activityio.RoutineRunInput, note string) error {
	run, _, err := r.Routines.BeginRoutineRun(ctx, kernel.RoutineRun{Project: in.Project, Routine: in.Routine, Due: in.Due, Trigger: in.Trigger}, false)
	if err != nil {
		return err
	}
	if !run.Ended.IsZero() {
		return nil
	}
	// a routine card ends its run; a bump's loop ends its run, and this
	// failure ended the loop
	if run.TaskID != "" {
		if t, ok, err := r.Store.Task(ctx, run.TaskID); err != nil || !ok || t.Source != kernel.SourceBump {
			return err
		}
	}
	outcome := "failed"
	if run.Outcome != "" && run.TaskID == "" {
		outcome, note = run.Outcome, run.Note
	}
	var repository string
	if p, ok, err := r.Routines.Project(ctx, in.Project); err == nil && ok {
		repository = p.Repository
	}
	rt, ok := r.Policy().Routine(in.Project, in.Routine)
	if !ok {
		rt = policy.Routine{Name: in.Routine}
	}
	// the card before the end: a retry after a failed end finds the card
	// standing and files none
	if outcome == "failed" {
		if err := r.failureCard(ctx, in, rt, run.Run, repository, note); err != nil {
			return err
		}
	}
	if err := r.Routines.EndRoutineRun(ctx, in.Project, in.Routine, run.Run, outcome, note, run.TaskID, run.Issue, 0); err != nil {
		return err
	}
	r.routineRan(ctx, repository, in, rt.Words(), run.Run, outcome, note, run.TaskID, run.Issue, "")
	return nil
}

// failureCard files the human card of run n of routine rt, which failed
// with note, on its project's repository, repository, and a routine of
// every project's on the configuration repository; with neither it files
// none. One card stands for the routine: a run that fails while it waits
// files no second.
func (r *Jobs) failureCard(ctx context.Context, in activityio.RoutineRunInput, rt policy.Routine, n int, repository, note string) error {
	repo := r.ConfigRepo
	if repository != "" {
		var err error
		if repo, err = kernel.SplitRepo(repository); err != nil {
			return err
		}
	}
	if repo == (kernel.Repo{}) {
		return nil
	}
	q := RoutineFailedQuestion(rt, n, note)
	if _, standing, err := r.Store.StandingQuestion(ctx, repo.String(), q.Ask); err != nil || standing {
		return err
	}
	_, _, err := factoryd.FileHumanTask(ctx, r.Store, r.Forgejo, r.Timeline, repo, q, []string{"routine"}, kernel.Task{ID: kernel.NewTaskID(), Kind: "human",
		RiskClass: "standard", Source: kernel.SourceRoutine, Author: r.Forgejo.BotUser}, messenger.RoutineDecider(in.Routine, n, rt.Words()))
	return err
}

// RoutineFailedQuestion is the failure card of run n of routine rt, which
// failed with note: its ask is the same for every run of the routine,
// the card's marker.
func RoutineFailedQuestion(rt policy.Routine, n int, note string) cases.HumanQuestion {
	return cases.HumanQuestion{
		Ask:      "The routine " + rt.Name + " failed: fix its cause, then run it again?",
		Why:      "A run that fails is not tried again, so the routine does nothing until its cause is fixed or its next run comes.",
		Info:     "The error: " + note + "\n\n" + RoutineProvenanceLine(rt.Name, n),
		Happened: fmt.Sprintf("Run %d failed: %s.", n, strings.TrimSuffix(note, ".")),
		Choices:  factoryd.HumanWorkChoices(false),
		Source:   "the routine " + rt.Name,
	}
}

// routineRan logs run n of in's routine reaching outcome and, for a
// project's routine (repository set), records it as a routine_ran event
// on the card taskID ("" for none), which pokes the inbox with poke
// unless it is "". words are the routine's schedule in words, the poke's
// decider line. A failed record is logged: the run stands.
func (r *Jobs) routineRan(ctx context.Context, repository string, in activityio.RoutineRunInput, words string, n int, outcome, note, taskID string, issue int64, poke string) {
	said := note
	if issue > 0 {
		said = fmt.Sprintf("#%d", issue)
	}
	name := in.Routine
	if in.Project != "" {
		name = in.Project + "/" + in.Routine
	}
	log.Printf("routines: %s", strings.TrimSpace(fmt.Sprintf("%s run %d %s %s", name, n, outcome, said)))
	if repository == "" || r.Timeline == nil || r.Timeline.Events == nil {
		return
	}
	detail := map[string]any{"project": in.Project, "routine": in.Routine, "run": n, "outcome": outcome, "schedule": words}
	if note != "" {
		detail["note"] = note
	}
	if poke != "" {
		detail["poke"] = poke
	}
	if _, err := r.Timeline.Events.Record(ctx, kernel.Event{Repository: repository, TaskID: taskID, IssueNumber: issue, Kind: kernel.EventRoutineRan,
		Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd, Detail: detail}); err != nil {
		log.Printf("routines: %s run %d: the event: %v", name, n, err)
	}
}
