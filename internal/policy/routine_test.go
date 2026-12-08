package policy

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
)

func TestRoutineWords(t *testing.T) {
	cases := []struct {
		in   Routine
		want string
	}{
		{Routine{Schedule: []Trigger{{Cron: "0 6 * * 1"}}}, "every Monday 06:00"},
		{Routine{Schedule: []Trigger{{Cron: "30 2 * * *"}}}, "daily 02:30"},
		{Routine{Schedule: []Trigger{{Cron: "3 * * * *"}}}, "hourly"},
		{Routine{Schedule: []Trigger{{Cron: "0 3 1 * *"}}}, "monthly on the 1st 03:00"},
		{Routine{Schedule: []Trigger{{Cron: "0 3 22 * *"}}}, "monthly on the 22nd 03:00"},
		{Routine{Schedule: []Trigger{{Cron: "0 3 13 * *"}}}, "monthly on the 13th 03:00"},
		{Routine{Schedule: []Trigger{{Cron: "0 6 */2 * *"}}}, "0 6 */2 * *"},
		{Routine{Schedule: []Trigger{{Cron: "0 6 * * 1-5"}}}, "0 6 * * 1-5"},
		{Routine{Schedule: []Trigger{{Merges: 20}}}, "every 20 merges"},
		{Routine{Schedule: []Trigger{{Merges: 1}}}, "every merge"},
		{Routine{Schedule: []Trigger{{On: OnConfigurationVersion}}}, "on each configuration version"},
		{Routine{Schedule: []Trigger{{On: OnPushMain}}}, "on each push to main"},
		{Routine{Schedule: []Trigger{{Cron: "0 * * * *"}, {On: OnConfigurationVersion}}}, "hourly · on each configuration version"},
		{Routine{}, "on demand"},
	}
	for _, c := range cases {
		if got := c.in.Words(); got != c.want {
			t.Errorf("%v: got %q, want %q", c.in.Schedule, got, c.want)
		}
	}
}

func TestRoutineRefusesBadCron(t *testing.T) {
	for _, cron := range []string{"0 6 * * 8", "every monday", "0 6 * *", "", "TZ=UTC 0 6 * * 1", "@daily", "0 0 30 2 *"} {
		r := Routine{Name: "weekly-bump", Title: "t", Files: FilesHuman, Schedule: []Trigger{{Cron: cron}}}
		err := r.Validate("projects/x.yaml")
		if err == nil || !strings.Contains(err.Error(), "weekly-bump") || !strings.Contains(err.Error(), "cron") {
			t.Errorf("cron %q: got %v", cron, err)
		}
	}
}

