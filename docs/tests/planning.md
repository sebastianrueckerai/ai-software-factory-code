# The planning part: the behaviours that count

The planning part turns a card into a plan and runs the plan: the track rule and the card's
entry, the dependency wait with its retry and hand-over, the plan files a planner session
files through its tools, the judge that passes or refuses a revision, the questions and the
confirmation a human decides, the plan loop with its planner sessions and their bounds, the
rounds and the delta pass, the replan a person presses or an impasse fires, the take-off of
merged cards, and the switch of a card to the plan track. Its production files are
`internal/factoryd/planning*.go`, the plan loop and the dependency wait among the state machine's
(`internal/taskflow/plan.go`, `intake.go`); its activities are registered in
`planning_activities.go`; its routine passes are the impasse pass and the close check beside
the criteria sweep. The damage column is the measure's: 1 what the factory does outside, 2
stored state, 3 no wake or no end, 4 a boundary, 5 replay, 6 what a human sees or must
decide. Who notices: the human on the card, the ask or the board; the factory in its own
work (a merge that should not have happened, a card that never ends, money spent twice or
never, a revert that does not land); or a later agent session in what it reads (a brief, a
face, the plan record).

## The track and the wait

| Entry point | Behaviour | Damage | Who notices | Test |
|---|---|---|---|---|
| IssueTrack | an issue's labels file its card on the process's track: human wins, agent or bug goes direct, plan only where the process has a plan track, none of them is direct left open where there is one | 3 | the factory (a card on the wrong process's track, or none at all) | tracks_test.go |
| Dependencies, heal pass | a card waits on open dependencies without a session and starts once they merged, while main's run on the merge is still pending; the merge itself wakes it, and the heal pass re-signals a lost wake | 3 | the factory (a merge on unfinished work; a card that waits forever) | deps_activity_test.go |
| RetryCard | a failed card's retry files one replacement that takes its dependents, finishes across a failed Forgejo step, and refuses a second retry | 2, 3 | the factory (two agents on one failure; a failed card whose dependents wait forever) | deps_retry_resume_test.go |
| Go | a human card waiting on a person goes to the agents as one agent card: a go whose filing fails files nothing and frees the claim, the next files it, a go again files no second | 2, 3 | the factory (two agent cards, money spent twice on one hand-over) | deps_go_test.go |
| RequestPlan | a card that continues an old card goes on with the raises its human granted | 4 | the factory (a card that stops mid-work) | quest_branch_test.go |

## The plan files

| Entry point | Behaviour | Damage | Who notices | Test |
|---|---|---|---|---|
| RequestPlan | a revision files only when it passes the plan's doors: no cycles, every test criterion carried by a card; the refused revision goes back to the planner as findings | 1 | the factory (a plan that cannot be verified files cards and merges) | plana_shape_test.go, planb_file_test.go |
| RequestPlan | a retried filing creates each card once, and every model-written part of a card's issue passes the outbound sanitiser | 2, 4 | the factory (a card filed twice spends twice; an unsanitised body leaks a credential) | plana_filing_test.go |
| RequestPlan | the questions humans must decide are asked once as an approval and wait | 6 | the human (a decision hidden from them, or asked twice) | quest_request_test.go |
| ConfirmedByAnswers | the decision field answers the confirmation alone: a confirm files, words alone file nothing | 1, 2 | the factory (a plan files that a human sent back) | rounds_decision_test.go |
| FilePart | a refile of the newest revision is a no-op even when its hash drifted | 2, 3 | the factory (a dropped card that keeps running) | quest_amend_test.go |
| FileDraft | at full auto a put_criterion that sets the kind human is refused and stores nothing, the replan's refusal naming its not_done; a human criterion the draft holds stays | 3 | the factory (a criterion no human checks fails its gate, and the plan goes back and files it again without end) | plana_specdraft_test.go |

## The plan loop

| Entry point | Behaviour | Damage | Who notices | Test |
|---|---|---|---|---|
| RunPlan | the session cap asks a human, who may extend; an opening the budget cannot pay escalates before any session opens | 4, 3 | the factory (money past the cap; a plan that never ends); the human on the ask | planb_planloop_test.go |
| CriteriaPass | a completed round files its next, once | 3 | the factory (a plan that never continues) | rounds_check_test.go |

## The replan

| Entry point | Behaviour | Damage | Who notices | Test |
|---|---|---|---|---|
| Replan | a replan reopens the plan and stops the one card it names; a replan of the plan stops none | 3 | the factory (running work built again under a new key) | replan_person_test.go |
| Replan | an off-main replan stops every started card; a replan of a cut card stops its open successor | 1 | the factory (a card builds on work that leaves main) | replan_person_test.go |
| AdmissionWait, RequestPlan | a card of the plan that never started waits while a replan is pending and starts with its filing | 3 | the planner (an entry it may no longer change) | replan_person_test.go, plana_evolve_test.go |
| ReplanPass, RevertGroup | a replan whose press stopped is carried out by the minute pass, and a revert that cannot start ends its replan and is not begun again | 3 | the factory (cards that wait for a revision nobody writes) | replan_person_test.go |
| FileDraft | the filed entry of a merged or started card stores with no finding; a card whose take-off never filed stays in the draft | 3 | the planner (a draft with no way to its hand-in) | replan_draft_test.go |
| FileReplan, RequestPlan | a card that merges after its drop stays in the plan; the planner reads what a card that stopped meanwhile asked for | 1 | the human (merged work the plan does not name) | replan_draft_test.go |
| RequestPlan | a replan that drops a merged key files the revert once and pauses the merge queue | 1 | the factory and the human (main broken by a wrong revert) | planc_takeoff_test.go |
| Finish, AdmitCardRevert, LandCardRevert | the repair card of a red main takes a card off main by a tool or by hand: the card ends closed as reverted, its work is filed again in its place in an open plan or outside an ended one, a card on it that has not started waits, and one that started has no session and no turn until the work is back; a revert taken back, or a fix forward, ends no card; a card held in review holds no work slot; with no card that does the work again the hold waits for a human, and a hold that ends gives way to the factory's while work that the card builds on is off main, but not for a tool card or an older revert; a second card, and every one after a conflict, is refused with the command for it | 1 and 2 | the human (work of a merged card lost without a word) | `internal/roll/takeback_test.go` |
| ReplanChild, ImpassePass | a failed card whose work others wait on goes to its plan's planner; a lone failed leaf is a case at the human until retry or close; a refused cut says retry or close | 3, 4 | the factory (dependents that wait forever) | replan_child_test.go, replan_impasse_test.go |
| PlanAnswerRefusal, Act | only the role the rung names answers a plan's question or confirms a revision | 4 | the factory (an agent confirms its own plan) | planguard_test.go |

## The switch to a plan

| Entry point | Behaviour | Damage | Who notices | Test |
|---|---|---|---|---|
| BecomePlan | the signal switches a direct card to the plan track before its first session and runs the plan loop | 3 | the factory (a card that never becomes a plan) | planb_toplan_test.go |
