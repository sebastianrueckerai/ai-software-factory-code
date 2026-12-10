package factoryd

import (
	"cmp"
	"context"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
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
func (r *routines) RoutineRun(ctx context.Context, in RoutineRunInput) (RoutineRunResult, error) {
	v := r.cfg.Policy()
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
	var p Project
	if in.Project != "" {
		if p, ok, err = r.Routines.Project(ctx, in.Project); err != nil || !ok {
			return RoutineRunResult{}, cmp.Or(err, fmt.Errorf("routine %s/%s: no project %s in the store", in.Project, in.Routine, in.Project))
		}
	}
	// a Run now leaves a pending Skip once to the run it was set for
	run, began, err := r.Routines.BeginRoutineRun(ctx, RoutineRun{Project: in.Project, Routine: in.Routine, Due: in.Due, Trigger: in.Trigger},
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
		note := fmt.Sprintf("held: %s is still open", ShownName(card))
		if Final(card.Status) {
			note = fmt.Sprintf("held: run %d still tries the units of %s alone", open.Run, ShownName(card))
		}
		return end("held", note, "")
	}

	brief, _ := v.Brief(rt.Brief)
	brief = strings.TrimSpace(brief)
	provenance := RoutineProvenanceLine(rt.Name, run.Run)
	told := func(text string) string {
		if !tell {
			return ""
		}
		return text
	}
	files := rt.Files
	if files == policy.FilesHuman || files == policy.FilesAgent {
		st, err := r.Routines.RoutineState(ctx, in.Project, in.Routine)
		if err != nil {
			return RoutineRunResult{}, err
		}
		files = filesInForce(rt, st)
	}
	switch files {
	case policy.FilesHuman:
		q := RoutineQuestion(rt, brief, provenance, p.Agents != policy.AgentsNone)
		t, issue, err := fileHumanTask(ctx, r.store, r.forgejo, r.timeline, p.Repo(), q, []string{"routine"}, Task{ID: NewTaskID(), Kind: "human",
			RiskClass: "standard", Source: SourceRoutine, Author: r.forgejo.BotUser}, RoutineDecider(in.Routine, run.Run, rt.Words()))
		if err != nil {
			return RoutineRunResult{}, err
		}
		// the card's question_asked row pokes the inbox under the routine's
		// decider line, tell quiet or not
		return filed(t.ID, issue, "", "")
	case policy.FilesAgent:
		b := RoutineCard(rt, brief)
		objective := IssueObjective(b.Title, b.Body)
		b.Body += "\n\n" + provenance
		t, ref, err := FileAgentTask(ctx, r.store, r.forgejo, r.cfg.Workflows, r.timeline, p, b, []string{"routine"},
			Task{ID: NewTaskID(), RiskClass: "standard", BudgetEUR: v.Document.Budget.ClampBudget(0), Objective: objective, Source: SourceRoutine})
		if err != nil {
			return RoutineRunResult{}, err
		}
		return filed(t.ID, ref.Number, "", told(fmt.Sprintf("%s Filed #%d %q.", NothingForYou, ref.Number, rt.Title)))
	case policy.FilesPullRequest:
		if rt.Pass == policy.PassFollow {
			outcome, note, err := r.followPass(ctx, p, rt, run.Run)
			if err != nil {
				return RoutineRunResult{}, err
			}
			return end(outcome, note, "")
		}
		if rt.Updates() {
			// the run's one inbox row is its report (BumpReport)
			b, note, err := r.updatePass(ctx, p, rt, run.Run, run.Started, loc, in)
			if err != nil || b == nil {
				if err != nil {
					return RoutineRunResult{}, err
				}
				return end("no change", note, "")
			}
			res, err := filed(b.Card.TaskID, b.Card.Issue, note, "")
			if err != nil {
				return RoutineRunResult{}, err
			}
			res.Bump = b
			return res, r.loopHandover(ctx, in.Project, in.Routine, run.Run)
		}
		cards, err := r.TemplatePass(ctx)
		if err != nil {
			return RoutineRunResult{}, err
		}
		if cards == 0 {
			return end("no change", "", "")
		}
		note := fmt.Sprintf("%d cards", cards)
		if cards == 1 {
			note = "1 card"
		}
		return end("filed", note, told(NothingForYou+" "+rt.Title+": "+note+"."))
	default: // a report: a poke and no card
		switch rt.Pass {
		case policy.PassLongWaits:
			list, note, err := r.longWaits(ctx, p, in, run, loc)
			if err != nil {
				return RoutineRunResult{}, err
			}
			if list == "" {
				return end("no change", note, "")
			}
			return end("reported", "", told(strings.TrimSpace(rt.Title+"\n\n"+list)))
		case policy.PassScan:
			report, note, err := r.scanPass(ctx, rt, run.Run, in.Due)
			if err != nil {
				return RoutineRunResult{}, err
			}
			if report == "" {
				return end("no change", note, "")
			}
			return end("reported", note, told(report))
		case policy.PassAgentdoc:
			files, commit, err := r.agentdocPass(ctx, p, rt, v)
			if err != nil {
				return RoutineRunResult{}, err
			}
			if files == 0 {
				return end("no change", "the map and the card flow are current", "")
			}
			did := fmt.Sprintf("%s, commit %s", textutil.Plural(files, "file", "files"), ShortSHA(commit))
			return end("reported", "regenerated "+did, told(fmt.Sprintf("%s Regenerated the agent context map and the card flow: %s.", NothingForYou, did)))
		}
		return end("reported", "", told(strings.TrimSpace(rt.Title+"\n\n"+brief)))
	}
}

// agentdocPass is a run of routine rt, a report routine of pass agentdoc,
// on project p under v: agentdoc in its pod over the code factoryd was
// built from, the project's document repository and v's configuration
// tree, then one commit of what the regeneration moved onto the document
// repository's default branch, as the docs writer. It returns the count of
// files the commit moved and its sha, 0 when the map and the card flow are
// current.
func (r *routines) agentdocPass(ctx context.Context, p Project, rt policy.Routine, v policy.Version) (int, string, error) {
	switch {
	case r.Upstream == nil || r.Config == nil:
		return 0, "", terminalError("routine %s: the agentdoc pass runs in the upstream pod over the configuration tree, and this factoryd has neither", rt.Name)
	case r.DocsToken == "":
		return 0, "", terminalError("routine %s: the agentdoc pass commits as the docs writer, and this factoryd has no FORGEJO_DOCS_TOKEN", rt.Name)
	}
	docs, err := docsOf(v.Tree, p.Repository)
	if err == nil && docs == (Repo{}) {
		err = fmt.Errorf("project %s names no document repository to commit into: set chat.doc_repo", p.Name)
	}
	if err != nil {
		return 0, "", terminalError("routine %s: %v", rt.Name, err)
	}
	tree, err := r.Config.Files(ctx, v.Commit)
	if err != nil {
		return 0, "", fmt.Errorf("the configuration tree at %s: %w", v.Commit, err)
	}
	res, err := r.Upstream.Agentdoc(ctx, p.Repo(), docs, r.repoURL, tree)
	if err != nil || len(res.Files)+len(res.Gone) == 0 {
		return 0, "", err
	}
	f := r.forgejo.As("", r.DocsToken)
	branch, err := f.RepoDefaultBranch(ctx, docs.Owner, docs.Name)
	if err != nil {
		return 0, "", err
	}
	files := map[string][]byte{}
	for path, text := range res.Files {
		files[path] = []byte(text)
	}
	// against the branch's head: a file it holds already is no change
	changes, err := fileChanges(ctx, f, docs, branch, files, res.Gone)
	if err != nil || len(changes) == 0 {
		return 0, "", err
	}
	commit, err := f.CommitFiles(ctx, docs.Owner, docs.Name, branch, "", Attribution{Role: "routine"},
		"agents: the map and the card flow regenerate at code "+ShortSHA(r.Upstream.Commit), changes)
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
func (r *routines) longWaits(ctx context.Context, p Project, in RoutineRunInput, run RoutineRun, loc *time.Location) (list, note string, err error) {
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
	cases, err := r.store.OpenCasesIn(ctx, p.Repository)
	if err != nil {
		return "", "", err
	}
	type wait struct {
		since time.Time
		line  string
	}
	var waits []wait
	for _, c := range cases {
		if c.Status != CaseAtHuman {
			continue
		}
		steps, err := r.store.CaseSteps(ctx, c.ID)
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
		t, _, err := r.store.Task(ctx, c.TaskID)
		if err != nil {
			return "", "", err
		}
		waits = append(waits, wait{since, fmt.Sprintf("- %s %q · %s · since %s · waits for: %s", cardRef(Event{TaskID: c.TaskID}, t), CardTitle(t), in.Project,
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

// RoutineBrief is the brief of the cards routine rt files: its title, and
// the why line its file holds, else the line that says the routine files
// the card.
func RoutineBrief(rt policy.Routine) BriefText {
	return SourceBriefs[SourceRoutine](BriefFacts{Name: oneLine(rt.Title), Of: rt.Name, Why: rt.Why})
}

// RoutineCard is the brief of the agent card routine rt files with
// brief: the routine's brief (RoutineBrief), and as its text the
// brief.
func RoutineCard(rt policy.Routine, brief string) BriefText {
	b := RoutineBrief(rt)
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
// good, as failed with note, the error's words: the run begins first when
// the failure came before it did, leaving a pending Skip once to the next
// run. A run that ended, or filed a routine card, which ends it, stays as
// it is; one that took its outcome when it began, a skip, ends with it.
func (r *routines) RoutineRunFailed(ctx context.Context, in RoutineRunInput, note string) error {
	run, _, err := r.Routines.BeginRoutineRun(ctx, RoutineRun{Project: in.Project, Routine: in.Routine, Due: in.Due, Trigger: in.Trigger}, false)
	if err != nil {
		return err
	}
	if !run.Ended.IsZero() {
		return nil
	}
	// a routine card ends its run; a bump's loop ends its run, and this
	// failure ended the loop
	if run.TaskID != "" {
		if t, ok, err := r.store.Task(ctx, run.TaskID); err != nil || !ok || t.Source != SourceBump {
			return err
		}
	}
	outcome := "failed"
	if run.Outcome != "" && run.TaskID == "" {
		outcome, note = run.Outcome, run.Note
	}
	if err := r.Routines.EndRoutineRun(ctx, in.Project, in.Routine, run.Run, outcome, note, run.TaskID, run.Issue, 0); err != nil {
		return err
	}
	var repository, words string
	if p, ok, err := r.Routines.Project(ctx, in.Project); err == nil && ok {
		repository = p.Repository
	}
	if rt, ok := r.cfg.Policy().Routine(in.Project, in.Routine); ok {
		words = rt.Words()
	}
	r.routineRan(ctx, repository, in, words, run.Run, outcome, note, run.TaskID, run.Issue, "")
	return nil
}

// routineRan logs run n of in's routine reaching outcome and, for a
// project's routine (repository set), records it as a routine_ran event
// on the card taskID ("" for none), which pokes the inbox with poke
// unless it is "". words are the routine's schedule in words, the poke's
// decider line. A failed record is logged: the run stands.
func (r *routines) routineRan(ctx context.Context, repository string, in RoutineRunInput, words string, n int, outcome, note, taskID string, issue int64, poke string) {
	said := note
	if issue > 0 {
		said = fmt.Sprintf("#%d", issue)
	}
	name := in.Routine
	if in.Project != "" {
		name = in.Project + "/" + in.Routine
	}
	log.Printf("routines: %s", strings.TrimSpace(fmt.Sprintf("%s run %d %s %s", name, n, outcome, said)))
	if repository == "" || r.timeline == nil || r.timeline.Events == nil {
		return
	}
	detail := map[string]any{"project": in.Project, "routine": in.Routine, "run": n, "outcome": outcome, "schedule": words}
	if note != "" {
		detail["note"] = note
	}
	if poke != "" {
		detail["poke"] = poke
	}
	if _, err := r.timeline.Events.Record(ctx, Event{Repository: repository, TaskID: taskID, IssueNumber: issue, Kind: EventRoutineRan,
		Actor: FactoryDecider, Via: ViaFactoryd, Detail: detail}); err != nil {
		log.Printf("routines: %s run %d: the event: %v", name, n, err)
	}
}

// endRoutineRun ends the run that filed routine card t, which ended in
// state final: the state is the run's outcome, the card's spend its cost.
// A failure is logged, as taskEnded's are.
func endRoutineRun(ctx context.Context, store Store, t Task, final string) {
	run, ok, err := store.RoutineRunOfTask(ctx, t.ID)
	if err == nil && ok {
		err = store.EndRoutineRun(ctx, run.Project, run.Routine, run.Run, final, run.Note, t.ID, t.IssueNumber, t.SpentEUR)
	}
	if err != nil {
		log.Printf("task %s: the run of its routine: %v", t.ID, err)
	}
}
