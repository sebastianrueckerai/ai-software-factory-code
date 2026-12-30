package upkeep

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/intake"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/messenger"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// scanPass is run n of rt, policy.yaml's report routine of pass scan, due
// at due: osv-scanner over main of every active project against the
// store's copy of OSV's database of due's day (scanDatabase). A finding
// with a fixed version in a package that a unit of the project's update
// list names starts a run of the project's update routine for those units
// (TriggerScan), unless the update dropped that unit's move to its version.
// Every other finding goes on the project's one human card
// of the routine (scanCard), whose case goes up the ladder: the project
// agent, then a human. A project whose models are scripted is left out: no
// agent of it can answer that case. It returns the run's report, "" when the
// run did nothing, and a note. The run's row keeps the note alone, so it
// names the ecosystems the copy lacks, each main not scanned, with why, and
// each vulnerability a project's file accepts.
func (r *Jobs) scanPass(ctx context.Context, rt policy.Routine, n int, due time.Time) (report, note string, err error) {
	if r.Upstream == nil {
		return "", "", activityio.TerminalError("routine %s: the scan runs in the upstream pod, and this factoryd has none", rt.Name)
	}
	projects, err := r.Routines.Projects(ctx)
	if err != nil {
		return "", "", err
	}
	day := due.UTC().Format("20060102")
	db, missed, err := r.scanDatabase(ctx, day, nil)
	if err != nil {
		return "", "", err
	}
	type scanned struct {
		p    kernel.Project
		head string
		res  ScanResult
	}
	var done []scanned
	var lines, unscanned, accepted, scripted []string
	scan := func(p kernel.Project, head string) (ScanResult, error) {
		repo := p.Repo()
		run := ScanRun{Repo: repo, URL: r.repoURL(repo), Commit: head, DB: db,
			Store: strings.TrimSuffix(r.GitBaseURL, "/") + "/api/packages/" + upstreamOrg + "/generic/" + databasePackage + "/" + db.Version}
		file := r.Policy().Tree.Projects[p.Name]
		run.CallAnalysis, run.Accepted = file.ScanCallAnalysis, file.AcceptedAt(due)
		res, err := r.Upstream.Scan(ctx, run)
		if err == nil || !run.CallAnalysis || ctx.Err() != nil || errors.As(err, new(errPaused)) {
			return res, err
		}
		failure := lastReason(err)
		run.CallAnalysis = false
		if res, err = r.Upstream.Scan(ctx, run); err == nil {
			res.Note = analysisFailed + failure + ". The findings below are without it."
		}
		return res, err
	}
	for _, p := range projects {
		if !p.Active() {
			continue
		}
		if r.Policy().Tree.Projects[p.Name].ModelAliasTarget == policy.AliasTargetScripted {
			scripted = append(scripted, p.Name)
			continue
		}
		repo := p.Repo()
		head, err := r.Forgejo.BranchHeadSHA(ctx, repo.Owner, repo.Name, kernel.MainBranch)
		if err == nil {
			var res ScanResult
			if res, err = scan(p, head); err == nil {
				done = append(done, scanned{p, head, res})
				continue
			}
		}
		if ctx.Err() != nil || errors.As(err, new(errPaused)) {
			return "", "", cmp.Or(ctx.Err(), err)
		}
		unscanned = append(unscanned, fmt.Sprintf("%s: %v", p.Name, err))
	}
	// an ecosystem of a main that the copy lacks is copied, and each main
	// that has it is scanned again
	var lacks []string
	for _, s := range done {
		for _, eco := range s.res.Ecosystems {
			if !slices.Contains(db.Ecosystems, eco) && !slices.Contains(lacks, eco) {
				lacks = append(lacks, eco)
			}
		}
	}
	if len(lacks) > 0 {
		var more []string
		if db, more, err = r.scanDatabase(ctx, day, lacks); err != nil {
			return "", "", err
		}
		missed = append(missed, more...)
		first := done
		done = nil
		for _, s := range first {
			if slices.ContainsFunc(s.res.Ecosystems, func(e string) bool { return slices.Contains(lacks, e) }) {
				if s.res, err = scan(s.p, s.head); err != nil {
					if ctx.Err() != nil || errors.As(err, new(errPaused)) {
						return "", "", cmp.Or(ctx.Err(), err)
					}
					// no result: its card stays as it is
					unscanned = append(unscanned, fmt.Sprintf("%s: %v", s.p.Name, err))
					continue
				}
			}
			done = append(done, s)
		}
	}
	for _, s := range done {
		got, err := r.actOnFindings(ctx, rt, n, due, s.p, s.head, s.res)
		if err != nil {
			return "", "", err
		}
		lines = append(lines, got...)
		for _, a := range acceptedWords(s.res.Accepted) {
			accepted = append(accepted, s.p.Name+": "+a)
		}
	}
	var gaps []string
	if len(missed) > 0 {
		slices.Sort(missed)
		gaps = append(gaps, "The copy of OSV's database lacks "+strings.Join(missed, ", ")+", so no main is scanned for a vulnerability of it")
	}
	for _, u := range unscanned {
		gaps = append(gaps, "Not scanned: "+u)
	}
	lines = append(lines, gaps...)
	note = fmt.Sprintf("%s scanned against database %s", textutil.Plural(len(done), "main", "mains"), db.Version)
	note = strings.Join(slices.Concat([]string{note}, gaps, accepted), "; ")
	if len(scripted) > 0 {
		note += "; not scanned, as their models are scripted: " + strings.Join(scripted, ", ")
	}
	if len(lines) == 0 {
		return "", note, nil
	}
	return rt.Title + "\n\n" + strings.Join(lines, "\n"), note, nil
}

