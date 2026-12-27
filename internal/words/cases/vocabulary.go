package cases

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// Vocabulary is every answer a face may offer: one row per action a human
// may pick, plus the named variants of a card class. No label exists
// outside it, but the words an agent or the planner offered.
var Vocabulary = []Answer{
	{Action: ActResume, Label: "Run one more session", Effect: "Starts the next session on the card's model."},
	{Action: ActContinue, Label: "Go on with my note", Effect: "Starts a session that reads your note first.",
		Fields: []Field{RequiredNote("Your note", "What the session should know or do first")}},
	{Action: ActContinue, Variant: VariantOwnWords, Label: "Answer in my words", Effect: "Sends your words to the agent as its answer.",
		Fields: []Field{RequiredNote("Your answer", "The answer the agent needs")}},
	{Action: ActHandover, Label: "Switch the model", Effect: "Starts the next session on the model you pick.",
		Fields: []Field{{Name: "model", Label: "Model", Kind: FieldChoice, Default: Fixed("stronger"),
			Options: []Option{{"stronger", "A stronger model"}, {"same", "The same model"}, {"cheaper", "The cheapest model"}}}}},
	{Action: ActReverify, Label: "Check the work again", Effect: "Runs the review and the checks again on the same code."},
	{Action: ActReverify, Variant: VariantOverrule, Label: "Overrule the review", Effect: "Ends the review's findings for good, and checks the work again where the card waits.",
		Fields: []Field{RequiredNote("Your reason", "Why the review's findings do not hold")}},
	{Action: ActRerunChecks, Label: "Run the failed checks again", Effect: "Runs the red checks again on the same code."},
	{Action: ActWaitChecks, Label: "Wait for the checks", Effect: "Waits once more for the checks. No session runs."},
	{Action: ActMergeRevert, Label: "Merge the revert", Effect: "Makes and merges the revert once more, then waits for the previous images to run."},
	{Action: ActKeepRoll, Label: "Keep the roll", Effect: "Closes the revert's pull request. The roll's images stay live and the card ends done."},
	{Action: ActConfirmAudit, Label: "Clear the audit's findings", Effect: "Marks the findings you tick as safe test data and checks the work again.",
		Fields: []Field{{Name: "findings", Label: "The findings to clear", Kind: FieldCheck, Required: true, Hint: "Tick at least one finding to clear"},
			RequiredNote("Your reason", "Why the findings are safe")}},
	{Action: ActExtend, Label: "Give more room", Effect: "Gives the card more sessions' worth of time and money, and it goes on.",
		Fields: []Field{{Name: "sessions", Label: "Sessions' worth", Kind: FieldNumber, Default: roomSessions, Min: 1, Max: MaxRoomSessions},
			{Name: "money", Label: "Money", Kind: FieldCheck, Default: roomMoney}, optionalNote("A note for the next session")}},
	{Action: ActSuccessor, Label: "Start a fresh card on this work", Effect: "Ends this card. A new card goes on from its branch with a full budget."},
	{Action: ActSuccessor, Variant: VariantRepair, Label: "File a new repair card", Effect: "Files a new repair card with your note as its first line. The merge queue stays paused until main is green."},
	{Action: ActRetry, Label: "Try the failed card again", Effect: "Files the failed card again as a new card."},
	{Action: ActRetry, Variant: VariantRoll, Label: "Try the roll again", Effect: "Starts the image roll again."},
	{Action: ActRetry, Variant: VariantFollow, Label: "Try the move again", Effect: "Opens a new pull request for the same versions and closes this card."},
	{Action: ActRetry, Variant: VariantThaw, Label: "Retry now", Effect: "Ends the freeze now. The waiting cards call the provider again, and a new limit makes them wait until its reset."},
	{Action: ActReplan, Label: "Send back to the planner", Effect: "The planner cuts this work into cards again.",
		Fields: []Field{optionalNote("A note for the planner")}},
	{Action: ActReplan, Variant: VariantHeld, Label: "Send back to the planner", Effect: "The planner plans the plan again on top of what is merged."},
	{Action: ActReplan, Variant: VariantOffMain, Label: "Take the plan off main", Effect: "Reverts the plan's merged cards, then the planner plans it again."},
	{Action: ActClose, Label: "End the card", Effect: "Ends the card and closes its issue. Nothing more runs.",
		Fields: []Field{optionalNote("A note on why")}},
	{Action: ActClose, Variant: VariantDone, Label: "I did it", Effect: "The factory does not check this. The card closes."},
	{Action: ActHandBack, Label: "I cannot do this", Effect: "This card ends, and the planner plans the whole plan again with your note. The plan's other running cards go on unless the new plan drops them.",
		Fields: []Field{RequiredNote("What stops you", "One line for the planner: what keeps you from doing it")}},
	{Action: ActClose, Variant: VariantNoted, Label: "Noted", Effect: "Ends this notice."},
	{Action: ActClose, Variant: VariantIssue, Label: "Close the issue", Effect: "Closes the card's issue."},
	{Action: ActClose, Variant: kernel.SourceScreening, Label: "End the screening", Effect: "Ends the screening. You then decide whether an agent may work on this card."},
	{Action: ActClose, Variant: kernel.SourceProver, Label: "End the proof writing", Effect: "Ends the proof writing. The plan goes on without its tests."},
	{Action: ActClose, Variant: VariantDismiss, Label: "End the card", Effect: "Ends the card and stops watching the chain until main moves."},
	{Action: ActClose, Variant: VariantPlanWait, Label: "End the failed card", Effect: "Ends the failed card. The plan goes on without it.",
		Fields: []Field{optionalNote("A note on why")}},
	{Action: ActApproveMerge, Label: "Merge it", Effect: "Merges the pull request."},
	{Action: ActDenyMerge, Label: "Send it back", Effect: "Returns the pull request to its agent with your note.",
		Fields: []Field{RequiredNote("What to change", "What the agent should change")}},
	{Action: ActDenyMerge, Variant: "reject", Label: "Reject and close it", Effect: "Closes the pull request. The card ends.",
		Fields: []Field{RequiredNote("Your reason", "Why the change should not land")}},
	{Action: ActSetDependency, Label: "Make it wait for a card", Effect: "The card starts after the card you name ends.",
		Fields: []Field{{Name: "depends_on", Label: "The card to wait for", Hint: "a card number", Kind: FieldText, Required: true}}},
	{Action: ActRemoveDependency, Label: "Stop waiting for a card", Effect: "The card no longer waits for the card you name.",
		Fields: []Field{{Name: "depends_on", Label: "The card to stop waiting for", Kind: FieldText, Default: openDependency}}},
	{Action: ActFileCard, Label: "File the cause as its own card", Effect: "Files a new card for the cause. This card waits for it.",
		Fields: []Field{{Name: "title", Label: "Title", Hint: "The work, verb first", Kind: FieldText, Required: true},
			{Name: "why", Label: "Why", Hint: "The reason in one sentence", Kind: FieldText, Default: None},
			{Name: "summary", Label: "Summary", Hint: "What gets built and how it is checked", Kind: FieldText, Default: None},
			{Name: "body", Label: "Details", Kind: FieldText, Default: None},
			{Name: AsWritten, Label: "File it as written if the check refuses it", Kind: FieldCheck, Default: None}}},
	{Action: ActRestartPlan, Label: "Start the plan over", Effect: "Ends the plan and files it again with your note.",
		Fields: []Field{RequiredNote("The plan's new shape", "What the new plan should do differently")}},
	{Action: ActAnswerCriteria, Label: "It is met", Effect: "Records the promise as met.",
		Fields: []Field{criterionField()}},
	{Action: ActAnswerCriteria, Variant: "not_met", Label: "It is not met", Effect: "Records the promise as not met. The plan stays open.",
		Fields: []Field{criterionField(), RequiredNote("What is missing", "What the work lacks")}},
	{Action: ActDropPromise, Label: "Drop what cannot pass",
		Effect: "Takes the extra promises whose tests cannot pass off the plan. No test of one runs at the gate, and a card whose branch holds one deletes it.",
		Fields: []Field{holdoutsField}},
	{Action: ActReturnTest, Label: "Send the tests back",
		Effect: "Sends the tests of these extra promises back to the agent that wrote them, with your note. It writes them again, and the review model judges them again.",
		Fields: []Field{holdoutsField, RequiredNote("What to check", "What the test's writer should check in its test")}},
	{Action: ActAnswerCriteria, Variant: "waive", Label: "Drop this promise", Effect: "Takes the promise off the plan.",
		Fields: []Field{criterionField(), RequiredNote("Your reason", "Why the plan no longer needs it")}},
	{Action: ActGrantCriteria, Label: "Build the missing part", Effect: "Files one more card for the open promises."},
	{Action: ActConfirmCriteria, Label: "The work is enough", Effect: "Records every open promise as met by the delivered cards. Drop first the ones you cannot confirm.",
		Fields: []Field{optionalNote("What shows it")}},
	{Action: ActRunCriteria, Label: "Run the tests now", Effect: "Runs the plan's tests on main and records each result."},
	{Action: ActDeployNow, Label: "Deploy now", Effect: "Releases the held production deploy."},
	{Action: ActSettle, Label: "It is fine, go on", Effect: "Ends this notice. Nothing else changes."},
	{Action: ActSettle, Variant: VariantTests, Label: "It is fine, go on", Effect: "Keeps every test this notice names and ends the notice. No test changes.",
		Fields: []Field{holdoutsField}},
	{Action: ActSettle, Variant: VariantNoted, Label: "Noted", Effect: "Ends this notice. Nothing else changes."},
	{Action: ActSettle, Variant: VariantOpen, Label: "Leave the issue open", Effect: "Ends this notice. The issue stays open."},
	{Action: ActSalvage, Label: "Rescue the work into a new card", Effect: "Ends the card's run and starts a new card from its branch."},
	{Action: ActNote, Label: "Not now", Effect: "The card keeps waiting for your answer.", Fields: []Field{optionalNote("A note")}},
	{Action: ActNote, Variant: variantPark, Label: "Not now", Effect: "The card keeps waiting for your answer."},
	{Action: ActNote, Variant: VariantOwnWords, Label: "Answer in my words", Effect: "Posts your answer on the issue as you. The card waits until you end it.",
		Fields: []Field{RequiredNote("Your answer", "The answer, posted on the issue as you")}},
	{Action: AnswerGo, Label: "Have the factory do it", Effect: "Files the work as a card for an agent."},
	{Action: AnswerCheckAgain, Label: "Look again", Effect: "Reads the chain's state again."},
	{Action: AnswerConfirmPlan, Label: "Confirm the plan", Effect: "The plan's cards start."},
	{Action: AnswerRevisePlan, Label: "Ask for changes", Effect: "The planner revises the plan with your note.",
		Fields: []Field{RequiredNote("What to change", "What the plan should do differently")}},
	{Action: AnswerPlanChoice, Variant: VariantOwnWords, Label: "Answer in my words", Effect: "Sends your words to the planner as the answer.",
		Fields: []Field{RequiredNote("Your answer", "The answer the planner needs")}},
	{Action: AnswerApprove, Label: "Approve it", Effect: "Rents the resource at its price."},
	{Action: AnswerDeny, Label: "Refuse it", Effect: "The card goes on without the resource.",
		Fields: []Field{RequiredNote("Your reason", "Why the card should do without it")}},
	{Action: AnswerSteer, Label: "Tell the running session", Effect: "The running session reads your message at its next step.",
		Fields: []Field{RequiredNote("Your message", "What the session should know")}},
	{Action: AnswerHold, Label: "Put on hold", Effect: "The card does not start until you release it, or until the card you name is merged or done.",
		Fields: holdFields},
	{Action: AnswerHold, Variant: VariantStarted, Label: "Put on hold", Effect: "The session stops now and keeps its work. The card waits in Queued until you release it, or until the card you name is merged or done.",
		Fields: holdFields},
	{Action: AnswerHold, Variant: VariantAgain, Label: "Hold again", Effect: "Your new reason and the card you name replace the ones the hold has."},
	{Action: AnswerRelease, Label: "Release the hold", Effect: "The card queues to start again."},
	{Action: AnswerRelease, Variant: VariantStarted, Label: "Release the hold", Effect: "The card goes on from its saved work, ahead of the cards that have not started."},
	{Action: AnswerEditBrief, Label: "Edit the brief", Effect: "Changes the title, why line and summary for the agent and the board.",
		Fields: []Field{{Name: "title", Label: "Title", Kind: FieldText, Default: func(f Facts) string { return brief.CardTitle(f.Card) }},
			{Name: "why", Label: "Why", Kind: FieldText, Default: func(f Facts) string { return f.Card.Why }},
			{Name: "summary", Label: "Summary", Kind: FieldText, Default: func(f Facts) string { return f.Card.Summary }}}},
	{Action: AnswerAccent, Label: "Colour", Effect: "Marks the card with a colour.",
		Fields: []Field{{Name: "accent", Label: "Colour", Kind: FieldChoice, Default: func(f Facts) string { return f.Card.Accent }, Options: accentOptions()}}},
	{Action: AnswerThread, Label: "Talk about this card", Effect: "Opens a chat thread on this card."},
	{Action: AnswerFundChat, Label: "Add money to the chat", Effect: "Raises the chat's budget for this month. The card closes.",
		Fields: []Field{{Name: "eur", Label: "EUR to add", Kind: FieldMoney, Default: func(f Facts) string { return textutil.EUR(f.Card.BudgetEUR) }}}},
	{Action: AnswerSkipRun, Label: "Skip the next run", Effect: "The routine misses its next run. “Undo the skip” reverses it."},
	{Action: AnswerSkipRun, Variant: VariantUndo, Label: "Undo the skip", Effect: "The routine runs at its next time again."},
	{Action: AnswerNeedsMe, Label: "Give it to me", Effect: "The routine files its card for you."},
	{Action: AnswerNeedsMe, Variant: VariantAlone, Label: "Let it run alone", Effect: "The routine files its card for an agent."},
	{Action: AnswerNeedsMe, Variant: VariantFile, Label: "Follow the file", Effect: "The routine files its card as its file says."},
	{Action: AnswerRunNow, Label: "Run it now", Effect: "Runs the routine now."},
	{Action: AnswerKeepHoldout, Label: "Keep it", Effect: KeptPromise},
	{Action: AnswerDropHoldout, Label: "Drop it", Effect: "The promise leaves the plan."},
	{Action: AnswerDropHoldout, Variant: VariantKept, Label: "Drop it", Effect: "The kept promise leaves the plan: no test of it is written or run.",
		Fields: []Field{RequiredNote("Why it goes", "What makes the promise wrong")}},
	{Action: ActSettle, Variant: VariantKeepOpen, Label: "Keep the plan open", Effect: "The plan stays open and holds production deploys until an approver closes it."},
	{Action: AnswerDropAndEnd, Label: "Drop them and close", Effect: "Drops the open promises with your reason and closes the plan, so production deploys go on.",
		Fields: []Field{RequiredNote("Your reason", "Why the plan no longer needs them")}},
	{Action: AnswerClosePlan, Label: "Close the plan now", Effect: "Closes the plan now, so production deploys go on."},
}

