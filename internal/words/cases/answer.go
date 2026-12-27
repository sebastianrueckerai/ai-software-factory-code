package cases

// AsWritten is file_card's box a human ticks to file a brief the filing
// door refused as it stands, marked unchecked, as the New task form's File
// as written does.
const AsWritten = "as_written"

// The answers that are no action of the table: a human card's own choices,
// a plan's decisions, a resource's, and the tools of every card.
const (
	AnswerSteer       = "steer"
	AnswerEditBrief   = "edit_brief"
	AnswerAccent      = "accent"
	AnswerThread      = "thread"
	AnswerHold        = "hold_card"
	AnswerRelease     = "release_hold"
	AnswerConfirmPlan = "confirm"
	AnswerRevisePlan  = "revise"
	AnswerPlanChoice  = "plan_answer"
	AnswerApprove     = "approve"
	AnswerDeny        = "deny"
	AnswerFundChat    = "fund_chat"
	AnswerSkipRun     = "skip_run"
	AnswerNeedsMe     = "needs_me"
	AnswerRunNow      = "run_now"
	AnswerKeepHoldout = "keep_holdout"
	AnswerDropHoldout = "drop_holdout"
	AnswerDropAndEnd  = "drop_promises"
	AnswerClosePlan   = "close_plan"
)

// KeyPark is the key of the Not now with no note field.
const KeyPark = ActNote + "/" + variantPark

// The variants of the vocabulary: the form of an action for one class of
// card.
const (
	variantPark     = "park"
	VariantDone     = "done"
	VariantNoted    = "noted"
	VariantDismiss  = "dismiss"
	VariantPlanWait = "plan_wait"
	VariantRoll     = "roll"
	VariantFollow   = "follow"
	VariantThaw     = "thaw"
	VariantRepair   = "repair"
	VariantOverrule = "overrule"
	VariantOwnWords = "own_words"
	VariantHeld     = "held"
	VariantOffMain  = "off_main"
	VariantPlan     = "plan"
	VariantKeepOpen = "keep_open"
	VariantIssue    = "issue"
	VariantUndo     = "undo"
	VariantAlone    = "alone"
	VariantFile     = "file"
	VariantOpen     = "open"
	VariantAgain    = "again"
	VariantKept     = "kept"
	VariantStarted  = "started"
	VariantTests    = "tests"
)
