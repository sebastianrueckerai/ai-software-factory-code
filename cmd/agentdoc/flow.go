package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/agentdoc"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/console"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/manual"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// The card flow is generated: the words live in this file's tables, the
// topology in the code. A stage the policy names but the tables do not
// word is a loud failure, not a silent gap; that failure, and only it,
// is the one card the writing guide's free hand may answer.

// stageWords words the pipeline's stages for the flow. Every name in
// policy.StageNames must appear here.
var stageWords = map[string]string{
	policy.StageChecks:       "the checks stage runs the repository's own checks on the card's head",
	policy.StageScreening:    "the intake screen reads an outsider issue before any session runs",
	policy.StageReproduction: "a session tries to reproduce the issue before code moves",
	policy.StagePolicy:       "the policy step reads the change against the project's rules",
	policy.StageMigration:    "the migration step finds schema moves before review",
	policy.StageReview:       "the review model judges the diff against the brief",
	policy.StageAudit:        "the audit step reads the reviewed head for a fixed security checklist",
	policy.StageApproval:     "the approval stage holds the merge for the human",
	policy.StageMerge:        "the merge queue merges the card, one pull request at a time",
}

// gateWords words the two gates that are not stages; flowBlock refuses a
// flow whose gate it does not word.
var gateWords = map[string]string{
	"check-in": "the check-in gate closes a session's turn: its supervisor judges the session's own report over the card's facts",
	"criteria": "the criteria gate runs the tests a card carries on its head, and on the integration card every criterion's test and the prover's tests, blind, and its verdict alone opens or keeps them",
}

// findingWords words the stage findings' outcomes and names the node they
// lead to.
var findingWords = map[string]struct{ words, to string }{
	"agent": {"findings: next session", "session"},
	"human": {"findings: Needs you", "state_waiting_human"},
	"fail":  {"findings: card fails", "state_failed"},
}

// cardSources groups every source a card can have, under the node where its
// card enters the flow. A source the code defines and no group lists fails
// the package's test.
var cardSources = []struct {
	id, words, to string
	sources       []string
}{
	{"src_issue", "a human's issue", "start", []string{kernel.SourceWebhook, kernel.SourceAPI}},
	{"src_plan", "a plan's cards", "start", []string{kernel.SourcePlan, kernel.SourceArchitect, kernel.SourceRework, kernel.SourceSuccessor}},
	{"src_agent", "filed by an agent", "start", []string{kernel.SourceDelegate, policy.SourceToolRequest}},
	{"src_factory", "the factory's watch and routines", "start", []string{kernel.SourceAlert, kernel.SourceRoutine, kernel.SourceCanary, kernel.SourceImageRemoval, kernel.SourceBump}},
	{"src_mainfix", "repair of a red main", "start", []string{kernel.SourceMainFix}},
	{"src_repair", "other repairs", "start", []string{kernel.SourceChainRepair, kernel.SourceGroupRevert}},
	{"src_pull", "a pull request the factory opens", "stage_checks", []string{kernel.SourceRevert, kernel.SourceGitHubSync, kernel.SourceSchemaCopy, kernel.SourceTemplateUpdate, kernel.SourceRulesSwitch}},
	{"src_nosession", "no agent session", "stage_merge", []string{kernel.SourceRoll, kernel.SourcePart}},
	{"src_human", "asks a human", "state_waiting_human", []string{kernel.SourceStillRed, kernel.SourceRerun, kernel.SourceChainStall, kernel.SourceChat, kernel.SourceChatBudget,
		kernel.SourceMonthCap, kernel.SourceFreezeCard, kernel.SourceProviderOutage, kernel.SourcePlatformDeaths, kernel.SourceAnswerRepair, kernel.SourceReadGate,
		kernel.SourceRulesStuck, kernel.SourceConfig, kernel.SourceProductionHeld, kernel.SourceRollRefused, kernel.SourceRollFailed}},
	{"src_report", "read-only report sessions", "session", []string{kernel.SourceScreening, kernel.SourceProver, kernel.SourceSizing}},
}

// statusWaits places each waiting status of a card.
var statusWaits = map[string]string{
	"waiting-deps":   "start",
	"waiting-image":  "start",
	"waiting-agent":  "answer",
	"waiting-human":  "answer",
	"waiting-poster": "answer",
}

// waitGroups are the places a card waits at, each with the nodes its waits
// hold back.
var waitGroups = []struct {
	at, title string
	to        []string
}{
	{"start", "Waits before a start", []string{"start"}},
	{"both", "Waits before a start or a merge", []string{"start", "stage_merge"}},
	{"merge", "Waits before a merge", []string{"stage_merge"}},
	{"answer", "Waits on an answer", []string{"session", "stage_approval"}},
	{"stage", "Waits after a merge into a stage", []string{"branch_stage"}},
}

