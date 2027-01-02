# Console (task 54)

The console's approvals were first proven live on this task.

`internal/console`, served by factoryd on `:8090` (`-console-addr`) behind its
own Service `factoryd-console` and the HTTPRoute `console` on the edge
gateway's `https-console` listener (https://console.aisoftwarefactory.world);
the webhook and intake API on `:8080` stay in-cluster. Server-rendered
`html/template` with htmx 2.0.11 vendored in `internal/console/static` (sha256
pinned by a test), no build step. Every EUR amount shows four decimals: a
task's model calls cost fractions of a cent. Every time a screen shows is a
`<time datetime>` of the instant in UTC. The server writes its text in
Europe/Berlin (CET, CEST). `static/time.js` writes it again in the browser's
own zone, on load and after every swap. The periods the caps and the ledger
count still turn at 00:00 UTC. A text that the agents, an issue or a messenger
also read says its times in UTC words and keeps each instant beside its words
(`moments`). Such texts are an ask's row and its stored face, a card's
objective (`tasks.moments`) and a chat row (`chat_messages.moments`). A screen
shows those words as such a `<time>`. The server writes it in a page (`timed`).
The browser writes it in the chat and in a refused press's flash (`timed` in
`time.js`, from a row's `times` or the refusal's `X-Times` header). The settle
line of a chat row shows its time in the browser's zone, while the inbox tool
and the messengers read it in UTC with no zone named. A routine's next run and
its runs show in the browser's zone too. These keep their UTC words on a screen
on purpose: a card's raw stop text, the text a card's agent gets, the
timeline's raw JSON details and an agent tool's result in the chat. A cluster
job's cron words on the resources page keep them too, since they name a period
that recurs and no instant.

