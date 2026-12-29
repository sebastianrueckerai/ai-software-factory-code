# The workflow part: the behaviours that count

The workflow part runs a card from its filing to its end: the task workflow with its session
loop and its stops, the waits for a human's answer, the gate stages beside the checks, the
merge queue's turns, the work bound and the holds, the tool parks on images, the roll flow,
the end with its completion, the session time rows, and the Temporal client side with the
stale sweep, and the intake API's routes for a task. The state machine itself, `TaskWorkflow` and
the methods of its run, is the package `internal/taskflow`; this part's production files are
`internal/factoryd/workflow*.go`, its activities registered in `workflow_activities.go`
(`flow.activities()`), with the queue's in `workflow_queue.go` and the parks' in
`workflow_toolpark.go`. The damage column is the
measure's: 1 what the factory does outside, 2 stored state, 3 no wake or no end, 4 a
boundary, 5 replay, 6 what a human sees or must decide. The merge decision itself, the model
review, the audit, the criteria gate, the supervisor's verdicts and the moved-head re-gate
are the gates part's rows; the asks' faces, the rungs and the cases are the ladder part's;
the replan is the planning part's.

## The start of a run and its state

| Entry point | Behaviour | Damage | Who notices | Test |
|---|---|---|---|---|
| `POST /tasks` | a task filed through the API is an issue first, labelled agent and state/queued, then a row on the default branch's head with its budget and reproduction command, then its workflow | 2 | the human who filed it (a card with no issue, or an issue with no card) | api_test.go |
| `POST /tasks` | a repository no active project serves, and a project that takes no agent work, are refused with 422 before Forgejo or the store is touched | 1 | the human who filed it (an agent task on a project that runs none) | api_test.go |
| `Routes` | every route demands its token, intake's or the gateway's; only a project's reads of its alerts and its release go without, as they check the project's read token | 4 | nobody within a week (an open door) | api_test.go |
| Reconcile | a healed run rebuilds where the card stands from stored rows: the open pull request adopted with its unverified head, the branch head of a card with none, the change requests signalled after the last session, the human answers with their dates, the stage memory and the usage — a restarted run pays nothing twice and waits where it waited | 2,3 | the factory (a restart that re-runs paid sessions spends twice, and one that forgets an ask never ends) | reconcile_test.go |
| Reconcile | the run's state reads a card's cap wait out of its last ask's case: the ask's words, the cap's decision and the turn of its period from when the face was written; a later ask of another stop holds no cap wait | 3 | the factory (a card parked on its cap never wakes or wakes before the cap turns, and a restored run parks it wrong) | reconcile_reads_test.go |
| HealPass | the heal restarts every unfinished agent card's run, reopens a completed card that still stands open on the board, and leaves a chat card be | 3 | the factory (a card whose run died never continues) | heal_test.go |

## The session loop

| Entry point | Behaviour | Damage | Who notices | Test |
|---|---|---|---|---|
| TaskWorkflow | a coding card runs sessions until its work verifies: a pushed session opens the pull request once, and the card ends done at its merge | 1 | the factory (a card that never verifies, or opens a pull request per session) | lifecycle_test.go |
| TaskWorkflow | the stops climb: returns from one stage past limits.stronger_after take the stronger model, and three sessions in a row with no model answer ask a human | 3,4 | the factory (a card that burns attempts on a dead provider) and the human on the ask | stops_test.go |
| TaskWorkflow | the session cap's card lists each finding once and asks once, and the answer buys one more session; the cap check skips a head the stages already judged | 4,6 | the human on the ask (a card that asks again for what they answered) | stops_test.go |
| Funding | a session whose opening the budget cannot pay is not started: the floor prices the session's opening on its model, and an answer to a raise funds it | 4 | the factory (a call the gateway must refuse, paid for) | funding_test.go |
| TaskWorkflow | the session cap and the budget floor are read only where a session is to start: a push of the last allowed or last funded session goes through its gates and merges with no case, and a gate that sends it back opens the cap or the floor then, the case listing the gate's findings | 4 | the human on the ask (a case on a head no gate judged, or one that does not say what the next session is for) | limits_test.go |

## The answers

