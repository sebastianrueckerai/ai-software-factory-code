# The workflow part: the behaviours that count

The workflow part runs a card from its filing to its end: the task workflow with its session
loop and its stops, the waits for a human's answer, the gate stages beside the checks, the
merge queue's turns, the work bound and the holds, the tool parks on images, the roll flow,
the end with its completion, the session time rows, and the Temporal client side with the
heal and the stale sweep, and the intake API's routes for a task. Its production files are `internal/factoryd/workflow*.go`; its
activities are registered in `workflow_activities.go` (`flow.activities()`), with the queue's
in `workflow_queue.go` and the parks' in `workflow_toolpark.go`. The damage column is the
measure's: 1 what the factory does outside, 2 stored state, 3 no wake or no end, 4 a
boundary, 5 replay, 6 what a human sees or must decide. The merge decision itself, the model
review, the audit, the criteria gate, the supervisor's verdicts and the moved-head re-gate
are the gates part's rows; the asks' faces, the rungs and the cases are the ladder part's;
the replan is the planning part's.

## The start of a run and its state

| Entry point | Behaviour | Damage | Who notices | Test |
|---|---|---|---|---|
| `POST /tasks` | a task filed through the API is an issue first, labelled agent and state/queued, then a row on the default branch's head with its budget and reproduction command, then its workflow; an issue that cannot be filed leaves no row and starts nothing | 2 | the human who filed it (a card with no issue, or an issue with no card) | api_test.go |
| `POST /tasks` | a repository no active project serves, and a project that takes no agent work, are refused with 422 before Forgejo or the store is touched | 1 | the human who filed it (an agent task on a project that runs none) | api_test.go |
| `Routes` | every route demands its token, intake's or the gateway's; only a project's reads of its alerts and its release go without, as they check the project's read token | 4 | nobody within a week (an open door) | api_test.go |
| TaskConfig | the card's process in its pinned policy version decides its session mode, its stages and its agent time; an unreadable process fails the card terminally before any session runs | 1 | the factory (a card that runs the wrong program pays for sessions it should not run) | taskconfig_test.go |
| Reconcile | a healed run rebuilds where the card stands from stored rows: the open pull request adopted with its unverified head, the branch head of a card with none, the change requests signalled after the last session, the human answers with their dates, the stage memory and the usage — a restarted run pays nothing twice and waits where it waited | 2,3 | the factory (a restart that re-runs paid sessions spends twice, and one that forgets an ask never ends) | reconcile_test.go |
| HealPass | the heal restarts every unfinished agent card's run, reopens a completed card that still stands open on the board, and leaves a chat card be | 3 | the factory (a card whose run died never continues) | heal_test.go |
| Reconcile | a report card's run is told from a coding one and, restarted after the console answered its stops, gets each resolved case's answer back oldest first, the open stop's question and choices, and a cap stop's wait | 2,3 | the human on the stop (an answer asked twice, a report card that waits for an answer it was given) | reconcile_report_test.go |
| HealPass | the heal ends each open report task whose card is gone as closed with that reason and tells each unfinished run, and leaves a final report task, a plan's cut work card, a living card's report task and a replan's prover alone | 3 | the factory (a report session that runs on for a card that ended) | heal_report_test.go |
| SetState | the card's state moves through its allowed transitions: the row follows the move, a move the state forbids is refused with the row kept, and a finishing card refuses a further move terminally | 2,6 | the human on the board (a card that shows a state it is not in) | state_test.go |
| Reconcile | a card of a pull request the factory opened takes its pull request from the number on its row, whatever branch it stands on: open it is adopted at its head, merged the card is told so, with no number it adopts none; a card on the human lane has no run | 2,3 | the factory (a factory pull request that is never gated, or a card that opens a second one) | factorypr_test.go |

## The session loop

