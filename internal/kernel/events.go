package kernel

// EventEditFailed is factoryd's record of a card editor that failed: the
// card keeps the face code composed.
const EventEditFailed = "edit_failed"

// The ways an event reached the factory (one event whatever
// the input): a human's button in the console, the project agent's chat,
// factoryd itself, or a webhook delivery.
const (
	ViaButton   = "button"
	ViaChat     = "chat"
	ViaFactoryd = "factoryd"
	ViaWebhook  = "webhook"
	// ViaConsole is the documents' editor: a human's save in the
	// console, neither a button nor the chat (roadmap 277)
	ViaConsole = "console"
)

// The kinds a human's action in the console leaves behind, one per
// action whether a button or the project agent's tool ran it; factoryd's
// own events follow below.
const (
	EventCardFiled            = "card_filed"
	EventQuestionAnswered     = "question_answered"
	EventPlanQuestionAnswered = "plan_question_answered"
	EventHoldoutDecided       = "holdout_decided"
	EventPlanChangesRequested = "plan_changes_requested"
	EventCardRetried          = "card_retried"
	EventMergeApproved        = "merge_approved"
	EventMergeDenied          = "merge_denied"
	EventAlertVerdict         = "alert_verdict"
	EventResourcePromoted     = "resource_promoted"
	EventResourceReleased     = "resource_released"
	EventProjectFiled         = "project_filed"
	EventProjectMerged        = "project_merged"
	EventAccentSet            = "accent_set"
	EventCardCommented        = "card_commented"
	EventCommentDeleted       = "comment_deleted"
	EventCardSteered          = "card_steered"
	EventGithubExportSet      = "github_export_set"
	EventGithubExportRemoved  = "github_export_removed"
	EventGithubSynced         = "github_synced"
	EventMemberInvited        = "member_invited"
	EventCardClosed           = "card_closed"
	EventCardEdited           = "card_edited"
	EventSessionGranted       = "session_granted"
	EventDependencySet        = "dependency_set"
	EventCardReplanned        = "card_replanned"
	EventCardFunded           = "card_funded"
	// EventFreezeRetried is the retry press on a freeze card, a human's or
	// the project agent's, which cleared its class's hold: detail
	// {"class", "closed", the freeze cards it closed, "woken" of "frozen",
	// the frozen cards it woke}.
	EventFreezeRetried = "freeze_retried"
	// EventCardHeld is a hold put on a card, or put on it again, by a human, or
	// by factoryd until the work it took off main is back:
	// detail {"reason", and "release", the release card's issue, when it
	// names one}.
	EventCardHeld = "card_held"
	// EventCardHoldEnded is a card's hold ended: by a human's release,
	// detail {"reason"}; as factoryd's row by its release card, detail
	// {"release", "status"}; or by the card's own move to a final status
	// or the human lane, detail {"reason", "card_status"}.
	EventCardHoldEnded = "card_hold_ended"
	// EventCardHoldStranded is factoryd's row on a held card whose release
	// card ended failed or closed and so releases nothing, once per hold
	// and end, which the Poker tells the human: detail {"release_task",
	// "release", the release card's name and its plan's, "release_issue",
	// "status"}.
	EventCardHoldStranded = "card_hold_stranded"
	// EventCardExtended is a raise of a card's session cap and agent-time
	// cap, the starts and the time of Give more room, whose money a
	// card_funded row holds: detail {"sessions", "agent_time_s",
	// "amount_eur", "from_eur", "to_eur"}.
	EventCardExtended = "card_extended"
	// EventChatFunded is an approver's raise of a project's chat task's
	// monthly budget, the console's Fund the chat: detail {"from_eur",
	// "to_eur", "amount_eur", "reason"}.
	EventChatFunded = "chat_funded"
	// EventRoutineSkipped is a Skip once set or, with undo, cleared:
	// detail {"project", "routine", "undo"}.
	EventRoutineSkipped = "routine_skipped"
	// EventRoutineNeedsMe is the live toggle set or, with undo, cleared:
	// detail {"project", "routine", "undo", "needs_me"}.
	EventRoutineNeedsMe = "routine_needs_me"
	// EventRoutineRunNow is a Run now: detail {"project", "routine",
	// "outcome"}, the run's outcome or "pending" when none came in time.
	EventRoutineRunNow = "routine_run_now"
	// EventRoutineWritten is a routine created or changed in its
	// project's file: detail {"project", "routine", "created"}.
	EventRoutineWritten = "routine_written"
	// EventRoutineDeleted is a routine taken out of its project's file:
	// detail {"project", "routine"}.
	EventRoutineDeleted = "routine_deleted"
	// EventRoutineRan is a project routine's run reaching its outcome:
	// detail {"project", "routine", "run", "outcome", "schedule"}, with
	// "note" when the run has one and "poke", the inbox's words, when the
	// run tells the inbox, which the Poker writes.
	EventRoutineRan = "routine_ran"

	// EventDocWritten is one write of a document through the door,
	// whatever wrote it: the chat's write_doc, a close-out, the human's
	// save in the console's editor. Detail {"path", "hash", "commit"}.
	EventDocWritten = "doc_written"
)

