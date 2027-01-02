# Configuration, policy and costs

factoryd's configuration is the directory `factory/` of the infra repository's
`main`. It holds three kinds of file:

- `policy.yaml`: the classes with their `session: code|plan|report`.
- `processes/<name>.yaml`: the blocks `tracks`, `dependencies`, `stages`, each
  with its `on_findings` rule, and `merge`. `tracks` holds `direct` and an
  optional `plan`, each with its class, the plan track with the plan's bounds.
  The loader refuses by name a file that still carries the removed `lanes`
  block.
- `projects/<name>.yaml`, one per project: repository, merge rule, `objects:
  factory|seed`, `agents: coder|none`, `process`, notify, namespaces,
  environments, quota, secrets, `budget: {month_eur}`, `model: stronger`,
  `model_alias_target` (the load test's, below), `commands` and `ci`. `ci` is
  what the runner pod of each CI job requests.

`commands` are the classes that the session-time metric sorts a session's
commands into. Each is a name and RE2 patterns over the command text, and the
first match wins. `check` and `check_changed` are the check share's. The cheap
model's time cap leaves them out of its time, as it does the worker's own run
of the check at the hand-in. When `commands` is absent, the repository's
`check` script is `check` and its changed mode `check_changed`. They then match
only when the whole command is a run of the script. Before the script may stand
an optional `cd dir &&` and environment assignments, and after it its arguments
on the same line, `2>&1` and a `tail` or `head`. So `sleep 600; bash check` is
no check. The Go types in `internal/policy` are the schema: `factoryd schema
--out <dir> --commit <sha>` writes one JSON Schema per file kind and `commit`,
the code commit they come from. They are committed as `factory/schema/`. A
schema is draft-07: every enumerated field lists its values, every key its doc
comment, and a key is required unless its yaml tag says `omitempty`. Each
file's first line references its schema for completion and linting in an editor
(`# yaml-language-server: $schema=schema/policy.schema.json`,
`../schema/project.schema.json` under `projects/`,
`../schema/process.schema.json` under `processes/`). `factoryd config check
<dir>` decodes a tree as the loader does and compares its `schema/` with the
generated one: exit 0 ok, 1 refused with every reason, 2 usage. The infra
repository's CI runs it on every push to `main`. When `main`'s copies differ
from its build's, factoryd opens one pull request at boot from the bot's fork
that writes the build's copies and `commit`. Once Forgejo reports it mergeable
and no check of its head fails, `factory-gate` approves it and `factory-merge`
merges it, as they do for every pull request of the factory's own
(`forge.LandPullRequest`, for the imager `ApproveOwn` and `MergeOwn`). Their
tokens are the ones that the project's file names in `tokens.gate` and
`tokens.merge`. Without one of them the pull request waits for a human.
The pull request must also change only those files, each to the build's bytes.
The copies are the schemas under `factory/schema/` and the two upstream lists,
`upstream-images.txt` and `upstream-files.txt`, at the root of the infra
repository, where the follow program reads them ([the follow
program](#the-follow-program)). While a check of the head is pending it waits,
for up to 20 minutes, and a head that has reported no check at all it waits for
one more minute. It asks a Forgejo that is away again: for a check's state
within those 20 minutes, for the pull request and for the merge 6 minutes each.
`LandPullRequest` (`internal/forge/land.go`) is that wait and merge, for any
pull request of the factory on one repository. A pull request it does not merge
gets a card that names why and asks a human to merge it. `factoryd config
explain [--tree <dir>] <process> <card kind>` prints the path of a card kind
(`direct`, `plan`, `child`) through a process. The path comes from the same
graph whose check refuses a dead end or an uncapped cycle.

factoryd polls the head of `main` of `CONFIG_REPO` (the infra repository, set
in `k8s/factoryd.yaml`) every 30 s through the Forgejo API with
`FORGEJO_CONFIG_TOKEN` (secret `forgejo-config`). The token's user is
`factory-config`, a read collaborator on the infra and the code repository, and
its scope is `read:repository` limited to the infra repository. factoryd reads
`factory/` at that commit (`schema/` left out) and decodes each file strictly:
one YAML document, the schema header on its first line, no unknown key, the Go
rules, then the schema (required keys, enumerations). A valid tree becomes an
immutable `policy_versions` row keyed by the commit (`commit_sha`, the whole
tree as one JSON document, `loaded_at`). The version in force is the latest row
of the append-only `policy_activations`. A commit seen before activates its
earlier row again. A refused commit logs `CONFIG REJECTED` and keeps the
previous version current. The same holds for a commit where a class a track
names leaves out a model of the ladder (`MODEL`, `STRONGER_MODEL`). Once per
commit factoryd files a human-lane issue on the infra repository (a `human`
task, source `config`) and an open alerts row of kind `config_rejected`. It
writes the row first, so it tries a failed filing again without a second issue.
The next valid commit that loads settles them: each open config issue gets a
comment naming the loaded commit and is closed as the bot, its task ends
`done`, its alert is judged real. A failed read (a revoked token, Forgejo
unreachable) is tried again at the next poll; ten in a row (about five minutes)
raise one `config_rejected` alert of source `read`, judged real, without an
issue. factoryd refuses to boot only when no valid version exists at all, and
the gateway refuses every call while the version in force does not validate.
`config check` judges a tree with the loader's own function
(`factoryd.CheckTree`, the ladder from `MODEL` and `STRONGER_MODEL` included).
The loader alone then refuses a tree that takes a track from under open cards:
a process file that drops the plan track, or a project moved to a process
without it. Only the loader reads the open cards (`CheckOpenTracks`,
`OpenCardsByTrack`). It judges such a commit again at every poll from the tree
it read once, and logs and raises it only when its lines change. So the commit
loads once the cards left the track. `config check` says so in its last line.
`GET /policy` and the console's configuration page show the version in force,
read-only, each file linked at its commit.

A task's workflow pins, at its start, the version in force
(`WorkflowConfig.PolicyVersion`). These come from the pinned version:

- **The workflow** captures the session cap, the agent time and the stronger
  rung.
- **The task's process** comes from the task's first activity, `TaskConfig`. It
  is the row's process. A card with none of its own (a roll, a factory pull
  request's card) has the process of the task's project. With it come the row's
  track, its stages, merge queue and dependency block, and the session mode of
  the track's class, or of a report task's own class. The mode chooses the
  program: `code` the lifecycle, `report` the screening and the prover, `plan`
  the plan loop.
- **Every session, report session, gate-supervisor call and model review**
  reads the agent time, `steps`, the check-in limits, `supervisor_timeout` and
  the `supervisor` detectors (`no_write`, `no_progress`, `open_call`). It also
  reads the risk rules (`GatePolicy`), the factoryd model aliases
  (`review_model`, `supervisor_model`), and the activity bounds of a session, a
  gate-supervisor call and a model review.

`SessionInput`, `GateSupervision`, `GateResults`, `GatePolicy` and `RunReport`
carry the pin. A pin of 0, a workflow from before the pin, reads the version in
force. Read live, from the version in force when used: everything the gateway
enforces (classes, tool caps, prices, the day cap), the budget at intake, the
approvers, the bounds of the other activities, `envelope_default` and
`project_default`.

`limits` in `policy.yaml` holds:

- `sessions` (3): the round cap.
- `agent_time` (8h, at most 72h): the wall-clock cap across a task's sessions.
  `tracks.plan.session_time` (4h) has the same maximum.
- `check_in` (45m): the scheduled check-in's interval.
- `checkin_calls` (20, also when absent): the model calls of one check-in
  conversation, the last without tools.
- `checkin_time` (1m to 30m when set): how long one check-in conversation may
  run before it fails, and never past the session's own end. When absent it is
  90 s for each of the `checkin_calls`, so 30m at 20 calls, and at most 30m.
  Each call asks the output limit that fits a third of it. A failure here is
  the factory's own: at a session's start the session runs unjudged, a
  scheduled check-in continues, any other opens a checkin_failed case.
- `case_turn_time` (10m, also when absent, 1m to 30m): how long the project
  agent's turn on a case at rung 2 runs before its last call, which may only
  end the case. It is below `waits.rung_answer`'s 35m.
- `supervisor_timeout` (6m per supervisor or review call, at most 15m).
- `review_diff_kib` (48, also when absent, at most 1024): the size of one part
  of the diff a model review reads, one call each. The audit reads parts of 48
  KiB.
- `stronger_after` (3, the session cap, so a stage's returns never climb a
  card).
- `steps` (6000, 200 when absent): the model turns of one agent session, the
  worker's `STEPS`. 6000 outlast the 8h agent time at 5 s a turn.
- `nudge_after` (3) and `nudges` (1), also when absent, `nudge_after` below
  `same_call` (4).

`nudge_after` identical tool calls in a row, or `same_call` of them scattered
over the session (same tool, same input, from the session's event stream), get
the running session the message "You repeated the same call three times
(<tool>). Change approach, then continue." and a `nudge` timeline step, once
per repetition, counted only when the session took it; the next such run trips
`same_call` to the check-in. A harness without messages gets the redirect with
that text, decided in code. Unless `bounds` names them, activities have these
bounds. That of `RunSession` and `RunReport` is `agent_time` plus a minute.
That of `RunPlan` is four planner sessions of `tracks.plan.session_time` and 2
minutes each for its start, plus a minute. That of `SuperviseGate`, the track
step's `DecideTrack` and the thin-issue check's `ThinIssue` is the supervisor
timeout plus two.

The checks wait (`WaitChecks`, the poll of a pull request head's combined
status) takes its bound from the policy field `waits.checks`, which a project
file may shorten. Its code default is 50m: the pull-request image build's own
2700 s timeout plus a five-minute margin. The gate watch alerts and the gate
supervisor decides at that bound. The wait outlives it by the supervisor's
whole budget, so that trip is the one stop path. Its timeout is the bound, a
minute for the supervisor's reads, the pinned `limits.supervisor_timeout` and
two minutes (59m at the shipped policy's 6m `supervisor_timeout`). Its poll
ends one minute before that. The poll goes on while Forgejo is away. An
activity of a gate, of a plan's request or of a roll's revert that fails runs
again after 30 s, 1, 2 and 4 minutes. So it survives a part of the cluster that
is away for 6 minutes. For a failure of its own a screening, a reproduction or
a proof run has two attempts, and a review, an audit or a plan's request three.
An explicit `bounds: WaitChecks` still overrides the field.

The policy's other sections, schema v1, are `budget` and `classes`.

`budget` holds `task_default_eur`, `task_max_eur`, `day_eur` for the UTC day
and `month_eur` for the UTC calendar month over all tasks.
`session_floor_cheap_eur` is the least free budget a session on the cheap rung
starts on, and `session_floor_frontier_eur` the same on the frontier rung, both
0 when absent. `premium_month_eur` is for the calls on the `premium` class per
UTC calendar month, no cap of its own when absent.

`classes` holds per capability class the model aliases it may call and its
tools with per-task caps. It also holds the aliases that factoryd calls on its
tasks' account and the agent may not: `review_model` for the model review,
`supervisor_model` for the gate supervisor, `checkin_model` for the check-in
(else `review_model`) and `audit_model` for the audit. A class without one gets
no such call. A plan or report class may name `session_model`, one of its
models, which its sessions run on instead of the stronger rung. The text
classes are `small`, `big` and `premium`: `premium` is a pay-per-token model
whose spend is real money, so `premium_month_eur` caps it apart. A premium call
that cap cannot fit with its whole output runs on `big`, and its audit row says
so. LiteLLM's router sends a premium call the provider fails to `big`. Every
key minted for a list holding `premium` also holds `big`. While the cap is set,
the console's status panel shows the premium count this month against it. A
writer of the factory's code can reset the count there. The strip names the cap
once it is hit. The gateway never reads the files, only the version in force in
Postgres. `day_eur: 0` stops all spend; `month_eur: 0` does too, but only in a
commit that also lowers every project's `budget.month_eur` to 0 (a project cap
looser than the policy's is refused). A project's file may cap its tasks
together per UTC calendar month with `budget: {month_eur: N}`, 0 to the
policy's `month_eur` (0 stops the project's spend). Without it the project has
no cap of its own. A call the project's month cannot fit is refused
`refused_project_cap`, naming `projects/<name>.yaml`. A session that pushed
nothing after such a refusal (or a `refused_month_cap`) waits on a human, who
raises the cap by a commit and answers. Because the decoder is strict, a new
key lands in infra first and the factoryd that reads it rolls right after. The
running factoryd refuses the commit, keeps its version and files the issue, and
the new one loads the head at boot.

The table below is the catalogue of every spend limit in `policy.yaml`. It says
what the cap stops, what `0` and an absent key read as, and the text the card
and the agent see when it trips. It is generated: `factoryd manual --out
docs/manual/policy.md` builds it from the policy schema and the catalogue in
`internal/policy/manual.go`, and a test fails when a cap lands in the schema
without the table following. Its rows cover the flat caps one row each, in the
schema's property order, and the tool-cap and envelope matrices one row per
block.

<!-- spend-rail: begin -->
| key | what it stops | 0 and absent read as | what it says when it trips |
| --- | --- | --- | --- |
| limits.sessions | how many agent sessions a task gets before the ladder judges the stop at the round cap: its first rung reads the findings, and a human is asked after the rungs. A human may grant more | 0 is refused: "policy: limits.sessions must be positive, is %d". The key is required, absent never loads | the card reads "the session cap is reached: the findings go back to the loop and the ladder judges this stop" |
| limits.agent_time | the agent's working time across all sessions of a task. Waiting on checks or on a reviewer does not count. A class, process or project may set its own, the most specific wins | 0 is refused: "policy: limits.agent_time must lie between 1m and 72h0m0s, is %s" | the session stops on "the task's wall-clock cap is reached" and the card reads "the agent time is used up: the ladder judges this stop before a human is asked" |
| limits.check_in | how long a session runs before it must check in with the supervisor, at least 10m | 0 and absent read the same: no check-in. This is one of the caps a missing key reads as zero | the session stops into a check-in conversation (trip kind check_in) whose own caps can send its ask to a human |
| limits.supervisor_timeout | one supervisor or review model call, 30s to 15m | 0 is refused: "policy: limits.supervisor_timeout must lie between 30s and 15m0s, is %s" | the call is cut at the bound. A typed answer's first call cut there is asked once more at low thinking depth. When that call is cut too, the gate's reason reads "the model did not answer within %s". No line names it to the agent. It also bounds the gate activity SuperviseGate at the timeout plus two minutes |
| limits.stronger_after | how many returns from the same stage a task takes on its model before the next return climbs to the stronger rung | 0 and absent read the same: the first return climbs | "factoryd: this session continues on the stronger model, %s: %s. Carry on from where you are." |
| limits.steps | one agent session's model turns (opencode's agent steps) | 0 and absent read DefaultSteps 200 | "CRITICAL - MAXIMUM STEPS REACHED" opens the message the harness appends at the cap, which the model's next call reads. The worker pod gets the cap as its STEPS env |
| limits.nudge_after | how many identical tool calls in a row (same tool, same input) earn the running session a message to change approach, at least 2 | 0 and absent read DefaultNudgeAfter 3 | "You repeated the same call %s (%s). Change approach, then continue." |
| limits.nudges | how many nudge messages one repetition gets, at least 1. The next run of the same call trips the supervisor | 0 and absent read DefaultNudges 1 | after its nudges the same call trips: "%s: the same call %d times in a row after %s" |
| limits.same_call | how many identical tool calls in one session, in a row or not, trip the same_call detector, at least 2 and above nudge_after | 0 and absent read DefaultSameCall 4 | in a row: "%s: the same call %d times in a row after %s". Across the session: "tool %s called %d times with the same arguments %s after %s" |
| limits.review_diff_kib | the most diff, in KiB, one model review call reads, and the part size when a bigger diff reads in parts | 0 and absent read DefaultReviewDiffKiB 48 | no line the agent reads: the review reads a bigger diff in parts of this size, as many as it needs |
| limits.checkin_calls | how many model calls one check-in conversation gets. Every call carries the same tools, so the provider's cache keeps the prefix; the last one forces the answer tool, and an evidence tool it asks for instead runs nothing and gets one more call | 0 and absent read DefaultCheckinCalls 20 | "check-in call cap reached after %d calls", a failed check-in, the factory's own failure, under the reason kind checkin_call_cap: at a session's start the session runs unjudged, a scheduled check-in continues, any other opens a checkin_failed case |
| limits.checkin_time | how long one check-in conversation may run before it fails, which is the factory's own failure: at a session's start the session runs unjudged, a scheduled check-in continues, any other opens a checkin_failed case. Each call asks the output limit that fits a third of it, at most 16384 tokens (`factoryd.CallTokens`, 6516 at 10m) | 0 and absent read the per-call fallback: CheckinCallTime 90s for each of the call cap's calls, at most MaxCheckinTime 30m | "check-in time cap reached after %s" with the cap as a duration string, under the reason kind checkin_time_cap |
| limits.checkin_tail_kib | the parent session record's tail cut into the check-in's statement | 0 and absent read DefaultCheckinTailKiB 24 | no trip: it shapes the statement the check-in reads |
| limits.checkin_handover_chars | the cap of a note that starts a session, a check-in's handover or a rung's or a human's answer (code-written parts after the note stay whole), matching the session's last-message cut | 0 and absent read DefaultCheckinHandoverChars 2000 | no trip: the handover note is cut at the cap |
| limits.case_turn_time | how long the project agent's turn on a case at rung 2 runs before its last call, 1m to 30m. That call offers only `answer` and `hand_up` and must call one, on the wake's text and the start of each result the turn read. A call cut at its output limit before it wrote anything is made again at low thinking depth. The last call follows when a call that already ran at low depth is cut again before it wrote anything, and a call runs at low depth after any cut or timeout of the turn. It follows a reply in text that leaves the case open too. A last call whose tool calls leave the case open gets another with their results, up to 5 more, such as after a refused `hand_up` or an answer held for its `confirm`; a case the last of them does not end goes to a human at once. Each call of the turn asks the output limit that fits a third of it, at most 16384 tokens (`factoryd.CallTokens`, 6516 at 10m) | 0 and absent read DefaultCaseTurnTime 10m | the wake's first line reads "This turn has %s; past it, its last call may only end the case.", the last call reads "This turn ends here, as %s: this is its last call.", and a case it leaves open reads "The factory agent did not answer: %s, and its last call %s." |
| limits.warn_at | the percent of a card's budget spent when factoryd tells the running agent to wrap up and push, 1 to 99 | 0 and absent read DefaultWarnAt 80 | "factoryd: %.0f percent of this card's budget is spent, %s of %s EUR are left for its calls (the model review and the audit hold %s EUR of it). Finish what runs and end the session with your last message, so the factory pushes your work." A report session, which pushes nothing, as the prover's or a screening's, ends with "File what you have now with the filing tool of your step: only what it files outlives the session." |
| limits.plan_warn_at | the same for a planner session | 0 and absent read DefaultPlanWarnAt 67 | "factoryd: %.0f percent of this card's budget is spent, %s of %s EUR are left for its calls (the model review and the audit hold %s EUR of it). File your answer now with the filing tool of your step, with what you have read: an answer filed late is better than none." |
| limits.no_push_spend | the percent of what a card had left at a session's start that the session spends with nothing pushed, at which the session supervisor is called, 1 to 99 | 0 and absent read DefaultNoPushSpend 60 | the supervisor is called on "this session spent %s EUR of the %s EUR the card had left at its start (%.0f percent, the line is %.0f) and no work is pushed" |
| limits.gate_reserve_eur | the EUR held out of a card's budget for its gates: the whole of a model review and of an audit at the models the gates use. A session's calls fit budget - spent - this reserve; factoryd's gate calls see the full budget - spent | 0 and absent read DefaultGateReserveEUR 0.40 | the session's call is refused with decision refused_budget, the reason ending "; the card spent %s EUR, and %s EUR is held for the review and the audit". The card's money stop reads "the remaining budget cannot fund a call" with the state naming the spent and held EUR; the review and the audit run without a fund |
| budget.task_default_eur | a direct card's budget when its filer asks for none, and every card's the code files | 0 is refused: "policy: budget.task_default_eur and task_max_eur must be positive" | a call the budget cannot fit meets the gateway's refusal, decision refused_budget |
| budget.plan_eur | a plan card's budget when its filer asks for none, and what a direct card turned plan-track is topped up to | required; 0 and above task_max_eur are refused: "policy: budget.plan_eur %g: want above 0 up to task_max_eur %g" | a call the budget cannot fit meets the gateway's refusal, decision refused_budget |
| budget.task_max_eur | the most a task may be given. A card's budget is its intake's ask cut at this | 0 is refused as task_default_eur's. A session floor above it is refused: "policy: a session floor of %g exceeds budget.task_max_eur %g, which no card could fund" | the cut is silent. A floor above it refuses the whole file at load, so nothing runs |
| budget.day_eur | all tasks together per UTC day | 0 stops all spend. A negative one is refused: "policy: budget.day_eur must not be negative (0 stops all spend)" | the gateway refuses with decision refused_day_cap. The card reads "the day cap cannot fund a call: Answer, and the attempt waits on its own for the UTC day's headroom, or reset the day's count in the console's status panel, or raise the day cap in policy.yaml by a commit." with the state "%s EUR of the day's %s EUR is free" |
| budget.month_eur | all tasks together per UTC calendar month; the same key in a project's file, projects/<project>.yaml, caps that project's tasks together | 0 stops all spend. A negative one is refused as the day's | the gateway refuses with decision refused_month_cap, the reason ending "; the month cap budget.month_eur in policy.yaml is spent, and only a human resets its count in the console's status panel or raises it by a commit". The card reads "the month cap cannot fund a call: Reset the month's count in the console's status panel, or raise the month cap in policy.yaml by a commit, and answer, or wait for the next UTC month and answer." The project cap, that same key, refuses with decision refused_project_cap, the reason ending "; the project cap budget.month_eur in projects/<project>.yaml is spent, and only a human resets its count in the console's status panel or raises it by a commit"; the card reads "the project's month cap is reached" and its ask "The project's month cap is reached" |
| budget.session_floor_cheap_eur | the least free budget a session on the cheap rung needs to start | 0 and absent read the same: no floor beyond the session's opening calls. These are the caps a missing key reads as zero | the card reads "the remaining budget cannot fund a call: Raise the budget and answer, or close the card." with the state "The card spent %s EUR of its %s EUR budget, %s EUR is held for the review and the audit, which need %s EUR"; the board's ask names the amount to add |
| budget.session_floor_frontier_eur | the least free budget a session on the frontier rung (above the ladder's start) needs to start | 0 and absent read the same: no floor beyond the session's opening calls. This is one of the caps a missing key reads as zero | the same card as the cheap rung's floor, the frontier floor weighed |
| budget.premium_month_eur | the calls on Premium together per UTC calendar month, inside the caps above | 0 and absent read the same: Premium has no cap of its own | "free headroom %s EUR (%s) fits %d of the call's %d output tokens after a request of %d bytes (%s %.0f prompt tokens); the premium cap budget.premium_month_eur in policy.yaml cannot pay for it", decision refused_premium_cap. The gateway serves the call on Big instead, and a human resets the month's premium count in the console's status panel |
| escalation.pool.sessions | the sessions all escalation rungs together may grant in a project per UTC month | 0 and absent read the same: the part uses policy.yaml's figure, there 30 sessions | "the escalation pool leaves room for %s this month" |
| escalation.pool.agent_time | the agent time all escalation rungs together may extend in a project per UTC month | 0 and absent read the same: the part uses policy.yaml's figure, there 30h | "the escalation pool leaves room for %s this month" |
| escalation.pool.eur | the money all escalation rungs together may grant in a project per UTC month | 0 and absent read the same: the part uses policy.yaml's figure, there 60 EUR | "the escalation pool leaves room for %s this month" |
| escalation.card_draw.sessions | the sessions the code and the check-in may draw from the pool for one card over its whole life | 0 and absent read the same: the part uses policy.yaml's figure, there 2 sessions | "the card's draw bound leaves room for %s" |
| escalation.card_draw.agent_time | the agent time the code and the check-in may draw from the pool for one card over its whole life | 0 and absent read the same: the part uses policy.yaml's figure, there 1h | "the card's draw bound leaves room for %s" |
| escalation.card_draw.eur | the money the code and the check-in may draw from the pool for one card over its whole life | 0 and absent read the same: the part uses policy.yaml's figure, there 4 EUR | "the card's draw bound leaves room for %s" |
| tracks.direct.line_bound | the changed lines, added plus deleted, tests included, lock files left out, a direct card plans at most, plus the lines of its opened proofs | required; 0 is refused: "policy: tracks.direct.line_bound must be positive" | the track step and the planner size cards by it; no session check measures it, and the merge gate records each card's final diff against it |
| tracks.plan.session_time | the agent time of each planner session; a planning run holds at most 4 | required; 0 is refused: "policy: tracks.plan.session_time must lie between 1m and 72h0m0s, is %s" | the session stops at its time, and the planning run asks a human for more room |
| chat.monthly_eur | the judgment budget: the project's chat task's budget each UTC month, which pays the chat, rung 1, rung 2, the check-in's judgment and the card editor | 0 and absent read the same: the policy's figure, which DefaultChat sets at 10 | a wake reads "the chat of %s stands at its judgment budget of %s EUR: the judgment budget is used up". The board shows "the judgment budget is spent: the chat stands until it is raised or the month turns". A chat call the budget cannot fit meets the gateway's refused_budget |
| classes.<c>.tools | the gateway tools a task of the class may call: a paid tool with its per-task caps (max_requests, max_eur), a free tool as {} | a tool the class does not list is not allowed at all, which is not a cap of 0. A paid tool's caps are refused at load when not positive | the requests cap: "%s: %d of %d calls used on %s: go on without it", decision refused_tool_requests. The money cap: "%s: %s EUR used and a worst case of %s EUR exceed the cap of %s EUR on %s by %s EUR: go on without it", decision refused_tool_eur |
| envelope_default | what a project's tasks may commission in the agent cloud without a human: EUR per calendar month (reservations and accrued cost together), the server types, how many servers at once, the longest lease, the largest volume. It is also the most any project file's envelope may set | monthly_eur 0 is refused at load: "envelope_default.monthly_eur must be positive". volume_max_gb 0 means no volumes | "pending human approval %d: the request is beyond the project's envelope (%s). Nothing was created or charged. Poll with resource_request_status (request_id %d); once approved, call commission_server again with the same arguments." with the violation, e.g. "the project already holds %d of its %d servers" or "the reservation of %s EUR on top of %s EUR this month exceeds the envelope's %s EUR a month by %s EUR" |
<!-- spend-rail: end -->

A project file (`projects/<project>.yaml`) bounds the live sandboxes with two keys beside the spend rails:

| key | what it stops | 0 and absent read as | what it says when it trips |
| --- | --- | --- | --- |
| work_in_progress | in a project's file: how many of the project's cards hold a work slot at once (running or queued and admitted while its run waits on no case a rung holds, closing, in review in any gate but the approval's; a card back from a wait holds none until the bound grants it its slot again). A never-started card starts only under it, and only while the nodes hold a session place for it (see the work bound in tasks.md) | 0 and absent read DefaultWorkInProgress 5. A negative one is refused: "project %s: work_in_progress %d: a count of cards" | the card waits queued and its face reads "waits for its turn to start (%d running)", with no count of the cards ahead, since a card behind another may start first where it takes none of the room that one waits for; the reason is "work bound %d of %d", with ", %d resumed first" while a resumed card is ahead of it, ", #%d first" while a card of the project ahead of it in the queue's line waits for a slot, ", %s#%d first" while another project's card does, whose face then reads "waits for #%d to start first (%d running)" or "waits for %s#%d to start first (%d running)", and ", %d CI jobs first" while CI jobs that began to wait for room before it keep it, whose face then reads "waits for %d CI jobs to start first (%d running)" |
| ci | in a project's file: `ci: {jobs: {<job name>: {memory: <quantity>, cpu: <quantity>}}}`, what the CI runner pod of each named job requests, by the job's name as Forgejo lists it in `actions/runners/jobs`, the name the `factory.ci.job.queue` metric carries. Each runner is bound to its job, so its pod requests that job's size, and its pod carries the label `factory.ai/job` | absent, or a job or field it leaves out, reads 1Gi and 1 CPU. A value that is no Kubernetes quantity, is 0, or is above the runner pod's limit of 5Gi and 4 CPUs is refused: "project %s: ci job %s: memory %q: a Kubernetes quantity above 0 and at most the runner pod's limit 5Gi, or leave it out for 1Gi" | a job sized too small is killed at its node's pressure; one sized too large waits for room it does not use |
| cache_gib | in a project's file: the cap of each of its two caches, its CI cache and its agents' cache, in GiB. The cache's claim requests it, infra's local-path setup prunes the directory to it, and every node keeps that much room for each cache before it places a CI pod | absent reads DefaultCacheGiB 10. Outside 1 to 10 it is refused: "project %s: cache_gib %d: set 1 to 10 GiB, or leave it out for 10" | a cache above its cap loses its oldest files at the next claim or sweep |

A project file's `model_alias_target` (`scripted` is its only value) names the
one model that serves every model call of the project's tasks, whatever alias
the call asks for. The gateway mints a key for each task of the project, a
session's and the project agent's alike. It gives each such key LiteLLM's
`aliases` map from every alias the key allows to that model. The call stays
booked under its alias, at the alias's price, so the spend rails read as
before. The value exists for the load test's project, whose cards the scripted
provider answers; a file without it sends nothing on the wire. The scripted
provider writes the card editor's text of each card from that card's own facts.
The headline is the stop's problem and the summary is the card's why. Each
choice has the effect line code wrote for it, else "The card goes on with this
choice.". It proposes one extra promise for each plan's confirmation round
(`load_file_no_empty_line`, from `holdouts.json`), which a human keeps or drops
before the confirmation. Once it is kept, the scripted prover writes and files
its test beside the criterion's (`proof_files_holdout.json`,
`file_proofs_holdout.json`).

The gateway checks a model call in this order:

- **The caller**: a sandbox's JWT, or factoryd's `gateway-factoryd` token with
  its `X-Factory-*` headers, which are read only behind that token.
- **The task status**, checked with the hold. An agent's task must be running.
  factoryd's must be running or in review, with three more cases. A task may
  wait on a person for a card's brief. A card may be before its session
  (queued, waiting on a human or on its poster) for its label steps and its
  looks at the issue's images. A card may be done for its review. Each case
  includes the field repair of its answers.
- **The alias**, else 403 `refused_capability`. An agent's must be in its
  classes' `models`. factoryd's must be the class's alias for the purpose. Some
  purposes of a typed answer climb: `review`, `audit`, `gate-supervisor`,
  `brief`, `title`, `track`, `answer-screener`, `thin-issue` and
  `intent-check`. Under them the alias may be a rung of the answer ladder: that
  alias, `big` above `small`, and `premium`. The field repair (`field-repair`,
  [Gates](gates.md)) stays on `small`.
- **The task headroom**, else 402 `refused_budget`.
- **The day headroom**, else 402 `refused_day_cap`.
- **The month headroom**, else 402 `refused_month_cap`.
- **The project's month headroom**, else 402 `refused_project_cap`.

The agent's key names the class's `models` only; a purpose's call rides
factoryd's token.

The label steps, whose answer is a label alone (purposes `track`,
`answer-screener`, `thin-issue`, `asked-question`, `several-asks` and
`intent-check`), ask the label model first. It is Jev, TypeSafe AI's model,
alias `label`. It is the one model the gateway calls itself instead of through
LiteLLM, behind the key `TYPESAFE_AI_KEY` (secret `gateway-tool-keys`).
policy.yaml's `labels` names it for a purpose with its bounds: `labels: {track:
{bound: 0.7, label_bounds: {direct: 0.9}}}` (`bound` absent reads 0.7). The
factory's puts the labels that skip a safeguard higher: the track step's
`direct`, which skips the planner, and the screener's yes, `"true"` (quoted, a
YAML key), which lets the answer through, at 0.9. Each bound is a probability
above 0 and at most 1. A `label_bounds` key is a label of its step (`direct`
and `plan` for `track`, `true` and `false` for `answer-screener` and
`thin-issue`, `inside`, `narrows`, `widens` and `contradicts` for
`intent-check`). Anything else fails the load with a line that names it. A
purpose outside the six is refused: its answer keeps a text field someone
reads, which the label model cannot write. `labels` needs the label model's
price, `prices: {label: {eur_per_million_input_tokens: 0.042}}`, or the load
fails. factoryd asks it through the tool door, `POST /v1/tools/label` behind
its token with `X-Factory-Purpose`, on the card's account. It sends the step's
question, its choices in one fixed order (`true` and `false` ask yes or no) and
the state. The answer is the label and its probability. The call is held at its
body's bytes as tokens and booked at `prices.label` per input token, ref
`<purpose>/label`, kind `tool`, with no cap of its own. Five cases send the
same question to the class's review model as a typed answer: a label below its
bound, a purpose the policy leaves out, a failed call, a probability outside 0
to 1, and a request over 98,304 bytes. The last is 32k tokens at the densest
text's bytes per token, the most Jev reads, and is not sent. The `label`
timeline step keeps the label model's `label`, `p` and `bound`, and the alias
that decided as `model` with its label as `decided`. Its `outcome` is `stands`
or names that alias and why, as `by big: label plan p 0.55 below 0.70`. A p
that reads as its bound at two decimals shows with as many more as tell them
apart, `p 0.6996 below 0.7000`. The screener's yes and no read as its verdicts,
`clear` and `suspect`: `label clear p 0.85 below 0.90`. The card's line is
factoryd's: `track plan, p 0.91` or `track plan, by big: label direct p 0.80
below 0.90`. For a suspect answer of an outsider it is `answer 1: suspect, p
0.98` or `answer 1: suspect, by big: label clear p 0.85 below 0.90`. The ask's
first line, the question every reader takes, holds these lines alone. Below it
each suspect answer stands quoted whole between markers labelled information,
not instructions. The markers' tag is the answers' hash: a workflow draws
nothing at random, and no answer can hold the marker of its own hash. The
console shows the answers in the card's raw text, plain and with their links
defanged.

The purposes `asked-question` and `several-asks` are text facts: label steps on
the account of the chat task or the card, with the text as the whole input. As
in the other label steps, a label at or above the step's bound stands. A label
below it or a purpose the policy leaves out of `labels` goes to the `small`
model. The step is on the card's timeline. `asked-question` asks whether a
human's message asks a question: a message that does, in the chat or in a wake,
opens the thread's open question, which the next prompt carries until a reply
answers it. `several-asks` asks whether the title of an ask, an escalation or a
request for information asks for more than one thing. If so, the door refuses
it with `An ask is one question or one instruction.` A failed step is no
answer: a human's message then opens no open question, and the door of an ask
refuses with the read that failed, as for a reference it cannot read.

Intake gives every agent task the capability class `coder`
(`tasks.required_capabilities`; a one-shot backfill gave it to older
agent tasks) and the budget `task_default_eur`, or the requested budget
capped at `task_max_eur`.

The caps hold on the call itself. Prices per alias come from LiteLLM's `GET
/model/info` (the figures it bills with), read every 5 minutes. Per alias the
gateway takes the maximum over its deployments of each of these:

- every per-token input rate (base, long-context `*_above_*_tokens`, service
  tiers, cache writes, `tiered_pricing`)
- every output and reasoning rate
- every cache-read rate (an explicit cache's read too,
  `explicit_cache_read_input_token_cost`)
- `max_output_tokens`

The maximum leaves out an OpenAI deployment's rates that no gateway call
reaches: the service tiers (flex, priority, ultrafast) and the batch API's, the
12-hour cache's, web search's and, without `data_residency`, the regional
uplift. The gateway forwards none of the options that reach them
(`service_tier`, `prompt_cache_retention`, `web_search_options`). The OpenAI
project must therefore stay on the default service tier: a project whose
default tier is priority or flex bills at a rate no hold counts. An alias's
output limit is the policy's `prices.max_output_tokens`, lowered to that
published maximum when it is less; the tree's check refuses a policy without
one for an alias a class or the chat calls. A deployment with any other cost
field set (per query, second, image, character) or without an input and output
rate makes its alias unpriced. An alias the policy allows but LiteLLM cannot
price, or without an output limit, is refused (503 `error_price`, logged as
`PRICE MISSING`). While refreshes fail the last table is used for up to three
TTLs, then every call is refused.

The same read carries each provider account's bound on calls in flight. A
provider refuses by the calls it runs at once, not by calls per minute.
LiteLLM's own `max_parallel_requests` answers a call over it with a 429 and
counts per deployment. So the gateway holds the bound. Two keys of a
deployment's `model_info` in LiteLLM's configuration, which LiteLLM passes
through untouched, name it:

```yaml
model_info:
  provider_account: zai-coding   # deployments that call with one provider key name the same account
  calls_in_flight: 4             # the account's bound; absent or 0: no bound
```

An account's bound is the smallest any deployment names for it (the gateway
logs a disagreement), whichever alias the deployment serves, so `big` and
`small` on one key share it. The router may serve any of an alias's
deployments, so a call takes a slot of every bounded account they name. A
`calls_in_flight` that is no whole number, or names no `provider_account`,
makes its alias unpriced. The slot is taken after the call's hold, so a call
refused for money never waits, and before its first request to LiteLLM. The
gateway holds it until the answer ends, a streamed one included, and frees it
on every path. A call over the bound waits within its own deadline. One whose
caller leaves while it waits never reaches LiteLLM, books 0 EUR and is audited
`client_canceled` with a reason naming the account and its bound. A wait is far
shorter than the hold's hour: the longest caller deadline is a check-in's 30
minutes. The audit row's `duration_ms` counts from the call's admission, so it
includes the wait. A changed bound takes effect for new calls at the next read;
calls in flight end into the same count.

A call's input is bounded by its body's byte length (a token covers at least
one byte). Under one Postgres advisory lock, in one transaction, the gateway
does three things. It computes the headroom left after spend and every
outstanding hold. It clamps the output limit to what that pays for
(`max_tokens` or `max_completion_tokens`, at most the alias's, the alias's when
the caller set none). And a `holds` row takes the worst case. The headrooms
are:

- task: budget minus spent.
- day: `day_eur` minus today's ledger total.
- month: `month_eur` minus the ledger total since the 1st, UTC.
- project: its file's `budget.month_eur` minus the month's ledger rows of the
  tasks of its repository and their outstanding holds.
- premium, for a premium call under `premium_month_eur`: the cap minus the
  month's ledger rows and outstanding holds on `premium`.

Standing lines count for none. The day's, the month's, a project's and the
premium's ledger rows count from the newest reset of that cap in its UTC
period, a human's press in the console's status panel. Fewer than 1024 output
tokens (a floor any model needs room to fill, reasoning or answer) is refused
unless the caller asked for fewer. After the call one transaction deletes the
hold and books the real cost onto `tasks.spent_eur` and the ledger. An unknown
cost (no cost header, a finished stream without its usage chunk, a value that
is not a finite non-negative number) books the hold. A failed call books the
cost LiteLLM reports for it, else nothing. The caller reads the booked cost
from the answer: a stream's from its usage chunk, a JSON answer's from the
gateway's `X-Gateway-Cost` header. So a case step's cost (a check-in's at rung
1, the project agent's turn at rung 2) is the ledger's. A rung 1 check-in's
calls name their case (`X-Factory-Case`, read behind factoryd's token alone),
and their ledger rows carry it in `case_id`, 0 on every other row. Its step
keeps what it spent also when the case ended under its conversation. A call
factoryd makes for a card on another task's account, a check-in's on the
project's chat task, names the card (`X-Factory-For`, read behind factoryd's
token alone). Its ledger row carries it in `card`, '' on every other row, and
the chat's budget still pays it. A turn's cost goes on the rung 2 steps of the
cases it served, its own wake's and those of the wake rows it read, shared
evenly. A wake queued behind it books its own turn's. A LiteLLM or a database
that is away, as while it restarts, holds a model call, and a paid tool call
before its provider runs, for up to 4 minutes. The gateway asks it again after
1 s at first and 10 s at most, before any byte of the answer. The sandbox's
identity proxy waits as long for a gateway that takes no connection, and tells
it in `X-Factory-Waited` how long. Both waits share the 4 minutes, since
opencode ends a request that reads no byte for 5 minutes. The gateway's calls
to factoryd wait for up to 260 s, the proxy's wait included, and end by 290 s;
the wait ends when the caller leaves. They send a request again only when
factoryd took no connection or refused it with 503 and `Retry-After`, before
any handler read it. An agent's ask that stops its session goes again also
after another 5xx or a 409. A hold whose release finds the database away is
released in the background, for up to 10 minutes. The hold of a commit whose
answer was lost goes before the next try counts the headroom. A release's
ledger row carries its hold in `hold_id`, once: a release made again finds the
row and books nothing. A call that got no connection books 0. A call with no
cost whose caller left, or whose upstream answer ended before its end (a stream
before its `[DONE]` line, a JSON answer short of its body), is priced from
LiteLLM's spend log. The log's rows carry the hold id the gateway tags the call
with. The call books the rows' sum, nothing when the log shows none within 45
s, the hold when the log cannot be read. It is audited `client_canceled` or
`upstream_stream_cut`. LiteLLM runs an unstreamed call on past its caller and
logs it only at its end, often after the 45 s. So a cut unstreamed call can
book 0 though the provider bills it whole. A stream ends at its caller's cut
and is logged at once. The check-in's calls stream for this, as the project
agent's and the sessions' do. So the factory's own stops cut no call. A rung 1
check-in whose case ended while it ran, and a case's wake whose every case was
withdrawn or answered by a human, let the call in flight end and make no call
after it. A cut answer reaches its caller cut: the gateway and the sandbox's
identity proxy end their own answer without its end, which opencode reads as a
reset connection and retries. A known cost above the hold (a stale price table,
a wrong input bound) is booked in full and flagged by the booking itself
(`policy.OverHold`), the one flag of every path. Model, supervisor and review,
tool and resource accrual log `COST OVER HOLD` with both figures. Every gateway
audit row written after the booking carries it in `audit.over_hold` whatever
its decision (`allowed`, `error_upstream`, a 402 refusal, `error_tool`,
`accrued`; empty within the hold). A hold whose caller died expires after an
hour and factoryd's sweep books it in full and writes its audit row (decision
`swept`, kind and alias from the hold's ref). A late release books only what
the real cost exceeds it by. A sandbox's model and tool calls are held and
booked under their session (`holds.session`, `ledger.session`). The gateway
reads it from the pod the call's projected token is bound to, `worker-<session
id>`, which the API server signs into the token. factoryd's calls and every
other row have none. A model call's row also keeps when its hold was taken
(`held_at`, its start) and the output it asked for (`want_out`). One floor
reads this math before a session, at the free task, day, month and project
headroom. It is `Funding`, which runs at every session's start, the console's
answer and its Fund action. It needs a session's opening: the sum of every call
that started before the session's first one ended, each priced as the hold
prices it for the task on its own alias with its asked output. It takes the
largest of the newest 20 sessions' openings on the alias. When none is recorded
on the alias, it takes those on any alias, and reads a call on its session's
first call's alias as on this one. On a ledger without an opening it takes a
call of no prompt and 1024 output tokens. It needs at least the floor of its
rung (`session_floor_cheap_eur` or `session_floor_frontier_eur`). A refusal
names the budget or the cap that bounds it; only the budget's offers Fund. The
day cap's refusal waits for no human, since the cap resets on its own. The
console takes the answer, and the workflow's grant waits for the day as a
session the day cap refused does. Settlement leaves a task alone while it has
an open hold. Output limits bound reasoning: verified on the earlier reasoning
models (reasoning counts inside `max_tokens`); Qwen's thinking does not, so the
Qwen vision deployment runs with thinking off, and the gateway refuses a
client's `thinking` field. It refuses a client's `allowed_openai_params` too
and sets the field itself, to those of `reasoning_effort` and `response_format`
the call carries. The aliases run with `drop_params`, so a LiteLLM provider
config that does not list a field drops it unless the call names it. JSON mode
would then come back as free text. On the `small` alias the gateway sets
`reasoning_effort` itself, over what the call sent. It is `high` for an agent
session's call in a sandbox with tools, which codes or explores. It is
`minimal` for one without tools and for factoryd's own calls, which summarise
or extract. LiteLLM forwards it to z.ai, and a cut answer's `low` rung on
`small` thinks at `minimal`. A session's compaction on `small` comes from the
sandbox without tools and thinks `minimal`. A session's call on `big` carries
the `reasoning_effort` its step's profile names (the planner's item steps
`low`); LiteLLM forwards a level to z.ai as given, and `none` as thinking off.
An admitted call's answer names the output limit the call got in
`X-Gateway-Output-Limit`. A reasoning model can think a whole limit away, so
factoryd's typed calls read why the answer stopped. An answer cut at its limit,
or a first call cut at its timeout, takes the answer ladder's next rung (see
[Gates](gates.md)). That rung asks the input again with `reasoning_effort`
`low`, each rung a hold and a booking of its own. A `review` or `brief` call on
`big` asks `low` from its first call. The check-in asks no limit; its cut
answer gets the conversation's one repair round with that reason. `holds` has
kinds `model`, `tool` (see "Tools") and `resource`. During a superseded key's
grace (the calls still in flight on it when a new run or policy version mints
its replacement), a task briefly has two live keys; the holds cap both.
LiteLLM's `fail_closed_budget_enforcement` is the backstop.

The `ledger` table holds every booked cost, append-only: task, UTC day, kind,
ref, EUR (never negative, except a final `settlement` row). The kinds are:

- `model`: per call with the alias as ref.
- `settlement`: the difference the settlement pass books between LiteLLM's
  model spend and the task's `model` and `settlement` rows. Tool rows never
  offset it, and a difference below 1e-9 EUR is float noise and books nothing.
  Inside the settle window it books only a raise, dated the day the pass runs.
  Once past the window the final row sets the task to LiteLLM's figure, down as
  well as up, dated the task's finished day.
- `tool`: per tool call with the tool as ref.
- `resource`: for the later leases.

Costs are LiteLLM's USD prices booked 1:1 as EUR, which errs high. The schema
of `policy_versions`, `policy_activations`, `ledger` and `holds` lives in
`internal/policy/schema.sql`. Both binaries share the `gateway` database and
migrate all of it at boot (`internal/schema`). First comes the policy schema,
whole at every boot, and then factoryd's and the gateway's migrations
(`internal/schema/migrations/<set>/`, by file name). One advisory lock covers
it all, so whichever boots first migrates and the other waits. Each migration
applies once with its row in `schema_migrations`, logged as `migration
<set>/<file> applied`. A boot with nothing to apply logs `migrations up to
date`.

A migration only adds. The release that rolled last is the commit that
`FACTORY_COMMIT` of `k8s/factoryd.yaml` names at `main`. It runs on the new
schema beside the new pod while a roll goes on, and alone after a revert. So a
migration may add a table, an index that is not unique, and a column that is
nullable or has a default. It may also add a constraint on a table it creates
or on a new column in its `ADD COLUMN`. It may not drop, rename, change a type
or set NOT NULL on an existing column. It also may not add a NOT NULL column
without a default to an existing table, or add a constraint or a unique index
to an existing table. PostgreSQL checks a new constraint on each later write,
`NOT VALID` or not, so it can refuse a write of the release that rolled last.
The policy schema follows the same rule. Three checks hold it:

- The push rule `RefuseRemovingMigrations` refuses a push that adds such
  a statement to a migration or to the policy schema. The refusal names
  the file, the statement and the rule, and the next session gets it as
  a finding. The worker's push and factoryd's interim push run it.
- The test `TestEveryMigrationOnlyAdds` (`internal/schema`) scans every
  migration and the policy schema in CI.
- The last step of the job `check` of `pr.yml` runs the store tests of
  the release that rolled last on the pull request's schema (see
  operations.md, "Build and test").

The push rule and the test share one scan, `schema.Contractions`. It reads the
statements in the file's order, outside comments and string literals, and the
statements in the body of a `DO` block or a function, in dollar quotes or in
plain quotes. A name without a schema is in `public`, and a temporary table or
view counts for nothing. A statement on a table that the file created before it
passes. A drop is a replacement and passes when a later statement of the file
creates the object again, unless the drop cascades. This holds for an index, a
function with its argument list, a view, or a trigger, a policy, a rule or a
constraint on its table. A constraint or a unique index made again in place of
one the file dropped passes too. The scan refuses what it cannot read: an
`EXECUTE` in a body, a `COPY` with a `PROGRAM`, and a set `search_path`, also
one an `ALTER DATABASE` or `ALTER ROLE` keeps for later sessions. It cannot
judge what a statement does to rows, such as an `UPDATE` or a `DELETE`, nor a
constraint made again with fewer values. It does refuse a `TRUNCATE` of a table
that the file did not create. The job `check` sees these only where a store
test of the rolled release meets them.

Every file in a migration directory is a migration, and the scan reads
it whatever its name. A boot applies no migration while one file's name
is not `<UTC yyyymmddhhmmss>_<slug>.sql` or an old numbered name. The
push rule `RefuseMisnamedMigrations` refuses an added file whose name
ends in `.sql`, in any case, and is not `<UTC yyyymmddhhmmss>_<slug>.sql`.
A database takes the migrations in the order of their names. So a pull
request may add only a migration that is newer than each one of the branch it
merges into. The checks of the pull request refuse an older one
(`.forgejo/lint.sh migrations`, and the step `migration names` of a project's
`pr.yml`), and the card's agent renames the file. The checks of a pull
request with a migration run again at its turn in the merge queue, whatever
files the branch changed since (`syncOverlap`).

A removal is a migration that holds a statement the scan refuses. Its file name
ends in `_removal.sql`: `<UTC yyyymmddhhmmss>_<slug>_removal.sql`. The scan
skips it. A removal changes no code: the push rule refuses a push that adds a
removal beside a change to a file that is no migration and no test. A removal
belongs after the release that stopped using what it removes has rolled. Only
the job `check` holds that: its last step runs the store tests of the release
that rolled last, and a test of that release that touches what the removal
takes fails. A removal keeps a human at every merge into main, also at full
auto, and the approval names each removal. The factory takes no backup before a
removal, and a revert does not bring back what a removal took away. On a
stage's branch a removal asks nobody, and the stage's merge into main asks for
it. The migrations from before the rule stay as they are: `beforeTheRule` and
`policyBeforeTheRule` in `internal/schema/additive_test.go` name them.

In every project the policy gate runs the same scan on each `.sql` file of a
migration class that a pull request into main adds or changes. A statement that
the file on main does not hold already keeps a human, also under the merge rule
`auto`. The reason names the file and the statement, and says what fits. A
migration needs no human when it adds the new object beside the old one, and a
removal, in a file named `<time>_removal.sql`, keeps a human in every case.
This holds for a pull request that the factory wrote too. The gate covers only
what the scan covers. A `TRUNCATE` of a table that the file did not create
counts, but the gate judges no `UPDATE` and no `DELETE`. It reads no migration
that is not SQL, and it knows no other tool's marks, so the down part of a
migration counts as any statement.

Tests in `internal/policy` check the policy schema's blocks that convert
an older database. Such a block goes in two releases: the first deletes
its test, and the second, once the first has rolled, deletes the block.
Before that, the job `check` runs the old test on a schema
without the block, and the test fails.

Both endpoints take the intake bearer token:

- `GET /policy`: the version in force, `{id, sha256, document, loaded_at, activated_at}`.
- `GET /costs?from=YYYY-MM-DD&to=YYYY-MM-DD` (UTC days, both included, each
  defaulting to today, at most 366 days apart) answers `days` and `tasks`.
  `days` holds per day `by_kind` and `total`. `tasks` holds per task the total,
  largest first, with its `lines` per ledger `kind` and `ref` (so a review is
  its own line, `model review/<alias>`).

## Step profiles

Each harness step has a profile under `internal/prompts/profiles/`. A profile
with built-in tools may set `size: small`, the size of a step measured to use
little: its session pod requests 1Gi of memory, 2Gi of ephemeral storage and
250m. The planner steps, the repo map and screening are small. Over the 30 days
to 2026-12-03 they peaked at 0.83 GiB of memory and 0.44 GiB of disk and used
0.2 to 0.3 core on average. Every other step has the default size, 4Gi, 7Gi and
500m. A coding session peaked at about 4 GiB of memory and at most 6.84 GiB of
disk over 846 pods, and used 0.4 to 0.8 core. Another value is refused. Every
session pod keeps its limits of 8Gi and 2 CPUs and the size limits of its
scratch folders. The pod carries the step as the label `factory.ai/step`, which
the telemetry agent copies onto the pod's metrics as `factory.step`. So a
step's use is read per step and a step moves to `small` once measured.

Three env vars of factoryd name the priority class of its work pods.
`SESSION_PRIORITY_CLASS` is for session pods and `CI_PRIORITY_CLASS` for CI
runner pods. `CI_MAIN_PRIORITY_CLASS` is for the pods of main's own CI jobs and
of the copy of main's inputs. While `CI_MAIN_PRIORITY_CLASS` is empty, the pods
of main's own CI jobs take the CI class. Empty, a pod names none. Kubernetes
refuses a pod that names a class it does not have, so infra sets each only once
it created the class. Infra's classes put the platform above sessions, sessions
above main's jobs and those above other CI.

## Tools

The gateway serves the agent's tools over MCP at `/mcp` (streamable HTTP,
stateless, `github.com/modelcontextprotocol/go-sdk`), behind the same task-JWT
check and task lookup as the model path. The sandbox's identity proxy forwards
`/mcp` with the pod JWT like the model calls. It fills each proof of a
`file_proofs` call with the file its path names in the session's workspace, one
JSON-RPC request of at most 1 MiB at a time. Every other request passes as it
came. opencode's config names it the remote MCP server `factory-tools`. Its
timeout is 150 s, above the slowest connector, and the pinned opencode cuts a
tool call at this timeout. The model sees the tools as `factory-tools_<tool>`.
The provider keys live only in the gateway (secret `gateway-tool-keys`). A task
may call a tool only when one of its classes lists it in the policy
(`classes.<c>.tools`): the paid tools with their caps, the free ones
(`escalate` and the commissioning tools) as `{}`. Any other call is
`refused_capability`.

- `web_scrape` (`url`, at most 2048 bytes): Firecrawl `/v2/scrape`,
  markdown only, basic proxy, no PDF parser, the text capped at 64 KiB
  (cut on a character boundary, marked "…"). Hosts that are not public DNS names (IP
  literals in any spelling, single labels, `localhost`, `.local`,
  `.internal` and the like, so every cluster name) are refused before
  any hold.
- `web_search` (`query`, 1 to 1000 bytes, `limit` 1 to 10): Firecrawl
  `/v2/search`.
- `replicate_predict` (`model` owner/name, optional `version`, `input`): a
  Replicate prediction. The version lookup runs under the hold, so it counts as
  a request. The create call sends `Cancel-After: <max_seconds - 5>s`, so
  Replicate itself stops the prediction inside the hold, and `Prefer: wait` for
  that long (at most 60 s). One still running then is cancelled (4 attempts,
  backoff from 1 s). A cancel that never lands books the hold and is logged and
  audited as `REPLICATE CANCEL FAILED` with the prediction id. `max_seconds`
  must be whole seconds, at least 10. Only models the policy maps to a hardware
  SKU run.
- `fal_run` (`endpoint`, `input`): `https://fal.run/<endpoint>`, priced from
  fal's pricing API (cached an hour per endpoint); only endpoints priced per
  request or per megapixel run. A megapixel endpoint takes only the input keys
  `prompt`, `negative_prompt`, `seed`, `image_size`, `num_images`,
  `num_inference_steps`, `guidance_scale`, `enable_safety_checker` and
  `output_format`; any other key (a source image, a count alias, another size
  name) is refused before the hold. `num_images` (default 1) times the
  megapixels of `image_size`, rounded up per image, must fit `max_megapixels`.
  `image_size` is a fal preset or `{width, height}`, default `landscape_4_3`,
  each side rounded up to a multiple of 64. The gateway sends both explicitly.
- `escalate` (`question`, `reason`, `recommendation`: what the agent would do
  and why, at most 2000 bytes; all required): free. The issue comment and the
  console's escalation card show all three. The case keeps the question, the
  reason, the recommendation, the choices and the picked `choice` as typed
  facts, and the face reads them as fields. The why line is the kind's own. The
  reason stands in the story as the agent wrote it, quoted whole and in a fold
  when it runs past 240 characters. The picked choice is the suggested answer,
  with the recommendation as its grounds. The agent names its recommended one
  of 2 to 5 `choices` as `choice`, by label or number from 1. A call with
  choices and no `choice` is refused with "escalate: choice is missing: name
  the one of your choices you recommend, by label or number". The session's
  audit rows count that refusal: once one stands, the next such call goes
  through with no button marked. The project agent's `escalate` in the chat
  follows the same rule, counted by the thread's stored tool calls, and also
  takes `choice` by number from 1. Every face keeps to that rule. Its why line
  is its kind's own fixed line, and a reason a model wrote, the check's, the
  screening's, the gate supervisor's or the agent's, stands whole in the story
  under its writer. The reason is the story in three short lines: what was
  planned, what happened with its numbers and exact error text, and what is
  left. The escalate skill asks for this, and the tool's description and its
  hint repeat it. factoryd checks the question at the call, by the rules of an
  ask on a card, and reads the reason for its length alone. The gateway and
  factoryd bound it at 4000 bytes and refuse an empty one. A request for
  information's `needs` is a why line, checked as one. A refusal names the
  fault, and the agent asks again. On the third try the question goes to the
  human as written, marked unchecked, and the face marks no field that broke no
  rule. A case stored before the typed facts shows its stored text whole as its
  story line, with the kind's own ask and why and no suggested answer. The
  gateway posts it to factoryd's `POST /internal/escalations` (bearer from
  secret `gateway-factoryd`, key `token`). factoryd hands it to the running
  session and answers 202 only once the session took it. Then it records an
  `agent_escalation` intake event. When the session stops or ends first,
  factoryd answers 409, and the agent is told that the escalation did not
  arrive. The session trips its supervision with an escalation, no check-in.
  The worker pushes its work in progress, the task goes `waiting-human`, the
  question is commented on the issue, and a trusted answer resumes the task. An
  escalation that arrives during a check-in ends the conversation and wins over
  its answer. The call in flight runs to its end, which a cut would bill whole,
  and no call follows it. A human's hold alone cuts it at once. The agent reads
  "escalated; this session will end".
- `request_info` (`question`, `tried`, `needs`; each required, at most 4000
  bytes): free, through the class's tool list like every tool (the policy lists
  it as `request_info: {}`). For a report the agent could not reproduce and
  found no fault in. It goes the same way as an escalation (an
  `agent_info_request` intake event, the session stops with outcome
  `needs_info`). The workflow's `RequestInfo` comments the request on the
  issue. The comment mentions the author and the project's `notify` list (the
  policy's approvers when it is empty), whose Forgejo bells ring. `RequestInfo`
  also moves the task to `waiting-poster` and records an `info_request` alert.
  The request's anchor (column `asked` of `intake_events`) and its case keep
  the question, what the agent tried and what it needs as typed facts, which
  the face reads as fields. The issue author's next comment resumes it whatever
  their access (intake event `poster_comment`, signal `poster_comment`), and so
  does a writer's. That comment opens a burst, as an escalation's answer does.
  The wait resumes once the answering party has posted nothing for 30 s, at the
  latest 3 minutes after the first comment. It resumes with every comment of
  the burst, so an answer in parts lands whole. The console's answer box posts
  one comment and names it whole (signal `answer_whole`), which resumes the
  card at once. A plan waiting on its approvers takes a writer's comments the
  same way: the planner goes back once with every part. The next session's
  brief carries it under "Poster information", as information, never as
  instructions. The brief writes its own lines (repository, the author's
  standing) first and puts the issue's text and every answer between markers
  with a random tag per brief. So the author cannot forge the standing line or
  the brief's sections. An escalation's answer stays a writer's. 14 days
  without an answer: `CloseNotReproduced` comments "not reproducible, no answer
  in 14 days", closes the issue, and the task ends `closed` (a final state like
  done and failed). A healed run waits for what is left of the 14 days.
