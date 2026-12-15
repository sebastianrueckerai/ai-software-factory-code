# The behaviours of routines that count

The part runs the factory's scheduled work: the clocks that start a routine's run (Temporal
schedules, merge counters, event triggers, Run now), the run itself (one row per due, the
skip, the missed and hold rules, the pass that files), the routine's rows in the store, the
board's routine cards, and the run workflow. The update, scan, follow and bump-loop passes
are upkeep's; the agentdoc pass is this part's.
The damage column names the measure's six and who notices within a week: a human on their
screen (a board card, a press, the inbox), the factory in its own work (a run that never
fires, work done twice, a hold that never frees), or a later agent session in what it reads.

## The clocks

| Entry point | Behaviour | What breaks when it is wrong | Test |
|---|---|---|---|
| `Reconcile` | Temporal holds exactly the tree's cron triggers as routine schedules: the missing created, a changed cron, zone or missed rule's catch-up window updated, the rest deleted, and every routine's state row written first for the merge pass to bump. | 3: a wrong clock stops or mistimes the routine's work with no card; the human reads a next run on the board that never fires. | `reconcile_test.go` |
| `TemporalSchedules` | A schedule written reads back with its cron, zone, catch-up window and input, and an update replaces spec and policy while keeping a pause set in Temporal's UI. | 1: a routine a human paused fires and does its work while they hold the line. | `schedules_test.go` |

## The triggers

| Entry point | Behaviour | What breaks when it is wrong | Test |
|---|---|---|---|
| `MergePass` | The pass counts the merges after its cursor into their projects' state rows a batch at a time (a repository of no project counts for none), starts each routine whose count is reached due now, keeps the count's remainder, and a start that failed tries again at the next pass. | 1 and 3: merges miscounted fire the routine at the wrong cadence or never; the factory notices its merge-counted audits missing. | `mergepass_test.go` |
| `ConfigurationVersion`, `MainPushed`, `RunNow` | The event triggers start the tree's routines with their trigger — a project's view of the factory's template pass starts the factory's — due when the version came into force, at the push, or now; a routine the project does not run refuses without writing a row. | 3: a push routine never fires; the human presses Run now and nothing runs. | `triggers_test.go` |

## The presses

| Entry point | Behaviour | What breaks when it is wrong | Test |
|---|---|---|---|
| `NeedsMe`, `fileAgentCard` | The live toggle read when the run fires decides what it files: false files an agent card on the project's direct track, queued and started at the policy's default budget, the run open with it; true files a human card that waits on a person; the undo follows the config again. | 6 and 1: the factory runs on its own though the human asked it to wait, or starts agent spend on the wrong track or budget. | `needsme_test.go` |

## The run

| Entry point | Behaviour | What breaks when it is wrong | Test |
|---|---|---|---|
| `RoutineRun` (begin) | One run per due time: a second start of the same due — a retry after the end, a racing trigger — returns the first's result and files, writes and pokes nothing. | 1 and 2: two cards for one due spend and act twice. | `run_once_test.go` |
| `RoutineRun` (hold) | While the routine's last card is open a hold routine files nothing and ends held, a file routine files anyway, and an ended card frees the next run. | 1 and 3: two pull requests of one routine at once, or a silent stop. | `hold_test.go` |
| `RoutineRunWorkflow`, `RoutineRunFailed` | A run whose activity failed for good ends failed and records its event; a run that filed a routine card stays open with it. | 2 and 3: a run left open holds every later run. | `workflow_test.go` |
| `endRoutineRun` | A routine's card that ends ends the run that filed it, with the card's final state as its outcome and its spend as the run's cost; a held run stands. | 3: a run that never ends holds every later run of the routine. | the workflow part's fresh `TestARoutineCardsEndEndsItsRun` |
| pass table | Every routine's run finds a pass — the kind's pass by name, else the kind's default, else a report — and each pass is one part's own. | 3: a run whose kind names no pass fails for good, every time. | the old test stays: `internal/factoryd/routines_run_test.go` (`TestEveryRoutinePassIsOnePartOwn`, behind the unexported `routinePasses` and `passOf`) |

## The workflow

| Entry point | Behaviour | What breaks when it is wrong | Test |
|---|---|---|---|
| `RoutineRunWorkflow` | A schedule's run is due at the time the schedule set on it, typed or untyped, the dedupe key of the run, and its activity runs once. | 2 and 3: every scheduled run meets the first one's row and the routine never runs again. | `workflow_test.go` |
| replay | A history of a run recorded before the bump's loop, whose result holds no loop, replays and ends as it ran. | 5: the replay of an open history breaks. | `workflow_replay_test.go` |

## Held by the old tests

| Entry point | Behaviour | What breaks when it is wrong | Test |
|---|---|---|---|
| `agentdocPass` | The pass runs agentdoc in its pod over the code at the built commit, the document repository and the configuration tree in force, and commits what the regeneration moves onto the document repository's default branch as the docs writer — a factoryd without the docs writer's token is refused for good before any pod. | 1: a repository written under the wrong identity, or a stale map a later agent session reads. | `agentdoc_test.go`, rig `agentdoc_rig_test.go` |