// queueWaits are the lines a waiting card carries, opened by the code's own
// words.
var queueWaits = []struct{ at, words string }{
	{"start", kernel.QueueNoIssue + " yet"},
	{"start", kernel.QueueWaitsOn + "N"},
	{"start", kernel.QueueWaitsOn + "N" + kernel.QueuePlanFailed},
	{"start", kernel.QueueWaitsOn + "N" + kernel.QueuePlanReplan},
	{"start", kernel.QueueWaitsOn + "N" + kernel.QueuePlanUnread},
	{"start", plans.RevisionWaitLine + "N"},
	{"start", kernel.QueueMonthCap},
	{"start", kernel.QueueUpdateCap},
	{"start", kernel.WorkBoundReason + "N of M"},
	{"start", cardfaces.ResumedWaitReason + "N of M"},
	{"both", sessionfacts.NodeWaitReason + "room on the nodes"},
	{"both", sessionfacts.PartWaitReason + "a part"},
	{"both", kernel.QueueWaitsMain + ", which is red"},
	{"both", kernel.QueueHoldUntil + "#N is merged or done"},
	{"merge", kernel.QueueWaitsOn + "N" + kernel.QueuePlanClosed},
	{"merge", manual.GateMeaning(manual.GateMergeQueue)},
	{"merge", kernel.QueuePlanWait + "N" + kernel.QueuePlanWaitEnd},
	{"answer", kernel.ProviderWaitMark + "an outage or a freeze"},
	{"stage", kernel.QueueWaitsStage},
}

// flowBlock derives the card flow's mermaid from the policy tree and the
// code's own lists: the process's enabled stages in the order they run, the
// card sources, the waits, the stage branch, the red main path, the board's
// columns with their states, the two gates. No LLM.
func flowBlock(v policy.Version) (string, error) {
	var b strings.Builder
	b.WriteString("flowchart TD\n")

	proc, ok := v.Processes["spec"]
	if !ok {
		return "", fmt.Errorf("flow: the tree names no spec process: %v", sortedProcessNames(v))
	}
	if proc.Dependencies == nil {
		return "", errors.New("flow: the spec process names no dependencies")
	}
	stages := enabledStages(proc)
	for _, s := range stages {
		w, ok := stageWords[s.Name]
		if !ok {
			return "", fmt.Errorf("flow: stage %q words no flow: add it to stageWords", s.Name)
		}
		fmt.Fprintf(&b, "    stage_%s[\"%s\"]\n", s.Name, w)
		if fw, ok := findingWords[s.OnFindings]; !ok {
			return "", fmt.Errorf("flow: on_findings %q words no flow: add it to findingWords", s.OnFindings)
		} else {
			fmt.Fprintf(&b, "    stage_%s -.->|\"%s\"| %s\n", s.Name, fw.words, fw.to)
		}
	}
	for i, s := range stages {
		if i+1 < len(stages) {
			fmt.Fprintf(&b, "    stage_%s --> stage_%s\n", s.Name, stages[i+1].Name)
		}
	}
	if _, ok := gateWords["check-in"]; !ok {
		return "", fmt.Errorf("flow: the check-in gate words no flow")
	}
	fmt.Fprintf(&b, "    gate_checkin{\"%s\"}\n", gateWords["check-in"])
	fmt.Fprintf(&b, "    gate_checkin --> stage_checks\n")
	if _, ok := gateWords["criteria"]; !ok {
		return "", fmt.Errorf("flow: the criteria gate words no flow")
	}
	fmt.Fprintf(&b, "    gate_criteria{\"%s\"}\n", gateWords["criteria"])
	fmt.Fprintf(&b, "    stage_merge -.->|\"a plan closes when its criteria gate says so\"| gate_criteria\n")

	b.WriteString("    start[\"queued: the card waits for its start\"]\n    session[\"an agent session\"]\n    start --> session\n    session --> gate_checkin\n")
	for _, g := range cardSources {
		fmt.Fprintf(&b, "    %s[\"%s: %s\"]\n    %s --> %s\n", g.id, g.words, strings.Join(g.sources, ", "), g.id, g.to)
	}

	waits := map[string][]string{}
	for _, st := range manual.Statuses {
		if !strings.HasPrefix(st, "waiting-") {
			continue
		}
		at, ok := statusWaits[st]
		if !ok {
			return "", fmt.Errorf("flow: status %q waits nowhere in the flow: add it to statusWaits", st)
		}
		words := st + ": " + manual.StatusMeaning(st)
		if st == "waiting-deps" {
			words += ", until each is " + proc.Dependencies.WaitUntil
		}
		waits[at] = append(waits[at], words)
	}
	for _, w := range queueWaits {
		waits[w.at] = append(waits[w.at], w.words)
	}
	for _, g := range waitGroups {
		fmt.Fprintf(&b, "    subgraph waits_%s[\"%s\"]\n", g.at, g.title)
		for i, w := range waits[g.at] {
			fmt.Fprintf(&b, "        wait_%s_%d[\"%s\"]\n", g.at, i, w)
		}
		b.WriteString("    end\n")
		for _, to := range g.to {
			fmt.Fprintf(&b, "    waits_%s -.-> %s\n", g.at, to)
		}
	}

	stageBranch := strings.NewReplacer("%s", "{plan}", "%d", "{revision}").Replace(kernel.StageBranchFormat)
	fmt.Fprintf(&b, "    branch_stage[\"a plan's stage branch %s\"]\n", stageBranch)
	fmt.Fprintf(&b, "    branch_main[\"%s\"]\n", kernel.MainBranch)
	fmt.Fprintf(&b, "    salvage[\"the work is kept on %s\"]\n", kernel.SalvageBranch("{plan}"))
	b.WriteString("    stage_merge -->|\"a stage card, no human\"| branch_stage\n")
	b.WriteString("    stage_merge -->|\"a card outside a plan\"| branch_main\n")
	b.WriteString("    branch_stage -->|\"the integration card, once\"| branch_main\n")
	b.WriteString("    branch_stage -.->|\"the plan closes: its cards stop\"| salvage\n")

	fmt.Fprintf(&b, "    red_pause[\"failed jobs run again once. %s\"]\n", kernel.QueuePaused)
	b.WriteString("    branch_main -->|\"a push run is red\"| red_pause\n")
	b.WriteString("    red_pause -->|\"red again: one repair card\"| src_mainfix\n")
	b.WriteString("    red_pause -->|\"main is green: the queue goes on\"| stage_merge\n")
	fmt.Fprintf(&b, "    src_mainfix -.->|\"may take a card off main: %s\"| branch_main\n", policy.ToolRevertCard)
	fmt.Fprintf(&b, "    src_mainfix -.->|\"main stays red: %s\"| state_waiting_human\n", kernel.SourceStillRed)

	titles, cols := console.BoardColumns()
	for _, col := range titles {
		fmt.Fprintf(&b, "    subgraph board_%s[\"%s\"]\n", boardID(col), col)
		states := cols[col]
		sort.Strings(states)
		for _, st := range states {
			fmt.Fprintf(&b, "        state_%s[\"%s\"]\n", boardID(st), st)
		}
		b.WriteString("    end\n")
	}
	return b.String(), nil
}