// EventTaskStatus is factoryd's own record of a task's status or gate
// after the store changed either: detail {"status", "gate"}.
const EventTaskStatus = "task_status"

// StepStageSkipped is the timeline step of a stage that does not run for
// the task, and EventStageSkipped the events row beside it. Detail
// {"stage", "reason"}.
const (
	StepStageSkipped  = "stage_skipped"
	EventStageSkipped = "stage_skipped"
)

// EventSessionStep is one event of a running session, a tool call's
// start and the reasoning so far of a model call in flight among them:
// published on the bus for the drawer's Session tab, never stored, as the
// session's transcript is its record. Detail {"session", "step"}, step
// the harness.Event.
const EventSessionStep = "session_step"

// EventQuestionAsked is factoryd's record of an escalation, the question
// question_answered answers: detail {"question", "comment", "source",
// "reason", and "choices" when the agent offered any}; source and
// reason name the case the ask opens (caseKindOf). "settled" carries the
// answer factoryd gave as it asked (an identical plan re-file's
// confirmation): such an ask pokes and wakes no one.
const EventQuestionAsked = "question_asked"

// EventAnalysisAttached is the chat agent's record of what it found about
// an ask (the main agent concept): detail {"found", "source": "agent",
// and "recommendation" when it offers one}. The spine is append-only, so
// the analysis is its own row; the ask's own event stays what it was.
const EventAnalysisAttached = "analysis_attached"

// EventQuestionWithdrawn is factoryd's record of an escalation it
// withdrew unanswered, the head it asked about gone back to the agent:
// detail {"question", "comment", "reason"}.
const EventQuestionWithdrawn = "question_withdrawn"

// EventIssueClosed is the webhook's record of an ended card's issue
// closed, by its closer: detail {"issue"}. The monitor reads it, so the
// case that asks the issue closed ends with it.
const EventIssueClosed = "issue_closed"

// EventIssueClosedWithoutWriteAccess is factoryd's note, once per close, that
// the actor, a user who cannot write the repository, closed a live card's
// issue and the close ended nothing: detail {"issue"}.
const EventIssueClosedWithoutWriteAccess = "issue_closed_without_write_access"

// EventFreezeIssueRefused is factoryd's record that Forgejo refused a
// freeze card's issue for good, a deleted issue or a 4xx, so the card is
// given up and the class's next arm files a new one: detail {"class",
// "issue", "error"}.
const EventFreezeIssueRefused = "freeze_issue_refused"

// EventPlanReplanned is factoryd's record of a replan's revision filed on
// its plan: detail {"revision", "kept", "changed", "dropped", "added",
// "origin", "by", "comment"}, the old cards' fates and the new cards
// without a from, and who asked: a person, or the cut of a card; a stage
// turn's: {"revision", "origin": "stage", "stage"}. Each card a filing
// files has its own row: {"revision", "origin", "card", "key", "stage"}.
// stage is the place of the stage the filing cuts, 1 for the first.
const EventPlanReplanned = "plan_replanned"

// EventPlanRevision is the row of a planner session's filed revision.
const EventPlanRevision = "plan_revision"

// EventPlanPart is the row of a planner step's part stored before its
// plan files, the spec or the criteria: detail {"step"}.
const EventPlanPart = "plan_part"

// EventPlanItem is the row of an item a planner's draft tool stored or
// dropped: detail {"step", "kind", "id", "op": put or drop, "findings"},
// the count of the item's findings, and a drop's "reason".
const EventPlanItem = "plan_item"

// EventStageStarted is the row of a plan's next stage that factoryd
// started: its running stage was done, every criterion met or waived:
// detail {"stage", "revision"}.
const EventStageStarted = "stage_started"

