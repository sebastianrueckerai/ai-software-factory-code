# The planning part: the behaviours that count

The planning part turns a card into a plan and runs the plan: the track rule and the card's
entry, the dependency wait with its retry and hand-over, the plan files a planner session
files through its tools, the judge that passes or refuses a revision, the questions and the
confirmation a human decides, the plan loop with its planner sessions and their bounds, the
rounds and the delta pass, the replan a person presses or an impasse fires, the take-off of
merged cards, and the switch of a card to the plan track. Its production files are
`internal/factoryd/planning*.go`; its activities are registered in
`planning_activities.go`; its routine passes are the impasse pass and the close check beside
the criteria sweep. The damage column is the measure's: 1 what the factory does outside, 2
stored state, 3 no wake or no end, 4 a boundary, 5 replay, 6 what a human sees or must
decide. Who notices: the human on the card, the ask or the board; the factory in its own
work (a merge that should not have happened, a card that never ends, money spent twice or
never, a revert that does not land); or a later agent session in what it reads (a brief, a
face, the code memory, the plan record).

## The track and the wait

| Entry point | Behaviour | Damage | Who notices | Test |
|---|---|---|---|---|
| IssueTrack, FileAgentTask | an issue's labels file its card on the process's track: human wins, agent or bug goes direct, plan only where the process has a plan track, none of them is direct left open where there is one, and a project with no direct track files no agent card | 3 | the factory (a card on the wrong process's track, or none at all) | tracks_test.go |
| Unbound, TakesNoSlot | a roll, a screening, a prover, a group revert and a red-main fix take no work slot and run outside the work bound | 4 | the factory (a merge-queue pause holds the red-main fix, or the bound stops the wrong cards) | tracks_test.go |
| Dependencies, heal pass | a card waits on open dependencies without a session and starts once they end; a dependency that failed with no replacement keeps it waiting and opens the failed-dependency question to a human; a closed dependency ends it closed; the heal pass re-signals a lost wake | 3 | the factory (a merge on unfinished work; a card that waits forever) | deps_activity_test.go |
| RetryCard | a failed work card's retry files one replacement carrying its plan path, image, rung, key and dependents, refuses a card already cut into a successor, and finishes across a failed step or a client that leaves | 2, 3 | the factory (two agents on one failure; a failed card whose dependents wait forever) | deps_retry_test.go, deps_retry_resume_test.go |
| ContinueBranch, RequestPlan | the filing continues the old card's branch onto the new card before its issue, a gone branch starts from main and says so, and a continued card carries the raises its human granted | 1, 4 | the factory (a merge missing the earlier work; a card that stops mid-work) | quest_branch_test.go |
| Go | a person's go files a human card's work as an agent card on the direct track with its class, and a card whose files are workflow-only goes to no agent | 3, 4 | the factory (workload filed on the wrong account, or no work at all) | go_test.go |

## The plan files

| Entry point | Behaviour | Damage | Who notices | Test |
|---|---|---|---|---|
| RequestPlan | a revision files only when it passes the plan's doors: the process's shape, criteria carried by cards, pinned images, no cycles, a deploy owner when the spec deploys, workflow-only cards filed as a human card; the refused revision goes back to the planner as findings | 1 | the factory (a plan that cannot be verified files cards and merges) | plana_shape_test.go, planb_file_test.go, quest_comment_test.go, planc_comment_test.go |
| RequestPlan | a filed revision creates each card once, carrying its image, the plan author's standing, the direct track's budget and its dependencies held before their issues, and sanitises the card body | 2, 4 | the factory (a card filed twice spends twice; an unsanitised body leaks a credential) | plana_filing_test.go, plana_edges_test.go |
| RequestPlan, OpenPlanQuestions | the questions humans must decide are asked once as an approval and wait; the planner cannot forge an answer or ask an answered question again; an attack question is recorded as a self-attack catch, not asked | 6, 4 | the human (a decision hidden from them, or asked twice) | quest_request_test.go, quest_questions_test.go |
| AnswerPlan, AnswerPlanQuestions | each answer signals the waiting plan and the last resolves the approval; a batch with one bad entry stores and signals none; a stale revision refuses | 3, 2 | the factory (a plan that never comes back; a half-stored answer) | quest_answer_test.go |
| AskConfirmation, AnswerPlanQuestion | the factory answers an identical refiled confirmation itself and asks once across a retry, and a human's answer stands over it | 6, 2 | the human (asked again for a decision already made) | planb_file_test.go |
| ConfirmedByAnswers, AskConfirmation | the decision field answers the confirmation alone: a confirm files, a revise carries words back to the planner, words alone file nothing | 1, 2 | the factory (a plan files that a human sent back) | rounds_decision_test.go |
| FilePart | the plan draft holds the parts the run filed: a part filed off the run's step refuses, an amendment refiles the newest revision (unstarted cards move, started cards keep their image and rung, a dropped started card stops), a refile of the newest revision is a no-op, and a refused filing keeps its plan and findings as the draft the run restarts from | 2, 3 | the factory (a stale part corrupts the draft; a planner that restarts blind re-runs paid steps; a dropped card that keeps running) | quest_amend_test.go, quest_draft_test.go |
| FilePart, CodeMemory | the exploration's map is stored as the card's code memory and outlives the draft; the planner and the later cards read it, and a remember adds to it | 2 | a later agent session (it plans without what the explorer read) | parts_map_test.go |
| CardBrief, CardBody | a filed card's issue carries its brief and names its cited criteria by kind, and the gateway serves the brief to the session | 6, 1 | the human on the issue; the agent session on a wrong objective | parts_brief_test.go, planc_comment_test.go |
| RoundLine, RoundItems | the board names a plan's rounds and what each holds | 6 | the human on the board | rounds_rounds_test.go |
| Finish | a card's end is recorded once whatever often its finish runs, and a plan whose cards are all done records the plan's end once, tells its issue and closes the cards' issues | 2, 6 | the human (a card that failed with no end told, or asked twice; a plan closed twice) | endevents_test.go |

## The plan loop

| Entry point | Behaviour | Damage | Who notices | Test |
|---|---|---|---|---|
| RunPlan | the planner's findings and the writers' comments go back into the next session, a planner's question goes to a human and its answer comes back, the issue's close ends the run, and the filing waits for the cards the revision drops | 3, 1 | the factory (a plan that never ends; a revision filed over running cards) | planb_planloop_test.go |
| RunPlan | a planner session that cannot start costs no attempt and keeps its findings; the day or month cap asks a human, whose answer buys one session; an opening the budget cannot pay escalates before any session opens | 4, 3 | the factory (money past the cap; a plan that never ends); the human on the ask | planb_planloop_test.go |
| CriteriaPass | a completed round files its next; a plan whose issue a human closes ends; a closed plan between rounds closes; a failed reopen heals on the next sweep | 3 | the factory (a plan that never continues, or never ends) | rounds_check_test.go |
| DeltaPass | the delta round files one delta card per due run within its bound, sends a broken answer back with its rule, refuses after three broken answers, and reads the criteria the way the close does | 1, 4 | the factory (a round that files nothing, or spends past its bound) | rounds_delta_test.go |
| FilePart | a revision files only its round on top of the settled entries; a key its successor merged settles; a settled key cannot be taken off main by the planner | 2, 4 | the factory (a settled card re-filed and spent twice) | rounds_file_test.go |

## The replan

| Entry point | Behaviour | Damage | Who notices | Test |
|---|---|---|---|---|
| Replan | a person's replan stops a plan's started open cards and reopens it, refuses a second press, replans a successor's plan, signals a direct card, and queues a final card again with its issue open; its comment is cut and sanitised; a replan with off main takes the plan's merged cards off main and pauses the queue | 3, 4 | the factory (running work that keeps spending); the human (their words unscrubbed) | replan_person_test.go, replan_direct_test.go |
| Replan, Forgejo | a replan spares the merge gate's trigger card, fails safe when the pull request cannot be read, and files the revision before the card ends | 1, 3 | the factory (red main stays red) | replan_gate_test.go |
| ReplanChild, ImpassePass | a failed card whose work others wait on goes to its plan's planner: a second cut joins the running replan, a failed reopen heals on the retry, the waits move with Forgejo down, a lone failed leaf is a case at the human until retry or close, and the planner is funded net of its holds up to the default budget once | 3, 4 | the factory (dependents that wait forever; money spent twice) | replan_child_test.go, replan_funding_test.go |
| ImpassePass | the impasse pass fires once per card and leaves a failure nobody waits on alone | 3 | the factory | replan_impasse_test.go |
| ReplanStopped | a replan waits for the cards it stops before the planner replans, a dropped card closes without a step, and the wait reads as pending until a refused switch or the revision ends it | 3, 5 | the factory (the planner replans over running cards) | replan_stopped_test.go |
| RequestPlan | the replan's filing judges its revision against the plan's record and refuses a revert naming a card it cannot take off main | 1 | the factory (a revert that leaves main broken) | replan_findings_test.go |
| RequestPlan, FilePart | a replan that drops a merged key files the revert once and pauses the merge queue; a red-main pause keeps the cards on main; an unnamed merged omission stays on main | 1 | the factory and the human (main broken by a wrong revert) | planc_takeoff_test.go |
| PlanAnswerRefusal, Act | only the role the rung names answers a plan's question or confirms a revision, an off-main replan is a human's alone, and the answer tools refuse a confirmation whose revision is gone | 4 | the factory (an agent confirms its own plan) | planguard_test.go |

## The switch to a plan

| Entry point | Behaviour | Damage | Who notices | Test |
|---|---|---|---|---|
| BecomePlan | the signal switches a direct card to the plan track: the row moves, the planner's block names the branch head, a card that cannot switch is refused and runs on, and a switch that fails for good fails the task | 3 | the factory (a card that never becomes a plan, or never ends) | become_plan_test.go, planb_toplan_test.go |
| SupersedeApproval | a superseded plan approval denies the merge approval alone | 1 | the factory (an unconfirmed plan merges) | become_plan_test.go |
| ReplaceCard, CreateSuccessor | a card that takes another's place in a plan takes its key, dependencies and dependents in one write: a successor of a running card, and an agent card handed a human card's place; a retry's replace refuses a card waiting on a human | 2, 3 | the factory (a dependent that waits forever on a card that no longer works the plan) | plan_edges_test.go |
| SetTaskPlanRevision, UpdatePlanCardBrief | a card's plan revision is pinned at its first stamp, a prover's stamp follows its round, and an amended brief replaces the stored one | 2 | the factory (a card that runs against a revision other than its own) | plan_edges_test.go |
| AnswerPlanQuestions | a batch never overwrites an answer that lands while it runs: its write waits on the row and, once the other answer commits, stores nothing and answers as answered | 2, 6 | the human (an answer overwritten unseen) | quest_race_test.go |
