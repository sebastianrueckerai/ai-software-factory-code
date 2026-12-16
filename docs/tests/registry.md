# The behaviours of registry that count

The registry part is factoryd's client of Forgejo's container registry: it resolves an image's
manifest and verifies the factory's signature over its digest before an image rolls. Its
production file is `internal/registry/registry.go`. The damage column is the measure's: 1 what
the factory does outside, 2 stored state, 3 no wake or no end, 4 a boundary, 5 replay, 6 what a
human sees or must decide.

| Entry point | Behaviour | What breaks when it is wrong | Test file |
| --- | --- | --- | --- |
| `Registry.Resolve` | A manifest whose body does not hash to the digest asked for, an index without a linux/amd64 image or a body that is no JSON is refused. | 4: an image rolled that is not the one asked for | `registry_test.go` |
| `Registry.Verify` | An image rolls only with a signature by the factory's key over its digest; none, another key, another image's or an altered one is a refusal, an unreachable registry an error. | 4: an unsigned image in production | `registry_test.go` |
