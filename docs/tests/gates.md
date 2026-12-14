# The gates part: the behaviours that count

The gates decide what merges and what a human is asked about a pull request: the checks, the
model review with its diff, the policy, migration and reproduction gates, the audit, the
criteria gate with the proofs at main, the claims a diff makes, the receipts, the waivers,
the plan close with its criteria, and the answers to a human's card. Its production files are
`internal/factoryd/gates*.go`; its activities are registered in `gates_activities.go`. The
damage column is the measure's: 1 what the factory does outside, 2 stored state, 3 no wake or
no end, 4 a boundary, 5 replay, 6 what a human sees or must decide. Who notices: the human on
the card, the press, the ask or the receipt; the factory in its own work (a merge that
should not have happened, a card that never ends, money spent twice or never); or a later
session in what it reads (a face, a brief, a receipt, the timeline).

## What merges

| Entry point | Behaviour | Damage | Test |
|---|---|---|---|
| Merge | merges the approved pull request at the gated head into main only, as factory-merge with the approver's trailers; refuses a head whose checks are not green, a head that moved after its gates, and a plan revision that drops the card's key; the card keeps the merge commit, the merged event names the head | 1 | mergegate_test.go, mergefail_test.go, movedhead_test.go, planrev_test.go |
| Merge | lands every refusal on the right next state: a pull request merged meanwhile is a merge credited to whoever merged it, a moved head voids the approval and names the withdrawal, a conflict goes back to the agent, a forge refusal keeps the approval pending for another press, a forge still checking is retried on the bound to a merge, a plan card whose plan cannot be read holds on an unread line, a plan card held by an unjudged criterion names who settles it, and the failure of the retries is told on the pull request with the approval standing | 1 | mergefail_test.go, mergewait_test.go, mergegate_test.go |
| RequestApproval | the merge ask opens once however often it is pressed, the console's approve decides only the pending request of that pull request, the project agent cannot approve before the review and the audit ran or a stage the card's process does not list; the ask names the review that did not run and what lifts its refusal, a factory pull request's forbidden paths first, and carries the rerun-or-merge choice | 6 | approval_test.go, mergegate_test.go, policyfiles_test.go |
| Unjudged | the press's unjudged read splits the plan's criteria by who settles them, the integration card's rows through a landed successor | 6 | mergegate_test.go |
| AutoMergeNote | on the merge rule auto the gates approve the head naming what they found met; an automerge that cannot be approved is refused before any merge | 1 | automerge_test.go, mergefail_test.go |
| ChangeSet | names a head's change by its trees at the merge base: the same trees the same change set, a moved tree another, an unreadable one "" that runs the gates again; the workflow compares it to skip the gates only on a head that changed nothing the gates judged | 1 | changeset_test.go |
| AutoMergeNote, RequestApproval | the merge decision records its fact: one gate_head row per card and head with the reading it judged (the bound, the policy version and the file and line counts), keeping the first on a retry and reading a new head again | 6: the panel that answers how many cards crossed their bound reads nothing, or a reading the gates never made | facts_test.go |
| GateReproduction | the reproduction pod carries no project cache: its go and npm caches are its own emptyDirs, so the command a card names cannot read cached state of any project | 4: a reproduction that runs beside another project's cache | repro_cache_test.go |
| RecordMergeReceiptAndComment | the merge receipt derives from the records, builds identically with its version, is stored once, and posts one comment | 2 | receipt_test.go |

## The gates on a pull request

| Entry point | Behaviour | Damage | Test |
|---|---|---|---|
| GatePolicy | flags every way a diff skips, removes or excludes a test, flags a test file renamed away from the suite, and caps the report at ten | 1 | gatecheats_test.go |
| GatePolicy | a change to a guarded path is forbidden: an agent's change is refused, a factory pull request waits for a human, a factory file's removal is no finding; the paths the diff parser misses come from the file list, a rename out of a guarded directory counts its old path | 1 | policygate_test.go, policyfiles_test.go |
| GatePolicy | classes the change by the most severe of its paths; over the large bound the class is large and a human merges, a plain revert merges, a group revert is large too | 1 | policygate_test.go, policyfiles_test.go |
| GatePolicy | refuses a head that moved after its checks, and takes the pin and the review from the version in force | 1 | movedhead_test.go, planrev_test.go |
| GateMigration | flags a migration for a human | 1 | policyfiles_test.go |
| GateReproduction | runs the filed command at the base the filing pinned, then at the head, in a sandbox; an ordinary card shows the bug at its stamped base; a guard-class card reproduces in test without a base pod; a card with no command runs nothing | 3 | reproduction_test.go, reproduction_base_test.go |
| GateReproduction | only an alert's card takes the agent's filed command; an alert without a filing is unfiled | 4 | reproduction_test.go |
| GateReproduction | a sandbox that cannot start or an unpinned image escalates without a pod; a not-a-repository signature names the sandbox rule instead of a code verdict, a plain refusal keeps no signature; a transient probe is an error for the retry | 6 | reproduction_test.go |

