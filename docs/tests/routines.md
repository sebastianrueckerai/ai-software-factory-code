# The behaviours of routines that count

The part runs the factory's scheduled work: the clocks that start a routine's run (Temporal
schedules, merge counters, event triggers, Run now), the run itself (one row per due, the
skip, the missed and hold rules, the pass that files), the routine's rows in the store, the
board's routine cards, and the run workflow. The update, scan, follow and bump-loop passes
are upkeep's; the agentdoc pass is this part's and stays with the old test that holds it.
The damage column names the measure's six and who notices within a week: a human on their
screen (a board card, a press, the inbox), the factory in its own work (a run that never
fires, work done twice, a hold that never frees), or a later agent session in what it reads.

## The clocks

| Entry point | Behaviour | What breaks when it is wrong | Test |
|---|---|---|---|
| `Reconcile` | Temporal holds exactly the tree's cron triggers as routine schedules: the missing created, a changed cron, zone or missed rule's catch-up window updated, the rest deleted, and every routine's state row written first for the merge pass to bump. | 3: a wrong clock stops or mistimes the routine's work with no card; the human reads a next run on the board that never fires. | `reconcile_test.go` |
| `Loop` | The loop reconciles at its start, at each configuration version and hourly — a schedule deleted by hand in Temporal comes back — starts the on: configuration-version routines once per version, and passes the merges every poll; a failure logs once until it recovers. | 3: a routine whose clock someone deleted in Temporal stops with no card; the human waits on work that never starts. | `loop_test.go` |
| `TemporalSchedules` | A schedule written reads back with its cron, zone, catch-up window and input, and an update replaces spec and policy while keeping a pause set in Temporal's UI. | 1: a routine a human paused fires and does its work while they hold the line. | `schedules_test.go` |

## The triggers

| Entry point | Behaviour | What breaks when it is wrong | Test |
|---|---|---|---|
| `MergePass` | The pass counts the merges after its cursor into their projects' state rows a batch at a time (a repository of no project counts for none), starts each routine whose count is reached due now, keeps the count's remainder, and a start that failed tries again at the next pass. | 1 and 3: merges miscounted fire the routine at the wrong cadence or never; the factory notices its merge-counted audits missing. | `mergepass_test.go` |
| `ConfigurationVersion`, `MainPushed`, `RunNow` | The event triggers start the tree's routines with their trigger — a project's view of the factory's template pass starts the factory's — due when the version came into force, at the push, or now; a routine the project does not run refuses without writing a row. | 3: a push routine never fires; the human presses Run now and nothing runs. | `triggers_test.go` |

## The presses

| Entry point | Behaviour | What breaks when it is wrong | Test |
|---|---|---|---|
| `Skip`, `RoutineRun` (skip once) | A member's skip arms the routine's next scheduled run under its key (the project's own, else the factory's), the run consumes it — it ends skipped by its member, files nothing, pokes nobody, the mark gone — a Run now leaves the mark to the cron run after, the undo clears it, and an on-demand routine refuses with no run to skip. | 6: the human's skip is lost and the run they meant to skip files a card. | `skiponce_test.go` |
| `NeedsMe`, `filesInForce` | The live toggle read when the run fires decides what it files: true waits on a person, false runs on its own, the undo follows the config again, and a routine that files a pull request ignores it. | 6 and 1: the factory runs on its own though the human asked it to wait. | `needsme_test.go` |

## The run

