package gateresults

import (
	"slices"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// Review is the model review's verdict, concerns when it holds a finding,
// and the follow-ups that hold nothing; Note says why there is none (no
// headroom, a failed call, an invalid answer). StrictImprovement answers,
// for a fault fixed without exact reproduction, whether the change is a
// strict improvement with no drawback. Adjudicated holds, by
// the finding's text, the overrules an approval recorded on the review's
// findings (roadmap 192); the review model neither sees nor answers it.
// Claims name, by finding index, the absent names a finding asserts;
// Dropped holds the findings a grep of the repository contradicted, with
// the evidence (never answer fields).
type Review struct {
	// Commit is the head the review judged, set by the model review: a
	// retried review reuses an earlier verdict only of its own head.
	Commit  string `json:"commit,omitempty"`
	Verdict string `json:"verdict"`
	// Since is the head the review before judged when this one could hold
	// only what changed after it (fixSince), "" for one that judged the
	// whole diff (never an answer field)
	Since             string                  `json:"since,omitempty"`
	Summary           string                  `json:"summary"`
	Findings          []string                `json:"findings"`
	FollowUps         []string                `json:"follow_ups,omitempty"`
	StrictImprovement *bool                   `json:"strict_improvement,omitempty"`
	Note              string                  `json:"note,omitempty"`
	Adjudicated       map[string]Adjudication `json:"adjudicated,omitempty"`
	Claims            []Claim                 `json:"claims,omitempty"`
	Dropped           []Dropped               `json:"dropped,omitempty"`
	// Unsettled names the test-outcome claims no run settled, whose
	// findings stand
	Unsettled []string `json:"unsettled,omitempty"`
	// Upheld names the test-outcome claims a run showed true, each with the
	// run's own words: the findings stand on a recorded run.
	Upheld []string `json:"upheld,omitempty"`
	// Pending are the test-outcome claims no run settled, carried to the
	// next round: the next review runs them on its head before its model
	// call (never an answer field)
	Pending []PendingClaim `json:"pending,omitempty"`
	// TurnedFrom is the verdict the model returned where the loop's own
	// evidence turned it: every finding the concerns review held was
	// dropped by a run, a grep or a carried claim, so the verdict became
	// approve — the record keeps what the model itself said (never an
	// answer field)
	TurnedFrom string `json:"turned_from,omitempty"`
	// GateCriteria are the plan's criteria that review (criteriaContext)
	// leaves to the criteria gate (gateJudged), whether it ran or not; nil
	// for any other review.
	GateCriteria *GateLeft `json:"gate_criteria,omitempty"`
	// MovedTo is the head the pull request held instead of Commit, when
	// the review did not run for it
	MovedTo string `json:"moved_to,omitempty"`
	// LastFindings are the review's rulings on the last review's findings,
	// by id: a kept one stands among Findings in its own words
	LastFindings []FindingRuling `json:"last_findings,omitempty"`
	// Disputed are the findings the review kept after a refutation whose
	// evidence code read: the models do not agree, and a human decides
	// (never an answer field)
	Disputed []DisputedFinding `json:"disputed,omitempty"`
}

// ByAgent is the answerer of a review finding that is the card's coding
// session, its answer_finding; the check-in and rung 1 answer as
// kernel.CheckinDecider, a human by login.
const ByAgent = "agent"

// DisputedFinding is a finding the review kept against a refutation code
// read the evidence of: the finding, the refutation with who gave it, its
// why and its evidence as code read it, and the review's why it stands.
type DisputedFinding struct {
	ID       string   `json:"id"`
	Text     string   `json:"text"`
	By       string   `json:"by"`
	Refuted  string   `json:"refuted"`
	Evidence []string `json:"evidence"`
	Kept     string   `json:"kept"`
}

// FindingRuling is a review's ruling on one finding of the last review, by
// its id: kept, with why, or withdrawn.
type FindingRuling struct {
	ID      string `json:"id"`
	Verdict string `json:"verdict"`
	Why     string `json:"why,omitempty"`
}

// The rulings on a last review's finding.
const (
	RulingKept      = "kept"
	RulingWithdrawn = "withdrawn"
)

// Unjudged are the never-judged criteria of a plan's integration card, by
// who settles them.
type Unjudged struct {
	Gate  []string `json:",omitempty"` // test, invariant and judgement: the criteria gate's
	Human []string `json:",omitempty"`
}

// CriterionVerdict is the verdict on one criterion: a row a source wrote
// (criterion, verdict, evidence, fix) or the standing row the store reads
// (with kind, source and decided_by). A human criterion's review row, from
// a run before the judgement, carries evidence and an empty verdict: the
// approver's Met on its row is its verdict.
type CriterionVerdict struct {
	Criterion string    `json:"criterion"`
	Verdict   string    `json:"verdict"`
	Evidence  string    `json:"evidence,omitempty"`
	Fix       string    `json:"fix,omitempty"`
	Kind      string    `json:"kind,omitempty"`
	Source    string    `json:"-"`
	DecidedBy string    `json:"-"`
	CreatedAt time.Time `json:"-"`
}

// RoleOf is the plan's role of card key.
func RoleOf(p plans.Plan, key string) string {
	if i := slices.IndexFunc(p.Cards, func(c plans.PlanCard) bool { return c.Key == key }); i >= 0 {
		return p.Cards[i].Role
	}
	return ""
}