## The model review

| Entry point | Behaviour | Damage | Test |
|---|---|---|---|
| ModelReview | reads the diff within its bound: a fitting diff whole, a past-the-bound diff in parts, one call per part, the parts joined with the first fifty findings kept, a big file by hunks in pieces, a refused batch again one by one; a diff past the read bound makes no call and needs a human, the file list stands in for it | 1 | reviewparts_test.go, review_parts_test.go, policygate_test.go |
| ModelReview | the review is one call on the task's account that posts its verdict on the pull request; a moved head is named without a model call; without a review model it is a note; the funding: a review the card cannot pay for is not started, a budget or month cap refusal is a note with its trace and writes no row | 1 | reviewcall_test.go, review_test.go, movedhead_test.go, reviewfunding_test.go, integrationreview_test.go |
| ModelReview | the funding's estimate is the gateway's hold until a settled call calibrates it, and prices a premium call on big past the premium month | 4 | reviewfunding_test.go |
| ModelReview | drops a finding every one of whose claims the repository contradicts, and turns the verdict; keeps a finding a claim cannot check; a refuted test claim cannot hold the review; a run that shows what the claim asserts upholds its finding; carried claims settle the next round; a symbol the diff removes at main is not contradicted by main's use | 1 | claims_review_test.go |
| ModelReview | the review of an integration card reads its own diff in one call and judges no criterion; names the plan's criteria; hands an unmet uncited criterion to the planner as a due and stores no row of its own | 6 | integrationreview_test.go, planrev_test.go, evidence_test.go |
| ModelReview | reads an outsider's brief without its hidden comments | 4 | reviewcall_test.go |
| ModelReview | waits the supervisor timeout of the pinned version; a review that cannot answer is a note on the pull request and the card | 6 | reviewfail_test.go |

## The audit

| Entry point | Behaviour | Damage | Test |
|---|---|---|---|
| GateAudit | reads the diff in parts and joins: a part's no-verdict stands past the cap, a diff past the bound, thirty refused parts and a card that cannot pay are one finding each; never clears past what the model listed; counts the parts' findings by text; maps the model's file onto the diff; reads a big file in pieces | 1 | gateaudit_test.go |
| GateAudit | finds a planted secret and never shows it; a person's confirmation settles a finding and survives another run, a finding it does not cover stands, the audit clears beside green checks, the unconfirmed findings are listed, the finding's identity is its checklist number | 4 | gateaudit_test.go |
| GateAudit | skips a project without audit, and records its attempt as a fact row the timeline holds | 2 | gateaudit_test.go |

## The criteria gate and the proofs

