# The engine

The engine is the code of `internal/factoryd` that no part owns: the work bound with the
admission of the queue (`bounded.go`), what the Runner itself does (`NewRunner`, the boot
sweep of namespaces, the lease admission) and the task end (`taskEnded` in `events.go`)
that frees a slot and wakes the queue. A part's list holds a behaviour of a part's entry
point; this list holds the rest.

| Entry point | Behaviour | What breaks when it is wrong | Test file |
| --- | --- | --- | --- |
| `BoundedWorkflows.Start` | The work bound holds a queued card's start: over its project's bound, on an open dependency, at the project's month cap or with no issue yet it stays queued holding no slot; under them it is stamped admitted before the start; a card past its start and an already admitted card start as their own heal. | 1/4 — the factory starts sessions past the bound and the spend, or a card never starts | bound_test.go |
| `BoundedWorkflows.Start` (the refusal record) | A refused admission records why on the card and the first time it said so: a repeat keeps the time, a new reason restarts it, and the admission clears both. | 6 — the human reads a queue that never says why, or says a wrong since | refusal_test.go |
| `taskEnded` (through `Finish`) | A card's end hands its freed slot to the oldest queued card of its project, in filing order, the issue number breaking a same-second tie. | 3 — a card never starts, or the bound starts the wrong one | pull_test.go |
| `BoundedWorkflows.Start` (unbound cards) | The fix-forward card of a red main and every unbound card start past a full bound holding no slot, and keep the bound's dependency and month-cap waits. | 4 — a merge-queue pause holds the red-main fix | unbound_test.go |
| `CountAdmitted`, the parks | A card parked on a person, on a dependency or on its image holds no slot: entering the wait pulls the next queued card of the project, and the answered card resumes running even at a full bound. | 3 — a slot held by a card that waits for nobody's answer, the queue starved behind it | parks_test.go |
| `BoundedWorkflows.Signal` | A close passes the bound to a queued card, an answer or change request is refused with the card kept queued, and the slot-free wake passes only while a slot is free. | 3 — a close never lands, or a signal starts a card over the bound | signals_test.go |
| the bound's counts at a resume | A card back from a wait takes its slot back even past the bound and keeps the time of its first admission; a fresh queued card waits at the bound's reason while the resumes hold it. | 3/4 — the bound holds a resumed card behind fresh ones, or counts it twice | resumed_test.go |
| `AdmitLeases` | A sandbox's egress admits its task's leased servers, in step with the lease registry: the policy follows a lease's address in, and one that ended leaves again. | 4 — a sandbox reaches a server its factory never leased, or cannot reach one it holds | leases_test.go |
| `BootSweep` | Boot keeps only the namespaces of live tasks: a namespace of a task that ended goes, the CI spawner's stay. | 4 — ended tasks' namespaces and their secrets pile up | namespaces_test.go |
| `NewRunner` | The runner refuses a configuration it cannot serve: the egress canary and direct IP must be name:port and IP:port off the sandbox's DNS allowlist, and the sandbox base, registry, gateway, git base URL and leases are required. | 4 — the factory serves with a sandbox whose boundary cannot hold | runnerconfig_test.go |
