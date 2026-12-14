# The behaviours of kube that count

The list holds the rows added after the suite was merged. The rest of the part's rows come with the pruning round.

Before the list: client_test.go, clusterstore_test.go, deployments_test.go, events_test.go, flux_test.go, hostkey_test.go, incidents_test.go, jobs_test.go, kernelline_test.go, namespaces_test.go, nodes_test.go, nodestorage_test.go, pods_test.go, policies_test.go, secrets_test.go

## The nodes' rows

| Entry point | Behaviour | What breaks when it is wrong | Test file |
| --- | --- | --- | --- |
| the session cache and its rights | On a real API server carrying k8s/factoryd.yaml's RBAC and admission policy, a project's cache path is shared across its namespaces, factoryd's rights on the cache stop where the policy puts them, and a task pod without limits is refused. | 4 — a sandbox pod admitted without limits, or a cache another project reads | `cache_k3s_test.go` (skipped without a cluster) |
