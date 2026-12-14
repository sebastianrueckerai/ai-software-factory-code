# The behaviours of kube that count

The list holds the rows added after the suite was merged. The rest of the part's rows come with the pruning round.

Before the list: client_test.go, clusterfacts_test.go, clusterstore_test.go, deployments_test.go, events_test.go, flux_test.go, hostkey_test.go, incidents_test.go, jobs_test.go, kernelline_test.go, namespaces_test.go, nodes_test.go, nodestorage_test.go, pods_test.go, policies_test.go, secrets_test.go

## The nodes' rows

| Entry point | Behaviour | What breaks when it is wrong | Test file |
| --- | --- | --- | --- |
| `Placer.Read` | an unreadable node list logs once until a read succeeds and admits nothing while it lasts | 3: cards queue with no reason, or start on room nobody measured | `places_test.go` |
| the session cache and its rights | On a real API server carrying k8s/factoryd.yaml's RBAC and admission policy, a project's cache path is shared across its namespaces, factoryd's rights on the cache stop where the policy puts them, and a task pod without limits is refused. | 4 — a sandbox pod admitted without limits, or a cache another project reads | `kube_cache_k3s_test.go` (old; behind the unexported cache and pod builders, and skipped without a cluster) |
| the registration's cluster objects | On a real API server the registration's roles and policies are admitted and the objects it must not touch are refused. | 4 — a project's roles wider than its own namespace | `kube_register_k3s_test.go` (old; behind the unexported registration steps, and skipped without a cluster) |
