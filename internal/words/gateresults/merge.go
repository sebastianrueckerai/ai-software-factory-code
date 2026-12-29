package gateresults

import "strings"

// ApprovalInput is RequestApproval's argument; WhyHuman is what kept the
// pull request from the auto merge, EarlierReviews the reviews of earlier
// heads, RedChecks whether the head's checks were not green, and Factory
// whether the run hears a factory pull request's re-run and close.
// CheckedHead is the head whose green checks hold for Commit after the
// cheap turn, "" when Commit's own checks decide.
type ApprovalInput struct {
	PR             PullRequest
	Commit         string
	CheckedHead    string `json:",omitempty"`
	Gates          GateResults
	Review         Review
	EarlierReviews []Review
	WhyHuman       []string
	RedChecks      bool
	Factory        bool
}

// MergeResult is how an approved merge went: By names who merged when it
// was not factory-merge (a human in Forgejo); Refusal is why it was
// refused; Failed why it could not be tried (the approval stands).
type MergeResult struct {
	Merged  bool
	By      string
	Refusal string
	Failed  string
	// Conflict: the refusal is a pull request that no longer merges into main
	Conflict bool
	// Branch is the branch that conflicts, "" for the one the pull request merges into
	Branch string `json:",omitempty"`
	// RedHead: the refusal is a head whose checks are not green; the
	// approval stays, and only a change request sends the task back
	RedHead bool
	// MovedHead: the refusal is a head the agent moved past its gates;
	// the granted approval is void and the workflow asks again on the
	// new head
	MovedHead bool
	// Paused: why a pause holds the merge now, the move of a part or a red main; the workflow
	// waits and merges again
	Paused string
}

// MergeUser is the dedicated Forgejo user the Merge activity merges as.
const MergeUser = "factory-merge"

// AutoApprover stands for the approver of a merge the project's merge rule
// auto decided: no human approved it.
const AutoApprover = "merge rule auto"

// UnreviewedMergeError refuses the project agent's approval of a merge
// whose review or audit did not run since the card's newest push.
type UnreviewedMergeError struct{ Stages []string }

func (e *UnreviewedMergeError) Error() string {
	return "The " + strings.Join(e.Stages, " and the ") + " did not run, so the project agent cannot approve this merge."
}
