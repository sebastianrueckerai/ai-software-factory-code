# 0002. The store does not grow

Date: 2026-12-09
Decided by: a human
Case: none
Replaces: none

## Situation

The engine had one store type, `PGStore`, with 571 methods in 52 files. `Store` is the interface of the store's calls. It had 248 calls and one implementation on 2026-12-17. For 158 of the calls, only one group of files had callers. `Runner` is the engine's shared type. The plan counted its methods for each part. The plan also found that cards collide on shared declarations. In 30 days, 34% of the merged units changed one of nine such declarations. The plan cuts the engine into parts, and each part owns its tables.

## Decision

`Runner`, `PGStore` and `Store` get no new method, and none of them has a successor. A new method goes on the type of its part. New database code puts its SQL on its part's own store type. That type is a concrete type over the connection pool, with no interface in front of it. Another part changes a table only through an exported function of the part that owns the table. No new top-level name starts with `Pg` and a capital. These two rules belong to the plan that divides the engine. They end with it.

## Rules

- `structure/method-count`: the method counts of `Runner`, `PGStore` and `Store` do not rise above their count at the merge base. The plan says these three have no successor, and that shared declarations make cards collide.
- `structure/pg-name`: no new top-level name starts with `Pg` and a capital. The plan removed every such name. It gives no reason for the ban on new ones.