func TestRoutineValidate(t *testing.T) {
	ok := Routine{Name: "audit", Title: "Audit", Files: FilesAgent, Schedule: []Trigger{{Merges: 20}}}
	if err := ok.Validate("p"); err != nil {
		t.Fatal(err)
	}
	leap := Routine{Name: "leap", Title: "Leap day", Files: FilesHuman, Schedule: []Trigger{{Cron: "0 0 29 2 *"}}}
	if err := leap.Validate("p"); err != nil {
		t.Fatalf("a pattern that fires every fourth year: %v", err)
	}
	merges := []Trigger{{Merges: 1}}
	for _, c := range []struct {
		r    Routine
		want string
	}{
		{Routine{Name: "Bad Name", Title: "t", Files: FilesHuman, Schedule: merges}, `routine "Bad Name": the name: lowercase letters, digits and dashes`},
		{Routine{Name: "a", Title: "t", Files: "weekly", Schedule: merges}, `files is "weekly", not one of [human agent pull-request report]`},
		{Routine{Name: "a", Title: "t", Files: FilesPullRequest, Schedule: merges}, "a pull-request routine names its pass, template, update or follow"},
		{Routine{Name: "a", Title: "t", Files: FilesHuman, Missed: MissedSkip}, "missed is a cron trigger's rule, and this routine has none: leave missed out"},
		{Routine{Name: "a", Title: "t", Files: FilesHuman, Schedule: merges, Missed: MissedFileOnce}, "missed is a cron trigger's rule, and this routine has none: leave missed out"},
		{Routine{Name: "a", Title: "t", Files: FilesHuman, Schedule: []Trigger{{Merges: 1, Cron: "0 6 * * 1"}}}, "a trigger is one of cron, merges or on"},
		{Routine{Name: "a", Title: "t", Files: FilesHuman, Schedule: []Trigger{{}}}, "a trigger is one of cron, merges or on"},
		{Routine{Name: "a", Title: "t", Files: FilesHuman, Schedule: []Trigger{{On: "full-moon"}}}, `on is "full-moon", not one of [configuration-version push-main]`},
		{Routine{Name: "a", Title: "t", Files: FilesHuman, Schedule: merges, WhileOpen: "wait"}, `while_open is "wait", not one of [hold fold file]`},
		{Routine{Name: "a", Title: "t", Files: FilesHuman, Schedule: merges, Missed: "later"}, `missed is "later", not one of [file-once skip]`},
		{Routine{Name: "a", Title: "t", Files: FilesHuman, Schedule: merges, Tell: "everyone"}, `tell is "everyone", not one of [inbox quiet]`},
		{Routine{Name: "a", Files: FilesHuman, Schedule: merges}, "no title"},
		{Routine{Name: "a", Title: "t", Files: FilesHuman, Schedule: []Trigger{{Merges: -3}}}, "merges -3: a count of merged cards"},
		{Routine{Name: "a", Title: "t", Files: FilesHuman, Schedule: []Trigger{{Merges: 20}, {Cron: "0 6 * * 1"}, {Merges: 5}}}, "merges is given twice: a schedule counts merges once"},
		{Routine{Name: "a", Title: "t", Files: FilesHuman, Schedule: []Trigger{{Cron: "0 6 * * 1"}, {Cron: "0 0 30 2 *"}}}, `cron "0 0 30 2 *": never fires`},
		// Temporal matches both day fields: no 30 February is a Monday
		{Routine{Name: "a", Title: "t", Files: FilesHuman, Schedule: []Trigger{{Cron: "0 0 30 2 1"}}}, `cron "0 0 30 2 1": never fires`},
		{Routine{Name: "a", Title: "t", Files: FilesHuman, Schedule: merges, WhileOpen: WhileOpenFold}, "while_open fold is a pull-request routine's"},
		{Routine{Name: "a", Title: "t", Files: FilesAgent, Schedule: merges, WhileOpen: WhileOpenFold}, "this one files agent, so hold or file"},
		{Routine{Name: "a", Title: "t", Files: FilesReport, Schedule: merges, Tell: TellQuiet}, "a report routine with tell quiet tells nobody"},
		{Routine{Name: "a", Title: "t", Files: FilesAgent, Schedule: merges, Pass: PassTemplate}, "pass is a pull-request or report routine's, this one files agent"},
		{Routine{Name: "a", Title: "t", Files: FilesAgent, Schedule: merges, Pass: PassAgentdoc}, "pass is a pull-request or report routine's, this one files agent"},
		{Routine{Name: "a", Title: "t", Files: FilesHuman, Pass: PassAgentdoc}, "pass is a pull-request or report routine's, this one files human"},
		{Routine{Name: "a", Title: "t", Files: FilesHuman, Schedule: merges, Pass: PassUpdate}, "pass is a pull-request or report routine's, this one files human"},
		{Routine{Name: "a", Title: "t", Files: FilesPullRequest, Schedule: merges, Pass: PassAgentdoc}, "a pull-request routine names its pass, template, update or follow"},
		{Routine{Name: "agent-map", Title: "t", Files: FilesReport, Pass: PassAgentdoc, Brief: "routines/agent-map.md"},
			`brief "routines/agent-map.md": the agentdoc pass takes none, its report names the files its commit moved`},
		{Routine{Name: "a", Title: "t", Files: FilesReport, Pass: PassAgentdoc, WhileOpen: WhileOpenHold},
			"while_open is a card's rule, and the agentdoc pass files no card: it commits the regeneration"},
		{Routine{Name: "a", Title: "t", Files: FilesReport, Schedule: merges, Pass: PassTemplate}, `a report routine's pass is long-waits, agentdoc or scan, not "template"`},
		{Routine{Name: "a", Title: "t", Files: FilesPullRequest, Schedule: merges, Pass: PassLongWaits}, "a pull-request routine names its pass, template, update or follow"},
		{Routine{Name: "a", Title: "t", Files: FilesPullRequest, Schedule: merges, Pass: PassUpdate, WhileOpen: WhileOpenFold}, "while_open fold is the template pass's, which folds into its open pull request: the update files a card each run, so hold or file"},
		{Routine{Name: "a", Title: "t", Files: FilesReport, Schedule: merges, Pass: PassUpdate}, `a report routine's pass is long-waits, agentdoc or scan, not "update"`},
		{Routine{Name: "a", Title: "t", Files: FilesReport, Pass: PassScan, Brief: "routines/a.md"}, `brief "routines/a.md": the scan pass takes none, its report names what it found and did`},
		{Routine{Name: "a", Title: "t", Files: FilesReport, Pass: PassScan, WhileOpen: WhileOpenHold}, "while_open is a card's rule, and the scan pass files no card of its own"},
		{Routine{Name: "a", Title: "t", Files: FilesHuman, Schedule: merges, Brief: "docs/a.md"}, `brief "docs/a.md": a file routines/<name>.md`},
		{Routine{Name: "a", Title: "t", Files: FilesHuman, Schedule: merges, Brief: "routines/a.txt"}, `brief "routines/a.txt": a file routines/<name>.md`},
		{Routine{Name: "a", Title: "t", Files: FilesHuman, Schedule: merges, Why: strings.Repeat("a", 161)}, "the why: one sentence on one line, at most 160 characters"},
		{Routine{Name: "a", Title: "t", Files: FilesHuman, Schedule: merges, Why: "So fixes land.\nAnd fast."}, "the why: one sentence on one line"},
	} {
		if err := c.r.Validate("p"); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: got %v, want %q", c.r, err, c.want)
		}
	}
	for _, r := range []Routine{
		{Name: "a", Title: "t", Files: FilesAgent, Schedule: merges},
		{Name: "weekly-bump", Title: "t", Files: FilesAgent, Schedule: []Trigger{{Cron: "0 6 * * 1"}}},
		{Name: "a", Title: "t", Files: FilesPullRequest, Pass: PassTemplate, Schedule: merges, WhileOpen: WhileOpenFold, Tell: TellQuiet},
		{Name: "weekly-bump", Title: "t", Files: FilesPullRequest, Pass: PassUpdate, Schedule: []Trigger{{Cron: "0 6 * * 1"}}, WhileOpen: WhileOpenHold},
		{Name: "a", Title: "t", Files: FilesReport, Schedule: merges, Tell: TellInbox},
		{Name: "agent-map", Title: "t", Files: FilesReport, Pass: PassAgentdoc},
		{Name: "a", Title: "t", Files: FilesAgent},
		{Name: "a", Title: "t", Files: FilesHuman, Schedule: []Trigger{{Merges: 3}, {Cron: "0 6 * * 1"}}, Missed: MissedSkip},
		{Name: "a", Title: "t", Files: FilesHuman, Schedule: []Trigger{{Cron: "0 3 1-7 * 0"}}},
		{Name: "a", Title: "t", Files: FilesHuman, Schedule: merges, Why: strings.Repeat("a", 160)},
	} {
		if err := r.Validate("p"); err != nil {
			t.Errorf("%+v: %v", r, err)
		}
	}
}