// scanDatabase makes sure the store holds a copy of OSV's database of day
// with every ecosystem the newest copy holds and each of more, and returns
// it with the ecosystems it could not copy.
func (r *Jobs) scanDatabase(ctx context.Context, day string, more []string) (Database, []string, error) {
	db, _, err := r.Upstream.Database(ctx)
	if err != nil {
		return Database{}, nil, err
	}
	want := slices.Clone(db.Ecosystems)
	for _, eco := range more {
		if !slices.Contains(want, eco) && ecosystemName.MatchString(eco) {
			want = append(want, eco)
		}
	}
	if db.Version == day && len(want) == len(db.Ecosystems) {
		return db, nil, nil
	}
	if len(want) == 0 {
		return Database{Version: day}, nil, nil
	}
	missed, err := r.Upstream.CopyDatabase(ctx, day, want)
	if err != nil {
		return Database{}, nil, fmt.Errorf("the copy of OSV's database of %s: %w", day, err)
	}
	if db, _, err = r.Upstream.Database(ctx); err != nil {
		return Database{}, nil, err
	}
	if db.Version != day {
		return Database{}, nil, fmt.Errorf("the store holds no copy of OSV's database of %s after its copy", day)
	}
	return db, missed, nil
}

// actOnFindings acts on the findings of p's main at head and returns a
// line for each act. The findings with a fixed version whose package a
// unit of the update list names start one run of p's update routine for
// those units, unless the list could not make that unit's move or the
// update dropped its move to that version. The rest go on p's scan card
// (scanCard), with why the update moves none.
func (r *Jobs) actOnFindings(ctx context.Context, rt policy.Routine, n int, due time.Time, p kernel.Project, head string, res ScanResult) ([]string, error) {
	findings := res.Findings
	update, units, why, err := r.scanUnits(ctx, p, head, findings)
	if err != nil {
		return nil, err
	}
	var drops []BumpDrop
	if len(units) > 0 {
		if drops, err = r.Routines.BumpDrops(ctx, p.Name, update.Name); err != nil {
			return nil, err
		}
	}
	var lines, moved, found, failed []string
	needs := map[string][]string{}
	var left []Finding
	noUnit := false
	for _, f := range findings {
		unit, ok := units[f.Package]
		if len(f.Fixed) == 0 || !ok {
			noUnit = noUnit || len(f.Fixed) > 0
			left = append(left, f)
			continue
		}
		if unit.Why != "" {
			w := fmt.Sprintf("The update's move of %s to %s failed: %s. Main keeps %s.", unit.Group, unit.To, unit.Why, unit.From)
			if unit.To == "" {
				w = fmt.Sprintf("The update could not look up a newer version of %s: %s. Main keeps the version it has.", unit.Group, unit.Why)
			}
			if !slices.Contains(failed, w) {
				failed = append(failed, w)
			}
			left = append(left, f)
			continue
		}
		if d, ok := dropped(drops, unit); ok {
			if w := fmt.Sprintf("The update tried to move %s to %s: %s. Main keeps %s.", d.Group, d.To, d.why(), d.From); !slices.Contains(failed, w) {
				failed = append(failed, w)
			}
			left = append(left, f)
			continue
		}
		if !slices.Contains(moved, unit.Group) {
			moved = append(moved, unit.Group)
		}
		for _, v := range f.Fixed {
			needs[unit.Group] = append(needs[unit.Group], f.Package.Name+" "+v)
		}
		found = append(found, findingWords(f)+", fixed in "+strings.Join(f.Fixed, ", "))
	}
	if !noUnit {
		why = ""
	}
	line, err := r.scanCard(ctx, rt, n, p, head, left, strings.TrimSpace(why+" "+strings.Join(failed, " ")), res)
	if err != nil {
		return nil, err
	}
	if line != "" {
		lines = append(lines, line)
	}
	if len(moved) == 0 {
		return lines, nil
	}
	slices.Sort(moved)
	text := fmt.Sprintf("The daily scan of main %s found:\n- %s", textutil.ShortSHA(head), strings.Join(found, "\n- "))
	err = r.Workflows.StartRoutineRun(ctx, activityio.RoutineRunInput{Project: p.Name, Routine: update.Name, Trigger: TriggerScan, Due: due, Units: moved, Needs: needs, Found: text})
	if err != nil {
		return nil, fmt.Errorf("start %s's update routine %s for %s: %w", p.Name, update.Name, strings.Join(moved, ", "), err)
	}
	return append(lines, fmt.Sprintf("%s: %s. Started its update routine %s for %s.", p.Name, strings.Join(found, "; "), update.Name, strings.Join(moved, ", "))), nil
}