| Entry point | Behaviour | What breaks when it is wrong | Test |
|---|---|---|---|
| `RoutineRun` (begin) | One run per due time: a second start of the same due — a retry after the end, a racing trigger — returns the first's result and files, writes and pokes nothing; an attempt whose task row failed leaves the run open for the retry, which files the one card; a routine gone from the tree ends gone without a row. | 1 and 2: two cards for one due spend and act twice; a lost outcome corrupts the run's row. | `run_once_test.go` |
| `RoutineRun` (missed) | A cron run that begins long after its due ends skipped naming the missed time under missed: skip, files nothing; file-once files as if on time. | 1: after downtime a backlog of stale runs fires against an old main; the human reads a card dated days back. | `missed_test.go` |
| `RoutineRun` (hold) | While the routine's last card is open a hold routine files nothing and ends held naming the card — a bump still trying its units alone names that — a file routine files anyway, and an ended card frees the next run. | 1 and 3: two pull requests of one routine at once, or a silent stop. | `hold_test.go` |
| `fileHumanCard` | The run files the project's one human card: the routine's title as the ask, its brief and the run's provenance line in the body, the question held so it pokes nobody, source routine, no issue, the run open with its card. | 6: the human decides from this card; a lost question hides the decision. | `run_human_test.go` |
| `fileAgentCard` | The run files an agent card on the project's direct track, queued and started, at the policy's default budget, its issue labelled routine, its body naming the routine and run; under tell inbox the poke says what was filed. | 1: agent workload and spend started on the wrong track or budget. | `run_agent_test.go` |
| `reportBrief`, `reportLongWaits` | A report routine files no card and ends reported with the inbox told under tell inbox; the long-waits list names the cards whose case has waited on a human for over a day, oldest first, once a day, a case resolved or still at a rung not listed. | 6: what a human must decide is hidden, or they hear nothing of a run. | `run_report_test.go` |
| `templateRoutine` | policy.yaml's template pass runs the registrar's pass over every project: the card count is the run's note, no event and no poke, and a failed pass leaves the run open for the retry. | 3 and 1: a run closed after a failed pass drops the configuration work; the human waits on cards that never come. | `run_template_test.go` |
| `RoutineRunFailed` | A run that failed for good ends failed with the error's words and records its event, a run that filed a routine card staying open; a failure before the run began leaves a pending Skip once standing. | 2 and 3: a run left open holds every later run; a lost skip lies on the board. | `run_failed_test.go` |
| `endRoutineRun` | A routine's card that ends ends the run that filed it, with the card's final state as its outcome and its spend as the run's cost; a held run stands. | 3: a run that never ends holds every later run of the routine. | the old test stays: `routines_cardend_test.go` (`TestTaskEndedFinishesTheRun`, behind the unexported `taskEnded`) |
| pass table | Every routine's run finds a pass — the kind's pass by name, else the kind's default, else a report — and each pass is one part's own. | 3: a run whose kind names no pass fails for good, every time. | the old test stays: `routines_run_test.go` (`TestEveryRoutinePassIsOnePartOwn`, behind the unexported `routinePasses` and `passOf`) |

## The store rows

| Entry point | Behaviour | What breaks when it is wrong | Test |
|---|---|---|---|
| `OpenRoutineRun` | The newest run in flight with its card: a bump run stays in flight whatever its card did, a routine card that ended holds nothing, and only a run before the given number is read. | 3: a later run holds forever, or files a second pull request over a running one. | `store_test.go` |
| `RepointRoutineRun` | The go hand-over moves the open run that filed a card onto the new card and its issue; a run that ended stays. | 3: the hold never frees after the hand-over, or the run ends on the waiting card. | `store_test.go` |
| `CountRoutineMerges` | The batch's counts and the cursor move in one transaction: a count that fails part-way counts nothing and leaves the cursor, so the next pass reads the batch again. | 2: merges lost, a merge-counted routine that never reaches its count. | `mergepass_test.go` |
| `SetBumpLoopRun`, `BumpRunsInFlight`, `EndBumpRun`, `BumpDrops` | A bump run's row names the execution that runs its loop, the runs in flight list oldest first with it, the end writes the run and each drop once per group and version in one transaction, a second end writes nothing, and a later drop of the same group and version replaces the earlier. | 2 and 3: a bump run never ends and the heal pass never finds it; a lost drop retries a version the factory refused. | `store_bump_test.go` |

## The board

| Entry point | Behaviour | What breaks when it is wrong | Test |
|---|---|---|---|
| `Views` | The board's routine cards: the next cron run past a pending skip, the merges left with a skip and past the count, the newest run, the open card and the held flag, the factory's template pass shown on a project's board with its own state, on demand when no clock stands. | 6: the human reads from this card when the routine next runs and what it last did; a wrong held flag hides a stuck run. | `views_test.go` |

## The workflow

| Entry point | Behaviour | What breaks when it is wrong | Test |
|---|---|---|---|
| `RoutineRunWorkflow` | A schedule's run is due at the time the schedule set on it, a run with no due fails before its activity (the due is the dedupe key), its activity runs once, a result that carries a bump hands to the loop, and a run that failed for good is recorded failed with the error's words. | 2 and 5: runs collide on one store row; the replay of an open history breaks. | `workflow_test.go` |
| `TemporalWorkflows.StartRoutineRun` | A run starts keyed on its due time, a second start for the same due meets the first and is no error, and any other refusal comes back. | 3: a start refused as already started fails the pass and retries forever. | `workflow_test.go` |
| replay | A history of a run recorded before the bump's loop, whose result holds no loop, replays and ends as it ran. | 5: the replay of an open history breaks. | `workflow_replay_test.go` |

## Held by the old tests

| Entry point | Behaviour | What breaks when it is wrong | Test |
|---|---|---|---|
| `agentdocPass` | The pass runs agentdoc in its pod over the code at the built commit, the document repository and the configuration tree in force, and commits what the regeneration moves onto the document repository's default branch as the docs writer — a factoryd without the docs writer's token, or a project with no document repository, is refused for good before any pod. | 1: a repository written under the wrong identity, or a stale map a later agent session reads. | the old test stays: `upkeep_agentdocpass_test.go` (`TestRoutineRunAgentdocCommitsTheRegeneration`, `...CommitsNothingMasterHolds`, `...FailsLoud`), behind the unexported pod fake (`newUpstreamPod`, `podKube`): kubetest gives a pod no phase and no log |