func TestRoutineNextCron(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	r := Routine{Schedule: []Trigger{{Cron: "0 6 * * 1"}}}
	now := time.Date(2026, 10, 12, 5, 40, 0, 0, berlin) // a Monday
	next, ok := r.NextCron(now, berlin)
	if !ok || !next.Equal(time.Date(2026, 10, 12, 6, 0, 0, 0, berlin)) {
		t.Fatalf("got %v %v", next, ok)
	}
	// the earliest of two patterns, read in the zone given, not now's
	r = Routine{Schedule: []Trigger{{Cron: "0 6 * * 1"}, {Cron: "30 7 * * *"}, {Merges: 4}}}
	next, ok = r.NextCron(time.Date(2026, 10, 12, 4, 10, 0, 0, time.UTC), berlin)
	if !ok || !next.Equal(time.Date(2026, 10, 12, 7, 30, 0, 0, berlin)) {
		t.Fatalf("two patterns: got %v %v", next, ok)
	}
	// a pattern that never fires leaves the others their next time
	r = Routine{Schedule: []Trigger{{Cron: "0 6 * * 1"}, {Cron: "0 0 30 2 *"}}}
	next, ok = r.NextCron(now, berlin)
	if !ok || !next.Equal(time.Date(2026, 10, 12, 6, 0, 0, 0, berlin)) {
		t.Fatalf("beside a pattern that never fires: got %v %v", next, ok)
	}
	if _, ok := (Routine{Schedule: []Trigger{{Cron: "0 0 30 2 *"}}}).NextCron(now, berlin); ok {
		t.Fatal("a pattern that never fires has a next time")
	}
	// both day fields restricted: the first Sunday of the month, as
	// Temporal fires it, not every Sunday and every day up to the 7th
	r = Routine{Schedule: []Trigger{{Cron: "0 3 1-7 * 0"}}}
	if next, ok = r.NextCron(now, berlin); !ok || !next.Equal(time.Date(2026, 11, 1, 3, 0, 0, 0, berlin)) {
		t.Fatalf("the first Sunday after Monday 12 October: got %v %v, want Sunday 1 November 03:00", next, ok)
	}
	if next, ok = r.NextCron(next, berlin); !ok || !next.Equal(time.Date(2026, 12, 6, 3, 0, 0, 0, berlin)) {
		t.Fatalf("the first Sunday after 1 November: got %v %v, want Sunday 6 December 03:00", next, ok)
	}
	if _, ok := (Routine{Schedule: []Trigger{{Cron: "0 0 30 2 1"}}}).NextCron(now, berlin); ok {
		t.Fatal("a Monday 30 February has a next time")
	}
	if _, ok := (Routine{Schedule: []Trigger{{Merges: 3}}}).NextCron(now, berlin); ok {
		t.Fatal("a merges-only routine has no next time")
	}
}