// EventPlanRefused is the row of a plan factoryd refused: a planner
// step's hand-in, or the filing of a stored revision's cards (step
// "filing"): detail {"step", "findings"}.
const EventPlanRefused = "plan_refused"

// EventChatBudgetSpent is factoryd's record, on a project's chat task of
// the month, of the judgment budget being spent: the gateway refusing a
// chat call for that task's own budget (refused_budget), or a case that
// went to the human unjudged for it. Detail {"budget_eur", "spent_eur",
// "suggest_eur"}: the budget it stopped at, the spend then and the fund
// the chat offers (SuggestFund). The chat stands while the task's budget is not above
// budget_eur, until a fund or the policy's raise or the month's turn. The
// poke it raises asks at the needs-you level.
const EventChatBudgetSpent = "chat_budget_spent"

// EventChatTokenMade and EventChatTokenRevoked are the console's record of
// a human making or revoking a chat token: detail {"token": {"id", "name"},
// "project"}, the token as a token's stamp names it, and its repository.
const (
	EventChatTokenMade    = "chat_token_made"    // #nosec G101 -- an event kind
	EventChatTokenRevoked = "chat_token_revoked" // #nosec G101 -- an event kind
)

// The pulse's own events, historical kinds: the pulse band the console
// once showed under a project's status line had a cheap model write it,
// and a computation started (pulse_computing) and ended (pulse, detail:
// sentence, bullets, prominent). No code writes them since the band's
// removal, but rows live on in the table, and a project's events list
// leaves them out.
const (
	EventPulseComputing = "pulse_computing"
	EventPulse          = "pulse"
)

