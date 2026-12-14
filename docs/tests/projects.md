# The behaviours of projects that count

The list holds the rows added after the suite was merged. The rest of the part's rows come with the pruning round.

Before the list: clusterobjects_test.go, configalarm_test.go, helpers_test.go, configsource_test.go, imageregistry_test.go, importpoll_test.go, import_test.go, mainpush_test.go, policyapi_test.go, policychecks_test.go, policyloader_test.go, projectrows_test.go, projectwork_test.go, reconcileloop_test.go, registerhooks_test.go, registerseed_test.go, register_test.go, removal_test.go, schemacards_test.go, schemacopies_test.go, staging_test.go, templatecards_test.go, templateupdates_pass_test.go, templateupdates_test.go

| Entry point | Behaviour | What breaks when it is wrong | Test file |
| --- | --- | --- | --- |
| `Remover.Remove` | A project registered again in the month of its removal gets a chat task of its own: the removed registration's closed chat keeps its id and its history. | 6: the human reads the old project's chat in the new one, or loses the old one | `removal_test.go` |
| the registration's cluster objects | On a real API server the registration's roles and policies are admitted and the objects it must not touch are refused. | 4 — a project's roles wider than its own namespace | `projects_register_k3s_test.go` (old; behind the unexported registration steps, and skipped without a cluster) |
