# The behaviours of upkeep that count

The part keeps the platform current without a human: the vulnerability scan, the update pass
with its trials and adapt cards, the follow pass and its moves, the one-shot upstream pods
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
| `updatePass` (`fileBump`) | The run files one card under its deterministic ID, commits the update's files on the bot's fork branch and opens its pull request. | 1 and the human on the board: duplicate pull requests, or a pull request open with no card to answer it, which holds the merge queue. | `bump_pass_test.go` |
| `updatePass` (`heldCard`) | Held lines and `round` lines the update round moves that are behind file one human card naming each, and none while it waits or within 60 days of its filing. | 6: the human never learns that the nodes or the tools stand behind, or is asked every week. | `bump_pass_test.go` |
| `bump.Bump` (`moveSnapshot`) | `DEBIAN_SNAPSHOT` follows the Debian image the Dockerfiles build on, and a Debian line no Dockerfile names moves alone. | 1, noticed by the factory: the images install the packages of another Debian release's day. | `internal/bump/bump_test.go` |
| `bump.MoveHeld` | The update round's move takes a `name:tag`'s tag exactly, with its group, and a bare name's newest of its major; a newer major and a line no name names stay. | 1 and 6: the round runs a version the lists do not hold, or one the Talos release does not support, and fails back. | `internal/bump/bump_test.go` |
| `bump.Bump`, `bump.MoveHeld` (`round`) | A `round` line with a newer minor of its major stays in its minor in the update and is listed behind, the round's `name:tag` moves it to that minor with its group, and a newer major fails. | 1 and 6: Forgejo, Temporal or LiteLLM change their stored data in a weekly update that cannot roll it back, or never leave their minor. | `internal/bump/bump_test.go` |
| `bump.MoveHeld` (refusals) | A tag of a newer major fails its group, a name of no held line fails the move before any lookup, and a bump that names a held group leaves it. | 1: a held line moves to a major nobody chose. | `internal/bump/bump_test.go` |
| `upstream-bump -held apply` | Only the flag moves a held line: it writes the lines and prints each moved line and the round's arguments. The update file's `apply` names no flag, a flag among the units is refused, and `apply` that names a held group leaves it. | 1: the weekly update moves a node's image that the cluster does not run, and breaks the way to undo a change. | `cmd/upstream-bump/main_test.go` |
| `updateLookup` | The store copies each new pin before the pull request opens; a pin it lacks holds its unit's group back. | 1, noticed by the factory: a pull request that merges without the store's copy breaks every build on main. | `bump_pass_test.go` |
| `bumpLoop` | When the combined card closed on checks still red after their one re-run, the loop tries each unit alone on its own card, one after another from the current main, and files none past the run's budget. | 4 and 3: the run spends past its budget, or one unit's failure drops every other. | `bump_loop_test.go` |
| `bumpLoop` (`adaptCard`) | A unit whose trial was dropped gets its adapt card when the run has adapt cards and money left. | 1: the unit is dropped though an adaptation could move it. | `bump_loop_test.go` |
| `bumpRed` / `BumpRed` | A bump card whose checks stay red after their one re-run records them and closes. | 3: the pull request stays open holding the merge queue. | `bump_trial_test.go` |
| `BumpReport` | The run ends exactly once, a failed loop too, with its outcome, its note, the spend and each dropped unit in the routine's memory. | 2 and 3: a run with no end holds every later update. | `bump_report_test.go`, `bump_trial_test.go` |

## The follow pass

| Entry point | Behaviour | What breaks when it is wrong | Test |
|---|---|---|---|
| `followPass` | The pass moves the first behind part in its own pull request, and adopts an attempt's pull request only when its files are byte for byte the program's changes. | 1 and 4: two pull requests for one target, or a pull request pushed by another hand merged as the factory's. | `follow_pass_test.go` |
| `followPass` / `FollowFlight` / `RetryFollow` | A part whose card waits, or whose needed part is behind, is skipped and the next part moves; a move in flight holds every run and a human's Merge; Try again moves its part while another part's merge card waits. | 1 and 3: one unanswered card stops every part, two moves share one judgment, or a part arrives before the part it needs. | `follow_pass_test.go` |
| `FollowMoveWorkflow` (alone lane) | The move waits for its checks, merges as the bot, and the merge is judged: the chain green on the merge commit, the dependencies and the small model answering, no alert of the project's namespaces since the merge; a judged move ends the run done and starts the next, and a fault names what failed. | 1: code merges and deploys without its judgment, or a good move is returned wrongly — the human sees the revert card. | `follow_move_test.go`, `follow_judge_test.go` |
| `awaitHuman` / `FollowAsk` | A human-lane move files one card asking for the merge and starts the next run; a merge goes on. | 6 and 3: the human's decision is lost, or a move waits forever with its pull request open. | `follow_move_test.go` |
| `FollowReturn` (`landRevert`) | The factory returns a judged-failing merge by a revert pull request of its own, merged as the move was, and one failure card tells it. The gate approves the revert exactly when main's protection asks for approvals; without a gate token there the revert waits at its pull request with a sentence that says so. | 1 and 6: the broken move stays deployed, or the human is never told the move failed. | `follow_fail_test.go` |
| `FollowLand` / `FollowJudge` (down before) | A dependency that did not answer just before the merge does not fail the judgment; one that answered then and does not after fails it, and the move goes back. | 1: a good move is returned for an outside fault, or a move that broke a dependency stays deployed. | `follow_judge_test.go` |
| `headVet` | The merge refuses a head the pass did not push. | 4: a push since the checks rides into a merge unchecked. | `follow_move_test.go` |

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
