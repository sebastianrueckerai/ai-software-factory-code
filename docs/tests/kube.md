# The behaviours of kube that count

The list holds the rows added after the suite was merged. The rest of the part's rows come with the pruning round.

Before the list: client_test.go, clusterfacts_test.go, clusterstore_test.go, deployments_test.go, events_test.go, flux_test.go, hostkey_test.go, incidents_test.go, jobs_test.go, kernelline_test.go, namespaces_test.go, nodes_test.go, nodestorage_test.go, pods_test.go, policies_test.go, secrets_test.go

## The nodes' rows

| Entry point | Behaviour | What breaks when it is wrong | Test file |
| --- | --- | --- | --- |
| `Placer.Read` | an unreadable node list logs once until a read succeeds and admits nothing while it lasts | 3: cards queue with no reason, or start on room nobody measured | `places_test.go` |
