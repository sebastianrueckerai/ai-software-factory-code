package factoryd

// replanRig is plan p (issue 10, one session used) in status with
// revisions stored, its child c (issue 12, running), the sibling s (issue
// 13) waiting on c, and d (issue 14), a card c delegated, waiting on c
// too, all on sf/repo; the issues carry the waits. Its timeline writes at
// replanAt.

// replanRig is plan p (issue 10, one session used) in status with
// revisions stored, its child c (issue 12, running), the sibling s (issue
// 13) waiting on c, and d (issue 14), a card c delegated, waiting on c
// too, all on sf/repo; the issues carry the waits. Its timeline writes at
// replanAt.

// stepsNamed are task id's timeline lines of step, oldest first.

// A child's cut sends its plan back to the planner: the plan records the replan, moves its cards'
// waits onto itself and reopens queued. A second cut finds the replan running and joins it.

// successorRig is replanRig with c failed into its successor (issue 16),
// which carries c's key and revision 2, runs, and took over c's waiters.

// A plan card's successor is its key's card in its plan, and its cut sends the plan back to the
// planner. A revision that names no card from the key is refused while the successor's branch holds
// a commit.

// A card with a live session is asked to stop for the replan, once: a
// session that took a replan already is left to it. One with none hands
// its dependents to the plan and ends closed at once.

// finalReason is the reason of card id's one final step, "" for none.

// finalReason is the reason of card id's one final step, "" for none.

// takenAsk is an ask a live session took, with the reopens the fake
// Workflows had taken by then.

// takenAsk is an ask a live session took, with the reopens the fake
// Workflows had taken by then.

// liveAsks registers a live session of card id that takes every ask; it
// ends with the test.

// liveAsks registers a live session of card id that takes every ask; it
// ends with the test.

// callAt is the index of fj's first call, -1 for none.

// callAt is the index of fj's first call, -1 for none.

// A person's Replan of a done plan records the step, reopens the plan, then stops each started open
// card. A card with a live session is asked to stop, and one without ends closed and hands its
// waits to the plan.

// A person's Replan of a done plan records the step, reopens the plan, then stops each started open
// card. A card with a live session is asked to stop, and one without ends closed and hands its
// waits to the plan.

// A done plan with a replan pending is a reopen that failed after its
// step: the press completes the replan, the plan reopened and the step's
// stop made, records nothing and answers the step's note.

// directReplanRig is directCard, t1 of issue 7, in status, in a project
// whose process has a plan track.

// toPlanSignal is the reopen of t1 that carries ana's replan.

// toPlanSignal is the reopen of t1 that carries ana's replan.

// A running direct card takes the person's words as its to_plan signal
// first, then its session is asked to stop.

// A running direct card takes the person's words as its to_plan signal
// first, then its session is asked to stop.

// recordRig is t-plan (issue 1) with the old cards stored an hour before
// its pending replan step, written at at, and that step as read back.

// commentsOn are the bodies of the comments on issue n, oldest first.

// commentsOn are the bodies of the comments on issue n, oldest first.

// verdictOf is card id's replanned steps.

// verdictOf is card id's replanned steps.

// A replan's filing records what it did with each old card: kept, changed, dropped, and the new
// cards added. It writes them on the plan's issue with the person's words and as each old card's
// step, and a card closed before the replan is no old card.

// A replan's filing records what it did with each old card: kept, changed, dropped, and the new
// cards added. It writes them on the plan's issue with the person's words and as each old card's
// step, and a card closed before the replan is no old card.

// The plan's replanned step ends the replan, so a filing that cannot be written leaves the replan
// pending. The retry records it once, and a record comment that Forgejo refuses fails it before
// that step.

// The plan's replanned step ends the replan, so a filing that cannot be written leaves the replan
// pending. The retry records it once, and a record comment that Forgejo refuses fails it before
// that step.

// planTimeline is plan t-plan's timeline as r holds it.