- Login: Forgejo OAuth2 authorization code with PKCE (S256), confidential
  client `factory-console` (secret `console-oauth`: `client_id`,
  `client_secret`, `session_key`; redirect `/auth/callback`), always the
  explicit scopes `read:user write:repository write:issue` (an unscoped grant
  would carry the user's full power). Browsers go to `FORGEJO_PUBLIC_URL`, the
  code exchange and API calls to `FORGEJO_URL`. An anonymous `/login` keeps
  nothing on the server: the state and the PKCE verifier travel in the
  `__Host-console-login` cookie, signed with HMAC-SHA256 under `session_key`
  (`CONSOLE_SESSION_KEY`, at least 32 bytes) and valid for 10 minutes. A
  `/login` that carries a pending login reuses it, so a page and its event
  stream, or two tabs, reaching `/login` at once keep one state. A callback
  whose state the cookie does not hold (expired, or another login's) exchanges
  nothing and starts again at `/login`, which a live session answers with the
  board. Both answer with `Cache-Control: no-store`, so a tab restored from the
  browser's cache asks again. Only the trust gate's writers of the code
  repository get in, checked at login and on every request. Others get 403. The
  console caches the list for a minute. One request fetches it while the others
  wait, and the last list serves up to 5 minutes while Forgejo fails. A refused
  login's fresh tokens are dropped, not revoked: Forgejo has no token
  revocation API, so they lapse within their hour. Sessions are rows of
  `console_sessions` that outlive a restart and end 12 hours after the login;
  the tokens never leave the server, sealed in the row, and are refreshed
  before their hour runs out. Forgejo keeps one grant per human and app, and
  each token it issues voids the refresh token before, so a login or a refresh
  writes its pair to every row of the human. A refresh that Forgejo refuses
  ends the session. A press then answers 401 "Forgejo ended your login, so the
  console could not <step>. Log in again at /login, then press again.", and a
  press without a session answers 401 "Your login ended. Log in again at
  /login, then press again." A chat tool answers the agent "Forgejo ended the
  human's login, so the console could not <step>. The human logs in again at
  /login and asks again." A page read goes to `/login`. The cookie is
  `__Host-`, HttpOnly, Secure, SameSite=Lax. Every POST needs the session's
  CSRF token (form field `csrf` or header `X-CSRF-Token`). Responses carry
  HSTS; the listener has read, write and idle timeouts. Error pages say what
  failed in a fixed sentence, the details go to the log.
- Spend is the policy's `approvers` (the policy file's
  `approvers: [...]`): only they approve a resource request or a merge,
  or promote. Other writers see the cards without those buttons (a POST
  gets 403) and may still deny (a writer of the request's project),
  request changes, reject and release. Each button's action is one
  function in `internal/console/actions.go` (`doApprove`, `doDeny`,
  …) with its checks, its Forgejo calls as the human and its one event
  row; the project agent's tools call the same functions. Forgejo's approvals whitelist on
  main stays the merge authority.
- `/`: the board (done and failed for 7 days, at most 300 tasks, open ones
  first) in four columns: Needs you, Queued (`queued`, `waiting-deps`,
  `waiting-image`), In progress and Done; they are the one board.
  `?project=<name>` (a select at the top) shows one project. A link opens a
  card's drawer by its project and number,
  `#card=ai-software-factory-code/2442`. A card without a number has the link
  `#card=<task id>`. Needs you holds approval requests, escalations with their
  reason, read from the escalation's intake event, and an answer box, human
  tasks, and cards waiting on their author. A helper task (a card's screening,
  a plan's proof writing) is no card. While it runs, its card's state reads
  screening or writing the proofs. Its ask is a page of its card's asks in
  Needs you, and the card's life lists it with its result. A finished helper
  task is in no column. A card that needs a human reads in three levels. One
  model step, the card editor, writes them for each ask of a case at the human:

  - a headline of one sentence of at most 110 characters in the question's
    place, with no why line under it, and what the card spent in how many
    sessions
  - a summary of at most three sentences in the summary's place, and one
    sentence under each answer's button that says what the answer causes
  - the detail, in the fold "The detail", which a card with an empty detail
    does not show. The texts of the steps before it stand whole in folds under
    their writer's name. What code composed for the human leaves the fold "What
    the factory knows", since the levels state it, and the fold keeps the chat
    agent's analysis alone. factoryd checks the editor's answer at the call. It
    checks the lengths, one sentence for the headline and each effect, and at
    most three for the summary. Each answer has one effect, named by the
    answer's label: none missing, none twice and none for an unknown label. No
    sum of money stands below the headline, and no sentence in two levels. Only
    an answer that does not parse and an effect missing, empty, named twice or
    under an unknown label go back to the editor's model. Any other fault lies
    in one text, and the field repair ([Gates](gates.md)) writes that text
    again on `small`. It reads the text, its faults and at most the stop's
    money or the choice's label. The other texts stay as the editor wrote them.
    A headline the repair leaves too long is cut at 110 characters. Until the
    editor has written the newest ask, or when its call failed (`edit_failed`
    in the event log), the card shows the text code composed for the case's
    kind. htmx polls `/board` every 10 s. Above the columns the board names the
    configuration version factoryd runs with its commit, linked to the commit's
    tree in the infra repository, as `/policy` shows it. A card shows the
    task's time in all (from the issue's `created_at`) and the gate it is in
    with the gate's age, from the row's `gate` and `gate_since`. A plan child's
    drawer has a Plan row: the plan's `#n`, its name and the card's key.
    factoryd's own human card sits in In progress while it is `waiting-agent`,
    reads “with the factory agent” and counts as working, not in Needs you: its
    case climbs to the project agent first. An answer on it is refused, naming
    its case, until its face moves it to `waiting-human`; rung 2's own turn on
    the case answers it.
- The production hold. It holds for the factory's own project and for a project
  whose CI asked `/release`. While a plan's group is open on the project's
  main, the status strip shows the cell `production held · <time>` after the
  routine cell, and the status panel has a Production section after Spend. The
  section names the hold (`Held for 7 h: plan #12 is open on main.`) and each
  open plan as `plan #12 · 3 of 5 merged`. An approver of the project also gets
  Deploy now, `POST /projects/{name}/deploy-now`: after a confirm, main goes to
  production as it is, and the answer names the commit. A writer sees the cell
  and the section without the button and is refused the route with 403. A
  production that is not held refuses the route with 409. A red main refuses
  with 409 too: while main's newest push run concluded `failure` or
  `cancelled`, Deploy now waits for a green run on main (a run still running is
  taken). The board's text for the agent starts with the hold.
- The caps: the status strip always shows the day's count against the day cap
  and the month's against the month cap, amber from 80 percent and red once
  hit, with ↺ while a reset restarted the count in the period. Any other limit
  shows only once it is hit, as one red cell (premium cap hit, pool drawn out,
  judgment budget spent, LiteLLM backstop hit). The status panel's Spend
  section holds these rows:

  - Each cap's row. Under a row whose count a reset restarted stands a trace
    line: who, when, the count before and the period's whole.
  - LiteLLM's backstop.
  - The judgment budget's row: the month's chat task's spend against its
    budget, which is the policy's `chat.monthly_eur` before the month's first
    turn. Under it stands the task's booked spend in two shares with their
    sums. One is the chat's own turns. The other is the factory's judgment that
    the budget pays for: the check-ins of rung 1 and of the sessions, and the
    card editor's briefs.
  - The escalation pool's row: its money, a gauge of its fullest part and its
    words under it.

  Each row's label says when its count resets by itself, "(resets 1 December at
  01:00 CET)". The day's and the month's reset at the turn of their UTC period.
  The backstop's resets at LiteLLM's `budget_reset_at`, and its label names no
  time when LiteLLM names none. Reset, left of a row's gauge on its line,
  restarts that cap's count, never the cap:

  - the day's, the factory month's and the premium's for a writer of the
    factory's code (`POST /caps/{day|month|premium}/reset`)
  - a project's month cap for its approver (`POST /projects/{name}/cap/reset`,
    a 409 for a project with no month cap of its own)
  - the escalation pool's for the project's approver (`POST
    /projects/{name}/pool/reset`). The pool's draws then count from the reset,
    and a card's own draw bound still counts its whole life.

  The judgment budget's Reset, the project's approver's too (`POST
  /projects/{name}/chat/reset`), is a fund. The chat task's budget rises until
  `chat.monthly_eur` is free again, and every turn the budget stopped goes on.
  A budget with that much free refuses the press with a 409. LiteLLM's backstop
  has no Reset. A cap's confirm opens under the row, says what may still be
  spent before the period turns, and posts only from its own press, with the
  newest reset of the cap the panel showed. Once another human or another tab
  reset the count since, the press is refused with a 409 that names who reset
  it and when, and the board refreshes to show it. No agent tool resets a cap.
- The held-production ask: a human card that asks the project's approvers what
  to do about the hold. factoryd files it once production has waited 6 hours
  (the clock starts at the plan's first merge and again at each Deploy now),
  and again 6 hours after the last ask or its close. It files it at once when a
  fix merges during the hold (an alert's card, a red main's or a chain
  repair's). A standing ask then gets a comment naming the fix instead. It has
  four answers. Wait keeps the hold and asks again in 6 hours. Deploy anyway is
  Deploy now. Replan plan #n on top replans the plan that holds longest on top
  of what is merged. Take plan #n off main and replan reverts its merged cards
  first. Other open plans are named, to be replanned from their drawers. A
  close without an answer acts as Wait. The ask is a `roll_held` case whose
  facts hold each open plan's merged and total cards and the cards it waits on.
  Deploy anyway is the action `deploy_now`, which the project agent may press
  only in this case: it runs at autonomous and full auto and is a proposal at
  assisted and manual. A human's press runs the same action. The ask closes
  itself once no plan is open on main and after a Deploy now. The ask waits for
  its case's face like every factoryd human card. Rung 2 may deploy, and may
  wait only once no plan is open on main. Its issue is filed only when the case
  reaches the human. Each release of held production is recorded as the
  project's `production_released` row: `how` (`closed` when the last plan
  closed, by factoryd; `deploy_now` with the `commit` and its `decider`),
  `held_since` and `hours`. For `deploy_now` the actor is the approver who
  pressed, or whose chat ran the turn, and the decider is `agent` when the
  project agent pressed, `member` when a human did.
- Filing a card: no card waits undecided and none moves between columns by
  hand. The new-task form's track select (Direct by default, Plan, Human) sets
  `agent`, `plan` or `human` on the issue. Plan is offered only for a project
  whose process has a plan track. A POST for one without is refused with one
  sentence. The intake files a direct or plan card `queued` on its track, and
  the scheduler starts it once a work slot is free.
- The plan card: a pending approval of kind `plan` is the record of a
  revision's open questions. Each question and the confirmation opens a case at
  rung 0, which climbs to rung 2, rung 1 skipped. At full auto rung 2 answers a
  question, and keeps or drops each extra promise (hold-out) of the revision's
  round. The wake's statement of each of the revision's cases lists the
  promise's claim, inputs and expected result. Once every promise is decided,
  rung 2 confirms a revision that takes nothing off main. Else it hands the
  case up with its analysis and its recommended answer. The statement of a
  confirmation the agent may give opens with the facts that make it the
  agent's: "Revision <n>'s confirmation is yours: the project runs at full
  auto, and the revision takes nothing off main and keeps no change of the
  spec's outcome past what was asked." The statement of each case of a revision
  that answers a replan names the request first, as the replan's comment on the
  plan's issue does: "Revision <n> answers <who>'s request of <time> UTC: “<the
  words>”". The asker is a human's login, the factory agent, the check-in or
  the factory. The statement of a first revision, a stage turn's or a cut's
  names no request. The confirmation's ask row gives as its why that the plan's
  cards and promises are fixed only once the plan is confirmed, naming no
  decider. It keeps or drops one with `answer` (`revision`, `holdout`,
  `decision` keep or drop, its reason as `text`) through the door a human's
  Keep it or Drop it uses, which refuses it below full auto. The chat refuses a
  number no open extra promise has. It also refuses one whose claim, inputs and
  expected values the thread past its summary does not hold. Its refusal, like
  the refused confirmation's, lists each open one with those facts. The
  `holdout_decided` row records its reason, and nothing is posted on the issue,
  which the building agents read. Below full auto a human keeps or drops each
  on its page, whose ask quotes the claim and whose story names its test's
  inputs and expected values. The wake's line and the page's Keep it say what a
  kept one does: the prover writes its hidden test, which no card's brief
  carries, and the gate on the stage's last card runs it. A confirmation's
  request for changes says it sends the plan back to the planner with the
  words. A revision that changes only cards and briefs is asked for no extra
  promises, so a send-back after a keep asks for none again. The plan card
  reaches Needs you and the card's drawer only once a case of its revision is
  at the human. Until then the plan sits in In progress and the chat's answer
  to a climbing question refuses, naming the case and its rung. The plan's own
  comment on its issue is the revision's record. The face posts one more
  comment per revision, edited by its stored id at each later face. That
  comment names the questions at the human with the answer each face suggests,
  and says that a reply asks the planner for a new revision. The card shows the
  spec's first lines, the summary and the cards (key, role, title, depends on,
  factoryd's edges included). It also shows each open question with its choices
  and a free answer, posted on the issue as the human. The planner built the
  revision on each question's recommended choice: when every answer is that
  choice and the confirmation is confirmed, the revision files its cards as it
  is, with no planner session. Any other answer goes to the planner, and its
  next revision with no open question files the cards. Each answer's effect
  line says so from code, after the planner's line of what a choice changes:
  the recommended choice "The plan stays as filed.", any other choice "The plan
  goes back to the planner.". The free answer and “Ask for changes” add the
  sessions, minutes and money of the planner run that wrote the revision, so
  the cost stands once. That run is the plan's sessions started since the
  revision before, each up to its last ledger row, and the plan's ledger in
  that span. Rung 2's statement of the question lists the same line for each
  answer and states the cost once after them. The cards file `queued` on the
  direct track, and the plan card ends done. A stale revision shows `the plan
  changed to revision <m>; reload` on the card. Each question's page and the
  confirmation's page offer “Ask for changes”, which posts a comment as the
  human, which the planner revises the plan with, and ends the revision's cases
  with that revise. A done plan lists its cards by issue and state. A plan of
  more than one stage lists its stages in its drawer, the one it cuts marked
  `(now)`. The chat's plan read lists each stage with its state, its title and
  its cards, how many done. The board stands such a plan's stages as ghosts at
  the foot of their columns, a view of the newest revision with no button. Each
  ghost shows only while its column's menu shows all:

  - A stage ahead stands under Queued with its summary and `not planned yet`.
  - The running stage stands under In progress with `building` and its cards
    done. While the stage ends (`StageEnd` in gates.md), `the factory judges
    its promises` or `promises met or waived` stands in place of `building`,
    and the plan read's line of the stage says so too.
  - A done stage stands under Done with its cards and `promises met or waived`.

  The running stage is planned while the newest `stage_started` row names the
  stage after the revision's own, or while the plan's planner runs. It then has
  no ghost, and the plan card's place ends `· stage i of n · <title> ·
  planning`. A plan closed or failed shows its done stages alone, and only
  while its card is on the board. An open plan's stages stand even when its
  card, done while its stage builds, has left Done. The plan card's plan fold
  holds the plan's account (`PlanAccount`): a row per stage to the cent, and
  the total, their sum. The plan read holds the same as lines: the EUR, the
  sessions that made a call, and the cards filed and done. It also names the
  parts of the EUR that the project's chat pays: the steps of their cases
  (`case_steps.cost_eur`) and their check-ins outside a case. It sums the
  ledger rows of the plan card, of each card it filed with its successors, of
  its prover and of the helper tasks under them. It adds the `checkin/<class>`
  rows on the project's chat task whose `card` names one of them and whose
  `case_id` is 0. A card's rows count in the stage its key is stamped with in
  the newest revision, every other row in the stage window it fell in. The
  first stage's window opens at the plan's start, each later one's at its
  `stage_started` row. The row of a stage that the revision no longer holds
  opens none. Chat turns outside a case name no card, so the account cannot
  count them, and the card editor's briefs, which name it, count in the card's
  read alone. A check-in that is a step of a case counts through that step's
  cost alone. No guard reads it. A card's read and its session read list the
  check-ins booked for it on the chat as cost lines of their own, `cost:
  checkin/big, booked on t-chat-<project>-<month>, ...`. The runs of its Time
  section count its own account alone. The card's forms keep the project
  filter; a browser's form is answered with a redirect to the board, htmx with
  the board itself.
- `/tasks/{id}/timeline`: a gates table above the raw steps. It has one row per
  step that ended a gate (`factoryd.StepGates`, each carrying `started`), with
  its attempt, start, duration, outcome and a `<meter>` against the longest
  gate. The CI jobs of a `checks` step stand under it. The row's current gate
  reads "open for N min" while no step ended it. The approval wait ends at the
  signal that ended it: an approval, a change request, a merge in Forgejo or a
  close.
- Alerts: no page lists them. Two kinds of the factory's own exist.
  `gate_bound` is an activity still running at its policy bound. The
  `GateWatch` worker interceptor writes it once per run. The bounds stand in
  the policy's `bounds` section, in seconds per activity and `default`. Without
  that section they are RunSession 1260, WaitChecks 3000, GateReproduction,
  GateCriteria, ProofsAtMain and RunFiledProofs 900, ModelReview 180, Merge 90
  and SuperviseGate 360. RoutineRun and the steps of a part's move, PartOpen to
  PartEnd and PartIdle, then have a minute under their timeouts, and every
  other activity 120. `supervisor_trip` is every detector trip the supervisor
  decided; `continue` is `noise`, any other action `real`. The timeline shows
  both on its `supervisor` and `gate_supervisor` steps. An escalation writes no
  alert: its case is its record, and it shows as a needs-you card. The `alerts`
  tool lists the alerts.
- `/tasks/new`: files the issue as the human, labelled `agent` or `human` and
  optionally `priority/pN` (offered when the label exists); intake makes it a
  task. An escalation's answer resolves the card's newest open case through
  factoryd's `Act`, as the human. Words alone go on. A typed action can resume
  the card, hand it to the same, a stronger or a cheaper model, check it again
  or route it for approval. It can rerun the card's checks, run a stopped
  checks wait again (no agent time) or give the card more room. It can also
  file a successor, retry or replan a failed dependency, close it, or note a
  step while the card waits (“Not now”). An answer on an ask that ended before
  its action ran is refused with 409. An action that ran, such as a replan
  whose stopped card withdraws the ask it answered, answers as done: what ran,
  then how the ask ended. The ended ask keeps a step and the card a
  `question_answered` row of who answered what. “Give more room” (`extend`)
  answers a cap, a stop on money, or the owner exits of a gate stop and of
  findings that repeat, never a question. It takes `sessions`, 1 to 5, and
  `money`, true when left out. One session's worth is the agent time and the
  money one session of the card takes. The action raises the starts and the
  agent time cap by what they lack for that many sessions, and adds the money
  the card lacks. When the money would pass the card's spend limit, it raises
  the limit first. The opened card shows these figures before the press. Five
  buttons set the count. A table shows the agent time and the money: what is
  left, what the press adds and what the card then has. Beside the count a line
  says what one session of the card costs, from its sessions so far. Under the
  table one says apart what the count is worth and what it adds to the card's
  limits (“2 sessions' worth is about 28 minutes and 2.40 EUR. With 18 min and
  2.00 EUR left, it adds 24 min and 1.60 EUR to the card's limits.”). The
  money's tick follows the count, set when the card lacks money for it, until
  the human sets it; until then the press weighs the room with its money, as
  the table does. The press posts the room the card left when the table was
  read: its starts, agent time and money left and its spend limit. Every
  count's raises follow from them, so a press of a count the table did not show
  yet gives that count's raises, and a press after a give or a session meets
  “The room changed”. The figures of a running card move. Money left that moved
  by 0.10 EUR at most and agent time left that moved by a minute at most still
  hold, and the press gives what it works out then. “Add money to the chat” on
  the chat's budget card shows the money row alone, the amount in its adds
  column. On a card that ended it is refused. The factory, the check-in and the
  factory agent are refused another grant after one that bought nothing. That
  is a grant since which a session ended with no push, or on a planner with no
  plan revision or stored part, while the head, the checks and the findings
  stayed unchanged. A human may give it: the answer's line says when the last
  grant was and that it bought nothing. A human's grant counts nothing against
  the escalation pool. A human's money has one bound: what the project has left
  this month. At the month cap it waits for a raise of budget.month_eur or the
  month's turn. A card's line bound has no raise: it is the direct track's
  bound plus the lines of its proofs. A running session takes a raise of time
  and money without a restart. Words on a card at its session or agent time cap
  give one session's worth, with its money unless that money would raise the
  spend limit. Then they give it without the money, and only the press of “Give
  more room” raises the limit. Once the answer passes, its words are posted on
  the issue as the human. A human card's choice does its own work first, and
  its case takes the comment that work posted. A card that waits with no open
  case refuses the answer until the heal pass opens one, within a minute. The
  project agent's `answer` takes the same `action`, its `args` (a handover's
  model, an extend's `sessions` and `money`, the numbered extra promises of
  `drop_promise` and `return_test`, and every one of a judgment's ask for
  `settle`, as `holdouts`, the note of `return_test` as `text`). On a human
  card's case, `choice` names a choice by its value and `text` holds a note
  beside it. The tool gives a card no room: `give_room` does. Every answer
  meets the same gates first: a running card's words steer its session, and an
  action on a card no answer fits is refused. The action table marks the
  actions whose effect cannot be undone (`cases.Action.Final`: `replan`,
  `restart_plan`, `close`, `drop_promise` and `hand_back`). `return_test`,
  which sends a plan's tests back to their writer once, is not marked. An ask
  offers it only while one of its extra promises has a test that never went
  back. The chat's result of an answer that names an action ends with "It
  cannot be undone." for these alone; an answer that names none, as a plan's,
  ends with it as every write with no undo does. The project agent's own answer
  (rung 2) of such an action through the `answer` tool runs only on a call with
  `confirm: true`, after the turn's earlier call of the same answer was held.
  The same answer has the same card, case, action and arguments. The reason for
  the hold is that the tool's `action` names the act, which the agent may read
  as the topic it answers. A first call is held with `confirm` or without it. A
  tool named for its act, as `close` or `replan`, acts at once. A held call is
  checked as any answer, runs nothing and leaves the case open, and the result
  says so: "Nothing is done yet. Answering <the case> with `<the action>` does
  this: <its effect> It cannot be undone. To do it, send this `answer` again
  with `confirm: true`. If you meant another outcome, the case's other answers
  are <the others>." The effect is the act's own result where code knows it
  before acting. A replan of a plan or of a plan's card names the plan and the
  cards it stops. A drop names the extra promises it takes off and those that
  stay. For any other act it is the effect line of the action's answer on the
  case's face, the variant the case offers, else the action's own row. A drop
  that would take nothing, every promise it names off the plan already, is not
  held: it runs and says so. `confirm` on an answer that can be undone changes
  nothing, and a human's press never waits for it.
- Approval cards in Needs you, from `approval_requests`. Each opens with its
  brief, one factoryd call (purpose `brief`) a moment after the request files.
  The project's judgment budget pays for the brief, not the card, so a brief
  waits when that budget is spent, until it grows or the month turns. A
  resource request shows its type, purpose, lease, monthly cost, project and
  task; approve for the task or the project, or deny with a reason
  (`decided_by`, `decided_at`, `decision_note`). A merge request shows the pull
  request, the risk class, the migration flag and the model review. A merge
  card of a plan's integration or delta card holds a row per criterion under
  them, its legend `<id> (<kind>): <verdict>`, and on a gate row blind or open
  beside the verdict. A human row shows its artifact, or its evidence, and the
  buttons “It is met”, “It is not met” and “Drop this promise”. A gate row
  shows “Drop this promise” alone. The buttons post `POST /tasks/{id}/resolve`
  with the ask's `case_id` and the action `answer_criteria`,
  `answer_criteria/not_met` or `answer_criteria/waive`. A merge, a plan and a
  plan's promises take every answer at that door, the card's ask; `POST
  /approvals/{id}/approve` and `/deny` take a resource request alone. “It is
  not met” sends the card back with the human's words. “Merge it” stays off
  until every human row stands. The drawer shows an opened proof's test as the
  plan holds it (`PlanTest`) beside the pull request's version. “Merge it”
  submits an APPROVED review at the gated head as the human, and only once
  Forgejo took it calls `factoryd.ApproveMerge`. “Send it back” with a reason
  submits a REQUEST_CHANGES review (the changes-requested path sends the task
  back). “Reject and close it” comments the reason and closes the pull request
  as the human, which fails the task. A merge Forgejo refuses (or that fails
  and is retried) notes why on the pending request, and the card shows it. A
  pull request factoryd opened has no agent. Its card offers “Merge it” on
  green checks and “Run the failed checks again” on red ones, with “Reject and
  close it” beside either. The second is the answer `rerun_checks` at the
  case's door: the red jobs run again on the pull request's head, and the card
  asks again once they settle. For the third, the reason goes to its workflow
  as a change request, which closes the card and its pull request and issue
  with it. Its merge asks Forgejo to delete the head branch; a branch on the
  bot's fork the human may not delete stays, Forgejo's 403 after the merge is
  logged, and the press answers the merge.
- `/resources`: the agent project's commissions by project and task (open, or
  closed in the last 7 days) with type, IPv4, lease end, EUR/h, cost booked so
  far and state. Each commission has promote and release. A released
  commission, or one whose lease has ended, cannot be promoted (409). The
  promote note gives the commission's catalogue monthly price, as the approval
  cards do, against the standing block of the project's file. The page also
  shows each project's envelope, read-only, with both blocks and what the month
  and the standing servers use. The envelope links to the project's file, where
  it is changed. A repository no file names shows the policy's defaults.
- `/projects`: see Projects below.
- Every project's reconcile (boot included) creates the labels intake
  reads (`factoryd.BootLabels`): `agent`, `human`, `bug`, `improvement`,
  `state/*`, `priority/p0..p3` and `severity/critical|high|medium|low`.
  The new-task form picks a project among those agents work on (`agents:
  coder`, the first by name the default) and offers the priorities its
  repository has; the issue is filed there as the human.
- Login: the writers of the factory's own project, the one whose file lists
  factoryd's namespace (`Forgejo.Writers`).
- `/costs`: the ledger per day and kind and per task for 14 days. Each task has
  its lines per kind and ref (a model review is its own line, `model
  review/<alias>`). A chat task's lines stand under its two shares with their
  sums. One share is the chat's own turns. The other is the factory's judgment:
  `checkin/`, `brief/` and the field repair of their answers, `field-repair/`.
  The page also shows today against the day cap, and the window's cap resets.
  The project agent's costs tool by card and its month spend name the same two
  shares of the chat. `/policy`: the version in force, linked to its file in
  the infra repository for edits.
- The project agent (stage 15 phase 4a, architecture 5.7): a writer of a
  project chats at `POST /projects/{name}/chat` (form field `message`; 403 for
  anyone else). The writer gets the turn as an event stream: `text` pieces,
  `tool` blocks (name, arguments, duration, the result's first line),
  `proposal` (id, tool, arguments, description) and `applied` (with an `undo`
  token where one exists). Then `done` ends it, or `error`. The loop calls the
  gateway with purpose `operator` on the project's chat task
  `t-chat-<name>-<yyyy-mm>`. In the month the project was registered the task
  is `t-chat-<name>-<dd>T<hhmmss>-<yyyy-mm>` with the registration's start, so
  a project registered again gets a chat of its own. The task has the kind
  `chat`, the capability `chat` and the block's `monthly_eur` as budget. It is
  no card and has no workflow. The month's first message files it and closes
  the month before's. A raise of `monthly_eur` reaches the running month, and
  no change lowers a fund. The gateway alone judges whether a call fits: a call
  it refuses for money ends the turn on a row of kind `budget` and a `budget`
  event carrying it. The chat task's own `refused_budget` records the stop of
  the judgment budget once. The record is `chat_budget_spent` on the chat task,
  with the fund it suggests: the last 7 days' rate carried to the month's end,
  at least 1 EUR. It pokes the inbox, holds every wake (`ErrChatUnfunded`) and
  offers an approver Fund and go on under the row (`POST
  /projects/{name}/chat/budget`, `eur`). With the fund the budget rises and
  every stopped turn goes on. A factory cap's refusal names the cap and what
  raises it. The resumed context leaves the `budget` rows out. A read called
  again in a turn with the same arguments, whose result is the same as before,
  answers one line instead. It says that nothing moved since the first such
  read, and `watch_card` or `set_timer` wakes the thread. A turn whose every
  tool call was refused or read nothing new in 5 rounds in a row ends on a row
  that says so. So does a turn at its bound of 500 tool calls. The next message
  goes on. When a wake's turn ends this way, each ask the factory agent held
  goes to the human at once, and its card says that the factory agent did not
  answer. A case's wake runs for `limits.case_turn_time` (10m when absent),
  which its first line states ("This turn has 10m; past it, its last call may
  only end the case."). Past it, the turn makes one last call. It makes that
  call in two more cases. One is a call that already ran at low thinking depth
  and is cut at its output limit before it wrote anything (a call runs at low
  depth after any cut or timeout of the turn). The other is a reply in text
  while a case the turn holds at rung 2 stays open. The last call does not read
  the turn's own context. It reads the system prompt and one message: the
  wake's text, why the turn ends and the start of each tool result the turn
  read (400 characters each, the first 24 KiB). It offers `answer` and
  `hand_up` alone, with `tool_choice` required, and any other call is refused
  with the case it ends. Each call of a case's wake, its last call too, asks at
  most the output limit that fits a third of the turn at 36 tokens a second
  after 19 s for its start (`factoryd.CallTokens`: 6516 tokens and a timeout of
  200 s at 10m). So the turn holds two whole calls and its last. A human's turn
  asks 16384 in 7m54s. Once a call of a turn is cut at its output limit, or by
  its own timeout while it streamed, every later call of the turn asks
  `reasoning_effort` low. A call cut at its output limit before it wrote
  anything, while the turn still has its time, is made again at once with the
  turn's whole tool list, at low depth if it ran at full depth. When a call
  that already ran at low depth is cut, the turn makes its last call. A last
  call whose tool calls leave the case open gets another last call with the
  same tools. It reads those calls and their results, such as a refused
  `hand_up` or an answer held for its `confirm`. It gets up to 5 more
  (`refusedRounds`), so a turn makes six last calls at most. A case the last of
  them leaves open, cut, failed or ended by no call, goes to the human at once.
  Its card reads "The factory agent did not answer:" with why the turn ended
  and how its last call went: "ended no case", then ", nor did the one call
  after it" or ", nor did the two calls after it" and so on up to five calls.
  None of these rows asks for a message. While a turn holds no case, a call cut
  before it wrote anything ends it on a row that says so, which ends "Send a
  message to try again." unless a wake started the turn and no human's message
  joined it. A case's wake on a plan's question or confirmation runs the
  profile `plan-question`: the reads of the plan, its card and the planner's
  sessions (`card`, `history`, `card_step`, `plan`, `session`, `session_steps`,
  `session_step`, `session_search`), `answer` and `hand_up`. Any other call, as
  `inspect` or `web_search`, is refused with the case and how it ends. A wake
  that holds human cards' questions alone offers an `answer` of four
  parameters, `task_id`, `case_id`, `choice`, one of the cards' choices that
  rung 2 may take, and `text`, the note. The plan wake's `answer` holds the
  plan's parameters alone (`task_id`, `revision`, `answers`, `question`,
  `decision`, `holdout`, `text`, the reasons of a decision in `text`). In any
  turn a plan answer whose `decision` is confirm or revise and that names no
  `question` decides the revision's confirmation, and a decision on another
  question is refused naming the confirmation's number. A wake's turn, other
  than a case's or a timer's, decides its own end with `read_reply` and no
  `case_id`. `handled` or `nothing` end it with no case and no further turn.
  `tell` and `ask` open a case of kind `wake_reply` on the chat's task. The
  text is the case's problem and the wake's decision its first read. They also
  start a read on `premium`. Text alone reaches no human: a wake that ends in
  text without `read_reply` is refused once, and text it still ends with is a
  `tell`. A timer wake's plain text opens no case. The project agent reads the
  case in a turn of its own on `premium` (the profile `tell-read`), which
  passes, rewrites or drops the text and acts on nothing. It holds `read_reply`
  and the reads that check what a text states (`find_cards`, `card`, `history`,
  `board_digest`, `costs`, `pr`, `session`, `ci`, `alerts`, `inbox`). Any other
  call is refused, since a decision on a card or another case is made in that
  case's own turn. It ends the case with `read_reply` and its `case_id`: `tell`
  or `ask` come to the human as a chat row, `nothing` drops the text, and
  `handled` is refused. Code checks no wording of the text: the project agent's
  step paragraph says once that the factory calls a person a human, and
  `cases.HumanWordFault` checks only the console's own copy, in its tests. A
  case has at most one read on each step. A factoryd that starts drops the wake
  rows the stopped one left queued, which the Waker sends again from their
  events. It starts again each read the stopped one left in progress within its
  due, on the thread of the wake. `read_reply` stands in every turn's tool
  list, so the turns of a thread on one class send one tool list. A timer's
  wake and a case's wake whose cases are out of its hands end at it too, its
  `text` the turn's reply and no case opened. A human's turn and a case's wake
  that holds its case are refused, with how that turn ends. In a wake's turn a
  call that needs a human's press becomes an `ask` whose `Do it` choice runs
  the call. A case that climbs its rungs is acted on in its own wake alone, or
  in the turn that lands that wake's row queued behind it, which then reads the
  wake in its place. Any other turn refuses a decision and a hand-up alike:
  `answer` or `hand_up` with its `case_id`, or with none, which acts on the
  card's case, and a merge or a plan answer on it. The refusal names the case's
  id, the door its own wake takes and when that wake comes. The wake comes
  again once an action it lacks comes on offer, and by the due of its rung 2
  step, when the case goes to a human. A timer the agent sets is no such wake.
  In a case's wake such a refusal of another judgment's case adds the cases the
  turn holds and how it ends them. A turn's door to a human is one tool. A
  case's wake holds `hand_up`, which hands that case to a human with what it
  found and recommends. Any other turn holds `attach_analysis`, which records
  what it found beside a card's open ask and moves no case. Both stand in the
  tool list, so a thread's turns send one list; each is refused in the other's
  turn, naming the fitting one, and the reasons of a decision travel in
  `answer`'s `text`. The ladder runs one judgment of a card at a time and books
  its cost on that wake's step. The open questions of one plan revision, its
  confirmation among them, are one judgment. The wake of any of them lists the
  others that wait at the rungs, each with what its answers do. `answer` with
  the revision's `answers` takes every one of them in that turn, whatever rung
  holds its case. Each case ends with its answer. An answer the list holds that
  is refused for itself leaves the others stored. Such an answer is on a
  question the revision lacks or the call names twice, or its text or decision
  is out of shape. Others are an answer to a question that keeps a change of
  the spec's outcome, a confirmation the plan's guard keeps for the human, and
  one that waits for the revision's extra promises. The result names each
  refused question with why, and with none stored the call is refused with them
  all. A decider the plan's guard refuses for the whole plan, below full auto,
  is refused whole. A hand-up of another question of that revision in the turn
  is refused with that its answer goes in the same call, and a question the
  turn leaves open climbs to its own wake. In a wake that holds only plan
  questions with choices or confirmations, `hand_up`'s schema takes the
  recommendation as `recommended.answer`, an enum of their choices (confirm or
  revise on a confirmation). In any other turn `recommended.answer` counts
  before `recommended.action`. At full auto the project agent is the last rung.
  A hand-up passes as before only on a case that code makes the human's:

  - a kind rung 2 only analyses or a fact that only a human decides
    (`humanOnly`)
  - a case that offers rung 2 no answer of its own
  - a recommended action that code keeps from rung 2 and leaves the human, such
    as `approve_merge` on a class that keeps a human.

  Any other hand-up names its `reason`, which the schema takes at full auto
  alone. `intent` means that the human's words and the project's documents do
  not say what is wanted. `money` means that the case needs more money than the
  policy lets the factory grant. `credential` means a secret or an access the
  factory lacks. Code reads the value alone. A hand-up whose recommended answer
  rung 2 may give itself is refused with "`<action>` is yours to take at full
  auto: end the case with `answer` and that action". One with no reason or
  another value is refused with the case's answers and the field `reason`,
  whose description in the schema says when to name each. The reason is stored
  on the step (`case_steps.reason`) and the human's card says it: "The factory
  agent hands it to you: …". A turn that gave no judgment (the provider refused
  it, or its last call left the case open) still hands the case up at once.
  Below full auto the tool and its checks are as they were. Its tools
  (`policy.ChatTools`) are the reads below and one tool per console action:

  - `manual`: with no topic it gives the list of topics, and with a skill's
    name that skill. With the topic `factory` it gives the factory's manual,
    rendered from the code at call time. The states, the gates and the section
    on sandbox images in it come from `internal/manual`, which the workers'
    `manual` tool reads too.
  - `board`: the board.
  - `find_cards`: the board's find box over the project's cards, open and
    finished of every age. It takes words, `#N`, a task id and key:value facts.
    It gives up to 25 cards on the board read's line, then how many more
    matched.
  - `card`: the card in full, led by its life: where it stands, one line per
    step with its number, repeated steps in a row folded into one, and the
    flags the steps show. It says `digest unreadable: <why>` when the card's
    life cannot be read. A pointer names the read that holds its reviews,
    audit, checks, plan and sessions. A pending merge request names its risk,
    the review's verdict and whether it found a strict improvement, and its
    head's first 7 characters. On red checks it names the jobs found red, or
    says green since a re-run on the head. A closed card's read says why it
    closed. A close in Forgejo carries the first sentence of the comment its
    closer wrote within a minute of it, when the webhook delivered that
    comment. In every state the read ends on the newest 5 comments of the
    card's issue, each with its writer and time, cut to 600 characters.
  - `history`: the project's events, or one card's with `task_id`.
  - `card_step`: one step of the card's life in full, by its number.
  - `board_digest`: the board in a few lines. It names the live cards with
    their flags, a card whose life cannot be read with why, and the queue with
    what holds each card. It also names the work slots, each node's memory with
    the sessions and checks that hold it, the open plans and the caps.
  - `costs` and `diff`.
  - `plan`: a plan's newest revision: its stages, its account, and its rows
    with their issues and the filed cards' states. For a revision without
    questions it also gives the earlier revision's answers it was built from.
    With a card's `key` it gives that card's brief, its acceptance and the
    criteria its items cite as its issue carries them, filed or not. It refuses
    a key the revision lacks with the keys it holds.
  - `pr`: the newest checks' jobs, the model reviews, the audit, the files'
    diff stat, and the diff on request. On a card with no pull request `pr` and
    `diff` name `session`, which lists the files its sessions changed.
  - `file`: a file at a ref, read raw through the human's token and cut at 64
    KiB. It refuses a binary one.
  - `session`, `session_steps`, `session_step` and `session_search`: a
    session's summary with why it started, its steps one line each, and steps
    in full with a model call's reasoning and a tool call's first result line.
    The search covers the transcripts and, with no step matching, the sessions'
    ends. Transcripts over 8 MiB are only searched.
  - `ci`: a commit's combined CI status with each job's, through the human's
    token. The commit is main's head unless a ref or sha names another.
  - `cluster_facts`: what the cluster did to a card's session, by the number
    `session` takes. It gives the death record kept at the session's end: its
    class, rule, kill, service restarts, the pod's events as time, type, reason
    and count without their text, its node's state now and the incidents on
    that node in the session's life. It leaves out a prover's last command. For
    the card's running session it gives a live read of its pod, containers,
    node and the node's incidents since it started. With `since` and `until` as
    RFC 3339 it gives the platform's incidents of a window of at most 24 hours
    inside the 30 days the log keeps. That window is for the writers of the
    factory's own code alone, as `alerts` is. The answer is cut at 12 KiB. A
    refusal carries 400 for a bad ask and 403 for a window asked without the
    factory's access, naming the session form. It carries 404 for a session
    with no record and 409 when the factory keeps no cluster facts.
  - `inspect`: one read-only shell command in a pod beside the project's gate.
    factoryd deletes the pod at the command's end. It has bash, git, kubectl
    and jq, and psql beside the factory's gate. kubectl and git read through
    the gate alone, so nothing can be changed, and the pod's network reaches
    the gate and its name server alone. The answer opens with `exit <code>, <n>
    bytes`, is scrubbed and is cut at 32 KiB with a last line that says so. A
    command that runs past 60 seconds is stopped and named. A pod that never
    ran is named by what held it as the cluster said it. Two commands of a
    project run at once, and a third is refused. Through the factory's gate it
    reads every project's data, so a human who writes none of the factory's own
    code is refused with 403.
  - `project_images`: the project's pins in force with their tools, egress,
    short digest and key, its open tool cards, and its cards in `waiting-image`
    with the image each waits for.

  The tool of a console action runs as the human through `actions.go` and
  refuses a card of another project. A tool the `chat.confirm` list names
  answers a proposal, which `POST /projects/{name}/chat/proposals/{id}` runs.
  `comment` and `set_accent` answer an undo token for `POST
  /projects/{name}/chat/undo/{token}`. `new_card` takes an `image`, a name the
  project pins in force (`default` names none), which reaches the issue as an
  `Image:` line among the field lines (`Rung:`) after a blank line. The intake
  reads it into the card's row from a writer's issue only. The proposal and the
  filing refuse any other name with the pins and `request_image`. `new_card`
  and `comment` take `attachments`, at most 4 of the thread's images by name
  (`img1`): an unknown name refuses before anything is posted; the text gains a
  line `Attachments: img1.png, ...` and each image goes up as an asset of the
  issue or the comment, named for its type, as the human. An upload Forgejo
  refuses leaves the card or comment standing, and the answer names the images
  to attach again. A session looks at them with `analyze_image`.
  `request_image` (`tool`, `need`, an optional `image`, else one named after
  the tool) puts the human's ask on a tool card as a session's `request_tool`
  does (above), refused at the same cap. The card opens with who asked for
  which tool and why. A filing meets the chat's admission as `new_card`'s does:
  a wake files nothing on a closed intake, and no ask files past the queue cap.
  A join files nothing and meets neither. A filing writes a `card_filed` row
  with the track, the reason for it, the title, image and tool. A project
  without agents offers none of `project_images`, `request_image`,
  `set_autonomy` and `new_card`, and one that names no document repository
  (`chat.doc_repo`) none of `read_doc`, `write_doc` and `show_doc`, to the
  researcher neither. Proposals and undo tokens are the human's on that
  project, used once, for 30 minutes (404 otherwise, 403 for another human's).
  A proposal is the human's whose thread holds it, also when another human's
  message raised it, and its tool's result names that human. Until a press
  takes it or it expires it counts as an open ask does: in its thread's
  needs-you side and the tab title's count. It also counts in that human's
  “need you” cell, which links to its thread. The `ask` tool questions the
  thread's human in place. It writes an ask row with its choices offered as
  presses, and the turn ends on it. The answer the next turn reads is a press,
  or outside the inbox the human's next message. An ask is open until a later
  row in its thread closes it: the human's press, a message that a human types
  in the thread, or a later ask, which replaces it. A poke, an escalation, a
  budget row or a wake's row closes nothing. The same rule holds for an ask
  that binds a call and for one that binds none. A poke settles once its thread
  is read past it, save a poke with choices (a failed card's “Try the failed
  card again” and “Not now”). Its buttons stand until the human's press or
  words answer it (`answered by <login> · 15:04`) or an event moves its card
  on. Such an event is a status change, the card's end, a retry or a close, and
  the row then shows the event's word, actor and time. The ask may bind one
  choice to a write tool call (`tool`, `args`, `choice`, admitted as the
  propose path admits a call, whose refusal names the choice). Each write tool
  has one check of the factory's state and the call (`tool_checks.go`). The
  offer runs it, at the ask and at a proposal, as the human who presses would.
  Every run runs it again: the agent's own call, the press of Do it or of a
  bound choice, and an undo. The console refuses to start with a write tool
  that has no check. A refusal names the state and the fitting action. A
  `new_card`, or an `answer` that files a card, meets every check of the filing
  but the post at the ask and at a proposal. The checks are the fields, the
  project, the image and the pull request `carry_pr` names, which must be open.
  They are also the brief, the roadmap item, the intake and the ready check
  with its acceptance tests and queue cap. The agent's own call runs as the
  agent at the project's autonomy level in every turn, a human's too, whatever
  the human typed. Its rows name the agent as the actor and that human as
  `turn_of`, as a wake's rows name the human whose thread it woke. Only a press
  is the human's word. `hold_card`, `release_hold` and `answer_criteria` are
  proposed at every level, and in a wake they become an ask whose Do it runs
  them. The offer of an `answer_criteria` shows its words whole, as the press
  decides the plan's promises on them as the human's. The close of a held card
  or a plan, `replan` and `request_changes` pass the agent's rules for its
  level at its call and the human's at their press. Where an outside system
  decides part of the call, the offer checks what the factory knows, and its
  line names what only the press checks. That is the Forgejo account for
  `invite`, the token and the repository for `github_export`, the export's
  branch for `github_sync`, and the images file and the open tool card for
  `request_image`. An `approve_merge`, a `deny_merge`, a `rerun_checks`, a
  `request_changes` or an `answer_criteria` captures the pending request it
  offers (`request`), at the ask and at a proposal. A newer request pending at
  the press refuses the press and names the newer request with its head or
  revision. A write whose press could write over a newer state holds the state
  its offer read (`seen`):

  - `set_autonomy` the level and the queue cap, `set_accent` the accent, `edit`
    the brief, and `hold_card` and `release_hold` the hold
  - `tell_card` the route its line names with the merge request or the ask it
    reaches
  - `answer` the card's open ask when it names no case and no plan question
  - `github_export` the export it replaces, and `routine_write` and
    `routine_delete` the routine's entry.

  A press after that state moved is refused and names the state of now. The
  binding is a proposal of kind `ask`, kept out of the pending Do it list, so
  only the ask row offers it. The ask row ends with what the press runs in the
  code's words, “Pressing “<choice>” runs <the call>.”, so the human never
  reads the agent's words alone. A wake's ask for a call that needs a press
  asks “This needs your press.” above it. The binding has no expiry: it lives
  as long as its ask is open, and an ask that closes takes its binding with it.
  Every press of an open ask lands as the human's row with its choice. The
  bound choice's press then runs the tool's check again on the state of now.
  Then it runs the call in code as the human's session through `POST
  /projects/{name}/chat/answer`, streamed. Its `do-<token>` row lands as a
  confirmed call's does. A refusal of the check or of the call lands as that
  row with its status, and the agent's turn reads it at once. The human reads
  the refusal's reason in the row. A `set_pool` choice runs the change the
  offer captured, so a project file that moved since the offer refuses the
  press with 409 and writes nothing. Any other choice's press feeds the agent a
  turn, which reads the row as their answer. The press of a closed ask runs
  nothing and starts no turn: it lands the factory's row that says why the ask
  is closed, “This ask is closed: the answer “<words>” came after it.” or “This
  ask is closed: a later ask in this thread replaced it.”, streamed as a `note`
  event. Another human's press hears “It is another human's.” (403). While the
  ask is open, the agent's own call of the bound tool is refused with the rule
  above: only the human's press runs it. An open ask needs its human as an
  escalation does. It counts in the thread switcher's needs-you side and the
  tab title's count, and in the board's “need you” cell for the thread's human,
  by the rule that its thread shows. While an ask is open, the cell links to
  `#chat=<n>`, the thread of the newest open ask, which the chat opens. It
  sends the thread's human the messenger copy that an escalation sends, at the
  needs-you level and under the project's messengers switch, with a link to the
  project's screen with the ask's thread open. The copy's line gains its settle
  reason once a press or the human's words answer the ask, or another ask
  follows it. An ask that repeats the open ask it replaces, the same question
  with the same choices, sends no second copy: the first copy stands for it and
  settles with it. A reply the factory refuses stays in the thread with its
  refusal, a row of kind `refusal` by the factory. The model reads the refusal
  as the message after its reply, then and in every later turn. A reply that
  ends a turn in text and names a card (`#N`) one of whose cases a human
  answered after the turn began, and after the turn's last read of that card,
  is refused once. The refusal names the case, who answered and when, since the
  reply would speak of an ask that stands no more. A wake, the turn the Waker
  starts on a human's thread with no human behind it, makes every Forgejo call
  as `factory-chat` with the project's chat token (`Forgejo.Access`'s `Chat`).
  It needs no login of the human and reads none. A wake's turn that fails, as a
  fund's resume or a card answer in words that fails, leaves `This turn failed:
  <why>` in its thread, since no human reads its stream. The wake's line in the
  inbox then says the turn failed and that nothing was looked at, the error
  behind its fold. A model call the provider refuses or does not answer is no
  verdict of any turn, a human's or a wake's. The cause is a rate limit, a
  timeout, a 5xx or an unreachable provider. The stream says why the turn
  waits. The turn waits 2, 4 and 8 minutes and makes the same call again, and a
  stop ends the wait. From the first failed call the cases the thread's wakes
  named wait on the provider, their rung 2 step with no due, so no bound ends
  them. When the provider answers, the turn goes on. When it stays down through
  the fourth call, the turn fails with the provider's last words and no retry
  turn follows. The asks are judged when the provider answers again, and the
  provider outage's card (`docs/manual/tasks.md`) tells a human if it stays
  down. A refusal a later call would not pass, the model's 4xx but a rate limit
  or a timeout, hands the wake's cases up at once. A wake whose turn runs or
  waits its place says the agent is looking, and one whose turn ended without a
  word says nothing was looked at. Its chat rows and events stay the woken
  human's, decided by the agent. So do the cards it files and the cards of a
  plan it files. The intake reads the author of an issue `factory-chat` posted
  from the console's `card_filed` row. An issue with no such row is no card.
  What it hands factoryd as its own act names `factory-chat`, never the woken
  human, so no record reads as the human's. Such acts are a rung 2 answer
  through Act, a steer, a retry, a close, a criteria grant, a plan's close, a
  routine's skip and an analysis, among others. A card's digest names
  `factory-chat` on a row the console wrote with `decider: agent`. Below full
  auto rung 2 restarts no plan with open criteria, nor one whose count could
  not be read: the restart's close would waive them, so it hands the restart up
  instead. Below full auto settling a plan's criteria by word is the human's:
  rung 2 takes no verdict on a criterion (met, not met or a waiver) and no
  confirmation of the delivered cards. Its statement lists each as not offered,
  and Act refuses each with the hand-up. At full auto rung 2 waives a criterion
  (`answer_criteria` with `waive`) and confirms the delivered cards
  (`confirm_criteria`) on a plan's criteria case itself; a verdict on a
  criterion of a merge stays the human's. The action table is the one place
  that decides it. A denial of a criteria request is a person's at every level,
  which factoryd's store refuses to anyone else. Its grant of one more bounded
  card, which waives nothing, stays its own. A filing whose `card_filed` row
  cannot be written is closed with a comment and refused, naming the issue. Its
  comments, and so its answers to escalations, are `factory-chat`'s: the agent
  reads such an answer as the project agent's, never a human's. The intake
  judges a label by its Forgejo actor, so a wake labels as `factory-chat`, a
  writer. A review the agent decides, in a wake or in a human's turn, goes out
  as `factory-chat` too. An approval posts no review. A change request is
  `factory-chat`'s, which the intake trusts and signals and which blocks no
  later merge. At a merge rule other than auto the inbox decides no merge: a
  turn there refuses `approve_merge` and `deny_merge` before any proposal,
  naming `hand_up` in a case's wake and `attach_analysis` in any other turn.
  The agent never approves a GitHub sync's pull request: a human approves the
  GitHub commits it carries, and its refusal names the same door. No ask row
  wakes the agent, and neither does a merge request's row. Each case climbs to
  rung 2, whose wake is the case's `case_climbed` row, or reaches the human
  with no rung able to run. In that wake the plan's `answer` and
  `request_changes` run as the agent at every level. Below full auto the plan's
  guard refuses them, naming `hand_up` in a case's wake and `attach_analysis`
  in any other turn. A wake counts its cases. A watched card wakes its thread
  when it ends. Its other moves (a start, a session, a gate passed, a close
  under way, a wait for a slot, a dependency, an image or the agent's judgment,
  a stop on a human) wake nobody. The factory carries them on by itself. A stop
  that needs judgment opens a case, whose climb wakes the agent. A stop on a
  human reaches the human by its own ask. `watch_card` and `set_timer` refuse a
  card that has ended and name its status: an ended card moves no more, and its
  end takes the thread's watches and timers of it. A done plan without its
  `plan_closed` row has not ended: its next stage, a replan or its close moves
  it, so both take it. A timer that names a card in `task_id` ends with the
  card, and a thread holds one timer per card. A new timer on the card replaces
  the earlier one, and the result names the replaced note. A timer's note holds
  1 to 200 characters, a bound its schema and description carry, and a longer
  one is refused with how many characters to cut and the words past the bound.
  `set_timer` takes `waits_for`, what the timer waits for. With `time`, the
  timer waits for its time alone. With `human`, the thread needs an open ask,
  the reply's own or an earlier one, and the refusal says to ask with `ask`,
  then set the timer. A timer that waits for the human fires at its time once
  the thread holds no open ask, since the human's answer starts the thread's
  next turn. If the ask is still open at its time, the timer ends with no wake:
  the ask reached the human by its own copy, and the answer starts the next
  turn. A human's row that starts a turn of the thread ends its timers that
  wait for the human, because that turn is their wake. The press of a bound
  choice that ran starts no turn, so the timer fires at its time. Its wake
  names the newest ask and the row that closed it. Any other timer's wake
  carries its note and the open asks of its thread at that time, each ask row's
  id and age, or none. The cards a wake is about are the task ids the Waker
  passes with it and stores on the wake's row (`cards`). They are a timer's
  card, a watched card, or the cards of the cases handed to rung 2. A wake
  about no card, a refill's or a timer's that names no card, names none, so
  `escalate` in that turn asks for no `task_id`. The inbox line of a wake names
  the same cards. A project without a chat token gets no wake; the refusal
  names `tokens.chat`. `tell_card` reaches a running session on the
  supervisor's message path (`Runner.MessageSession`), as a human's message to
  it does. A session reads a message at the start of its next model step. A
  session that ended before another model step started never read it. The
  message is then a finding of the next session's brief, with its sender and
  its time. A running card none of whose sessions runs keeps the message for
  its next one. A work card keeps it the same way, as a message its last
  session never read (`Runner.KeepMessage`). A plan keeps it as a comment on
  its issue, which its next planner session reads as a writer's change request.
  So the agent's message to a plan passes the rule of a plan's answer. Below
  full auto that answer is the human's, and the agent asks them with `ask`, its
  press bound to `tell_card`. A card that ran no session refuses it, as its
  first session starts from its brief, and so does one in its start check-in,
  whose session has read its brief already. A message is up to 32 KiB. The
  project agent's profile (`internal/prompts/profiles/project-agent.yaml`)
  splits its tools in three. The core tools stand in every request with their
  whole schema. Each rare one stands as one line of `tool_schema`'s
  description, until a call of `tool_schema` puts that tool's schema in the
  thread's tool list from the next round on. The three attachment tools stand
  only while a row of the thread carries an attachment. A rare tool called
  before its fetch is refused with the call that fetches it, unless the request
  carries its schema, as a case wake's last call does with `answer` and
  `hand_up`. The conversation is `chat_messages`, per project and human, each
  assistant row with its tool calls and their results. A turn's context is the
  system prompt with the thread's summary, the thread's last 200 messages, and
  the project now. The project now stands at the tail of the last user message,
  the human's or a wake's, after a `---` line. After a refused press's tool
  result it is a user message of its own, so no two user messages stand in a
  row. It holds:

  - the time of the turn's start
  - the project's status line. A project without a board is one factoryd does
    not work on: its line says that it has none and gives its spend this month
    against its month cap. A project with no agents has a board of human-lane
    cards, whose line the turn reads.
  - a line of its sandbox images: `Sandbox images:` with the pins in force with
    their tools, and what a card without an image runs. A project without
    agents has no such line.
  - the thread's open question when a reply passed it.

  The status and every tool text pass through `sanitize.Inbound`. A replayed
  row carries the time it was said or read, never its age, so the system prompt
  and the replay are the same bytes from one turn of a thread to the next and
  the provider's prompt cache serves them. A row that carried the project now
  replays without it. A compaction's new summary rewrites them once. A read of
  the turn before is left out from the next turn on. `GET
  /projects/{name}/chat` answers the last 100 as JSON. The `chat` block of
  `policy.yaml` or a project file (`model`, `monthly_eur`, `confirm`,
  `compact_at`; defaults in `policy.DefaultChat`) sets the rest. `compact_at`
  is the context in tokens past which a thread compacts before its turn. The
  context is its newest call's tokens as the audit booked them and the new
  line. Absent, it is 80 percent of the window the gateway serves for the
  chat's alias. A project file's keys replace the policy's, its `monthly_eur`
  at most the policy's. By default the agent asks for the OK on `answer` and
  `tell_card`, since text injected into the board could otherwise make it
  answer a waiting card or message a running session as the human. It also asks
  on `new_card`, `request_image`, `retry`, `request_changes`, `approve_merge`,
  `deny_merge`, `invite`, `github_export`, `github_sync`, `close`, `edit`,
  `give_room` and `set_dependency`. `confirm: []` asks for none. `new_card`
  takes a `track` (`direct`, `plan` or `human`) and a one-line `track_reason`,
  both required. A refused call of `new_card`, `edit`, `answer`'s `file_card`,
  `escalate` or `routine_write` is kept, whatever refused it. A refusal by the
  tool's own checks says so; a refusal of a state that no field changes, such
  as a running session's title and body, does not. A call without the tool's
  long fields (`title` and `body`, `ask` for `escalate`, `brief_text` for
  `routine_write`) that names the same card, case or routine is a retry. The
  factory lays it over the refused calls back to the last whole one and judges
  it whole. It keeps a refused retry in turn. A call that carries a long field
  is whole and inherits nothing. A call that runs ends what was kept. A retry
  with nothing kept is refused, but an `edit` or a `routine_write` runs as
  sent, as a field it leaves out keeps its value. `close` closes the card's
  issue as the human, and so does the face's Close button. A failed card's
  close ends it `closed`, with an issue or without, and Close shows on every
  failed card. A done plan whose later stages are still ahead shows Close too.
  Its close ends it `closed`, and no later stage starts. A card's open case
  ends with the close as the human's answer. The close of a held card or of a
  plan at rest acts as the human only on their press. The close of a plan whose
  criteria stand open waives them. It is a proposal at every autonomy level
  that only the human's press runs. `edit` changes the card's brief: its title
  or body, which make the task's objective, and its why line and summary, which
  the next session's brief reads. The brief passes `brief.Check` first, and its
  refusals come back whole. The drawer's Edit the brief form does the same.
  `give_room` gives a card `sessions` sessions' worth of room, 1 to 5, with its
  money unless `money` is false. On a card at a stop it answers the stop. On a
  live card without one it gives room ahead of time. The action table refuses
  it on a card that asked a question. Its proposal names the minutes, the money
  and any raise of the spend limit. It holds them as the guard a press posts. A
  Do it after the room moved is refused with the new figures. `set_dependency`
  adds or removes a dependency of a card that has not started, in the store and
  on the issues as the bot. Such a card is queued or in `waiting-deps`, or it
  waits on a human by the ask of a dependency that ended closed or failed. On
  that ask an added dependency takes the ended one's place, whose edge goes
  too. The field names the card by its number (`12` or `#12`), a console link
  or a task id. A value that names no card of the project is refused with what
  to enter. So is a merged card, which a dependent would not wait for. An added
  dependency joins two cards of one plan, or, in an ended one's place, the plan
  of that one. A card of no plan is a group of one. The refusal of an edge
  across two groups names the fitting action: a hold with the other card as its
  release card. `hold_card` holds a queued or running card, with a reason and
  an optional release card. The release card may be of any plan of the project.
  It may not be a plan itself or a card that waits on the held card.
  `release_hold` ends a hold. Both run only on the human's press. "Put on hold"
  and "Release the hold", under the opened card's head and outside its folds,
  do the same. On a running card the press stops its session, which keeps its
  work. The answer is "#N stops its session, keeps its work and waits in Queued
  until a human releases it". Where the card has no live session, "#N waits in
  Queued before its next session until a human releases it". A card in review,
  closing or merged, and one that waits for an answer, is refused with its
  state and the action that fits. A held card's face carries its hold in its
  waits line, which says so once its release card ended failed or closed or
  became a plan. `set_pool` sets the money of the project's escalation pool, or
  tops up the money its project file already sets, as `escalation.pool.eur`
  written through a pull request on that file. The OK is asked for it at every
  autonomy level. The escalation pool is what every extend of the project's
  cards that the factory or the project agent decides draws from in a UTC
  month, in three parts: sessions, agent time and money. The policy tree sets
  them, `escalation.pool` in `policy.yaml` or the project file, and 30
  sessions, 30 hours and 60 EUR stand where neither does. The board's pool cell
  and the chat's status line read what the cards drew against it, and say
  overdrawn once a part is past its pool. Past it, only the human draws more of
  that part until the month turns.

## Projects (task 65)

A project is a repository the factory works on, the namespaces it deploys into,
and its settings. The settings are its file `projects/<name>.yaml` in the
configuration tree:

- `repository`
- `merge_rule` auto|human. The policy loader refuses `auto` unless the project
  file also says `autonomy: autonomous`, full auto. The dial and the filing
  form write both keys.
- `objects` factory|seed, and `agents` coder|none
- `notify` (empty: the policy's approvers)
- `namespaces` (each one project's) and `environments` (namespace, path,
  hostname)
- `quota`, `secrets`, `envelope` and `standing`
- `architect`, an object described below
- `code_page`, an object: `hide`, a list of names of numbers that the Code
  section of its metrics page does not show. The names are in the code-review
  routine's section of the policy manual.
- for `objects: seed`, the `tokens` it is read with.

The object `architect` has three keys. `rules` holds glob patterns, at least
one, over the names of the structure rules whose refusals open a case.
`attempts`, from 0 to 5, default 1, is the corrections the working agent gets
before a case opens. `file` is the rule file below `architecture/` that holds
the structure rules, such as `architecture/layers.json`. The block needs
`file`: the loader refuses a block without it. The factory records a refusal
when a session's last check, which the worker runs at the hand-in, ends with
it, and when CI refuses a commit with it. A refusal that the agent corrected in
the same session is none. Past the corrections the card's next session waits on
a case of the kind `architecture`, which the architect, a model step on
`premium` paid by the card, decides. A card of a plan gives the architect the
part Plan: the plan's title, its outcome and the rules it switched off, and the
tool `plan` reads the whole plan. Its `inspect` tool runs one read-only command
in a pod beside the project's gate, as the project agent's does. The architect
keeps the rule and gives the session its advice, or changes the architecture,
or asks a human in Needs you with two to four options. Inside a plan, a change
switches the rule off for the rest of the plan: the factory opens a second
switch, the card waits on it and then goes on with the architect's reason.
Outside a plan, a change files a plan that switches the rule off and closes the
card. A plan that switched rules off ends with the architect's audit when one
of its cards merged, and else factoryd switches its rules on again with no
audit, as the plans part of `gates.md` describes. A project with an architect
shows two things in the Code section of its metrics page. One is the link to
its decision log, `architecture/decisions` on main. The other is the row
`Structure rules off`: each rule that the rule file on main switches off, with
the titles of the plans that hold it.

Absent blocks take the policy's `project_default` (quota, the standing block;
built in: 2 CPU / 4Gi / 10Gi, a closed standing block) and `envelope_default`.
Table `projects` keeps only what registration minted: `name`, the tokens below,
the hash of the webhook's secret, and timestamps. Every reconcile gives each
file its row. A row whose file is gone keeps its tokens while nothing acts on
it. The console shows the projects read-only with links to their files; a
change is a commit. The autonomy dial writes `autonomy` and `merge_rule`
together through a pull request on the file: manual, assisted and autonomous
write `merge_rule: human`, and only full auto writes `merge_rule: auto` (with
`autonomy: autonomous`). A project with no agents has no dial, no intake switch
and no `set_autonomy` in its chat: the level's door refuses it, and its level
is what its file says.

The factory's own repositories are projects like any other: no
Go source names them (a test greps). Two settings replace the old special
cases:

- `objects`: `factory` makes the project its own Forgejo organisation whose
  objects factoryd creates and reconciles (below); `seed` leaves them to the
  infra repository and the seed. For a seed project factoryd creates nothing
  that needs `factory-projects` and nothing in the cluster. It keeps the boot
  labels and (agents coder) the bot's fork as the bot. It reports each
  namespace's `factory/project` label (`present`, `wrong`, `missing`) and the
  webhook to factoryd, read with the project's read token. The webhook is
  `present`, or `missing: the seed makes it`. It is `not checkable, no admin
  credential on <repo>` when that token's user does not administer the
  repository, as on the infra repository. None of these is an error. The fork
  is made for `agents: coder` only: a project no agent works on needs no branch
  to push to. A seed file names no environments, quota or secrets.
- `agents`: `coder` lets agent tasks run. `none` sends every issue, and every
  alert of its namespaces, to the human lane whatever its labels. `POST /tasks`
  on it answers 422 with the reason, as it does for a repository no active
  project names.

Which of factoryd's tokens reaches a project for what is one mapping,
`Forgejo.Access`. For a factory project, the `merge_token` reads its writers
and merges, and the `gate_token` approves the merge gate's merges. The
`chat_token` is the project agent's own identity in a wake. The projects token
lists its Actions jobs. The CI spawner registers its runners with tokens of its
own ([operations.md](operations.md#the-untrusted-pull-request-runner)). A seed
project's file names seeded secrets:

- `tokens.read` and `.merge`: each one of `forgejo-ci-registrar`,
  `forgejo-merge`, `forgejo-config`
- `.actions`: one of `forgejo-ci-registrar`, `forgejo-merge`, `forgejo-chat`,
  since Forgejo runs a red job again only for a writer of the repository
- `.gate`: only `forgejo-gate`
- `.chat`: only `forgejo-chat`.

factoryd holds these secrets as `FORGEJO_CI_REGISTRAR_TOKEN`,
`FORGEJO_MERGE_TOKEN`, `FORGEJO_CONFIG_TOKEN`, `FORGEJO_GATE_TOKEN` and
`FORGEJO_CHAT_TOKEN`. `forgejo-projects` is no allowed value: a seed project
never gets the projects token. A seed project without `tokens.gate` merges
nothing on the merge rule `auto`: the merge is refused, naming the missing gate
token. The code repository names `forgejo-ci-registrar` (read, Actions),
`forgejo-merge`, `forgejo-gate` and `forgejo-chat`. The infra repository names
`forgejo-config` (read), `forgejo-chat` (chat, Actions), and `forgejo-merge` and
`forgejo-gate`, with which the factory approves and merges its own pull requests
there. A change that the console writes to a project's file, such as the autonomy
level, a routine or a new project, is a pull request of the human who pressed.
Forgejo takes no approval of an own pull request, so `factory-gate` approves the
commit that the console checked and made, and the human merges it. When a human
presses merge on a pull request that another account opened, the press also
approves it as that human. The trust gate and
the heal pass's close of a human-lane task read with `forgejo-config`, and the
org-read token adds the teams. `factory-chat` is a write collaborator on no
whitelist: the trust gate hears its comments as a writer's, as a human's, it
can neither push to main nor merge, and no approval of its counts. The
factory's own project is the one whose file lists factoryd's namespace: its CI
runs and rolls are watched (with its Actions token), its writers log into the
console. factoryd does not boot without it: a configuration whose project files
list no project in factoryd's namespace stops the boot with `no project file
lists factoryd's namespace factory`.

**A project is its own Forgejo organisation**: the organisation `<name>`, owned
by `factory-projects`. It holds the one repository `<name>/<name>` (the row
keeps that lower-case form, and Forgejo folds case) and its packages. It has
the team `ci` (package write, no repository), whose one member is the user
`ci-<name>`. Nothing of org `sf` is reachable from it: `factory-projects` is no
member of `sf`. It holds one token, `write:repository` without a repository
list (`FORGEJO_PROJECTS_TOKEN`, secret `factory/forgejo-projects`), since
Forgejo lets no repository-limited token pass its admin checks. As the owner of
exactly the project organisations this token reaches them and nothing else. It
cannot create or delete an organisation or a repository (that needs
`write:organization`, which it lacks), and cannot touch teams. It can transfer
a project repository (Forgejo files transfer under the repository scope):
accepted, since the damage stays inside the projects' bound and the next
reconcile reports the repository as waiting. Registration adopts only the CI
user and team it made itself (the user's address `ci-<name>@factory.local`, the
team package write and nothing else on no repository). Any other `ci-<name>` or
`ci` makes it stop with the reason.

The reconcile of a factory project (its file says `objects: factory`) whose row
lacks a token registers it first, with the Forgejo site admin's login. factoryd
reads that login from OpenBao's kv-v2 `factory/forgejo-admin` (role `factoryd`,
the projected token of audience `openbao`) into memory for that run, and never
logs or stores it. With it the reconcile makes what only the admin can: the
organisation, the repository (private, `main`), the user `ci-<name>` (random
password, discarded) in the team, and the tokens. Each token is minted with
`?sudo=`:

- `ci-<name>`'s `read:package` (`pull`, row `pull_token`), the namespaces'
  image pull secret
- `factory-projects`' `read:repository` limited to the repository
  (`git-<name>`, row `git_token`), Flux's source
- `factory-merge`'s `write:repository` limited to it (`project-<name>`, row
  `merge_token`), the Merge activity's on this project
- `factory-gate`'s `write:repository` limited to it (`project-<name>`, row
  `gate_token`), the merge gate's approval
- `factory-chat`'s `write:repository` and `write:issue` limited to it
  (`project-<name>`, row `chat_token`), the project agent's wakes.

A row without one of these tokens, a project registered before its bot,
registers again on its next reconcile, which mints the missing token alone. An
existing token is kept unless `factoryd register-project --name <name>
--rotate`, which revokes and mints them all again. The reconcile decides from
the row read under its lock, so a reconcile queued behind a registering one
mints nothing again. A failed registration logs its line, the console's panel
shows the reconcile's error, and the next reconcile tries again. These tokens
are plaintext in Postgres and so in its backups: the namespaces and Flux need
them back after a rebuild; each reaches one project only.

factoryd reconciles every project at boot and at every new configuration
version (a file changed, the approvers). It logs one line per object (`project
<name>: <object>: created|updated|no change|waiting: ...`). The first reconcile
of a factory project whose every line is created, updated, no change, ensured
or ready sets the row's `ready_at` (the console's "Board ready"), which nothing
clears. The reconcile of a factory project keeps these objects:

- Forgejo, with the projects token.

  - **The webhook** to factoryd: every issue and pull request event and pushes,
    JSON, the intake secret. The row keeps the secret's sha256, so a re-seeded
    secret reaches the hook.
  - **The write collaborators**: `factory-agent`, `factory-merge`,
    `factory-gate`, `factory-chat` and the policy's approvers, since Forgejo
    keeps only writers in a whitelist.
  - **The seed.** When the repository has no `main` and the project file names
    a `template`, factoryd commits the files of `templates/<template>/` of the
    configuration version in force. It renders them with Go's `text/template`
    (delimiters `[[` `]]`, `missingkey=error`, data name, repository, image and
    each environment's namespace by path). A project whose file registers no
    `deploy/staging` gets no `deploy/`, and its `ci.yml` runs only the checks.
    The files are `main`'s first commit, by `factory-projects` through the
    contents API, with the message `Seed from template <template>
    (registration)`. A repository with `main` is never seeded, and without a
    template the line waits for the first push.
  - **`main`'s protection**, as the code repository's: push whitelist the
    approvers and `factory-merge`, merge whitelist the same, approvals
    whitelist the approvers and `factory-gate`, apply to admins, stale
    approvals dismissed, rejected reviews block. `required_approvals` is 0 on
    `auto` and 1 on `human`. There is no deploy key and no protected file
    pattern, so humans change workflows on main like any file.
  - **The branch `deploy`**, the project's rolled state and what Flux reads.
    factoryd makes it once main has a commit. Until then the line says
    `waiting: main has no commit yet`. A push to main while `deploy` is missing
    runs the project's reconcile, and so does a roll. Its protection comes
    first: only `factory-projects` may push, as which factoryd commits each
    roll. The protection asks for no approvals and applies to admins. The
    protected file patterns `.forgejo/**;.gitea/**;.github/**` follow once the
    branch is there, since Forgejo holds every file of a new branch against
    them. `deploy` starts from main without the folder `deploy/`, so Flux
    applies nothing before an environment's first roll. After a lost branch
    what runs therefore stays as it is until the next roll: run main's newest
    run again, and prod follows with its job `promote`.

  The CI spawner makes the logins of the project's main jobs for one run each
  ([operations.md](operations.md#the-untrusted-pull-request-runner)), so the
  reconcile makes none. factoryd sets no Actions secret in a project's
  repository. Earlier versions of factoryd set `REGISTRY_USER`,
  `REGISTRY_PASSWORD`, `FACTORY_READ_TOKEN`, `DEPLOY_KEY`,
  `FACTORY_SSH_HOST_KEY`, `STAGING_URL` and `STAGING_SECRETS`. A workflow on
  main that still reads one of them, such as an import's own, cannot deploy.
  The reconcile then fails with that reason, which the project's page shows. It
  does not see `toJSON(secrets)`, nor an action's file outside the workflow
  folders. A card `Template update` brings the template's changes to the
  project. Its merge starts the project's reconcile at once and deletes the
  card's branch.

  As the bot, factoryd makes the project's private fork `factory-agent/<name>`
  and the boot labels. A project whose registration failed waits here.
- The cluster, per namespace:

  - the namespace with `factory/project=<name>` and pod security `restricted`
  - RoleBinding `factoryd` (ClusterRole `factoryd-project`, which also holds
    `deployment_health`'s reads)
  - the CiliumNetworkPolicy `project`, a default deny. It admits in the
    namespace itself, the edge gateway's Envoy and the CNPG operator (8000,
    5432). In the `deploy/staging` environment's namespace it also admits the
    project's own CI runners (pods `ci-runner` in namespaces labelled
    `factory.ai/ci-project=<name>`) on 8080. It lets out to the namespace
    itself, DNS, the API server (CNPG's instance manager), the SigNoz collector
    on 4318 and anything on 443.
  - ResourceQuota `project`: CPU and memory bound requests and limits alike,
    storage the claims' requests
  - LimitRange `project`: defaults 50m/64Mi requested, 500m/512Mi limit
  - ServiceAccount `flux` bound to ClusterRole `factory-project-deployer`:
    workload kinds, HTTPRoutes and CNPG Clusters, but no RBAC, no Flux kind, no
    network policy and nothing cluster-scoped
  - the image pull secret `forgejo-registry` (`ci-<name>`, `pull_token`)
  - each `secrets` entry's secret with a random value when missing, never
    replaced.

  In `flux-system` stand the Secret `<name>-git` (`factory-projects` and
  `git_token`) and the GitRepository `<name>` (the repository's `deploy`). Each
  environment has a Kustomization `<name>` in its own namespace
  (`serviceAccountName: flux`, `targetNamespace` that namespace, `prune`). Flux
  takes the account from the Kustomization's own namespace, and the deployer
  role cannot change it.
- The project's gate, once the namespaces stand: a customer project's read
  gate in the namespace `factory-agents-gate-<name>`, made by the same
  reconcile and proved right after it (the read gate, in
  [operations.md](operations.md#the-read-gate)).
- The admission policy confines all of it. It admits only labelled namespaces:
  a namespace without the label never gets it, and one never moves to another
  project. It admits these kinds, these bindings, the one network policy
  `project` and Kustomizations of the namespace's own project, and no service
  account token Secret anywhere. It admits GitRepositories named after their
  project at exactly `https://git.aisoftwarefactory.world/<name>/<name>` with
  the secret `<name>-git`, no `include` and no proxy. In `flux-system` it
  admits that secret alone.

```
kubectl -n factory exec deploy/factoryd -- factoryd register-project --name demo-app [--rotate]
```

Run it once `projects/demo-app.yaml` is on the infra repository's main and
loaded. It reconciles the project, and registers it when its row lacks a token.
With `--rotate` it mints every token again. A second run changes nothing. It
prints the edge gateway listeners and Certificates for the infra commit.

Its inverse is `factoryd remove-project <name>`, run as a one-off Job with its
own ServiceAccount (`k8s/remove-project.yaml`, not in kustomization.yaml):
`--dry-run` lists every step's target and acts on nothing. It refuses while a
card of the project is open. The project's chat task is no card and does not
hold it. It also refuses while `projects/<name>.yaml` is still in the
configuration in force, since the hourly reconcile would register the project
again. So close the cards, remove the file and run the job, in this order. Its
next step ends what the factory still does for the project. It closes the chat
task, withdraws the live cases and closes every plan without a `plan_closed`
row. So no pass of the daemon visits the project's deleted repository again.
The heal pass also withdraws every live case of a repository that no project
names, with the reason `the repository left the registry`. An empty list of
projects withdraws nothing. The job's last step deletes the project's own rows
(the project's, its mirrors', its images' and its production hold's) and keeps
the rest as history under the key `<repository>@removed-<time>` (for example
`demo-app/demo-app@removed-20261210T040326Z`). The rest is every row with a
`repository` or `project` column that names the project, its tasks, events,
cases, asks, chat and routine rows among them. No registration holds that key,
so a project registered again under the same name starts with no task, case or
chat of the old one. Its issue #2 never reaches the old issue #2's task. Each
step is idempotent, so a failed step stops the run and a second run finishes
the rest. The Job runs the `factoryd` binary from the image the factoryd
Deployment runs, with the Deployment's own values for the variables the removal
reads. Runbook, from the code repository's root:

```
NAME=<name>
IMAGE=$(kubectl -n factory get deploy/factoryd -o jsonpath='{.spec.template.spec.containers[0].image}')
kubectl -n factory delete job/factoryd-remove-project --ignore-not-found
sed -e "s|<image>|$IMAGE|" -e "s|<name>|$NAME|" k8s/remove-project.yaml | kubectl apply -f -
kubectl -n factory logs -f job/factoryd-remove-project --pod-running-timeout=5m
```

That is the dry run: it lists every step's target and acts on nothing. Read it,
then run the same lines with `-e 's|--dry-run, ||'` added to the `sed`.

The console's `/projects` lists every project read-only with its file's
settings, the envelope with its use and the standing monthly line, and a link
to the file. The console's New project (`/projects/new`, filed by approvers
only) is the same path without a shell (stage11-design.md section 5). Its form
(name, process, template, autonomy) writes the file with the autonomy dial's
keys for the chosen position (the dial's own mapping) and one staging namespace
deployed from `deploy/staging` and no hostname. With a template it adds the
routine `update` of `pass: update` with no schedule, which the registrar starts
once when the project is ready and its `default` image pinned. The daily
vulnerability scan starts it too, for each fix that a unit of the template's
`factory/update.yaml` moves. factoryd judges the file with `CheckProjectFile`,
which runs the loader's `CheckTree` over infra's head with the file added. The
filing starts only on a token of the human that lasts at least 5 more minutes.
The console refreshes a shorter one first, and a refused refresh sends the
human to `/login` with nothing written. The filing also starts only while infra
has no branch `project-<name>` (an earlier filing's: the form says to delete
it). The human's token then commits the file to a new branch `project-<name>`
and opens its pull request, and the console records the `project_filed` event
with the pull request's number. When the opening answers an error, the console
reads infra's open pull requests (newest first, `forgejo-config` token) and
keeps the one from the branch into main as the filing's. Any write that fails
(the commit, no pull request, the import row or the event not written) undoes
the filing as the human. The console closes its pull request and deletes its
branch while the branch's head is the commit the filing made, so the name can
be filed again. A branch with another head, a racing filing's or one a commit
that errs left, stays, and the answer says so. The status panel
`/projects/<name>/status` polls every 3 s until its four steps are done:
1. the pull request, read with the `forgejo-config` token by the number
   the name's last `project_filed` event records, so a second filing of
   a name shows and merges its own pull request;
2. the merge, with a Merge button that merges as the human and shows
   Forgejo's refusal, and the version in force holding the file;
3. the repository, with no click. The reconcile that loads the new version
   registers the project. The step shows the row's tokens and `main`, or the
   last reconcile error (`Registrar.ReconcileError`, in memory, cleared by a
   clean reconcile);
4. `ready_at`, with a link to the project's board, or that error once the
   repository has `main`.

The form may name a GitHub repository (owner/name) to start from, with a token
for a private one. The console stores it as the name's `project_mirrors` row
(direction `import`, state `pending`) before the pull request, and the pull
request's number on the row (`pr`) once it opens. The file, the pull request
and the `project_filed` event never hold the token. An undone filing deletes
the row with its token once no pull request of the filing can merge: none
opened, it was closed, or its branch is gone. If neither the close nor the
branch's deletion succeeds, the row stays so a merge still imports, and the
console names what is left open. Registration then makes the repository with
Forgejo's migrate (`POST /api/v1/repos/migrate` as the site admin, private, no
mirror) in place of the empty create. The migrate runs in a goroutine of its
own, one per project at most, so no other project's reconcile waits for it. The
row reads `copying since <time>` (its `last_update` the start), and the
project's registration waits without failing. The migrate's end clears the
row's token, sets `imported <time>` and reconciles the project again, or sets
`failed: <error>` with the token taken out and the start kept. factoryd's stop
leaves the row copying. Forgejo 15 finishes a migrate its caller left, and
keeps the repository, empty, when it refuses one (a second migrate into it
answers 409). So a row not imported, with no copy running in factoryd, over a
repository is read against Forgejo: a non-empty repository is the copy's,
imported. An empty one made under 20 minutes ago may still be filling: a
copying row waits, any other fails the reconcile. The 20 minutes are twice the
migrate's timeout, since Forgejo syncs branches and tags after the clone while
the repository reads empty. An older empty one under a failed row is the
refused migrate's, which Forgejo keeps marked as being migrated for good. The
reconcile deletes it and copies again without asking GitHub. So a refused
import is copied again by a reconcile, at least hourly, 20 minutes after its
last leftover. Under a pending or copying row, factoryd asks GitHub once (`GET
/repos/{owner}/{repo}/commits?per_page=1` on `api.github.com`, with the row's
token if any). Its egress admits that host on 443. The answer 409, an empty
source, counts as imported. A commit means the copy was cut, so factoryd
deletes it and copies again. Any other answer leaves the row and fails the
reconcile. The site admin deletes a leftover only when a second read just
before the delete still finds it empty with the same creation time. With no
repository the copy starts. `register-project` waits for a copy it started and
fails while the row still reads copying. The seed gives a source whose default
branch is not `main` a `main` from it, and seeds an empty one whole. Otherwise
it commits only the template's `.forgejo/` files and `AGENTS.md` that the copy
lacks ("Factory workflows"). When the copy has no `deploy/` and the project
registers staging, it adds the template's ("Factory workflows and manifests").
The row lives until registration consumes it or its pull request closes
unmerged, however long the review takes. Each poll, every minute, reads with
the `forgejo-config` token the pull request of every import row not imported
whose project no file names. Closed unmerged, the row is deleted with its
token; open, it stays. Merged, it stays for the registration the merge's load
starts while infra's main holds `projects/<name>.yaml`, and is deleted with its
token once main no longer does: the filing was undone. A row that records no
pull request, or whose pull request or file Forgejo does not answer for, stays
and is logged at every poll. Rows put before the `pr` column take the pull
request of their project's last `project_filed` event that names their remote.
The panel shows a fifth step, "Imported from GitHub", between the repository
and `ready_at`.

A factory project's export to GitHub (the projects page's form or the chat's
`github_export`, an approver's action) has a mode: `mirror`, the default, a
Forgejo push mirror of main, or `pull_requests`. In `pull_requests` the
registrar's poll pushes each card done since the export was put, its head as
merged (`refs/pull/<n>/head`), to GitHub as `factory/<task id>`. It opens a
pull request of it into the default branch with the export's token, which git
reads from its environment, never an argument. The task keeps the pull
request's number, URL and state, shown on the card's face and in the chat's
`card` read; one GET per open pull request at most every 5 minutes refreshes
it. A definite refusal (a GitHub 4xx, from the first read of the repository on,
a push GitHub refuses, a project repository over 200 MiB) stays on the card as
`failed: ...`. A network error, a timeout or a GitHub 5xx is retried by the
next poll. A put of the same remote and mode keeps `since` and gives each
failed card one more try. git runs one operation at a time, each killed with
its process group after 2 minutes, a pass after 4. It runs with one pack thread
and small pack windows, since it shares factoryd's limit of 1Gi with the other
children, and `GOMEMLIMIT` holds factoryd's own heap at 460MiB. factoryd's pod shares its process namespace, so the
pause container reaps a killed git's helpers. git ships in the image the
gateway shares. Sync latest (the export row's button, the chat's `github_sync`)
answers at once. It brings GitHub's default branch back when it moved since the
last sync and main lacks it. The sync makes the branch `github/sync-<short
sha>` on the bot's fork and a pull request to main, `Sync from GitHub <short
sha>`. It does so as the bot, so the pull request's CI runs without the
repository's secrets. It refuses a head that changes `.forgejo/`, `.gitea/` or
`.github/`, or shares no history with main. It also refuses one whose GitHub
repository is over 200 MiB. The result is a `github_synced` event and the
export row's last sync. At most every 5 minutes the poll deletes the fork's
`github/sync-*` branches whose pull request is no longer open.

`GET /projects/{name}/alerts?namespace=<ns>` on factoryd's port 8080
(`http://factoryd.factory.svc.cluster.local:8080`): bearer the token of a live
run of the project's main (401 otherwise, an unknown project too), the
namespace one of the project's (403 otherwise). It answers a JSON array of the
alerts firing in the namespace, `[]` when none. It reads them from their alerts
rows. These are the one record of SigNoz's alerts (`source` `signoz`, taken in
by the [webhook intake](tasks.md#webhook-intake-task-42)) and of factoryd's own
alert of a Kustomization that applied once and stands not Ready (`flux`). An
alert fires while no resolve came after the start of its fingerprint's newest
row and that row's verdict is not `noise` (a roll window's own restart, or a
human's close). The array also holds one `rollout_not_ready` per Deployment
whose rollout has not finished. The test is kubectl's: generation observed,
every replica updated, no old one left, every updated one available. Cached 30
s per project and namespace; a source it cannot read answers 502, never `[]`.

`GET /projects/{name}/release?commit=<sha>` on 8080: bearer as the
alerts endpoint takes it (401 otherwise, an unknown project too). `commit` is the run's commit sha, 7 to 40 lower-case
hex digits (400 otherwise). It answers `{"held":false}` while no plan's group
is open on the project's repository, or when an approver's Deploy now
released this commit. Otherwise it answers `{"held":true,"reason":"plan #12
is open on main"}`, naming every open plan. The answer is never cached. Each
ask is recorded in the project's `releases` row, which makes the project one
factoryd holds. The promote job of the ts-go template is to ask it before its 15
minutes on staging. Until the template does so, no project's CI asks, and only the
factory's own production is held.

`POST /projects/{name}/deploy` on 8080 rolls or reverts an environment of the
project: factoryd commits it on the branch `deploy`, as `factory-projects`, and
Flux applies it. The form fields are `env` (`staging`, `prod`), `digest`, `note`
and `revert`. The bearer is the token of a live run of the project's main (401
otherwise). factoryd takes the commit and the job from its own record of the run,
never from the request: the job `staging` rolls staging, `promote` rolls prod,
`revert` reverts either, and any other ask answers 403. `promote` also sends
`judged=true` after a watch without a fault. factoryd then writes the file
`judged` beside prod's kustomization, and takes that roll back no more. Each roll writes the commit of main
into the file `commit` there, so a run whose image already runs has a roll of its own. A roll of staging whose
commit is no longer main's head answers `"superseded":true` and changes nothing.
prod rolls only to the digest that staging holds. Any other digest answers
`"superseded":true` when main moved past the commit, and else 409. While production is held (see
`/release` above), a roll of prod answers `"held":true` and records the ask, so
the factory runs the job again once the hold ends, unless the run is red by then.
A revert takes back only the
roll that the asking run made: it restores the files of the commit before, and
answers their digest in `returned`. The
same ask again gets the same answer and makes no second commit. 409 says that
asking again does not help: the project's `kustomization.yaml` lacks a line, a
symlink lies in `deploy/`, staging does not hold the digest that prod is to get,
or a first roll has nothing to return to. The
template's `roll.sh` asks again on a 5xx answer and on a broken connection.

`POST /webhooks/signoz` on 8080 is SigNoz's webhook channel `factoryd` (written
by the infra's `signoz-objects` job, basic auth user `signoz` with the password
of secret `signoz-webhook`, env `SIGNOZ_WEBHOOK_PASSWORD`; 401 otherwise). Each
alert's namespace names the project through the namespace's `factory/project`
label (read once per namespace). The alert's namespace is its `namespace`
label, which the job sets on every project rule. Without one it is its
`k8s.namespace.name` or `k8s_namespace_name` label (a rule's query grouped by
it). An app cannot forge these: SigNoz's collector drops the namespace an app's
own OTLP names and sets the one of the pod it comes from (the infra
repository's `k8s/platform/signoz/helmrelease.yaml`). An active project that
lists the namespace, or the alert is logged and dropped. On a project on
`agents: none` the issue is the human lane's (labels `bug`, `human`), and no
task runs. The factory's own namespaces route the same way: `factory` names the
code repository's project, `platform` and `forgejo` the infra repository's
(agents none). The infra repository labels them, with `factory/objects=seed`
besides, which keeps factoryd out of them in the admission policy. factoryd
acts by the alert's fingerprint. Its first firing files an issue on the
project's repository as the bot, with the labels `bug` and `state/queued`. The
title is `alert: <name> in <namespace>`, or `alert: <name> on <service> in
<namespace>` when the alert carries a `service`, `service.name`,
`k8s.deployment.name` or `deployment` label. The body holds:

- the firing time, the SigNoz link, the value and annotations and the labels
  (fenced, one line each)
- when the service label names a Deployment in the alert's namespace,
  factoryd's reading of it as `deployment_health` gives it (fenced, read within
  5 s), or one line saying why it could not read it
- when the alert carries a service label, the service's error spans from 15
  minutes before the alert fired until the filing. SigNoz counts them by span
  name and status message, the most first, at most ten lines (fenced, one
  `/api/v5/query_range` read within 10 s). One line says instead that SigNoz
  holds none or that the read failed.

The issue starts its agent task at the default branch's head (source `alert`,
standing `telemetry`). The brief marks the text as untrusted. The task has no
reproduction: the agent brings its own. A resend of the same firing does
nothing while the card is open.

**Short firings file no card.** Three rules clear by themselves most of the
time. Code holds each of their firings back and files the card only when the
alert still fires after the hold: no room for CI pods 15 minutes, `Chain poller
stopped` 5 minutes, `Forgejo 5xx rate above 5 %` 10 minutes
(`alerts.CardHold`). A firing that clears before is `noise` and still counts. A
firing of any rule waits 15 minutes in the same way when a clear ended the
rule's last card less than an hour before. So a rule that flaps files one card an
hour at most.

**One card for each rule.** A series is one set of labels and one fingerprint,
such as the chain poller of one repository. A firing of the same rule in the
same namespace as an open card joins that card, and no new judgment starts.
Every series of a rule that clears is one card. An event joins only the card of
its cause, since each failure closes on its own later fact. A cause is the same
rule and labels, with a failed Job's name read as its CronJob's, so the runs of
one CronJob are one cause. A card that ended takes no firing, for nobody would
look at it there. A firing
that outlived the window of a rollout files a card of its own, which names the
rollout. A firing of a series the card holds is counted on its case
(`firings`, `last_fired`), and the card's story says "It fired N times, the
last at <time>". A new series is not counted, and its issue comment says the
alert fires on one more series. The story of a card with several names each by
the labels that tell them apart ("It has fired since <time> on 3 of 4 series:
...; <series> cleared at <time>"), under the one headline.

**A clear ends the card at every rung**, also at a human and whoever commented
or answered. A human card stays while one of its own series fires. When the
last clears, the ask is withdrawn and the card closes with both times ("The
alert fired on 4 series from <start> until <clear>."). factoryd judges every
series' row `unjudged`. The same holds for factoryd's own alerts below. On an
agent's card the resolve is a comment (`Resolved at <time>`), and the work goes
on. A pass each minute (`AlertIntake.ClearPass`) ends every open human card whose
alerts are all resolved. The card ends in the store together with the record of
the close that its issue is owed. So the heal pass closes an issue that Forgejo
did not take, with its one comment and its label.

**An alert that outlives its card files again.** 30 minutes after a card ended,
an alert that still fires from the same start gets a new card, whatever ended
the card: a merged change, a failure, a close by the project agent, or a bare
close of its issue on Forgejo. The new card names the cards before it and how
each ended. Once two agent cards of one start ended, the next card is a human's.
A card that a human ended with an answer decides its alert, so that alert files
no more until it fires anew. An event has no clear, so it files again once.

**What the project agent may answer.** The project agent judges an alert's
human card first. Code builds its choices each time somebody reads them:

- `same:<task>`: the alert has the cause of another open card that works on a
  fault, of this project or of the factory's other own project. At most the 10
  newest, without a card that a human put off. The alert's row moves to that
  card with the verdict `same_cause`, a comment there names it, and this card
  closes. The alert is no part
  of the other card: that one ends by its own alert, and the joined alert files
  its own card 30 minutes later if it still fires. A new firing of it files its
  own card at once.
- `go` and `go:<project>`: an agent makes a change in the card's own project,
  or in the factory's other own project. Only a project with agents is offered.
  The agent names the files as a list, and code refuses an empty list, an entry
  that is no clean path and a file that the policy closes to agents. The agent card starts with the note, marked as data, and takes the
  alert's row.
- `wait`: the case sleeps, and code asks again if the alert still fires then.
  Only these rules offer it: no room for CI pods 60 minutes;
  `CNPG instance not ready for 5 minutes`, `A node is not ready or gone`,
  `Factory telemetry stopped`, `Chain poller stopped` and
  `Forgejo 5xx rate above 5 %` 15 minutes (`alerts.Wait`). Each firing offers it
  once, also when it gets another card.

Code takes each of the three only after an `inspect` call in the same turn, and
only with words in `text`. Everything else goes up to a human with `hand_up`, and
only a human ends the card.

**What a human may answer.** "Have the factory do it" and "Same cause as card
#N" do what `go` and `same` do. "I did it" hides the card for the time of the
rule's wait, or 15 minutes for a rule without one. If the alert still fires
then, the card comes back to the human. On an event "I did it" ends the card,
and the next failed run files a new one. "Not now" leaves the card in the list
until the alert clears or a human chooses something else. "End the card" needs
a written reason, which the case keeps.

**Notices take no answer that only ends them.** A card that tells a state which
code measures ends by that fact (`factoryd.notices`). Its choices are the real
actions and "Not now", and "End the card" is refused with the fact:

| Card | What ends it | Choices |
|---|---|---|
| month cap | the month ends, the count is reset, the limit rises, or a call passes LiteLLM's outer guard again | Not now |
| provider freeze | five minutes after the model class resumed | Retry now, Not now |
| provider outage | a call on `big` answers | Not now |
| chat budget | the budget rises or the month ends | Add money to the chat, Not now |

The card of the platform's deaths ends by itself after a quiet day, but not twice
in a row. So it keeps "End the card", with a reason, beside "Have the factory do
it" and "Not now". A bare close of the issue of any of these five cards on Forgejo
ends nothing: the factory opens the issue again and says there what ends the
card. A monitor flag offers "It is fine, go on" only where it asks
about an action. Any other flag offers "Not now", and the overrule where review
findings stand. It ends once its state is over, or once its card merges or ends.

**Repetition becomes work.** The table `alert_firings` holds each firing with
its start and its end, also one that files no card. Firings less than an hour
apart are one episode, and series that fire at the same time count once. At 3
episodes, or 60 firing minutes, in 7 days a pass each minute opens one analysis
card for the rule, with the count, the times and the cards of those days
(`AlertIntake.RepetitionPass`). For an event only the episodes count, for each
cause by itself. Each rule has at most one analysis open: another cause of an
event stands on it by a comment. On a project with agents the card is an
agent's. On a project without, the project agent judges it first, with `go` to
the factory's code project, `same:<task>` or `hand_up`. The agent's card alone
carries the task. A later firing adds its count to the
analysis, and its own card runs as always. After a change, or a failure, the
firings count from the end of the analysis. After a close by a
human's answer, the next analysis comes at twice the count. An analysis that
joined another card counts as open while that card is.

Every minute, beside the heal pass, factoryd reads SigNoz's list of firing
alerts (`GET /api/v1/alerts` on SigNoz v0.143.0, logged in as a viewer-role
user, secret `factory/signoz-factoryd`). It resolves the same way each row that
still fires while SigNoz no longer lists its fingerprint as active. So a lost
resolve delivery heals within a minute (SigNoz's rules evaluate every minute).
Only the issue of a task still running hears of such a resolve, so stale rows
of finished cards resolve quietly. A list whose active alerts carry no
fingerprint resolves nothing. The same pass files what a hold kept back and
what outlived its card. An alert card's pre-check before its first model call
reads the alerts rows of the card's series: when none still fires, the card
closes.

A rule labelled `event: "true"` (`Job failed`, `Volume claim not provisioned`,
`HelmRelease failed or went back`, `Premium served by another model`) marks a
failure that happened. Its resolve is recorded without a comment and closes no
card, neither through the pre-check nor as a cleared alert. A later fact closes
it instead, and factoryd looks for it every minute:

- A Job failed card closes once the failed Job's CronJob completes a later run.
- A claim's card closes once the claim is bound or gone.
- A HelmRelease's card closes once Flux reads it Ready for its generation or it
  is gone.

A Job that a CronJob owns opens no card at all while the later run has not had
its time. The firing waits for the CronJob's period and a fifth of it after its
start, at most 12 minutes. A later run that completed drops the firing with no
card and no wake. A later run that did not complete opens the card at that
time. A Job no CronJob owns opens its card at once. A premium card stays until
a human closes it: only the model behind premium could tell that premium serves
again, and factoryd names no model. Each issue is an alerts row of kind `alert`
with the fingerprint, judged when its task ends: `real` on a merge, `noise`
when a human closed the issue without one. A human-lane alert issue is judged
by its close: `noise` when it carries the label `noise`, `real` otherwise (the
closer is `resolved_by`). A notification that fails in part answers 500, and
SigNoz sends it again.

factoryd raises one alert of its own the same way. Every minute the registrar's
poll reads the Flux Kustomization of each environment of each ready factory
project. One that applied once (`status.lastAppliedRevision`) and has read
Ready `False` for 10 minutes fires `Kustomization not Ready` in its namespace.
The alert has the fingerprint `flux/<namespace>/<project>`, Flux's message as
its value and the action as an annotation. Ready again resolves it. A path no
green build wrote never applied and raises nothing; `Unknown`, Flux
mid-reconcile, changes nothing. The firing's start is kept on its alerts row,
so a restart of factoryd neither files it again nor misses the resolve; the
SigNoz sweep leaves these rows alone.

The CI spawner's poll raises the causes of runner pods that do not start
the same way, in namespace `factory`, fingerprint `ci/<cause>`. These are the
causes:

- **A pod stays Pending** for 10 minutes after Kubernetes first decided on its
  node. The alert names what the pod waits on. That is first a volume claim of the
  pod's namespace that is not bound, with the claim's newest event. With every
  claim bound, it is the scheduler's refusal or a waiting container, with the
  pod's newest event.
- **An image cannot be pulled.** Three runner pods of one job failed their pull.
- **factoryd cannot make the pod** of a job for 10 minutes. An example is main's
  check while factoryd cannot read its run or the infra repository's files.
- **factoryd cannot read the jobs** of a repository for 10 minutes.
- **Nothing serves the label** that a job has asked for during 10 minutes.
- **No node has room** for a job for 10 minutes. The 10 minutes do not count while
  the job waits in a queue behind the factory's own work. That is the case while a
  runner pod or a session pod runs. It is also the case while a card that began to
  wait for room earlier would lose that room to the job. A job that no node could
  hold even when empty is in no such queue.

Main's check and images, and each other job of the same run that they wait for,
have two causes of their own, since every merge or every roll waits for them:

- `main's check or images wait for room`: 10 minutes without room and behind
  nothing.
- `main's check or images have waited an hour behind running work`: an hour behind
  running sessions, runners or the cap of live runners. Its action asks for room or
  fewer sessions.

The pause of a part's move raises neither. Each cause fires
`CI runner pods do not start: <cause>` and files a human card: the
factory's project runs agents, but the cause lies in the cluster. A cause
the spawner no longer sees resolves once a runner pod runs or no job
waits, and its card closes as a cleared alert's. The pod stays:
the scheduler and the provisioner retry it themselves.

Each project has a row in the table `projects`, which holds the tokens that its
registration minted. A project whose file left the configuration keeps its row.
So its logins and secrets stay valid until `factoryd remove-project` ran. The
reconcile of all
projects runs hourly and at each new configuration version. For such a row it
raises the alert `Project <name> left the configuration and was not removed`
once the file is gone for an hour. The hour counts from the time the first
configuration without the file became active, so a removal has the time to run
its job. It is one alert and one human card for each project. The alert ends
once the row is
gone or the file is back.

The factory's own rules are `k8s/alerts/*.json`, ConfigMap `signoz-rules` in
namespace `factory`:

- The 5xx rate above 5 % per service, counting only a service's own 5xx.
  factoryd, its console and the gateway trace every request but the probes.
- Model and tool providers fail above 5 % of the gateway's requests. This rule
  counts the gateway's requests whose model or tool provider answered 5xx or
  did not answer. The server span's `upstream.failed` marks them, which the
  gateway sets where the provider's answer comes back. The rule has the
  severity `warning` and the label `provider: "true"`, by which no roll's watch
  and no test of a part's move counts it.
- factoryd and the gateway each started 3 times in 10 minutes. It counts the
  kubelet's `Started` events, so a crash restart and a replaced pod both count.
- The CI queue's p95 above 5 minutes (`factory.ci.job.queue.bucket`: SigNoz
  stores a histogram under its bucket series).
- factoryd's or the gateway's roll not live for 10 minutes: a ReplicaSet with
  fewer available replicas than desired, from the cluster collector. A factoryd
  roll whose new pod never becomes ready leaves the old one running, which the
  count reports. The gateway's rolling update keeps the Deployment's counts
  whole.

SigNoz's collector names their telemetry's namespace, `factory`, the one the
rules are bound to, from the pods it comes from; server spans are named by
route pattern (`GET /tasks/{id}`), never by path.

The CI spawner serves the infra repository and every active project on `agents:
coder`, each with tokens of its own (`operations.md`, "The untrusted
pull-request runner"): pull requests, and the main workflows too. In the run of
a push to a factory project's main, the jobs `staging`, `promote` and `revert`
also reach factoryd on 8080. The job `smoke` reaches the pods of the
`deploy/staging` namespace on 80, 443 and 8080 and its Services' names
(`*.<namespace>.svc.cluster.local`), never prod. The namespace of a project's
run carries `factory.ai/ci-project=<name>`, which factoryd's ingress admits.
The registration secret in a CI namespace names the repository its runner is
registered in (none: the code repository's).

A standing resource's hours go to the ledger as kind `standing` under
`standing:<repository>`: its project's monthly line, no task's spend and no
day's headroom.

