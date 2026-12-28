# The worker part

The code the sandbox runs: the opencode adapter, the push rules, the sandbox facts, the identity proxy, the repo map and the git reads of a verdict's evidence. A rig file is not listed: it belongs to the rows whose tests use it.

| Entry point | Behaviour | What breaks when it is wrong | Test file |
| --- | --- | --- | --- |
| `Runner.RunSession` | The worker's opencode stream becomes the session's face: tool calls paired, the end carried, the record kept through a reader's restart. | 2 — the audit and the next session read a corrupted face | opencode_test.go |
| `SyncMerge`, `SyncOnMain` | A session's merge to main refuses to change the factory's own rules (the workflow, migration renames, the pins). | 1 — a merge that should not have happened | pushrules_test.go |
| `RefusePinChange` | A pin file passes as the session started on it or as the clean merge of main writes it, and an agent's edit on top of that merge is refused. | 1 — a session writes any version, or the structure rules' program, past the gate | pushrules_test.go |
| The worker's end push | A push that Forgejo does not answer is tried again for 6 minutes, with a fresh token when the old one was refused. | 2 — a finished session's work is lost in a restart of Forgejo | push_refusal_test.go |
| `pushGate.ask` | The push token may come 5 minutes late, and a stop leaves the ask 30 s. | 2 — a finished session's work is lost in a restart of factoryd | push_refusal_test.go |
| `IdentityProxy` | A request waits for a gateway that takes no connection, and one the gateway took is never sent again. | 2 — a restart of the gateway ends a session | proxy_test.go |
| `Opencode.Run`, `Opencode.Message`, `Opencode.Text` | The opencode adapter turns the served stream into the session's events with calls paired and the end carried, delivers a message only to a running session, fails with its cause when the server dies, ends at once on a stop, and survives an oversize line. | 2/3 — the audit reads a corrupted face; a stopped session never ends | opencode_test.go |
| `Opencode.Text`, `InboundBrief` | An outsider's text and an earlier session's last message stay between their random markers in the brief, and hidden comments of an outsider's card are gone. | 4 — an outsider's text acts as the factory's instruction | opencode_test.go |
| `RepoMap` | A directory's files are listed sorted with each one's first doc line, every line cleaned of control characters and cut at 120 bytes, the whole section stopping at 4 KiB with a count of what it left out. | 5 — a session's brief misses the code's shape or carries a planted line | repomap_test.go |
