# The behaviours of dephealth that count

The dependency prober exercises the factory's own dependencies on a clock (the object store both
ways, the provider's control-plane API, Forgejo, Postgres, Temporal and OpenBao) and keeps each
one's latest state for the console's status line. Its production file is
`internal/dephealth/dephealth.go`. The damage column is the measure's: 1 what the factory does
outside, 2 stored state, 3 no wake or no end, 4 a boundary, 5 replay, 6 what a human sees or must
decide.

| Entry point | Behaviour | What breaks when it is wrong | Test file |
| --- | --- | --- | --- |
| `Prober.Run` | A dependency that fails once whispers; two failures in a row mark it down with the error, and the next success marks it up at once. | 6: the status line names an outage that is one failed request, or hides a real one | `dephealth_test.go` |
