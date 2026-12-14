# The session part

The part's entry points and the behaviours of them that count. A rig file is not
listed: it belongs to the rows whose tests use it. An old test file in
`internal/factoryd` holds its row where no exported entry point drives the
behaviour, and the row names what it sits behind.

| Entry point | Behaviour | What breaks when it is wrong | Test file |
| --- | --- | --- | --- |
| `Runner.RunSession` | A session whose worker pushes ends `pushed` with its commit, its record and its timeline stored, both its tokens revoked and its namespace deleted. | 2 — the merge works on a commit that was never made, a token or a namespace leaks | pushes_test.go |
| `Runner.RunSession` | A session's namespace is built with its egress and DNS policy, its quota, and the message port admits factoryd alone. | 4 — the sandbox boundary is open | sandboxes_test.go |
| `Runner.RunSession` | A session's pod runs sandboxed: the gVisor runtime, uid 1000, no capabilities, a read-only root, its data volumes emptyDir and the quota. | 4 — the sandbox boundary is open | sandboxes_test.go |
| `Runner.RunSession` | A session pod's egress is denied by default and allowed by name, and the node's metadata address is denied outright. | 4 — the sandbox boundary is open | sandboxes_test.go |
| `Runner.RunSession` | A session the factory stops mid-run hands its pushed work to the outcome, so the task continues from it. | 3 — a card with no end and no carry | session_stoptake_test.go (old; behind `runner.stopWait`) |
| `Runner.RunSession` | A session that stops mid-run pushes its work in progress, and the next attempt continues from it. | 3 — the work restarts from zero every stop, the card never ends | wippush_test.go |
| `Runner.RunSession` | A session whose worker goes silent is declared dead, its row closed and its task moved on. | 3 — a card stuck forever with a session that never ends | silence_test.go |
| `Runner.RunSession` | A session that ignores its stop is killed at the grace and its end is still an end. | 3 — a stopping session never ends | session_death_test.go (old; behind `runner.grace`) |
| `Runner.RunSession` | The session's check-in asks the human at its point, holds the session on the answer, and refuses an answer outside the offered names. | 6 — the human must decide and is not asked, or a decision is recorded that was never offered | checkins_test.go, checkins_more_test.go |
| `Runner.RunSession` | A stuck check-in hands the work to the stronger model with the note carried. | 1 — a model switch to one that can finish the card never happens | checkins_more_test.go |
| `Runner.RunSession` | A session queued for its room waits its turn and starts after the wait, without a pod of its own. | 3 — a card never starts or never ends | roomwait_test.go |
| `Runner.RunSession` | The supervisor's escalations during the session: the quiet session gets its ask, a human's nudge reaches the worker, a spend past its cap stops the session. | 6/1 — the human is not asked; money is spent past the cap | session_supervise_test.go, session_supervisor_test.go (old; behind the supervisor's loop wiring) |
| `Runner.RunSession` | The worker's opencode stream becomes the session's face: tool calls paired, the end carried, the record kept through a reader's restart. | 2 — the audit and the next session read a corrupted face | session_opencode_test.go, session_opencode_serve_test.go, session_opencode_record_test.go (old; behind the unexported parser and the stubbed worker binary) |
| `IdentityProxy.ServeHTTP` | The pod's identity proxy serves only its task's calls with its own rotating token, and refuses a raw absolute URL. | 4 — a credential crosses to another task | proxy_test.go |
| `Classify`, `GateLines` | A session's death is classified from the cluster's cause and the card's record names it. | 6 — the human reads a wrong cause on the card | deathclass_test.go |
| gvisor probe | A session on a node whose isolation probe does not hold does not start. | 4 — a sandbox without isolation runs | session_gvisor_probe_test.go (old; behind the unexported probe) |
| `NewSessionRecorder`, `ResumeSessionRecorder` | The record streams so every write is a prefix of the final one, the transcript is a copy, and secrets are masked before they are stored. | 2/4 — a crash loses the record; a secret leaks into it | recorder_test.go |
| `StoreSessionBrief`, `SessionBriefHandler` | The card's brief is numbered per session and read back by the card's reads. | 2 — the next session loses the parent's state | briefs_test.go |
| `harness.MaxBriefPush` | The largest brief the session can push fits the worker's cap: every part of it at its bound. | 3 — every session of the card fails at its worker | session_briefcap_test.go (old; behind the unexported bounds) |
| `Runner.RunSession` | The parent's working state, its findings and today's message land in the next session's brief. | 3 — the next session repeats the work | carries_test.go |
| `Runner.MessageSession` | A human's chat message reaches the running session's worker; an undelivered nudge runs the check-in instead of vanishing. | 6 — the human's message never arrives | nudges_test.go |
| `TakeLiveSession`, `PutLiveSession` | A live session is taken by one runner at a time and released at its end. | 1 — two runners drive one session, money is spent twice | livesessions_test.go |
| `SyncMerge`, `SyncOnMain` | A session's merge to main refuses to change the factory's own rules (the workflow, migration renames, the pins). | 1 — a merge that should not have happened | pushrules_test.go |
| `RunReport`, `Screen`, `ScreenAnswer`, `JudgeScreening` | The report session reads its task read-only, files its screening answer, and the judgment routes the card; a refused screen waits for the human. | 1/6 — a card is routed wrong; the human is not asked | reports_test.go, screening_test.go |
| `EffectiveLineBound`, limit watch | The line bound comes from the policy and the task's usage, and the budget note names what has none left. A raise during the session lengthens it past its old deadline, as far as the window to the card's cap allows. | 6 — the human is not told what has no budget | limits_test.go |
| `Runner.RunSession` | The session's sandbox carries its project's cache and no other's: the worker mounts its project's claim on /cache and runs the harness copy under the cache's umask. | 4 — a session reads another project's cached state | sandbox_cache_test.go |
| `Runner.RunSession` | A session of a repository no project serves refuses for good and builds no sandbox. | 3 — a card loops on a sandbox it can never have | sandbox_noproject_test.go |
| `Runner.RunSession` | A released cache volume is swept at the session's end; a bound one and another class's stay. | 1 — the nodes fill with volumes nobody holds, or a project loses its live cache | sandbox_cache_release_test.go |
| `Runner.RunSession` | A session's timeline keeps the rows it had: the session appends its own and rewrites none. | 2 — the audit loses the card's history | timeline_keeps_test.go |
| `Runner.RunSession` | A stopped session's moment runs on the project's chat task: the conversation books on the chat card of the month and the statement names what is left of the judgment budget. | 3 — a card whose own share is spent is never judged and stalls at its stop | checkin_chattask_test.go |
| `Runner.RunSession` | A moment whose judgment money cannot be read ends refused with its cause scrubbed, not at the card's own stop. | 1 — the card stops at a stop nobody meant, or hides why no judgment ran | checkin_money_test.go |
| `Runner.RunSession` | A session that cannot start goes to a human at once naming its step and cause (a missing worker image, a failed worker start), while a pod no node takes ends not_started and is no attempt. | 3 — a card burns attempts on a start that fails the same way, or waits on a dead pod | starts_test.go |
| `Runner.RunSession` | The provider's content filter refusing a session's model call goes to a human as its own case; a rate limit does not. | 3 — a card retries a refused request forever, or a human is asked about a rate limit | starts_test.go |
| `Runner.RunSession` | A stale attempt, whose session another attempt took over, deletes no pod or namespace and writes nothing to the row. | 2 — two attempts drive one session and spend the card's money twice | starts_test.go |
| `Runner.RunSession` | A factoryd that stops mid-session detaches, keeping the pod, tokens and namespace, and the retry reattaches to the live pod, starting none, and takes its result as the same session's end. | 2 — a deploy of factoryd kills every running session or pays it twice | starts_test.go |
| the gateway's ingress policy | The gateway admits the node's probes, factoryd and the sessions' sandboxes on its one port and nothing else. | 4 — a pod of another namespace reaches the model gateway | gateway_ingress_test.go |
