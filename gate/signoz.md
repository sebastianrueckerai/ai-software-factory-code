# SigNoz through the gate

The factory's gate serves SigNoz's reads on gate:8080 with the viewer key already
set. Send no credential. Only these paths answer, all others give 403:

- POST (or GET) /api/v5/query_range: logs, traces and metrics
- /api/v1/logs, /api/v1/traces, /api/v1/alerts
- /api/v1/fields/keys, /api/v1/fields/values, /api/v3/autocomplete/attribute_keys, /api/v3/autocomplete/attribute_values
- /api/v1/services/list, POST /api/v1/services, POST /api/v1/listErrors

The last 20 log lines of namespace factory, newest first (start and end are
milliseconds since the epoch):

    curl -s -X POST http://gate:8080/api/v5/query_range -H 'Content-Type: application/json' -d '{
      "schemaVersion": "v1",
      "start": '"$(date -d '1 hour ago' +%s)000"', "end": '"$(date +%s)000"',
      "requestType": "raw",
      "compositeQuery": {"queries": [{"type": "builder_query", "spec": {
        "name": "A", "signal": "logs", "limit": 20,
        "filter": {"expression": "resource.k8s.namespace.name = '"'factory'"'"},
        "order": [{"key": {"name": "timestamp"}, "direction": "desc"}]}}]}}' | jq '.data.data.results[0].rows[].data.body'

Write a namespace as resource.k8s.namespace.name in a log filter. With the
prefix attribute. a log query finds no rows, and a bare k8s.namespace.name is
ambiguous between the two contexts and only warns before it falls back to
resource. In the filter expression, a log's pod is resource.k8s.pod.name.
Change signal to traces for spans. For a metric, use requestType time_series
and "aggregations": [{"metricName": "k8s.pod.memory.working_set",
"timeAggregation": "avg", "spaceAggregation": "sum"}] in place of limit and order.
