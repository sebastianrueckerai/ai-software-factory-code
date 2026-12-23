package stepnames

// Signals the webhook intake delivers to a task's workflow.
const (
	SignalPRMerged         = "pr_merged"
	SignalPRClosed         = "pr_closed"
	SignalChangesRequested = "changes_requested"
	SignalIssueClosed      = "issue_closed"
	// SignalHumanComment is a non-bot comment on the task's issue; it
	// answers an escalation when it is newer than the escalation comment.
	SignalHumanComment = "human_comment"
	// SignalApproved is the console's approve (ApproveMerge), sent after
	// the human's APPROVED review is on the pull request, or with none
	// when the project agent decided (Author ChatUser): the workflow merges
	// as factory-merge.
	SignalApproved = "approved"
	// SignalPosterComment is the issue author's comment when they cannot
	// write the repository: it answers an information request newer than
	// it, never an escalation.
	SignalPosterComment = "poster_comment"
	// SignalAnswerWhole is the console's notice that issue comment Comment,
	// which its answer box posted, is a whole answer: the wait it answers
	// resumes once it took that comment, with no quiet window.
	SignalAnswerWhole = "answer_whole"
	// SignalRollFolded is the roller's notice that newer images were
	// folded into a roll task: it wakes the approval wait and
	// is never a finding.
	SignalRollFolded = "roll_folded"
	// SignalRerunChecks is the console's re-run of a factory pull request
	// card's red checks: the approval wait runs
	// them again on an empty commit and asks again with what they say.
	SignalRerunChecks = "rerun_checks"
	// SignalStaleNudge is the stale sweep's wake-up of a live-status card
	// quiet for the stale window: SignalWithStart starts a workflow that
	// died; a live one has no handler and drops it.
	SignalStaleNudge = "stale_nudge"
	// SignalImageReady is the imager's wake of a card parked on an image:
	// TaskSignal's Image, Refusal and At, the park's
	// created_at, which tells its own park from an earlier one.
	SignalImageReady = "image_ready"
	// SignalToPlan asks a running direct card to go to the planner, its
	// payload a PlanSwitch: the lifecycle takes it before its next session.
	SignalToPlan = "to_plan"
	// SignalCompanionLanded is the chain poller's wake of a card held at
	// its approval on a companion pin: the companion
	// reached its pin, so the gates read again and the merge can go.
	SignalCompanionLanded = "companion_landed"
	// SignalPolicyLoaded is the policy loader's wake of a card waiting on
	// a cap: a new policy version is in force.
	SignalPolicyLoaded = "policy_loaded"
	// SignalProviderRetry is the retry switch's wake of every card holding
	// a provider-limit wait: the gateway's hold cleared, so the next
	// session is the probe.
	SignalProviderRetry = "provider_retry"
	// SignalCaseResolved is Act's notice that the run's case is answered:
	// TaskSignal's Case. A run with no receiver for it drops it.
	SignalCaseResolved = "case_resolved"
	// SignalCaseFaced is the notice of the comment of the human face of the
	// run's case, sent whenever a rung's climb posts it: a trip that rung 1
	// held returned no comment, and for any other the run holds it already
	// and ignores the signal. TaskSignal's Case carries the case id and the
	// comment (versionCaseFaced).
	SignalCaseFaced = "case_faced"
	// SignalHeld is a human's hold of a running card that has no live
	// session: a wait that holds the card's slot ends, and the card parks
	// before its next session.
	SignalHeld = "held"
	// SignalAskAgain is the heal pass's wake of a card at its approval
	// whose newest merge request was superseded with none after it: the
	// wait asks again, on the branch's head when it moved.
	SignalAskAgain = "ask_again"
)

// SignalQueueTurn wakes a task waiting in the merge queue: the entry ahead
// of it left.
const SignalQueueTurn = "queue_turn"

const (
	// SignalSlotFree wakes a card waiting queued to resume: a slot may be
	// free for it.
	SignalSlotFree = "slot_free"
)