// noteField is the field of an answer that takes the human's note.
const noteField = "note"

// KeptPromise is what keeping an extra promise does, as the human's Keep
// it and the agent's keep read it.
const KeptPromise = "The prover writes its hidden test, which no card's brief carries, and the gate on the stage's last card runs it. A red one opens to that card's builder."

func optionalNote(label string) Field {
	return Field{Name: noteField, Label: label, Kind: FieldText, Default: None}
}

func RequiredNote(label, hint string) Field {
	return Field{Name: noteField, Label: label, Hint: hint, Kind: FieldText, Required: true}
}

func None(Facts) string { return "" }

// holdoutsField is the ask's extra promises by number, which the page
// fixes: the press names every one.
var holdoutsField = Field{Name: "holdouts", Kind: FieldFixed, Default: func(f Facts) string {
	return strings.Trim(fmt.Sprint(f.Holdouts), "[]")
}}

func Fixed(v string) func(Facts) string { return func(Facts) string { return v } }

// holdFields are the fields of Put on hold.
var holdFields = []Field{RequiredNote("Why it waits", "The reason, which the board shows on the card"),
	{Name: "release", Label: "The card that releases it", Hint: "An issue number, or empty to release it yourself", Kind: FieldText, Default: None}}

func criterionField() Field {
	return Field{Name: "criterion", Label: "The promise", Hint: "The promise's name", Kind: FieldText, Required: true}
}