| Entry point | Behaviour | Damage | Who notices | Test |
|---|---|---|---|---|
| TaskWorkflow | the check-in's verdicts ride the run: a finding the check-in dropped is not re-raised but re-verifies the pushed head, and a repeat or a re-raised drop goes to the human, with the repeated stop's mark kept across a restart | 3 | the factory (a card that re-runs paid sessions on a settled finding) | checkin_test.go |

## The stages

| Entry point | Behaviour | Damage | Who notices | Test |
|---|---|---|---|---|
| WaitChecks | a red head's checks are the findings for the agent; the wait follows its bound and names each failed check with its log tail | 1 | the factory (a merge on red checks, or an agent told the wrong fault) | checks_test.go |
| runStage | an outsider's card is screened before its first session: a suspect screening waits for a human, whose noise verdict runs the session; a failed screening escalation judges nothing more | 6 | the human on the ask (a stranger's prompt answered by an agent session) | screening_test.go |
| runStage | a card of a pull request the factory opened runs its pull request through the gates from running to review with no session, no branch write and no new pull request, whether it starts queued or the heal restarts it while it waits, and one with no pull request linked fails at once | 1,3 | the human on the merge ask (a factory pull request that waits on an agent no one started) | factorypr_test.go |

## Interim heads and the merge queue