| Entry point | Behaviour | Damage | Who notices | Test |
|---|---|---|---|---|
| TaskWorkflow | a coding card runs sessions until its work verifies: a pushed session opens the pull request once, the next session starts where the last stopped, and the card ends done at its merge | 1 | the factory (a card that never verifies, or opens a pull request per session) | lifecycle_test.go |
| TaskWorkflow | the stops climb: three sessions in a row with no model answer ask a human, a repetition trip climbs to the stronger rung once, a return from one stage past limits.stronger_after takes the stronger rung where returns on another trip do not, and a session whose pod never started or that the platform killed is no attempt, three deaths opening a case | 3,4 | the factory (a card that burns attempts on a dead provider) and the human on the ask | stops_test.go |
| TaskWorkflow | the session cap's card lists each finding once and asks once, and the answer buys one more session; the wall-clock cap's card buys the time alone; the cap check skips a head the stages already judged | 4,6 | the human on the ask (a card that asks again for what they answered) | capcard_test.go |
| ProviderWait | a session the provider refused is no attempt, six ask a human; a refusal with a named reset holds a provider-limit wait to it, the retry wake or the issue's close ends it, and the freeze reads the class's models to name the moved one | 3,4 | the factory (money spent on retries a refusal answers) and the human on the ask | providerwait_test.go |
| cap waits | a day, month or project cap holds the card to its turn and wakes on the policy load; the wait's answer buys one session as a draw of the pool, refused at an empty pool, when the card asks a human | 4,3 | the factory (money past a cap) and the human on the ask | capwait_test.go |
| Funding | a session whose opening the budget cannot pay is not started: the floor prices the session's opening on its model, and an answer to a raise funds it | 4 | the factory (a call the gateway must refuse, paid for) | funding_test.go |
| SignalHeld | a human's hold stops the running session, gives its slot back and parks the card; the release card's end starts the next session; a frozen card and a provider backoff take the hold | 3,4 | the factory (a held card that keeps spending, or never resumes) | holds_test.go |
| AwaitRoom | the wait for a node's room is a step of its own before every session | 4 | the factory (a card whose whole agent time is burned waiting for a node) | roomstep_test.go |
| TaskWorkflow | a human's comment at a card stopped on its session cap, its agent-time cap or its budget floor starts no session and the run asks the stop again; at an agent's own question with room left it starts the next session with the comment among its answers | 3 | the human on the ask (a reply that spends past a cap, or one that is lost) | reply_test.go |

## The answers

| Entry point | Behaviour | Damage | Who notices | Test |
|---|---|---|---|---|
| TaskWorkflow | a stop's case asks at the face on the issue and the wait takes that case's resolution alone: the webhook's copy of the answer dedupes, another case's resolution waits for its own case, and a reply older than the newest question is no answer | 6 | the human on the case (an answer taken twice, or a stale reply acted on) | answers_test.go |
| TaskWorkflow | the check-in's verdicts ride the run: a finding the check-in dropped is not re-raised but re-verifies the pushed head, and a repeat or a re-raised drop goes to the human, with the repeated stop's mark kept across a restart | 3 | the factory (a card that re-runs paid sessions on a settled finding) | checkin_test.go |

## The stages

