# The behaviours of metrics that count

The metrics part computes the figures of the project's metrics page from the factory's own rows, records the fact events those figures read, and exports the meters and spans that show the factory's own health. A figure a human reads on the page is a behaviour that counts: a wrong figure sends a human to the wrong decision.

Before the list: helpers_test.go, report_seed_test.go

## The rows

| Entry point | Behaviour | What breaks when it is wrong | Test file |
| --- | --- | --- | --- |
| `MetricsStore.ProjectMetrics`, window | A report reads seven weekly buckets that end where its window ends. | 6 — every figure shows the wrong days | `window_test.go` |
| `MetricsStore.ProjectMetrics`, repository | A project's report counts only its own repository's rows. | 6 — one project's page shows another's deploys and spend | `window_test.go` |
| Deploys and lead time | A deploy is a project roll in its week, and lead time runs from the card's first merge to the roll. | 6 — deploy count or lead time wrong | `delivery_test.go` |
| Spend | Spend is the ledger euros per week, chat tasks included, and per card the median of ledger totals. | 6 — spend shown wrong | `spend_test.go` |
| Tool and model spend | Tool euros split from text-model euros, and model euros share by class. | 6 — the mix shows a model as a tool or the reverse | `spend_test.go` |
| `MetricsStore.ProjectMetrics`, every figure | Card cycle, change failure, reverts and refiles, time to restore, tokens per card, served by, interventions, escalated share, cases per card, cases by rung, human wait, case money, human blocked, review acceptance, self deploys, diff size and chat tool work compute from the factory's rows as derived by hand. | 6 — the page shows a wrong figure, and case money a wrong bill | `world_test.go` |
| `HoldIntervalFact.Event` | A production hold is one events row, whichever retry records it first. | 2 — a retry records a hold twice and the wait doubles | `fact_events_test.go` |
| `Passes.Run` | A pass run past its bound is cancelled, logged and flagged late. | 3 — a hung pass stops the loop with no flag | `passes_test.go` |
| `AcquireWorkLock` | A second work lock waits until the first releases. | 1 — two factoryds run the work together | `worklock_test.go` |
| `WorkLock.Keep` | A lock whose connection was lost is taken again, and the work runs on when the first try takes it. | 3 — a blink of the database stops the work | `worklock_test.go` |
| `WorkLock.Keep` | While the database is away the work is paused, and it starts again once the lock is held and the pause has ended. | 1 — a factoryd works on without the lock | `worklock_test.go` |
| `WorkLock.Keep` | It ends when another factoryd holds the lock, also while the pause drains, or at its bound. | 1 — two factoryds run the work together | `worklock_test.go` |
| `WorkLock.Keep` | It ends when the pool answers nothing for its bound. | 3 — nothing restarts a factoryd that reads no database | `worklock_test.go` |
| `WorkStarts.Admit`, `Detached` | A pause ends the requests in flight and what they detached. | 1 — a request writes without the lock | `workstarts_test.go` |
| `WorkStarts.Pause` | A pause waits for the loops to end, and the next Open starts each once. | 1 — a loop runs without the lock, or twice | `workstarts_test.go` |
| `WorkStarts.End` | The end of the work waits for its bound at most, and no Open starts the work again. | 1 — a stopping factoryd works on beside the next | `workstarts_test.go` |
| `WorkStarts` | Steps wait until the work opens, then run in order. | 1 — work starts before the lock is held | `workstarts_test.go` |