| Entry point | Behaviour | Damage | Who notices | Test |
|---|---|---|---|---|
| queue | one card of a project holds the merge queue's turn; the turn ends at the merge, and a card that waits for a human leaves the queue and takes its turn again before it merges | 1,3 | the factory (two cards merging against main at once, or a card queued forever) | queue_test.go |
| waitChecks | a checks wait that a pause held back starts again, as often as it takes, and the card does not end | 3 | the factory (each open card fails while the nodes restart) | checks_test.go |
| mergeAtTurn | a merge that the pause of a part's move holds waits and is asked for again, and a human's close ends the wait | 3 | the factory (a roll or a card that never merges after the move) | queue_test.go |
| stageChecks | a head that a red main held starts no session, and once main is green it merges main in, or runs its checks again when main did not move | 4 | the human (sessions paid to repair another card's fault) | checks_test.go |
| proofs at main | a card asks again until main is green and closes on that answer, with no session between | 1 | the human (a card closed on a broken tree) | checks_test.go |
| mergeAtTurn | a merge that a red main held takes its turn again, which merges the fix in, and checks the head again when the fix touches a file of the card | 1 | the factory (a card merges a head that nobody tested with the fix) | queue_test.go |
| queue | after the cheap turn the approval asks on the synced head and names the gated head whose checks hold, which the merge reads too | 3,6 | the project agent (an ask it cannot answer until the synced head's own checks run) | queue_test.go |
| queue | a push after the cheap turn is refused at the merge as a moved head, and the approval asks again on the pushed head with no checked head | 1 | a human (a change merged on checks that never ran on it) | queue_test.go |
| queue | an `ask_again` in the approval wait takes a pushed head through its own checks to a request of its own, and asks again on the request's own head when the branch did not move | 3 | a human (a card at its approval with no request to answer) | queue_test.go |

## The work bound and the parks

| Entry point | Behaviour | Damage | Who notices | Test |
|---|---|---|---|---|
| AdmitResume | a card back from a wait takes a slot at the work bound: resumed cards before fresh ones, the rest queued; the slot's release wakes the next; a plan card passes the bound, a roll and a red-main fix take none | 3,4 | the factory (the bound that never releases a card, or holds every session past the spend) | surge_test.go |
| ParkForTool | the repair card of a red main gets no tool: its ask is refused with the reason and the card goes on, since the tool card would merge only on the main that it repairs | 3 | the human (a red main whose repair waits for a card that waits for main) | toolpark_test.go |
| `Placer` | a promised pod holds its room until a read counts its pod, so no node is booked twice; an admission promises the card its room until its session pod takes it, so admission never starts more than the nodes hold, and a card holding a slot with no pod and no promise holds no room | 3,4 | the factory (pods booked past a node's memory, killed or stuck pending) | places_test.go |

## Rolls and successors

| Entry point | Behaviour | Damage | Who notices | Test |
|---|---|---|---|---|
| TaskWorkflow | a roll's rollout unconfirmed past the cap or found failing is reverted by the factory's own pull request and the roll ends failed naming it | 1 | the factory (a deploy that stays broken after a failed rollout, paid sessions on a roll) | roll_test.go |
| TaskWorkflow | a gate, a plan's request and the return of a part survive a part of the cluster that is away for 5 minutes, a roll's revert and a part's return one of 6, and no human is asked | 1,3 | the factory (a card that fails by a restart) | `away_test.go`, `part_test.go` |
| HealPass | the heal ends the run of a card closed, failed or done longer than the quiet wait, and no other: not a card that just ended, a merged or a running one, nor a run no card owns | 1,3 | the factory (a live card's run ended, or a dead one kept for ever) | strayruns_test.go |

## The end

| Entry point | Behaviour | Damage | Who notices | Test |
|---|---|---|---|---|
| Finish | the card's end is stored once and idempotent, and the issue closes with the card | 2,6 | the human on the issue (a card done whose issue stands open) | finish_test.go |
| Completion | the end closes the card's spend, blocks its LiteLLM keys and revokes its tokens before done; the spend settles upward against the gateway within the window and a lower figure never lowers it, and a failed revocation stays closing for the retry | 4,1 | the factory (a card done whose keys still call models, tokens left live) | completion_test.go |
| Completion (live) | against a live Forgejo and LiteLLM, a card's Forgejo tokens and its LiteLLM key work before the completion reconcile and are refused after it | 4 | nobody within a week (a finished card's credentials stay valid) | workflow_revoke_live_test.go (old; behind the unexported reconcile, and skipped without the live variables) |
| LiteLLMAdmin | blocking a card's keys spares the factoryd slot key and walks every page | 4 | the factory (a card's spend that no block stops) | litellm_test.go |

## The client side

| Entry point | Behaviour | Damage | Who notices | Test |
|---|---|---|---|---|
| TemporalWorkflows | a signal to a dead workflow starts it, so a merge or a close is never lost; a press is bounded and retries once; a start over a completed run reopens it, and an outage leaves the run unknown, not dead | 3 | the factory (a merge or a close that never lands because its run was dead) | temporalsignal_test.go |

## The replay and the vocabulary that stay

| Entry point | Behaviour | Damage | Who notices | Test |
|---|---|---|---|---|
| the replay | a recorded live history replays command for command, a history from before the cases change is refused, and a renamed activity fails the replay | 5,4 | the factory (a deploy that strands every running card) | the live replay test of `internal/factoryd/workflow` over its recorded live histories, unchanged, and a live approval wait whose request was withdrawn taking `ask_again`; `names_test.go` (`TestChangeIDsUnique`), a test of `internal/taskflow` |
| the end of a card at closing | a run restarted at closing finishes with the end stored with its move there (the refusal of a session's start is the session part's) | 2 | the factory (a restart that re-runs a card already ended) | closing_test.go |
| Stop | every stop names its kind and its facts, so the case's face offers what answers it | 6 | the human on the ask (a face whose offers answer nothing) | `workflow_stop_kinds_test.go` of `internal/taskflow` (`TestEveryStopNamesItsKindAndFacts`, `TestAGateStopNamesTheRefusedReview`, behind the unexported stop composers) |
| Stop (a session's) | the stop a session's check-in composes names its kind and its facts, as the state machine's stops do | 6 | the human on the ask (a face whose offers answer nothing) | `session_stop_kinds_test.go` (`TestASessionStopNamesItsKindAndFacts`) in `internal/factoryd`, behind the unexported composer |
| TaskWorkflow | an escalated gate or one the supervisor cannot answer asks a human | 3,1 | the factory (a gate that hangs and holds a card forever) and the human on the ask | gatetrips_test.go |
| Finish | under a chain a merged pull request ends the card merged and stores no end until a green run covers it | 2,3 | the factory (a card done before its merge is proven; a routine run that never ends) | finish_test.go |
| Finish | a merged card files one direct card with the follow-ups of its later review rounds, once; a card of such follow-ups files none, and a refusal by Forgejo keeps no card from its end | 1 | the human (a fault a review found stays on main) | finish_test.go |
| Successor | the typed answer that names the successor continues the card as a new one: the successor files once with the card's findings and its pull request, and the card ends closed into it | 2,3 | the factory (two agents on one failure, or dependents that wait forever) | successor_test.go |
| Finish | the card's end judges its alerts: a closed alert judged real is real, a failed alert card leaves its alert unjudged, and every open alert closes with the card | 6 | the human at the alerts (an alert that pages for a card that ended) | alerts_test.go |