// enabledStages returns the process's enabled stages in the process
// file's order, the order the workflow runs them in.
func enabledStages(p policy.Process) []policy.Stage {
	var out []policy.Stage
	for _, s := range p.Stages {
		if s.Enabled {
			out = append(out, s)
		}
	}
	return out
}

func sortedProcessNames(v policy.Version) []string {
	var names []string
	for name := range v.Processes {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// flowLinks is the generated table that links the flow down: each
// enabled stage to the agent page that runs it, when the registry holds
// one, and every page links its whole-request files itself.
func flowLinks(stages []policy.Stage) string {
	var b strings.Builder
	b.WriteString("| stage | its words in the flow | the agent page that runs it |\n|---|---|---|\n")
	for _, s := range stages {
		link := "—"
		for _, a := range registry {
			if a.Stage == s.Name {
				link = fmt.Sprintf("[%s](agents/%s.md)", a.ID, a.ID)
				break
			}
		}
		fmt.Fprintf(&b, "| %s | %s | %s |\n", s.Name, stageWords[s.Name], link)
	}
	return b.String()
}

func boardID(col string) string {
	return strings.ReplaceAll(strings.ToLower(strings.ReplaceAll(col, " ", "-")), "-", "_")
}

// writeFlow splices the generated block between the markers of the flow
// file, failing loudly when the markers are absent: a file without them
// cannot hold a regenerated block. A link of the file that names a page
// not on disk fails it too.
func writeFlow(path string, v policy.Version) error {
	block, err := flowBlock(v)
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(path) // #nosec G304 -- -flow is the caller's own path; the flow writes only where the caller pointed it
	if err != nil {
		return err
	}
	const begin = "<!-- card-flow:begin -->"
	const end = "<!-- card-flow:end -->"
	i := strings.Index(string(raw), begin)
	j := strings.Index(string(raw), end)
	if i < 0 || j < 0 || j < i {
		return fmt.Errorf("flow: %s holds no %s..%s markers", path, begin, end)
	}
	out := string(raw)[:i+len(begin)] + "\n```mermaid\n" + block + "```\n\n" + flowLinks(enabledStages(v.Processes["spec"])) +
		"\nRegenerated at the code repository's root by `" + agentdoc.Regenerate + "`; no LLM runs.\n" + string(raw)[j:]
	if err := os.WriteFile(path, []byte(out), 0o600); err != nil { // #nosec G703 -- -flow is the caller's own path; the flow writes only where the caller pointed it
		return err
	}
	if dead := deadLinks(filepath.Base(path), out, func(target string) bool {
		_, err := os.Stat(filepath.Join(filepath.Dir(path), target)) // #nosec G703 -- a link of the caller's own flow file, only stat'ed
		return err == nil
	}); len(dead) > 0 {
		return errors.New(strings.Join(dead, "\n"))
	}
	return nil
}