// accentOptions are the colours a card may wear, and none.
func accentOptions() []Option {
	out := []Option{{"", "none"}}
	for _, a := range kernel.Accents {
		out = append(out, Option{a, a})
	}
	return out
}

// ProposedRoom is the room a proposal on f asks for, false for none.
func ProposedRoom(f Facts) (RoomAsk, bool) {
	if f.Recommend.Action != ActExtend {
		return RoomAsk{}, false
	}
	ask, _, why := Resolution{Action: ActExtend, Args: f.Recommend.Args}.RoomAsk()
	return ask, why == ""
}

// roomCount is the count a room opens at: the proposal's, else 1.
func roomCount(f Facts) int {
	if ask, ok := ProposedRoom(f); ok {
		return ask.Sessions
	}
	return 1
}

func roomSessions(f Facts) string { return strconv.Itoa(roomCount(f)) }

// roomMoney ticks a room's money as the proposal asks, else when the card
// lacks money for a room of 1.
func roomMoney(f Facts) string {
	ask, ok := ProposedRoom(f)
	if !ok {
		ask.Money = RoomFor(f.CaseFacts, 1, true).EUR > 0
	}
	if ask.Money {
		return "yes"
	}
	return ""
}

// openDependency is the one dependency the card still waits for, "" for none
// or several.
func openDependency(f Facts) string {
	var open []DepFact
	for _, d := range f.Dependencies {
		if !kernel.Final(d.Status) || d.Status == "failed" || d.Status == "closed" {
			open = append(open, d)
		}
	}
	if len(open) != 1 || open[0].Issue == 0 {
		return ""
	}
	return fmt.Sprintf("#%d", open[0].Issue)
}

// EndSentence is s ending in a full stop, a question or an exclamation.
func EndSentence(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || strings.ContainsAny(s[len(s)-1:], ".?!") {
		return s
	}
	return s + "."
}

// ChoiceValue is the value a human card's choice of answer a posts.
func ChoiceValue(a Answer) string {
	switch a.Key() {
	case KeyPark:
		return AnswerPark
	case ActClose + "/" + VariantDismiss:
		return AnswerDismiss
	case ActClose + "/" + VariantDone:
		return AnswerDone
	case ActClose + "/" + VariantNoted:
		return AnswerNoted
	case ActRetry + "/" + VariantRoll:
		return AnswerRetryRoll
	case ActRetry + "/" + VariantFollow:
		return AnswerRetryFollow
	}
	return a.Action
}

// choiceOf is the stored choice of the answer key names, as a human card's
// question offers it; ok is false for a key the vocabulary lacks.
func choiceOf(key string) (QuestionChoice, bool) {
	a, ok := AnswerOf(key)
	if !ok {
		return QuestionChoice{}, false
	}
	return QuestionChoice{Value: ChoiceValue(a), Label: a.Label}, true
}
