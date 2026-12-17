# internal/console test rules

One owner per contract, at the strongest boundary that can reach it.

- No test re-asserts a production table (routes, policy lists) that a
  behavioral test already drives. The behavioral test is the proof.
- Every refusal row asserts its exact status code, not a union of codes.
- Fakes mirror the store's guards exactly: a fake missing a store error
  (the wake cap once) keeps the suite green over a production bug.
- A Config field production never wires is a test-only seam. Delete it and
  pay the honest timing cost, or wire it. Do not keep it for tests alone.
- Tests of `internal/factoryd` symbols belong in `internal/factoryd`, those
  of `internal/taskflow` in `internal/taskflow`. A console test of their
  functions misfiles its failures.