// scanUnits are the moves of p's update list at head, those it could not
// make with why, by each package their unit names, read when a finding has
// a fixed version, with p's update
// routine. When there are none, why says so, the reason a fixable finding
// goes to the ladder.
func (r *Jobs) scanUnits(ctx context.Context, p kernel.Project, head string, findings []Finding) (policy.Routine, map[ScanPackage]Move, string, error) {
	if !slices.ContainsFunc(findings, func(f Finding) bool { return len(f.Fixed) > 0 }) {
		return policy.Routine{}, nil, "", nil
	}
	update, ok := r.Policy().Tree.UpdateRoutine(p.Repository)
	if !ok {
		return policy.Routine{}, nil, fmt.Sprintf("Project %s has no routine of pass update, which would move the package.", p.Name), nil
	}
	if len(r.Policy().Projects[p.Name].Parts) > 0 {
		return update, nil, "The update of " + p.Name + " moves the parts of the cluster, and names no package of them.", nil
	}
	res, err := r.updateList(ctx, p, head, nil)
	if activityio.IsTerminal(err) {
		return update, nil, "The update's list failed: " + activityio.ErrMessage(err) + ".", nil
	}
	if err != nil {
		return update, nil, "", err
	}
	units := map[ScanPackage]Move{}
	// a move the update can make counts before one of the same package that
	// it cannot
	for _, u := range slices.Concat(res.Kept, res.Units) {
		for _, pkg := range res.Packages[u.Group] {
			units[pkg] = u
		}
	}
	return update, units, fmt.Sprintf("No unit of the update's list at main %s moves the package now.", textutil.ShortSHA(head)), nil
}

// findingWords name finding f: its ID, its package and version, and its
// severity.
func findingWords(f Finding) string {
	s := fmt.Sprintf("%s in %s %s %s", f.ID, f.Package.Ecosystem, f.Package.Name, f.Version)
	if f.Severity != "" {
		s += ", CVSS " + f.Severity
	}
	return s
}

// scanMarker ends the ask of a project's scan card, which a standing
// question finds.
const scanMarker = " no update moves"

