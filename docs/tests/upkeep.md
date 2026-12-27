# The behaviours of upkeep that count

The part keeps the platform current without a human: the vulnerability scan, the update pass
with its cards' moves and drops, the moves of a cluster's parts with their canary, the one-shot upstream pods
with the copy of a pull request's new build inputs, and the imager. Rows grouped by pass; the
damage cell names who notices within a week: a human on their screen, the factory in its own work, or a
later agent session in what it reads.

## The scan pass

| Entry point | Behaviour | What breaks when it is wrong | Test |
|---|---|---|---|
| `scanPass` | The pass scans every active project's main against the store's copy of OSV's database of the day, reading the findings and ecosystems out of osv-scanner's JSON, and a fixable finding whose package a unit of the update list names starts that project's update run for those units with the findings in its input. | 1, and the human on the scan card: the update that removes the vulnerability never starts, and the finding lands on the human's card instead. | `bump_scan_test.go`, `scan_run_test.go` |
| `scanCard` | The findings no update moves keep the project's one scan card, a fix whose move the update dropped among them, with the dropped pull request. | 6: the human decides from this card; a lost card hides standing vulnerabilities, a lost close leaves a card that lies, and a dropped move the scan starts again each day never reaches anyone. | `bump_scan_test.go` |

## The update pass

| Entry point | Behaviour | What breaks when it is wrong | Test |
|---|---|---|---|
| `updatePass` (`fileBump`) | Each listed move without a card files one queued card with no pull request, and the same list again files none. | 1 and the human on the board: a unit never moves, or each night files its card again. | `bump_pass_test.go` |
| `updatePass` (`retarget`) | A card no session worked on takes a newer listed version in place: a queued one its text, one in review one more commit on its pull request. One a session worked on stays. | 1 and 3: the card merges a version already behind, or a session's work is lost under a new move. | `bump_pass_test.go` |
| `updatePass` (`closeUnlisted`) | A queued card whose unit the list names no more closes, and one the list names as failed stays. | 3: the queue holds cards with nothing to do. | `bump_pass_test.go` |
| `updatePass` (`dropped`) | A dropped version gets no card, and the unit's next version, a digest too, does. | 4: each night pays again for a version that cannot pass, or one failure ends a unit's updates for good. | `bump_pass_test.go` |
| `updatePass` (scan units) | The units the scan names get priority 2 and what the scan found, on a new card or a queued one, and the nightly run lowers none. | 1: a known vulnerability waits behind every other update. | `bump_pass_test.go` |
| `updateRoutine` (weekly report) | Monday's scheduled run tells the inbox which units stay and why, and another day's tells nothing. | 6: the human never learns that a unit stopped moving, or hears it each night. | `bump_pass_test.go` |
| `updatePass` (`heldCard`) | Held lines and `round` lines the update round moves that are behind file one human card naming each, and none while it waits or within 60 days of its filing. | 6: the human never learns that the nodes or the tools stand behind, or is asked every week. | `bump_pass_test.go` |
| `bump.Bump` (`moveSnapshot`) | `DEBIAN_SNAPSHOT` follows the Debian image the Dockerfiles build on, and a Debian line no Dockerfile names moves alone. | 1, noticed by the factory: the images install the packages of another Debian release's day. | `internal/bump/bump_test.go` |
| `bump.MoveHeld` | The update round's move takes a `name:tag`'s tag exactly, with its group, and a bare name's newest of its major; a newer major and a line no name names stay. | 1 and 6: the round runs a version the lists do not hold, or one the Talos release does not support, and fails back. | `internal/bump/bump_test.go` |
| `bump.Bump`, `bump.MoveHeld` (`round`) | A `round` line with a newer minor of its major stays in its minor in the update and is listed behind, the round's `name:tag` moves it to that minor with its group, and a newer major fails. | 1 and 6: Forgejo, Temporal or LiteLLM change their stored data in a weekly update that cannot roll it back, or never leave their minor. | `internal/bump/bump_test.go` |
| `bump.MoveHeld` (refusals) | A tag of a newer major fails its group, a name of no held line fails the move before any lookup, and a bump that names a held group leaves it. | 1: a held line moves to a major nobody chose. | `internal/bump/bump_test.go` |
| `upstream-bump -held apply` | Only the flag moves a held line: it writes the lines and prints each moved line and the round's arguments. The update file's `apply` names no flag, a flag among the units is refused, and `apply` that names a held group leaves it. | 1: the weekly update moves a node's image that the cluster does not run, and breaks the way to undo a change. | `cmd/upstream-bump/main_test.go` |
| `BumpMove` | A card's start commits the move on its branch, cut from the main of that moment, with the card's text. Main that holds the version leaves nothing to move, and a changed workflow file is refused, but not the rule program's toolchain. | 1: the pull request takes other changes off main, or Go never moves. | `bump_pass_test.go` |
| `updateLookup` | The store copies each new pin before the pull request opens, and a pin it lacks holds the unit back with why. | 1, noticed by the factory: a pull request that merges without the store's copy breaks every build on main. | `bump_pass_test.go` |
| `UpdateTurn` | A project's update cards start one at a time, the higher priority first, then the older, a held one ahead of none, a part's card ahead until its test is over, and none starts once those of the last 24 hours spent `budget_eur`. Queued ones count in no queue. | 4 and 3: moves collide in the merge queue, the updates spend past their budget, or they stop the refill of the board. | `internal/engine/updateturn_test.go` |
| `closeUpdate`, `RequestInfo` | A stop that would face a human closes the update card instead, an agent's request for information too. A cause outside the card leaves the version to the next run. A monitor flag closes nothing. Below full auto the merge approval waits for its human. | 6: the human answers for a version nobody asked about, loses the approval they kept, or a provider's bad night drops good versions. | `internal/ladder/updatecard_test.go` |
| `GatePolicy` (pins) | The pin files of `factory/update.yaml` pass the architect's class on an update card, and no other file of it does. | 1: Go's move is refused at the gate, or a session changes the structure rules' program. | `internal/gates/architectgate_test.go` |
| `bumpMove`, `bumpRed` | Green checks merge a move with no session. Red ones run once more, are recorded once and start a session with the log. A session's own red push is handled as any card's. Red on main too, the card fails with no session. | 4 and 1: a session works on a green move or on main's own fault, or a red move waits for no one. | `internal/taskflow/bump_test.go` |
| `BumpDrop`, `finish` | A version drops only for a cause of the move's own: a close, a gate's refusal or a human's close of the pull request. A step's error, also after a session, and a close marked as another cause's drop nothing. | 4 and 1: the same red version is paid for each night, or a fault of the platform ends a unit's move. | `bump_pass_test.go`, `internal/taskflow/bump_test.go` |
| `updatePass`, `BumpMove` (failed lookup) | `list` names a unit whose lookup failed. Its queued card stays with its priority, and a card that starts then fails and drops nothing. | 1: one night of a registry's outage closes the cards or ends them done with nothing moved. | `bump_pass_test.go`, `cmd/upstream-bump/main_test.go` |

