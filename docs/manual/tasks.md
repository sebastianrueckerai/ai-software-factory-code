# Webhook intake (task 42)

`POST /webhooks/forgejo` (`internal/intake/intake.go`) turns Forgejo
issue, comment and review events into task rows and intake events. The
sender is a repository webhook on the code repository (JSON, all
issue and pull-request event groups, target
`http://factoryd.factory.svc.cluster.local:8080/webhooks/forgejo`,
signing secret = key `secret` of secret `factoryd-webhook`). It lives in
Forgejo's database, so a restore carries it; a new secret must be set on
both sides.
`X-Forgejo-Signature` (hex HMAC-SHA256 of the raw body, secret
`factoryd-webhook`) is checked with a constant-time compare before the
body is parsed at all; a bad or missing signature is a 401 and only the
event type is logged, never the body. Every issue becomes a card on the
track its labels ask for (`internal/factoryd/planning_tracks.go`),
idempotent per (repository, issue number): redeliveries and later relabel
events on the same issue find the task already linked. Whoever files a
card sets its track, plan or direct, and no card is filed undecided: the
schema refuses an agent card without one (`tasks.track`, constraint
`tasks_agent_track`). The track rule is fixed in code, the same for every
process:

| labels | card |
| --- | --- |
| `human` (wins over the rest) | a person's card, `waiting-agent` until its case's face, no agent run, no track or process on the row |
| `agent` or `bug` | direct |
| `plan` | plan where the project's process has a plan track, else no card |
| `backlog` or `improvement` | no card: the issue holds an interest until a writer's label commits it |
| none of these | direct |

