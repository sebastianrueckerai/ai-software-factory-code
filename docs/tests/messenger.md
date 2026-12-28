# The behaviours of the messenger that count

The messenger carries the factory's words to humans and their answers back: the inbox pokes, the copies the sender sends to Telegram and Discord, the settle rule that closes an ask, and the Waker that starts the project agent's turns. Its production files are `internal/messenger/*.go` and `internal/monitor/monitor.go`, and in the engine the two pieces that talk to a running session or climb the ladder, `session_message.go` and `session_wakereply.go`. The damage column is the measure's: 1 what the factory does outside, 2 stored state, 3 no wake or no end, 4 a boundary, 5 replay, 6 what a human sees or must decide.

| Entry point | Behaviour | What breaks when it is wrong | Test file |
| --- | --- | --- | --- |
| `TakeProposal` | A proposal is taken once, by its own human, on its own project, as its own kind, until it expires. | 4: one human runs another's proposed action, or one action runs twice | `chat_proposals_test.go` |
| `ConsumeMessengerCode`, `Telegram.Update` | A connect code binds its login's private chat once and only while it lives; a group never binds; another login binding the chat takes it; /stop unlinks. | 4: a stranger's chat receives a project's notifications | `connect_test.go` |
| `Telegram`, `Discord` | A venue's refusal or failed connection never names the bot token or the client secret. | 4: a secret in a log or an error | `connect_test.go` |
| `NewestAskCase` | The run's newest ask is the card's ask: a monitor flag beside it, newer and at the human, is left out. | 2: a decision recorded on the wrong case, the run's ask left standing | `monitor_askcase_test.go` |
| `MonitorEvents`, `SetMonitorCursor` | The monitor's read answers its kinds past its cursor, oldest first up to the limit; the first read answers nothing and the cursor never moves back. | 3 and 6: a board event flags a card twice, or a wait goes unnoticed | `monitor_cursor_test.go` |
| `Poker.Pass`, `DeliveriesDue` | A poke writes one outbox row per connection whose level passes it; a repeat or a project with messengers off writes none. | 6: a human gets copies they turned off, or none of what needs them | `poke_deliveries_test.go` |
| `Poker.Pass` | The poker writes each event that concerns a human into the inboxes of the notify list, else the approvers, once: no history, a repeat counts on its row, a turn in flight queues it, a merge on a red main names its repair card. | 6: a human misses a card that needs them, or reads it twice | `poke_pass_test.go` |
| `Poker.Pass` | The human who changes a project's autonomy is not poked about it, whatever their level. | 6: a human is poked about their own action | `poke_pass_test.go` |
| `Sender.Pass` | A due row goes once to its human's venue with the link to its card. | 6: a notification lost or sent twice | `sender_pass_test.go` |
| `Sender.Pass` | An ask that settled before its copy went sends nothing, and a sent copy is edited once to say it settled. | 6: a human answers an ask already settled | `sender_pass_test.go` |
| `Sender.Pass` | Only a human who still writes the project is sent its rows; one who lost access loses the rows and the level; an unreadable check holds every row back. | 4: a human without access reads a project's events | `sender_pass_test.go` |
| `Sender.Pass` | A venue's rate limit waits as named, a busy venue backs off to the sixth try, a refusal no retry fixes fails the row, a gone chat loses its link. | 1: a venue hammered, or rows retried forever | `sender_pass_test.go` |
| `SettleOf` | An ask row settles on the first event after it that ends its own ask, case or approval, and moves on once its card moves on; another case's answer leaves it open. | 6: an answered ask still asks, or an open one reads settled | `settle_test.go` |
| `Answers` | Only a human's typed words or their press of the row itself answer a chat row. | 6: a wake's own row closes a human's ask | `settle_test.go` |
| `Waker.Pass` | A case handed to rung 2 wakes one turn on the inbox, once even when its rows are read again; a second climb wakes again. | 3: the project agent never takes a case, or takes it twice | `wake_climbed_test.go` |
| `Waker.Pass` | A case handed to rung 2 twice in one batch wakes once, counted and named once, and both rows are marked. | 3: the project agent takes a case twice in one turn | `wake_climbed_test.go` |
| `Waker.Pass` (the turn's time) | A case's wake states its turn's time on its first line, `limits.case_turn_time` or 10m when absent. | 2: the agent reads its time as unbounded and spends it on reads | `wake_climbed_test.go` |
| `Waker.Pass` (a human card's question) | The wake names the calls that end the case, and the choices a human alone takes. | 3: the agent tries calls that no case takes | `wake_climbed_test.go` |
| `Waker.Pass` | No ask and no approval row wakes the agent. | 3: the agent answers what the human must decide | `wake_nonwaking_test.go` |
| `Waker.Pass` | No turn starts inside the turn gap, and a failed turn waits a minute's cooldown before the same cause starts again. | 1: turns started in a loop, spending money | `wake_nonwaking_test.go` |
| `Waker.Pass` | A queue below its threshold under an open intake wakes one roadmap pull per roadmap head. | 3: the queue runs dry, or the same roadmap is pulled again and again | `wake_refill_test.go` |
| `Waker.Pass` | A wake the console refuses because the chat is at its budget is held, files no card, and wakes once the chat is funded. | 1 and 3: turns refused in a loop, or the held cause lost | `wake_refused_test.go` |
| `Waker.Pass` | The marks and the cursor are rows: a restart changes nothing. | 5: a restart wakes everything again | `wake_text_test.go` |
| `AddChatWatch`, `AddChatTimer` | A project holds sixteen watches and timers; a card has one watcher. | 1: watches without bound, or two humans' turns on one card | `wake_timers_test.go` |
| `Waker.Pass` | One project's failing pass holds only that project back. | 3: one broken project stops every project's wakes | `wake_timers_test.go` |
| `Waker.Pass` | A wake whose venue is gone drops its watch and is not retried. | 3: a dead watch retried forever and blocking the cursor | `wake_venue_test.go` |
| `Waker.Pass` | A watched card's move wakes one turn on the watching thread, at most once a minute. | 3: the watcher never hears of the move, or hears it in a loop | `wake_watch_test.go` |
| `Waker.Pass` | A due timer fires once on its thread with its note. | 3: a timer never fires or fires twice | `wake_watch_test.go` |
| `OpenWakeReply`, `ReadWakeReply` | A wake turn's reply opens one case; a first read that would reach the human is read once more, on premium, and the second read ends the case; a read with none in progress is refused; a spent judgment budget opens no read. | 2 and 4: a reply read on premium in a loop, or read with no money left | `wakereply_test.go` |