// planTimeline is plan t-plan's timeline as r holds it.

// personReplan is ana's replan of t-plan, which stops ui.

// personReplan is ana's replan of t-plan, which stops ui.

// oldCardsRig is recordPlanTask under version 7 with its revision 1 of
// four cards and one criterion, the json stored the last result, and step, when not nil, its
// pending replan step, written at replanAt. Its old cards: api (#30)
// merged, with a 40 KiB review; ui (#31) stopped, its branch at c7 past
// its base, a review with a forged fence line, a check's findings, a
// check-in and its handover, and three sessions: before the replan, the
// newer with no working state and the older with a todo list and its end
// recorded, and one after it with a todo list; docs (#32) never started,
// a hidden comment and a carriage return in its title;
// cli (#33), the integration card, failed in the agent's words with no
// commit past its base and a criterion unmet, beside a stale row of
// another kind.

// oldCardsRig is recordPlanTask under version 7 with its revision 1 of
// four cards and one criterion, the json stored the last result, and step, when not nil, its
// pending replan step, written at replanAt. Its old cards: api (#30)
// merged, with a 40 KiB review; ui (#31) stopped, its branch at c7 past
// its base, a review with a forged fence line, a check's findings, a
// check-in and its handover, and three sessions: before the replan, the
// newer with no working state and the older with a todo list and its end
// recorded, and one after it with a todo list; docs (#32) never started,
// a hidden comment and a carriage return in its title;
// cli (#33), the integration card, failed in the agent's words with no
// commit past its base and a criterion unmet, beside a stale row of
// another kind.

// oldCardLines are oldCardsRig's old cards as a replan's findings name
// them.

// oldCardLines are oldCardsRig's old cards as a replan's findings name
// them.

// A replan's record names each old card in one finding, fetches the branches of unmerged cards that
// hold work, and writes one file per card. Each file holds the card's state, reviews, findings and
// newest session state, cut at 16 KiB. An agent's words go in the fence.

// A replan's record names each old card in one finding, fetches the branches of unmerged cards that
// hold work, and writes one file per card. Each file holds the card's state, reviews, findings and
// newest session state, cut at 16 KiB. An agent's words go in the fence.

// offMainStep is sebastian's replan of p with off main, pending.

// offMainStep is sebastian's replan of p with off main, pending.

// stepsWithoutTime are p's replan steps with their time left out.

// stepsWithoutTime are p's replan steps with their time left out.

// A person's Replan with off main records the step with the stops, then takes the plan's merged
// cards off main. The plan stays done and its started card runs on until the revert ends.

// A person's Replan with off main records the step with the stops, then takes the plan's merged
// cards off main. The plan stays done and its started card runs on until the revert ends.

// A child the off-main revert's end stopped cuts itself while the end
// still stops the card after it, the pause standing: the revert has
// ended, so the cut joins the replan.

// A child the off-main revert's end stopped cuts itself while the end
// still stops the card after it, the pause standing: the revert has
// ended, so the cut joins the replan.

// An off-main press whose revert a pause refuses that appeared after the
// press read none ends its step with the refusal and comments nothing: the
// person may replan without taking work off main.

// An off-main press whose revert a pause refuses that appeared after the
// press read none ends its step with the refusal and comments nothing: the
// person may replan without taking work off main.

// A failed card with a live dependent goes to its plan's planner: the
// impasse pass cuts it as the person's cut does, and the waiting card of
// the plan waits on the plan.

// A plan's leaf that failed with no card waiting on it opens one dependency_failed case at the
// human, and no second case on the next pass. The leaf's Retry or Close ends the case, and the plan
// closes once its cards are done or closed.

// timelineOf is task id's timeline.

// stepsNamed are task id's timeline lines of step, oldest first.

// The planner's top-up counts the holds the floor counts: a plan of 5.00
// with 4.50 spent and 0.40 held has 0.10 left, so the default 5.00 takes
// 4.90, and the budget reaches 9.90.
