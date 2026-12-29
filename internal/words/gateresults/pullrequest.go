package gateresults

type PullRequest struct {
	Number int64
	URL    string
	// Into is the branch it merges into, "" for main.
	Into string `json:",omitempty"`
}

// ChecksState is WaitChecks' verdict on the PR head's combined status.
type ChecksState string