// The events (stage11-design.md section 2): the fixed list a later triggers
// block reads. Only task_ended drives behaviour.
const (
	// EventCaseClimbed records a case's hand to rung 2, the factory
	// agent's wake: detail {"case_id", "rung", "kind", "problem"}.
	EventCaseClimbed = "case_climbed"
	// EventAutonomyChanged records a project's autonomy level or queue
	// cap change (roadmap 239): detail {"from", "to", "queue_cap"}.
	EventAutonomyChanged = "autonomy_changed"
	// EventIntakeChanged records a project's intake switch (the chat
	// header's): detail {"from", "to"} with the words open and closed —
	// closed stops exactly the roadmap pull, every other filing still files.
	EventIntakeChanged     = "intake_changed"
	EventCardCreated       = "card_created"
	EventTaskEnded         = "task_ended"
	EventPullRequestMerged = "pull_request_merged"
	EventAllChildrenDone   = "all_children_done"
	// the model tier's measurements (roadmap 222, item 5): an answered
	// session's start with its model and attempt, its push with the minutes since
	// the start, and a switch of the running session's model
	EventSessionStarted = "session_started"
	EventSessionPushed  = "session_pushed"
	EventModelSwitched  = "model_switched"
	// EventCompacted is the harness's own record that it compacted the
	// running session's conversation: detail {"session"}. The bus carries
	// no token figures, so the row is the audit fact alone.
	EventCompacted = "compacted"
	// EventApprovalRequested is factoryd's record of an approval it opened
	// for a card, a merge's or a plan's (roadmap 239): detail {"approval",
	// "kind", and "pr" and "class" for a merge, "revision" and "cards"
	// for a plan}.
	EventApprovalRequested = "approval_requested"
	// EventChatThreadDeleted records a human's hard delete of a chat
	// thread (roadmap 239): the actor is the human, detail {"thread",
	// "messages"}, the thread's number and the rows that went.
	EventChatThreadDeleted = "chat_thread_deleted"
	// EventChatStopped records a human's stop of a chat turn in flight:
	// the actor is the human, detail {"thread"}, the stopped turn's
	// thread.
	EventChatStopped = "chat_stopped"
	// EventCriterionDecided records an approver's decision on a plan's
	// criteria (the spec-intake concept, pieces 7 and 8): detail
	// {"approval", "criteria", "verb"} for a grant (granted) or a
	// confirmation (met), {"approval", "verb"} for a denial (denied), or
	// {"approval", "criterion", "verb", "reason"} for one row: met,
	// not_met or waived.
	EventCriterionDecided = "criterion_decided"
	// EventPlanClosed records a plan's close (the spec-intake concept,
	// piece 8): every criterion met or waived, or, for a plan without
	// criteria, every card done or closed. Detail {"criteria"}, the plan's
	// count, with "backfill": true on a close the schema wrote for a plan
	// that ended before the second rule. A quiet record, no poke.
	EventPlanClosed = "plan_closed"
	// EventCriteriaGateRun records a run of the criteria gate on a done
	// plan whose criteria held no verdict row, on the plan task: detail
	// {"task", "pr", "commit", "outcome", "attempt", "cards", "met"}, pr 0
	// for a run on main's head, cards the plan's revision and the states
	// of its cards it judged (cardsMark), met the criteria the run left
	// met, space-separated, on an outcome after the run, the outcome ran,
	// cut, pending, no_room or started (written before the run), the
	// attempt "1" or "2" (a cut run runs once more). A quiet record, no
	// poke.
	EventCriteriaGateRun = "criteria_gate_run"
	// EventCriteriaJudged records, on a plan's integration or delta card,
	// the head of its pull request the criteria gate judged and wrote the
	// plan's rows for: detail {"pr", "head"}, the head empty when an
	// invariant read another head's checks. The plan's close counts those
	// rows as main's only when the pull request merged at that head
	// (pull_request_merged's "head"). A quiet record, no poke.
	EventCriteriaJudged = "criteria_judged"
	// EventProductionReleased records the end of a project's production
	// hold (roadmap 336), a row of the project: detail {"how", "held_since",
	// "hours"}, how closed when no plan is open on main any more (by
	// factoryd), deploy_now when an approver chose Deploy now (by them, with
	// "commit" and "decider"). A quiet record, no poke.
	EventProductionReleased = "production_released"
	// EventPoolChanged records a project's escalation pool money set or
	// topped up, escalation.pool.eur of its project file: detail {"action",
	// "confirmed_eur", "from_eur", "to_eur", "reason", "pr"}, action set
	// or top_up and pr the pull request that landed it, namespaced by the
	// configuration repository. The set_pool action that
	// writes it takes action, eur and reason; the server owns the
	// baseline — from_eur and to_eur are the pool in force and after,
	// confirmed_eur the amount the human confirmed, a
	// correction of a confirmation carries only the amount — and it
	// reaches the policy through the proposal routes as every write does.
	EventPoolChanged = "pool_changed"
	// EventProofsFiled records one file_proofs call of a plan's prover, or
	// the run at main of its filed tests after its session, on the plan
	// task: detail {"prover", "filing", "proofs": [{"criterion", "path",
	// "suite", "name", "outcome"}], "refusals"}, and for a run "run", its
	// number for the plan revision "revision", the outcome each test's
	// result there and no refusals; a hold-out's entry is
	// {"criterion": "holdout-<idx>", "outcome"} alone, and a refusal names
	// it so; an entry that names no criterion is empty. Never a test's code
	// or its run's output.
	EventProofsFiled = "proofs_filed"
	// EventProofsStored records the store of a prover's filed tests after
	// their run at main, on the plan task: detail {"prover", "commit",
	// "stored": [ids]}, a hold-out by holdoutEntry.
	EventProofsStored = "proofs_stored"
	// EventProofsJudged records the review model's judgment of a plan's
	// stored proofs (judgeProofs): detail "judged", each proof by its id
	// with its judgment and blocker, "climbs", the ids that raise the
	// monitor flag proof_cannot_pass, and "replanned" or "replan_refused"
	// when the criteria the cards cannot meet went back to the planner. An
	// entry of a proof the prover filed again after its repair carries
	// "repairs".
	EventProofsJudged = "proofs_judged"
	// EventProofsNotJudged records a judgment of a plan's stored proofs
	// that got no answer: detail {"reason", "revision"}. maxJudgments of
	// them for one revision end its judgment (judgmentDue).
	EventProofsNotJudged = "proofs_not_judged"
	// EventProofsSentBack records the proofs sent back to the prover, once
	// each: by the judgment, for a broken test or one that asserts what its
	// claim does not say, or by the answer on a plan's ask (return_test):
	// detail {"proofs": [ids], "revision"}, and the answer's "by", each
	// proof by its id alone, a hold-out by holdoutEntry.
	EventProofsSentBack = "proofs_sent_back"
	// EventProofOpened records a stored proof the gate opened, on the gated
	// card and on the plan task: its blind try did not pass, or wrote no
	// artifact even where its test passed, or the proof judgment found its
	// test broken and it had no try. Detail {"criterion", "head",
	// "outcome" (a proof* word, "no artifact", or "broken"), "message" (the
	// output the builder got, or the judgment's reason), "path", "suite", "name", "code",
	// "at_main" and "at_main_output" (the proof's result and output at main
	// when it was filed), and "holdout", the claim with its inputs and
	// expected numbers, for a hold-out}. The test is public from here on.
	EventProofOpened = "proof_opened"
)

