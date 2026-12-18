# 0001. The layers of the code and the direction of imports

Date: 2026-12-17
Decided by: a human
Case: none
Replaces: none

## Situation

The code repository holds one Go module. The Go compiler refuses two packages that import each other. It does not refuse an import that points the wrong way. The run engine, the package `internal/factoryd`, held most of the code. The plan of 2026-12-09 cut parts out of it. A part is a package that holds one function of the factory, such as `internal/roll`. The plan of 2026-12-17 cut more out of the engine: shared terms, the state machine and four more parts. Each cut package needed a place in an order, so that imports point one way only.

## Decision

The code has these layers: the kernel (`internal/kernel`, `internal/ask`), the clients of outside systems (`internal/objects`, `internal/kube`, `internal/forge`, `internal/registry`), the shared terms under `internal/words`, the state machine (`internal/taskflow`), the engine (`internal/factoryd`) and the parts on top of the engine. A part on top imports the engine. The engine imports none of them. The lists of packages are in `architecture/layers.json`. The rule program in `.forgejo/layers` reads that file and refuses the imports below.

## Rules

- `structure/kernel-imports`: the kernel imports no client, no part and not the engine. The plan gives no reason.
- `structure/kernel-below-ask`: `internal/kernel` does not import `internal/ask`. The plan gives no reason. It names one open problem: the cases belong to `ask`, and the event insert in the kernel derives case rows.
- `structure/client-imports`: a client imports no part and not the engine. The plan gives no reason.
- `structure/engine-importers`: only the packages that the file lists import the engine. The plan of 2026-12-09 named `cmd/factoryd` and `internal/console`. The plan of 2026-12-17 added the parts on top. The plan gives no reason for the limit.
- `structure/engine-imports-part`: the engine imports no part on top. Go forbids two packages that import each other, and each part on top imports the engine.
- `structure/words-imports`: a package under `internal/words` imports no part and not the engine. A shared term needs nothing of the engine, so a reader can read the shared terms without the rest of it.
- `structure/taskflow-imports`: the state machine imports no part and not the engine. The reason is the same as for the shared terms. A change to it also reruns fewer test packages: 12 where a change to the engine reruns 25.
- `structure/taskflow-importers`: nothing under the engine imports the state machine. The plan found that nothing in the engine used it. It gives no reason for making that a rule.
