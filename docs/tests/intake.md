# The behaviours of intake that count

The intake part is the factory's door for signals from outside: Forgejo's webhook, issues and
comments from anyone, pull request events, SigNoz alerts and the project alerts, with the heal
pass that re-reads Forgejo for what a lost webhook missed. Everything it reads comes from outside
and is checked at this door: who sent it, who may steer a card, what a card may ask for. Its
production files are `internal/intake/*.go` and the rule files of `k8s/alerts`. The
damage column is the measure's: 1 what the factory does outside, 2 stored state, 3 no wake or no
end, 4 a boundary, 5 replay, 6 what a human sees or must decide.

| Entry point | Behaviour | Damage | Test |
| --- | --- | --- | --- |
| the Forgejo webhook | only a signed delivery of a bounded body is taken; a redelivery is processed once, a failed one again | 4,5 | `webhook_test.go`, `comments_test.go` |
| the Forgejo webhook | a push to main reaches MainPushed, and its failure fails the delivery | 3 | `webhook_test.go` |
| issues | an issue files the card its labels and poster ask for, its budget the block's capped by the track's, and an unreadable block files none | 1,6 | `issue_cards_test.go` |
| issues | an outsider's roadmap and refile fields are refused, a refused issue is told once, the refusal comment masks credentials, and a repro command may not leave the workspace | 4 | `refusals_test.go`, `repro_test.go` |
| issues | a human card and its ask land in one transaction, and a failed one is filed whole on redelivery | 2 | `human_filing_test.go` |
| the intake switch | the switch is open until closed, and keeps who set it | 6 | `intakeswitch_test.go` |
| comments | only a writer's comment steers a card, and the gate's user is never trusted | 4 | `comments_test.go` |
| closes | an issue's close ends or signals its card only from a writer or the bot's recorded close | 4 | `closes_test.go` |
| pull requests | a new push withdraws the merge approval of another head, and the merge queue's sync to the head the request names leaves it standing; only a head on the bot's fork is the card's pull request, and its merge records the commit | 3,4 | `pullrequests_test.go` |
| the heal pass | what lost webhooks missed is signalled once and issues they missed are taken in; a non-writer's close is recorded once and signals nothing | 3,5 | `healpass_test.go` |
| the heal pass | a comment on a queued or a running card whose webhook was lost reaches the run once, and one that arrived is not sent again; a quiet card is not read again | 3,5 | `healpass_test.go` |
| the heal pass | a card at its approval whose merge request was withdrawn with none after it gets `ask_again` on every pass until a request stands, and a read of Forgejo that failed is read again on the next pass | 3 | `healpass_test.go` |
| the alert webhook | only its basic auth is taken; a firing files one bug issue and an agent card per fingerprint, a firing again is a comment, and the issue is sanitised | 1,4 | `alertfiling_test.go`, `alertissue_test.go` |
| the alert window | a restart rule firing inside a roll is held, a resolve inside the window is the roll's noise, and a firing past the window files | 1,6 | `alertwindow_test.go` |
| the alert window | the runs of one CronJob that fail one after the other are held in turn and join one card | 6 | `alertjobhold_test.go` |
| the alert window | an alert that starts under a move's pause, or after the merge of its card, files nothing until 10 minutes after the card ended; then one that cleared is noise, and one that still fires files a card, one for each rule. While a card without a pause waits for a human, alerts file at once. An event files at once in a move too, and its card names the move, but a failed Job of the machinery that the move uses files nothing: `node-update` for the nodes, `part-guard` for stored data and the base layer | 1,6 | `alertmove_test.go` |
| the alert window | a failed Job of `part-guard` or `node-update` stands as long as its state names a stop, whatever its later runs came to | 1,6 | `alertmove_test.go` |
| the alert webhook, the sweep | a firing of a rule with a hold files no card until the hold ends, one that clears before files none, and each is recorded with both its times | 6 | `repetition_test.go` |
| the alert webhook | a clear ends a human card at every rung, whoever acted on it; a card that ended takes no firing, and an alert that outlives its card files again 30 minutes later, unless a human ended the card; a joined alert files its own card once the card it joined ended | 2,3 | `alertjoin_test.go`, `repetition_test.go` |
| the alert webhook | a rule that flaps files one card, and each firing counts; the second refile of one start is a human's card that names the two before it; a bare close of the issue ends no firing | 2,6 | `repetition_test.go` |
| the issue webhook | a bare close of a notice's issue, or of the platform deaths' card, opens the issue again with one comment and ends no card; an answer's close and the factory's own end it | 6 | `comments_test.go` |
| `CloseClearedCard`, `HealFactoryCloses` | a clear that Forgejo did not take, or that factoryd died after, leaves the owed close in the store; the heal closes the issue once, with one comment that holds both times and the label of the end | 2,5 | `repetition_test.go` |
| `ClearPass` | a card whose alert cleared with no delivery of the clear ends at the next pass with both times; one that fires and an event's stay | 2,3 | `repetition_test.go` |
| `RepetitionPass` | December's firings open the analysis cards on their days; 15 failed jobs open one; a firing during an analysis still gets its own card | 2,6 | `repetition_test.go` |
| the alert sweep | a filing that failed after its row was accepted is finished by the sweep | 2 | `alertsweep_test.go` |
| the SigNoz rules | a rule that fires on a condition held over its window sees the whole window, and the restart rules count each start once, so a roll's new ReplicaSet files no bug card | 6 | `alertrules_test.go` |
| SigNoz, the project alerts | a promotion's poll passes only on a finished rollout of its digest, and a source that cannot be read is an error, never an empty list; a project's read token reads only its namespaces, and a kernel line query takes only its own UID | 4 | `projectalerts_test.go`, `signozclient_test.go`, `signozqueries_test.go` |
| the roll write | only a digest and a commit of the right shape reach the table, and the write outlives the poll | 2,4 | `rolls_test.go` |