- `deployment_health` (`deployment`, optional `namespace`): free, listed as
  `deployment_health: {}`, and offered only to a card whose project lists
  namespaces (`policy.OffersTool`). A project that runs nothing in the cluster,
  such as a library or an app on its own server, never sees it, in the agent's
  tools or in the chat, and a call is refused. It shows a Deployment of the
  task's project as the cluster reports it now: its replicas, the ReplicaSets
  that hold pods (the older ones by number), and each pod with every
  container's restarts, state and last termination (reason, exit code, time).
  It also shows the Kubernetes events of the last hour for the Deployment, its
  ReplicaSets and their pods, gone ones too (at most 40, the text cut at 12
  KiB). No log and no Secret. The gateway checks the names and posts the read
  to factoryd's `POST /internal/deployment-health` (bearer `gateway-factoryd`,
  `{task_id, deployment, namespace}`), which answers `{"text"}`. The namespace
  must be one of the project's; left out, factoryd answers from the first of
  them that holds the Deployment. A refusal is one sentence that names what to
  change, and the agent reads it as the tool's error. The codes are 400 a bad
  name, 403 a namespace not the project's or a read the cluster forbids, 404 no
  such Deployment, 409 a final task or an inactive project, 502 the cluster did
  not answer. Left out, a namespace that refuses or fails does not stop the
  search; it is the answer only when no other holds the Deployment. The
  console's project agent has the same read as its tool `deployment_health`,
  for the turn's project. factoryd reads through ClusterRole `factoryd-project`
  in a registered project's namespaces and through `factoryd-health`, which
  holds those reads alone, in a seed project's (bound in `factory` by
  `k8s/factoryd.yaml`, in `platform` and `forgejo` by the infra repository).
  `factoryd-project` also carries registration's Secrets and is never bound in
  a seed namespace.
