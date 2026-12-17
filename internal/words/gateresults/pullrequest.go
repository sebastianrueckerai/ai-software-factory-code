package gateresults

type PullRequest struct {
	Number int64
	URL    string
}

// ChecksState is WaitChecks' verdict on the PR head's combined status.
type ChecksState string