| Entry point | Behaviour | Damage | Who notices | Test |
|---|---|---|---|---|
| runStage | a stage's findings go back to the agent as the next session's findings, and at the last round or past the stage's returns onto the card, where they open the cap case the rungs judge; a stage the process disables is recorded as skipped | 1,3 | the factory (a finding that never reaches the agent, or loops paid sessions forever) | stagefindings_test.go |
| WaitChecks | a red head's checks are the findings for the agent; the same red head is re-run once on an empty commit; the wait follows its bound and names each failed check with its log tail | 1 | the factory (a merge on red checks, or an agent told the wrong fault) | checks_test.go |
| runStage | the review, the audit and the reproduction run beside the checks wait; red checks cancel what waits beside them, and the issue's close decides over an awaited gate | 1 | the factory (a merge decided on a gate that never ran) | beside_test.go |
| runStage | an outsider's card is screened before its first session: a suspect screening waits for a human, whose noise verdict runs the session; the card's answers are screened before the next session reads them; a failed screening escalation judges nothing more | 6 | the human on the ask (a stranger's prompt answered by an agent session) | screening_test.go |
| runStage | a head a gate finds the pull request on after its stages judged another restarts every gate on it, and the checks are read on the adopted head | 1,3 | the factory (a head that skips the gates it has not passed) | restart_test.go |
| runStage | a card of a pull request the factory opened runs its pull request through the gates from running to review with no session, no branch write and no new pull request, and one with no pull request linked fails at once; its red checks and the review's concerns go to a human's ask that names each, a pending head is waited out and asked on its conclusion, a re-run asks again on the new head, and a change request closes it with the reviewer's words | 1,3 | the human on the merge ask (a factory pull request that waits on an agent no one started) | factorypr_test.go |

## Interim heads and the merge queue

| Entry point | Behaviour | Damage | Who notices | Test |
|---|---|---|---|---|
| TaskWorkflow | a session that pushed and stopped without a verdict hands its head to the next session; a healed card with no pull request starts from the branch's head; a gate that refuses an interim head continues the session from it and fails nothing | 2,3 | the factory (work pushed and then paid for twice, or lost) | wip_test.go |
| queue | one card of a project holds the merge queue's turn; the turn ends at the merge, and a card that waits for a human leaves the queue and takes its turn again before it merges | 1,3 | the factory (two cards merging against main at once, or a card queued forever) | queue_test.go |
| queue | a red head the merge refuses is re-staged once on an empty commit and its red checks go back to the agent | 1 | the factory (a card that merges past main's new commits) | queue_test.go |

## The work bound and the parks

| Entry point | Behaviour | Damage | Who notices | Test |
|---|---|---|---|---|
| AdmitResume | a card back from a wait takes a slot at the work bound: resumed cards before fresh ones, the rest queued; the slot's release wakes the next; a plan card passes the bound, a roll and a red-main fix take none | 3,4 | the factory (the bound that never releases a card, or holds every session past the spend) | surge_test.go |
| ParkForTool | a missing tool parks the card and files one cheap tool card in waiting-image; a second ask joins the open card; the ask's text carries none of the agent's words | 1,2,4 | the factory (a card filed per ask that spends on each) and the human reading the ask | toolpark_test.go |
| ImageArrived | the image's arrival wakes the park with the image in its findings; a refusal at the wake drops the park and runs the session with the refusal named | 3 | the factory (a card parked forever) and the human on the ask | toolpark_test.go |
| `Placer.Read` | an unreadable node list logs once until a read succeeds and admits nothing while it lasts | 3 | the factory (cards queue with no reason, or start on room nobody measured) | places_test.go |

## Rolls and successors

| Entry point | Behaviour | Damage | Who notices | Test |
|---|---|---|---|---|
| TaskWorkflow | a roll runs no session and no queue turn; its rollout unconfirmed past the cap or found failing is reverted by the factory's own pull request and the roll ends failed naming it; images folded in before a merge re-cut it | 1 | the factory (a deploy that stays broken after a failed rollout, paid sessions on a roll) | roll_test.go |
| TaskWorkflow | a card that needs its issue's author asks once, ignores a comment older than the request, resumes with the author's answer as information for its next session, and closes after 14 days of silence with no second session | 3,6 | the issue's author (an answer that never reaches the agent, or a card parked for ever) | posterinfo_test.go |
| TaskWorkflow | a card a human's hold keeps back waits with no dependency open and starts its first session at the first ten-minute check after the hold ended | 3 | the factory (a held card that starts early, or never) | cardhold_test.go |
| HealPass | the heal ends the run of a card closed, failed or done longer than the quiet wait, and no other: not a card that just ended, a merged or a running one, nor a run no card owns | 1,3 | the factory (a live card's run ended, or a dead one kept for ever) | strayruns_test.go |
| Successor | the typed answer that names the successor continues the card as a new one that carries its findings and its branch, files once across a retry, and takes the cards that wait on it | 2,3 | the factory (two agents on one failure, or dependents that wait forever) | successor_test.go |

## The end

| Entry point | Behaviour | Damage | Who notices | Test |
|---|---|---|---|---|
| Finish | the card's end is stored once and idempotent, the issue closes with the card, a failed card's open pull request closes unmerged, and an issueless card ends as its close decides | 2,6 | the human on the issue (a card done whose issue stands open) | finish_test.go |
| Finish | the card's end judges its alerts: a closed alert judged real is real, a failed alert card leaves its alert unjudged, and every open alert closes with the card | 6 | the human at the alerts (an alert that pages for a card that ended) | alerts_test.go |
| Completion | the end closes the card's spend, blocks its LiteLLM keys and revokes its tokens before done; the spend settles upward against the gateway within the window, and a failed revocation stays closing for the retry | 4,1 | the factory (a card done whose keys still call models, tokens left live) | completion_test.go |
| Completion (live) | against a live Forgejo and LiteLLM, a card's Forgejo tokens and its LiteLLM key work before the completion reconcile and are refused after it | 4 | nobody within a week (a finished card's credentials stay valid) | workflow_revoke_live_test.go (old; behind the unexported reconcile, and skipped without the live variables) |
| LiteLLMAdmin | blocking a card's keys spares the factoryd slot key and walks every page; the proxy budget backstop reads the spend, the max and its reset | 4 | the factory (a card's spend that no block stops) | litellm_test.go |
| SessionTimeOf | a session's transcript reads as its time rows by tool and command class, the rows the panel shows | 2 | the human at the panel (a session whose time the panel shows wrong) | sessiontime_test.go |
| Finish | a card's end judges the SigNoz alert it carries: merged real, its issue closed unmerged noise, given up unjudged | 6 | the human on the alerts screen (a fixed alert read as noise, or the reverse) | alertverdict_test.go |
| Finish | a failed card's end carries the reason its issue comment gives, so the poke that tells the human names it without the gate's code word | 6 | the human told of the failure | finish_test.go |
| Timeline.AppendFactOnce | a fact's step is one timeline line per identity and task, whichever retry writes it first, and an identity matches a number however the timeline encoded it | 2 | the human at the panel (a session's end or start shown twice) | factidentities_test.go |
| Timeline.RecordFactRow | a fact row the store did not take is returned to the activity, not logged, so its retry writes it | 2 | the human at the panel (a fact lost to a log line) | factidentities_test.go |