func TestRoutineRules(t *testing.T) {
	var r Routine
	if r.WhileOpenRule() != WhileOpenHold || r.MissedRule() != MissedFileOnce || r.TellRule() != TellInbox {
		t.Fatalf("defaults: %s %s %s", r.WhileOpenRule(), r.MissedRule(), r.TellRule())
	}
	r = Routine{WhileOpen: WhileOpenFold, Missed: MissedSkip, Tell: TellQuiet, Schedule: []Trigger{{Cron: "0 6 * * 1"}, {Merges: 7}, {On: OnPushMain}}}
	if r.WhileOpenRule() != WhileOpenFold || r.MissedRule() != MissedSkip || r.TellRule() != TellQuiet {
		t.Fatalf("set: %s %s %s", r.WhileOpenRule(), r.MissedRule(), r.TellRule())
	}
	if r.MergesEvery() != 7 || !r.Has(OnPushMain) || r.Has(OnConfigurationVersion) {
		t.Fatalf("merges every %d, push-main %v, configuration-version %v", r.MergesEvery(), r.Has(OnPushMain), r.Has(OnConfigurationVersion))
	}
	if (Routine{Schedule: []Trigger{{Cron: "0 6 * * 1"}}}).MergesEvery() != 0 {
		t.Fatal("a cron-only routine counts merges")
	}
	// a routine without a schedule runs on Run now alone
	var onDemand Routine
	if _, ok := onDemand.NextCron(time.Now(), time.UTC); ok || onDemand.MergesEvery() != 0 || onDemand.HasCron() || onDemand.Has(OnPushMain) || onDemand.Has(OnConfigurationVersion) {
		t.Fatal("a routine without a schedule has a trigger")
	}
	if !(Routine{Schedule: []Trigger{{Merges: 3}, {Cron: "0 6 * * 1"}}}).HasCron() || (Routine{Schedule: []Trigger{{Merges: 3}}}).HasCron() {
		t.Fatal("HasCron")
	}
	// the live toggle sets the side of a human or agent routine that runs
	// no pass
	for _, c := range []struct {
		r    Routine
		want bool
	}{
		{Routine{Files: FilesHuman}, true},
		{Routine{Files: FilesAgent}, true},
		{Routine{Files: FilesReport, Pass: PassAgentdoc}, false},
		{Routine{Files: FilesPullRequest, Pass: PassUpdate}, false},
		{Routine{Files: FilesReport}, false},
	} {
		if got := c.r.Toggles(); got != c.want {
			t.Errorf("%+v: Toggles() = %v, want %v", c.r, got, c.want)
		}
	}
}

