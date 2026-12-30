# The behaviours of chain that count

The chain watches main after a merge and runs the checks of every pull request: it reads main's CI runs into one verdict per head, ends a merged card only once a green run covers it, files and closes the repair of a red head, asks about a stalled head, re-runs a job the platform killed, and spawns each CI job's runner in a namespace of its own. Its production files are `internal/chain/chain*.go`, and in the engine `chain_failedtests.go` and `chain_killedcheck.go`, the part's methods on the failed tests and the killed jobs. A wrong pass, a card ended or a job read green that is not, is the costly failure; the damage column names the measure's classes: 1 what the factory does outside, 2 stored state, 3 no wake or no end, 4 a boundary, 6 what a human sees or must decide.

## The verdict of main

| Entry point | Behaviour | Damage | Test |
|---|---|---|---|
| poll | only push runs on main are the chain; a later run carries the cards merged since the run before it; a card merged under k8s/ alone rides the run of the commit below it | 2 | carry_test.go, late_test.go |
| poll | the head is the AND of every run on its commit; a skipped run, or one not ended, holds it pending; a run cancelled on main's head fails it as a failed run does; a required context missing or pending holds it, failure and error fail it; an older run never unseats the newest verdict | 1 | carry_test.go, verdicts_test.go, headrow_test.go |
| poll | a run whose test the workflow skipped for a newer head takes the next tested run's verdict; a run that tested its own commit keeps it; a run cancelled on a commit main has left, by main's head read after the run list, files no repair card, runs nothing again and leaves its cards to the next run's verdict | 1 | superseded_test.go, platformcancel_test.go |
| poll | a merged card ends only once a green run at or after its carrying run covers it; a green run of a commit with a pending required context covers nothing; every tick ends the covered cards, a failed end stopping no other | 1 | coverage_test.go, ends_test.go, verdicts_test.go |
| poll | a merged card the chain never carries alerts past the stall bound; a repository the token cannot see alerts until it is seen; a store fault fails the poll until it clears; a failing repository stops no other | 3 | ends_test.go, serving_test.go, faults_test.go, polling_test.go |
| poll | a companion head that reaches a held plan card's pin wakes the card once | 3 | companions_test.go |

## A red or stalled head

