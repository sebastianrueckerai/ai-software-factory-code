# The behaviours of forge that count

The list holds the rows added after the suite was merged; this round added none: the rows its old in-memory store held are held by the suites that own them now. The rest of the part's rows come with the pruning round.

Before the list: actions_test.go, admin_test.go, answers_test.go, branches_test.go, branchsweep_test.go, comments_test.go, commits_test.go, contents_test.go, diffs_test.go, exports_test.go, forge_test.go, forks_test.go, githubsync_test.go, issues_test.go, joblogs_test.go, labels_test.go, land_test.go, merges_test.go, mirrors_test.go, mirrorstore_test.go, projectrepos_test.go, pulls_test.go, pushmirrors_test.go, runners_test.go, statuses_test.go, tokens_test.go, writers_test.go
## The rows

| Entry point | Behaviour | What breaks when it is wrong | Test file |
| --- | --- | --- | --- |
| `Completion` (the live revocation) | Against a live Forgejo and LiteLLM, a task's Forgejo tokens and its LiteLLM key work before the completion reconcile and are refused after it. | 4 — a finished card's credentials stay valid | `forge_revoke_live_test.go` (old; behind the unexported reconcile, and skipped without the live variables) |