func TestTreeParsesRoutinesAndBriefs(t *testing.T) {
	tr, err := ParseTree(fixtureTree(t))
	if err != nil {
		t.Fatal(err)
	}
	// the code project has its own routines and no template
	rs := tr.ProjectRoutines("ai-software-factory-code")
	if len(rs) != 2 || rs[0].Name != "weekly-bump" || rs[0].Words() != "every Monday 06:00" || rs[0].Brief != "" ||
		rs[1].Name != "audit" || rs[1].Words() != "every 20 merges" || rs[1].Brief != "routines/audit.md" {
		t.Fatalf("code: got %+v", rs)
	}
	// linkshort has a template, so policy.yaml's template pass runs for it
	if rs := tr.ProjectRoutines("linkshort"); len(rs) != 1 || rs[0].Name != "template-pass" || rs[0].Words() != "hourly · on each configuration version" {
		t.Fatalf("linkshort: got %+v", rs)
	}
	// a project without a template gets no template-pass
	if rs := tr.ProjectRoutines("demo-app"); len(rs) != 0 {
		t.Fatalf("demo-app has %d routines", len(rs))
	}
	if rs := tr.ProjectRoutines("no-such-project"); len(rs) != 0 {
		t.Fatalf("an unknown project has %d routines", len(rs))
	}
	// the project's own first, then the factory's
	p := tr.Projects["linkshort"]
	p.Routines = []Routine{{Name: "weekly-review"}}
	tr.Projects["linkshort"] = p
	if rs := tr.ProjectRoutines("linkshort"); len(rs) != 2 || rs[0].Name != "weekly-review" || rs[1].Name != "template-pass" {
		t.Fatalf("linkshort with its own: got %+v", rs)
	}
	p.Routines = nil
	tr.Projects["linkshort"] = p

	// a project's own weekly bump is a pull-request routine of pass update
	if r, ok := tr.Routine("ai-software-factory-code", "weekly-bump"); !ok || r.Missed != MissedFileOnce || r.Files != FilesPullRequest || r.Pass != PassUpdate {
		t.Fatalf("Routine(code, weekly-bump) = %+v %v", r, ok)
	}
	if r, ok := tr.Routine("", "template-pass"); !ok || r.Pass != PassTemplate || r.WhileOpenRule() != WhileOpenFold || r.TellRule() != TellQuiet {
		t.Fatalf("Routine(\"\", template-pass) = %+v %v", r, ok)
	}
	if _, ok := tr.Routine("linkshort", "template-pass"); ok {
		t.Fatal("a project's own routines hold policy.yaml's")
	}
	if _, ok := tr.Routine("ai-software-factory-code", "template-pass"); ok {
		t.Fatal("found a routine the project does not have")
	}
	brief, ok := tr.Brief("routines/audit.md")
	if !ok || !strings.HasPrefix(brief, "Read the code changed since the last audit.") {
		t.Fatalf("the brief: %v %q", ok, brief)
	}
	if _, ok := tr.Brief("routines/none.md"); ok {
		t.Fatal("a brief that is not in the tree")
	}
	if loc, err := tr.Document.Location(); err != nil || loc.String() != "Europe/Berlin" {
		t.Fatalf("location %v %v", loc, err)
	}
	if loc, err := (Document{}).Location(); err != nil || loc != time.UTC {
		t.Fatalf("no time_zone: location %v %v", loc, err)
	}
	// policy_versions stores the tree as JSON: the briefs come back with it
	b, err := json.Marshal(tr)
	if err != nil {
		t.Fatal(err)
	}
	var back Tree
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if got, ok := back.Brief("routines/audit.md"); !ok || got != brief {
		t.Fatal("the stored tree lost the brief")
	}
	if err := back.Validate(); err != nil {
		t.Fatalf("the stored tree: %v", err)
	}
}

