# The behaviours of freeze that count

The list holds the rows added after the suite was merged. The rest of the part's rows come with the pruning round.

Before the list: capwaits_test.go, chat_budget_test.go, chat_tokens_test.go, freezecard_edges_test.go, freezecard_end_test.go, freezecard_face_test.go, freezecard_faults_test.go, freezecard_file_test.go, freezecard_press_test.go, freezecard_refusals_test.go, freezecard_reopen_test.go, freezecard_wake_test.go, freezeretry_test.go, monthalerts_test.go, monthclose_test.go, provider_outage_test.go, store_test.go

## The freeze card and its rows

| Entry point | Behaviour | What breaks when it is wrong | Test file |
| --- | --- | --- | --- |
| `Intake.HealFactoryCloses` | The heal pass leaves a freeze card's recorded close to its watcher: the heal's read lists no freeze card's row, the issue stands open with no new comment, and the watcher's own pass finishes the close. | 1: the factory's heal pass and the watcher take each other's close apart, a card closed twice. | `freezecard_heal_test.go` |
| `Runner.Reconcile` | The run's state reads a card's cap wait out of its last ask's case: the ask's words, the cap's decision and the turn of its period from when the face was written; a later ask of another stop holds no cap wait. | 3: a card parked on its cap never wakes or wakes before the cap turns, and a restored run parks it wrong. | `reconcile_reads_test.go` |
| `Runner.Reconcile` | The run's state reads the card's screening wait out of its ask case too, and a trusted comment written after the face answers it. Reconcile is the run engine's; the row lives with freeze, whose cap and screening code it reads. | 3: a card that waits on its screening never resumes once a trusted person answers it. | `reconcile_reads_test.go` |
| `DeleteConversation` | Deleting a conversation frees the thread of the token that claimed it and only that: another token, another human's and another project's keep theirs. | 6 — a token whose thread is gone still answers into it | `chat_tokens_test.go` |
| `AskFreezeCard`, `FaceFreezeCard`, `EndFreezeCard`, `ReopenFreezeCard` | A freeze card's face, ask, close and reopen are each one write: a refused ask leaves the face as it was, a close of a card that is not waiting, of another source or under a human's close in flight writes nothing, and a refused reopen leaves the card done. | 2 and 6: a face with no ask, or a close and a reopen out of step with Forgejo. | `freezecard_store_test.go` |
