package plans

// The kinds of a plan's criteria (the spec-intake concept, piece 1): how
// a criterion is proven.
const (
	CriterionTest      = "test"
	CriterionInvariant = "invariant"
	CriterionJudgement = "judgement"
	CriterionHuman     = "human"
)