// agentMap is a project's routine of pass agentdoc, a line of its
// file's routines.
const agentMap = "  - {name: agent-map, title: t, files: report, pass: agentdoc}\n"

// A project that names its document repository may run the agentdoc pass.
func TestTreeLoadsAnAgentdocPass(t *testing.T) {
	files := fixtureTree(t)
	const code = "projects/ai-software-factory-code.yaml"
	files[code] = []byte(strings.Replace(string(files[code]), "routines:\n", "chat: {doc_repo: sf/ai-software-factory}\nroutines:\n"+agentMap, 1))
	tr, err := ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := tr.Routine("ai-software-factory-code", "agent-map"); !ok || r.Files != FilesReport || r.Pass != PassAgentdoc || r.Toggles() ||
		r.Schedule != nil || r.Words() != "on demand" {
		t.Errorf("routine %+v, %v", r, ok)
	}
}

func TestTreeRefusesRoutines(t *testing.T) {
	const code, policyFile = "projects/ai-software-factory-code.yaml", "policy.yaml"
	for name, tc := range map[string]struct{ file, old, new, want string }{
		"brief not in the tree": {code, "brief: routines/audit.md", "brief: routines/monthly.md",
			`projects/ai-software-factory-code.yaml: routine "audit": brief routines/monthly.md: no such file (briefs: routines/audit.md)`},
		"an update with a brief": {code, "    pass: update\n", "    pass: update\n    brief: routines/audit.md\n",
			`projects/ai-software-factory-code.yaml: project ai-software-factory-code: routine "weekly-bump": brief "routines/audit.md": the update pass reads none, its program writes what the run files: leave brief out`},
		"a bump's budget below zero": {code, "budget_eur: 5", "budget_eur: -1",
			`projects/ai-software-factory-code.yaml: project ai-software-factory-code: routine "weekly-bump": budget_eur -1: an amount in EUR, 0 or more`},
		"a budget on a routine that is no bump": {code, "brief: routines/audit.md\n", "brief: routines/audit.md\n    budget_eur: 2\n",
			`projects/ai-software-factory-code.yaml: project ai-software-factory-code: routine "audit": budget_eur is an update routine's`},
		"adapt cards below zero": {code, "budget_eur: 5", "budget_eur: 5\n    adapt_cards: -1",
			`projects/ai-software-factory-code.yaml: project ai-software-factory-code: routine "weekly-bump": adapt_cards -1: a count of cards, 0 or more`},
		"adapt cards on a routine that is no bump": {code, "brief: routines/audit.md\n", "brief: routines/audit.md\n    adapt_cards: 2\n",
			`projects/ai-software-factory-code.yaml: project ai-software-factory-code: routine "audit": adapt_cards is an update routine's`},
		"two routines of one name": {code, "routines:\n", "routines:\n  - {name: weekly-bump, title: t, schedule: [{merges: 3}], files: human}\n",
			`projects/ai-software-factory-code.yaml: project ai-software-factory-code: routine "weekly-bump": given twice`},
		"a bad routine": {code, `cron: "0 6 * * 1"`, `cron: "0 6 * * 9"`,
			`projects/ai-software-factory-code.yaml: project ai-software-factory-code: routine "weekly-bump": cron "0 6 * * 9"`},
		"an unknown key":           {code, "tell: inbox", "poke: inbox", `field poke not found`},
		"a routine naming a skill": {code, "files: agent", "files: agent\n    skill: audit", `field skill not found`},
		"an unknown time zone": {policyFile, "time_zone: Europe/Berlin", "time_zone: Mars/Olympus",
			`policy.yaml: policy: time_zone "Mars/Olympus"`},
		"the host's time zone": {policyFile, "time_zone: Europe/Berlin", "time_zone: Local",
			`policy.yaml: policy: time_zone "Local": Local is the host's zone`},
		"a factory routine that is no pass": {policyFile, "files: pull-request\n    pass: template\n    while_open: fold", "files: human",
			`policy.yaml: policy: routine "template-pass": a routine of policy.yaml is a pass over the projects, files pull-request`},
		"two factory routines of one name": {policyFile, "routines:\n", "routines:\n  - {name: template-pass, title: t, schedule: [{cron: \"0 * * * *\"}], files: pull-request, pass: template}\n",
			`policy.yaml: policy: routine "template-pass": given twice`},
		"a factory routine that counts merges": {policyFile, "on: configuration-version", "merges: 5",
			`policy.yaml: policy: routine "template-pass": every 5 merges counts one project's work, a trigger of a project's own routine`},
		"a factory routine on a push to main": {policyFile, "on: configuration-version", "on: push-main",
			`policy.yaml: policy: routine "template-pass": on each push to main counts one project's work, a trigger of a project's own routine`},
		"a project's own template pass": {code, "routines:\n", "routines:\n  - {name: templates, title: t, schedule: [{cron: \"0 * * * *\"}], files: pull-request, pass: template}\n",
			`projects/ai-software-factory-code.yaml: project ai-software-factory-code: routine "templates": pass template is a pass over every project, which policy.yaml holds: a project's own pull-request routine is pass update`},
		"an update on a project without agents": {"projects/ai-software-factory-infra.yaml", "agents: none",
			"agents: none\nroutines:\n  - {name: bump, title: t, schedule: [{cron: \"0 6 * * 1\"}], files: pull-request, pass: update}",
			`projects/ai-software-factory-infra.yaml: project ai-software-factory-infra: routine "bump": pass update, and the project's agents are none: the update's cards run as agent cards, and this project moves every agent card to a human`},
		"an update in policy.yaml": {policyFile, "pass: template\n    while_open: fold", "pass: update\n    while_open: hold",
			`policy.yaml: policy: routine "template-pass": a routine of policy.yaml is a pass over the projects, files pull-request with pass template or files report with pass scan`},
		"a project's own scan": {code, "routines:\n", "routines:\n  - {name: scan, title: t, schedule: [{cron: \"0 4 * * *\"}], files: report, pass: scan}\n",
			`projects/ai-software-factory-code.yaml: project ai-software-factory-code: routine "scan": pass scan is a pass over every project, which policy.yaml holds`},
		"an agent routine on a project without agents": {"projects/ai-software-factory-infra.yaml", "agents: none",
			"agents: none\nroutines:\n  - {name: audit, title: t, schedule: [{merges: 20}], files: agent}",
			`projects/ai-software-factory-infra.yaml: project ai-software-factory-infra: routine "audit": files agent, and the project's agents are none, so its card would never start`},
		"an agentdoc pass on a project without a document repository": {code, "routines:\n", "routines:\n" + agentMap,
			`projects/ai-software-factory-code.yaml: routine "agent-map": pass agentdoc commits into the project's document repository, and it names none: set chat.doc_repo`},
		"a project routine named as the factory's that runs for it": {"projects/linkshort.yaml", "namespaces: [linkshort-staging]",
			"namespaces: [linkshort-staging]\nroutines:\n  - {name: template-pass, title: t, schedule: [{merges: 3}], files: human}",
			`projects/linkshort.yaml: routine "template-pass": policy.yaml's routine of that name runs for this project too`},
	} {
		t.Run(name, func(t *testing.T) {
			files := fixtureTree(t)
			f := string(files[tc.file])
			if !strings.Contains(f, tc.old) {
				t.Fatalf("%s lacks %q", tc.file, tc.old)
			}
			files[tc.file] = []byte(strings.Replace(f, tc.old, tc.new, 1))
			if _, err := ParseTree(files); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ParseTree error = %v, want it to contain %q", err, tc.want)
			}
		})
	}
	for name, tc := range map[string]struct {
		file string
		body []byte
		want string
	}{
		"a brief that is not text":  {"routines/broken.md", []byte{0xff, 0xfe}, "routines/broken.md: not UTF-8 text"},
		"a file that is no brief":   {"routines/notes.txt", []byte("x"), `unknown file "routines/notes.txt"`},
		"a brief in a subdirectory": {"routines/a/b.md", []byte("x"), `unknown file "routines/a/b.md"`},
	} {
		t.Run(name, func(t *testing.T) {
			files := fixtureTree(t)
			files[tc.file] = tc.body
			if _, err := ParseTree(files); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ParseTree error = %v, want it to contain %q", err, tc.want)
			}
		})
	}
	// a tree read back from Postgres is held to the same links
	tr, err := ParseTree(fixtureTree(t))
	if err != nil {
		t.Fatal(err)
	}
	delete(tr.Briefs, "routines/audit.md")
	want := `projects/ai-software-factory-code.yaml: routine "audit": brief routines/audit.md: no such file`
	if err := tr.Validate(); err == nil || !slices.Contains(strings.Split(err.Error(), "\n"), want) {
		t.Fatalf("Validate = %v, want the line %q", err, want)
	}
	// a version an older factoryd stored with a brief on its bump loads at
	// boot: only a new head is refused for it
	tr, err = ParseTree(fixtureTree(t))
	if err != nil {
		t.Fatal(err)
	}
	p := tr.Projects["ai-software-factory-code"]
	p.Routines = slices.Clone(p.Routines)
	p.Routines[0].Brief = "routines/audit.md"
	tr.Projects["ai-software-factory-code"] = p
	if err := tr.Validate(); err != nil {
		t.Fatalf("Validate of a stored bump with a brief = %v, want nil", err)
	}
}

