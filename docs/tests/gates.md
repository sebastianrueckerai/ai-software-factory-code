# The gates part: the behaviours that count

The gates decide what merges and what a human is asked about a pull request: the checks, the
model review with its diff, the policy, migration and reproduction gates, the audit, the
criteria gate with the proofs at main, the claims a diff makes, the waivers, the plan close
with its criteria, and the answers to a human's card. Its production files are
`internal/factoryd/gates*.go`; its activities are registered in `gates_activities.go`. The
damage column is the measure's: 1 what the factory does outside, 2 stored state, 3 no wake or
no end, 4 a boundary, 5 replay, 6 what a human sees or must decide. A wrong pass is the
costly failure here, a wrong refusal the cheap one, so the list holds the doors through which
a change could merge unjudged.

## What merges

| Entry point | Behaviour | Damage | Test |
|---|---|---|---|
| Merge | merges the approved pull request at the gated head into main as factory-merge with the approver's trailers; the card keeps the merge commit, the merged event names the head | 1 | mergegate_test.go |
| Merge | refuses a head whose checks are not green, keeping the approval pending; refuses a head that moved after its gates and voids the approval, also when a checked head's green held for the synced one; refuses a plan revision that drops the card's key; holds while a plan criterion has no row | 1 | mergefail_test.go, planrev_test.go, mergegate_test.go |
| Merge | the pause of a part's move holds every merge, of a card that has its turn and of a roll too, and lets it go once the move's card ended | 1 | partpause_test.go |
| WaitChecks | checks that the pause of a part's move holds back show the pause on their card, and the wait ends as held, to start again; checks that end under the pause count | 1 | partpause_test.go |
| Merge | the pause of the merge queue, for a red main or a plan's revert, holds the merge of a card that has its turn and of a roll, and lets its own card, a repair card it does not name yet and the canary merge | 1 | mergefail_test.go |
| Merge | a card on hold does not merge and goes back to the queue | 1 | mergefail_test.go |
| Merge | a revert card merges only under the pause that names it, a plan's | 1 | mergefail_test.go |
| Merge | a failed read of the head's commit errors so the workflow retries it: nothing merges, the second read merges | 1,3 | wip_test.go |
| every gate | an interim commit is refused by the approval, the review, the audit, the checks wait and the merge, naming it, also when the base repository answers 404 for it at first, and nothing is opened or merged | 1 | wip_test.go |
| WaitChecks | a re-run's empty commit on the fork is read again until the base repository holds it, and the wait settles on its checks; a commit the base never holds ends the wait, bounded, with its 404 | 1,3 | wip_test.go |
| ApproveMerge | the console's approve decides only the pending request of that pull request, once; the project agent cannot approve before the review and the audit ran on the pushed head, a human's approve notes what did not run | 6 | approval_test.go |
| AutoMerge | on the merge rule auto a change merges without a human only on green checks, a class that is auto (high with a clear audit), a read diff within the large bound, a proof (reproduced, or the plan's criteria standing), an approving strict-improvement review and every companion at its pin; mechanical sources skip the agent's rules, a roll only under k8s/; an update's own move needs no review and no proof, but its class and the merge rule still hold | 1 | automerge_test.go |
| ChangeSet | names a head's change by its trees: the same trees the same change set, a moved tree another | 1 | changeset_test.go |

## The gates on a pull request

| Entry point | Behaviour | Damage | Test |
|---|---|---|---|
| GatePolicy | flags every way a diff skips, removes or excludes a test; a removed test that a comment the diff adds names is no finding | 1 | gatecheats_test.go |
| GatePolicy | classes the change by the most severe of its paths; an agent's change to a guarded path is forbidden, by its old path on a rename and its unquoted name on a quoted path; over the large bound the class is large and a human merges; a diff past the read bound is unread and needs a human | 1 | policygate_test.go |
| GatePolicy | on the repository that describes the cluster, the built objects raise the class: no fact leaves the class of the paths, one fact gives the second audit's class and is named on the pull request, a human's object gives class policy; the builder gets main and main with the change; a tree that does not build and a change that does not merge go back to the writer; a head that moved before the build is a moved head, with no build; a gate that runs again posts its comment once; a builder that cannot answer errors, so the gate runs again | 1 | objectgate_test.go |
| GatePolicy | tells an update card whose pull request holds the factory's own move alone, by the changes of the head and of the move's commit: a merge of main and an empty commit leave it so, a session's file, edit or undo does not | 1 | policygate_test.go |
| GateMigration | flags a migration for a human | 1 | policyfiles_test.go |
| GateReproduction | runs the filed command at the stamped base, then at the head, in a gVisor sandbox with a read token in the fetch container alone, no push credential and no project cache | 1,4 | reproduction_test.go |

## The model review

| Entry point | Behaviour | Damage | Test |
|---|---|---|---|
| ModelReview | the review is one call on the task's account that posts its verdict on the pull request; a diff past its part reads in parts, one call each, joined | 1 | reviewcall_test.go, review_parts_test.go |
| ModelReview | a review the card cannot pay for is not started, a funded one runs | 2 | reviewfunding_test.go |
| ModelReview | a re-review reads the change since the last reviewed head, and a new finding holds the merge only on a line of it | 1 | refix_test.go |
| ModelReview | that change holds a file taken back to main and stands whole in every part; with no readable or too large a change the whole diff is judged | 1 | refix_test.go |
| ModelReview | a first round may name more than ten faults | 1 | refix_test.go |
| ModelReview | a review that cannot answer is a note on the pull request and the card | 6 | reviewfail_test.go |
| ModelReview | drops a finding the repository contradicts and turns the verdict; a refuted test claim, run by its fixed argv, cannot hold the review; a sandbox that cannot start keeps every finding | 1 | claims_review_test.go |
| ChatAnswer | a typed step answers through the forced answer tool alone, with its input as the user message | 3 | gateanswers_test.go |

## The audit

| Entry point | Behaviour | Damage | Test |
|---|---|---|---|
| GateAudit | finds a planted secret and never shows it, whatever the answer's shape; an audit without a verdict is a finding; never clears past what the model listed | 1,4 | gateaudit_test.go |

## The criteria gate and the proofs

| Entry point | Behaviour | Damage | Test |
|---|---|---|---|
| GateCriteria | only a pass meets its criterion, each run read by its report; a carried criterion is met by its stored proof row; an open proof runs from the tree at the head | 1 | reading_test.go, carriedtests_test.go, open_proofs_test.go |
| GateCriteria | a criterion whose proof is not stored is held with the prover's late line and leaves no finding, and a proof or hold-out in another state runs no test; a blind proof opens to the builder only when its run ran and did not pass, a package that does not build at the head included; a proof judged broken opens with no try and its finding carries the judgment's reason and recommendation, and a row flagged before reads by its judgment; a test that passed at main waits for its `asserts` answer, runs blind on `claim`, and opens with no try on `nothing` or once its judgment ended; an opened hold-out that passes is met on the line, never counted among the criteria | 4 | blindproofs_test.go |
| GateCriteria | writes no row for a card that ended undelivered; a judgement without a verdict leaves no row; an invariant is unmet on red checks | 2 | plan_test.go, judgement_test.go, invariant_test.go |
| CriteriaGatePass | a gate that outlives the pass still writes its rows; a cut gate runs once more, then asks; the reserve it raises stays within the card's ceiling | 2,3 | gatepass_test.go |
| every gate read | every gate error line masks the URL and the bearer | 4 | gatereads_test.go |

## The plan close

| Entry point | Behaviour | Damage | Test |
|---|---|---|---|
| plan close sweep | a plan with every criterion met or waived closes once and its issue closes | 2 | closes_test.go |
| CloseHeldPlan | only an approver closes a held plan; the close waives the open criteria and the sweep ends the plan on its issue | 2 | closesweep_test.go |
| DecideCriterion | only a person waives or meets a criterion | 4 | decisions_test.go |
| standing rows | a criterion's standing row ranks the approver over the gate over the judgement over the review | 2 | standingrows_test.go |
| planCloseCheck | a stage that ended on a red main starts the next stage only once main is green | 4 | closemet_test.go |
| met on main | the rows judge main only if no card merged or was reverted after them; a writer's close takes no met from a run main no longer holds | 2 | judgedonmain_test.go, closemet_test.go |

## The supervision of a gate and the track step

| Entry point | Behaviour | Damage | Test |
|---|---|---|---|
| SuperviseGate | the bundle the supervisor model reads is scrubbed of secrets, and withheld whole when the task's tokens are unreadable | 4 | gatesupervisor_test.go, gatebundlewithheld_test.go |
| CallAll | a review's or an audit's call that nothing is booked for (never sent, or an unpriced 5xx of the provider but its 504) is asked again for 6 minutes, one that may have run once, a refusal never | 1,6 | reviewaway_test.go |
| TerminalForgejoErrors | an activity whose attempt is a pod or a model call gets the attempts past its own two or three for a gap alone: a service away, a pod the platform took, a start that met a passing fault | 1 | owntries_test.go |
| DecideTrack | the track step sends a plan card to the plan loop once, naming who answered | 1 | trackstep_test.go |
