# The behaviours of intake that count

The list holds the rows added after the suite was merged. The rest of the part's rows come with the pruning round.

Before the list: agent_filing_test.go, alertfiling_test.go, alertissue_test.go, alertpasses_test.go, alertstore_test.go, alertsweep_test.go, alertwindow_test.go, cardblock_test.go, chat_filings_test.go, clearedcard_test.go, clearedclose_test.go, clearedgone_test.go, closes_test.go, comments_test.go, doc_test.go, healpass_test.go, helpers_test.go, human_filing_test.go, human_lane_test.go, intakeswitch_test.go, issue_cards_test.go, projectalerts_test.go, pullrequests_test.go, refusals_test.go, repro_test.go, rolls_test.go, signozclient_test.go, signozqueries_test.go, webhook_test.go

## The spine's rows

| Entry point | Behaviour | What breaks when it is wrong | Test file |
| --- | --- | --- | --- |
| `FileAgentTask` | The card_created row the factory's own filing leaves carries the factory as its actor and via, and the card's repository and issue: every reader of the spine places the row by them. | 6: a poke or a digest line that lands on no card, or on the wrong one. | `filing_events_test.go` |
| the SigNoz rules | Every rule file of k8s/alerts that fires on a condition holding at every step of its window sees the whole window, and the restart rules count each start once. | 6: a roll's new ReplicaSet files a bug card for a restart that was a deploy | `alertrules_test.go` |
| `AlertIntake` (an alert on the factory) | An alert on a deployment of the factory's namespace reproduces at the commit its newest recorded roll made live, while the card's work starts from main's head; a deployment no roll records reproduces at main's head. | 1: the agent reproduces against a tree that was never live and misses or invents the fault | `alertfiling_test.go` |
| `RegisterAlertCount` | The alert-count meter reports every kind with every verdict, 0 when the table has none, so a series whose rows moved on reads 0 at once. | 6: an open-alert count that stands at its last value after the alert was judged | `alertcount_test.go` |