## The client side

| Entry point | Behaviour | Damage | Who notices | Test |
|---|---|---|---|---|
| TemporalWorkflows | a signal to a dead workflow starts it, so a merge or a close is never lost; a press is bounded and retries once; a start over a completed run reopens it, and an outage leaves the run unknown, not dead | 3 | the factory (a merge or a close that never lands because its run was dead) | temporalsignal_test.go |
| StaleSweep | a card quiet past the window is nudged once per sweep and never asked; a frozen card is never nudged; the sweep forgets a card it no longer lists | 6 | the human (nudges that repeat, or a frozen card nudged to spend) | stale_test.go |

## The replay and the vocabulary that stay

| Entry point | Behaviour | Damage | Who notices | Test |
|---|---|---|---|---|
| the replay | a recorded live history replays command for command, a history from before the cases change is refused, and a renamed activity fails the replay | 5,4 | the factory (a deploy that strands every running card) | the live replay test of `internal/factoryd/workflow` over its recorded live histories, unchanged; the old test that stays, `names_test.go` (`TestChangeIDsUnique`) |
| the end of a card at closing | a run restarted at closing finishes with the end stored with its move there (the refusal of a session's start is the session part's) | 2 | the factory (a restart that re-runs a card already ended) | closing_test.go |
| Stop | every stop names its kind and its facts, so the case's face offers what answers it | 6 | the human on the ask (a face whose offers answer nothing) | the old test that stays: `workflow_stop_kinds_test.go` (`TestEveryStopNamesItsKindAndFacts`, `TestAGateStopNamesTheRefusedReview`, behind the unexported stop composers) |
| TaskWorkflow | a gate trip is offered the supervisor one wait and one retry per run and the checks wait no wait; a cancel fails the card at once; an escalation or a supervisor that cannot answer asks a human, whose answer runs the gate again on the same commit (the merge on its standing approval); a trip no run takes resolves its alert and asks no supervisor | 3,1 | the factory (a gate that hangs and holds a card forever) and the human on the ask | gatetrips_test.go |
| TaskWorkflow | a bump card's pull request is the factory's own: it runs no session, reruns a red check once, records the red checks and closes after the rerun, and a trial card ignores the signals of another pull request | 1,3 | the factory (a merge of the wrong trial; a bump that never ends) | bump_test.go |
| TaskWorkflow | a changeless round keeps its pull request and runs on to the merge press, never closed pull-request-less | 3 | the factory (a card closed with its work unmerged) | bump_test.go |
| Finish | under a chain a merged pull request ends the card merged and stores no end until a green run covers it; a routine card's end ends the run that filed it with its final state and its spend | 2,3 | the factory (a card done before its merge is proven; a routine run that never ends) | finish_test.go |