## The move of a part

| Entry point | Behaviour | What breaks when it is wrong | Test |
|---|---|---|---|
| `partList` | Each part behind the lists gets one card, but one that waits for the part it needs, or whose move can change stored data before its restore was proven. The report names those with why. | 1: a part never moves or arrives before the part it needs, or stored data changes with no way back. | `part_open_test.go` |
| `PartOpen` | The card opens its pull request on the main of that moment, and moves nothing without the store's copy or the canary project. | 1: a move merges that the cluster cannot pull, or that nothing tests. | `part_open_test.go` |
| `PartPause` | The pause stands before the first read of the sessions. A session that still runs after 4 hours puts the move off, after 8 once three nights did, and no session is ended. | 3 and 1: a session dies in a restore, or a move never finds its hour. | `part_open_test.go` |
| `PartBackup`, `PartLand`, `PartReturn` (guard) | The guard reads each phase with its deadline before the act it covers, and an answer to another ask counts for nothing. | 1: a new version stands on data with no backup, or the guard restores over a good move. | `part_return_test.go` |
| `PartJudge` (`restoreBegan`) | A move judged as good goes back under its pause when the guard has begun to restore, and stands when it has not. | 2: work written after the pause is lost in the restore. | `part_return_test.go` |
| `PartJudge` (`followChain`) | A CI run that failed on the merge runs again once before it counts, and a red context fails the move at once. | 1: a good move is taken back. | `part_judge_test.go` |
| `PartLand` | The merge is on the card once, also when the step broke off after it. | 2: a check that failed in the move is judged as an ordinary red. | `part_judge_test.go` |
| `PartLand` (`HeadVet`) | The merge refuses a head the factory did not push. | 4: a push rides into the cluster unread. | `part_open_test.go` |
| `PartJudge` | A move passes once the chain is green on the merge, the dependencies answer, its canary merged, and no new alert or dead session followed. What was down or firing before the merge does not count. A dead session returns the move without a drop, and a move that went back already fails again after a restore of Temporal. | 1: a broken move stays, or a good one goes back for an outside fault. | `part_judge_test.go` |
| `PartNodes` | A move of the nodes is done or failed when the job's key of its part equals its version, and alerts and dead sessions count from the end of the job. | 1: a move passes before one node runs it, or fails for the restart of a node. | `part_judge_test.go` |
| `PartReturn` | A failed move is reverted on main, after the restore of its data, which is asked for before any read of Forgejo, and drops its version. The gate approves the revert exactly when main's protection asks for approvals. A move that never merged reverts and drops nothing. | 1 and 4: the broken version stays, or each night pays for it again. | `part_return_test.go`, `part_open_test.go` |
| `t.part`, `partChecks`, `returnPart`, `PartEnd` | The card's steps run in order and end the card once. Checks red twice end it before the pause and drop the version, a human's close ends the pause at once, every failure after the merge is the move's own, and each data move ends with the guard told so. A return that fails asks a human and keeps the card in flight. | 1 and 6: the next part moves on a broken cluster, a late guard restores over new work, or no human learns of it. | `internal/taskflow/part_test.go`, `part_return_test.go` |
| `CanaryPass` | One request files one card pinned to its node. The result is `proven` only when the card merged and each session ran there, and `failed` after 3 hours. A malformed request files nothing. | 1: a broken node takes sessions again, or a good one stays cordoned. | `canary_test.go` |

