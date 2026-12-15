# The behaviours of kube that count

The kube part is factoryd's client of the cluster's API server: it creates and deletes the
sandbox namespaces, pods and their Cilium egress policies, reads a pod's state and address,
sums the room on each node, and sweeps the cluster's incidents (kernel and guard kills,
restarts, boots, nodes not ready) into the store. What the factory relies on: the client
trusts the cluster alone and survives a token rotation and a throttle, a pod's address is
never an ended pod's, a policy applies as written, the room on a node is summed as the
scheduler sums it, and an incident is recorded once and pruned without losing what
cluster_facts answers.
The damage column is the measure's: 1 what the factory does outside, 2 stored state, 3 no wake
or no end, 4 a boundary, 5 replay, 6 what a human sees or must decide.

| Entry point | Behaviour | Damage | Test |
|---|---|---|---|
| NewInClusterKube | the client trusts the mount's CA alone and reads the token afresh for each request | 4 | client_test.go |
| every call | a 409 is ErrAlreadyExists, a 404 ErrNotFound, a 403 ErrForbidden, any other failure none of them | 3 | client_test.go |
| every call | a 429 with a Retry-After is sent again with the same body, the wait held to 5 s, at most three times; another failure is not retried | 3 | client_test.go |
| PodStatus | the phase, the first container's exit code and the first container that waits, init containers first | 3 | pods_test.go |
| PodIP | a pod's address is its running one alone: none before it has one, ErrPodEnded once it ended | 4 | pods_test.go |
| CreateCiliumNetworkPolicy, ApplyCiliumNetworkPolicy | a sandbox's egress policy is created once, applied where none was or replaced, and reads back | 4 | policies_test.go |
| NodeStorage | the schedulable nodes with the requests of the pods that run on or are pinned to each, as the scheduler sums them; a pod no node holds is unplaced, an unreadable quantity fills its node | 3 | nodestorage_test.go |
| NodeStorage | the pods are read in pages, so no answer outgrows the client's read bound | 3 | nodestorage_test.go |
| ParseKernelLine | a guard kill and a kernel OOM kill name the pod of their cgroup; a line that is no kill is none | 6 | kernelline_test.go |
| Classify | a pod's end is named by the first cause that holds, in order: the worker's own report, a guard kill, a node OOM, node pressure, a reboot, a node not ready, a disruption, a pod gone after a restart or deleted outside, then its own memory, storage or time limit; a kill outside the session's window counts for none, and what has no cause or that the factory stopped itself is unknown; a platform end gives the card its lines, an unknown end none | 6 | death_test.go |
| IncidentSweep.Run | a pass records kills, restarts, boots and nodes not ready once, and a second overlapping pass adds nothing | 2 | incidents_test.go |
| IncidentSweep.Run | a failing source is in the pass's error and the other sources are still recorded | 2 | incidents_test.go |
| PruneClusterFacts | the prune keeps each node's newest boot and every session's death | 2 | clusterstore_test.go |
| the session cache and its rights | On a real API server carrying k8s/factoryd.yaml's RBAC and admission policy, a project's cache path is shared across its namespaces, factoryd's rights on the cache stop where the policy puts them, and a task pod without limits is refused. | 4 | cache_k3s_test.go (skipped without a cluster) |