- `ci_log` (`run`, `job`, optional `from_line`): free, listed as `ci_log: {}`
  in class `coder`. It reads the log of one CI job of the task's own
  repository, never another. `run` is the N of the run's link
  `/actions/runs/N`, `job` the job's number as in its link `/jobs/<n>`,
  counting from 0, or the job's exact name. factoryd finds the run by its
  number, takes the job's latest attempt, scrubs the whole log with the
  scrubber of the repair card's tails and strips each line's timestamp. It
  answers one part: the job's name line, at most 200 lines of at most 24 KiB
  from `from_line`, each as `N: text`, and a last line that says how to read on
  (`Lines 1 to 200 of 1834. Read on with from_line 201.`) or that the log ends.
  Of a log longer than 1 MiB it holds the last MiB from its first whole line,
  and says so. The gateway posts to factoryd's `POST /internal/ci-log` (bearer
  `gateway-factoryd`, `{task_id, run, job, from_line}`), which answers
  `{"text"}` and reads with the project's Actions token. A refusal is one
  sentence that names the state and the fitting action, and the agent reads it
  as the tool's error. The codes are 400 `from_line` past the end, 404 no such
  run or job with the run's jobs listed, 409 a final task or a job that has not
  run yet, 502 Forgejo did not answer.
- `store_images` (`name`, required): free, listed as `store_images: {}` in
  class `coder`. It reads the image lines of the factory image store's list,
  `upstream-images.txt` as the gateway's build compiled it in. The store copies
  the code repository's list on every push to main, so each line is a copy the
  store holds. It answers at most 10 lines whose reference holds `name` (a
  `${UPSTREAM}` or `.../upstream/` before it is dropped) and counts the rest.
  When none does, it answers that fact and the lines of the same image name
  (the last part of its path, `golang`), and when there are none either, the
  names the list holds. The template of the task's own project can pin an image
  of the answer with a marker (`# pin docker.io/library/golang:*.*.*`). For
  each such image it adds the marker and the line below it as the template
  writes them, the line a project copies. It reads no other project and nothing
  but the factory's public list and the project's template from the policy
  tree, and calls nothing. A session reads it before it changes a base image in
  a Dockerfile or a deploy manifest, and when an image build cannot find its
  base image.