| Entry point | Behaviour | Damage | Test |
|---|---|---|---|
| GateCriteria | runs only for a done plan at rest and for each round's own integration card; a delta card's rows land on the integration card; the successor runs the gate on its own head; a feature card and a card no plan filed are skipped; an integration card that pushed nothing leaves the criteria to the gate on main, which keeps its attempts across restarts | 2 | doneplanpass_test.go, plan_test.go, perroundgate_test.go, deltacards_test.go, criteriagate_skip_test.go, carried_test.go |
| GateCriteria | open proofs run from the tree at the head; a carried criterion is met by its stored proof row without a run; only a pass meets its criterion, each run read by its report; a suite is read as a directory of the repository | 3 | open_proofs_test.go, carried_test.go, carriedtests_test.go, reading_test.go |
| GateCriteria | opens a blind proof once: the event before the row records no second event; a blind proof the pod never ran stays stored and opens nothing | 2 | open_proofs_test.go |
| GateCriteria | judges a judgement proof's artifact by one model call, stores it, and nothing else judges it; the gate judges only on artifacts it stored and read back | 2 | more_test.go, faults_test.go, judgement_test.go |
| GateCriteria | holds its verdict while the head's checks run within the bound, ends the run as ran past it, and the bound counts across a restart; an invariant follows the checks with no pod and is unmet on red checks, the findings the builders' | 2 | gatechecks_test.go, invariant_test.go |
| GateCriteria | records the head it judged, no head for another head's checks, and the cards and revision a run judged; a card that ends after the gate makes the gate due again on main | 2 | plan_test.go, gateredue_test.go, invariant_test.go |
| GateCriteria | writes no row for a card that ended undelivered, and refuses gate runs for it | 2 | plan_test.go, cardgroups_test.go |
| GateCriteria | the proofs pod: a pod that takes no list fails the gate and the activity runs again, a list past the worker's bound fails for good and starts no pod, a log that ends early keeps the runs it reported, a platform-ended pod says so on the entries it did not reach, a pod that never leaves pending ends with its context, a start that cannot be made escalates | 3 | pod_test.go |
| GateCriteria | asks the human to wait for a prover that is not done and runs no pod; a late judgement criterion is held with its line on the card; a plan with no runnable criterion runs no sandbox; a plan whose only criterion is an invariant starts no pod | 6 | wait_test.go, invariant_test.go, plan_test.go |
| CriteriaGatePass | runs the queued plans one at a time on the reserve it raises; a gate that outlives the pass still writes its rows; a pass with less time than a run starts no second run; a pass mid-run decides nothing on the rows of the moment; the pass closes an open group's plan and the group with it; the pass finishes a plan close; it reads no timeline while the plan lies at rest; a plan closed mid-read gets no raise and no run; its queue is the close's read: the open groups, the plans awaiting their criteria, between rounds, or with a card in the merge queue, every card in the group of its plan | 3 | gatepass_test.go, doneplanpass_test.go, midrunpass_test.go, planclose_test.go, closewaivers_test.go, gateatrest_test.go, gaterechecks_test.go, cardgroups_test.go |
| CriteriaGatePass | the tests a human asked for run once per ask; a second ask of the same plan queues nothing | 3 | askcriteria_test.go |
| rerun_criteria_gate hold | a plan-criteria case whose gate last judged another head than main's reruns the gate on main once per head and holds its case for it | 3 | criteriarerun_test.go |
| GateTrigger | a replan spares the criteria gate's trigger card, and a card that is no gate trigger stops for its replan | 2 | gatetrigger_test.go |

## The plan close and the asks

| Entry point | Behaviour | Damage | Test |
|---|---|---|---|
| CheckClosePlan | the close check holds a closed card with open promises, names who settled the criteria, and a confirmation is refused while a card is not delivered | 6 | whosettled_test.go, productionhold_test.go, confirmations_test.go |
| CloseHeldPlan | an approver's close waives the open criteria, records the plan-closed row with its waivers, and the sweep ends the plan on its issue; a close while a card runs records the waivers and the sweep records the close once it ends; a person's confirmation meets the open criteria and closes the plan | 2 | closewaivers_test.go, closesweep_test.go, productionhold_test.go |
| DecideCriterion | only a person waives or meets; a decision needs a known verdict, a reason and a real criterion; a person confirms only the human kind; a store refuses a waiver of a criterion that stands met | 4 | decisions_test.go, productionhold_test.go |
| GrantCriteria | files one due per open criterion, nothing once settled; a second grant on a refused revision files its own due; the grant counts the open criteria as the close does, so a review row on an unmerged card settles nothing | 6 | grants_test.go |
| standing rows | a criterion's standing row ranks the approver over the gate over the judgement over the review, a row of another kind is stale, and a criterion stays open until its standing verdict is met or waived | 2 | standingrows_test.go |
| met on main | the rows judge main through a landed successor by merge times and reverts; a close reads the gates met on main by the run's start and takes no met from a run main no longer holds; a close waives only what no row settles; a reverted merge marks the gate due; a plan whose rows were withdrawn is visited again | 2 | judgedonmain_test.go, mainrows_test.go, metonmain_test.go, closemet_test.go |
| PlanDelivered | a delivered card is read through its successor; a confirmation over gate rows off main closes the plan; an approver's close waives only what nothing settles on main; an approver's waiver stands beside a met gate row off main | 2 | productionhold_test.go |
| plan close sweep | a plan with every criterion settled closes once and its issue closes; a plan whose cards ended with criteria open asks its gap once and again when the gap changes; a denied gap never asks again; the sweep ends a held plan whose every promise settled and withdraws its ask; the held ask gives way to a new set and a settled ask holds the plan open; a plan holding a merge by a row alone refuses a writer, a plan without a reverted merge holds nothing | 6 | closes_test.go, gapasks_test.go, closesweep_test.go |
| plan close sweep | the close survives its failures: the finish retries after a failed comment, a failed issue close leaves the close standing for the heal pass, a failed factoryd close ends closed once and stores the words, a close whose events row fails records nothing until the next pass, an issue a person closed already hears the closing words once | 2 | planclose_test.go, closesweep_test.go |
| plan close sweep | a plan without criteria closes once every card is done or closed and stays open while a card is failed or merged; a plan waits for its leaf's successor; met promises wait for a running card; a plan under replan neither closes nor asks; later rounds hold it open; a failed card's gap ask survives until an approver's close ends it; a person-closed plan card closes its group | 3 | planclose_test.go |
| the gap's ask | the gap waits for a successor and asks once it ends; a granted card answers the gap before the next ask; a rerun ask whose criteria all have rows gives way to the gap ask and the close resolves it | 6 | gapwaits_test.go, gapasks_test.go |

