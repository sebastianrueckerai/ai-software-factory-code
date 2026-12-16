# The engine

The engine is the code of `internal/factoryd` that no part owns: the work bound with the
admission of the queue (`bounded.go`), what the Runner itself does (`NewRunner`, the boot
sweep of namespaces, the lease admission) and the task end (`taskEnded` in `events.go`)
that frees a slot and wakes the queue. A part's list holds a behaviour of a part's entry
point; this list holds the rest.

| Entry point | Behaviour | What breaks when it is wrong | Test file |
| --- | --- | --- | --- |
| `BoundedWorkflows.Start` | The work bound holds a queued card's start: over its project's bound, on an open dependency, at the project's month cap or with no issue yet it stays queued holding no slot; under them it is stamped admitted before the start; a card past its start and an already admitted card start as their own heal. | 1/4 — the factory starts sessions past the bound and the spend, or a card never starts | bound_test.go |
| `taskEnded` (through `Finish`) | A card's end hands its freed slot to the oldest queued card of its project, in filing order, the issue number breaking a same-second tie. | 3 — a card never starts, or the bound starts the wrong one | pull_test.go |
| `BoundedWorkflows.Start` (unbound cards) | The fix-forward card of a red main and every unbound card start past a full bound holding no slot, and keep the bound's dependency and month-cap waits. | 4 — a merge-queue pause holds the red-main fix | unbound_test.go |
| the bound's counts at a resume | A card back from a wait takes its slot back even past the bound and keeps the time of its first admission; a fresh queued card waits at the bound's reason while the resumes hold it. | 3/4 — the bound holds a resumed card behind fresh ones, or counts it twice | resumed_test.go |
| `AdmitLeases` | A sandbox's egress admits its task's leased servers, in step with the lease registry: the policy follows a lease's address in, and one that ended leaves again. | 4 — a sandbox reaches a server its factory never leased, or cannot reach one it holds | leases_test.go |
| `PGStore.FundCard` | A raise of a card's budget and its card_funded row are one write, parallel raises stop at the card's ceiling, and a ledger row that cannot be written raises nothing. | 1 — the card spends money no ledger row records, or past its ceiling | records_test.go |
| `SettleSpend`, `SettleSpendFinal`, `UnsettledTasks` | A settlement sets the spend to the ledger's sum and books only the difference, none below a nano-euro, the final one books a negative difference on the card's day and runs once. | 1 and 2 — a spend counted twice or never | taskrows_test.go |
| `PGStore.CreateTask` | One live card per issue and per roadmap item: a second filing is refused naming the holder, a final card frees its issue, another repository's number is another issue. | 2 — two agents on one issue | taskrows_test.go |
| `PGStore.InsertIntakeEvent`, `SetSignalled`, `RecordDelivery`, `PruneDeliveries`, `UnaddressedChangeRequests` | A comment is stored once per task and kind whichever path saw it first, its signal claim is exclusive, a webhook delivery is recorded once and pruned after thirty days, and a change request no session answered is the agent's to read. | 2 and 3 — a comment acted on twice or never | taskrows_test.go |
| `OperatorModel.Stream`, `WithCostSink` | One streamed call goes to the gateway on the chat task's account with the conversation in the OpenAI form; its text comes piece by piece and interleaved tool calls come back whole in index order, an answer the output limit cut comes back marked cut, a refusal comes back as the gateway's decision and any other failure as an error naming it, and the cost sink adds only a cost the gateway booked. | 2 and 6 — the chat shows a cut answer as whole, or the spend counts a cost the gateway never booked | operator_test.go |
| `CostsHandler` | `GET /costs` sums the ledger of the days asked, both included, by day and kind and by task with its lines; a range that is no pair of days, runs backwards or spans more than 366 days is refused. | 4 — input from outside reaches the ledger unbounded and 6 — a human reads wrong spend | costs_test.go |
