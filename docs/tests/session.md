# The session part

The part's entry points and the behaviours of them that count. A rig file is not
listed: it belongs to the rows whose tests use it. An old test file in
`internal/factoryd` holds its row where no exported entry point drives the
behaviour, and the row names what it sits behind.

| Entry point | Behaviour | What breaks when it is wrong | Test file |
| --- | --- | --- | --- |
| `Runner.RunSession` | A session whose worker pushes ends `pushed` with its commit, its record and its timeline stored, both its tokens revoked and its namespace deleted. | 2 — the merge works on a commit that was never made, a token or a namespace leaks | pushes_test.go |
| `Runner.RunSession` | A session that stops mid-run pushes its work in progress, and the next attempt continues from it. | 3 — the work restarts from zero every stop, the card never ends | wippush_test.go |
| `Runner.RunReport` | A report session whose heartbeat Temporal lost keeps its pod, and an answer filed in between is the report. | 2 — a restart of Temporal pays a planner twice | heartbeat_test.go |
| `Runner.RunSession` | A reattached pod that lacks its brief gets it with its check-in, and one that has it gets no second. | 2 — a crash of factoryd leaves a session without its handover | checkins_test.go |
| `Runner.RunSession` | A session whose heartbeat Temporal lost keeps its pod, and the next attempt reads its result. | 2 — a restart of Temporal deletes every running session | heartbeat_test.go |
| `Runner.RunSession` | A stopping factoryd starts no session, and a session its stop meets before the brief reached the pod goes back whole: the pod is deleted with no check-in call made, and the next attempt starts it afresh with its start check-in. | 3 — a roll holds the work lock through a check-in, cuts its calls and leaves a session that codes with no brief | wippush_test.go |
| `Runner.RunSession` | The parent's working state, its stop reason and its last todo list land in the next session's brief. | 3 — the next session repeats the work | carries_test.go |
| `SessionBriefHandler` | A worker's first turn reaches its card through the gateway on the session's own token and is stored as the session's number among the card's sessions. | 2 — the next session loses the parent's state | briefs_test.go |
| `Runner.RunSession` | A session's pod runs sandboxed: the gVisor runtime, uid 1000, no capabilities, a read-only root, its data volumes emptyDir and the quota. | 4 — the sandbox boundary is open | sandboxes_test.go |
| `Runner.RunSession` | A session pod's egress is denied by default and allowed by name, and the node's metadata address is denied outright. | 4 — the sandbox boundary is open | sandboxes_test.go |
| `Runner.RunSession` | A session's namespace admits factoryd alone on the message port. | 4 — the sandbox boundary is open | sandboxes_test.go |
| `Runner.RunSession` | The session's sandbox carries its project's cache and no other's. | 4 — a session reads another project's cached state | sandbox_cache_test.go |
| the gateway's ingress policy | The gateway admits the node's probes, factoryd and the sessions' sandboxes on its one port and nothing else. | 4 — a pod of another namespace reaches the model gateway | gateway_ingress_test.go |
| `IdentityProxy.ServeHTTP` | The pod's identity proxy serves only its task's calls with its own rotating token, and refuses a raw absolute URL. | 4 — a credential crosses to another task | proxy_test.go |
| `Runner.RunSession` | The token a session mints for its pod is in none of the result the workflow records, the task's timeline and the session's record. | 4 — a credential in a history anyone with the dashboard reads | factorypr_test.go |
| `NewSessionRecorder` | Secrets are masked before the record is stored. | 4 — a secret leaks into the record | recorder_test.go |
| `Runner.RunSession` | A session whose push token is revoked mid-run (a re-cut) gets one fresh mint and its push lands. | 3 — every re-cut card's session fails at its push | recut_test.go |
| `Runner.RunSession` | A session of a repository no project serves refuses for good and builds no sandbox. | 3 — a card loops on a sandbox it can never have | sandbox_noproject_test.go |
| `Runner.RunSession` | A session queued for its room waits its turn and starts after the wait, without a pod of its own. | 3 — a card never starts or never ends | roomwait_test.go |
| `Runner.AdmitResume` | A card back from a human's answer takes its slot with its room promised, so a never-started card is refused on the nodes until its pod takes the room. | 3 — two cards admitted into one place, one then waiting for a node | roomwait_test.go |
| `Runner.RunSession`, `Supervisor` | The detectors watch the session: each trips on its evidence (no progress, wall clock, repetition, same failure, same call, flip-flop, churn, no write, spend without push), an open call holds the stall, a repeated call is nudged before it ends the session, and a person's replan or hold or the agent's cut stops it decided. | 1/6 — a looping session burns money to its cap; the human is not asked | supervise_test.go |
| `Runner.MessageSession` | A human's chat message reaches the running session's worker. | 6 — the human's message never arrives | nudges_test.go |
| `Runner.RunSession` | A check-in refuses a drop whose evidence is broken, naming the finding and the field, and takes the corrected answer after its repair round; it stops at its call cap; an answer it still cannot read, a finding left with no verdict among them, asks the human with its cause. | 1/3 — a finding dropped on no evidence; a check-in that reads without end | checkins_more_test.go |
| `Runner.RunSession` | A stuck check-in hands the work to the stronger model with the note carried. | 1 — a model switch to one that can finish the card never happens | checkins_more_test.go |
| `Runner.RunSession` | A session that opens on its predecessor's dead check-in codes on that check-in's handover note. | 3 — the next session starts blind | checkins_test.go |
| `Runner.RunSession` | A stopped session's moment runs on the project's chat task: the conversation books on the chat card of the month. | 3 — a card whose own share is spent is never judged and stalls at its stop | checkin_chattask_test.go |
| `Runner.RunSession` | A hand-up for a human's approval is kept only when the change touches a path the policy reserves for a human; else it is refused once and the model names another reason. | 6 — the human is asked for what needs none, or not asked | checkins_policyclass_test.go |
| gvisor probe | A sandbox killed under gVisor waits for its kill line, and the live ends the probe recorded classify as their cause. | 4 — a sandbox without isolation runs | session_gvisor_probe_test.go (old; behind the unexported death reader) |
| `ClusterFactsReader.Text` | A check-in's `cluster_facts` answer holds a session's record, its node now and its node's incidents; a window outside its bounds is refused with the fitting ask. | 3 — the check-in judges a stalled card on facts that are wrong or missing | clusterfacts_test.go |
| `RunReport` | A report session holds the read token only: no push token, report mode, its last message kept on the report task. | 4 — a report session that can write | reports_test.go |
| `Screen`, `JudgeScreening` | The screening opens one analyzer report task, reads its verdict and raises one alert for a suspect one; the human's close or run judges the alert. | 1/6 — a card is routed wrong; the human is not asked | screening_test.go |
| `ImageLookHandler` | The route answers a session's look with what the task's vision model saw of a card image or a file of the live session's workspace, read from the session's pod with its message bearer, and refuses an image larger than the look takes by its listed size and by its body, and a workspace file by what the worker sends: over the bound or of no image type. | 4 and 6 — the agent reads a workspace through the wrong door, an oversized image exhausts memory, or the agent works on without the image it asked about | imagelook_cardimage_test.go, imagelook_workspace_test.go |
| `issueImages` / `look` | The images of an answer are described inside the answer the screening judges. | 4 and 6 — an image carries text into a session that no screening judged | imagelook_brief_test.go |
