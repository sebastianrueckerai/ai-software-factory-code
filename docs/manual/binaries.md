# Binaries

- `cmd/factoryd`: the control plane. Task intake (`POST /tasks`,
  `GET /tasks/{id}`, `GET /tasks/{id}/timeline`, bearer token from secret
  `factoryd-intake`, budget from the policy, see [Policy and costs](policy.md#configuration-policy-and-costs)), the
  policy loader and `GET /policy`, `GET /costs`, the task store
  in Postgres, and the
  Temporal worker for task queue `factory-tasks`: one `TaskWorkflow` per
  task (workflow id `task-<id>`) runs the attempts, opens the pull
  request, waits for its checks and for the reviewer. Each attempt
  (`RunSession`) gets a fresh namespace, its own pair of Forgejo tokens
  (read on the repository, write on the bot's fork, nothing else) and
  service account (so its own LiteLLM key), one gVisor pod, supervision
  (wall-clock cap, stall, reading without writing, same failure, same
  call, flip-flop, churn and no-write detectors, the check-in; see [Supervision](gates.md#supervision)) and
  a session record in S3, every string of it scrubbed by `internal/redact`
  with factoryd's boot secrets, after the worker masked the session's push
  token by value in every line it sent; `sessions/<task>/timeline.jsonl` records the
  task's whole path. Spend settlement against LiteLLM and the orphan
  sweep run beside it. The gateway mints every key of a task with an
  alias that starts with the task id, so blocking a task's keys and
  reading their spend list that task's keys alone; once a task's spend is
  settled its blocked keys are deleted and their spend is kept with the
  task (`retired_spend_eur`), which a later settlement of the task,
  reopened, counts beside the keys that are left. A walk at factoryd's
  start, and its last one about an hour later, once a roll's old gateway
  mints no more, names a key minted without an alias while its task is
  unsettled and deletes it the same way once blocked under a settled task;
  until that last walk, blocking and reading a task's keys list every key
  and take those whose metadata names the task. The new pod of a roll starts beside the old one, migrates,
  becomes ready and starts no work until the old pod released the work lock in
  the database (Postgres frees it when the old pod's connection ends, so a crash
  frees it too); a new pod that never becomes ready leaves the old one running.
  factoryd proves every 2 s that it holds the lock. When its connection to
  the database fails, it first takes the lock again at once; the work runs on
  when that succeeds. Otherwise it answers 503 and ends its loops, its
  passes, the requests in flight, the chat turns and the rung 1
  conversations. Its Temporal worker's sessions detach from pods that run on,
  and its other activities have 120 s to return. It proves the lock on
  meanwhile. It starts the work again once it holds the lock: the rung 1
  conversations and the wakes run again from their rows, and a human sends a
  new message after a stopped chat turn. It exits when another factoryd holds
  the lock, when 10 minutes pass, or when its database pool answers nothing
  for 10 minutes.
  `/readyz` reads the database; the liveness probe reads `/versionz`, which
  does not.
  A restart loses
  nothing: a stopping pod starts no session, stops its running sessions gracefully (the
  worker pushes its work in progress, within the Temporal worker's 120 s
  stop, inside the pod's 150 s grace), and Temporal retries the
  interrupted attempt on the new pod, which continues the chain from the
  heartbeat and the pushed branch. A session the stop meets before its
  brief reached its pod, its pod still starting or its start check-in
  running, goes back whole: the check-in's call in flight ends and no
  call follows it, the pod is deleted, the attempt ends `aborted`, and the
  new pod starts the session afresh, its start check-in from its start. It also
  runs the CI spawner (see [the untrusted pull-request runner](operations.md#the-untrusted-pull-request-runner)) in the same process, on the same
  in-cluster Kubernetes client.
- `cmd/factory-gateway`: the enforcement point. Validates the pod's
  projected ServiceAccount JWT and checks the call against the policy
  version in force (read from Postgres, at most 30 s old; 503 while none
  is loaded). It forwards only the OpenAI chat fields (400
  `refused_body` for anything else, above all LiteLLM's `fallbacks`,
  `router_settings_override`, `mock_testing_*` and
  `allowed_openai_params`, and for `n` above 1), and of their values
  only function tools and text content: a provider's built-in tools (web
  search, retrieval) bill per use and reach the internet past the
  sandbox, and image, audio or file parts cost far more than their bytes.
  It sets `allowed_openai_params` itself, to those of `reasoning_effort`
  and `response_format` the call carries: a LiteLLM provider config that
  does not list such a field drops it otherwise. On `small` it sets
  `reasoning_effort` too, by the caller (see [Policy and costs](policy.md#configuration-policy-and-costs)).
  The task must be running and its capability classes must allow the
  model (403 `refused_capability`). The call is then metered, see [Policy and costs](policy.md#configuration-policy-and-costs): its output limit is clamped so its worst case fits the free
  headroom, the worst case is held, and the real cost is booked after the
  call (402 `refused_budget`, `refused_day_cap`, `refused_month_cap` or
  `refused_project_cap` when it cannot fit). The per-task LiteLLM virtual key is limited to the
  classes' aliases and carries no budget: the holds are the budget, and a
  second one counted by LiteLLM's own estimate refused calls the holds
  admitted (#704). A new run or policy version
  mints a new key and blocks the old one once the calls still using it
  are done. LiteLLM's one budget, the proxy-wide `max_budget`, is the
  backstop; its refusal is `refused_month_cap`. Every decision has an audit row
  naming the policy version and the task's issue author (`audit.author`);
  an admitted call's row also carries its
  output limit and hold. factoryd's own model calls (the session
  supervisor, the gate supervisor, the model review, the audit) take the same route:
  the `gateway-factoryd` token (the gateway's `FACTORYD_TOKEN`) with the
  task in `X-Factory-Task` and the purpose (`supervisor`,
  `gate-supervisor`, `review`, `audit`, `brief`, `field-repair`) in `X-Factory-Purpose`. Such a call may use
  only the alias the task's class names for the purpose
  (`supervisor_model`, `review_model`, `audit_model`; `small` for
  `field-repair`, the rewrite of one text of a typed answer), under a typed
  answer's purpose that climbs (`review`, `audit`, `gate-supervisor`,
  `brief`, `title`) also the answer ladder's rungs above it (`big` above
  `small`, then `premium`; 403 `refused_capability` else),
  runs while the task is running or in review (a `brief` call, a needs-you
  card's brief, also while it waits on a person), is held and booked like an
  agent's under the ref `<purpose>/<alias>` (e.g. `review/big`),
  and its audit row has the purpose as `kind` (`agent` for an agent's
  call, `factoryd` for a factoryd call refused before its purpose is
  known). The `X-Factory-*` headers are read only behind the token: with
  a sandbox's JWT or a wrong bearer they are ignored and the call is an
  agent's. Its LiteLLM key is the task's factoryd slot, apart from the
  session's key, limited to those aliases. A refusal names its decision in
  the `X-Gateway-Decision` header, and an admitted call's answer the
  output limit it got in `X-Gateway-Output-Limit`. It also serves the agent's tools over MCP at
  `/mcp`, see [Tools](policy.md#tools).
- `cmd/agent-worker`: pid 1 in the sandbox pod. The pod's first init
  container, `harness`, copies agent-worker, opencode, codemap and the
  opencode bake out of the factory's image (`WORKER_IMAGE`) into the emptyDir
  `harness` at `/factory`; every later container runs
  `/factory/bin/agent-worker` with that volume read-only, whatever image
  it runs, and the worker puts `/factory/bin` first on `PATH` and copies
  the bake into its `HOME`. The session pod sets opencode's
  `OPENCODE_DISABLE_*` switches in the worker's env, not the image. The
  next init container (`MODE=clone`), the read token's only holder,
  runs the factory's image whatever image the worker runs, and
  clones the base commit
  from the repository before the agent starts (a resumed task branch that
  only the fork holds is fetched from there). The worker container starts
  with no Forgejo token, runs `opencode serve` on 127.0.0.1 in its own
  process group and drives one session over its HTTP API the way
  `opencode run --auto` drives its own (every permission ask answered
  "once"; the fixture `TestRecordOpencodeServeFixture` records), serves
  factoryd's `POST /message {text}` on port 8091 (bearer per session, the
  pod holds only its hash in `MESSAGE_TOKEN_SHA256`; the text goes to the
  session's next turn through `prompt_async`), and in a report session
  `POST /end {summary}` (same bearer), which stops the run at once and
  ends the session with the summary factoryd sent (headless:
  every looping agent capped at `limits.steps`, the `question` tool
  hidden, `doom_loop` allowed, a rejected tool call an error the model
  sees and the loop goes on; a step's profile may name `reasoning`, the
  `reasoning_effort` each call of the build agent sends, and
  `output_tokens`, the output limit of one response under the session
  budget's (the planner's spec, criteria, cards and replan steps: `low`
  and 16384; the prover: 16384 at the model's own depth, since `medium`
  thinks as long as `high` on `big`); the session compacts on `COMPACTION_MODEL`, the class its
  step's profile names in `compaction` (`small` for the planner's steps,
  the prover and the coding sessions, whose state lives in the draft or in files) when the
  task's classes list it, which the gateway admits and books to the task
  like the session's own calls, and on its own model otherwise; a response of a step
  with a way on (item writers, or the prover's next test file and
  `file_proofs`) cut at its output limit gets the way on as the
  session's next message, and the session runs on past the idle the cut
  ends its turn on; a later cut gets it again only after the session
  stored work since (a file written, an item or the proofs' filing); a
  response of a step with no way on, a coding session's, cut at its
  output limit gets "Your answer was cut at its output limit of N tokens,
  so nothing of it is kept. A second cut before your next tool call ends
  the session.", and again only after a tool call since, so two cuts with
  nothing done between end the session; each message's N is the output
  and reasoning tokens the cut step ended on, the limit the gateway gave
  the call; any other cut ends the turn as opencode ends it; after opencode
  compacted the context of a step with item writers, the session's
  next message says the draft keeps every stored item and `plan_list`
  shows it; at each idle of a session the worker runs the hand-in, described
  below; `buildOpencodeConfig`, its golden file and
  the fixture `TestRecordOpencodeFixture` records from the pinned binary
  with `OPENCODE_RECORD_BIN` set, on every version bump), kills
  and reaps every other process when the agent is done, then fetches
  the agent's commits into a clean repository, commits there (one commit,
  its trailers written by the worker: every commit the factory or the
  console writes carries `Factory-Role` and, as they apply,
  `Factory-Task`, `Factory-Session`, `Requested-by`, the human behind it,
  and a merge's `Approved-by`), and asks
  for the push token on stdout (`{"type":"push"}`, the ask's own ordinal
  in `own`). factoryd mints the write token on the fork per ask, each
  under a fresh name (`task-<id>-push-own-<own>`), and posts it with the
  name to the worker's `POST /push {token, name}` on port 8091 (same
  bearer; 409 until the worker asks, one token per ask); the worker waits
  6 minutes at most and pushes `factory/<id>` to the fork
  `factory-agent/<repo>`. A push that fails on the way to Forgejo, by a
  refused connection, a 5xx or a minute of silence, is tried again for
  6 minutes, after 2 s at first and 30 s at most. Once factoryd stopped the
  session, both waits end 30 s later, inside the pod's 60 s grace. A push git refuses as a dead credential — a
  concurrent cleanup's revoke, which Git renders as "Repository not
  found" — re-asks at the next ordinal, up to 3 fresh tokens, then fails
  naming the refused credential; a genuinely missing repository still
  fails as before.
  The sandbox image (`Dockerfile.sandbox`) carries opencode, git, kubectl,
  ripgrep, the Go toolchain (the same pin as the runner image), PostgreSQL 17's
  server for `scripts/pg-test.sh`, gotestsum for `bash check test` and
  `agentdoc`, which a project routine of `pass: agentdoc` runs in a pod of
  the upstream copy's shape (`UpstreamPod.Agentdoc`): `agentdoc -check
  -result` over the code at `FACTORY_COMMIT`, the document repository's
  map and card flow and the configuration in force, with a read token of
  the bot on those two repositories and egress to the in-cluster Forgejo
  alone; a stale map's regeneration comes back on the pod's log, and
  factoryd commits it as the docs writer (see the agentdoc routine in
  [policy.md](policy.md));
  its stage `base`, pushed as `sf/sandbox-base`, is the same without the
  harness, Go and Node and keeps gotestsum, kubectl and apt's dated sources
  kept for the images built on it; its
  egress (`workerEgressSpec`) is default-deny plus the
  gateway, the project's own gate (the read gate, `gate/gate.sh`, in
  [operations.md](operations.md#the-read-gate)) on its
  kubectl proxy 8001 and git daemon 9418, the in-cluster Forgejo, Athens,
  the factory's Go module proxy (infra k8s/platform/athens) on its HTTP
  port 3000, and
  `registry.npmjs.org` by name on 443, SigNoz's collector pods on 4318 when factoryd has
  an `OTEL_EXPORTER_OTLP_ENDPOINT` (the worker's own spans and metrics;
  the pod gets the same variable), and kube-dns for exactly
  those names. The cloud metadata address is denied outright. The pod's
  environment names its gate twice: `GATE_KUBE` is the proxy's address,
  `http://gate.factory-agents-gate-<project>.svc.cluster.local:8001`, and
  `GATE_GIT` the daemon's, `git://` on the same host and port 9418, whose
  value carries no path, and `<owner>/<name>` is appended for a
  repository, and `GATE_NAMESPACES` lists the namespaces the gate reads.
  `CHECK_REPORT` and `CHECK_ARTIFACTS` name a report file and a folder
  under `/tmp/check`, and the worker creates the folder, so an agent
  runs `bash check test <suite> <name>` as the criteria gate does, with
  no set-up.
  Before the agent starts, the worker
  writes `~/.kube/config` with one cluster, the gate's proxy at
  `GATE_KUBE`, and a context that names no user and the first of those
  namespaces, so the agent's kubectl
  holds no credential and reads the project's namespaces with the gate's
  token alone: the proxy refuses every write method, the gate's role can
  write nothing, and the daemon serves no push. A sandbox reaches no
  other project's gate, and no credential of a gate's reaches a sandbox:
  they stay in the gate's Secret, which the gate pod alone reads. The
  gate pod runs the gate image (`Dockerfile.gate`) as user 1000 under
  gVisor without an automounted token: the account's own token is
  projected for an hour. The pods of the `inspect` tool (factoryd's
  `Inspect`) run the same image the same way with no token at all, one
  `bash -lc` command in a pod with no volume, deleted at the command's
  end. It has a sandbox's reads through the gate, and beside the factory's
  gate also psql through pgbouncer and the SigNoz proxy.
  The module proxy is a covert
  channel: a `go get` of a made-up module path carries that path out
  through Athens's upstream fetch on a miss, so an agent can leak a few
  hundred bytes per request through it. The factory accepts this as the price of a usable Go
  toolchain in the sandbox. Before the agent starts, or a reproduction's
  command runs, the worker probes that egress, every probe
  at once and each bounded at 2 s: the gateway's `/healthz` answers,
  while the canary (factoryd's `EGRESS_CANARY`, default
  `example.com:443`), the metadata address and a direct IP
  (`EGRESS_DIRECT_IP`, default `1.1.1.1:443`) take no connection and a
  lookup of the canary's name fails at once; the worker runs as uid
  1000 (`factoryd.SandboxUID`). factoryd refuses at boot a canary on the
  sandbox's DNS allowlist. A gateway or a DNS that does not answer is a
  transient start fault, which the activity's retry starts again; a
  sandbox more open than its policy, or on another uid, ends the start
  at step `egress probe` with an escalation that names the probe and
  what answered.

  The hand-in is the check of the work before a session may end. The worker
  runs it at each idle of the session. It asks factoryd first, through the
  gateway's `GET /worker/hand-in` and factoryd's `POST /internal/hand-in`.
  factoryd's refusal names each open review finding of the card that has no
  `finding_answer` since the review that raised it, by its id, and the call
  `answer_finding`. The worker then stages the work as an interim push would.
  The sync with main puts the work on main as it stood at the session's start. It
  can refuse the work, or `git merge-tree --write-tree` can find the work in
  conflict with that main. Then the worker adds
  the refusal, the conflicting files and the merge queue's way on. On work that
  merges it reads the diff that the pull request will show, over all files, and
  refuses a change that skips, removes or excludes a Go test. The repository's
  check comes last, when a file `check` sits at the clone's root. It runs when
  nothing before it refuses, and also when the refusal is the one of the idle
  before. The worker runs `bash check fix`, where the script's `# modes:` line
  names `fix`, and then `bash check changed`, 840 s for both. A failure's
  output, at most 2000 lines and 51200 bytes of it, is
  the refusal, with "The repository's check failed (exit N after Ns). Fix the
  cause and end again.". A check at its limit refuses nothing, and a work tree
  that the last check left as it is runs no check again. The run is a
  `tool_running` and a `command` event of the tool `check`. A refusal is the
  session's next message, so the session answers and merges main while its
  context holds the work. No refusal, or the same refusal as at the idle
  before, lets the session end. A factoryd that does not answer within 30 s
  refuses nothing. The hand-in runs beside the event stream, and a message that
  reaches the session meanwhile ends it: the agent has its turn, and its next
  idle asks the hand-in again.

`internal/` holds the packages behind them, `k8s/` the manifests Flux
applies from this repository (namespace `factory`).

## factoryd's own network

factoryd holds the LiteLLM master key, the bot password, the S3 keys and
the Hetzner CI token, so its egress is default-deny (`factoryd-egress` in
`k8s/factoryd.yaml`): kube-dns for exactly the names below, the API
server (by entity; factoryd dials the injected
`KUBERNETES_SERVICE_HOST`, no DNS), the `sf-cluster` Postgres instances
on 5432, the in-cluster Forgejo on 3000 (`FORGEJO_URL`; the public host
resolves to the edge gateway; links for people use
`FORGEJO_PUBLIC_URL`), LiteLLM on 4000, the Temporal frontend on 7233,
the S3 endpoint on 443 (its FQDN must match `S3_ENDPOINT`), and
`api.hetzner.cloud` on 443 (build VMs), SigNoz's collector
(`signoz-otel-collector.platform`) on 4318, and SigNoz itself
(`signoz.platform`) on 8080 (the projects' alerts endpoint). Every
callee is named in full and the pod runs with `ndots: 1`, so the first
DNS query is the admitted one. A new callee needs a rule here first.
Ingress (`factoryd-ingress`): the node on 8080 (probes), Forgejo's
webhooks and the gateway's escalation hand-over on 8080, a project's CI
runner pods (namespace label `factory.ai/ci-project`) on 8080 for the alerts
endpoint, SigNoz (`signoz-0` in `platform`) on 8080 for its webhook, and the edge gateway's Envoy (entity `ingress`) on the console
port 8090 only.

