package console

import (
	"cmp"
	"context"
	"html/template"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/upkeep"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// routineProvenance is the line under the top block of a card a routine
// filed (C16): "filed by the factory · routine Weekly bump · run 15 · last
// run #781 merged in 2 d". Title is "" once the routine left the
// configuration, which leaves it no drawer to open.
type routineProvenance struct {
	Project, Name, Title string
	Run                  int
	LastWords            string
}

// routineLineOf is the provenance of card taskID, nil when no run filed
// it. Its last run is the routine's newest run other than the card's.
func (c *Console) routineLineOf(ctx context.Context, taskID string) (*routineProvenance, error) {
	run, ok, err := c.cfg.Routines.RunOfTask(ctx, taskID)
	if err != nil || !ok {
		return nil, err
	}
	l := &routineProvenance{Project: run.Project, Name: run.Routine, Run: run.Run}
	views, err := c.cfg.Routines.Views(ctx, run.Project)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(views, func(v upkeep.RoutineView) bool { return v.Routine.Name == run.Routine })
	if i < 0 {
		return l, nil
	}
	l.Title = views[i].Routine.Title
	runs, err := c.cfg.Routines.Runs(ctx, run.Project, run.Routine, 2)
	if err != nil {
		return nil, err
	}
	if j := slices.IndexFunc(runs, func(o kernel.RoutineRun) bool { return o.Run != run.Run }); j >= 0 {
		l.LastWords = runWords(runs[j])
	}
	return l, nil
}

// routineTabs are the routine drawer's tabs.
var routineTabs = []drawerTab{{"overview", "Overview"}, {"runs", "Runs"}, {"config", "Config"}}

// routineRunsShown bounds the runs the drawer lists: an hourly routine
// runs some 700 times a month.
const routineRunsShown = 100

// runDue is a run's due time as the drawer shows it, in the reader's zone.
const runDue = "Mon 2 Jan 15:04 MST"

// routineDrawerData is a routine's drawer on one tab (C16), its opened
// card (C46). Sub is the head's line and Rows the top block; Answers are
// the routine's three answers, each with its effect line.
// Runs are the newest runs, three on the Overview, and Older those past
// the Runs tab's list; Config is the routine as its project file holds
// it, Factory says the file is policy.yaml. Problems are what could not
// be read.
type routineDrawerData struct {
	View     upkeep.RoutineView
	Tab      string
	Tabs     []drawerTab
	Sub      template.HTML
	Rows     []topRow
	Answers  []answerView
	Brief    string
	Runs     []routineRun
	Older    int
	Config   string
	Factory  bool
	Problems []string
}

// topRow is a row of a drawer's top block: its term, its value with the
// value's class, the card the value links (its console link, "" for none),
// and the quieter words after it.
type topRow struct {
	Term  string
	Value template.HTML
	Class string
	Card  string
	Why   template.HTML
}

// routineRun is a run as the routine's drawer lists it, in the Time
// section's shape (C10): when it was due, its card, its outcome in its
// hue, how long it took or "open", the card's cost once it ended, and
// its note.
type routineRun struct {
	Due                                  template.HTML
	Outcome, Class, Duration, Note, Link string
	Issue                                int64
	EUR                                  float64
	Costs                                bool
}

// filedNothing are the outcomes of a run that filed nothing, whose row
// shows no duration.
var filedNothing = []string{"held", "skipped", "gone", "no change", "reported"}

// outcomeClasses are the hues of a run's outcomes, an outcome-less run's
// "running" among them.
var outcomeClasses = map[string]string{
	"merged": "st-done", "done": "st-done",
	"no change": "st-closed", "closed": "st-closed", "skipped": "st-closed", "gone": "st-closed",
	"held": "st-waiting", "findings": "st-waiting",
	"failed": "st-failed",
	"filed":  "st-running", "reported": "st-running", "running": "st-running",
}

// The words after a routine's rules in its drawer's top block.
var (
	whileOpenWords = map[string]string{policy.WhileOpenHold: "a run skips while the last card is open, and says so",
		policy.WhileOpenFold: "the pass adds to its open pull request", policy.WhileOpenFile: "a run files another card"}
	tellWords   = map[string]string{policy.TellInbox: "a filing pokes the inbox", policy.TellQuiet: "only a human card pokes the inbox"}
	missedWords = map[string]string{policy.MissedFileOnce: "a missed run files once when the factory is back", policy.MissedSkip: "a missed run is skipped"}
)

// routineDrawer answers GET /routines/{project}/{name}/drawer?tab=overview|runs|config
// to a writer of the project, 403 to anyone else.
func (c *Console) routineDrawer(w http.ResponseWriter, r *http.Request) {
	tab := cmp.Or(r.URL.Query().Get("tab"), "overview")
	if !slices.ContainsFunc(routineTabs, func(t drawerTab) bool { return t.Name == tab }) {
		http.Error(w, "tab must be overview, runs or config", http.StatusBadRequest)
		return
	}
	c.showRoutineDrawer(w, r, tab)
}

// showRoutineDrawer renders the drawer of the path's routine on tab; an
// act's drawer keeps the board's filter its form carried.
func (c *Console) showRoutineDrawer(w http.ResponseWriter, r *http.Request, tab string) {
	if c.cfg.Routines == nil {
		http.NotFound(w, r)
		return
	}
	ctx, project, name := r.Context(), r.PathValue("project"), r.PathValue("name")
	views, err := c.cfg.Routines.Views(ctx, project)
	if err != nil {
		log.Printf("console: the routines of %s: %v", project, err)
		http.Error(w, "cannot read the routines", http.StatusInternalServerError)
		return
	}
	i := slices.IndexFunc(views, func(v upkeep.RoutineView) bool { return v.Routine.Name == name })
	if i < 0 {
		http.NotFound(w, r)
		return
	}
	rv := views[i]
	rt := rv.Routine
	f := urlFilter(r)
	if r.Method == http.MethodPost {
		f = formFilter(r)
	}
	f.Project = cmp.Or(f.Project, project)
	d := routineDrawerData{View: rv, Tab: tab, Tabs: routineTabs, Factory: rv.State.Project == "", Answers: routineAnswers(rv, f, current(r).csrf, tab)}
	v, ok, perr := c.cfg.Policies.CurrentPolicy(ctx)
	if !ok || perr != nil {
		log.Printf("console: the policy in force: loaded %v, %v", ok, perr)
		problem := "The configuration in force could not be read. Reload the board."
		if perr != nil {
			problem = "The configuration in force could not be read: " + errText(perr) + ". Reload the board."
		}
		d.Problems = append(d.Problems, problem)
		v = policy.Version{}
	}
	loc, err := v.Document.Location()
	if err != nil {
		loc = time.UTC
	}

	when, in, kind := nextWords(rv, time.Now())
	next := topRow{Term: "Next", Value: when}
	d.Sub = escaped("routine · " + rt.Words() + " · " + kind)
	switch {
	case in != "":
		d.Sub, next.Value = d.Sub+" · next "+when+escaped(", in "+in), when+escaped(" · in "+in)
	case when != "":
		d.Sub += " · next " + when
	default: // an event's: the schedule's words name it
		next.Value, next.Class = "—", "muted"
	}
	if rv.State.SkipNext {
		next.Value, next.Class = "skipped once · next "+next.Value, ""
		if when == "" {
			next.Value = "skipped once"
		}
	}
	schedule := topRow{Term: "Schedule", Value: escaped(rt.Words())}
	if rt.HasCron() {
		schedule.Why = escaped(loc.String())
	}
	last := topRow{Term: "Last", Value: escaped(runWords(rv.Last)), Card: factoryd.CardLink(project, rv.Last.TaskID, rv.Last.Issue)}
	switch {
	case rv.Last.Run == 0:
		last.Value, last.Class = "no run yet", "muted"
	case rv.Held:
		last.Value, last.Class, last.Card = escaped(rv.Last.Note), "warn", factoryd.CardLink(project, rv.Open.ID, rv.Open.IssueNumber)
	}
	if rv.Last.Run > 0 {
		last.Why = moment(rv.Last.Due, runDue)
	}
	d.Rows = []topRow{schedule, next, last}
	if rt.Files == policy.FilesReport {
		d.Rows = append(d.Rows, topRow{Term: "Tells", Value: escaped(rt.TellRule()), Why: "a report pokes the inbox"})
	} else {
		d.Rows = append(d.Rows,
			topRow{Term: "While open", Value: escaped(rt.WhileOpenRule()), Why: escaped(whileOpenWords[rt.WhileOpenRule()])},
			topRow{Term: "Tells", Value: escaped(rt.TellRule()), Why: escaped(tellWords[rt.TellRule()])})
	}
	if rt.Missed != "" {
		d.Rows = append(d.Rows, topRow{Term: "Missed", Value: escaped(rt.Missed), Why: escaped(missedWords[rt.Missed])})
	}

	brief, _ := v.Tree.Brief(rt.Brief)
	d.Brief = strings.TrimSpace(brief)
	if d.Config, err = routineYAML(rt); err != nil {
		log.Printf("console: routine %s of %s as YAML: %v", name, project, err)
	}
	if tab != "config" {
		limit := 3
		if tab == "runs" {
			limit = routineRunsShown
		}
		runs, err := c.cfg.Routines.Runs(ctx, project, name, limit)
		if err != nil {
			log.Printf("console: the runs of routine %s of %s: %v", name, project, err)
			d.Problems = append(d.Problems, "The routine's runs could not be read: "+errText(err)+". Open the routine again, or read its runs on Forgejo.")
		}
		for _, run := range runs {
			d.Runs = append(d.Runs, routineRunOf(project, run))
		}
		if tab == "runs" && len(runs) == routineRunsShown {
			d.Older = rv.State.Runs - len(runs)
		}
	}
	c.render(w, "routine_drawer.html", d)
}

// routineAnswers are routine rv's answers on its opened card on tab, in
// the vocabulary's words: skip its next run (one that runs on demand has
// none) or undo the skip, give its
// card to a human, let it run alone or follow its file again (a routine
// the live toggle sets alone), and run it now. Each posts to the routine's
// door with the board's filter f, and the drawer answers it.
func routineAnswers(rv upkeep.RoutineView, f boardFilter, csrf, tab string) []answerView {
	door := "/routines/" + rv.Project + "/" + rv.Routine.Name + "/"
	answer := func(key, act string, values ...hidden) answerView {
		a, _ := cases.AnswerOf(key)
		values = append([]hidden{{"from", "drawer"}, {"tab", tab}}, values...)
		return answerView{Action: a.Key(), Label: a.Label, Effect: template.HTML(template.HTMLEscapeString(a.Effect)), // #nosec G203 -- the effect text is escaped
			Press: &pressForm{Post: door + act, Target: "#drawer", Values: values, CSRF: csrf, Filter: f}}
	}
	var out []answerView
	switch {
	case rv.State.SkipNext:
		out = append(out, answer(cardfaces.KeyUndoSkip, "skip", hidden{"undo", "1"}))
	case len(rv.Routine.Schedule) > 0:
		out = append(out, answer(cases.AnswerSkipRun, "skip"))
	}
	switch {
	case !rv.Routine.Toggles():
	case rv.State.NeedsMe != nil:
		out = append(out, answer(cardfaces.KeyFollowFile, "needs-me", hidden{"undo", "1"}))
	case rv.FilesInForce() == policy.FilesHuman:
		out = append(out, answer(cardfaces.KeyRunAlone, "needs-me", hidden{"needs_me", "0"}))
	default:
		out = append(out, answer(cases.AnswerNeedsMe, "needs-me", hidden{"needs_me", "1"}))
	}
	return append(out, answer(cases.AnswerRunNow, "run"))
}

// routineRunOf is run of project's routine as its drawer row, its due time
// its moment.
func routineRunOf(project string, run kernel.RoutineRun) routineRun {
	o := cmp.Or(run.Outcome, "running")
	row := routineRun{Due: moment(run.Due, runDue), Outcome: o, Class: cmp.Or(outcomeClasses[o], "st-closed"), Note: run.Note,
		Link: factoryd.CardLink(project, run.TaskID, run.Issue), Issue: run.Issue, EUR: run.CostEUR, Costs: run.TaskID != "" && !run.Ended.IsZero()}
	switch {
	case slices.Contains(filedNothing, o):
	case run.Ended.IsZero():
		row.Duration = "open"
	default:
		row.Duration = minutes(run.Ended.Sub(run.Started))
	}
	return row
}
