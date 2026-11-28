package textutil

// TokenBytes is the bytes per token the codebase estimates a text at, and
// DenseTokenBytes the bytes per token of the densest text it plans a call's
// size by: code and non-English words run near 3.
const (
	TokenBytes      = 4
	DenseTokenBytes = 3
)

// EstimateTokens is the tokens text takes, estimated at TokenBytes.
func EstimateTokens(text string) int { return (len(text) + TokenBytes - 1) / TokenBytes }