// EventClassWoken is the watcher's record, on the events table, that it
// woke a class's frozen cards for the class_resumed row its detail names
// (resumed, the row's id).
const EventClassWoken = "class_woken"

// EventSessionEnd is one session's terminal end on a card (roadmap 336),
// the row the divide-and-conquer panels read. Detail {"session",
// "attempt", "outcome", "started", "ended"}, and "cause" when the death
// was read — no summary, which the timeline line alone keeps. Identity: the session and the attempt, so
// a session a stopped factoryd detached from and its reattached end are
// one fact.
const EventSessionEnd = "session_end"

// EventModelReview is one review call's answer on a head (roadmap 336),
// the row the divide-and-conquer panels read. Detail {"pr", "commit",
// "round", "model", "verdict", "reviewed"} — reviewed false carries
// "reason", the bounded note of the answer that never judged the head;
// no summary, which the timeline line alone keeps. Identity: the card,
// the commit and the round, so two genuine reviews of one head stay two,
// and so do two cards' reviews of one head (a successor carries its
// card's pull request).
const EventModelReview = "model_review"

// EventGateAudit is one audit attempt on a head, the row beside the
// audit's timeline line. Detail {"pr", "commit", "model", "ran",
// "verdict"}: ran false when the audit gave no verdict, with "reason",
// the bounded why of its first such finding, and no verdict. Identity:
// the card, the commit and the stages' round, so a retried attempt writes
// once.
const EventGateAudit = "gate_audit"

// EventGateHead is one card's reading at one head — its gate decision
// and diff — recorded when a card reaches a gate: the merge gate's
// cards-above-bound panel reads it. Detail {"gate", "head", "decision",
// "bound", "policy_version", "files", "insertions", "deletions"}.
const EventGateHead = "gate_head"

// EventCut is one applied cut — the cut step's row on the cut card's own:
// what its revision was cut into, at which session and spend, and the
// group the cut left (GroupOf the cut card: its plan for a plan's child,
// itself for a direct card's conversion). A pending cut step is the
// request, not the cut: the row comes with the record of the replan that
// applied it. Detail {"plan", "group", "revision", "into", "session",
// "spent"}.
const EventCut = "cut"

// The events of an update card (IsUpdate): EventBumpFiled holds the move
// the card makes, recorded under its ID before the card is filed
// (bumpTaskID) and again each time the card takes a newer version, so the
// newest counts. EventBumpRed holds its checks still red after their one
// re-run, before its first session. EventBumpClosed says the factory closed
// the card: detail {"close": factoryd.UpdateClose}, whether the update tries
// the move again.
const (
	EventBumpFiled  = "bump_filed"
	EventBumpRed    = "bump_red"
	EventBumpClosed = "bump_closed"
)

// EventPartStep is one step of the move of a part's card (SourcePart):
// detail {"step"}, the step in words. The step of the merge opens with
// PartMerged, then names the commit, and its detail has "merged_at" too.
const (
	EventPartStep = "part_step"
	PartMerged    = "merged as "
)

// EventCanaryFiled is what a canary card proves, recorded under its ID
// before the card is filed: detail {"node"}, the node its session must run
// on, "" for any. Only the factory's own code writes it.
const EventCanaryFiled = "canary_filed"

// EventCanaryRan is a canary card's session once its pod runs: detail
// {"session", "node"}, the node the cluster says it runs on.
const EventCanaryRan = "canary_ran"

// EventSessionTime is where one session's time went, the session-time
// panel's row: detail {"session", "attempt", "wall_ms", "commands_ms",
// "classes": {name: {"ms", "count", "runs"}}, "tool_ms": {name: ms},
// "tool_calls": {name: count}, "longest": {"class", "ms", "command"}}, other's class without runs.
// Identity: the session and the attempt, as the session's end.
const EventSessionTime = "session_time"

// EventIntentAdded is the row of an entry added to a plan's intent: detail
// {"kind", "seq"}. EventIntentChecked is the intent check of a plan
// revision that changes the spec: detail {"revision", "label", "by": the
// alias or the label model that answered, "grounds": who answered and at
// what probability}, or {"revision", "failed": why no label came}.
// Identity: the plan and the revision, so the check runs once.
const (
	EventIntentAdded   = "intent_added"
	EventIntentChecked = "intent_checked"
)