// scanCard keeps p's scan card on left, the findings of p's main at head
// no update moves, less those another card that has not ended carries
// (carried); why is why no update moves a fixable one, and res the scan's
// note and the vulnerabilities it left out as accepted. The first finding
// no card carries files the card, which waits for the project agent
// first; a later scan writes the card's face, and its issue's body, again
// with the current list; a list left empty closes the card. A finding
// stays carried while the card that carries it lives: the agent card a
// hand-over of the scan card filed, whatever its text says since, and any
// card whose text names it. Once that card ends with the finding still in
// main, the next scan files it again. It returns the report's line, "" for
// a card that stays as it was.
func (r *Jobs) scanCard(ctx context.Context, rt policy.Routine, n int, p kernel.Project, head string, left []Finding, why string, res ScanResult) (string, error) {
	card, open, err := r.Store.StandingQuestion(ctx, p.Repository, scanMarker)
	if err != nil {
		return "", err
	}
	open = open && card.Kind == "human"
	except := ""
	if open {
		except = card.ID
	}
	texts, err := r.Routines.CarriedTexts(ctx, p.Repository, except)
	if err != nil {
		return "", err
	}
	found := len(left)
	left = slices.DeleteFunc(slices.Clone(left), func(f Finding) bool { return carried(f, texts) })
	if len(left) == 0 {
		if !open {
			return "", nil
		}
		msg := fmt.Sprintf("The daily scan of main %s finds no known vulnerability left that no update moves, so this card closes.", textutil.ShortSHA(head))
		if found > 0 {
			msg = fmt.Sprintf("The daily scan of main %s finds each known vulnerability that no update moves on another open card, so this card closes.", textutil.ShortSHA(head))
		}
		if len(res.Accepted) > 0 {
			msg += " Not counted, since the project's file accepts them: " + strings.Join(acceptedWords(res.Accepted), "; ")
		}
		if err := r.Timeline.WithdrawAsk(ctx, card, msg, nil); err != nil {
			return "", err
		}
		if err := factoryd.CloseIssueAsFactory(ctx, r.Store, r.Forgejo, card, msg); err != nil {
			return "", err
		}
		if err := r.Store.TransitionTask(ctx, card.ID, cases.HumanCardWaits, "done"); err != nil {
			return "", err
		}
		return fmt.Sprintf("%s: no known vulnerability is left that no update moves and no open card carries. Closed card %s.", p.Name, cases.ShownName(card)), nil
	}
	q := scanQuestion(rt, n, p, head, left, why, res)
	if open {
		changed, err := r.refaceScanCard(ctx, p.Repo(), card, q, left, res)
		if err != nil || !changed {
			return "", err
		}
		return fmt.Sprintf("%s: card %s now asks: %s.", p.Name, cases.ShownName(card), q.Ask), nil
	}
	t, _, err := factoryd.FileHumanTask(ctx, r.Store, r.Forgejo, r.Timeline, p.Repo(), q, []string{"routine"},
		kernel.Task{ID: kernel.NewTaskID(), Kind: "human", RiskClass: "standard", Source: kernel.SourceRoutine, Author: r.Forgejo.BotUser, SHA: head}, messenger.RoutineDecider(rt.Name, n, rt.Words()))
	if err != nil {
		return "", err
	}
	log.Printf("routines: %s on %s filed card %s", rt.Name, p.Name, cases.CardIssueOrID(kernel.Event{TaskID: t.ID}, t))
	return fmt.Sprintf("%s: %s. Filed card %s.", p.Name, q.Ask, cases.ShownName(t)), nil
}

// scanQuestion is the ask of p's scan card on left, the findings of p's
// main at head no update moves (scanList); why is why no update moves a
// fixable one, and res the scan's note and the vulnerabilities it left out
// as accepted.
func scanQuestion(rt policy.Routine, n int, p kernel.Project, head string, left []Finding, why string, res ScanResult) cases.HumanQuestion {
	info := fmt.Sprintf("The daily scan of main %s finds%s", textutil.ShortSHA(head), scanList(left))
	if res.Note != "" {
		info = res.Note + "\n\n" + info
	}
	if slices.ContainsFunc(left, func(f Finding) bool { return len(f.Fixed) > 0 }) {
		info += why + "\n\n"
	}
	info += "Each daily scan writes this list again, and the card closes once it is empty. " +
		"When a human decides that a vulnerability cannot harm the project, an entry under accepted_vulnerabilities in " + policy.ProjectFile(p.Name) +
		" of the factory's configuration takes it off the list until a date.\n\n" + acceptedList(res.Accepted) + RoutineProvenanceLine(rt.Name, n)
	count := textutil.Plural(len(left), "known vulnerability", "known vulnerabilities")
	return cases.HumanQuestion{
		Ask:      fmt.Sprintf("Decide what %s does about %s%s", p.Name, count, scanMarker),
		Why:      "Known vulnerabilities stand in main, and no update of the factory moves them away.",
		Info:     info,
		Happened: fmt.Sprintf("The scan of main %s against OSV's database found %s%s.", textutil.ShortSHA(head), count, scanMarker),
		Choices:  factoryd.HumanWorkChoices(p.Agents != policy.AgentsNone),
	}
}

// carried says a text of texts names finding f, by its id or an alias.
func carried(f Finding, texts []string) bool {
	return slices.ContainsFunc(texts, func(t string) bool {
		return slices.ContainsFunc(append([]string{f.ID}, f.Aliases...), func(id string) bool { return namesID(t, id) })
	})
}

// namesID says text holds id as a whole id, not as part of a longer one.
func namesID(text, id string) bool {
	part := func(i int) bool {
		c := text[i]
		return c == '-' || c == '_' || '0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
	}
	for from := 0; id != ""; {
		i := strings.Index(text[from:], id)
		if i < 0 {
			return false
		}
		i += from
		if end := i + len(id); (i == 0 || !part(i-1)) && (end == len(text) || !part(end)) {
			return true
		}
		from = i + 1
	}
	return false
}