## The supervision of a gate

| Entry point | Behaviour | Damage | Test |
|---|---|---|---|
| SuperviseGate | reads only the tripped attempt's run, offers the allowed actions of it, and a late answer is recorded and dropped | 6 | gatesupervisor_test.go |
| SuperviseGate | escalates a malformed answer and a run out of waits or retries; a merge trip cancels the merge; an ended run is noise; a roll asks no model; the checks wait waits | 6 | gatesupervisor_test.go |
| SuperviseGate | scrubs the bundle of the task's git tokens, and withholds the whole bundle when the tokens are unreadable | 4 | gatesupervisor_test.go, gatebundlewithheld_test.go |
| DropTrip | judges the alert as an ended attempt, the watch signals a machine gate's trip, and a withdrawn ask tells the issue and the card | 2 | gatesupervisor_test.go, gatewatch_test.go |
| GateWatch | moves the task to the activity's gate and alerts once per overrun; a wait extends the bound once, a retry ends the attempt | 3 | gatewatch_test.go |

## The answers, the labels and the names

| Entry point | Behaviour | Damage | Test |
|---|---|---|---|
| ChatAnswer | every typed step answers through its registered type with the answer tool alone; a miss is asked once more on its rung with its refusal, a second failure is the call's error, a rung no cut fixes asks a human, repeated misses climb to premium and a step on premium fails to a human | 3 | gateanswers_test.go, reviewfail_test.go |
| ChatAnswer | the doors that read a model's text whole: an answer in prose or past its slack goes to rung one or stands, the tool's JSON inside prose is taken, a key one letter off is renamed, a reply cut at the output limit retries with thinking off | 3 | gateanswers_test.go |
| TextFact | every label step answers its label alone; a label at or above the bound stands without a chat call, below it falls to the small chat model and keeps both answers; a purpose the labels leave out asks the chat model alone; a failed text fact is an error and a non-fact purpose asks nothing | 3 | labels_test.go |
| DecideTrack | the track step sends a plan card to the plan loop once and keeps a card that carries a pull request direct; an answer that is no track keeps the card direct and asks for the repair; no answer starts no session | 1 | trackstep_test.go |
| GateCompanion | reads the pins live and records the read's cause; companion pins hold and release the merge | 1 | gatecompanion_test.go, mergegate_test.go |
| ThinIssue | the thin-issue check asks the card's author once when the issue is thin, records the check once and first, and answers from the record without a second call; a reproducible issue runs as filed, and a check whose answer is no yes or no files the step's repair card | 6 | thinissue_test.go |
| Namer | a filed open plan is named once per sweep, and a plan whose card failed or closed costs no call; a name another open plan holds is refused and the retry lists it, a closed plan's name is free again; a cut to a taken name leaves no name and files a repair card; no rung makes a name leaves the plan unnamed; a second missed plan is named once on the standing repair card | 1 | plannames_test.go |
| GateEvidence | a verdict row's evidence reads back in its parts on the card | 6 | evidence_test.go |

## Failed reads

| Entry point | Behaviour | Damage | Test |
|---|---|---|---|
| every gate read | a failed read waits instead of failing the run, and every gate error line masks the URL and the bearer | 4 | gatereads_test.go |
| ModelReview | a card citing a design ruling is refused unless its clauses with the repository's other cards cover the ruling's screen after, and a clause the entry lacks, a citation stating none, an entry or a decisions file the document repository does not hold refuses it too, whatever the model judged | 6 | shipsruling_test.go |
| every gate | an interim commit (the factory's work-in-progress push) is refused by the approval, the review, the audit, the checks wait and the merge, naming it, and nothing is opened or merged | 1 | wip_test.go |
| Merge | a failed read of the head's commit errors so the workflow retries it: nothing merges, the approval stands, the second read merges | 1,3 | wip_test.go |
