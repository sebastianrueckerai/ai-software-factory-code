package policy

// Under the GLM Coding Plan no call is billed money: tokens are the
// stored fact, and the plan's own unit of use is the credit, derived from
// them (z.ai, 2026-10-13): credits = (input × input + cached × cached +
// output × output) / 10000, input the prompt less its cached share.
// Credits are never stored (roadmap 206): whoever shows them computes
// them from the tokens it reads.

// CreditRate is a model's credit multipliers: the credits its 10,000
// tokens of each kind cost. LiteLLM's configuration carries them in a
// deployment's model_info (PriceBook.CreditRateOf).
type CreditRate struct {
	Input, Cached, Output float64
}

// Credits is the plan's credits of one call's tokens: (input × input +
// cached × cached + output × output) / 10000, input the prompt less its
// cached share (a cached share beyond the prompt counts as the whole
// prompt cached).
func (r CreditRate) Credits(prompt, cached, output int) float64 {
	cached = min(cached, prompt)
	return (float64(prompt-cached)*r.Input + float64(cached)*r.Cached + float64(output)*r.Output) / 10000
}
