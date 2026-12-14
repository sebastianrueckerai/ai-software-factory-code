# The behaviours of metrics that count

The metrics part computes the figures of the project's metrics page from the factory's own rows, records the fact events those figures read, and exports the meters and spans that show the factory's own health. A figure a human reads on the page is a behaviour that counts: a wrong figure sends a human to the wrong decision.

Before the list: activities_test.go, divide_seed_test.go, helpers_test.go, plan_seed_test.go, plans_fixture_test.go, report_seed_test.go

## The rows

| Entry point | Behaviour | What breaks when it is wrong | Test file |
| --- | --- | --- | --- |
| `MetricsStore.ProjectMetrics`, window | A report reads its window as whole days, the equal window before it, and seven weekly buckets that end where the window ends. | 6 — every figure shows the wrong days | `window_test.go` |
| `MetricsStore.ProjectMetrics`, previous window | A previous window with no rows reads absent for a median and zero for a count. | 6 — an empty week shows a median of zero, or a count that looks unknown | `window_test.go` |
| `MetricsStore.ProjectMetrics`, repository | A project's report counts only its own repository's rows. | 6 — one project's page shows another's deploys and spend | `window_test.go` |
| `MetricsStore.ProjectMetrics`, flow panels | Every flow panel reads the window, the window before it and seven weeks, and holds to its repository. | 6 — a panel shows rows outside its span or of another project | `flow_panels_test.go` |
| Deploys and lead time | A deploy is a project roll in its week, and lead time runs from the card's first merge to the roll. | 6 — deploy count or lead time wrong | `delivery_test.go` |
| Throughput, card cycle, change failure | Throughput counts done cards, card cycle is their median, change failure is the reverted share. | 6 — the speed and quality figures are wrong | `delivery_test.go` |
| Reverted cards | A reverted card is refiled when an alert of its fingerprint was raised at the revert, otherwise bare. | 6 — a revert is called refiled or bare wrongly | `delivery_test.go` |
| Time to restore | Time to restore runs from the alert to the done fix card of its fingerprint. | 6 — recovery time wrong | `delivery_test.go` |
| The factory's own deploys | The factory's own project deploys by its rolls, one deploy per roll, lead time from the CI run of the rolled commit. | 6 — the factory's own deploy figures wrong | `self_test.go` |
| CI duration | CI duration is the median run of the window. | 6 — the CI figure wrong | `ci_test.go` |
| Diff size | Diff size is the median files, insertions and deletions of the done cards that have a measured diff. | 6 — the size figure wrong | `diff_test.go` |
| Chat work | Chat work sums the assistant's tool calls. | 6 — the chat figure wrong | `chat_test.go` |
| Session time | Session wall time splits into command classes and tools, with the longest command named. | 6 — a human reads where session time went wrongly | `session_time_test.go` |
| Sessions per card | A card's sessions are the distinct starts of its lifetime; a card with missing or partial start evidence sits out the average. | 6 — the average counts sessions that never ran | `sessions_per_card_test.go` |
| Spend | Spend is the ledger euros per week, chat tasks included, and per card the median of ledger totals. | 6 — spend shown wrong | `spend_test.go` |
| Tool and model spend | Tool euros split from text-model euros, and model euros share by class. | 6 — the mix shows a model as a tool or the reverse | `spend_test.go` |
| Tokens per card | Tokens per card is the mean over done cards. | 6 — token figure wrong | `spend_test.go` |
| Served by | The serving deployments are named, with the tail folded into other. | 6 — the page names the wrong deployment | `spend_test.go` |
| Economics, fit | Euros per merged line comes from a fit over the merged cards; zero merged lines read undefined. | 6 — the page shows a cost per line the data does not give | `economics_test.go` |
| Economics, cohort | The cohort is the cards by their first merge, reads the merged head and not a later one, and names every hole in the coverage. | 6 — the figure counts the wrong cards without saying so | `economics_test.go` |
| Cases | Cases per card counts the cases of ended cards and the rungs share the ended cases. | 6 — the page shows wrong case counts | `cases_test.go` |
| Human wait | Human wait runs from the first human step of a case. | 6 — wait time wrong | `cases_test.go` |
| Case money | Case money counts the resolution and the spend after it, up to the next case. | 6 — what a case cost is wrong | `cases_test.go` |
| Human blocked | Human blocked is the share of the cards' lifetime spent waiting for a human. | 6 — the page hides how long humans hold the factory | `humans_test.go` |
| Review acceptance | Review acceptance counts reviews that did not send the card back. | 6 — acceptance wrong | `humans_test.go` |
| Interventions | Interventions count the human events per done card. | 6 — the human load shown wrong | `humans_test.go` |
| Escalations | Escalations and the escalated share count the escalation alerts of the window's cards. | 6 — escalations shown wrong | `humans_test.go` |
| Gate above bound | A card above its line bound counts once, whatever policy later says. | 6 — the bound figure wrong | `line_bounds_test.go` |
| Gate reading coverage | A reading measures its card only when complete, and each hole is named in the coverage. | 6 — a half reading counts as a measurement | `line_bounds_test.go` |
| Review evidence | A not-reviewed answer counts once per attempt over the genuine answers; a span judged with no hole is a proven zero. | 6 — the page claims no review where reviews were missing | `reviews_test.go` |
| Hold waits | Hold wait is the union of the holds clipped to each span; a hold still on ends at the report's time or the span's end. | 6 — a doubled hold doubles the wait | `holds_test.go` |
| Group open time | A group's open time is the mean from its first child merge to its first closure. | 6 — group time wrong | `group_hours_test.go` |
| Cuts | A cut counts once; a group counts closed only at the span's end. | 6 — cuts or closed groups shown wrong | `cuts_test.go` |
| Replans | A replan counts once per plan revision, under the origin the span saw. | 6 — replans counted twice or under the wrong origin | `replans_test.go` |
| Plans by rounds | A plan counts by the rounds it ran up to its closure. | 6 — rounds shown wrong | `plans_by_rounds_test.go` |
| Card filings | A card key's original filing counts once, at its own instant and round. | 6 — filings counted again on every refile | `card_filings_test.go` |
| `HoldIntervalFact.Event` | A production hold is one events row, whichever retry records it first. | 2 — a retry records a hold twice and the wait doubles | `fact_events_test.go` |
| `PlanFilingFact.Event` | A filing is one row per plan and revision, and a card's own row is one row per key. | 2 — a retried filing records twice | `fact_events_test.go` |
| `GateHeadFact.Event` | A gate head is one row per card and head, keeping the first reading. | 2 — a retried gate records a second reading | `fact_events_test.go` |
| `Passes.Run` | A pass run past its bound is cancelled, logged and flagged late. | 3 — a hung pass stops the loop with no flag | `passes_test.go` |
| `Passes.RegisterLate` and ages | The meters name every pass; a hung pass ages from its start. | 6 — the factory looks healthy while a pass hangs | `passes_test.go` |
| `OpenActivities` | The meter reports the oldest running run per activity name and drops a run when it ends. | 6 — a stuck activity is not seen | `openactivities_test.go` |
| `ActivitySpans` | An activity runs in a span named after it, a failed one in error by name only, and a task's activity carries the task id. | 6 — traces show no task or leak an error's text | `spans_test.go` |
| `AcquireWorkLock` | A second work lock waits until the first releases. | 1 — two factoryds run the work together | `worklock_test.go` |
| `WorkLock.Keep` | A lost lock connection is reported. | 1 — a factoryd works on without the lock | `worklock_test.go` |
| `WorkStarts` | Steps wait until the work opens, then run in order. | 1 — work starts before the lock is held | `workstarts_test.go` |