// A project file's and policy.yaml's routines block in the schema editors
// read: the enumerations and the required keys.
func TestRoutineSchema(t *testing.T) {
	schemas, err := Schemas()
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"project.schema.json", "policy.schema.json"} {
		var s jsonschema.Schema
		if err := json.Unmarshal(schemas[file], &s); err != nil {
			t.Fatal(err)
		}
		r := s.Properties["routines"].Items
		for key, want := range map[string][]any{
			"files":      {"human", "agent", "pull-request", "report"},
			"pass":       {"template", "long-waits", "update", "follow", "agentdoc", "scan", "bump"},
			"while_open": {"hold", "fold", "file"},
			"missed":     {"file-once", "skip"},
			"tell":       {"inbox", "quiet"},
		} {
			if got := r.Properties[key].Enum; !reflect.DeepEqual(got, want) {
				t.Errorf("%s: %s enum = %v, want %v", file, key, got, want)
			}
		}
		if a := r.Properties["adapt_cards"]; a == nil || a.Type != "integer" || !strings.Contains(a.Description, "adapt cards of one run") {
			t.Errorf("%s: adapt_cards = %+v, want a described integer", file, a)
		}
		if got := r.Properties["schedule"].Items.Properties["on"].Enum; !reflect.DeepEqual(got, []any{"configuration-version", "push-main"}) {
			t.Errorf("%s: on enum = %v", file, got)
		}
		if !slices.Equal(r.Required, []string{"name", "title", "files"}) {
			t.Errorf("%s: routine required = %v", file, r.Required)
		}
	}
}

