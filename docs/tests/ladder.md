# The ladder part: the behaviours that count

The ladder moves a card up its rungs: a run that stops opens a case (a trip),
rung 0 reads the kind's facts and answers, a human or the project agent answers
on the rungs, and Act carries the answer out. The part's production files are
`internal/factoryd/ladder*.go` (21 files); its activities are registered in
`internal/factoryd/ladder_activities.go`. The case kinds are the table
`internal/words/casekinds/casekind.go` declares; the store rows run on Postgres
in the fresh suite.

Damage codes: 1 the factory acts outside its mandate, 2 stored state wrong or
lost, 3 no wake, no card, no end, 4 money past its cap, 5 an open history no
longer replays, 6 what a human must decide is hidden or wrong. The witness:
within a week, a human reading the board and the inbox, or the factory, or a
later agent session.

| Entry point | Behaviour | Damage | Test |
|---|---|---|---|
| `OpenCase` | A case opens once on its key: the same key again reads the standing case, even when two trips race on it. | 2 and 6: a second case for one ask reads as two problems, and the standing ask is lost. | `caserows_test.go` |
| the wake pass | The wake pass climbs a due open case of a live card once, rung 0 first; a case of an ended card and a case at the human are left to the heal and the human. | 3 and 4: a case nobody wakes again, or one climbed and paid for twice. | `monitor_test.go` |
| `Act` (the door) | Rung 0 draws no money, rung 1 raises no spend limit, and rung 2 approves a merge neither twice nor with a gate unread. | 1 and 4: an action taken that the case's rung may not take. | `door_test.go` |
| `Act` (the merge cases) | Rung 2 decides no merge below full auto or of a class that keeps a human on its merge; the refusal names why and the case stays open. | 1 and 6: the factory approves a merge a human must decide. | `pgacts_test.go` |
| `FactsAtCase` (the cheap turn) | A merge case on the synced head of a cheap turn reads the checks of the head whose green holds, so rung 2's approval goes through at once; without a checked head it waits for the head's own checks, named in the refusal. | 3: an ask that reaches rung 2 before it can be answered. | `casewake_test.go` |
| `WakeAgain` (the retake pass) | A case whose wake could not decide it wakes rung 2 again once an action comes on offer that no wake of its step offered, once per action however its checks flap, and the approval in that wake goes through; a case at the human wakes it no more, and a merge ask on a new head is a case of its own that offers `approve_merge` again. | 3: a case stranded at rung 2 until its due, or a turn spent on a case the human holds. | `casewake_test.go` |
| `Act` (a notice) | A card that a measured fact ends takes no answer that only ends it, also not a choice that an older ask stored, and the refusal names the fact. | 6: a close with no record under another name. | `alertcase_test.go` |
| `Act` (an alert's case) | The project agent waits once on a firing, on the rules that offer it, and the case comes back to it without the wait; a human's "I did it" comes back to the human if the alert outlives the wait; a join moves the alert to an open card and is refused on an ended one; each answer of the project agent needs an `inspect` call in its turn and its words, and a go clean paths of open files; only a human ends a card, with a reason. | 2 and 3: a firing alert with nobody looking at it, or a wait without an end. | `alertcase_test.go` |
| `DrawCard`, `FundCard` | A raised ceiling bounds every fund and a fund above it is refused naming its budget, and a grant leaves the gate reserve whole. | 4: money spent past what the human approved, or a gate with no reserve left. | `draws_test.go` |
| `Act`, `RecordGrant` (the pool) | The factory agent's room past the month's pool is refused naming the pool and the human's goes through; a grant retried on its identity writes one row. | 4: money past the pool's cap, or drawn twice. | `pgacts_test.go` |
| `OpenTrip` (the judgment budget) | A case whose judgment budget is spent faces the human unjudged with no model call. | 4 and 6: the factory spends on a judgment it may not, or the human reads a recommendation as judged. | `judgmentbudget_test.go` |
| `OpenTrip` (a plan's wait) | The case of a plan's wait on its failed card whose trip failed after it opened is woken and reaches its judge. | 3: the plan waits on a case that nobody reads. | `internal/planning/replan_impasse_test.go` |
| `Act` (the answer's words) | An answer that resolves posts one comment on the card's issue, tells the run, and writes one answer row. | 3 and 6: a run that waits on an answer never sent, or two comments on one answer. | `pgacts_test.go` |
| `Act` and `HealPass` (a lost signal) | An answer whose send to the run failed still resolves its case; the heal pass sends it again once, and nothing stays pending. | 3: a run that never wakes on a human's answer. | `pgacts_test.go` |
| the events writer | A merge case follows its approval through every way out of pending, and the identical plan re-file's confirmation resolves in its filing with no human asked. | 2 and 6: a merge asked of the human twice or never again, or a human asked a decision already made. | `asksevents_test.go` |
| `ReconcileCases` | The heal withdraws the asks of a card that moved on and keeps a plan question's and a merge's own ends. | 3 and 6: an ask nobody ends. | `healrules_test.go` |
| `Monitor` | A queued card with no issue is offered the close that tells its run, and a card waiting on a plan at the human opens one case naming the plan's ask. | 3: a stuck card nobody is told of. | `monitor_test.go` |
| `ParseRungAnswer` | A check-in's answer passes only within its bounds: an extend draws a whole 1 to 5 sessions and names its money, a handover names a model of the list, and no answer decides an action its rung is not offered, a merge on a gate stop among them. | 1 and 4: a model's answer draws money past its range or merges what its rung may not. | `runganswer_test.go` |
| `StartRung1Step` | A card gets its limit of rung 1 steps over all its cases and not one more, also when several check-ins ask for the last one at once. | 4: check-ins that loop on one card without end. | `caserows_test.go` |
| the wake pass (a step past its due) | A rung's step past its due is handed up once and its case climbs past that rung; a step not yet due is left. | 3: a stuck check-in keeps its card waiting with nobody asked. | `monitor_test.go` |
| rung 0 | A dependency stop retries its failed card once, then hands up. | 4 and 6: retries without end, or the human asked first. | `rungs_test.go` |
| the plan questions | A rung 2 retry proposes at assisted and manual autonomy with its pick preselected, and files above. | 1 and 6: the factory acts where the human decides. | `planquestions_test.go` |
| `Act` (salvage) | The salvage ends a stuck run, files its successor with the digest as its findings and closes the card; a second press files no second successor. The card of a part's move refuses it. | 1, 3 and 4: Flux stands still under a card that is closed, work stuck with no ask, or two successors for one run. | `salvage_test.go` |
| holds | A hold follows its release card to the successor or the retry and ends with the card. | 3: a hold waits on a dead card for ever. | `holdsfollow_test.go` |
| case words | What the factory posts from an outsider's text carries no live mention, keyword or off-allowlist link. | 1 and 6: the human sees an injected link or mention. | `sanitize_test.go` |
| the platform card | A CI pod the scheduler preempted for a pod of higher priority counts not among the platform's deaths; node kills, a lost node and a deletion with no named cause count. | 6: a human asked to check nodes that did their job, or not asked when one fails. | `platformcard_test.go` |
| the escalation door | A valid ask of a running card reaches its session once and is recorded as one intake row; a malformed ask, a choice outside the offered ones, an unknown card and a card not running reach no session and leave no row. | 3: an agent's question lost on the way, or taken twice, or taken from a card that is not running. | `escalate_test.go` |