// scanList is the scan card's list of findings, a line for each package
// and version with its advisories, each with its fixed versions where OSV
// names them, between the words that open and close it: a card whose text
// holds it lists the same findings.
func scanList(left []Finding) string {
	type pkg struct {
		ScanPackage
		Version string
	}
	var order []pkg
	ids := map[pkg][]string{}
	for _, f := range slices.SortedStableFunc(slices.Values(left), func(a, b Finding) int { return cmp.Compare(reachRank(a.Reach), reachRank(b.Reach)) }) {
		k := pkg{f.Package, f.Version}
		if _, seen := ids[k]; !seen {
			order = append(order, k)
		}
		id := f.ID
		switch f.Reach {
		case ReachReached:
			id += " (the code reaches it)"
		case ReachNotReached:
			id += " (nothing reaches it)"
		}
		if len(f.Fixed) > 0 {
			id += ", fixed in " + strings.Join(f.Fixed, ", ")
		}
		ids[k] = append(ids[k], id)
	}
	var b strings.Builder
	b.WriteString(" these known vulnerabilities, by package:\n\n")
	for _, k := range order {
		fmt.Fprintf(&b, "- %s %s %s: %s\n", k.Ecosystem, k.Name, k.Version, strings.Join(ids[k], "; "))
	}
	return b.String() + "\n"
}

// acceptedOpens opens the scan card's list of accepted vulnerabilities.
const acceptedOpens = "Not in the list, since the project's file accepts them:\n\n"

// acceptedList is the scan card's list of accepted, "" for none.
func acceptedList(accepted []policy.AcceptedVulnerability) string {
	if len(accepted) == 0 {
		return ""
	}
	return acceptedOpens + "- " + strings.Join(acceptedWords(accepted), "\n- ") + "\n\n"
}

// acceptedWords name each of accepted: its ID, the day its acceptance ends
// and its reason.
func acceptedWords(accepted []policy.AcceptedVulnerability) []string {
	var out []string
	for _, a := range accepted {
		out = append(out, fmt.Sprintf("%s, accepted until %s: %s", a.ID, a.Until, a.Reason))
	}
	return out
}

// analysisFailed opens the line of a card whose scan fell back from call
// analysis.
const analysisFailed = "Call analysis failed for this project: "

// reachRank orders findings on the card: reached, unknown, not reached.
func reachRank(r Reach) int {
	switch r {
	case ReachReached:
		return 0
	case ReachNotReached:
		return 2
	}
	return 1
}

// lastReason is the last line of the failure a scan pod's error holds,
// without the pod's state after it.
func lastReason(err error) string {
	s := err.Error()
	if i := strings.LastIndex(s, " | "); i >= 0 {
		s = s[i+3:]
	}
	s, _, _ = strings.Cut(s, " (phase ")
	return s
}

// refaceScanCard writes q on open scan card t, unless the card lists left
// and what res accepts already, with res's note: the title and body of its
// issue on repo when it has one, first, so a failed write leaves the card to write again, then its title and
// text, its live ask with its case and face (AlertOnCard), in one write.
// It reports whether it wrote; a card whose ask ended since its read keeps
// its face.
func (r *Jobs) refaceScanCard(ctx context.Context, repo kernel.Repo, t kernel.Task, q cases.HumanQuestion, left []Finding, res ScanResult) (bool, error) {
	if strings.Contains(t.Objective, scanList(left)) &&
		strings.Contains(t.Objective, res.Note) && strings.Contains(t.Objective, analysisFailed) == (res.Note != "") &&
		strings.Contains(t.Objective, acceptedList(res.Accepted)) && strings.Contains(t.Objective, acceptedOpens) == (len(res.Accepted) > 0) {
		return false, nil
	}
	b := factoryd.HumanCardText(q, "", false)
	if t.IssueNumber != 0 {
		if err := r.Forgejo.EditIssue(ctx, repo.Owner, repo.Name, t.IssueNumber, b.Title, brief.IssueText(b)); err != nil {
			return false, err
		}
	}
	c, err := r.Store.NewestAskCase(ctx, t.ID)
	if err != nil || c.ID == 0 {
		return false, err
	}
	ask, _ := factoryd.CaseAskIn(ctx, r.Store, c)
	card, set, face := intake.AlertOnCard(t, c, q, nil, ask.Detail)
	card.Objective, face["info"] = alerts.IssueObjective(b.Title, b.Body), q.Info
	if err := r.Routines.SetAskFace(ctx, card, c.ID, set, face); errors.Is(err, kernel.ErrNotFound) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	return true, nil
}
