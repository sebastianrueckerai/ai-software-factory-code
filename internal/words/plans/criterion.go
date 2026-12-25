package plans

import "github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"

// The kinds of a plan's criteria (the spec-intake concept, piece 1): how
// a criterion is proven.
const (
	CriterionTest      = "test"
	CriterionInvariant = "invariant"
	CriterionJudgement = "judgement"
	CriterionHuman     = "human"
)

// ApproverJudges is whether an approver's word judges a criterion of kind
// at autonomy: a human one below full auto. At full auto the criteria gate
// judges a human criterion's artifact as it judges a judgement one's, and
// every other kind is the gate's at every level.
func ApproverJudges(kind, autonomy string) bool {
	return kind == CriterionHuman && autonomy != policy.AutonomyFullAuto
}

// ModelJudges is whether the review model judges the artifact of a
// criterion of kind at autonomy: a judgement one, and a human one the
// approver does not judge.
func ModelJudges(kind, autonomy string) bool {
	return kind == CriterionJudgement || kind == CriterionHuman && !ApproverJudges(kind, autonomy)
}