// A tree written before the update pass had its name gives pass bump,
// which runs the update pass.
func TestRoutinePassBumpRunsTheUpdate(t *testing.T) {
	files := fixtureTree(t)
	p := "projects/ai-software-factory-code.yaml"
	files[p] = []byte(strings.Replace(string(files[p]), "    pass: update\n", "    pass: bump\n", 1))
	tr, err := ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := tr.Routine("ai-software-factory-code", "weekly-bump"); !ok || r.Pass != "bump" || !r.Updates() {
		t.Fatalf("Routine(code, weekly-bump) = %+v %v, want pass bump that updates", r, ok)
	}
}

// policy.yaml holds the scan, a report routine of pass scan over every
// project.
func TestPolicyTakesTheScan(t *testing.T) {
	files := fixtureTree(t)
	f := string(files["policy.yaml"])
	const at = "routines:\n"
	if !strings.Contains(f, at) {
		t.Fatalf("policy.yaml lacks %q", at)
	}
	files["policy.yaml"] = []byte(strings.Replace(f, at, at+"  - {name: vulnerability-scan, title: Scan main of every project, schedule: [{cron: \"30 4 * * *\"}], files: report, pass: scan}\n", 1))
	tr, err := ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := tr.Routine("", "vulnerability-scan"); !ok || r.Pass != PassScan || r.Files != FilesReport {
		t.Errorf("routine %+v, %v", r, ok)
	}
}
