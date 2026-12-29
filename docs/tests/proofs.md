# The behaviours of proofs that count

The proofs part writes and keeps the proof of a plan's criteria: a prover session files a test
for each criterion and hold-out, each filing runs at main after the session, the rows are stored outside every
workspace, hold-outs stay secret from the builders, and a card closes only on a full pass at
main. Its production files are `internal/factoryd/proofs*.go`. The damage column is the
measure's: 1 what the factory does outside, 2 stored state, 3 no wake or no end, 4 a boundary,
5 replay, 6 what a human sees or must decide. A wrong pass is the costly failure here.

| Entry point | Behaviour | Damage | Test |
|---|---|---|---|
| CriteriaPass | the prover opens once the foundation card is merged, on main's head, with the prover capability, and starts once | 3 | prover_pass_test.go |
| RunReport | the prover's session gets its guide (the criteria, the hold-outs, the foundation); its filing is stored with no pod beside the session, and the run ends Filed; an escalate beside a stored filing asks, and the answer's run runs the filing with no session; a filing that ran in its session before the move is stored with no run | 2 | prover_session_test.go |
| RunFiledProofs | the filing runs at main after the session, once: every filed test is stored with its result, failed, passed or not built alike, and the plan owes the prover nothing more; a runner pod the cluster refuses counts no run; with no node room the run creates no pod and loses its room | 1 | filing_test.go |
| RunFiledProofs | a run's JUnit report is read by the name of the test the filing asked for; a broken, cut-off or oversized report is no report | 1 | filing_test.go |
| FileProofs | a filing is refused for its shape, and one of the right shape is stored with no result and no pod: a path outside the repository or under the workflows, a shared path, a flag for a suite, a pattern for a name, a file that is no test, a file outside a proofs directory, a suite that does not hold its path, a Go file that does not parse or declares no func of its name with a test's signature, code past the size bound, a missing proof or artifact | 4 | filing_test.go |
| FileProofs | only a running prover of an open plan files; the refusals on the timeline name a hold-out by its entry alone, and an entry that shares only its suite or only its name with a hold-out is masked as well | 4 | filing_test.go |
| hold-outs | the confirmation round proposes hold-out claims without code in one model call; the confirming answer waits until a person decided every proposal | 6 | holdout_test.go |
| GateCriteria | a hold-out the gate does not open stays stored, its dry verdict named by entry; a pod that ends before the hold-outs fails the gate and lands nothing | 2,4 | holdoutgate_test.go |
| ProofsAtMain | on a red main no proof runs, and the answer names what the card waits for | 1 | atmain_cases_test.go |
| ProofsAtMain | a card closes only on a full pass at main; a criterion not met is named without its test, a pod that ends early, a proof judged broken or a human criterion is not met, and an unread branch fails closed | 1 | atmain_test.go, atmain_cases_test.go |
| proofs judgment | the stored proofs are judged in one call, once, each with its result at main and a meaning of its own; a test that passed at main needs its `asserts` answer, and a row judged before that question is judged again; a proof the plan cannot make pass opens one case naming each | 6 | judgment_test.go |
| proofs judgment | a `cannot_pass` label of an earlier revision never climbs: its stored test runs at main again, beside a filing in one pod or in a run of its own with no session, and is judged on the new result; a prover of an earlier revision leaves it, and an opened test stays as it is | 6 | prover_pass_test.go |
| CriteriaPass | the pass leaves the stored tests to a running prover's judgment, and judges them once it ended without one | 6 | prover_pass_test.go |
| Act | a settle of the judgment's ask names every test it keeps; a list that leaves one out is refused with the answers that drop it or send it back, for the agent and the human alike | 6 | judgment_test.go |
| check-in rung 1 | a drop needs its evidence whole (one object, a known kind, its fields, a ref of head or main, a path inside the repository) and its why; its evidence is read at the cited ref and a claim the ref contradicts or a check that cannot be read is refused; only a drop takes a finding out of the next session | 1 | evidence_test.go |