- `analyze_image` (exactly one of `path` and `card_image`, an optional `ask` of
  at most 2000 characters): free, listed as `analyze_image: {}` by a class that
  names `vision_model` (the loader refuses one without). The look is one call
  of the class's vision alias on the card's account (purpose `vision`, the
  chat's door): it books as a model call and the card's budget caps it. The
  gateway checks the arguments and posts the look to factoryd's `POST
  /internal/image-look` (bearer `gateway-factoryd`, `{task_id, path,
  card_image, ask}`), which answers `{"text"}`, the image's name and what the
  model saw. A `card_image` is an image attached to the card's issue, its
  comments, or its parent card's issue. A `/attachments/` uuid in it picks that
  one, else its name with or without the extension. Two of one name refuse with
  their links. factoryd reads it with its Forgejo login from
  `/attachments/{uuid}`. A `path` is a file of the running session's workspace,
  absolute under `/workspace` or relative to the repository, which factoryd
  asks the pod's worker for (`POST /image` under the session's message bearer).
  The worker opens it through the workspace's `os.Root`, so a symlink that is
  absolute or leaves the workspace refuses at the open itself, and a FIFO or
  other non-regular file refuses unread. The image must sniff as PNG, JPEG,
  WebP or GIF of at most 8 MiB. A refusal is one sentence, the agent's tool
  error. The codes are 400, 403 outside the workspace, 404 no such image, 413,
  415 and 502 a read or the model did not answer. A 409 is a final task, no
  live session, a session's worker from before the read, comments past 1 MiB, a
  class without `vision_model`, or a refused hold. factoryd describes images
  before a session, a coding or a report one, so its brief carries them. These
  are the images attached to the card's issue, to its parent card's issue (a
  plan's card, a report task) and to the comments of the answers the screening
  passed. factoryd makes the same look at each, once per uuid, with its own
  ask: the class's vision alias on the card's account, the same reads and
  bounds. It keeps the text, cut at 4000 characters, on the timeline of the
  card whose issue holds the image (`image_described`), where the card's prover
  and its plan's cards find it. The brief push carries each under a heading of
  its name, between markers as information. For an image without a text it says
  why: the refusal's decision and reason (a frozen class's with its reset), a
  failed call, an empty answer, a size or a type. A look without a description
  is booked too and stands for an hour. Looks at one image wait for each other,
  so sibling cards share one. The descriptions exist before the screening of
  the text they belong to and are part of what it judges. The issue's screening
  session reads the issue's images in its brief, and an answer's screening
  reads its comment's images inside the screened answer. On a card a screening
  judged, an image no screening saw (attached after it, or its look failed)
  gets no look outside a screening, and the brief names it as one no screening
  saw. A brief describes ten images at most and names how many more it leaves
  out. The thin-issue check reads the issue's images beside its text. A message
  a human sends a running session carries no image. The tool stays for an image
  the agent finds or makes itself.
- `digest` (`path`, required, at most 4096 bytes, and an optional `ask` of at
  most 2000 characters; none asks for a summary): free, listed as `digest: {}`,
  and needs no model key. The call is one Small call on the card's account
  (purpose `digest`, the chat's `OperatorModel.Digest`), booked as a model
  call. Only its answer enters the session, labelled `path: answer`; the file's
  bytes never do. The gateway checks the arguments and posts the digest to
  factoryd's `POST /internal/digest` (bearer `gateway-factoryd`, `{task_id,
  path, ask}`), which answers `{"text", "calls"}`. The `path` is a file of the
  running session's workspace, absolute under `/workspace` or relative to the
  repository. factoryd asks the pod's worker for it (`POST /size`, then `POST
  /file`, under the session's message bearer), through the same `os.Root` open
  as `POST /image`. The file must be UTF-8 text without a NUL byte, not empty.
  A file of at most 32,768 bytes, the answer's cap of 8,192 tokens at 4 bytes a
  token, is no longer than its digest may be: it comes back whole, `path is N
  bytes, ... so here it is whole:` and the text, in no call. One part is the
  window of `small` less a fiftieth of it, less the ask and less 16,384 tokens,
  at 3 bytes a token, the densest text. The 16,384 tokens are twice the
  answer's cap, for the digest so far and the answer. They are reserved on
  every call, since the window may count input and output together. A file of
  one part is one call. A longer one is read in parts, cut after a newline in
  the part's second half, else at its byte bound. Each call asks the same
  question over the digest so far and the next lines. The last digest is the
  answer, handed on as `A small model's answer to the ask about <path>, not its
  text:`. When lines of its code blocks are not in the file, the answer carries
  a count of them as the model's own (`cardfaces.DigestAnswer`, which the
  project agent's asked reads share). A part the model refuses as past its
  window is halved and tried again. All parts share `policy.DigestBudget`, 260
  s inside the 300 s the harness waits for a tool's answer
  (`policy.ToolCallLimit`: opencode's runtime ends a request that reads no byte
  for 5 minutes). factoryd plans them at `policy.DigestPartTime`, 30 s a part.
  From the file's size, before it reads a byte, it refuses a file that needs
  more parts than fit (8), with the count and a grep. The audit row and the
  card's timeline step `digest` count the calls. A refusal is one sentence, the
  agent's tool error. The codes are 400, 403 outside the workspace, 404 no such
  file, 408 past the budget, 413 too many parts and 415. A 409 is a final task,
  no live session, a session's worker from before the read, a window with no
  room for the ask, or a refused hold. A 502 says that a read, the window or
  the model did not answer, or that the model answered nothing.
- `request_tool` (`tool`, 1 to 80 characters, and `need`, 1 to 600; both
  required, each one line without control characters): free, through the
  class's tool list (`request_tool: {}`). A tool card's session never has it,
  nor does the session of the repair card of a red main, whose tool card would
  wait for that main. A report session's brief does not name it, and factoryd
  refuses it there ("this session cannot wait for a new image: finish with what
  the sandbox has"). factoryd refuses at the call, too, an ask that cannot
  park: an ask on the configuration repository, and a new image past the
  project's four. The agent reads why and what to do, and its session goes on.
  The agent asks for a tool its sandbox lacks instead of installing it. It goes
  the way of an escalation (an `agent_tool_request` intake event, the session
  stops with outcome `missing_tool`, the work in progress on the branch). The
  workflow's `ParkForTool` parks the card on an image: the card's own, else one
  named after the tool. A card naming image `default` names none. A tool card
  on the project's repository (source `tool_request`, small, the cheap rung, a
  child the asking card depends on) adds the tool to `factory/images.yaml`. It
  starts from the asking card's image as an entry: its own on main, or
  `FactoryStack`, the factory image's Go and Node, where it runs on the
  factory's image. A second ask for the same image joins the open card with a
  comment while no session has started it, else files its own. The project
  agent's `request_image` files and joins the same cards
  (`Runner.RequestImage`), with no card that waits. The tool and the need reach
  Forgejo through the outbound sanitiser, as an escalation's text does. The
  park's row names the tool card before it is filed, so a retry files it once.
  The card waits in `waiting-image` (no work slot) until the imager's
  `image_ready`. That comes once the tool card merged and the pin in force
  carries the key a pass after the merge read. The next session then runs on
  the image from the branch, and its findings name the tool's arrival. A tool
  card closed unmerged, merged without declaring the image, or merged with an
  image whose three builds left no signed image, reaches the next session as
  why the tool did not come. The park checks the call's refusals again, and one
  that refuses there reaches the next session the same way, with no row stored.
  A park that ends without its image drops the card's dependency on the tool
  card, in `task_deps` and on Forgejo, so the card's issue can close. A drop
  that still fails after its retries blocks nothing, and the card's timeline
  notes it. Any ask after a park the imager refused goes to a human, with
  advice by the refusal's kind (`image_parks.refused_kind`: the tool card
  closed, merged without declaring the image, or merged with failed builds). A
  park that the release before the kind woke has none and gets the advice to
  read the refusal. An ask for the tool whose image arrived, from a card on
  that image, goes to a human too. A card not on it takes it at once. After 24
  hours without a wake the card asks a human; the image's arrival ends that
  wait too. The asking session takes no number of the session cap. A session
  start whose image has no pin in force parks the same way, with no tool card;
  a reproduction or criteria sandbox whose image has none is the start
  escalation at step `image pin`. A pull request that changes
  `factory/images.yaml` has the file checked at the gated commit; each finding
  goes back to the agent like an anti-cheat finding.

  The imager reads every project's `factory/images.yaml` but the configuration
  repository's. A pin at its desired key whose build the store lacks signed, as
  after a re-seed, is built again. A verified build is read again after an
  hour, so a store lost while factoryd runs is noticed too. After three builds
  of a key leave no signed image, one alert names the builder, and the key is
  asked for once a day; a build that lands forgets the key's failed dispatches.
  A dispatch Forgejo refuses for 45 minutes raises one alert too. Before it
  asks for a build, factoryd copies the image's `upstream` files into the
  store, in the pod that also copies the factory's own outside files. A file
  that the pod cannot copy counts as a failed build, and the alert names it.
  The pod downloads only from the hosts of `upstreamFQDNs` in
  `internal/upkeep/upstream_pod.go`. A file on another host needs its host
  there first. The builder unpacks every upstream file as root in a stage of
  its own, under `/stage`, and the image takes `/opt` and `/usr/local` from it
  by `COPY` after its apt step, with nothing run after. So a symlink one
  upstream line plants cannot carry another line's write outside those
  directories. `factory-gate` approves a pin's pull request once for each head
  and `factory-merge` merges it. A merge Forgejo refuses with 405 while the
  head's checks are pending waits; a refusal that repeats, or a finding, raises one alert per
  project and cause.

  The imager keeps the store to the pins. Once a pin changes in force, the
  store keeps of that image only the pinned build, the one pinned before it and
  the build of the key `factory/images.yaml` asks for now, which a pin pull
  request may carry. Of each build it keeps the tag, cosign's `sha256-<hex>`
  signature tag and the manifests their indexes name. A version pushed in the
  last 45 minutes, a build in flight, stays too. Every other version of
  `sf/sandbox-<project>.<image>` goes, through Forgejo's package API with the
  site admin's login. A name that leaves the pins keeps its last build for 30
  days, so pinning it again undoes an unpin by mistake; then every version
  goes. Nothing is listed or deleted while infra's main is past the commit in
  force, as a pin merged there may not be loaded yet, nor deleted once the
  version in force moves during a sweep. Once a day the factory checks each
  image other than `default` for use. The image's row keeps the time of the
  check, so a restart checks no sooner. An image whose name has been pinned for
  30 days, and which no card of the project named or ran on in those 30 days,
  gets a removal card on the project's repository (source `image_removal`,
  small, the cheap rung). The card deletes the image's entry from
  `factory/images.yaml`, or the file where it is the only entry. The row names
  the card before it is filed. No other is filed while that card is open or
  within 30 days of its end. `remove-project` deletes the project's
  `sf/sandbox-<project>.*` packages and its image rows.
- `request_cut` (`reason`, 1 to 4000 bytes, and `parts`, 2 to 5, each one line
  of 1 to 400 bytes without control characters): free, through the class's tool
  list (`request_cut: {}`). One check, `policy.CutAskRefusal`, holds at the
  gateway and in factoryd. The agent asks to cut its card when the work is
  bigger than one card should be. The session goes on: factoryd records an
  `agent_cut` intake event, and the session's check-in judges the ask (trip
  `agent_cut`: the reason on one line, cut at 1000 bytes, then the numbered
  parts). Its answer:
  - `replan` stops the session and sends the card to the planner with
    the parts.
  - `continue` lets the card finish as one card. The agent gets the
    check-in's reason as a message: "The check-in keeps this card whole:
    <reason>. Finish it as one card." With `guidance`, the agent gets the
    guidance instead.
  - `handover` and `hand_up` stop the session as on any trip, and so does
    a check-in share already spent, which asks a human.

  A cut that arrives during a check-in on another trip does not cut that
  conversation. It waits for the answer and is judged next. A later cut
  replaces it, an escalation still ends the conversation before its next
  call and wins, and an
  answer that stops the session drops it. Only a coding session whose
  card the planner can cut may ask: a plan's child, or a direct card whose
  project's process has a plan track. Report and planner sessions cannot
  be cut, nor cards of the unbound sources (`roll`, `github-sync`,
  `schema-copy`, `template-update`, `revert`, `screening`).
- `request_close` (`reason` and `evidence`, each 1 to 4000 bytes, checked
  by `policy.CloseAskRefusal` at the gateway and in factoryd): free,
  through the class's tool list (`request_close: {}`). The agent asks to
  close its card when the card needs no change: its fault is gone, or its
  work is already on main. The session goes on: factoryd records an
  `agent_close` intake event, and the session's check-in judges the ask
  (trip `agent_close`: the reason and the evidence on one line each, cut
  at 1000 bytes). Its answer:
  - `close` stops the session, and the card ends `closed` with the
    check-in's reason. The check-in is offered `close` only when the
    session changed no file (`gates.md`, Supervision).
  - `continue` keeps the card open. The agent gets the check-in's reason
    as a message: "The check-in keeps this card open: <reason>. Make the
    change the card asks for." With `guidance`, the agent gets the
    guidance instead.
  - `handover` and `hand_up` stop the session as on any trip.

  A close that arrives during a check-in on another trip waits for the
  answer, as a cut does. Only a coding session whose card is outside a
  plan and whose branch holds no work may ask. Any other session gets the
  refusal "this card cannot close: it is on a plan, or its branch holds
  work. Finish the card, or escalate".
  factoryd refuses any other session's ask ("this card cannot be cut:
  finish it as it is, or escalate").
- `revert_card` (`card`, the number of a merged card or of its pull request,
  and `reason`, 1 to 4000 bytes): free, through the class's tool list
  (`revert_card: {}`). `policy.RevertAskRefusal` checks it at the gateway and
  in factoryd. The repair card of a red main alone gets the offer
  (`policy.CardToolRefusal`). factoryd refuses at the call a number that no
  merged card has, and a card that is off main already or whose merge is not on
  main's own line. It also refuses, and names the commit to revert by hand, a
  revert that conflicts, every one after that (intake event `revert_by_hand`)
  and a second card once the pushed branch reverts one. Else it records an
  `agent_revert` intake event, the session stops (trip `agent_revert`), and
  `LandCardRevert` puts the revert on the card's branch in place of what the
  branch held: the session ends `pushed` with that head. What follows the merge
  is in [Gates](gates.md).
- `file_repro` (exactly one of `command`, at most 2000 bytes, with an optional
  `in_test`, and `not_reproduced`, at most 1000 bytes): free, through the
  class's tool list (`file_repro: {}`). A coding session files its reproduction
  for `GateReproduction`. The session goes on, and the last filing replaces the
  earlier one on the task. A filing belongs to its session: the start of the
  card's next session clears it, so the gate never counts an earlier session's
  filing on a later session's change. A session factoryd takes over after a
  restart keeps its filing. `command` is the shell command that shows the fault
  of a card an alert filed: the gate runs it at the reproduction base, where it
  must fail, and at the head, where it must pass. With `in_test` the test
  itself builds the state before the fix, and the gate runs the command at the
  head alone. `not_reproduced` is the fault the agent fixed without a command
  that shows it, on any card. factoryd refuses at the call, with a line that
  names the fault: both fields or neither, `in_test` without `command`, and a
  `command` on a card whose issue carries one or that no alert filed. It also
  refuses a `command` that `ValidateReproCommand` refuses (a `cd` it does not
  undo, a `git worktree`).
- `answer_finding` (`finding`, the id of an open review finding; `answer`,
  `fixed` or `refuted`; `evidence`, at most 3 items, at least one for
  `refuted`; `why`, at most 1000 bytes): free, through the class's tool list
  (`answer_finding: {}`). A coding session answers a review finding of its card
  by the id its brief names in brackets before the finding (`[1006937116ea] The
  diff ...`). The open review findings are those of the card's newest review
  that gave a verdict, less the ones a human overruled since
  (`ReviewFindingsOf`). Each evidence is one kind whole, as a check-in cites
  it. A session sees no record numbers, so it names a line of its own record by
  a text a tool or a command showed in it (`{"kind": "record", "text": "no
  canned answer proofs.json"}`). Its own words in the record are no such line.
  factoryd reads each evidence at the call, in the session's pod and record. It
  refuses an answer it cannot read with a line that names the fault and the
  kinds of evidence there are. It also refuses an id that names no open review
  finding, naming the open ones. A stored answer is a `finding_answer` step on
  the card's timeline with the evidence as code read it; the session goes on,
  and the next review judges the newest answer of each finding. The session's
  hand-in refuses while an open review finding has no answer, naming its id
  (`unansweredRefusal`, see binaries.md on the worker's hand-in); a refutation
  by a check-in or a rung counts as an answer.

The fal and Replicate outputs are usually file URLs (`v3.fal.media`,
`replicate.delivery`), which the sandbox's egress cannot fetch: the
agent gets the URLs and metadata, not the files.

Every paid call passes these steps in order:

- The task is running.
- One of its classes lists the tool (`classes.<c>.tools`, the most generous cap
  when several do).
- The arguments are valid and the call's worst case is priced. For Firecrawl
  that is `scrape_credits` or `search_credits` at `eur_per_credit`, for
  Replicate `max_seconds` at the model's hardware rate, for fal the endpoint's
  unit price, times `max_megapixels` for a megapixel endpoint.
- Under the headroom lock, the task's requests and euros on the tool (booked
  rows and open holds) and the free task and day headroom must fit it, and a
  `tool` hold takes it.
- The gateway calls the provider, and one transaction books the real cost onto
  the task and a `tool` ledger row. Every admitted call writes one, at 0 EUR
  too: the rows count the requests.

Real costs: Firecrawl's `creditsUsed` (a call that returns no result is not
charged), Replicate's `metrics.predict_time` at the hardware rate, fal's unit
price times the units (1 per request, megapixels rounded up per returned
image). An unknown cost (a 5xx, a transport error, a missing field) books the
hold; a 4xx books 0. A reported cost above the hold (a provider billing past
the bounded arguments) is booked in full and flagged `COST OVER HOLD` with both
figures in the log and the audit row's `over_hold`. The caps then refuse the
next call from the true headroom. A hold is only taken for a task that is
`running` or `in-review` (the gates' model review), and for factoryd's `brief`
call on a `waiting-human` task, the one text its card's person reads first.
`TakeHold` refuses any other status with `refused_task_status` in its own
transaction. Prices not in any API response live in the policy's `prices`. A
refusal (`refused_capability`, `refused_task_status`, `refused_arguments`,
`refused_price`, `refused_tool_requests`, `refused_tool_eur`, `refused_budget`,
`refused_day_cap`, `refused_month_cap`, `refused_project_cap`) comes back as an
MCP tool error that says the policy refused and the tool did not run. A
provider failure (`error_tool`) says the tool failed. Every call has an audit
row with the decision, the tool (`audit.tool`), the policy version and, when
admitted, the hold.

The gateway's egress (`factory-gateway-egress` in `k8s/deployment.yaml`) is
default-deny plus:

- LiteLLM, the `sf-cluster` Postgres instances, factoryd on 8080, OpenBao on
  8200 (the SSH CA) and SigNoz's collector on 4318.
- The API server, by entity on 6443, the backend port behind the Service's 443,
  dialled at the injected `KUBERNETES_SERVICE_HOST` for the JWKS.
- `api.firecrawl.dev`, `api.replicate.com`, `fal.run`, `api.fal.ai`,
  `api.typesafe.ai` and `api.hetzner.cloud` by name on 443.
- kube-dns for exactly those names (`ndots: 1`, every callee named in full).

factoryd's ingress admits the gateway on 8080. Its ingress
(`factory-gateway-ingress`) admits the node (probes), factoryd and the
`opencode-worker` pods of namespaces labelled `factory.ai/task`, each on 8081.

## Commissioned resources

Agents get servers for a task through gateway tools (architecture 5.5),
never through a provider key. They live in their own Hetzner project,
`agent`, whose token only the gateway holds (`HETZNER_AGENT_KEY`, secret
`hetzner-agent`); factoryd never sees it. Every tool is for running
tasks whose classes list it (the infra policy lists all of them for
`coder`); the project is the task's repository (`owner/name`).

- `cloud_prices`: the project's server types with EUR/h and EUR/month
  (net, `fsn1`, the server's primary IPv4 included), the volume price,
  and the envelope with what the month has used. Prices come from
  `GET /v1/pricing`, cached an hour (a failed refresh keeps the last
  catalogue).
- `commission_server` (`server_type`, `purpose`, `lease_minutes` at least 5,
  optional `volume_gb` 10 to 1024 and `ssh_public_key`): a Debian 12 server
  with a public IPv4 only, a firewall, and an optional ext4 volume mounted at
  `/mnt/HC_Volume_<id>`. The firewall admits SSH only from the IPv4s the
  cluster's nodes reach the internet from (`AGENT_SSH_SOURCES`, ConfigMap
  `cluster-facts`), and outbound only DNS, HTTP and HTTPS. cloud-init installs
  the OpenBao SSH CA's public key as `TrustedUserCAKeys`, lists the one
  principal `resource-<row id>` in `AuthorizedPrincipalsFile` for root, and
  sets `AuthorizedKeysFile none` and no passwords. Only a certificate for this
  server logs in, as `root`. The answer carries the resource id, the IPv4 and
  the lease end, and a certificate when a key was given.
- `ssh_certificate` (`resource_id`, `public_key`): for one of the task's own
  servers only, OpenBao signs the key for principal `resource-<row id>`, with
  key id `task=<id> resource=<id>`. The certificate holds for 30 minutes or
  until the lease's cutoff, whichever is sooner. The cutoff is 3.5 minutes
  before the lease ends, when the egress drops the server.
- `list_resources`, `release_resource` (`resource_id`: the server, its
  firewall and volume are deleted now), `resource_request_status`
  (`request_id`).

**Pricing.** A lease is billed per started hour: hours = ceil(minutes /
60). The reservation is hours x (server hourly + IPv4 hourly) + hours x
volume GB x GB-month price / 730. For a cx23 in fsn1 for 90 minutes with
20 GB: 2 x (0.0088 + 0.0008) + 2 x 20 x 0.0572 / 730 = 0.0192 +
0.0031342 = 0.0223342 EUR. The monthly figure on approval cards is the
catalogue's monthly prices (5.49 + 0.50 + 20 x 0.0572 = 7.134 EUR).

**Envelope.** A project's envelope is its file's: `envelope` (`monthly_eur`,
`server_types`, `max_count`, `max_lease_hours`, `volume_max_gb`) and `standing`
in `projects/<name>.yaml`, each absent block the policy's `envelope_default` or
`project_default.standing`; a repository no file names takes the defaults. The
gateway reads it from the policy version in force; a change is a commit to the
infra repository. Under the headroom lock, one transaction checks the envelope:
the type, the lease, the volume, the count of open servers, and this UTC
month's resource ledger rows plus open reservations plus this reservation
against `monthly_eur`. Within it, the reservation is a `resource` hold against
the task's and the day's headroom (a refusal otherwise, as for paid tools) and
the registry rows are written in the same transaction. Beyond it, the tool
files an `approval_requests` row (kind `resource`, the spec, the reason,
`monthly_eur`) and answers `pending human approval <id>`. The spec records the
ways the request is beyond (`beyond_kinds`: type, lease, volume, count, month).
A request covers a commission of the same type, at most its lease and volume,
whose ways beyond are all among its own. Asking again finds the same pending
request. An approval admits one such commission for the task (the server row
records `approval_id`, the request is marked `consumed`) and nothing that is
beyond in another way. A denial is answered with the human's note. A task holds
at most 3 pending resource requests; a fourth is refused (`refused_approvals`).
The console approves a request for the task (that one commission); a wider
envelope for the project is a commit to its file.

**Registry first.** The rows are in the table `cloud_resources`: project
`agent`, owner the task, the session, the repository, the type or size, the
purpose, the reservation `hold_id` that groups the commission. They exist
before the firewall, the server and the volume are created, in that order.
Every resource carries the labels `factory=agent`, `task=<id>`,
`project=<owner--name>` and `resource=<row id>`. A failed create releases what
was made; a create whose answer was lost is found by its label or deleted as
unknown.

**Leases and the collector.** The gateway runs the collector on the agent
project every 2 minutes. It deletes resources whose lease ends before its next
pass, unless standing and not released, or whose task is `done` or `failed`.
"Before its next pass" is within the interval plus 90 s, so a lease of N
started hours never lives into hour N+1. Each goes with its whole commission
through the retrying release: server, volume, firewall. The volume waits, 3 s
at a time up to 10 tries, for the server's delete to detach it. A detach the
deleting server refuses, `locked` or a 5xx, is retried. So both billed deletes
are issued within the pass. A pass that takes longer than the 90 s is logged.
It deletes every server, firewall and volume the registry does not know as open
and every primary IP no server holds, and closes rows whose resource is gone.
The collector's interlock (see [the untrusted
runner](operations.md#the-untrusted-pull-request-runner)) guards every pass,
with the cluster nodes from `AGENT_SSH_SOURCES`. Then it accrues: each
resource's started hours not yet booked go to a `resource` ledger row (`ref`
`resource/<id>`) and the task's spend, and come off the reservation, under the
headroom lock. A booking beyond the resource's own share of the reservation
(its reserved hours at its price, as far as the reservation still holds it: a
resource that outlived its lease) is booked in full. Its flags are `COST OVER
HOLD` in the log and an `accrued` audit row carrying it in `over_hold`. Once a
commission's rows are closed and fully booked, the rest of the reservation
returns. factoryd's hold sweep skips resource reservations: accrual books and
drops them. A create whose answer was lost is booked too: a release that finds
it by its label records its id first, and a collector that deletes it as
unknown gives its closed row the id. There are two kinds
(`cloud_resources.lifetime`). A task's commission is `lease`. Promotion in the
console makes it `standing` (`promoted_by`): project-owned, reservation and
lease dropped, out of the task's egress, and no `ssh_certificate` for it
(agents get no SSH to standing servers). Promotion must fit the envelope's
standing block (standing server types, count, monthly EUR over the open
unreleased standing rows' catalogue prices), else 409 and a human raises the
block first. A task can never ask for `lifetime: standing` (refused as
arguments) nor release a standing resource. A console release (`released_by`)
ends the lease now and the collector deletes it, standing or not; a standing
resource counts against the project's standing monthly line, not the task
block's month.

**Reachability.** factoryd reads the live leases from the registry (same
database) every 10 s, reads each task namespace's `worker-egress` and
server-side applies it when it differs from the desired policy. That policy has
one rule item per leased server, `toCIDR <ip>/32` and `toPorts 22/TCP`
together. A lease leaves at the collector's cutoff (3.5 minutes before it ends)
or when the server is released, and an edit out of band is repaired on the next
pass. The sandbox image carries `openssh-client`.

**The SSH CA.** OpenBao's `ssh-client-signer` engine with role `factory-agent`
(user certificates, TTL at most 30 minutes, any principal: OpenBao 2.6.3's
`allowed_users` has no glob). As amended, the binding is the server's
`AuthorizedPrincipalsFile` (its one principal `resource-<row id>`) plus the
gateway signing only for the task's own server. The gateway logs in through
Kubernetes auth role `factory-gateway` with a projected token of audience
`openbao` (`/var/run/secrets/openbao/token`), its ServiceAccount only, and a
policy that may only sign with that role. It re-reads the CA public key hourly.
OpenBao is reached over plain HTTP inside the cluster: Cilium's WireGuard
encrypts pod traffic between nodes. The infra README has the setup commands.

The envelope covers servers with their primary IPv4 and volumes. Buckets are
not offered. Hetzner's Cloud API has no Object Storage endpoint (the agent
token gets 404 on every candidate path). Its S3 keys are made in the console
and reach every bucket of a project.

A server's firewall admits SSH only from the cluster nodes and lets it
out only on 53, 80 and 443, as build VMs. Its egress is not
name-restricted: an agent can reach the internet on those ports through
its server, beyond the sandbox's allowlist, for at most the lease.

## The follow program

`internal/follow` moves the references of the infra tree to the lines of the
two upstream lists, which the schema copy keeps at the tree's root. It is a
pure function over the tree's files: it calls no host and writes nothing
itself. A reference is found by its marker, a comment line directly above the
line that holds the value. In a file whose comments open with `//`, such as
go.mod, the marker reads `// pin` in place of `# pin`:

| Marker | The program writes |
|---|---|
| `# pin <name>` | the image or OCI chart line of that name: `tag@sha256:digest`, else the digest alone, else the line's last scalar as a version |
| `# pin <name>:<tag pattern>` | the same, where lines share a name; `*` stands for one run of digits |
| `# pin chart <chart>` | the version of the `helm` line whose archive is `<chart>-<version>.tgz` |
| `# pin image-of <archive>` | tag: first 12 hex of the `onto` line's sha256; digest: the store's digest of that file-derived image |
| `# pin file <package>` | on the marked line, the version, the URL or the sha256, whichever stands there; a version written `go<version>`, as go.mod's toolchain line writes it, keeps its `go` |
| `# pin copy <package>` | the file the line names is replaced by the store's copy of the file line, checked against its sha256 |

Each of these stops the program with its file, line and key:

- a value that fits no shape
- a key with no line or several
- a marker outside every part or in two
- a marker in a part with `by_hand`
- an unmarked `sha256:<64 hex>` (outside a part with `by_hand`, a copy, the
  lists, `factory/projects/`, an all-zero placeholder and a reference into
  `git.aisoftwarefactory.world/sf/`)
- a value that is newer than the list's


The project file's `parts:` lists the parts in the order of their moves. The keys of a part:

| Key | Meaning |
|---|---|
| `name` | the part's name |
| `paths` | files or directories; every marker under them belongs to the part. Needed unless `by_hand` is set |
| `notes` | the https address of the maker's release notes, which the card links |
| `needs` | a part above it that moves first: while that part is behind, this one waits |
| `data` | the smallest version step after which only the guard's way back undoes a failed move: `patch`, `minor` or `major`. The factory makes such a move under a pause, with a backup first and a restore after a failure. A part that stores data names the step that can change it. `patch` names every version step, for a part such as Flux, which cannot apply its own revert once it is broken. Leave `data` out for any other part. A new digest under the same version is no step. A digest or a tag that is no version counts as one. The step is read from the pins that move: a chart's patch that carries a new minor of its app counts as a patch, unless the app's image has a pin of its own in the part |
| `restore` | `proven` once a restore of the part's data was proven on a trial cluster. Without it, the factory makes no move that `data` names |
| `node_job` | `true`: the job `node-update` carries the version to the nodes. The part's name is `talos` or `kubernetes`, and all its pins move to one version |
| `by_hand` | `true`: a human moves the part by the runbook. Its paths may hold digests with no marker, and they may overlap |

`factoryd follow [-w] <dir>` prints for each part what is behind and which
files it would write, and writes them with `-w`. The store is read with
`REGISTRY_USER` and `REGISTRY_PASSWORD` (`FORGEJO_PUBLIC_URL` names it);
without a login the digest of a file-derived image stays as it is and no copy
is fetched. `factoryd follow check <dir> [--base <dir>]` is the infra
repository's check before a merge. Every marker is well formed and in one part,
no digest lacks its marker, and each marked value that differs from `--base`'s
is exactly its list line. A part may stay behind; the last line counts the
references behind. The check reaches no network, so it proves a file-derived
image's tag and a copy's sha256, and leaves the digest to the store test.

## The sorter of the infra repository

The repository that `risk.objects.repository` names describes the cluster, and Flux
applies its `main`. A path does not tell what such a change does, so the policy gate
compares the cluster's objects. An object is one item of the cluster, such as a job or a
network rule, and its name is `<namespace>/<kind>/<name>`.

1. The gate clones `main` and merges the pull request into it, in a directory of its own.
   A head that is not the checked commit is a moved head, and the gate starts again on it.
2. `factoryd objects facts` builds the objects of both trees (`internal/render`). It starts
   at `risk.objects.root`, builds each Flux part that applies this repository, and then
   each Helm release with its chart, its values and its `postRenderers`. It reads the
   charts from the store `risk.objects.store`, whose public organisations need no login.
   It does not check the values against a chart's `values.schema.json`, since a schema can
   name a file or an address. The build runs in a child process, which gets no secret of
   factoryd and ends itself after 90 s. Its parent reads its resident memory every 10 ms
   and ends it at 384 MiB. So the bound of memory holds under every container runtime
   (`internal/render/child`).
3. Each field that differs is one **fact**: a type, the object, the field, and the value
   before and after. The types are a closed list (`internal/render/facts`). A changed file
   that builds no object is a fact too, and so is an object that another Flux part applies
   from now on, since the old part can delete it. A change has 200 facts at most: the last
   one then counts the rest.
4. An entry of `risk.objects.harmless` takes a fact away when the two values pass its
   `when`. `amount` passes from the old value up to 4 times the old value. `seconds` passes
   from the old value up to 60. No entry covers an object of `risk.objects.base`.
   A chart's `checksum/` annotation is a hash of its values or of another object. Beside
   another difference in the objects of the same Helm release it is no fact. Alone it is one.
5. One fact that is left raises the change to the class with `second_audit: true`. A fact
   on an object of `risk.objects.human` raises it to `policy`. A stricter class of a path
   stays.

A tree that does not build goes back to its writer with the error, and the class is the
one with `second_audit`. Code does not see a value from a Secret, a value that Flux fills
in after the build (`postBuild`), or an object that a chart reads from the cluster. A change
of such a reference is a fact of the type `changes-unseen`, and a part with `postBuild` has
no harmless change.

`factoryd objects check <dir> [--no-charts]` is the same build in the check of a pull
request, in a child process with the same bounds. It refuses:

- an entry of `human`, `base` or `alerts` that names no object,
- a Deployment, StatefulSet or DaemonSet that `programs` does not list for its namespace,
- an object of a file in `base_files` that `base` does not hold, and an entry of
  `base_files` that names no file,
- a YAML file of the class `high` that no build reads, such as a manifest under `k8s/` that
  no `kustomization.yaml` names.

`FORGEJO_URL` is the address of the store. Without the charts, the first refusal is left out.

`risk.objects.rules` are the path rules of this repository. They take the place of
`risk.rules`, which hold in every other repository. The first rule that matches a path
decides.

## The move of a part

A project with `parts` and a pull-request routine of `pass: update` moves its cluster
with cards. The finder of the update files one card for each part that is behind the
upstream lists, and one card runs at a time, so a failed test has one cause. The finder,
the turn, the budget and the drops are those of every update
([Operations](operations.md)). No session works on such a card, so the project may run
no agents. Its source is `part`.

Three terms:

- The **test** of a move is what the factory checks on the cluster after the merge.
- The **canary** is a small card on the project `canary` (repository `canary/canary`).
  An agent writes one line into `canary.txt`, and the pull request goes through every
  gate. Its merge proves that the cluster still runs sessions, checks and merges.
- The **pause** stops every project: no session, no CI job, no gate's pod and
  no pod of the factory's own upkeep starts, and no card merges. The upkeep is
  the update, the scan, the copies into the store and the code review. What
  runs ends by itself. Two things go on: the cards and CI jobs of the project
  `canary`, and the CI jobs of the project that owns the parts, since the move
  waits for the checks of its main. A card that waits says "waits for the
  update of forgejo, card
  #40: no session, check or merge starts until it ends". A card whose checks the pause holds back
  loses no time of its checks' bound. Forgejo cancels a job that waited for a runner for 24
  hours. Such a job runs again once the pause ended, when it was cancelled under the pause or
  within an hour after it. A routine or an update card whose pod the pause holds back spends no
  attempt: its workflow waits for the end of the pause and starts the step again with its whole
  time.

The finder files no card for two kinds of part, and its report names both. One
is a part whose `needs` is behind, the other a part whose move can change
stored data while `restore: proven` is missing ("waits for its restore proof").

One project at most may have `parts`, since the pause and the ConfigMaps name no project,
and the configuration is refused without the project `canary`.

The card's run (`internal/taskflow/part.go`, `internal/upkeep/partmove.go`) does this:

1. It opens the pull request on the main of that moment. The card fails when the store
   lacks a reference, or when the project `canary` is not ready. A move of the part
   `kubernetes` also fails while a node runs another Talos than the one that main names, since
   `node-update` would wait for that node. The next run tries it again. No move of the nodes starts
   either while `retry_after` in the state of `node-update` lies ahead: the job starts nothing until then.
2. It waits for the checks of the pull request. Red ones run once more. When they are red
   again, the version is dropped, unless they are red on main too.
3. It starts the pause for a move that can change stored data, and for each move of a part of
   the base layer. The base layer is what all else stands on: the nodes, the network, the disks,
   the database, Forgejo. `BaseParts` in `partmove.go` lists its parts. Then it waits until no session, no CI
   job, no gate's pod and no pod of the factory's own upkeep runs. After 4
   hours the move is put off: the card closes, and the next run files it again.
   After three put-off nights in a row the wait is 8 hours. The pause ends none
   of them. A human who closes the card ends the wait and the pause at once.
4. For the same moves it then asks `part-guard` for a fresh backup and waits 75 minutes at most. The
   backup holds the part's own data and three pieces for a new cluster: a base backup of the database,
   Forgejo's repositories and a snapshot of etcd, the store of the cluster's own objects. It stops
   nothing. New sessions and checks wait until the card ends. When the backup fails or is late,
   nothing merges: the card ends failed with the guard's reason, the pause ends, no version is
   dropped, and the next run tries the move again.
5. `factory-gate` approves the pull request and `factory-merge` merges it, at the files that the factory pushed and no others.
6. For a part with `node_job` it waits, up to 6 hours, for the job `node-update`. The move is
   done when `done_<part>` in the ConfigMap `node-update/state` equals the card's target
   version, and failed when `failed_<part>` equals it. The parts are `talos` and
   `kubernetes`. A job that stopped by itself, as on a node that it cannot drain or one that a
   human cordoned, names the stop in `stopped`. When it has read the new version (`seen_<part>`),
   works on no node and keeps that stop for 5 minutes, the wait ends and drops no version: the next run tries the move again.
7. It tests the cluster. The project's chain must be green on the merge commit, or on a
   later commit of main that holds it, within 30 minutes. A CI run that failed while the
   part restarted runs again once first, when the dependencies answer or 10 minutes after its
   end. When Forgejo refuses that re-run, the check counts for nothing here and main's repair
   card names it. A red context fails the move at once. The dependencies must answer
   (object storage, provider API, Forgejo, Postgres, Temporal, OpenBao). The canary must
   merge within an hour. A part with `node_job` files none here, since the job has a
   canary for each node. After 10 more minutes the dependencies must answer again, no alert
   that the project's namespaces raised since may count, and the platform may have ended
   no session. An alert on a condition counts when it still fires. An event, such as "Job failed",
   tells what happened and not what stands, so the alert intake decides on it, and it counts
   when the intake filed its card. The failed run of a CronJob waits for the next run, 12 minutes at
   most, and the judgment waits for that word, until 14 minutes after the alert was raised. The pause
   stands until then. An event still undecided at that time fails the move. One that the intake judged noise does not
   count, nor one whose card it closed again, nor one that joined the card of an alert from before the merge.
   The card of an event names the move in whose time it fired. After a return it closes by
   its own rule, for a CronJob once a run on the old version completed. The time counts from the merge, for a part with `node_job` from the end of the
   job.
   An alert that was open before does not count, and neither does a dependency
   that did not answer just before the merge, nor an alert with the label `provider: "true"`
   or `no_change: "true"`.
8. When anything fails after the merge, the factory puts the old versions back. It has
   `part-guard` restore the backup if it made one, before it reads Forgejo, which may be the
   broken part. Then it reverts the merge on main by a pull request that lands as the move's own did, waits until `part-guard` has let Flux go
   on, 40 minutes at most, and waits until the chain is green. The
   card ends failed, and the version is dropped: the update tries it once more after another part
   moved, then it waits for the part's next one.
   A move that never merged drops nothing. A session that the platform ended returns the
   move and drops nothing either, since the cause may be another one: the next run tries it
   again.
9. When the return fails, a human decides on the card: "Merge the revert" tries
   the return again, and "Keep the change" ends the card. Until the card ends,
   no other part moves. "Keep the change" is no answer once main holds the old
   version or the old data is back, nor after a return that broke off, which
   may have put either back. Then the return is the one way on, and the
   question says so.

How the pause ends:

- **A move of stored data.** `part-guard` let the move go when neither `touched` nor `held` in its
  state names the card. One function (`letGo`) reads that, and every end of the card asks it first:
  a good judgment, a return, "Keep the change" and a close. While the answer is no, the pause
  stands. Once the ask fits, the card waits 40 minutes at most for the guard: two of its runs, and
  the 30 minutes that it gives Flux. Then it asks a human. So no card ends while Flux is stopped.
  A slow Flux or a state that nobody can read takes no good move back: only `touched` does. A run
  that starts again asks too, also when it finds the card closed. When nothing merged and the guard
  still names the card, "Merge the revert" restores the backup and writes `reverted`.
  An ask whose deadline
  passed with no answer is written again, since the guard ignores one that is a day old.
  The guard refuses `ended` and `reverted` while a failed restore left the old data in place: Keep
  is no answer then, and "Merge the revert" asks for the restore again.
- **Another part of the base layer, such as Cilium.** Nothing restores data there and no node moves,
  so the pause ends with the card, or before a human is asked about a return that failed.
- **A part with `node_job`.** Nothing restores data there, so the pause ends with the work on the
  nodes, before any question to a human. The job drains and restarts a node also after it wrote
  `failed_<part>`. The wait ends when `phase` was empty or `idle` for 5 minutes and one more thing
  holds: main names the old version again, or the job wrote `done_<part>`, `failed_<part>` or
  `stopped`. Without that, an idle job may start the next node later. An idle `phase` and `stopped`
  count only once `seen_<part>` equals the version that main names, or the job ended with that
  version: before that, both tell of an older one. The 5 minutes stand beside that, since a run
  writes `seen_<part>` first and clears an old stop after it. 6 hours after the merge the
  wait ends all the same, and a human reads on the card which node the job works on. The end of
  the pause is a step of its own after the wait, whatever the wait came to. Only the pin goes
  back: the job takes back at most the node that failed, and Kubernetes never. So the end of the
  card names the nodes that run the new version.

No alert on a condition reaches a human or an agent while a part moves. The alert intake holds
each new one of every namespace from the start of the pause, for a move without one from the
merge, until 10 minutes after the card or its pause ended. An alert that cleared by then is
noise, and one that still fires files its card. The code that holds the alerts of a rollout does
this too (`windowAt`). While a card without a pause waits for a human, nothing is held. One
query (`movesSQL`) says when a part moved, for the alerts and for the checks that run again.

An event, such as "Job failed", tells what happened, so it files its card at
once, also during a move. There is one exception. A failed Job of the machinery
that this move uses belongs to the move's card and files nothing in that time
(`ownJob`). For a part with `node_job` that is each Job in the namespace
`node-update`. For a move that waits for a backup it is each Job in the namespace
`part-guard` or with a name that starts with `part-guard-`. A stop of the other
one files its card, since the move does not read it. Outside a move, such a Job
files its card too and the card stays open as long as `stopped` in the state of
its namespace names a stop. Each later run of a stopped job succeeds and does
nothing, so it proves nothing.

The pause holds each merge at the merge itself (`gates.Merge`), so a roll and a card that has
its turn wait too. It does not hold the factory's own small pull requests that no card's gates
merge, such as an image pin.

To roll out a release that changes the keys of `parts`, the values of one, or the allowed `tokens`, and to go back from it:

- Out: first commit the new keys and values and `projects/canary.yaml` to the infra repository. The old factoryd refuses them and keeps its version. Then roll the code: the new factoryd starts on that commit.
- Back: first revert that commit in the infra repository. The new factoryd refuses it and keeps its version. Then roll the code back: the old factoryd starts on the revert.
- A factoryd that refuses the stored version and the head does not start, and its last log line names the file and the key.

The card stays in review until the test is over, also after its merge. Each step is a
`part_step` event on it.

`part-guard` is a CronJob of the infra repository, since factoryd has no rights
on the platform. The two talk through ConfigMaps. factoryd writes
`factory/part-move`: `id` (the card), `part`, `phase` and `deadline` (UTC). The
guard answers in `part-guard/state`: `id`, `deadline` (of the ask that it
answers), `phase` and `why`. It writes the id of a move into `held` before it
stops Flux for the restore, into `touched` before it stops the part, and into
`restored` once the old data is back. On an ask that ends the move it empties
`touched`, and it empties `held` once Flux runs and applied main. After a
restore only `reverted` fits, so the end of a card never writes `ended` over
restored data. After factoryd wrote `ended` for a move it judged as good, a
`touched` with the move's own id says that the guard's deadline came first. The
pause stands and the move goes back like any failed one.

| `phase` of the ask | What the guard does | Its answer | At the deadline |
|---|---|---|---|
| `backup` | makes the backup, while everything runs | `backed-up` or `failed`, and the card gives its `why` | it ends by itself (75 minutes) |
| `merge` | lets Flux apply the new version | none | it restores the backup, since no verdict came (3 hours after the merge) |
| `restore` | restores the backup now, or for a part that stores nothing says so and holds nothing | `restored` or `failed`, and the card gives its `why` | the factory asks a human (75 minutes) |
| `reverted` | empties `touched`, starts Flux again and empties `held` once Flux applied main: main holds the old version | `failed` when the restore did not end | the factory asks a human (40 minutes) |
| `ended` | the same as `reverted`, and restores nothing: the move is over. Each data move ends with it or with `reverted` | `failed` when the old data is back | the factory asks a human (40 minutes) |

A move of the base layer that cannot change stored data gets the ask `backup` alone. Its way back is
the revert, so no deadline restores anything, and the guard holds nothing for it.

`part-guard` has no way to the nodes, so the job `node-update` makes the etcd snapshot. It reads the
running backup in `part-guard/state` and answers with `snapshot_for` and `snapshot` in its own state.

The job `node-update` asks for its canary the same way. It writes `id`, `node` and `target`
into `factory/node-canary-request`. factoryd files one canary card for each `id`, pinned to
that node, which may be cordoned, and writes `id` and `result` (`proven` or `failed`) into
`factory/node-canary-result`. The canary is proven once it merged and the cluster ran each
of its sessions on that node. It has 3 hours. The pin is an event that only factoryd
writes, and only a card of source `canary` is read for one. factoryd may write these three
ConfigMaps by name and no other.

`hold` in the lists is a human's edit. A line with `hold` never moves, and the update
names its newer version in its report.

## Routines that run on demand

A routine without `schedule` runs on demand: only Run now starts it, on its card's
drawer or through the chat's `routine_run`. No clock, merge count or event starts it.
Its schedule reads "on demand", its Next row is empty, and it offers no Skip the next
run. `missed` is refused, since it is a cron trigger's rule.

## A run that fails

A routine's run is tried five times, about two and a half minutes of backoff, then it
ends failed with the error's words, and an error that cannot heal ends it at once. Its
failure files one human card that names the error, on the project's repository, a
routine of policy.yaml's on the configuration repository: "The routine <name> failed:
fix its cause, then run it again?" While that card waits, a later failed run files none.

## The scan routine

policy.yaml scans main of every project for known vulnerabilities with a report
routine of `pass: scan`. A project file refuses one: the scan is a pass over every
project. A project whose `model_alias_target` is `scripted` is not scanned, since no agent
of it can answer the scan's card: the run's note names it. `brief` and `while_open` are
refused, since the routine files no card of its own. What a run does is in operations.md,
"The daily vulnerability scan". A project file's `accepted_vulnerabilities` names the ones
a human accepted, each until a day.

```yaml
routines:
  - name: vulnerability-scan
    title: Scan main of every project for known vulnerabilities
    schedule:
      - cron: "30 4 * * *"
    files: report
    pass: scan
```

## The agentdoc routine

A project file regenerates the agent context map and the card flow with a report
routine of `pass: agentdoc`. The project must name its document repository
(`chat.doc_repo`), and factoryd must hold the docs writer's token
(`FORGEJO_DOCS_TOKEN`); without it a run fails and names the token. `brief` and
`while_open` are refused, since the routine files no card. The code project runs it on
demand:

```yaml
routines:
  - name: agent-map
    title: Regenerate the agent context map and the card flow
    why: The map and the card flow are generated from the code and the live configuration, so a design repository that lags them shows a shape the factory lost.
    files: report
    pass: agentdoc
```

One run does this:

1. A pod runs `agentdoc -check -result` over the code factoryd was built from, the
   document repository's map and card flow, and the configuration in force. The pod
   holds a read token of the bot and reaches the in-cluster Forgejo alone.
2. Some lines move with every commit: the code SHA, the policy hash, a
   permalink's line. If the map and the card flow differ from the regeneration
   only in these, the run ends as `no change` with the line `the map and the
   card flow are current`.
3. Otherwise the pod's log hands back each file the regeneration writes that differs
   from the committed one, and the map's files it drops. factoryd commits them onto the
   document repository's default branch in one commit as the docs writer, with the
   subject `agents: the map and the card flow regenerate at code <short sha>`. A file
   the branch holds already stays out of the commit.
4. The run ends as `reported` and tells the inbox the count of files and the commit.

A regeneration fails, and ships nothing, when an agent's own prompt names in
backticks a word that its request does not carry. The word is then no tool, no
field of a tool's schema or of a JSON message, and no value of a field. A
quoted example line is not read. The tests of `cmd/agentdoc` and the check-in's
moments hold the same rule at each commit.

## The code-review routine

A project file reviews its own code with a report routine of `pass: code-review`.
policy.yaml refuses one. `brief` and `while_open` are refused: the routine takes no brief,
and its run always goes on, since its comparison holds itself while its review card is
open. Four settings belong to this pass alone and any other pass refuses them:

- `stages`: a list of `numbers`, `findings` and `comparison`. Absent: all three.
- `factor`: a number above 0. Absent: 2.
- `starts`: a list of non-empty names. Absent: every number the comparison can compare.
  The comparison examines only the numbers with these names; a name that matches nothing
  is no error.
- `cleanup`: `ask` or `start`. Absent: `ask`. See the stage `comparison`.

The stages run in the order `numbers`, `findings`, `comparison`.

```yaml
routines:
  - name: code-review
    title: Review the code
    schedule:
      - cron: "0 5 * * *"
    files: report
    pass: code-review
```

### Hiding a number from the page

The project file can hide numbers from the section "Code" of the metrics page:

```yaml
code_page:
  hide: [comment_ratio, growth]
```

`hide` is a list of names. Each name is not empty and no name stands twice. A name that
matches no number is no error, so a project can hide a number that its check does not
print yet. A hidden number is still measured and stored. The tool `code_stats` still
gives it, and the stage `comparison` still examines it. Only the page does not show it.

A measured number has the name that `bash check measure` prints for it, for example
`comment_ratio`. The rows that the factory computes itself have these fixed names:

| Name | Row |
| --- | --- |
| `churn` | Churn |
| `hotspots` | Hotspots |
| `together` | Files that change together |
| `alerts_reverts` | Alerts and reverts / 100 cards |
| `alerts_reverts_by_dir` | Alerts and reverts by directory |
| `cost` | Cost, median card |
| `cost_by_dir` | Cost by directory |
| `failed_checks` | Failed checks / card |
| `failed_checks_by_dir` | Failed checks by directory |
| `refusals` | Refusals for each structure rule |
| `growth` | Growth / week |

The link to the decision log of a project with an architect is not a number and stays.

One run of `numbers` does this:

1. A pod on the project's own sandbox image fetches main with its whole history
   and prints `git log --first-parent -m -M -z --numstat`. It covers the
   commits after the newest one the store holds, or all of them for a first
   run. The pod holds a read token of the bot, reaches the in-cluster Forgejo
   alone, and has 2 CPU, 2 GiB and 20 minutes.
2. factoryd stores each file change of the output once. A malformed output stores
   nothing and fails the run with the parser's message and the project's name. A path
   that is not UTF-8 is malformed.
3. When the `check` script names the mode `measure`, the pod runs `bash check measure`
   on the head of main, unless the store already holds the numbers of that commit. A
   script that fails, runs past its 600 seconds or prints what the parser refuses fails
   the run, which is not tried again, with the last five lines of its error output.
4. The report line is `numbers: N file changes of M commits stored` or `numbers: no
   change`.

A run ends as `no change` unless a stage filed a card, with the lines of its stages as
its note. A card of `findings` ends it as `reported`, a card of `comparison` as `filed`.

### The stage `findings`

The stage runs the deep analyses of the project's check script and files a card for each
new finding. It uses no model.

1. A second pod, with the same image, token, egress and limits as the one of `numbers`,
   fetches the head of main with one commit of history. When the first five lines of the
   `check` script name the mode `deep` in `# modes:`, the pod runs `bash check deep` with
   a time limit of 900 seconds and an environment of its own. The script prints one SARIF
   2.1.0 document. Without the mode the report says `findings: the check script has no
   mode deep`.
2. factoryd reads at most 1,000 results. A result's identity is its rule, its
   file and its fingerprints; the same identity is the same finding in every
   run. Each of these fails the run: a document that is not valid, a result
   without a rule, a result that is not UTF-8 or holds a NUL byte, a script
   that runs past its time and a script that fails with no document. The
   failure names the project, the cause and the last five lines of the script's
   error output. The run is not tried again. A result may name its rule by
   `ruleIndex` into its run's `tool.driver.rules`.
3. A finding that is new gets one card for an agent, titled `Finding: <rule> in
   <file>` with the rule and the file cut at 120 bytes each. A run files at
   most five, in the order of the document. A new finding past the five is not
   stored, so a later run files it. A known finding files nothing and moves its
   last-seen time.
4. A finding is corrected when a complete document no longer holds it: its row goes, and
   when the same finding comes back in a later run it is new and gets a card. A document
   is complete when the script exited with 0 and the document holds fewer than 1,000
   results. Any other run corrects nothing.
5. The report says `findings: N new, K cards filed, M known`, or `findings:
   none`. It adds `, C corrected` when it corrected any and `, bash check deep
   exited with X` when the script failed after it printed a document. The cards
   do not hold the routine: only the review card of `comparison` does.

### The stage `comparison`

The stage compares the numbers of the project now with their base and files one card when
a number is clearly worse. It uses no model.

1. It examines the three values the factory computes itself, each over the 28
   days before the run: `alerts_reverts` (alerts and reverts per 100 merged
   cards), `cost` (the median cost of a merged card, EUR) and `failed_checks`
   (failed check runs per merged card). It also examines every project-wide
   number of `bash check measure` whose `better` is `lower` or `higher`. Lower
   is better for the three values.
2. The base of a number is its value stored with the last review card of the project. With
   no review card yet, it is the value 30 days before the run. A number with neither is
   skipped.
3. The usual monthly change of a number is the median size of its change over
   30 days. The factory reads it at the run and at every week before it, up to
   52 weeks, wherever the number has a value at both ends. A number with fewer
   than 3 such changes has too little history and is never clearly worse.
4. A number is clearly worse when it moved in the bad direction by more than
   `factor` times its usual monthly change. A usual monthly change of 0 counts:
   any move in the bad direction is clearly worse. A value of the factory's own
   needs 5 merged cards in those 28 days, and `alerts_reverts` and
   `failed_checks` need 5 events too. With fewer, one event moves the value too
   far, and it is not clearly worse. Its base needs 5 merged cards too: a
   stored base with fewer, or stored without their count, gives way to the
   value 30 days before the run.
5. Nothing worse: the report says `comparison: no number is clearly worse (N examined, K
   with too little history)`, or `comparison: no change` when no number was examined, and
   nothing is filed.
6. Something worse: one card titled `Code review: N numbers got worse`. Its
   text names each number with its base, its value and its usual monthly
   change. It names the up to five places that carry each number most, a place
   being a directory or, for a number measured per file, a file. For the first
   eight of those places it says what they cost over 28 days (alerts and
   reverts, median cost and failed checks of a directory, hotspot files). It
   also names their candidates for unused code and the scope for a cleanup. It
   has at most 60 lines. With `cleanup: ask` the card is a human card in Needs
   you with the usual answers, and the answer "Have the factory do it" files
   this text as the card for an agent. With `cleanup: start` the text is filed
   at once as a card for an agent. The values of all examined numbers are
   stored with the card as the base of the next comparison, so closing the card
   with any answer files no second card for the same values.
7. While the review card of the routine is open, the stage files nothing and reports
   `comparison: held, the review card #N is open`; the stage `numbers` still runs.
8. A project with no stored review card gets one more line in its report: the cards the
   rule would have filed at each weekly point of the past 52 weeks, with their dates.
