# The behaviours of the messenger that count

The list holds the rows added after the suite was merged. The rest of the part's rows come with the pruning round.

Before the list: chat_card_threads_test.go, chat_messages_test.go, chat_pages_test.go, chat_proposals_test.go, chat_rig_test.go, chat_task_spend_test.go, chat_threads_test.go, discord_connect_test.go, helpers_test.go, links_test.go, outbox_rows_test.go, poke_deliveries_test.go, poke_pass_test.go, poke_rows_store_test.go, poke_rows_test.go, sender_asks_test.go, sender_pass_test.go, sender_rig_test.go, session_message_test.go, settle_case_test.go, settle_lines_test.go, settle_rule_test.go, settle_waits_test.go, telegram_connect_test.go, wake_climbed_test.go, wake_nonwaking_test.go, wake_refill_test.go, wake_refused_test.go, wake_rig_test.go, wake_text_test.go, wake_timers_test.go, wake_turns_test.go, wake_venue_test.go, wake_watch_test.go

## The inbox's rows

| Entry point | Behaviour | What breaks when it is wrong | Test file |
| --- | --- | --- | --- |
| `MonitorEvents`, `SetMonitorCursor` | the monitor's read answers its kinds past its cursor, oldest first up to the limit, a kind that is not the monitor's between them skipped; the first read answers nothing and the cursor never moves back | 3 and 6: a board event flags a card twice and asks the human again, or a flag is never raised and a wait goes unnoticed | `monitor_cursor_test.go` |
| `NewestAskCase` | the run's newest ask is the card's ask: a monitor flag beside it, newer and at the human, is left out, so a human's answer settles the run's case and no flag is answered by mistake | 2: a decision recorded on the wrong case, the run's ask left standing | `monitor_askcase_test.go` |