A direct or plan card is queued at the branch head with its track's class
as its capabilities, its row keeps its track and its process
(`tasks.track`, `tasks.process`), and its workflow starts under the work
bound (the admission below). An issue that files no card is read again by
every label event and every heal pass: a writer's `agent` or `plan` label,
or the removal of `backlog`, files it then, its author still the poster.
A label event moves no card's track, and only retries a queued card's
workflow start that failed. The filer decides a card's track: the project
agent when it files, the planner for its cards (always direct), code for a
routine, roll or alert card, and a human by a track label. An issue with no
track label is a direct card whose track is open where the process has a
plan track (`tasks.track_open`): the track step decides it before its first
session, and nothing decides it again. A running direct card
turns plan-track only through `BecomePlan` (signal `to_plan`, change id
`direct-to-plan`), which the track step and the signal both use, between
sessions: the card keeps its row and its issue, takes the plan class, and
its issue gets the `plan` label in place of `agent`.
An issue whose reproduction command breaks the sandbox rule files a
person's card instead, which asks the poster to file it again with a
command that keeps the rule. Forgejo 15 applies whatever labels its
new-issue form posts, from any account (checked on 15.0.9: an account
with no access filed issues with a template's label, with smuggled
`agent` and `improvement` label ids, and with a label and no template;
all three kept their labels, while the API drops a non-writer's labels
and refuses its later label edits with 403), so from an outside account
intake reads only `bug`, `improvement` and non-track labels: `agent`,
`plan`, `human`, `priority/*` and `severity/*` count from writers only,
and intake takes them off an outside account's new issue. The task
keeps its author and whether they could write the repository then
(`tasks.author`, `tasks.author_writer`); an API task is the
bot's, as a writer. The day cap bounds the spend; there is no per-author
limit. The heal pass reads every open issue of every active project (a project
file, and for `objects: factory` a registration that has run), the
factory's own two repositories included. The issue templates in
`.forgejo/issue_template/` (`bug.yaml`, label `bug`, with a reproduction
field rendered as the `repro` block; `improvement.yaml`, label
`improvement`) are what every factory-managed repository carries; their
labels must exist in the repository, which factoryd ensures (the boot
labels below) for every project. An issue the bot user
(`FORGEJO_BOT_USER`, default `factory-agent`) filed with no task linked
is ignored, as are its comments and the pull requests it closed itself,
so the factory's own status updates never create a second task or a
stray signal; a bot issue with a task row (a plan's card) takes its
label events like any other. `POST /tasks`, SigNoz alerts, the roller,
the routines and the factory's own pull requests file a Forgejo issue
through `FileAgentTask`: a direct card of the project's process, so every
task — API-created or webhook-created — has exactly one linked issue. A
roll and a factory pull request's card take the direct track's class, no
process of their own, and run outside the work bound.

The work bound (`BoundedWorkflows`) is the one admission step every start
passes: a queued card starts only while fewer than its project's
`work_in_progress` cards hold a slot and fewer cards hold a slot, over
every project, would leave no room on the nodes for its session pod (below), no human's hold keeps it, every
card it depends on is merged or done (or one ended closed, which its workflow takes
to a human unless a replan of its plan carries its work on), its project's month budget has headroom, and its project's main is not red
([Gates](gates.md)). Otherwise it
stays queued, holding no slot.

A human holds a queued, `waiting-deps` or running card with "Put on
hold", under the opened card's head, or the chat's `hold_card`: a
reason the board shows, and an optional release card, any card of the
same repository of any plan but not a plan itself, which is `done` once
it files its cards, before their work lands. A release card that already
waits on the held card, through its dependencies or another hold, is
refused: both would wait for ever. The held card gets no work slot, and
its dependency wait asks nothing, until the human releases it ("Release the hold",
`release_hold`) or its release card is `merged` or `done`. On a running
card the session stops now and keeps its work, and the card waits in
Queued; after the release it goes on from its saved work, ahead of the
cards that have not started. A card in review, closing or merged, and one
that waits for an answer, takes no hold from a human: it is refused with its state and
the action that fits. The factory itself holds such a card, and a running one without
a stop of its session, when a revert took the work it builds on off main
([Gates](gates.md)). A card held in review holds no work slot. A card on hold takes no turn in the merge queue and does not
merge. The hold
follows the release card's work into a retry or a successor, as a
dependency edge does. A release card that ends `failed` or `closed`, or
that a cut turns into a plan, releases nothing: the card stays held and
its waits line names the release card, its plan, how it ended and the
ways on. For a release card that failed, a retry of it
comes first, since its retry takes the hold over. A release of the hold,
or a hold on another release card, comes next. A closed one leaves these
two. A release card's end `failed` or `closed` is told once too: its end
records `card_hold_stranded` on each card its hold keeps, and the inbox
of each human the project tells gets one inform, at needs-you, naming
the held card, the release card, its plan, how it ended and the same
ways on. A hold released, or taken over by a retry's card, before the
poke goes out tells nothing. It opens no case and asks no rung. A card that ends, or moves to the human lane, takes its
hold with it, and its `card_hold_ended` row names the move. "Release the
hold" refuses a card that no hold holds.

Every revision of a plan keeps the key of a held card, whoever asked for
the replan, and the card takes the entry the revision gives that key. The
planner's `plan_drop` of a held card is refused, naming the hold and
what fits: when the plan no longer needs the card, ask in a question of
the revision that the human close it or press "Release the hold" on the
opened card. Once the human closed it, the next draft holds it no more:
its key is spent. The planner's record of the plan's cards shows
each held card's hold.

A held card parked in Queued or `waiting-deps` owns no wait, so no queue
or dependency flag opens a case on it. A held card that still runs or is
in review keeps every monitor flag, since it holds a slot and can hang.
Rungs 0 to 2 neither start nor close a held card: the hold is a fact of its
cases (`hold`, and `plan_hold` for a held card of the plan, read through
the successors its cards were cut into), and the action table refuses
their resume, continue, handover, successor, close and replan of the card
itself, and a restart_plan of a plan that holds a held card, naming the
hold and what fits the rung there: the case's note or settle where the
table offers them, and the hand-up. A rung's statement lists each as not
offered with that reason, and a hold that could not be read refuses them
the same way. Their other answers, a note or the retry of a
failed dependency among them, go through. Act records a rung 2 answer as the project agent's
(`factory-chat`), never as the human whose turn woke it. The chat sets
and ends a hold only on the human's press.

A card that ends or parks on a person or its image frees its slot and
its room, and the pull walks the queue's line over every project; the
heal pass re-derives the same admission every minute. The line holds the
never-started cards that wait for a work slot by when each began to wait
(`queue_since`), then every other queued card in filing order. A
never-started card waits while a card ahead of it in the line waits for a
slot that its project's `work_in_progress` and the nodes could give it now,
whatever its project: the room on the nodes goes to the card that waited
longest. A card of a project whose slots are all held is ahead of no one,
and waits for its own count, its reason naming no other project's card.
The reason names the card ahead, "#N" of its own project and
"owner/repo#N" of another, and the face of a card behind it reads
"waits for #N to start first" or "waits for owner/repo#N to start first".
The face counts no cards ahead: its place in the line is not how many
start before it. An older card the nodes cannot take
now (a coding step's 4Gi) is passed by a newer one they can (a planner
step's 1Gi) only where the newer one takes none of the room the older one
waits for. The newer card's pod goes to the node with the most memory free among those where it
takes none of that room, and the pod is pinned there: a node that could
not hold the older card's pod even with no work pod on it, or one that
leaves the older card's pod some node once the work pods it waits for have
ended, the CI runners' pods and the session pods no smaller than it. Every other pod stays where it is, the smaller session pods too, and
so do the pods not on a node yet and those promised. When every node with room for
the newer card would take some, it waits behind the older one, its reason naming it, and the older one keeps
its own reason, the room it waits for. So no stream of small cards keeps a
large one out: they run where it would not, and the first room that fits
it is its own. CI jobs and cards that wait for room stand in one line by
when each began to wait: a card by its `queue_since`, a job by the first
poll that saw it waiting, a time the store keeps (`ci_job_waits`) while the
job is listed waiting, so a restart of factoryd keeps its place. The repair
card of a red main (source `mainfix`) stands first in this line, before every
waiting card and every CI job except main's check. No card of its project
merges before it. Its CI jobs wait by their own time. A runner pod takes room ahead of the cards that
wait for room since before its job only by the same rule, and else waits
in a queue; a card passes the jobs that the spawner's last poll found no
room for and that waited longer only so too, else it waits with
"N CI jobs first" in its reason, and its face reads "waits for N CI jobs
to start first", counting no card ahead of it. A CI runner pod that ends wakes the cards
that wait for room at once, as a card's end does (`PullRoom`), not at the
next heal pass. A newer card that fits no node now waits for room, behind no such
card. A card whose session pod no untainted node could hold even empty
waits for nothing: it is admitted, takes no room as a holder, and
its pod goes Pending, so after three sessions in a row that never started
it asks a human (`pod_never_started`, naming what the pod waits on).

A card whose run waits on a case that a rung holds (the check-in, the
architect or the factory agent; not a case beside its run: a monitor
flag, a merge approval, a plan's criteria or question) holds no slot
while it waits, as a card at the human does: it has no pod, and the
project's count leaves it out, so the heal pass's next sweep gives the
slot to the next card in the line. When the case ends, its card is back
from a wait (`resumed_at`, the case's end) and holds no slot until the
bound grants it one again.

A card back from a wait (a human's answer, an approval, a dependency, a
room given after a cap, a case a rung answered) passes the same bound at
its session start (`AdmitResume`), and before an answer takes its head
through the gates again with no session (`reverify`, `rerun_checks`,
`route_approval`, `confirm_audit`): it starts while the project's live count is under
`work_in_progress` and the room on the nodes, with none beyond it, else it
waits queued, holding no slot. The queue admits the resumed cards, oldest
resumption first (by when the wait ended) across all projects, before any
never-started card; a resumed card the nodes cannot take now is passed the
same way. The planner's sessions pass the same step.

One check answers, for every pod factoryd starts and for a card's
admission, whether a pod fits some node now (`Placer`). A node's room is
its allocatable memory, CPU and ephemeral storage, less the requests of
every pod on it, of every kind, as the scheduler counts them (a sidecar, an
init container that restarts always, adds its request to its pod's
containers' and to the init containers' after it), and less the
cap of each cache the factory runs (each project's CI cache and agent
cache) in storage, since a cache's directory stays on a node up to 14 days
after its last pod. A pod pinned to a node counts there before the
scheduler binds it. The room this factoryd has promised to a pod it has
not created yet counts on the node it was promised on, to which the pod is
pinned: a CI runner's pod, a session's pod, a prover's runner pod at main
and a gate's runner pod (the reproduction, the claims' tests, the
criteria's and the proofs' runs) alike. A gate's runner pod waits for its
room in the line as a CI job does, behind the cards and the CI jobs that
began to wait before it. Its place in the line is the time its gate's
activity was first scheduled, so a retry of the gate keeps it, and the 10
minutes its start may take count from the room taken: a wait in line is
no failed start. The wait counts in the gate activity's own bound. The pods no node
holds yet then take their room as a new pod would, on the node with the
most memory free. A node with a NoSchedule or NoExecute taint holds no
work pod. A promise lasts until a read holds its pod, so every pod counts
exactly once, and three minutes at most, so a promise whose pod never
comes frees its room by itself. A CI runner's promise outlasts the poll
that created its pod, and the teardown of its namespace ends it. A pod has
one promise: taking room again for it replaces the first. An admission promises the card the room it
found for the card's session pods, so no CI job takes that room before
the card's first session pod does: that pod's room is taken over from the
admission's promise, ahead of every other waiter, as the admission
already decided their order.

The scheduler carries the placer's answer out and takes no other node for
a pinned pod. A pinned pod the scheduler refuses room on its node
(`Unschedulable` for want of memory, CPU or storage) for 30 seconds is
deleted by its owner, and the placer takes the refusal as a read of that
node: for 10 minutes the node has less free of each resource the
scheduler names than the pod requested, whatever its pods' requests say,
so the owner takes room again on another node or waits for room as any
pod does. The CI spawner tears the runner's namespace down and its job
takes room at once, counted as no failed start and raising no cause; a
session's pod, and a prover's runner pod at main, ends its activity with
its room lost, and the workflow waits for room in `AwaitRoom` again,
counting no pod that never started.

Every work pod requests what its kind was measured to use, and its limits
and the size limits of its scratch folders stay the hard stop. A session
pod requests its step's size (the step profile's `size`): a small step
(the planner steps, screening) 1Gi of memory, 2Gi of
ephemeral storage and 250m; every other step 4Gi, 7Gi and 500m. A CI
runner pod requests what its project's file sizes its job to (`ci.jobs`,
by the job's name), 1Gi and 1 CPU for a job it does not name, and 6Gi of
ephemeral storage.

A session waits for room before its pod is created, in a workflow step of its
own, `AwaitRoom`, that runs before the session's activity: the cards of one
factoryd queue, a resumed card's first, then the oldest, and a session takes
room, for the largest pod its track runs, ahead of those before it in line
only by the same rule, and ahead of the CI jobs that waited longer the
same way: none of them fits a node now, and it takes none of the room any
of them waits for. The step holds that
room for two minutes, and the session's activity claims it. An activity that
finds the room gone takes room again at once, and when no node has it the
workflow waits in the step again. While it waits the card is queued, not in progress: it gives up its work
slot, stands first among the resumed cards, and shows "waits for a node:",
the resource no node has free and what holds the nodes. When the room is taken it passes the work bound
as a card back from a wait does and is running again before the session
starts, also when the factoryd it waited under restarted since. No clock of the card runs in the step: it spends no agent time, has no
gate bound, and no wait flag counts it. A gate's runner pod that finds no
room waits in the same step, the card staying in review with the same line,
and neither the gate's bound nor its activity's timeout counts the wait
(gates.md).

A card's admission keeps its need, the largest size of the steps its track
can run: a direct card runs coding and coding-card, a plan card runs the
planner steps, and a card on no track needs the default
size. A card may start only if some node has room for its own need beside
the pods on the nodes and the promises. Room is held by a pod and by a
promise alone: a card that holds a work slot with neither, one that
sits at a gate, holds none, though it keeps its slot in its project's
count, and its next session waits for room as every session does. A card
that waits on a case keeps neither (above). A card whose own room is promised,
the room its wait took, needs none beside it. A card the room
leaves out waits queued with the line a session's wait shows: "waits for a
node: a session needs 4Gi of memory, and no node has it free. 3 checks and 2
sessions hold the nodes." It counts the pods and the promises of every
project, a gate's runner pod as a check. When no node would have the room
even with all of them ended, the line says that the wait does not end by
itself. When the nodes cannot be read nothing new
starts, the reason is "work bound nodes unreadable", and the next heal
pass tries again.

CI pods are bound apart from the work bound but by the same room. The CI
spawner binds each runner to the attempt of the job it was spawned for
(`--handle`), so the pod's size is that job's; it starts the pod only when
a node has the room, pins the pod to that node, and labels it
`factory.ai/job` with the job's name. A job that does not fit stays queued
in Forgejo, and the log names the shortfall. A runner whose job was
cancelled, or re-run as a new attempt, is torn down. A project file's
`cache_gib` sets the cap of its two caches, 1 to 10 GiB, 10 when absent;
the cache's claim requests it, and infra's local-path setup prunes the
directory to it. `CI_MAX_CONCURRENT` stays the outer cap.

Under node pressure the kubelet evicts the pods of the lowest priority
first. A session pod runs at the priority class `SESSION_PRIORITY_CLASS`
names, a CI pod at the one `CI_PRIORITY_CLASS` names and a pod of main's
own CI jobs or of the copy of main's inputs at the one `CI_MAIN_PRIORITY_CLASS` names, all factoryd's env;
empty sets none, and a pod of main then takes the CI class. The platform runs
above sessions, sessions above main's jobs, and those above other CI: a CI job
can run again, a session holds unpushed work, and a lost pod of main turns
main red.

Priority is the higher of two label scales, default 0 if neither is present:

| label | priority |
| --- | --- |
| `priority/p0` or `severity/critical` | 3 |
| `priority/p1` or `severity/high` | 2 |
| `priority/p2` or `severity/medium` | 1 |
| `priority/p3` or `severity/low` | 0 |

PR and issue comments, and PR reviews, are recorded as intake events
(`intake_events`, task 43's input) rather than acted on directly: an
issue comment resolves its task by issue number, a PR comment resolves
it by reading the pull request's own head (`factory/<task id>` on the
`factory-agent` fork; the same branch name on any other repository is
nobody's task), and a review reads that same head straight off its own
payload.
A comment or review on anything the factory did not file — no task
behind that issue number or branch — is silently dropped rather than
erroring.

A task's state (`queued`, `waiting-deps`, `running`, `waiting-agent`, `waiting-human`,
`waiting-image`, `waiting-poster`, `in-review`, `done`, `failed`, `closed`) is mirrored
onto its issue as exactly one `state/*` label, swapped by `Forgejo.SetStateLabel` through the shared
`mirrorTaskState` helper (`internal/factoryd/forge_forgejo.go`), the one call
site behind the task workflow's activities, completion, and the webhook
intake; the full label set (`agent`, `human`, `bug`, `improvement`, the
priorities and severities, one `state/*` per status, and the track labels
of the project's process: `backlog`, and `plan` where it has a plan track)
is created at boot by `EnsureProjectLabels` if missing, and on every
project by its registration. Mirroring
failures are logged and retried on the next transition, never fail the
task itself. A webhook-created task is mirrored immediately after its
row exists: `state/queued` for an agent card, and `state/waiting-agent`
for the human lane, which starts no workflow.

factoryd's own human cards (a stalled or red chain, main red after its repair card, a
refused configuration, held production, a failed or refused roll, an
alert, a routine's card, a factory pull request on a project without
agents, a person's issue in the human lane and a plan's workflow card)
are written with their question in `waiting-agent`, which Needs you does
not list, and their ask row is marked `held`, so it pokes and wakes no
one. The ask's case opens at rung 0 and climbs: rung 2, the factory
agent, may take one of the card's choices, though it may end the card
(close, check again, wait, dismiss) only once factoryd reads the card's
condition gone, and never park it out of sight. A card rung 2 decides
ends with no issue. Otherwise its face files the issue (a card that has
one gets a comment), moves the card to `waiting-human` and pokes. The
chat's escalation, the month cap's card, the judgment budget's card, the
provider freeze's card, the platform deaths' card and the provider
outage's card ask a human at once: the escalation's filing is rung 2's
step, and the cases of the two caps, of the freeze, of the platform deaths
and of the outage (`factory_month_cap`, `judgment_budget`,
`provider_freeze`, `platform_deaths`, `provider_outage`) are the kind
table's exceptions, since no rung can run while a cap stands, a
provider's limit or outage can hold the rungs' own model calls, and a fix
of the nodes needs their admin key, which no agent holds. The table names two
more exceptions: an agent's request to its issue's author
(`agent_request_info`), whose answer alone the card's wait takes, and the
ask of a plan whose card a human closed with promises open (`plan_held`),
which only a human settles. A case's kind is named by the code that
words its stop: a run's stop passes its kind and the facts of that kind
to the trip (`TripInput.Kind`), and a trip that names no kind opens no
case. An ask row that names no case carries its kind (`case_kind`), or
the source of a factory human card, whose kind the source names. An ask
that names a case that ended takes that case's kind. A run's restart and
the heal pass ask a card's question again through a trip marked as asking
again (`asked_again`: `restart` or `askless`), which takes the kind and the
facts of the case it asks again, or `other` when the card asked nothing.

Beside its kind, a stop sets the facts its readers need, and no reader takes
a fact out of its words: the gate a gate stop stopped with its try, its bound
and its diagnosis (`gate`, `attempt`, `bound`, `diagnosis`), the refused
review its face offers to overrule (`review_refused`, from the review's
verdict on the head), the sessions in a row a stop counts (`in_a_row`), the
time cap a check-in stopped at (`cap`), whether a failed check-in's ask is
the cap's own, whose answer buys the session, or a repeat's, whose answer
checks the head again (`at_cap`), the tool card an image wait waits for
(`tool_card`, `tool`), a red head's leaving the merge queue (`left_queue`),
a model the floor cannot price (`floor_unread`), the cap a wait ends on by
itself (`cap_resumes`) and a cap that refused a session's first call
(`cap_at_call`). A run
that starts again reads its last ask from its case: `Reconcile` returns the
stop (`RunState.Ask`) as the case's kind and its stop facts, and the run
routes the answer on them. The change id `typed-ask` is pinned: no run from
before it is open.
Every case opens `open`, and only one door (`ToHuman`) moves a case to the human: it
passes a case a rung 1 or rung 2 step stands on, an exception's kind, or
a case whose rung 0 step marks it not judged, and refuses any other,
naming the case, its kind and that it climbs first. The monitor flags a case at the human that the door
would refuse (`faced_unjudged`), and that flag's case is the human's,
since only a commit fixes the door.

The chat's escalation names the card or plan it is about (`task_id`),
which its ask row and its case keep as the fact `about`. A turn whose
wake's first line names a card, or that answers in a card's own thread,
files none without it: the refusal names those cards. Nor does it file one
about a card that already asks a human in Needs you, by its own ask, a
helper's on it, or a human card the chat filed about it: the refusal names
the card that asks and its question, so the agent sends the human there, or,
for another question, watches that card (`watch_card`) and asks once it is
answered. Nor does it file one about cards that only wait for room on the
nodes, by their queue reasons: the card or plan of `task_id`, else the cards
the ask names by #N, a plan standing for its cards. The refusal carries the
measured cause, and the wait ends when a session or a check ends. A wait that
other pods hold does not end so, and an ask about it is filed. An escalation may
carry an act, the exact command or press a human does outside the
factory, which the issue shows as its own fenced block after the
recommendation and the opened card as its own part. A card's stop that
would ask a human for a reason of its own (the agent's escalation, the
check-in's hand-up) asks no second time while such an ask about the card,
its plan or another card of its plan waits in Needs you: rung 0 holds the
case, and the card waits on that human card as on a dependency, in
`waiting-deps` with the edge to it and on the issues, holding no slot, its
face saying it waits for that card. The case-wake pass reads the ask each
minute. Once the ask ended, the edge goes and rung 0 resumes the card with
the answer, who gave it and their words, as the session's note; a resume
the action table refuses hands the case up with that answer and why.

The platform deaths' card (source `platform_deaths`) is factoryd's own,
filed by a pass each minute when the platform ends 3 sessions, CI jobs or
gate pods within 24 hours, across every card, by their death records
(class `platform`). A CI job's pod the scheduler preempted for a pod of
higher priority (`PreemptionByScheduler`) counts not: the priority
classes rank a CI pod below every platform pod, so the scheduler may take
its place by design, and nothing on the nodes needs a human's look. A
node out of memory, a lost node and a deletion with no named cause still
count. A start of the whole cluster, every node booting
within 10 minutes of the others by the incident log's boots, as after
factory-off and factory-on, explains the node restarts and the pods gone
after factoryd's restart in the lives it spans: those deaths stay free
for their cards and count no more toward this one. Its title is always the same, so a filing whose card
row failed takes on its open issue at the next pass, on whichever of the
deaths' repositories or the configuration repository holds it. Otherwise
it files on the repository of the newest death that hit a card, or on the
configuration repository when none did; a repository whose search fails
is passed over. Its face counts the deaths and
lists the newest 10, each with its day and time, the card or CI job it
hit, its cause and its node. One card is open at a time: its face holds
every death since 24 hours before its filing, a new death rewrites it
wherever the card stands, and a death at or before the end of the last
closed card counts no more. Its answers are "Have the factory do it",
which starts an agent card on the cause, "Not now", and "End the card", which
needs a reason.

## Reading the code

Every planner step and every coding session reads the repository itself,
with `outline`, `uses`, `grep`, `glob` and `read` and the skill
`code-reading`. The planner steps have no shell, so every read goes
through the code tools.

## Task workflow

Both intake paths store the task row, then start its workflow; a heal
pass at boot and every minute starts the workflow of any agent task not
yet done or failed again (and forgets webhook deliveries older than 30
days). Temporal refuses the start while the workflow runs or after it
completed, and allows it after a failure or termination, so no task is
stranded (terminating a workflow is not a cancel; closing the issue is).
A task whose repository is not `owner/name` is failed by the heal pass
instead. Every run first calls `Reconcile`: a task already done or
failed does nothing; a merged PR finishes it done; an interrupted
completion (`closing`) finishes with the end the run stored with its
move to closing, which `Finish` makes before its cleanup (failed when
none is stored); a closed issue or a PR closed without merge finish it
failed; an open PR is adopted, and the run goes straight to
its checks and the review wait, with no new session. Before the first
session of a card that a person or the chat filed (source `webhook` or
`api`), that carries no pull request and asked its author nothing yet, the
thin-issue check runs (`ThinIssue`, timeline `thin_issue`): the label
model, or below its bound (0.7) the class's review model, answers on the
card's issue and its images, as the vision model described them, under
purpose `thin-issue` whether it reports a fault with nothing to reproduce
or find it by. A thin issue's author is asked, through
the information request a session's `request_info` takes, for the steps
that show the problem, what was expected and what happened instead, and
where it happens; the card waits (`waiting-poster`) and no session starts
until the answer comes. The answer is what the author, or a writer,
posts during the wait. A healed or fresh run rebuilds it from the
recorded comments: those after the request and before the card's next
step, its next ask or the first stage that began after the request (the
track step, the planner or a session). A comment posted later is no answer.
An outsider's answer is screened before anything reads it, and the run
hands on only the answers the screening passed: the track step reads them
beside the issue, and the planner steps' and the coding sessions'
briefs quote them as poster information; the plan loop screens them
before its first planner run, also in a fresh run. The
answer buys no session, as none was spent. Without an answer in 14 days
the issue closes as not reproducible. A check that fails lets the card run
as filed, and so does a label under its bound when the card's classes
name no review model to answer it, for the track step as well. A check
or a track step no rung of the answer ladder answered runs the card as
filed too, files the step's repair card for a human, and its timeline step
says so. Then, for a card whose track is open, before its first session
and without a pull request, the track step runs (gate `track`,
`DecideTrack`). factoryd asks the label model (policy `labels`) the step's
question on the card's issue, on the card's account under purpose `track`,
with `direct` (by the direct track's line bound) and `plan`; its label
stands at the step's bound or above, and below it, or with no label model
in the policy, the class's review model answers the same question as a
typed answer of the track alone. The step's line names the track and who
answered: `track plan, p 0.91`, or `track direct, by big: label plan p
0.55 below 0.70`. A `label` step on the timeline keeps the label model's
label, its probability and its bound, and the alias that decided with its
label. The step is bound as the gate supervisor's call
is, `limits.supervisor_timeout` plus two minutes, and is recorded once: a
retry answers from it. A `direct` card runs the coder. A `plan` card turns
plan-track through `BecomePlan`, which tops its budget up to the plan
track's, and the planner reads the repository itself. A `to_plan` a person
sent during the step joins that switch. If `BecomePlan` refuses, the card
runs direct. If the step fails, the card runs direct. A card's budget is
its track's from filing (`budget.task_default_eur` for direct,
`budget.plan_eur` for plan), unless its card block asks for one. Then: up to
`limits.sessions` (3) attempts, each `SetState running` then
`RunSession`, the first on `MODEL` (default `factory/small`), or
on `STRONGER_MODEL` when the task is a coding card (`session: code`) of
a project whose file sets `model: stronger` (the planner and the screening
keep their own rungs); every session starts from the task branch's head on the fork when the
branch exists, else from the base SHA. After a pushed commit
`OpenPullRequest` (head `factory-agent:factory/<id>`, base `main`,
`Closes #<issue>`, reusing an open PR for that fork branch and recording
its number on the task; a commit whose `.forgejo`, `.gitea` or `.github`
tree entry differs from the base's gets no PR, and an already open one is
closed with the reason: the rule program in `.forgejo/layers` is no part
of the entry, and the policy gate decides who changes it), `SetState in-review`, `WaitChecks` on the head commit's
combined status, which Forgejo records on the base repository
(bound `waits.checks`, default 50m). The wait follows the pull request: a
head no check reported on within 5 minutes (Forgejo started no run) gets
one empty commit (`RerunChecks`), and the stage goes on with that head;
`RerunChecks` on a head with red jobs runs those jobs again on the head
itself (Forgejo's job re-run, once per job: a job past its first attempt
is not run a third time, and its finding says it failed again at its
re-run), and makes the empty commit only when no red job can run again;
a second head with no run ends the card failed. A head that moved during
the wait (anyone's push) is judged as a moved head: the stage goes on with
it when its change set equals the one judged, else every gate runs again.
A task that fails (its issue closed,
its PR closed unmerged, the ladder exhausted) closes its open PR, found
by number or, when none was recorded, by its branch on the fork, and
then comments the reason on it once (the comment follows the close, so a
retried close never repeats it). The branch on the
fork is deleted only for a task whose pull request merged. The branch of
any other task, failed or closed, stays so that a refile can build on it,
and an hourly pass (`SweepBranches`) deletes it once the task ended 30 days ago.
Close and delete happen before the task turns final and
retry through a Forgejo outage, so no failed task keeps an open PR; one
Forgejo refuses (a 4xx, which no retry fixes) is logged and the task
completes anyway.
Red checks make the next attempt climb to `STRONGER_MODEL` (default
`factory/big`) with the failures as findings; supervision
(see [Supervision](gates.md#supervision)) can redirect, climb or escalate. Red checks on a head that a
session left as it was (the agent could not act on them) run once more
before their findings go back to the agent: `RerunChecks` puts an empty
commit on the branch (Forgejo 15 has no API to re-run a job); a head red
after its re-run is not re-run again. Signals
from the webhook intake are delivered with signal-with-start, so a signal
to a task whose run died starts a new one (which reconciles first).
`pr_merged` (done),
`pr_closed` (closed without merge: failed) and `issue_closed` (done if
the PR merged, else failed) decide the task wherever they land (a
trusted user's close of a failed card's issue ends the card `closed` in the
store, so its plan can close): a
running session or check wait is cancelled within about 10 s (the
session deletes its pod and namespace and revokes its credentials
first). The cancel reaches an activity in the answer to its next
heartbeat: activities heartbeat every 10 s (the check wait polls and
heartbeats at that interval too) and the worker holds none back longer
(`MaxHeartbeatThrottleInterval`); with the SDK's default throttle (60 s
under the 2-minute heartbeat timeout) a closed issue's session ran on
for 56 s in the Stage 7 exit test. Measured after the fix: the signal
delivered 11:14:11, the session's activity cancelled 9.4 s later, its
pod gone 12.7 s after the close. The SDK cancels an activity in the same
way when Temporal took no heartbeat for 10 s, or gave the attempt up
meanwhile: a session then detaches, its pod runs on, and the activity's next
attempt reattaches to it, and sends its brief when the pod still waits for
one. A report's and a planner's session does the same. With no attempt to
come the pod is deleted. The signals are
drained before every attempt, before a PR is opened and after the
checks; green checks wait for them at no cost. `human_comment` (a new
comment on the task's issue) answers an escalation, except one that only
room ends (a cap of sessions, time or money): words give no room, so
there the comment ends neither the wait nor its ask, and waits as an
answer for the session the room starts. On a plan at rest, its cards
filed, no planner reads its issue, and a comment there replans nothing: a
writer's gets a reply that names who sends the plan back and how, and an
approver's or the project agent's gets none, as the console posts their
case answers and closing words there. The console's change request
on such a plan is its replan too, under the replan's rules, and the
plan's card offers Send back to the planner beside its close. Comments and reviews
signal only when their author may write the repository's code: a member
of one of its teams with code write, or a direct collaborator with write
(the org's teams, their repositories and members read with factory-ci's
`read:organization`-only token `forgejo-ci-org-read`, since Forgejo refuses
that scope on a repository-limited token; collaborators and assignees
with the registrar token; a collaborator's own permission is unreadable with a scoped
token, so a collaborator counts by being on the assignee list and in no
team without code write, which could be what lists them there; a grant is
reused for 60 s, a denial checked every time); others are recorded only. The same holds for
closing the issue, which only a writer or factoryd's bot can use to fail
the task. `changes_requested` (a review requesting changes, a review
comment, or a PR comment by a non-bot user) starts one more attempt, all
pending requests coalesced into its findings. Pull request signals count
only for the task's own PR. A webhook delivery is marked processed (by
`X-Forgejo-Delivery`) after it was processed; a redelivery of a
processed one is a no-op, and intake events are keyed by delivery id.
Forgejo never retries a failed delivery, so the heal pass takes in every
open `agent` or `human` issue of the code repository that no task is
linked to, through the webhook's own intake (the same label, bot and
idempotency rules), and for every task that is queued, running, in review
or waiting it re-reads its pull request, issue
(closer from the timeline) and comments (of a queued or running task only
once the list of open issues or pull requests shows a change), and records and signals what
the webhooks missed, each event once; a decision (merge, close) that has
not moved the task out of review or the human wait within 15 minutes is
signalled again every pass, since its claim may have outlived a factoryd
that died before signalling it. A failure comments its reason on the
issue; `Finish` retries for a day, and a workflow that still fails is
restarted by the heal pass. The wall-clock cap (the class's `agent_time`)
bounds the agent's working time summed over the attempts; waiting on
checks or reviewers does not count. A session starts only on 5 minutes of
it left, or on the whole cap when the card's cap is shorter (change id
`sized-least`). Its stop says the agent time is used up, apart
from the session cap's stop, and a grant buys the next session the card's own average
of agent time per session, a quarter of the cap before its first. The used time and the attempts are recorded on the task row
(`RecordUsage` after every session), so a new workflow run for the same
task (a resubmitted issue, a run restarted by hand) resumes the count
instead of starting a fresh cap. The console's “Give more room”
raises sessions and agent time in columns the workflow never writes. The
workflow reads them before each cap check and after every answer, so a
raise on a running or queued card stands. The session cap, the agent time and
the budget floor are read only where a session is to start: at the card's
first, and when a gate sends the head back. A pushed head goes to its gates
whatever is left of them, and a stop at one of them lists the findings the
next session would take up. A stopping factoryd detaches from a running
`RunSession`: the pod runs on, and the next factoryd's retry reattaches to
it, a pod that finished meanwhile included, and reads its log from where
the old factoryd stopped. A pod that is gone starts the attempt over from
the pushed branch.
A crashed factoryd answers no push request, so a running pod's
unpushed work in progress is lost; the retry removes the
dead session's namespace, pod and credentials and starts a new session
with the dead one as parent and its findings.