## The upstream pods

| Entry point | Behaviour | What breaks when it is wrong | Test |
|---|---|---|---|
| `Update` (`decodeUpdate`) | An update's result is refused unless it changes only regular files inside the repository and outside the workflow directories. | 4: an update writes a workflow file or a path outside the repository onto main. | `update_result_test.go` |
| `Update` / `Scan` / `Copy` / `Agentdoc` | The update pod runs the project's commands in its image and hands back its units and files; the copy pod runs main's scripts, never the head's, over the head's files and names the lines it could not copy and the hosts its egress refuses. | 1 and 4: the factory commits from a wrong result, or a human's pull request runs its own scripts with the store's credentials. | `update_run_test.go`, `upstream_copy_pod_test.go` |
| `run` (pod seal) | Every pod runs sealed in a namespace of its own with a token scoped to its repository, read-only; a run whose context ends revokes its token and deletes its namespace, and the boot sweep revokes the tokens of runs a crash left. | 4: a standing token outlives the run. | `update_run_test.go`, `upstream_copy_pod_test.go`, `upstream_sweep_test.go` |
| egress specs | The copy pod's policy is exactly the written one, and the update pod reaches the forge, the module proxy and its file's hosts alone; the copy's list is held to the hosts the scripts dial. | 4; and a host the scripts dial but the policy lacks stops the copy, which refuses the unit on the run's report the human reads. | `upstream_egress_test.go`, `update_run_test.go`, `upstream_dial_test.go` |
| `CopyUpstreamHeads` | A human's pull request that adds a build input gets its head copied into the store, with a `factory/upstream` status. A head with nothing new to copy, or of a repository whose main holds no copy script, gets no status. | 1 and 6: a pull request merged whose build fetches an upstream the store does not hold, or one the human is never told about. | `upstream_pass_test.go` |

## The imager

| Entry point | Behaviour | What breaks when it is wrong | Test |
|---|---|---|---|
| `project` / `build` / `pin` | A declared image signed by the images key is pinned through the project's one pin pull request of the configuration repository, merged by the bot. | 1: the project's image ages without a pull request anyone sees, or an undeclared pin stands. | `imager_pin_test.go` |
| `dispatch` / `declared` | A build that leaves no signed image after three dispatches raises one alert and re-asks at most once a day. | 6: the builder fails forever and no human is told. | `imager_dispatch_test.go` |
| verify | An image the images key did not sign, unsigned or signed by another key, is never pinned: its build is dispatched again. | 4: an unsigned image reaches the sandboxes. | `imager_pin_test.go` |
| `merge` / `judge` | A pin pull request merges unattended only when it changes just the project file's images block and the tree check holds. | 1: the bot merges a change to the configuration that no check held. | `imager_merge_test.go` |
| `retain` / `sweep` | The store keeps the pinned builds and the build each pin came from. | 1: a build a pin stands on is deleted, and every session of the project fails to start — the factory notices at once. | `imager_retain_test.go` |
| `unused` / `removal` | An image no card named or ran on for the unused bound files one removal card. | 1 and 6: images bill forever with no card, or the human's card asks them to remove an image in use. | `imager_removal_test.go` |
| `wake` | A card parked on an image is woken with its image ready once the pin is merged and in force. | 3: a parked card never wakes, and the human waits on a card that never ends. | `imager_wake_test.go` |
