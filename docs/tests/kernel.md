# The behaviours of kernel that count

The kernel holds the factory's shared nouns: the task, its hold and its usage, the event, the project, the repository. Its behaviours count where a part relies on them and no part owns them.

## The rows

| Entry point | Behaviour | What breaks when it is wrong | Test file |
| --- | --- | --- | --- |
| `Task.Held` | A card's hold holds until the card ends: a hold on an open card holds, a hold on a done, failed or closed card does not, and a card with no hold is free. | 3 — a held card starts, or an ended card blocks its repository's queue | `task_test.go` |
| `SplitRepo` | A repository splits into owner and name only when both are there and the name holds no slash. | 4 — a card acts on the wrong repository | `task_test.go` |