| Entry point | Behaviour | Damage | Test |
|---|---|---|---|
| poll (`MainFix.Judge`) | a red main pauses the merge queue of its project, whichever it is, and runs its red jobs again once; red again it files one repair card, which starts past a full work limit, or a human's card without agents; a flake files no card and no alert; a repair card that found nothing to change is followed by one red main card that offers the re-run; a card that a human closed while main stays red is followed by a new one; a repair card that closed into a successor stays the pause's repair; a project the poller stops serving loses its pause and its card says why, and one that the token does not see keeps it | 1, 3 and 6 | repairs_test.go, serving_test.go, `internal/roll/mainfix_repair_test.go`, `internal/roll/mainfix_stall_test.go` |
| poll | a required context that is red on green runs pauses no queue and files one repair card per repository, once the runs ended, an agent's or, without agents, a human's, and none for the factory's own; the card closes once a head is green, which covers the merged cards; an agent's card that closes with nothing to change asks a human once; a merged fix holds its own head alone | 6 | repairs_test.go |
| poll | a stalled run files one human card and runs nothing again; a dismissal holds until the head changes; a green head closes the card | 6 | stalls_test.go |
| poll, WaitChecks | a run the platform took down (every red job cancelled, a runner pod's death naming a platform cause) runs its red jobs again once, on main with no repair card and no red alert, on a pull request with no red verdict; a cancel no platform death explains stays red; a cancelled head with none is red at once and runs again once; a read that fails holds the head for the next tick until 10 minutes past the run's end | 1 and 6 | platformcancel_test.go |
| poll, WaitChecks | a job that failed while a part of the cluster moved, the factory rolled or the pause of a move held runs again once, on main with no repair card and no red alert, on a pull request with no red verdict; red again, or outside every such time, it is an ordinary red, and a green or running run beside it on the head does not hide it; the time in which the case about a revert waits for a human is outside, but for a pause that stands, and that of another case is not | 1 and 6 | clustermoved_test.go |
| poll, CommitVerdict | the one re-run waits up to 10 minutes for the dependencies; a run whose re-run Forgejo refuses files main's repair card and is left out of a commit's verdict; a move recorded late still gets its re-run | 1 and 6 | clustermoved_test.go |
| poll, WaitChecks | a run whose jobs Forgejo cancelled before a runner took them, because a pause held them back, is no verdict: it waits while the pause stands and runs again after it, also at a second attempt, after a pause that waited for a human and after one that ended before its card; with no pause, or cancelled more than an hour after one, it is red | 1 and 3 | clustermoved_test.go |
| WaitChecks | a re-run that ends green between the read of the statuses and the read of its run is read again, and not judged on the old red status | 1 | rerunchecks_test.go |
| WaitChecks | a Forgejo that is away is read again within the one attempt | 3 | clustermoved_test.go |
| WaitChecks | a job killed at its first attempt is re-run once and its pass counts; a re-run that ends red gets no second; a job that failed for itself is never re-run; the runner is read at the log's head, never its forgeable tail; Forgejo's error text reaches the findings scrubbed | 1 | killedjobs_test.go |
| WaitChecks | a head that fails only what the commit that paused the queue fails too waits while main is red, its card saying why, also while a newer run of main has reported nothing; another failure, or the repair card's own, is judged at once | 4 | mainfailures_test.go |
| WaitChecks | every red job is named, a cancelled or cut job as red, a token in a package name masked; a head failing otherwise than main does is never marked as main's failure | 1 | redtests_test.go, mainfailures_test.go |

## The runners of CI

| Entry point | Behaviour | Damage | Test |
|---|---|---|---|
| spawn | a waiting job gets an ephemeral runner in a namespace of its own with no credential but its registration; one runner per job across restarts; the live runners stay under the cap; the pull-request check ends before its pod's deadline | 4 | spawn_test.go |
| spawn | a build job gets a throwaway VM only its runner reaches, waits for a VM slot, and its teardown releases the VM | 4 | buildvms_test.go |
| spawn | a smoke job reaches staging only for a push to main, and staging stays closed while the push cannot be read | 4 | smoke_test.go |
| spawn | no two heavy jobs go to a node with room for one; a job no node has room for is raised, but not while it waits behind a running runner pod or session pod; a runner that cannot pull its image gives its room back | 3 | placement_test.go, pulls_test.go |
| spawn | main's check that no node can hold is raised after ten minutes though other work runs, and one that waits behind a session, a runner or the cap of live runners after an hour, as a cause of its own | 3 | maincheck_test.go |
| spawn | a job that the pause of a part's move holds gets no runner, raises no alert, stands in no line for a node, and its queue time counts from the end of the pause | 3 | placement_test.go |
| teardown | a finished runner is torn down and deregistered; an agent's namespace is never the spawner's; a runner pod that ended Succeeded while deleted has its death stored | 4 | teardown_test.go |
| `BuildVMs.Provision` | a build VM's server row is registered before the server is created, the cap holds the slot until a VM is released, and a failed provision releases what it made and pauses claims for a minute | 1 and 2 | buildvm_provision_test.go |
| `buildVMUserData` / `buildVMFirewallRules` | a build VM serves buildkitd mTLS-only for its own name and admits no buildkitd source beyond the cluster's addresses, with egress to DNS and the web alone | 4 | buildvm_provision_test.go |
| reconcile / `BuildVMs.Gone` | a job whose machine is gone (deleted, off, or unknown to a restored registry) while its runner runs has its runner pod's platform death stored, then its run cancelled, never the cancel without the record, and a refused cancel goes again at the next poll; a runner that lost its machine before its job is replaced | 1 and 3 | machinegone_test.go |
| WaitChecks, SyncWithMain | the red head of a card that the factory holds gets no verdict until the hold ends, and main comes into no branch whose card is on hold or waits on a red main | 1 | mainfailures_test.go, syncwithmain_test.go |
