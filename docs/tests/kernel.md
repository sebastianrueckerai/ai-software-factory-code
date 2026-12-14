# The behaviours of kernel that count

The kernel holds the factory's shared nouns: the task, its hold and its usage, the event, the project, the repository and the moments a text names. Its behaviours count where a part relies on them and no part owns them.

Before the list: kernel_retrywait_test.go

## The rows

| Entry point | Behaviour | What breaks when it is wrong | Test file |
| --- | --- | --- | --- |
| `Task.Held` | A card's hold holds until the card ends: a hold on an open card holds, a hold on a done, failed or closed card does not, and a card with no hold is free. | 3 — a held card starts, or an ended card blocks its repository's queue | `task_test.go` |
| `Moments.Say` and `Moments.In` | A text's moment is said once per words, with "UTC" after every layout but RFC 3339, and a text keeps only the moments it says. | 5 — the screen shows a time twice, or a time the text no longer says | `task_test.go` |
| `SplitRepo` | A repository splits into owner and name only when both are there and the name holds no slash. | 4 — a card acts on the wrong repository | `task_test.go` |
