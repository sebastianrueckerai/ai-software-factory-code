package gateresults

import (
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/render/facts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// PolicyGate is GatePolicy's verdict on a pull request, with the merge
// rule of the repository's project at the time.
type PolicyGate struct {
	Class         string
	Outcome       string // policy.OutcomeForbidden, OutcomeRequiresApproval or OutcomeAuto
	Paths         []string
	Migrations    []string
	Changed       int
	Lines         int // added and deleted
	PolicyVersion int64
	MergeRule     string
	// Files, Insertions and Deletions are the diff the gate read: the
	// pull request's files and its added and deleted lines apart, lock
	// files left out (policy.LockFile) — the snapshot the merge
	// decision's fact records. Lines is their sum; Changed counts paths,
	// a rename's two names and lock files among them.
	Files      int
	Insertions int
	Deletions  int
	// Factory: the class is forbidden to agents, and factoryd opened the
	// pull request (factoryPRSources), which is no agent's change: Outcome
	// is requires_approval. A mechanical one merges on the merge rule at
	// full auto; below it, and for a GitHub sync, a human approves its
	// change to Paths.
	Factory bool
	// OutsideK8s is the changed paths outside k8s/, which a roll may not
	// touch.
	OutsideK8s []string `json:",omitempty"`
	// Cheats is the diff's anti-cheat findings (cheats) and the finding of
	// a change to a path of class outcome architect by a card of no
	// architect's plan: for the agent, through the checks stage's rule.
	Cheats []string `json:",omitempty"`
	// Facts are what the change does to the cluster's objects, those that the
	// policy lists as harmless left out. Only a change of the repository that
	// describes the cluster has any.
	Facts []facts.Fact `json:",omitempty"`
	// FactoryFiles is the findings on factory/images.yaml and
	// factory/update.yaml at the head of a pull request that changes them
	// (factoryFileFindings): for the agent, as Cheats.
	FactoryFiles []string `json:"Images,omitempty"`
	// Unread is the finding on a diff past MaxDiffRead, which no gate
	// reads: a person approves the change (Outcome requires_approval).
	Unread string `json:",omitempty"`
	// OverBound is the line-bound refusal a run from before
	// versionTrackOnce replays; nothing sets it now.
	OverBound string `json:",omitempty"`
	// OwnMove: the pull request of an update card holds the move that the
	// factory made and nothing else, so its checks judge it, and no review
	// and no approval of the project agent.
	OwnMove bool `json:",omitempty"`
	// Into is the stage's branch the pull request merges into, "" for main: the
	// project's merge rule asks no human for that merge.
	Into string `json:",omitempty"`
	// Kept are the reasons of the change itself that a human approves its merge,
	// whatever its class: into a stage's branch the files that steer the sessions
	// of the stage's later cards, and into main the migrations that remove.
	Kept []string `json:",omitempty"`
	// High: the change holds a path of class high, whichever class it has as a whole.
	High bool `json:",omitempty"`
	// MigrationsMerge: the change's migrations merge without a schema review.
	MigrationsMerge bool `json:",omitempty"`
	// StageRemarks are what the reviews of a stage's cards left open, for the
	// human who approves the stage's merge into main.
	StageRemarks []string `json:",omitempty"`
	// Stage is one line for each card whose work a stage's merge into main
	// brings: its class, its migrations and its paths, for the human who
	// approves that merge.
	Stage []string `json:",omitempty"`
	// Bound is the card's line bound at the gate (EffectiveLineBound),
	// which the gate's reading records.
	Bound int `json:",omitempty"`
}

// GateResults are the gates' verdicts, for the model review and the card.
type GateResults struct {
	Policy       PolicyGate
	Reproduction ReproResult
	// Pin is the version the task started under, whose
	// supervisor_timeout bounds the review call; 0 reads the current one.
	Pin int64
	// ChecksPassed: the checks stage ran and was green; the auto merge
	// needs it.
	ChecksPassed bool `json:",omitempty"`
	// Beside: the gate runs beside the checks wait (the review or the
	// audit) and opens no gate on the task's row, which the wait holds
	// until the gate's stage awaits it.
	Beside bool `json:",omitempty"`
	// Audit is the audit stage's verdict; nil: not run.
	Audit *AuditResult `json:",omitempty"`
	// Companions are the plan card's companion pins' verdicts, read live
	// at each gate pass; empty: no pin declared.
	Companions []CompanionGate `json:",omitempty"`
	// Criteria is the criteria gate's stand; nil: the gate has not run.
	Criteria *CriteriaStand `json:",omitempty"`
}

// CriteriaStand is how a plan's criteria stand after the gate's run: IDs
// every criterion in plan order, Open those whose standing verdict is
// neither met nor waived, Human those of a human with no verdict yet,
// which the human judges on the merge's pages.
type CriteriaStand struct {
	IDs   []string `json:"ids"`
	Open  []string `json:"open,omitempty"`
	Human []string `json:"human,omitempty"`
}

// CompanionGate is one companion pin's verdict, read live from the
// companion's default branch: Met while the branch still holds the pinned
// commit; Unread names a read that failed, which holds the card like an
// unmet pin. Met always serialises, for the model reads a held card's
// facts, where met is false, without inferring from absence.
type CompanionGate struct {
	Repository string `json:"repository"`
	Pin        string `json:"pin"`
	Head       string `json:"head,omitempty"`
	Met        bool   `json:"met"`
	Unread     string `json:"unread,omitempty"`
}

// Adjudication is a human's overrule of a review finding (roadmap 192):
// an approval over findings covers the finding — who approved, why and
// when — and a review that repeats it bounces no session for it; the
// approval decision keeps seeing the finding as evidence.
type Adjudication struct {
	By   string    `json:"by"`
	Why  string    `json:"why"`
	When time.Time `json:"when"`
}

// GateLeft are the ids of a plan's criteria the criteria gate settles
// (gateJudged), as the review of one of its cards names them;
// Integration: the card is the plan's integration card.
type GateLeft struct {
	IDs         []string `json:"ids"`
	Integration bool     `json:"integration,omitempty"`
}

// Fenced puts s in a markdown code fence longer than any backtick run in
// it, so the text cannot close the fence early.
func Fenced(s string) string {
	f := strings.Repeat("`", max(3, textutil.LongestBackticks(s)+1))
	return f + "\n" + strings.TrimRight(s, "\n") + "\n" + f
}

// LastVerdict is the last of reviews with a verdict, the one whose
// findings went back to the agent, each review listing again what its
// head left unaddressed; nil when none has one.
func LastVerdict(reviews []Review) []Review {
	for i := len(reviews) - 1; i >= 0; i-- {
		if reviews[i].Verdict != "" {
			return reviews[i : i+1]
		}
	}
	return nil
}

const MaxReviewFinding = 1000

const NoVerdictLine = "no model review verdict: "

// ConsoleApproved is the note an approval the console (its board, its
// chat) decided carries — and the why of the overrule it records on the
// findings it covered (roadmap 192).
const ConsoleApproved = "approved in the console"
