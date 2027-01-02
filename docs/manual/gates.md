# Gates, review, approval and merge (task 55)

Green checks are not a merge. A workflow takes a head with green checks through these
activities, each with a timeline step and a comment on the pull request:

1. `GatePolicy` lists the pull request's changed paths (`pulls/{n}/files`,
   every page; a rename counts its old and new name, which the compare
   API's file list cannot tell) and classifies them under the policy
   version in force (`risk` in the policy file: ordered path globs to a
   class, a default, the classes most severe first, each `forbidden`,
   `requires_approval`, `auto` or `architect` (only the factory's switch of
   structure rules, the architect's cards and the cards below a card of the
   architect may change its paths, and a card of a plan that switches rules
   off not the rule file), `migration: true` for schema migrations). The
   class goes on the task row (`risk_class`). A card that changes a path
   of the class `architect` it may not change gets a finding back that
   names the paths: its change to the rule file is undone, since the
   architect decides a structure rule in the card's way once it refused
   the card one time more than the project's `architect.attempts` (the
   finding counts them: "after 2 refusals" at the default 1), and a change to another such path that the card needs stays,
   built around by nothing, while the session asks a human with
   `escalate` whether to land it. A forbidden class fails the
   task with the paths, which closes the pull request. The gate reads the
   diff whole for the anti-cheat scan, up to 8 MiB in a minute. The scan sends
   four things back to the agent. They are an unconditional skip added to a
   test, a build constraint added to a test file that ran on every build, a
   test file renamed out of the suite, and a removed test. A removed test
   passes the scan when the diff adds it again or names it in a comment it
   adds. The review reads the tests the change loses and judges whether the
   card calls for the removal. The hand-in is the check of the work when a
   session ends. It runs the same scan first, so the session answers a finding
   while it holds its context. The gate runs the scan on every head, since not
   every head passed a hand-in. Such a head comes from a pull request that no
   session made, a stage's merge into main, or the push of a session that was
   stopped or that ended against the refusal. It also comes from a hand-in that
   could not read the diff. No gate
   reads a longer diff: the gate requires a human's approval, and its
   comment, its timeline step (`unread`) and the approval card name the
   changed lines and the bound. In the repository that describes the cluster the
   gate also compares the cluster's objects before and after the change, and
   what it finds can raise the class (policy.md, "The sorter of the infra
   repository").
2. `GateMigration`, when a migration-class path changed: the comment and
   the approval card list them under "schema migration: human review
   required". The stage does not run when the migrations merge with no
   human (`MigrationsMerge`): on a stage's branch, and into main under the
   merge rule `auto` when each of them only adds. The class `migration` ranks
   just above `normal` wherever the policy lists it, so it hides no class
   of the same change that keeps a human. A migration only adds (see
   policy.md). A removal is a migration whose name ends in `_removal.sql`.
   Into main the policy gate itself keeps a human for a removal, and for a
   statement in another `.sql` migration that the release before it cannot
   run beside (`removing`, `PolicyGate.Kept`). It does so in every project,
   whatever the class and the pinned policy version, and the comment names
   the file, the statement and the way on. The comment gives the
   removals a paragraph of their own, and the approval card a line of
   their own. Both say that a revert does not bring back what a removal
   took away.
3. `GateReproduction`, when the task carries a reproduction
   (`repro_command`: the issue body's first fenced block labelled `repro`,
   or `repro_command` on `POST /tasks`; for an issue filed from a SigNoz
   alert, which carries none, the `command` the agent filed with
   `file_repro` (no other issue takes the agent's),
   marked `ByAgent` for the review, which judges whether it tests the
   reported fault): a fresh sandbox namespace, a read
   token on the task's repository only, and one pod of the worker image
   (no agent, no gateway token, no push token, the agents' egress policy).
   After the harness copy, its fetch init container (`MODE=repro-fetch`),
   the token's only holder, on the factory's image, fetches `refs/pull/<n>/head` into the
   workspace and checks it is the
   gated head; the worker container (`MODE=repro`), with no token in its
   environment, probes the sandbox's egress as a session's worker does
   (a sandbox that cannot start is the start escalation, and the answer
   runs the gate again), then runs the command there with `sh -c` for at most
   `REPRO_TIMEOUT` (default 10m, at most 15m). It runs twice, one pod
   each: first at the task's base (`CHECKOUT_SHA`, from the head's
   history), then at the head. The fetch writes only the commit's files
   into the workspace (a scratch bare repository, `checkout --work-tree`,
   the scratch removed), so the command sees no `.git`: a git command
   exits the same at both, and only a change in the files can tell them
   apart. A failed fetch is reported as exit
   -1. The activity heartbeats from its start, through the namespace wait
   and the image pull. The fault is reproduced when the command fails at
   the base (exit above 0) and passes at the head; one that passes at the
   base too is recorded `not_reproduced_at_base` and proves no fix. Exit 0
   at the head passes the gate. Anything else at the head sends the next attempt back to the agent on the stronger rung with
   the exit code and the output tail as findings, like red checks. The
   namespace and the token go when it ends. A card an alert filed whose
   issue carries no command, and whose session filed nothing with
   `file_repro`, runs no pod: the gate records `no file_repro filing`,
   and the stage sends the card back to the agent with a finding that
   names `file_repro` and both its forms, like red checks. Only at the
   stage's cap does the card go to a human.
4. `ModelReview` asks the `review_model` of the task's class for
   `{"summary", "findings", "follow_ups"}` over the brief
   (with the issue author and their standing, writer or outside account:
   an outsider's report is untrusted input), the diff and the gate
   results, through the gateway on the task's account (purpose
   `review`): its hold, the `model` ledger row `review/<alias>` and an
   audit row of kind `review`. A long summary is not refused. The tool's
   schema asks for at most 500 characters, and factoryd cuts a summary of
   more than 550 at a word and marks the cut with `…`. The answer carries one decision, its
   findings, and no verdict field: a finding holds the merge, so the
   verdict is `concerns` and the card goes back to its session; with none
   it is `approve`. A follow-up holds nothing: the card's review line
   records it, the pull request's comment lists it, and no approval waits
   on it. The diff is read whole and split per file,
   up to 8 MiB: past it the review makes no call and notes why, as it does
   when the feature an integration card reviews passes 8 MiB with every
   card's diff together. It goes in one call when it fits
   `limits.review_diff_kib` (48 KiB), else in as many parts of that size
   as it needs, one call each, four at a time, each call's input built
   when the call starts. A file larger than a part is cut by hunks. There
   is no cap on parts. Before the first call the review estimates what its
   calls will spend, with `policy.Fit` alone on each request
   (`policy.CalibrateEstimate`): its prompt calibrated on the task's newest
   settled call on the ref, else the ref's newest of any task, and its
   output at the ref's mean over its newest 100 settled calls, the last
   call at the whole limit; with no settled call on the ref, a token a
   byte and the whole limit for every call. A premium call the premium
   month cannot hold is priced on `big`, where the gateway serves it. When
   the card's free headroom cannot pay the estimate the review makes no
   call, and the note names the calls, the estimate and the headroom, and
   what the approval card offers: read the diff, then “Merge it” or “Send
   it back” (“Reject and close it” on a pull request the factory opened). A call the gateway refuses for
   headroom (the task's budget, the day's, the month's or the project's
   cap) is made again after the others, one at a time, and a call that
   failed without a refusal (a transport EOF, a 502) once more on the same
   part and the same model, its cost booked to the card like the first
   call. A call of a review or an audit that was never sent, since the
   gateway, LiteLLM or the database was away, is asked again after 10 s at
   first and a minute at most, for 6 minutes; then the head has no verdict and
   a human judges it. The gateway marks such an error with the header
   `X-Gateway-Unsent`, and so it marks a provider's 5xx without a price, for
   which it booked nothing. A 504 carries no mark, since the provider may have
   run the call past LiteLLM's wait. A call that may have run goes once more alone, since
   each try is paid. Every typed answer of factoryd takes the answer ladder, the
   review's inside its round: the answer is checked against its tool's
   schema (every required field, enum, cap and no unknown field, a text
   or list a tenth over its cap passing as it is, a plan's name of up to
   32 characters past its cap of 24); a key one letter from
   the one missing key is renamed and an answer's JSON in its text is
   taken without a call; rung 1 asks the same model again, rung 2 the
   class's bigger one (`big` above `small`), rung 3 `premium`, each with
   the model's own answer and the refusal lines after it ("answered in
   text, not through the answer tool"), a rung on the model of the one
   before skipped. A fault of form in one text climbs no
   rung: a text past its cap ("left: 87 characters, at most 79"), and
   the answer type's own faults of one text (the card editor's sentence
   counts, sums of money and repeated sentences). The field repair writes that text again, each
   text in its own call on `small` under the purpose `field-repair`,
   booked on the task the answer's call was: the call reads the field's
   path, its text, its fault lines and the one or two facts the text needs
   to keep its meaning (the stop's money for a sum, the choice's label for
   an effect), and nothing more of the step's input. Its answer is
   checked as that text in its place in the answer, by the same checks,
   and asked again with its refusal up to three calls; every other text
   stays as the model wrote it. A text no call fixed keeps its words, and
   a rung's refusal names only the answer's other faults: when only
   faults of form are left, the ladder goes to its end at once, where a
   text past its cap is cut. A rung after an answer that stopped at its limit
   (`finish_reason` `length`: the model thought the limit away), or after a
   first call that `limits.supervisor_timeout` cut, thinks at
   low depth (`reasoning_effort` `low`) and gets the input alone, with no
   refusal line. A `review` or `brief` call on `big` thinks at low depth
   on every rung from the first: at its own depth `big` spent its whole
   limit on reasoning on most such calls. A verdict at low depth
   carries `thinking: low` beside the model on the `model_review` and
   `audit` steps, and the review, the audit and the judgement name the
   alias that answered. Past rung 3, or when a rung has no time left or
   its call fails, a text over its cap is cut at it at a word boundary;
   a failed call is otherwise the call's failure, and any other fault is
   the note "model review answer invalid: step <step> on card <task>: no
   answer of its shape after <n> calls, the last on <alias>: <refusal>",
   which goes to the approver. Each rung is an `answer_rung` step on the
   card's timeline with its refusal and the repairs made to its answer. A
   value inside the slack passes each door as the ladder passed it. A
   call its timeout cut is the note "model review failed: the model did
   not answer within <d>". The audit, the gate supervisor (whose escalate
   names its recommendation), the label steps below their bound (the
   track step and the screening of an answer, each a label alone, policy.md's
   label model; a suspect verdict names its reasons), the delta round, the
   judgement, the hold-outs, the plan name and the briefs take the same
   ladder. The first five take rung 4 to the human their stop already
   asks; no human waits on the last three, so each keeps its fallback (no
   hold-outs, the plan's title as its name, the text without a brief) and
   files a human card "Fix the <step> step's answers, then close this
   card", one per step and project while it waits, naming the card and the
   last refusal. The
   activity's bound follows the waves of four calls, plus one for each
   retried call and one call's timeout for each rung, and stays ten
   minutes under the six hours of its attempt. The parts'
   findings keep the first 50 and a line that counts the rest; their
   summaries keep 8 KiB. The review of an integration card or a delta
   card adds one call, for the feature's behaviours: it reads the cards'
   briefs, their file lists and the names they add, and no diff. It
   judges no criterion, since `GateCriteria` settles the test, invariant
   and judgement criteria, and the approver the human ones below full
   auto (at full auto the gate settles those too). The first
   call reads each opened proof beside the diff, with the plan's test
   (`PlanTest`, below) where the pull request changed it, and a
   change that weakens what an opened proof checks, or removes it, is a
   finding, which the agent answers as any finding. The review is the one
   place that decides whether a finding of its last round still stands.
   A re-review reads the last review's summary and its findings, each by
   its id (`FindingID`) with the newest answer of each answerer since
   (`finding_answer` steps: the session's `fixed` or `refuted` with the
   evidence as code read it, a check-in's or a rung's refutation), a
   later part's call the findings on its files; a finding a human
   overruled is no finding of any call, and the first reads it under
   `overruled`. The answer rules on each listed finding once by its id in
   `last_findings`, `withdrawn` or `kept` with its `why`; a missing,
   repeated or unknown id and a kept finding with no why are faults the
   ladder refuses. A kept finding stands among the findings in its own
   words, so its id holds across rounds, and the answer's `findings` hold
   only new faults. Each call of a re-review also reads `fix`, the diff of
   the pull request's files, and of those it took back to the base, from
   the head the last review judged to this head (`fixSince`). Every part
   reads the whole of it, since a change in one part can break the code of
   another. A new finding quotes in `fix_lines` the line of that diff that
   makes the fault. A finding that quotes none is refused with the ways on:
   quote the line, or move the finding to the follow-ups, which hold
   nothing. The `model_review` step of such a round names the earlier head
   as `since`. Once the card's pull request merged, `Finish` files one
   direct card, label `bug`, with every follow-up of those rounds
   (`fileLateFindings`), each once. Its issue carries a marker, so a filing
   that was cut finds it again, and a refusal by Forgejo is logged and the
   merged card ends. A first round's follow-ups stay a list on the pull
   request. A project with no direct track gets no card, and neither does the
   merge of such a card itself, its successor or its retry (their timelines
   open with `late_findings`); the review's comment then promises none.
   When the earlier head cannot be read, or the change since is larger than
   `review_diff_kib`, there is no `fix`, and the review judges the whole
   diff as a first one does. An answer holds at most fifty findings. A head
   whose findings were answered since its review is reviewed again, not answered from the earlier verdict. A finding the
   review keeps against a refutation whose evidence code read is
   disputed: the review and the refutation disagree, and the `model_review`
   step names it under `disputed`. The run asks a human about each such
   finding once (change id `finding-disputes`), on the `findings_repeated`
   ask, whose reason names the finding, the refutation with its evidence
   as code read it and the review's why, and whose face offers "Overrule
   the review" beside room, a successor and the end. The overrule checks
   the head again with the findings ended; room or a continue sends them
   back to the agent, and the same finding asks no one again, in a run the
heal pass starts as well (Reconcile reads the findings asked about from
the card's findings-repeated cases). A plain
   review answer that carries `note`,
   `adjudicated`, `dropped`, `criteria`, `behaviours` or `gate_criteria`
   is refused. When the agent fixed
   a fault it did not reproduce exactly (`not_reproduced` filed with
   `file_repro`; `GateReproduction` comments it
   and records "not reproduced" instead of "skipped"), the answer must
   carry `"strict_improvement": true|false`. A gateway refusal
   (`refused_budget` at the task's cap: "model review refused by the
   gateway (refused_budget): ...", which names every part it struck), a
   failed call, an invalid answer or a class without a review model is a
   note on the pull request and the approval card; nothing it says skips
   a gate. The comment counts the calls of an integration card's review.
   The workflow's `audit` stage
   (between review and approval, `on_findings: human` only) runs
   `GateAudit` for a project whose file sets `audit: true`, else records
   it skipped: `redact.ScanDiff` checks the added lines for secret shapes
   (private keys, credentialed URLs, bearer tokens, JWTs, `sk-`, `ghp_`,
   `glpat-`, `AKIA`, a password or token assigned a literal), each hit a
   finding with file and line, never the value; then one call of the
   class's `audit_model` (purpose `audit`, bound `GateAudit`) over the
   diff, in parts of 48 KiB whatever `limits.review_diff_kib` says (one
   call each, four at a time, a file larger than a part cut by hunks), with a
   fixed checklist:
   secrets, network egress, RBAC and ServiceAccounts, policy and workflow
   files, migrations that drop or widen, the sandbox contract. An answer
   without a verdict, a part's among them, is a finding that no cap cuts
   and that records the attempt as not run. A refused call is one finding
   for its refusal, failed calls one for each status (`status 429`), each
   naming its parts, and the parts' findings keep the first 50 and a line
   that counts the rest. A diff past 8 MiB, or calls
   the card's free headroom cannot pay for (estimated as the review's),
   is one finding and no call. The findings go to the card's
   "Security audit" section and the timeline step `audit` (verdict,
   model, deployment), never to the pull request; on the merge rule auto
   they send the merge to the card. A finding at a file a human confirmed
   (`audit_finding_confirmed`) holds no verdict: the step lists it under
   `covered`, on the head it covered, beside the confirmation in
   `confirmed`. A roll task skips the stage.
   From change id
   `review-verdict` on (backlog 68), a review stage that ran and gave no
   verdict puts "review: the review gave no verdict: <note>" on the card
   whatever its `on_findings`, so it is never a pass and the merge rule
   `auto` never merges past it; a roll's review (no model call) is no
   finding, and the review stage takes no `when`: `enabled: false` is its
   only skip.
5. `GateCriteria`, at the approval of a
   plan's integration card or delta card. On every other card of the plan
   it runs the tests of the kind test criteria the card carries (the
   card cites the criterion by its id and lists a directory holding its
   suite) for which no other carrier still has to merge: a carrier whose
   card merged, or whose every card ended, waits for nothing, and one
   not filed yet still has to. Each test runs from the card's head by
   its suite and name, and each that does not pass is a finding that
   holds the merge and goes back to the agent: the run's line, the test
   the card writes, the criterion's claim, inputs and expected numbers,
   and the run's output. That run writes no row, opens nothing and
   leaves no comment; a card with no test due skips the gate, named why
   on the timeline. Two carriers can each pass their gates while the
   other still has to merge, so the merge's turn, where a project merges
   one pull request at a time, reads the tests due again (`CarriedDue`):
   a test that came due since the card's gate ran, because another
   carrier merged in between, runs in the turn on the head that holds
   main, and a finding goes back to the agent instead of the merge (at
   its cap it rides a new merge ask). The integration card's gate judges every criterion
   again on the assembled feature, where later cards' work may break a
   test. It runs once, before the approval
   request opens, on the head the request will name, and again when a
   press finds criteria it never judged. One runner pod, with no agent,
   runs every entry in the reproduction's sandbox: the fetch init
   container alone holds the read token, on the factory's image, the
   worker container (`MODE=proofs`) holds none, and the list of entries
   reaches it over the message port under a bearer of which it holds the
   hash alone. Each entry is bounded by `REPRO_TIMEOUT`, the whole run by
   `PROOFS_BUDGET` (35 minutes), and neither mounts the project's shared
   cache: Go and npm build cold under `/build`. A worker that ran no
   entry and says why, as a fetch that failed for good, ran no
   criterion: it is the start escalation, with no row, and the answer
   runs the gate again.
   Per entry the worker writes the proof's file into the tree and runs
   `bash check test <suite> [<name>]` there by exec, with `CHECK_REPORT`
   and `CHECK_ARTIFACTS` bound, and one stdout line answers the exit, the
   output's tail, the gzipped JUnit report and the artifacts. If an
   entry has no file, names a test and names a suite of one directory,
   and no `*_test.go` file in that directory declares `func <name>(`,
   the worker searches the tree. If exactly one directory declares the
   test, the entry runs there and its line names both directories:
   "TestX in ./b passed (the criterion names ./a)". If two or more
   directories declare it, the entry runs in its own suite and its line
   names them: "no test TestX in ./a (declared in ./b, ./c)". The search
   skips the directories go skips and reads only regular files inside
   the tree.
   `readReport` reads that report: a suite passes when no case failed and
   one ran, a named test is read by its own case (a case of its name that
   failed fails, no case of its name is missing, every one skipped
   skips), a report that is absent, empty or does not parse is "no
   report", and a build failure reads as missing with the build's errors
   in the evidence. The entries are every stored proof (blind), every
   opened proof by its suite and name from the tree (open), every
   invariant criterion by its suite, and each judgement or human
   criterion's proof for its artifact. The hold-outs run last, so no
   criterion's run sees a hold-out's file. The gate reads the proofs the
   plan owes, the list the prover files against: each criterion and kept
   extra promise with no standing proof (stored or opened, and a
   criterion's of the claim, inputs and expected numbers the plan holds
   now). While the plan owes one and its prover may still store it (open
   and not ended, ended where the prover pass opens it again, or not
   opened yet while it can be), the gate runs no test, writes each owed
   criterion's row unmet and asks to wait: the ask names the prover and
   how many of the tests it writes it owes, or says it opens once the
   foundation card is merged. That wait is factoryd's own: rung 0 holds its
   case (`wait_on_proofs`, a case of kind `other` at the gate `criteria`
   whose words are the ask the card's last `gate_criteria` record names),
   wakes it each minute and asks no rung above it, and the card stays in
   review, its line and its case "waits for 4 of the 12 tests the prover writes".
   Once the plan owes nothing its prover may store, the wake answers the
   case with `reverify`, the card's run takes its head through the gates
   again, and the gate runs. The wait ends with the prover: its own stop
   asks a human when a session files nothing, and a close, a plan's close
   or the policy's end of the prover class ends the wait at the next wake;
   a closed card's case ends as every case of an ended card does. Once
   no prover will store them (a human closed the prover, which the plan's opened card offers while the prover waits for a place, its foundation
   card ended other than done, or the policy runs none), the gate runs
   every standing proof, holds each owed criterion unmet and each owed
   extra promise with no run, and each is a line for the human at the
   approval that says why ("Criterion x has no stored proof: the plan's
   prover t-1 ended closed without it; sending the plan back to the planner runs a prover again.").
   With nothing owed it runs every standing proof, whatever the prover
   does.
   The rows land in `criteria_verdicts` on the plan's integration card,
   source `gate`, one per test and invariant criterion: met for a passed
   run, unmet for any other, the run's line the evidence, opening
   `blind: ` or `open: ` when the proof has a state. A run on the pull
   request of a card that ended undelivered (closed, failed, or done with
   nothing merged), as an attempt still running after a human closed the
   card, writes no row: each write reads the card's row under a share
   lock, so the card's end waits for a write, and a write after the end
   is refused. A green stored proof
   is met, blind, and stays stored. Any other outcome opens it:
   `OpenPlanProof` turns its row opened, the event `proof_opened` lands
   on the card and the plan once per head, and a finding hands the
   builder the criterion, the proof's code and the run's output: a test
   that does not build at the head, as one that calls code no card of the
   stage added, opens as a red one does. A stored proof opens without a
   blind try when the proof judgment found its test broken again after
   the prover filed it a second time (`cannot_pass` with `broken_test`),
   or when its test passed at main
   and the judgment answered that it asserts nothing, or ended without
   an answer. Its finding says the test is what to fix first and carries
   the judgment's reason and recommendation, which the event's message
   carries too. A stored test that passed at main runs blind only once
   the judgment answered that it asserts its claim: until then the gate
   waits (below). The event also
   carries the proof's result and output at main when the prover filed
   it (`at_main`, `at_main_output`), and the card's drawer shows them
   beside the opened proof's code, with the review model's judgment of
   it in one sentence. An opened proof
   that runs red, or whose file is gone or not at its path in the head,
   is a finding. One whose file at the head is not the plan's test is
   `changed` on the line, with both contents (`contents`: the first 12
   hex of the sha256 of the plan's test, then of the head's file). The
   plan's test (`PlanTest`) is the stored code for the card whose gate
   opened the proof, and for any later card the file at its pull request's
   merge base, which an earlier card merged; the stored code while the
   base holds none. So a change belongs to the pull request that makes it,
   and a later one that leaves the merged file as it is raises nothing. A
   run at main's head marks none changed. The review's input and the merge
   card compare with the same test. The
   monitor's flag `opened_proof_changed` keys its case on them, not on
   the head: a settled flag stays settled across pushes that leave the
   file as it is, and comes again once the file changes.
   A judgement or human criterion's proof writes an artifact, which the
   gate stores on the integration card. `judgeArtifacts` keeps each at
   `ArtifactKey` and calls the model once per judgement criterion, with
   the criterion's pinned prompt and `judgementAnswer`, no tool and no
   diff. Its input is the artifact with the test that wrote it, and only
   a test that passed is judged: one of a criterion the model judges that
   did not pass is a red test criterion's run, whatever it wrote (its
   blind proof opens to the builder, an open one's line is a finding, the
   row is unmet), and no call reads its artifact. The stored artifact
   keeps the test's suite and its `outcome` (`passed`, `failed`, …). The
   row's source is
   `judgement`, its evidence the model's reason with the model's alias
   and the prompt's hash, and the `judgement` line goes on the timeline.
   Below full auto a human criterion gets no row from the gate: the
   human settles it on the merge card (`console.md`). At full auto, read
   at the gate's run (`plans.ApproverJudges`), the gate judges a human
   criterion's artifact exactly as a judgement one's; its prompt is the
   criterion's claim with its evidence line ("The criterion: … The plan
   says a human sees: …"), since no planner pins one, so the judge
   judges the claim on the artifact of a test that passed. No artifact is no
   verdict, an unmet verdict is a finding for the builder, and the merge
   ask holds no criterion that waits for a human's word. Such a
   criterion was put while the project ran below full auto: at full
   auto `put_criterion` refuses the kind `human` (below).
   The comment on the pull request reads "The criteria gate on <head>:
   <k> of <n> criteria met. A human settles the human criteria at the
   approval.", below full auto,
   each criterion's line under it.
   From change id `blind-proofs` on, the gate's findings go back to the
   agent as the criteria stage's do, and to the card at the session cap.
   The plan's standing rows ride `GateResults.Criteria` to `AutoMerge`. A
   press whose never-judged criteria are the gate's runs it again
   (`Unjudged`, `regate`), a press that waits on a human's row holds the
   merge. After a plan card's session that ended without a push,
   `ProofsAtMain` runs the proofs of the criteria the card cites at
   main's head: every one passed ends the card done with "proofs met at
   <head>: <ids>", anything else is the next session's finding, naming
   the criteria not met by id alone. It opens nothing and writes no row.
   A plan's close settles a criterion on the rows only while they judge
   main: the plan's newest criteria card (its newest delta card, else its
   integration card) merged its own pull request at the head its gate
   judged (its newest `criteria_judged` record and its `pull_request_merged`
   record name the same head), not reverted, and no
   card merged (by its `pull_request_merged` event, else its finish with a
   merge commit) or was reverted after it, or a run of the gate on main's
   head is on record for the plan as it stands: its newest revision and
   each card's status, finish and revert. Otherwise only an approver's
   row settles it; the production hold and a plan's Close count open
   criteria the same way, except that a Close, the human's decision, runs
   no gate again and waives no criterion the newest run on main met
   (`met` on the newest record of a run's outcome) while that met row
   stands, no card of the plan merged after the run started, and no card
   is reverted that the run's record did not mark reverted, however the
   revert is dated.
   Once every card is final and a gate criterion has no row that settles
   it, the close runs the gate on the integration card: at its pull
   request's head when its rows judge main, else at main's head, the commit
   fetched by itself, whose invariants read the checks of the commit main's
   head was tested as (`TestedCommit`: a push under `k8s/` alone starts no
   main run), by the project's `chain.test_context` status alone when the
   commit carries it, so a running or red image job fails no invariant, with no comment, after it withdraws every row but the
   approver's (`criteria_rows_withdrawn` on the plan's timeline); each
   record of a run's outcome names the criteria it left met (`met`). A failed
   card is final as any other. A plan every card of which closed without a
   merge put no change on main: the gate does not run, and the close
   check ends the plan closed. It denies the criteria asks, closes the
   plan's issue with "Every card of this plan closed without a merge, so
   the plan is closed. It merged no change.", records `plan_closed` and
   moves the plan card to `closed` with the reason `every card closed
   without a merge`. Each state of the plan gets at most two
   attempts; a card that ends or is reverted after the last run, or a new
   revision, makes the gate due again.
6. `AutoMerge` decides:
   the project's merge rule is `auto` (`projects.merge_rule`, read by
   `GatePolicy`; the factory's own two projects run at `auto`), the risk
   class's outcome is `auto` (allowed on class `normal` only; the policy
   decoder refuses it on any other), the gates read the diff (8 MiB at
   most), the review's verdict is `approve`
   with `strict_improvement: true` (the review answers it on
   every pull request; false or missing sends it to the card), and the
   fix is proven one of three ways: the reproduction failed at
   the base and passes at the head, the agent recorded the fault it
   fixed (`not_reproduced`, with or without a reproduction command), or,
   from change id `blind-proofs` on, a plan's integration or delta card
   whose criteria all stand met or waived on `GateResults.Criteria` (an
   open criterion holds the merge). An update card whose pull request holds
   the factory's own move alone (`PolicyGate.OwnMove`) needs neither the
   review nor the proof. Its review stage does not run when the merge needs no
   human (`AutoMerge` finds no other unmet condition).
   Then `AutoMergeNote` records the auto merge on the timeline, and
   `Merge` first approves the head as the merge gate's user `factory-gate`
   (an APPROVED review whose body lists every condition
   `AutoMerge` found met, in factoryd's words alone, never a command, note
   or summary an issue, an agent or a model wrote, with the
   project's gate token), then merges as factory-merge with no card. A
   project whose merge rule is no longer `auto` when Merge runs, a missing
   gate token or a refused approval is a refusal like Forgejo's, and the
   first two post no review. Anything else,
   or an auto merge Forgejo refuses or that fails, goes on to:
7. `RequestApproval` opens an `approval_requests` row (kind `merge`,
   status `pending`, the task, project, pull request, and in `spec` the
   risk class, the migration flag and paths, the review's verdict and
   summary, the reproduction, the head, the agent's recommendation (its
   last message, `tasks.agent_summary`) and why no auto merge; after the
   merge queue's cheap turn also `checked_head`, the head whose green
   holds for the synced one, whose checks the request's case reads as the
   merge does, so the approval is open on arrival). A task
   has one pending merge request; a new attempt, a moved head or a
   newer request marks it `superseded` (not `denied`: nobody refused it),
   and the task's end denies its pending requests of both kinds (a
   resource request survives a new attempt). The pull request's
   synchronize webhook supersedes the request only when the new head is
   not the request's `head_sha`: the merge queue's sync asks on the head
   it made before its push reaches the webhook, and that request stands
   (the `merge_moved_head` row then carries no `note`). A card in review
   at its approval whose newest merge request is superseded, with none
   after it, gets `ask_again` from every heal pass, once a minute: its
   approval wait reads the branch's head, takes a head past the
   request's through its checks (and through every gate when its change
   set differs) and asks on it once they are green, and asks again on
   the same head otherwise, with no human act. The request's case opens at
   rung 0 and climbs as a stop's does, rung 1 skipped: on the merge rule
   `auto` rung 2 approves or denies the merge, but approves one head once
   and no class the policy keeps a human on (the prompts, the policy tree,
   the runner image, a removal); on any other rule it
   hands the merge up with `approve_merge` or `deny_merge` as its
   recommendation. Only then does the request reach Needs you, the card's
   drawer and the inbox, whose row offers “Merge it”, or “Run the failed checks again” on
   a factory pull request's red checks; until then the chat's merge tools
   refuse, naming the case and its rung. The face posts no comment and
   keeps the card in review. Its why line says why the ask is at the
   human, from the case's state: "…, and the factory's rules let only a
   human merge it" only for a class the policy keeps a human on; "The
   project's autonomy is <level>, and below full auto only a human merges
   a change" below full auto; else how rung 2's newest step left it:
   "The factory agent handed it to a human.", "The factory agent did not
   answer within <bound>." or "The factory agent did not judge it: the
   model provider refused."; with no such step "It waits for an approval
   before it merges." The agent's own words stand in its view below.

The workflow then waits, without a timer, for `approved`, a change
request, `pr_merged`, `pr_closed` or `issue_closed`. The answer
`reverify` ("Check the work again") to the merge approval runs the
gates again from the first stage on the same head, and a new approval
request follows.

"Overrule the review" (`reverify` pressed in its `overrule` form, with
the human's reason) is a human's alone: a resolution that carries it from
any other rung is refused ("Only a human overrules the review"), and the
project agent's answer tool cannot carry it. It ends every review
finding that stands: `Act` writes a `finding_answer` step `overruled` for
each, the reason its why, before the run hears the answer. An overruled
finding is ended for good (`OverruledFindings`): no review lists it
again, a review that raises its words again has the finding dropped by
code, and the card's facts count it open no more. A face offers the
overrule wherever review findings stand: the session cap, the agent time
cap and the budget floor (`cases.LimitAnswers`), a gate stop of a refused
review, the review that keeps its findings (`findings_repeated`), and
every monitor flag of a card whose review findings stand, where it ends
the findings while the card's session runs and the card goes on; the
stops the run waits on check the work again. The console approves
by submitting the human's APPROVED review through the human's own OAuth
token, then calling `factoryd.ApproveMerge` (a pending merge request of
that task and pull request is required), which signals `approved` with
signal-with-start like the webhook path. An approval the project agent
decides (in a wake, or unconfirmed in a human's turn at full auto) is the
factory's own, whoever is online: the console posts no review, and every
approval request, plan answer and signal it decides names `factory-chat`.
A merge card of a plan's integration or delta card holds a row per
criterion, and “Merge it” opens once every human row stands (`console.md`).
`Merge` treats approver `factory-chat` as the merge gate's own
decision: on the merge rule `auto` it approves the head as `factory-gate`
with `The project agent approved <head> on the project's merge rule
auto`; on any other rule, or without a gate token, it refuses as
above. `Merge` then merges as the
dedicated user `factory-merge` (`FORGEJO_MERGE_TOKEN`, secret
`factory/forgejo-merge`, on the factory's own repositories; a registered
project's own `projects.merge_token`, which also reads the project's
writers for the trust gate) with `head_commit_id` the gated head, and the
task finishes done. main's protection lets factory-merge merge but not
push, and only after an approval by a user on the approvals whitelist, so
Forgejo itself refuses the merge without the human or, on the merge rule
`auto`, the merge gate's `factory-gate` (`FORGEJO_GATE_TOKEN`, secret
`factory/forgejo-gate`; a registered project's `projects.gate_token`),
which may approve but neither merge nor push (405; a moved head or a
conflict is 409). The intake ignores factory-gate's reviews as it does
the bot's: they are factoryd's own, no human's decision. The trust gate
never trusts factory-gate, a writer on the repository, so its comments
steer no task. A refusal is commented with what fits and the
wait goes on: a refused auto merge goes to a human, whom the next merge
request asks (approve it in the console, or merge it in Forgejo); any
other approval decided its request, so what fits is a merge by hand in
Forgejo by a human on main's merge whitelist, or the card's close. Merge
refuses by itself a pull request whose base is not `main`, and a gated
head whose combined commit status is not green (`merge_red_head`, the
card reads `the checks are red on <head>: the merge waits for a green
head`): the approval stays, and a change request sends the agent back. A merge that
fails otherwise (Forgejo unreachable) is retried five times, then
commented and recorded (`merge_failed`); the approval stands and the
merge is tried again after 10 minutes. From change id
`merge-failure-reported` on, a Merge that ends in an error (a 404, its
last attempt timing out) is reported the same way (`ReportMergeFailure`)
and retried too; a newer approval replaces a pending retry. From change
id `merge-retry-cap` on, one approval's merge is retried at
most six times (an hour); then a single comment and a
`merge_retries_exhausted` step say so, no timer runs, and the task waits
for a signal: a new approval restarts the merge with a fresh count. A human merging in Forgejo stays
valid (`pr_merged`, or found by Merge and credited to that human, with
the head they merged). An approval signalled before the request opened,
or for another pull request, does nothing. From change id
`gates-pinned` on, `GatePolicy` and `ModelReview` check that the pull
request's head is still the gated commit (a moved head fails the policy
gate and skips the review with a note), and the model review races the
terminal signals like the checks and the reproduction (it heartbeats, so
the cancel cuts its model call, whose hold is booked); a task without a
reproduction command gets a `gate_reproduction` step saying so. The second pull request merged this way proved the pinned gates.

The first pull request merged this way added this sentence.


## A stage's branch

The cards of a plan's stage build on a branch of their own, `stage-<plan>-r<revision>`, and reach
main in one merge. `tasks.base` names the branch a card starts from, `main` for every card outside a
stage. `tasks.integration` marks the stage's integration card, whose pull request merges the branch
into main.

- **Its start.** factoryd makes the branch from main when the stage's first card starts, never while
  main is red (`makeStageBranch`). In a project that it registered, it also protects the branch: only
  factory-merge pushes to it. In a seed project, the factory's own among them, factoryd administers no
  branch, so the branch has no protection. There the gates of the stage's merge read a branch whole that
  holds a commit no card merged. A stage whose only card is the integration card gets no branch. The
  table `stage_branches` holds one row per branch, with the time its content last took main (`main_at`)
  and the commits that the factory made on it (`made`).
- **A card of the stage** starts at the branch's head, merges into the branch and keeps the status
  `merged` until the stage lands. The checks, the policy gate, the review and the audit run as on any
  card, and their findings go the same way, to a human in the end. The project's merge rule asks nobody
  for this merge, and neither does its class: the stage's merge into main asks once for all of them
  (`noHuman`). One kind of file asks at the card, whatever its class: a file that steers a session or
  checks its work straight from the clone, since the stage's later cards run with it before main has it.
  These are `AGENTS.md`, `CLAUDE.md` and `CONTEXT.md` in any directory, `opencode.json`,
  `opencode.jsonc` and `.opencode/` at the root, and `check` (`sessionFiles` in `internal/worker`). A
  file that one of them names or calls, such as a script that `check` runs, is not in the list. A path of
  class `high` needs a security audit that passed, in a project that has one.
- **Its queue.** Each branch has a queue of its own. A red main does not hold it. The cheap turn is
  main's alone: after a sync the checks run again.
- **What "merged" means.** A dependent starts once the card it waits for is in the branch the
  dependent starts from (`dependencyMet`). A card outside the stage waits until the stage is on main.
  A card of the stage that waits for work that reached main later than the branch gets main merged
  into the branch first, at its start or at its turn to merge (`bringMain`). When that merge conflicts,
  the agent merges main into its own branch. The workflow files that main brings then count as main's.
- **The merge into main.** The integration card's pull request holds the whole stage. Its class counts
  every path. Its review, its audit and its anti-cheat scan read what no card's gate read: the
  card's own commits and how it resolved the conflicts with main (`gateDiffs`). A branch that holds a
  commit that neither a card merged nor the factory made is read whole. The merge takes the branch's
  newest head: when the pull request lacks it, factoryd merges it in and the gates run again
  (`takeStage`). When a human approves the merge, the one request lists each card of the stage with its
  class, its migrations and its paths. A card's review that left a remark, or did not find the change a
  strict improvement, asks that human too, unless a human or the project agent decided the card's own
  merge.
- **After it.** `LandStage` gives each card of the stage the base `main` and the stage's one merge
  commit. The pass `stage_branches` deletes the branch, as it does when the plan closes. A merge in
  Forgejo by hand may bring less than the branch holds. The head of its pull request says which cards it
  brought (`landedPart`): those land, and the others stay on the branch.
- **A stage that no card lands.** The integration card ended, or a merge by hand brought less, and work
  waits on the branch. The plan neither closes nor starts its next stage. It asks its human once, with
  the cards that main lacks and those it holds. The human replans the plan or closes it without that work
  (`strandedStage`).
- **Work that comes off.** A replan that names a card whose work only the stage's branch holds
  reverts that card's merge on the branch (`takeOffStage`), and the card ends closed. When the revert conflicts, the planner
  gets a finding and files a card that removes the work. A replan that takes the whole plan off main
  marks the running stage's branch (`stage_branches.dropping`). The branch goes once no started card
  works on it (`dropStage`), the revision files only after that, and the stage's next start makes the
  branch again.
- **A plan that closes before its stage merged** ends the stage. Its open cards stop first, the
  integration card before the others ("A closed plan" below). Then its merged cards close, the plan's
  salvage branch takes the work, the branch goes, and main stays as it was (`endClosedStage`). The
  plan's issue names the cards whose work main does not take.
- **A merged stage that comes off main** comes off whole, by the revert of its one merge commit. A
  replan names every card of the stage. A repair card that calls `revert_card` on any card of the
  stage takes the stage off, and one card, in the integration card's place, brings it back.
- **Work of main that a stage built on** and that a repair card takes off main: the stage's integration
  card waits for the card that does that work again, so main's revert does not take its lines out of the
  stage (`StageWaitsOn`).

## A closed plan

A plan is closed when its card is `closed` or about to end so, or when its `plan_closed` row stands
(`planOver`), whoever closed it: a human on the console or in Forgejo, or the factory. The console's
Close writes the row at once, also while cards run. In Forgejo, a close of a done plan's issue with open
promises closes nothing: the issue opens again and the plan asks. A plan that only failed is still open:
its Retry goes on with its cards. Its Close closes it as any other plan.

- **No card of a closed plan starts.** Its queue reason names the close. Retry on a failed
  card of the plan is refused.
- **No card of a closed plan merges**, into main or into a stage's branch. `Merge` reads the plan's close
  first and again right before each merge call. A held card leaves the merge queue, so the next card gets
  the turn. The console's Close waits for a merge call under way, so none lands after it. One limit
  stays: a merge call that Forgejo already has when a human closes the plan in Forgejo, or whose answer
  never reached factoryd, can still land.
- **Its open cards stop** in the next criteria pass, which the console's Close wakes
  (`stopClosedPlans`): the card that lands the stage first, then the newest. A running session stops as
  for a replan, and so does one that starts at that moment (`heldAtStart`). A card with no session ends
  `closed` with a reason that names the plan. A card that Forgejo merged before the close ends by its
  merge. The plan's issue names the cards of the plan that stop.
- **A card that one of its cards delegated** stops with it once the plan card is `closed`: factoryd closes
  the card's issue. It goes on after a plan that finished, whose card stays `done`.
- **What main holds stays on main.** The work of a stage that never merged goes to the fork's branch
  `salvage/<plan>`. Work that the branch kept before and the new head lacks moves to
  `salvage/<plan>.<commit>`. The sweep deletes both 30 days after the plan closed and its last card ended.

## The merge queue (merge: {queue: project})

A process with `merge: {queue: project}` merges one pull request of a
project at a time. At the approval stage the task enters the project's
queue (`merge_queue`, the project being its repository, oldest entry
first) before the card or the `auto` decision. An `auto` merge holds the
turn through the merge. A card that waits for a human or the ladder to
decide is outside the queue. The approval puts it into the queue again,
and it holds that turn through the merge. Behind others, its status stays
`in-review`, its gate is `merge-queue` since it entered (the card reads
`merge queue, 2 ahead, for 6 min`), and the workflow waits for
`queue_turn` or 5 minutes, then asks again. At its turn `SyncWithMain`
merges main into the head branch as the owner of the head's fork (the
bot, or factory-projects for a template update; any other fork is
refused)
(`POST /repos/{owner}/{repo}/pulls/{index}/update?style=merge`, proven on
Forgejo 15.0.9 by `TestUpdateBranchAsBotOnFork`), unless the pull
request's merge base is main's head; Forgejo recomputes the merge base in
the background, so a stale one costs an update that moves nothing. A
head that moved (`queue_synced {from, to, main}`) runs the checks stage
again, recorded as factoryd's own move like a re-run's head; policy,
review and audit do not run again. Red checks there go back to the agent
prefixed `after main was merged in:`, a 409 takes backlog 70's conflict
path, whose instruction reaches the next session with no check-in, as a
fact of Forgejo's, and both leave the queue; green, the approval request and the
merge are pinned to the synced head. Every way out of the turn leaves
the queue (`queue_left`) and signals `queue_turn` to the new head, and so
does `Finish`; the heal pass signals every head still in gate
`merge-queue` once a minute (the heal pass signals no other card, so a long
approval wait adds nothing to its history). Timeline steps:
`queue_entered`, `queue_turn` (which ends the gate `merge-queue` of a
task that waited), `queue_synced`, `queue_left`.

From change id `auto-moved-head` on, one rule decides every head that
moved past its gates, whoever moved it: the merge gate's own update, the
queue's sync before the request, at the approval's turn or at a
re-stage, an agent's push, a force push, or the branch head a re-run of
the checks found. When the gates pass, the run stores the pull request's
change set (`ChangeSet`): every path whose entry differs between the head
and its merge base with main, with both entries' mode and object, hashed
to `sha256:` and 64 hex. Every read names its commit by sha in the
repository that holds the head, so no ref that Forgejo moves after a push
stands in for it; the merge base comes from the compare of main with the
head (Forgejo 17's compare names none: it is the parent outside the
compare's commits that each other one reaches). The gates pass only when
every stage passed on one head: a head that the checks' re-run finds
before then with another change set, and a head that the policy gate,
the review or the audit finds the pull request on, start every stage
again from the first, on a card with no agent too, and only a pass whose
stages all judged one head stores its change set. A moved head with the
same change set merges after its checks alone, and a clean merge of main
keeps it, since the pull request's files keep their objects. Any other
head, one whose change set cannot be read among them (a refused read, or
a Forgejo that fails 3 reads within a minute), leaves the queue
(`the head changes what the gates did not judge: every gate runs again`)
and goes through every gate before a human is asked or anything merges;
a merge of a main that changed one of the pull request's files is such a
head. Each merge passes `head_commit_id`, the head the gates or this rule
judged, so Forgejo refuses it if the head moved again. Every restart of
the gates counts toward a bound of 3 held heads over the run, whatever
moved the head. A moved head kept with the gated change set, such as a
clean sync from main, runs no gate again and never counts. Past the bound
the card leaves the queue and waits for a human before any gate runs
again. The case names both causes: `the pull request's head moved past
its gates 3 times (…): by a push to the branch, or by the merge queue's
merge of a main that changed the pull request's files. Answer to judge
<head>, or close the card.` Every answer starts the count afresh: an
answer judges that head, a change request sends the card to the agent,
and a close ends the card.

A queue head
whose checks are red at its merge (`merge_red_head`) does not wait for a
human: its approval request is withdrawn (an approval sent meanwhile
finds none open) and it takes its turn again. A red main pauses the
queue of its project, whichever project it is: one path repairs every red main.
Main is red when a push run
of its newest commit failed or was cancelled on main's head, and green when every run
of a commit ended green. The factory re-runs each failed job of the run once (Forgejo
17's job rerun API; a job's `attempt` above 1 marks its re-run), so a
flake ends the pause with no card. When the job `smoke`, `promote` or `revert` of a
project's main is red, the factory runs the job `staging` again, once: it
rolls the same image, and the other three follow. The attempt of `staging` alone
says whether that re-run is spent. While a plan is open on main, production is held:
a main run skips prod and ends green. The factory releases such a run when the hold
ends, and runs only its job `promote` again. So a run that was held and released gets
the re-run of `staging` too.
The factory changes the cluster at three times: it updates a part of the cluster to a
new version, it takes such an update back, or it rolls its own release. A job that
failed at such a time otherwise runs again once. A run with a red `smoke`,
`promote` or `revert` gets no such re-run, only the one of `staging`.
A runner that dies in silence leaves its run blocked. The factory takes such a run
as red after 1 minute. It re-runs this run once also while a card or a plan's revert
already holds the pause. The same holds for a red run whose image stands in prod with
no judgement and no revert.

A companion repository is one that the project's file lists under `companions`. A
fault in it can turn the project's main red too. So the factory notes the
companions' heads each time it judges a red main. When a companion's main has moved
since then, the factory starts every red run of the commit again by itself. It does
so once per companion head, also when a repair card is already open. The repair card
is the card that brings a red main back to green. While the runs of the first such
start of a pause run, the repair card starts no new session. The card's line then reads
`waits on main: its red run runs again, because a companion repository moved`.
A session of the card that already works goes on. A later start in the same pause does
not hold the repair card, since a companion can move many times an hour. When the runs
end green, the pause and the repair card end. When they end red, the repair card goes
on. When Forgejo refuses a start, the factory does not try that companion head again.
When Forgejo fails, the next poll asks again, and the repair goes on meanwhile.

A re-run red too, one Forgejo refuses
or one that ends cancelled, and a job list Forgejo does not answer, file
the repair card, a `coder` card that merges ahead of the queue. Its
brief names the red run and its commit, main's last green push run and
its commit, so the agent runs `git log --oneline <green>..<red>` in its
clone for the commits that can have broken main, and the remedies it may
take: fix main forward, or take the card that broke it off main when its
reading points there. For each failed job it names the failed steps and
the command each ran, read from the push workflow of the red commit, and
says that a pull request's checks run a workflow of their own (this
repository's main runs `go test -race` with `INFRA_FACTORY_DIR`, its pull
requests do not). Its objective then carries the excerpt of each failed
job's log under a heading that marks it as information, not
instructions, and the tool `ci_log` reads the whole log of any job of
the repository in parts. The excerpt is
the last lines of each step that Forgejo lists as failed, each under a
line that names the step. A job that ended without a verdict (below) shows the
last lines of its whole log, under a line that names the measured cause. A job without such a step shows the last lines of its whole
log. A job shows at most four steps: the first three and the last. The
steps share 60 lines and 4 KiB a job evenly, the jobs share 8 KiB, and
the text is scrubbed of secrets. A log factoryd cannot read leaves a line
that says so. The checks gate gives a red check's finding the same
excerpt, at most 40 lines and 4 KiB.

A verdict of a CI job is a step that reports a failure, or the success of all
steps. A job can end without one. The factory decides that for a pull request's
checks and for main's by one rule, from measured facts: the states and the ends of
the job's steps, its run time against its `timeout-minutes`, and the death record of
its pod. The record is found by the name of the runner, which the first line of the
job's log holds. A job with no log line has no record, and it counts as a failure.
A job without a verdict runs again on the same commit. The cause sets the bound:

- The platform ended the pod, such as a node that restarted: the job runs again
  after attempt 1 and after attempt 2.
- The runner ended the job at its time limit: the job runs again after attempt 1.
- The pod reached its own memory, storage or time limit: the job runs again after
  attempt 1.
- The pod ended and no measured fact names a cause: the job runs again after
  attempt 1.

The attempts count together, whatever ended each one. A job runs at most three times
on one commit. A job that first runs at attempt 2, because a job it needs ran again,
gets no re-run of its own unless the platform ended its pod. A job that reached its
bound fails the check, and the finding names the measured cause. Each re-run has the
whole time of the checks wait.

On main, a run whose red jobs all ended without a verdict is not red, and the queue
goes on while they run again. A red run that the factory cannot read yet pauses the
queue with no card. A main run that already rolled staging pauses the queue and
starts again once, at the job `staging`. Past the bound, a human gets the card when
the pods died for another cause than their own limits, and an agent the repair card
in every other case.

No time bound ends the pause of a red main and
nothing reverts by itself: only a green push run of main ends it, one that
tested its commit. A run whose workflow skipped its tests for main's newer
head (the project's `test_context` is skipped or missing there) ends no
pause. A project whose runs the factory stops reading, since its file turns the
chain off, its chain block is unusable or the project is not active, keeps no
pause: it ends, and its card closes with the reason (`MainFix.End`). A repository
that the projects token does not see says nothing of its main, so its pause
stands and an alert asks for the access. `Merge` reads the pause too, since main can turn red under a card's
turn: it holds every card, a roll and a card of a process with no queue among
them (`queue_paused` with `why`), but those that `QueuePause.Holds` names, the
one list for the start and the merge: the pause's own cards, a repair card that
the pause does not name yet, and the canary, which proves the cluster while a part
moves. The merge of a part's move (`PartLand`), its return and
the rollback of a roll (`LandRevert`) do not ask the pause, so a move that
started on a green main ends, forward or back. A held card takes its turn again after the pause, which merges the
repaired main in. The
repair card's own stops climb the ladder as any card's do. When it ends
without a merge (failed, closed, out of sessions and closed at its
case), or merges while main stays red at its merge, the factory files the
red main card (source `still-red`), factoryd's own human card, whose
case climbs from rung 0 to the factory agent at rung 2 and then to a
human (rung 1, the check-in, reads a card's session, which a human card
has none of). A repair card that found nothing to change files it too: the
card carries the reason and offers the re-run of the failed jobs. A repair
card that stands queued for one reason for 30 minutes, such as the month cap
or a human's hold, files one red main card that names the reason. The move of a part
files none, since it ends by itself or asks on its own card. The
pause keeps that repair card, which starts by itself once the reason is gone, and
the card closes then. A project without agents gets the repair card as a human
card. When a human closed the pause's card, the factory asks again as soon as a
later run of main is red, or once main stands red for 30 minutes after the close.
The same holds for the card on a repair card that cannot start, and for a run that
stalled and keeps main's later runs from starting. A repair card that closes into a
successor hands the repair on: the successor is a repair card, and the pause names it.
So no pause goes on for longer without an open card. The answers of the red main
card are File a new repair card, I did it and Not now. File a new repair card is Act's own work at rung 2 or by a human:
the new repair card takes the answer's note as its first line, the
pause names it, and the red main card closes. The green run that
ends the pause also ends the pause's card, with a comment naming the
run, unless the card's own merge made main green. When every failed job of the red
re-run lost its pod before a verdict, or of such a red whose re-run Forgejo refused, the
card is the human one to re-run it instead, and nothing reverts. So that
turn comes once main is green again; main is merged in,
and a head that moved runs its checks. With nothing new from main the
head's own checks are waited on and the red ones run again on an empty
commit (`RerunChecks`); red checks that pass there, on the same tree, are
flaky (`checks_flaky {commit, head, checks}`) and never a finding. A
green head goes to the approval again (dismissed stale approvals make it
a new card or the rule `auto`). A queue entry gets at most three such
turns; after them a head still red, or green there though its merge read
red again, leaves the queue, so the cards behind it merge, and waits
outside it for a human: the escalation names the red checks with their
log tails, or the merge's refusal. A reply puts it back at the queue's
end as a new entry with three turns afresh; a change request sends the
task to the agent, whose fix enters the queue anew. No model call is
made on the way. Every escalation comment lists, after its fenced
reason, the reason's links the sanitiser keeps (the public Forgejo host,
the policy's `link_hosts`, the project's environments), since a fence
renders none as a link. The approval
stage's green read after a cheap turn reads the head whose checks hold,
not the synced head whose checks just started, and so do the request's
case and the merge; no checked head outlives its pass. A pull request that changes a migration takes no cheap turn, since main may hold a newer one. A cheap turn happens only when the old head's checks passed: red checks that went to the card run again on the synced head, and its own checks decide the request.

A merge approval of a pull request the factory opened, of a class that keeps a human (`human`, `forbidden`), is the human's to decide: rung 2's one action on it is `rerun_checks` on red checks, once per head, since a re-run decides nothing, while a denial or a close would close the pull request and end its card with no person's word. So a red test that fails by timing runs again on the project agent's word, at autonomous and above (below, its re-run is a proposal the human presses). Whether a red test is the pull request's fault is the project agent's judgment, not code's: no job log names the failing test's file for every test runner a project's `check` may run.

The repair card's agent decides between a fix and a revert, and code does the
revert. Its tool `revert_card` ([Policy](policy.md)) names the merged card. The
factory tries `git revert` of its merge on main's head and, when it applies, stops
the session and puts the revert on the card's branch as its push, so the gates
judge it like any work. At a conflict the tool names the commit, and the agent
reverts it by hand. From then on, and once the pushed branch takes a card off main,
every further revert of the card is by hand too, since the tool would put a new
branch in the place of that work. A push is one commit
of the worker's, and its message keeps the lines `This reverts commit` that the
agent's commits leave standing (`worker.PushMessage`), the interim push's too. A
later session takes a revert back with `git revert` of that commit. Once the repair
card merges, `endReverted` reads the commits that it brought to main. Each line that
no other commit of them reverted again names a merge. The card of that merge came
off main:

- It ends `closed` with the reason `reverted by #N` and gets the revert's time. A
  card that ended `done` before stays `done` and gets the time.
- Its work is filed again as a card that starts from main's head, without the old
  branch, since git counts its commits as merged. In an open plan the new card
  takes the old one's key, and the plan waits for it. For a plan that ended it is a
  card of its own (`rework`) whose text names the plan. An alert's fix and the
  cards of the factory's own passes are not filed again: the alert or the pass
  does that.
- The cards that depend on it depend on the new card. One that has not started
  waits for it. One that started goes on hold with the new card as its release
  card ([Tasks](tasks.md)): its session goes on and gets a message, and its next
  session, its turn, its merge and the verdict on its red checks wait until the new
  card merged. `SyncWithMain`, the factory's own merge of main into a branch, leaves
  the branch of a held card as it is. The agent's `git merge origin/main`, which the
  hand-in asks for at a conflict and the worker's push records (`SyncMerge`), takes
  the main of the session's clone: nothing in the sandbox fetches a newer one. A
  clone from before the revert still holds the work, and a session with a later one
  stops for the hold (`HoldSession`). So main never takes the old lines out of the
  branch without the new ones. When no card does the work again, the hold has no
  release card and a human ends it. The hold's reason says that a release by hand
  takes the work out of the branch.
- A hold that ends, a human's or the factory's for another card, gives way to the
  factory's while work that the card builds on is off main still (`EndCardHold`,
  `offMain`). A human's release of the factory's own hold ends it.

While the pause stands, no work starts on the broken main. The repair card mends
main, so the pause does not hold it. It waits only while main's red runs run again
for the first move of a companion.

- The first session of a build card waits, also of one whose dependencies just
  ended. Its line reads `waits on main, which is red: card #N is on it`, or
  `the factory is on it` while no open card works on the red. A plan's revert
  pauses the queue too, and the line then names the plan. A card that worked
  before, a plan and the cards that no pause holds go on.
- A pull request whose every red check fails the same way on the commit that
  paused the queue gets no verdict and starts no session. After the pause the
  card merges main in, or runs the checks again when main did not move, and
  goes on with that head. A check that fails in another way goes to the
  agent at once.
- The proofs at main run once main is green (`proofs_wait {why}`).
- A plan starts its next stage once main is green.

The chain poller also reads the contexts that a project's chain requires, such
as the state of its deploy. A context that is red on a head whose runs are
green pauses no queue: main's checks passed. While a run of the head still runs,
it waits for the run's end, since a red run is main's own repair. It files one repair card per
repository, an agent's (source `chain-repair`) or, on a project without
agents, a human one, and a green head closes it and covers every merged card
the head carries. The factory's own repository files none, since a red roll
has cards of its own. A run that ended without success is red whatever Forgejo calls
it: a cancelled run on main's head fails the head at once, as a failed
run does. A run cancelled on a commit main has left is no red: Forgejo
cancels a workflow's unfinished run on main when a newer push arrives,
so the poller reads main's head after the run list, files no card and
runs nothing again for such a run, and its cards take the verdict of
the first later run, whose green covers them. A red head the platform took down — a run whose red jobs are
all cancelled, one runner pod's death naming a platform cause, as the CI
spawner records when a job's build machine is gone — runs those jobs
again once first, with no repair card and no red alert; the checks gate
does the same for a pull request's run, with no red verdict. Both also run
a job once more that failed while the cluster moved: the job ran at a time
between the merge of a part's move or of a roll and the end of its card, or
while the pause of a part's move held. The time in which a card's case about its
revert waits for a human lies outside, unless the card's pause stands. A job that failed outside
every such time is an ordinary red. A run whose red jobs were all cancelled
before a runner took them, while a pause held them back, never ran: Forgejo
cancels a job that waited for a day. It is no verdict. While the pause stands
the check waits, and once it ended the jobs run again, whatever their attempt.
Forgejo does not tell such a cancel from a human's, so a human's cancel of a
held job is undone too. A read that
fails on the way (a job log, a log that names no runner yet, a death
record, the moves of the cluster) holds the red head, or the verdict, for the next read, up to 10
minutes after the run's end; past them the run is judged on what was
read. A head
pending past the project's stall bound, a run that has not ended, files
one stall card. The bound counts from the last start or end of one of its jobs. It
is 30 minutes, and 60 for a project with a prod environment, whose job `promote`
may take 45. Job times that cannot be read file no card.
The card's answers are Look again and Dismiss. Nothing of a
pending head runs again, since Forgejo runs a run again only once it
ended. When the agent's repair card closes on that head with nothing
to change (its reason opens with "the check-in found nothing to
change"), the cause lies outside the repository, so no second repair
card follows: the human repair card asks, with the repair card's reason.
It holds the head as any human repair card does: no agent card until a head is
green or moves on, and a human's close dismisses the red at that commit.

`merge: {groups: one_at_a_time}` holds a plan's card out of the queue
while another plan is open on main. A plan is open from its first merged
card until its `plan_closed`; a reverted card does not count. The held
card is in gate `merge-queue` from then on, through its wait in the
queue once admitted (the drawer reads `merge queue, after the open
plan`). It records `queue_group_wait {project, plan, issue}` once per
hold, and it leaves the queue if it was in it, its `queue_left` naming
the open plan's issue. It asks again once the plan it waits for closes
or its revert ends (`queue_turn`), else after 5 minutes. A card whose
own plan is open on main is never held back, so plans already open
finish side by side. A direct card is not held back, nor is a revert.
`free`, the default, admits every card.


## Supervision

`internal/factoryd/session_supervise.go` watches every session's event stream.
Detectors, thresholds with their env overrides: stall (no events for
`no_progress` seconds, 300 by default, in the policy's `supervisor`
section; a tool call the harness reported running holds it until the call
is `open_call` seconds old, 900 by default (the worker's check at the
hand-in is such a call and ends after 840 s), so a test run that works in
silence does not stall and a hung tool still does; a model step is alive
while its stream delivers: the worker sends a sign of life at most every
5 s while the model's reasoning or text streams, which moves the stall
alone and is never recorded, so a step that streams for half an hour does
not stall and one whose stream delivers nothing for `no_progress` seconds
does; a tool call's arguments stream with no sign, so their start holds the
stall until the step's output limit would be written at 36 tokens a second,
under big's slowest measured rate of 41, plus 19 s for the call's start
(30 min 39 s for the loop's 65536 tokens); the trip names the open call and
what it measured, such as since when the step's stream delivered nothing; a
continue buys another `no_progress` of silence, and a stall the pod ends
itself while its check-in runs, a line it sent since the trip, turns the
check-in's answer into a continue), reading without writing
(`SUPERVISE_READING_WITHOUT_WRITING` tool calls and commands without a
file change, 24), same failure (the same command failing with the same
output signature `SUPERVISE_SAME_FAILURE` times, 3, each repeat after a
file change: an edit, or a changed diff checkpoint for edits made in the
shell; reruns with nothing changed and silent commands do not count; the
signature is the command, its exit code and its output tail with
timestamps, hex addresses, durations, temp paths, line and column
numbers and pids stripped; a pass ends the run unless the command masks
its exit status with `;`, `|`, `||` or `$?`, so `cmd; echo $?` does not
hide a failure), same call (the same tool with the same arguments
`limits.same_call` times in a session, 4, pinned; the repetition gets its
nudges first), flip-flop (a file returns
to an earlier content hash), churn (`SUPERVISE_CHURN` file changes since
the diff against the base last grew, with no command newly passing, 15),
and no write: an agent event, a tool call, command or
model call, arriving `no_write` seconds after the last write (a write,
edit or patch tool call, or a checkpoint whose diff changed: a file
written through the shell) or the session's start (the policy's
`supervisor` section, read at each session start, 300 by default); a
tick or the worker's checkpoint never trips it, silence is the stall's.
No detector measures a card's size while it runs. The card's line bound,
the direct track's `tracks.direct.line_bound` plus the lines of its
opened proofs, is a planning figure: the track step and the planner cut
by it, and the session's brief states it in its facts line: "This card's
line bound: at most N changed lines, added plus deleted, tests
included, lock files left out." The size
of a card's change is measured once, at the merge gate, on the final
diff, its lock files left out (`policy.LockFile`: `go.sum`,
`package-lock.json`, `pnpm-lock.yaml` and the other package managers'
lock files, whose paths still count for the risk class): the merge gate's
`gate_head` reading records the final lines against the bound. No size asks a human.
The check-in trips at every `check_in` of the task's agent
time (`policy.Time`), counted from the task's start, so it continues
across sessions; a planner session's count starts with the session.
Its detail is "scheduled check-in, no detector
tripped", and none comes in a session's first 10 minutes. A check-in
that falls due while a step is in flight, a model step or a tool call
within its bound, waits for the step's end, so it never judges a record
that does not show the step's outcome yet; a step past its bound trips
the stall first. It waits out the turn's end the same way: the last
model step finished on "stop", so the agent's turn has ended and
guidance sent then has no agent to take, and the check-in stays due
until the next model step starts; a session that hangs there still
trips the stall first. The scheduled check-in asks one question: is this
session still working toward its card's goal? It answers `continue`,
with or without `guidance`, freely. Any other decision names the failure
in `failure`, one of `off_goal`, `wrong_premise`, `goal_met` and
`needs_human`, the failures no detector measures (code measures writes,
pushes, repeats, silence and spend), and the lines of the
session's record that show it in `steps`, by the numbers
`transcript_read` shows. Code reads each line at the call and refuses
a stop without them, "a scheduled check-in stops a session only on a
failure it names: answer continue, or name the failure in `failure` and
the lines of this session's record that show it in `steps`", and a line
the record lacks. A scheduled check-in that gives no answer, at its call
or time cap or after an unreadable repair, continues: its record names
the cap or the unreadable answer, and no case opens. A check-in at a
session's start that gives no answer hands over with no note, as a refused one does: the session runs on the findings as the
gates raised them, its record names the cap or the unreadable answer, and
no case opens. The check-in's
record keeps a stop's failure and steps. The wall
clock, the cheap cap (a start-rung session's first attempt climbs in
place when it has not pushed after 8 minutes, the time its commands of
the project's check classes and the worker's check at the hand-in ran,
ended or still running, left out; it waits out the turn's end as the
check-in does, until the next model step starts, where the worker's
check and push run, and a session that hangs there trips the stall
first; a session reattached after a restart runs on the model its
task's row names (`tasks.model_alias`), so a climb in place the stopped
factoryd made arms the cap no second time and records no second
`model_switched`), the
end on a cut (`ended_on_cut`), a
loop (three nudges) and the agent's own asks decide in code. A coding
session that ends on a model call cut at its output limit, whatever tool
calls came before (the worker sent it on after the cut, see the worker
in [binaries](binaries.md)), has measured that its model with its prompt
ends the work there: on the start rung the next session runs on the
stronger rung from the branch, with `model_switched` naming the trip and
the reason "the session ended on a model call cut at its output limit of
N tokens; C of its M model calls were cut there"; on the stronger rung
the card asks with that reason. A session whose last call was not cut
ends as any other. Every other trip asks the check-in, the class's
`checkin_model` (purpose `checkin`) with read tools on the live
workspace. It reads the trip, the guidance already delivered, the gates
and the transcript's tail, and answers `continue` (the detector resets;
with `guidance`, the guidance goes into the running session through the
nudge's path), `handover` (the session stops, and its note opens the
next brief), `replan` on a card that can be cut, `close`, or `hand_up`.
The check-in is offered `close` only when code measures that the session
changed no file: the run takes the close, the card is outside a plan, the
session started from the card's base, and its stop pushed no work. A
`close` stops the session, and the card ends `closed` with the reason
"the check-in found nothing to change: <reason>". Code refuses an answer
that lacks what its decision needs: a `handover` its note, a `replan` or
a `close` its `reason`, a `hand_up` its `reason_kind` and its `reason`. The face of a hand-up shows the kind's own why line, and the
reason whole in the story, under the check's name. The kind
`change_needs_human_approval` means that the change
touches a path of a risk class the policy reserves for a human, and code
checks it at the call: the card's change, read from the clone against
main, must touch such a path, else the kind is refused and the other
kinds are named. The kind `outside_repository` means that a red check
failed for a cause outside the repository: the runner, the cluster or a
service the job reaches. No human is asked first: rung 0 runs the head's
red checks again (`rerun_checks`, its red jobs on the same head), once
per head. The same stop on the same head after that re-run is the
human's: rung 2 is offered no action, and its ask carries the check-in's
reason and the checks' findings, which name the failed job and its second
attempt. With no red check on the head the kind takes no re-run, and the
case climbs as any check-in's hand-up does. `access_factory_lacks` is
the human's at once, and `goal_conflict` below full auto; at full auto
the project agent decides a goal conflict like any other hand-up. A case rung 2 may take no
action on offers it none: its statement says why, its climb lists no
action, and an answer is refused with the same words. A refused or unreadable answer gets one repair round,
then a human, except at a scheduled check-in, which continues, and at a
session's start, where the session runs unjudged. On the card whose pull request is the plan's criteria-gate
trigger, code puts that fact before a replan's reason, so the planner
reads it from code: "The card's pull request #N is the plan's
criteria-gate trigger: its merge press runs the plan's criteria gate on
its head." At a gate's return the check-in gives no verdict on a finding: the
model review rules on each of its own findings, and the check-in gives it
evidence. The statement lists each finding, and the open findings of the
model review stand with their id in brackets before them. The check-in may
refute such a finding in `refutations`, each item a `finding` (its id),
one to three `evidence` items and a `why` of one or two sentences on how
the evidence shows the finding wrong. A refutation of an id that is no
open review finding of the card is refused, and so is evidence that code
cannot read. Each evidence is of one `kind`, which code reads at the call
and keeps as it read it. `line` is
a line of a file at a ref (`path`, `line`, `ref`), read in the pod's
clone and cut at the output cap, from a file of at most 1 MiB. `absent`
is a path the ref lacks (`path`, `ref`). `text_absent` is a text that no
line holds as a whole word (`text`, `ref`, and `path` for one file), as
the `grep` tool searches. `record` is a line of the session's record by
its number (`record`), as `transcript_read` numbers the lines: a
command's line is kept with its command, its exit and the last 600 bytes
of its output, any other line as its text; or by a text (`text`), the
first line where a tool's result, a command's output or another fact
factoryd recorded holds it, never the model's own words (a model call's
text and reasoning, a call's arguments, a command's line), kept as the
line's number, what put the text there, the field and the text with 200
bytes on each side, so the review reads the text and where it came from.
`step` is a step of the card
by its number (`step`), as `card_step` shows it. `check` is a check's
result at the head by its name (`check`), as a failed check's finding
quotes it. A refused answer names the fault and the kinds of evidence and
gets one repair round, and an answer that still fails ends the check-in
as unreadable: the session runs on the findings as the gates raised them.
Each refutation that is read lands on the card's timeline as a
`finding_answer` step by the check-in, which the next review judges with
the answers of the session and rung 1; the finding stays open until the
review drops it. The gate's return offers the check-in `handover` and
`hand_up`: no decision drops findings. Rung 1's refutations take the same
evidence, read in its checkout of the head and main, and the same record,
step and check, and land the same way. The project agent's `answer` on
a case (`case_id`) takes `refutations` of the same shape, and so does a
human's answer through Act: Act reads their evidence on rung 1's tools,
refuses an answer it cannot read, and stores each as a `finding_answer`
step by the answer's author; refutations with no `case_id` are refused.
A message the worker cannot take
(501, network) stops the session with the guidance as a finding
(`redirect`). A delivered message starts every progress detector afresh
(the diff's baseline and the nudges stay). The stuck rule: after a
delivered message, the next detector trip with no file
written since, or a flip_flop or churn trip, is stuck, with the finding
`stuck after the supervisor's message: <kind>: <detail>` and a line in
the statement. A handover on it is `retry_stronger` with the note: the
session climbs in place when it can, else the next session starts on the
stronger rung (the same model at the top) from the note. A check-in that
cannot answer (a refused call, no model) gives `retry_stronger` on a
stuck trip and `continue` on any other. The stall, the clock and
`spend_no_push` are never stuck.
The statement of a coding session's check-in, at the session's start or
while it runs, carries the pace line: "Pace of the card: X EUR spent, Y
left; A minutes of agent time spent, B left; session I of J." Neither
figure left goes below 0. A report or plan
session's statement carries no pace line. A conversation gets
`limits.checkin_calls` (20) calls, the last without tools, and
`limits.checkin_time` (90 s a call when absent, 30m at 20 calls, at most
30m, and never past the session's end). The answer's reserve holds the
answer call and its one repair, each up to twice the longest call so
far and at least 90 s. The answer is asked once an evidence call twice
as long as the longest so far would leave less than that reserve for
such a call, and an evidence call is cut where it would run past a fifth
of the time left when it starts, or past the reserve of the longest call
so far when that is longer, and the answer is asked next. Each call streams at the output limit
that fits a third of `limits.checkin_time` at 36 tokens a second after
19 s for its start, at most 16384 tokens (`factoryd.CallTokens`; 6516 at
10m), at the model's own reasoning depth; an evidence call that spends
it fails nothing: the answer is asked next, the model told it used its
whole output limit. A call its own timeout cuts (that limit at 36 tokens
a second and 19 s for its start, 200 s at 10m) after its stream carried
reasoning or words counts as cut there,
and an answer call cut either way gets its one repair. A call that
streamed nothing in that time is a provider that does not answer and
ends the check-in refused, as a refusal does. Every call after a cut
asks `reasoning_effort` low: on big, thinking counts toward the limit. The calls book on
the project's chat task, each ledger row naming the card in `card`, so
the card's read and its plan's account count them. Past either cap, the check-in has
failed, which is the factory's own failure, not the card's work: a
scheduled check-in continues, one at a session's start lets the session
run unjudged and asks no one (only a check-in whose every call the
provider refused raises the card's notice), any other opens
a checkin_failed case, which a reply answers with a new attempt while a
session fits the card; with a budget that no longer funds a session, at
its session cap, or with less agent time left than a session needs, the
reply asks that stop, which a fund or an extend answers. The time a
check-in takes at a session's start is no agent time of the card, and the session's deadline moves out by it.
A session's activity window also holds 5 sessions' worth of headroom past
the card's agent time left (change id `room-window`). A raise of the card's
agent time while the session runs moves the session's deadline and its
supervisor's wall-clock cap out by the raise, never past the window's end.
The live row keeps the moved deadline and the time and money the session
took, so a session reattached after a restart keeps them, and takes a raise
or a fund made while factoryd was away. A wrap-up warning already sent comes again once the
session passes its share of the new time or budget. The agent hears what
it got: "factoryd: the card got 24 more minutes of agent time and 1.50 EUR.
Go on with the work in this session." Where the window cuts the raise, the
line also names the session's share: "this session may use 70 of the
minutes". The money reaches the session at its next call, and the time
past the headroom reaches the next session. With no bound of its own in
the policy, a session's or a planner's gate watch trips a minute past its
window's end less the grace, so a lengthened session raises no gate_bound
alert.
A stop that rung 0 cannot resolve opens a case, and rung 1 judges it: the
check-in's model (`checkin_model`, purpose `checkin`) runs on the case, not
in a session, with read tools only: `transcript_search` and `transcript_read`
over the card's newest session record, `card_facts`, `card_step`, `gates`,
`read_file` at the case's head (at main's head commit when it has none),
`grep` at the head and at main, each under a first line that names the
commit it read, and `cluster_facts` (what the cluster did to a session of
the card, the newest by default, a running one read live from its pod, or
the platform's incidents of a window). The monitor opens a flag's case on
the head of the card's branch, which its pull request shows before any
gate judged it. A card with no branch past its base gets the head the
gates judged last. It
has no `run`. Code builds its statement from the card's
digest, facts, plan and earlier steps; it gets `limits.checkin_calls` calls
and `limits.checkin_time`, its calls book on the project's chat task under
the case and the card, and it
answers through one forced tool call: one of the actions the action table
offers rung 1, with a refutation of any open review finding the evidence shows wrong, or `hand_up`
with the action it recommends. While the checks on the head of the card's
open pull request run, or could not be read, the table refuses rung 1 and
rung 2 a `replan` of the card, since the replan closes the pull request
before the checks judge its work. The refusal names the head and the pull
request, and names `rerun_checks` for checks that settle red on a test
outside the diff. A human's replan, and a replan of a failed dependency's
work, go through. A valid answer resolves the case through
the one answer path, within the card's draw bound; a draw past the bound, a
hand-up, two unreadable answers and a rung that does not answer within
`waits.rung_answer` (35m by default) hand the case to the human, who sees
the recommendation. A factoryd that stops (a deploy, a crash) cuts the
conversations rung 1 runs: the next factoryd, once it holds the work lock,
runs each again on its own step, which counts once in the card's
`escalation.rung1_runs`, and its bound stays the step's; a step already
past its bound runs no more, and the expiry hands it up. A factoryd that
shuts down ends its requests, its chat turns and its rung 1 conversations
before it hands on the work lock,
so a cut conversation writes nothing beside the one the next factoryd runs. A wake turn of
rung 2 that a stop cut wakes again at the next factoryd's first pass,
since the wake's mark and cursor land only when its turn ends. Each
`case_climbed` row names the actions rung 2 has on offer then
(`offers`); the row of a case its ask's choices answer, a plan's question
or confirmation or a human card's ask, holds no `offers`, as `answer` on
those choices decides it and no action does. A human card's ask takes a
choice by its value in `answer`'s `choice` and a note in its `text`, which
stands after the choice's label on the case and on the card's issue. A text
that names a choice among other words takes none. The refusal of anything
else names that call, with the choices rung 2 may take, and `hand_up` for
the choices a human alone takes. `rungTwoChoiceRefusal` is the one place that
sorts them, for the tool, the wake and the refusal: a human alone merges or
closes the factory's own pull request or ends its card, says that work the
factory does not check is done, ends a plan's work card or returns it to its
planner (`hand_back`), and takes merged work off main. The refusal names
`hand_up` in a case's wake, and `ask` with the choice bound to its press in
any other turn. While rung 2's step stays in progress on an open case, the retake pass reads
the case's facts once a minute, and when an action is on offer that no
row of the step offered (the checks of the head settled, a hold ended),
it writes another row, which wakes rung 2 on the case again: a wake that
could not decide the case yet is not its last before the due, and each
action wakes it once. A batch that holds two rows of one case wakes it
once. A card gets
one judgment at a time: while rung 1 or rung 2 works on one of its cases,
the start of either on another case of the card is refused in the same
write that would start it; the rung 2 turn on one question of a plan
revision answers every open question of that revision, the ones that
wait at rung 0 too. A note that rung 2 leaves on a case is no work
and holds nothing. A monitor flag's case then ends withdrawn, the
flag riding on the case at work, whose judge reads it on the card's
digest; any other case waits at rung 0, a step naming the case it waits
on, and climbs again at its wake a minute later once that rung's step has
ended. A human card, a merge approval and a stop only a human
decides skip rung 1, and with `escalation.judgment: autonomous_and_above` it
runs at autonomous and full auto only. When a session starts from a case, its
note leads with the findings the rung kept, the first as its one job, and
ends with the red checks' failed tests; a session after the first reads the
card's digest after its handover note.
Nothing the check-in answers changes a cap or a budget. A stopping session's pod is deleted with a 60 s grace period (a log stream
that breaks meanwhile, or at any time while the pod runs, is reopened
and the lines already read are skipped): the worker ends the agent,
commits and pushes its work in progress through the same clean push
path, with the push token factoryd answers its request with during the
grace period, and the next session starts from it. Escalation moves the task to
`waiting-human`, comments the reason and the digest summary on the
issue, and waits: a newer non-bot issue comment starts one more attempt,
closing the issue fails the task. The workflow keeps every answer of the
task, and every later session gets all
of them, newest first (the comments answering one escalation in the
order they were written), as `SessionInput.Answers` (worker env
`ANSWERS`), each as `<author>, to "<the escalation's first line>":
<answer>`. A trusted issue comment that answers no escalation, one
written while a session ran or before the escalation that stands, is no
answer to that escalation and still reaches the next session, as
`<author>, on the card: <comment>`: the workflow takes the comments
signalled so far before each session starts (change id
`comments-to-session`), and a wait that meets a comment older than its
escalation carries it (the timeline's `signal` step says `carried`)
(each text cut to 4000 bytes; the issue keeps it whole, and
the console refuses a longer answer, naming the bound and its length).
Every worker env value that grows with its input (`FINDINGS`,
`ANSWERS`, `POSTER_INFO`, `DIRECTORIES`, `REPORT_GUIDE`) stays within
the 128 KiB Linux allows one environment string: a list leaves out its
oldest whole entries first, a text is cut, and `LEFT_OUT` carries
factoryd's note on each, which the brief says in factoryd's own words
ahead of its sections, outside every quoted block. The card's brief
(`CardBrief.AgentText`) reaches the worker from the gateway's
`GET /worker/brief` and is cut at the same 128 KiB, with its note.
Before its run the worker stores the session's whole first message, the
card's brief with the session's own parts around it, through the
gateway's `POST /worker/session-brief` on the session's own token, as the
session's number among the card's sessions (`Store.SessionBriefs`). The
first text of a session stays. A second, different text of the session
gets 409 from factoryd, which the gateway passes on as 409, and the
worker starts: a restarted pod finds its session's text stored already.
Every other text the gateway cannot keep fails the start at step `brief`,
transient. On `GET /worker/brief` and `POST /worker/session-brief` the
gateway passes on a refusal of factoryd at its 4xx status, except a 401
to the gateway's own token, and answers 502 for every other failure.
Escalate records its
comment as an `escalation` intake event, and `Reconcile` rebuilds the
answers from the intake events (every trusted issue comment newer than an
escalation's comment, tagged with its question, and every other trusted
issue comment as a comment on the card), so a run the
heal pass starts keeps them too. The opencode prompt puts the answers
ahead of the objective as settled
answers the agent must not escalate again; the `session_start` timeline
step records them. The
answer buys room for one more session's worth: the start and the agent
time the card lacks for it at its own average session, in whole minutes,
and no money. The average is the card's agent time over its sessions;
before the first session it is a quarter of its agent time, and it
is never under the 5 minutes a session needs to start.
Both grants are recorded on the task row. Every
decision is a `supervisor` event in the session record, a timeline step
and an issue comment.

A gate's bound measures its run, from the moment its runner pod starts.
While a runner pod (reproduction, criteria, proofs) waits for a node or
for its start, `GateWatch`'s clock for that run is stopped: the run's
start moves out by the time held, and the trip is armed again for what is
left of the bound. A wait for a node is no run: the card, which stays in
review, shows the same line as a session's wait ("waits for a node:" and
the resource no node has free and what holds the nodes, or the place in the line), it owns no wait
of the digest, and no model is asked. A pod that cannot start has its own
bound (10 minutes to start). A gate whose pod runs past the bound trips as
below.

The wait for a node runs outside the gate's activity too, so the
activity's own timeout (50 minutes for the reproduction, the criteria gate
and the proofs at main) counts none of it (change id `gate-room`). The
gate keeps one place in line, the time of its first run, across all its
runs. Its activity claims the room the wait step held as it starts, so the
step's hold does not run out while the sandbox is set up. Its runner pods
take room at once or not at all: the first under the step's promise while
that counts, else from the gate's place in line; a later pod of the same
activity first deletes the pod before it and waits until the cluster no
longer holds it, since the node read counts a pod until it has ended,
then takes room ahead of the whole line, since the gate's turn came. A
pod before it still there two minutes after its deletion, its minute of
grace and one more, ends the activity room lost, naming that pod. A
pod's promise ends once the pod runs, as the node read holds it then. A pod
that finds no room ends the activity before its run, its room lost
("waits for a node:" and the shortfall), and so does a pod the scheduler
refuses room on its node. The workflow then waits for a runner pod's room
in `AwaitRoom`, which has no bound and stands in line from the gate's
place, the card in review with the wait on its row as above, holds the
room it took for two minutes and runs the gate again. Each `AwaitRoom`
of a gate ends with a `gate_room` timeline step whose `wait_s` is the
seconds it waited. The criteria gate's `gate_criteria` record, when it ran
proofs, names the seconds of its sandbox's setup (`sandbox_s`), of its pod's
creation to its start (`pod_start_s`: scheduling and image pull) and of
the proofs' run from the pod's start to the read of its results
(`proofs_s`: checkout, build and tests), and the card's digest line shows
the last two. A pod no node could
ever hold leaves the line at once and goes Pending, so it ends at its
start's bound as a pod that cannot start. The proofs at main run as such a
gate, racing the terminal signals, on a card that keeps running. The model
review's test runs of its claims wait for room inside their activity,
whose bound is six hours: a room lost there would run the review's model
calls again. A run from before the change waits inside the activity.

A long gate past its bound goes to the gate supervisor (change id
`gate-supervisor`). `GateWatch` writes the `gate_bound`
alert and, for RunSession, WaitChecks, GateReproduction, ModelReview and
Merge, signals `gate_bound` to the task's workflow with the activity, its
run's id, the attempt, the alert and the bound. The short gates (policy,
migration, approval request) keep the alert as their record: their
2-minute attempt ends before a supervisor answer could arrive. The
workflow takes the signal while that activity runs and calls
`SuperviseGate` once per trip. factoryd runs one replica, so the attempt
that tripped runs in this process or has ended; one that ended (or a
later attempt of the same run) costs no call, and its alert is `noise`.
factoryd assembles a read-only bundle, the model gets no tools: the
task's objective and timeline tail, the activity's input (8 KiB), bound
and elapsed time, the run's last failure (Temporal's pending activity
info), and per activity the check statuses of the commit with the CI
runner queue (`WaitChecks`), the sandbox pod's phase, conditions,
container states and last 100 log lines (`RunSession`,
`GateReproduction`), the pull request's state and mergeability (`Merge`)
or the review model and its last `model_review` step (`ModelReview`). Every string of the bundle goes
through `internal/redact` with the task's git tokens, the factory's one
scrubber (the gateway's audit records and the worker's git errors use it
too); its 32-character rule takes a run that holds a digit, a `+` or an
`=` and is no commit id, sha256 digest or lowercase path.
The reads have a minute. The `supervisor_model` answers through the gateway
on the task's account (purpose
`gate-supervisor`): `wait` (the attempt's bound is extended once by its
own length, and at least half a bound after the answer; not offered for
a session, whose start-to-close ends first, nor, from change id
`checks-wait` on, for the checks wait, whose poll ends a minute after the
first trip's supervisor budget, so a second wait could not run), `retry` (the attempt is
stopped with the retryable error `gate_supervisor_retry`, so the
activity's retry policy runs it again; not offered on its last allowed
attempt), `cancel` (the workflow cancels the activity and fails the task
with the diagnosis) or `escalate` (the workflow cancels it and escalates
like a session's check-in, the diagnosis and the recommendation in the
reason; the human's wait is no agent time). A human's answer to a
session's escalation buys the next session; to a gate's, it runs the
gate again with the same arguments (a merge keeps its approval), and a
change request sent meanwhile goes back to the agent. One `wait` and one
`retry` per run; a disallowed or malformed answer, a refused or failed
call escalates. The stop's case keeps the recommendation and the answer
it names as typed facts: the face suggests that answer where it holds
it, with the recommendation as its grounds. The action, the diagnosis and the recommendation go on
the alert (`detail`, verdict `noise` for `wait`, `real` otherwise,
`resolved_by` `supervisor`) and on the timeline (`gate_supervisor`). The
call runs beside the gate:
a gate that ends first wins, the workflow goes on with its result, and
the late answer is recorded on the alert with the note "gate ended
before the answer" and acts on nothing. A workflow started before the
change leaves the signal unread.

The worker reports what the detectors read: commands with exit code and
output tail, tool calls with arguments and their canonical hash, file
changes with the content hash, and a checkpoint with the diff against
the base (`--shortstat` numbers and the capped patch) and the agent's
HEAD commit, every 15 s when either changed. It measures the diff in
fresh repos of its own that borrow the base objects, never in the agent's
repo: hooks and fsmonitor off, no external diff or textconv, no system or
global config, no token in the environment.

Between a session's own pushes, factoryd pushes its work in progress to
the task branch as an interim push. It asks the worker's `POST /wip` for
a bundle of the work tree, checks it, and pushes its own commit of that
tree on the session's start with the bot's credential. No token enters
the pod. The commit's message carries `[skip ci]`, so Forgejo Actions
starts no run for it, on a push or on an open pull request. No gate
judges an interim commit. Four moments start one. A checkpoint names the
agent's HEAD only while it is a commit to keep: on the session's branch,
past the start and descending from it, with no rebase or merge under way.
A checkout of main names none. A checkpoint whose HEAD differs from the
HEAD the last interim push took starts one, so an agent's commit is on
the branch within about a minute. These come at most once a minute and
never after the end push began. The worker holds back their asks once
the agent's run is over. They never wait for the push slot all sessions
share: a busy slot is tried again after the minute. Their landing holds
the slot for at most 30 s. A failed ask is asked again at most three
times. Each check-in pushes before its conversation. A stop whose end
push did not land takes the work the same way. Both wait up to 10 s for a commit's
ask the pod is answering, then take the work themselves. A session's end
waits for its commit push, so none lands after the session returned.
Every interim push leases the branch at the head the session last pushed,
else at its start, so it never replaces a push it did not make. A push of
the tree the branch already holds pushes nothing. A factoryd that
reattaches to a running session takes the start from the pod's own
`REPO_SHA`. It takes the last push from the branch when the head is an
interim commit on that start. A landed push records `wip_pushed`, a
failed or refused one `wip_push_failed`, and the session goes on. The
next session starts from the pushed head.

Changing `TaskWorkflow`: a running workflow can wait days for its
reviewer and replays on the new code, so every change to the commands it
issues is gated with `workflow.GetVersion` (see the version constants in
`internal/taskflow/workflow.go`), and `TestLiveHistoriesReplayUnchanged`
replays histories recorded on the cluster (`internal/factoryd/workflow/testdata/live`).
`GET /tasks/{id}/timeline` serves `sessions/<id>/timeline.jsonl`.

The events (`internal/factoryd/events.go`) are timeline lines of step
`event` on the task they concern: `card_created` (intake's new row,
`FileAgentTask`'s card, a plan's cards) with `track`, `by` and
`budget_eur`, the budget the card was filed with,
`task_ended` with `state` (`Finish`, the heal pass's failure of a
malformed task, a closed human-lane issue),
`pull_request_merged` with `pr` and `by` (`Merge` for factory-merge's
merges, intake for a human's merge in Forgejo) and `all_children_done`
with `cards` on the plan task when the last of its cards turns done,
which also comments on the plan's issue.

The dependency wait (`internal/taskflow/intake.go`):
a card of a process with the `dependencies` block waits in the queue,
holding no work slot, while a card it depends on (`task_deps`, which the
plan's filing fills) is open: the admission starts it once every one is
merged or done, or one ended closed. A merged card's work is in main, so no
card waits for its chain; a red main holds the start (above). Its workflow asks again before its first
session. None open: it starts. One ended `failed` or `closed`: the card
waits for a human (`dependency #3 (links-api) ended failed: close this
card, or answer to start it anyway`); an answer starts it with that
line as a finding and is kept on the timeline (`dependencies_started`,
so a later run does not ask again), a close ends it `closed`, as does a
close Reconcile finds before the card started. One ended `closed` that a
replan of its plan stopped (a stop of the plan's pending replan step, or
the card it cut) asks no one while that replan runs, for the card that
may carry its work on is not filed yet: the card waits on, and its line
reads `waits for the revision of plan #1 that replaces #60`, with `, and
plan #1 waits on a human's answer to its ask` while the plan waits on a
human, whose answer on the plan's ask is the one asked. A replan that
ends without a revision, and a plan that fails or closes, end that wait
as any closed dependency does. Once the
revision files, the stopped card's `replanned` step names the card that
carries its work on (`into`: the revision's card whose `from` names it),
and the wait moves to that card: the new edge, the issue's dependencies
and a `dependency_set` row, then the old edge goes, so a move that stopped
part way runs again whole, with one row (`in_place_of`, `reason`) that the card's steps show
(`depends on #66 in place of #60: revision 19 of plan #1 carries its work
on`); the plan's `replanned` step signals `dep_ended` to every card that
waits on a card it stopped. A revision that carries the work on in no
card ends the wait, and the question says so (`dependency #60
(release-e2e-binary) ended closed, stopped for the replan of plan #1,
whose revision 19 carries its work on in no card: close this card, or
answer to start it anyway`). An answer that sets or removes a dependency
(Make it wait for a card, Stop waiting for a card) puts the card back in
the wait on its edges as the answer left them. Else it enters `waiting-deps`
in gate `dependencies` (the board reads `waiting on #3, #5`) and waits
for the signal `dep_ended`, which the merge and the end of a card send to every card
waiting on it, or 10 minutes, then asks again. The heal pass starts
every waiting card's workflow and signals `dep_ended` to each whose wait
would end. A card a human holds stays in the wait whatever its
dependencies, none of them asked, until the hold ends; a human's release
signals `dep_ended` to it.

The planner (`internal/taskflow/plan.go`): a card on
the plan track runs report-mode sessions of its class (the `planner`) on the
stronger rung with the plan guide: the issue is the spec, and each step
answers through its own tool. A revert files its cards in one call
(`file_revert`). Every other step works on a draft that factoryd keeps
in `plan_drafts` and `plan_draft_items`: `put_spec` stores the spec's
fields, the summary and `order_why`, `put_stage` one stage by id (its
title, summary and the stages it builds on, and with `position` its
place in the build order), `put_criterion` one criterion by id,
`put_card` one card's row by key (every field of the card but its
brief; the fields given replace the stored ones, the others stay),
`write_brief` one card's whole brief and `edit_brief` one passage of a
stored brief (`old` matches the brief exactly, once; a refusal says
whether it matched twice, only with other spaces or nowhere), each with
the findings of the checks that read it alone: the spec's outcome and
the rules it switches off, a criterion's fields of its kind, its suite,
its test's name and its promise, a stage's title (at most 70
characters) and summary (at most 600), a row's own fields with its
title, why line, summary and section (a row with no `rung` is a finding
that names both: `cheap` starts the card on small, `frontier` on big),
and a brief's text. `plan_read`
gives the spec with its summary, one stage or criterion or every one, or
one card's row and its brief; `plan_drop` (with a one-line reason) takes
one stage, criterion or card out, a card with its brief, of the kinds
the step puts; and `plan_list` shows the draft's rows, each criterion's
verdict where one stands (met, not met or waived, at the stage of the
integration card that holds it), each card's brief missing,
stored or stored with findings, the plan's extra promises (hold-outs)
with their states and claims, and what the hand-in would refuse, its
checks run on the draft without storing anything. The extra promises
are the human's and read-only: `plan_list` of `extra_promises` lists
them, each as `holdout <idx>` and never by its own id, which may name
its test, and `plan_read` of `extra_promise` shows one with its claim,
its inputs, what it expects and a drop's reason; no draft tool changes
one, and their tests stay blind. A card whose row is
stored and whose brief is not is a draft the hand-in refuses by key.
`put_criterion` refuses, storing nothing, an id a stored revision holds
with another definition (a changed criterion goes under a new id that
names the old one in `replaces`, and the put takes the old one out of
the draft), a `replaces` that names no criterion of the newest revision,
and a criterion past the stage's bound: the stage the run cuts adds or
replaces at most `max_criteria` criteria (10 for a process that names
none), counting the criteria stamped with it and the new ones, and
`put_card` refuses a new card past the `max_cards` cards of that stage.
At full auto, read at the call, `put_criterion` also refuses, storing
nothing, a call that sets the kind `human`, for a new criterion or one
that holds that kind already. No human checks a criterion there. The
refusal asks for what a test in the sandbox can show, under another
kind, and to leave out what only a browser, a device or an
outside service could show. At the replan it names `file_replan`'s
`not_done` as the place to say so. A put that sets no kind leaves a
human criterion the draft holds as it is, so the human criteria of a
revision filed below full auto stay. At full auto the guide of the
criteria step and of the replan says who checks a claim no test in the
sandbox can check. Below full auto: "A claim no test in the sandbox can check
is a human criterion." At full auto: "This project runs at full auto: no
human checks a criterion. A claim no test in the sandbox can check is no
criterion of this plan."
`put_card` refuses acceptance items on an integration card: factoryd
writes them at the hand-in, one per criterion the stage brought in, its
text the criterion's names, and a started integration card whose items
would change is a finding that names `plan_drop` and a new integration
card. A draft goes back to the newest revision item by item with no
field typed again: a put of an id or a key the draft no longer holds
starts from the item as that revision holds it, a criterion put back so
takes back the draft's replacement of it, and a card put back so comes
with its filed brief. `plan_read` shows the filed item, the spec and a
stage included, beside the draft's while they differ, and a drop names
the put that undoes it. A hand-in of a draft that is the newest
revision again stores no revision: its answer is the newest, whose
filing keeps the plan's cards and ends the replan, and the plan's issue
tells the human every card was kept. `file_spec` hands the spec in with the
questions, and refuses a draft without a spec, a spec that names no
`rules_off`, the findings the spec and the stages were stored with, and
the stages' set rules below; `file_criteria`
refuses a draft without criteria, criteria where the shape has no
integration card and the findings each criterion was stored with. A
passed hand-in of a step before the last names the step in
`plan_drafts.handed`, and the run goes on at the next step; a session
cut short loses only the call in flight. A plan that ends done or closed
takes its draft with it; a failed plan keeps it for its reopen. A passed hand-in (`file_spec`,
`file_criteria`, `file_cards`, `file_replan`, `file_revert`) is the
session's answer, as are a screening's stored verdict and a prover's
accepted filing: factoryd ends the session at once, before the tool's
answer reaches the model (the worker's `POST /end`), so the model makes
no closing call, and the session's summary is factoryd's line of what
was stored. A put, a read, a list or a drop leaves the session running.
`file_cards` hands the
stored cards in with the questions: the hand-in judges the stage's
cards as a whole (`min_cards` to `max_cards` cards, the foundation and
the integration cards, the dependencies, the citations), and it raises
every finding the filing of the revision would raise, on the whole
plan, so an item a replan's draft copied untouched meets the rules in
force too; a refusal names each card by key and keeps the draft. A row's text or a
brief that the door refuses on its third try stores unchecked, the row
and the brief each counting their own tries; a put or a brief that
changes nothing stores nothing and counts no try. The hand-in reads the
draft and stores the revision under the draft's row, so a put beside it
lands first and is judged with it, or comes after and is refused: the
plan is handed in, and a change to it is a replan. A run on a stored
revision (a replan, a revert) starts its draft as a copy of the newest
revision's spec, stages, criteria and cards (`plan_drafts.base` names
it), and a draft that
copied the newest is continued, so a session cut short loses nothing.
Only a run's start makes that copy: a draft tool called on a revision no
run started a draft for, as after its hand-in, is refused as handed in
and starts none. The
copy leaves out each card that ended closed or failed or was taken off
main: a row of the record whose key is spent. Each card row shows its
state: `done` (merged and on main, its entry stays; only the merged
integration card may be dropped, which a revision that adds cards
needs), `in work` (started: its entry stays as the revision it started
against has it, and a drop stops it at the hand-in), `drafted`, or, for
a card that ended after the copy, how it ended. A
card leaves the plan only by `plan_drop` with its reason, never by
omission, and `plan_drop` refuses a card a human holds. It refuses the drop
of a card in work unless the call sets `stops_running`: the refusal names the
card, the revision it started against and the two ways on, to leave the card
under its key or to stop it on purpose. A card that merges after its drop
stays in the plan: the hand-in and the filing refuse a revision without it,
and `put_card` with its key alone puts it back. A card whose take-off was
never filed stays too. The filed entry of a merged card or one in work passed the
door at its filing, so it stores with no finding (`fixedEntry`). Only the integration card may
leave merged. A card whose work came back to the planner during the replan shows
its note in `plan_read` once it is dropped, but none that the replan or a
revision's drop stopped. `put_card`
refuses, storing nothing, a change of a done or in-work card (and so do
`write_brief` and `edit_brief` for its brief), a spent
key, a `from` that names no card of the record, a merged card, a card
the draft holds or a card coming off main, and a `from` on a key that
has a card row. `file_replan` hands the draft in with its questions, in
place of the plan's, and with `not_done`, which the schema asks for and
may be empty: what of the ask the replan leaves undone, and why. The
revision keeps it, and the plan's comment and its confirmation show it
as "Left undone of the ask: ...". A refused hand-in leaves the draft as it is. A criterion of the newest revision
the draft no longer holds leaves the plan's criteria with the hand-in,
and the rows show it replaced or retired. The revision stamps each id an
earlier one held and it does not in `replaced`, with the id that
replaced it or none, so a citation keeps reading: `plans.Plan.Current`
follows it through every replacement, and every reader of which
criterion a card's item works on (the citation checks, the plan comment
and the card's issue, the card's brief, the proofs at main, the delta
due, the carry of a human's verdict to the next stage, the cards a
criterion's drop names) asks `plans.Plan.Cites`. A merged card keeps
its entry, so its citation of a replaced or retired criterion is
history and reads as the criterion that replaced it or as none, an
earlier stage's card as much as one of the stage that runs; the
criteria gate judges the criteria the revision holds. A card that is
not done cites the criterion it works on: the hand-in names the item
and the id to cite, and for an in-work card, whose entry stays, the drop
that stops it. The integration card is none of these: factoryd writes
its items. The replan's
hand-in refuses what reads the cards together: two cards that start
from one old card, a merged integration card beside added cards, a card
taken off main whose met criteria the revision still cites, and a cut
whose branch holds work with no card that names it in `from`. It also
judges each card against the record as it stands at the hand-in: a card
that ended after the copy is refused until `plan_drop` takes it out, and
a card that started after a put changed its entry is refused until its
entry is the one it started against again. A revert
that passes takes its cards out of the draft, and the rows show them
coming off main. When a revision's cards file, `fileRevision` judges each
card again against the record as it stands then: a key that ended or a
card that started since the hand-in sends the plan back. The gateway
checks the puts' and `file_replan`'s fields against their schemas, as
it checks every typed tool's, and hands factoryd the fields given alone.
Each stored put and drop is an event row `plan_item`, a refused hand-in,
or a stored revision whose cards cannot file, a row `plan_refused` with
the step and the findings, and a passed hand-in of the spec, the
criteria or a revert a row `plan_part`; the draw guard counts the items
and the parts as what a planner's draw bought. Every planner session's
brief carries the draft's rows, not its JSON, nor the last plan's: the
cards step reads the spec and the criteria through `plan_read`. A step
that puts criteria, the criteria step and the replan, finds the spec's
summary whole in its brief, as the contract its criteria's expected
values follow. Each card
an agent builds files on the direct track; a card whose directories all
lie under a workflow directory files as a human's card. The cards and the
replan sessions' facts line states the direct track's line bound: "The
direct track's line bound: at most N changed lines, added plus deleted,
tests included, lock files left out. Size each card you file under it. The
gate holds a card to it, plus the lines of the tests it opens to the card,
and each session reads its own bound in its own facts, so a brief names
none." Each planner
session, a replan's and a later round's too, clones
the repository at main's head, the merged cards of its plan included; the
plan's base commit stays the one it was filed at. Each planner session
(the repo map, the spec, the criteria, the cards) gets the plan track's own time,
`tracks.plan.session_time`, and the card's agent time cuts none of them
(change id `plan-session-time`). Each gets the planner class's
scheduled check-in at every `check_in` of its time. A card's
`follow_ups` name the work it leaves to another card of the same stage,
each with that card's key: the hand-in refuses a key the stage lacks,
the card's own and an empty one. The plan's approval comment and
its card on the console list each part under the card that leaves it,
the leaving card's brief lists each part with the card that does it, so
its session leaves that work alone, and the other card's brief names the
work left to it and the card that leaves it. A plan holds its
work in stages, blocks of work in build order (`Plan.Stages`), each with
its own cards, its own integration card and its own gate; the criteria
belong to the plan. A plan with no stage is one block with no id.
`Plan.Stage`, each card's `stage` and each criterion's `stage` are
factoryd's stamps: the stage the revision cuts (the first on the first
path, else the newest revision's), stamped on the plan and on each card
and criterion the newest revision does not hold, so what an earlier
stage brought in keeps its stage. A stage before the one the plan cuts
is done, that one runs, and those after it are ahead: once the plan has
a revision, `put_stage` and `plan_drop` refuse a done or the running
stage, and a `position` at or before the running one. A process whose
shape has no integration card has no stages. The stage rules at the
hand-in: each stage's `after` names stages before it, a plan of more
than one stage gives `order_why`. The first stage files `min_cards` to `max_cards` cards, a later stage 1 to
`max_cards`; a later stage holds at most one foundation card; a stage
holds exactly one integration card; no dependency crosses a stage;
every criterion the stage brought in is cited by a card of the stage,
and each feature card of the stage cites one. The integration card of
the stage the plan cuts is the home of the plan's verdict rows
(`integrationCardOf`), and its gate runs every current criterion of the
plan, an earlier stage's too. `planCloseCheck` is the one place that
finds a stage finished: once every criterion is met or waived on that
card and every card is final, it starts the next stage once main is green (`nextStage`:
the replan step of origin `stage` that names it, a `stage_started` row,
and the plan card back to `queued`) or, with no stage ahead, closes the
plan. It runs in the criteria pass, every minute and at once when a plan's
card ends (`Passes.Wake`), and a gate it finds due starts the gate's pass
at once. From the end of the stage's last card until the factory's next
step the stage ends (`StageEnd`): `judging` while its gate is due or runs,
`settled` once every criterion is met or waived. A replan a human or the
project agent asks for, by any door, and `restart_plan` are refused in that
time with the state and what the factory does next, since a revision filed
then would put the next stage's cards in this one. factoryd's own replans
pass, and so does any replan while a card of the plan is open or merged and
not yet done with a criterion open, or once the gate left a criterion
unmet. A stage's turn runs the criteria step, which adds criteria,
replaces some under a new id or retires some, then the cards step, on
the code as it is then; the criteria step's brief names the stage, its
place, title and summary. The turn's draft copies the newest revision
but the criteria a human waived at the end of the stage before, which
retire. Its revision files the stage's cards alone, and the stage's
integration card takes a human's met verdict on each human criterion
from the integration card before it, unless a card of the stage cites
that criterion: below full auto no gate judges a human criterion, and
only a stage that works on it asks the human again. The plan's issue hears
`Stage <i> of <n>, <title>, planned at revision <r>: #a, #b.` with the
stages ahead. The confirmation of a plan of more than one stage asks
`Confirm stage <i> of <n> of plan “X”, with N cards and M promises?`,
the cards those of the stage.
The spec's `deploy` says whether the work changes the manifests under
`deploy/`. When it is true, one card of the plan has `deploy/` in its
`directories`. The plan's comment marks that card in a deploy column.
The spec's `rules_off` names the structure rules the plan breaks on
purpose, as in a re-engineering, or the one entry `all`, and is an empty
list for a plan that changes no architecture. A list that is not empty
needs `rules_off_reason`, at most 60 words, and the list holds at most
20 rules (more: give `all`): the filing refuses each fault by name. Each
entry but `all` is a rule of the project's rule file on main: the filing
refuses another name and lists the rules the file holds, and it refuses
every name while the file is not on main or cannot be read. A rule
the architect switched off inside the plan joins its `rules_off` at every
later revision. A plan whose `rules_off` is not empty always asks its
confirmation, also in a process whose plans ask none. The confirmation
shows the rules and the reason after the outcome, a revision that drops
rules names them (`This plan no longer switches off: <names>.`), and a
revision that changes either asks it again. When the confirmed plan files
its cards, factoryd first opens its own pull request that adds the plan's
root under each rule in the rule file's `off`, written from the file on
main at that moment, with a card of the source `rules-switch`, and every
card of the stage depends on that card. It merges as a template update
does: by the merge rule auto, else a human approves it. The human's inbox
gets one line, for the architect's switch inside a plan too. A switch
that ends failed is opened again from the new main, and the cards' waits
move to it, at most three times. A switch that still does not merge, or
that a human closed, gives one card for a human that names the plan and
the reason. The policy gate compares `off` with the pull request's base:
a switch only adds its plan's root under the plan's rules or removes
that root, the audit's card only removes its plan's root, and a key
whose list is empty goes.
Any other change of `off` is a finding that names the entry. A revert
that the factory files passes. A rule that is off refuses nothing in the
check. When the plan closes or its root fails, or a revision drops its
rules, a switch that has not merged closes. A plan that holds rules off
on main then ends them in one of two ways. The fact that decides is
whether a card of the plan merged a pull request after the plan's first
switch merged: every card below the root counts, its successors too, but
no switch and no card of the audit. A merge is the card's
`pull_request_merged` event, else its merge commit, and a card in the
state `merged`, which waits for its chain, counts as merged. When no card merged,
the code is as the rules left it, and no architect runs. factoryd opens
its own pull request that removes the plan's root from every list under
`off`, and a key whose list is then empty, as a card of the source
`rules-switch` whose brief says that the plan ended and none of its cards
merged. One line goes to the root's timeline (`rules_switched_on`). Such
a switch is written from main as it is then, a failed one is written
again up to three times, and after that, or when a human closes one, a
human gets a card that names the plan. When a card merged, the plan gets
one card of the architect: `Architecture audit: <plan>`. The audit card and the cards that carry its work on, a
successor or a retry, may change `architecture/` and the rule program
in `.forgejo/layers`, stay on the direct
track, and the architect answers their cases with `keep` or `ask` only.
An audit card that fails or closes with the rules still off is filed
again, at most three times, and then a human gets a card that names the
plan and the rules. Before its first session the architect audits the
plan with the tools `read_file`, `list_dir`, `code_stats`, `decision`,
`plan` and `inspect`: what the structure rules must protect now, after
the plan, with rules changed, added or removed where the plan changed
what they protect, the record for the decision log,
and up to five cards of rework, each filed as an agent card titled
`Rework:`. The part Cards holds at most 24 KiB, with a last line that
counts the cards left out. A read that fails before the audit fails the
card's start, so no session runs without the brief. The audit becomes the
card's brief: switch the rules on again, write the architect's rules into
the rule file, each new rule with the number of the decision record as its
record, change the rule program in `.forgejo/layers` where the architect
asks for a kind of rule that the file cannot state, add the record with
the next free number, and run the check. The
rule file holds the rules themselves, so the audit's card changes, adds and
removes rules there, as operations.md describes for the code repository. A rule that another plan still holds off is named in the brief, as
the check does not run it yet. An audit that never comes asks a human.
`ValidatePlan` judges
it (one line per finding); factoryd adds every card's edge to the
foundation card and the integration card's to every other, within one
stage (the earlier stages are merged before a stage starts), and refuses
a cycle. An invalid
plan goes back to the planner as its findings. A valid one is the task's
next revision (`plan_revisions`, timeline `plan_revision`), and
`RequestPlan` asks its questions (and the confirmation of its spec and
criteria, once, and again for a revision that changes the spec, its
stages or a criterion). A revision with no question files its cards in the same
step and no click: `fileRevision` judges it again (a
finding files nothing, comments `Revision <n> files no cards.` with the
findings the planner was told, as a list, once
and goes to the planner), then files each card in topological order,
once however often it runs: a task row queued on the direct track at
main's head (source `plan`, the plan's process, `plan_key`, the plan
card's author as author) and a bot issue labelled `agent` and
`state/queued` under `<!-- factoryd plan <task> card <key> -->` (found by
that marker on a retry), `card_created` per card; the edges as Forgejo
issue dependencies and `task_deps`; then starts each card under the work
bound, where it waits for its dependencies; the issues in the plan's
comment, the revision's record for a human (sanitised: the spec's
outcome, the summary up to 2 KiB, what changed against the revision before by
card key and criterion id, the stages of a plan of more than one, a table
of the cards with their rungs and issues, and the criteria by their
promises; each brief is on its card's issue, about 8 kB for a plan of
ten cards, after the card's acceptance items and the criteria they cite:
a kind test criterion that names its test with its claim, inputs and
expected numbers and a sentence factoryd writes on who writes the test,
by its name and its suite as the gate runs it: this card, this card with
the other carriers named, or the cards that carry it), which
factoryd edits by the comment id the plan's timeline records
(`plan_comment`, by revision and kind, the questions' comment too) and
never finds by listing the issue's comments; the plan
task ends `done` (`plan revision <n> filed <k> cards`). A person's
close of a done plan's issue that the webhook missed ends the plan card
`closed` in the criteria pass (`doneIssueCheck`), and the group closes
once none of its cards is open (done, failed or closed). Plans do not
nest: a plan files direct cards only. A replan pressed on a plan whose
replan step is still pending adds nothing to it: the press is refused
with who asked, when and the note's first line, and names the fitting
action (message the planner's session, or wait for the revision; on a
failed plan, Retry or Close on its card). A done plan's stalled reopen is healed first.
A replan's step names the cards it stops, and the planner waits for them,
ten minutes at most, before its session and before its revision files. A
replan stops the card it names, or the open successor its work was cut into.
While a replan is pending, a card of the plan that never started stays queued
(`replanWait`), its reason "waits on #N, the plan: its new revision is not
filed yet", and the filing pulls the queue. One pull reads each plan's record
once, and a read that fails keeps the card queued with a reason that says so.
A press that stopped after its replan step leaves the plan `done` with the
step pending: after two minutes the minute pass (`ReplanPass`) carries the
step out, or starts the revert it waits for once no other pause stands. A
revert that cannot start ends its replan (`off_main_failed`) before its pause
lifts, and a revert that waited for another reads the replan again first. An off-main replan stops every started open
card, since main loses the work they build on. Any other started card runs
on: the draft shows it `in work`, and the planner alone drops it. A
card a human's replan names stops whatever it holds. Every other card a
replan would stop, the card a rung below the human names among them, is
spared while its open pull request is the plan's criteria-gate trigger:
it runs on for its merge press and is no stop, so the planner waits for it
not at all. A card whose session the replan stopped hands its work back
on the step that names it: its cut closes the card and moves the plan's
waits on it to the plan, whatever status the reopened plan has, and the
trigger is not judged again. A cut of the trigger card sends
the plan to its planner and holds the card: its step names no stop, and a
second cut while that replan runs gets the same hold. A
person's replan's filing comments what its revision did to the cards
(kept, changed, dropped and added, or "changed nothing") and the
instruction the planner last acted on, with who gave it and when: the
newest message to its sessions or writer's comment its run took since
the replan, else the replan's note; its `plan_replanned` row carries the
same as `by` and `comment`. A
failed plan has no planner above it: the impasse pass opens one
`dependency_failed` case on the plan, keyed by the plan, that names its
run's end reason, whether or not a card waits on it, unless its
`plan_closed` row stands.
Its Retry (rung 0's once, then rung 2's or a human's, or Retry on the
plan's card) starts the plan's last step again in place: a run whose
request of its newest revision failed requests that revision again with
no planner session (`plan_retried`, change id `plan-retry-request`),
any other runs as a fresh run does. Its Close ends the plan. The
waiting cards read `waits on #N, the plan, which failed: the plan's card asks`.
A revision with open questions is
posted with no cards, an approval request of kind `plan` (`{"revision",
"sha256"}`) records what waits, and the task waits in `waiting-human`
(Needs you), its work slot freed. The answer that leaves no question
open files the revision's cards when every answer keeps it as filed (the
confirmation confirmed, every other question its recommended choice, on
which the planner built the revision), with no planner session and no new
revision; any other answer, or a question with no recommended choice,
sends the planner back with the answers. An answered question is
settled: every later planner session gets the answers of all revisions,
newest first, and a revision that asks one again is refused with the
answer; a writer's comment (one made while a session ran included) sends
it back with the comment and the draft; an answer to a revision that is no longer the newest is
refused (`the plan changed to revision <m>; reload`); a closed issue ends
the task `closed`. A planner that stops to ask a human (its
`escalate`, the gate supervisor) puts the question on the card,
and the answer goes to the next session; a session without a plan passes
its last message on with the findings. One without a last message passes
what was measured: its last model step cut at its output limit, with its
output and reasoning tokens and the way on (store one item per call with
the step's item writers, its put tools, `write_brief` and `edit_brief`,
else file earlier and smaller), then the
supervisor's stop with its kind, or its time running out; the files it
read are listed with their bytes and tool time, and the advice to read
less comes only when its tool calls took half its time or passed 256 KiB.
Every session counts against
`limits.sessions`; at the cap the card waits with the findings and a
writer's comment buys one more. A card's brief, which its session reads from the gateway's
`GET /worker/brief` and its model review from the store, holds its place
in the plan, the plan's outcome, glossary, summary and cards, the
answers to the plan's questions, the plan's own brief and what the cards
it depends on delivered (`CardBrief`); a successor, a retry's
replacement and the agent card a human hands a plan's card to belong to
the plan their card does, the last two in its place (`ReplaceCard`), and
the issues show the waits each took over. Its sessions end with
the feature guide instead of the work guide (`CARD_ROLE`): build what
this card's brief asks and only that, since
other agents build the plan's other cards, with a test per acceptance
item on the inputs and numbers it gives and no probe tests, and the
integration card's turns the spec's acceptance tests into Go tests under
`acceptance/` and makes them pass.

A plan's intent is a human's own words, kept with the plan as they were
written (`plan_intent`, a row `intent_added` each). Its request is the
issue's title and body when a human wrote the issue, stored before the
plan's first intent check. A plan the chat filed holds the project
agent's writing, so its request is the human's own rows of the chat
thread since the card an earlier turn filed there last, up to the line
the filing turn ran on, which the filing's
`card_filed` row keeps (`asked`) and the card's marking stores; a
filing in a turn the human did not start has none, and a plan the
factory filed has no request. Then every word a human addresses to the
plan at the console's doors, each with its kind: an answer to one of its
questions, as the question and the reply, a change the human kept or
undid as the change's lines (`Kept the change of revision 2: stage export
added; csv_export added.`, without the planner's reasons of a drop, and
the human's words beside a confirm that keeps it), or
the note of an answer on an ask of the plan's card (`answer`); a change request or a replan's note
(`comment`); a message to its running planner session (`message`). Words
that come through the chat are the project agent's writing, in a turn
the human started too, and never join; nor does a comment typed on the
plan's issue in Forgejo, which the console's posts as the human cannot
be told apart from. A model's words never join it, and nothing changes
or removes an entry.
`RequestPlan` checks the change of a revision against the intent in
one label step, `intent-check`, when the revision is first requested and
changes the spec of the newest revision before it that the check let
stand (one with no question that asks to keep its change, or whose
question a human answered so as to keep it), or is the first: a
revision whose change a human undid, answered in words, asked changes
to or left open is passed over, so refiling it asks again, and a change
a human kept is no part of the next revision's change. A plan whose
intent holds no words is not checked, and a revision whose questions
were asked before the check existed is not checked either. The label
model's label stands at its bound (`labels.intent-check`), and the
class's review model answers below it, or alone while the policy names
no bound; both read the same meaning of each label, the review model in
the description of its answer's label. The step reads the intent, the
outcome and the stages' titles after the change, and the change (the outcome, the glossary,
the structure rules switched off, each stage added, dropped with the
planner's reason or changed and their order, and each criterion added,
replaced, removed with its reason or changed under its id), each with its text
before and after (a criterion's promise, a stage's title and summary, the glossary
entries removed and added); the criteria the change leaves alone are not
in it. It judges the
change and answers `inside`, `narrows`, `widens` or `contradicts`. Its
row `intent_checked` keeps the label, so the check runs once a revision.
`inside` asks no one: the revision's comment and its confirmation's face
say `Inside what was asked.` On a revision that asks its confirmation,
any other label, and a check that gave no label, rides the confirmation
(its `intent` and `change`), which a human answers even on a revision
that reads as one confirmed before, and whose face says `The change narrows what was
asked: <lines>. Confirm the plan keeps it.`: Confirm the plan keeps the
change, and Ask for changes sends the planner back with the human's
words. Any other revision gets the intent question (kind `intent`): `The
change to plan “X” narrows what was asked. Keep the change?`, its face
showing what was asked and what changed. `Keep the change` keeps the
revision as filed; an answer in the human's words sends the planner back
with the answer and the change lines; `Undo the change`, offered where a
revision stands before the change, sends the planner back on a draft the
factory put back to that revision (`copyDraft` copies it in place of the
undone one: its spec, stages, criteria and cards, a started card with the
entry it runs on), and the draft's list opens `The plan draft. The
factory put the draft back to revision 1: a human undid the change of
revision 2.` At full auto the agent answers either question like any
plan answer, unless the change lines hold `the outcome changed`: a change
of the spec's outcome is the human's alone, at full auto too, and the
agent and the check-in are refused with `Whether the plan keeps a change
of the spec's outcome past what was asked is the human's decision, made
on the plan's card.` A change of the criteria, the stages, the glossary
or the structure rules is the agent's at full auto. A
revision whose question is open files no cards. The answer joins the
intent, and the drawer's plan block lists the intent whole.

The same step judges each offered answer to a planner's question before
the question asks: would a plan that follows it stay inside what was
asked? The label is stored with the question (`offer_labels`), and the
card's face, the project agent's wake and the plan's comment say it beside the
answer. The checks run up to 4 at once, and an answer whose check failed
or gave no label is a human's, so the question reaches its card while the
models are away. The project agent gives only an answer that stays inside.
It names an offered one by its number (`choice`), whose stored label
decides. Any `text` is its own words, which the step judges at the call
beside every offered answer with its change line and label. Its tool
refuses any other answer and names the answers it may give. A question
with no offered answer inside passes rung 2 and goes to a human at once. A
human gives any answer. A plan whose intent holds no words has its answers
unchecked.

While a question of the planner on the newest revision waits, the project
agent's only act on the plan is an answer to it
(`plans.OpenQuestionRefusal`). A request for changes, a confirm, a
message, an edit, a replan, also from a card of the plan, and a close are
refused with the open question and the answer tool. One `answer` call may
answer the questions and decide the confirmation. A human acts freely.

The criteria sweep opens one prover for an open plan that owes proofs,
once the foundation card of the stage it cuts is merged, or at once for a
stage without one: a
report task of source `prover` and class `prover` at main's head. Its
session writes one test per proof the plan owes, each in a file of its
workspace in a `proofs` directory, which the filing checks: per
criterion of kind judgement and human, per kind test criterion that names
no suite or no test, and per okayed hold-out, each that has no stored
proof. A stored proof is done, so a plan's later stage owes the proofs of
its own promises alone; a criterion's stands while the claim, inputs and
expected numbers its row keeps are the plan's, and a replan that changes
them owes a new one, which the prover files over it. Its guide opens with the plan's store, the proofs
stored by their ids and how many it owes, and lists the owed proofs, the
list the filing checks against. A kind test criterion that names its
suite and its test is carried by a card, whose builder writes the test:
the card cites the criterion by its id, not a criterion it replaced, and
lists a directory holding the suite. The integration card of a stage of
more cards carries a criterion only when no other card of its stage cites
it, for a test only the assembled feature passes. A card's citation of a
replaced criterion is history: a merged card wrote no test of the
replacement, so the hand-in refuses a criterion that no card carries and
says which card may carry it. A carried test that its suite's runner did
not find is `not_found` on the `gate_criteria` line: the runner ran to its
end and no test had the name. Its `message` is the last line the run said.
Its finding tells the builder to write a test with exactly that name, or
to say with `escalate` that the runner can never find it. On a second
version of the card's work, while the newest run still does not find it,
the monitor's flag `opened_proof_red_twice` names the criterion, the test,
the suite and that last line, so the judge sees whether the test was not
written or its name can never run, and offers the replan. A carried test
that ran and failed, one skipped with its parent, and a run that itself
failed (a suite that does not build, a module that cannot be fetched)
raise no flag. A suite in a `proofs` directory at any
depth, `proofs/` or `web/src/proofs/` alike, is a finding on the
criterion, so no card lists a directory the hold-outs' tests land in.
The prover's session
files its tests through `file_proofs`, one or more a call. The call names each test by its path; the
sandbox's identity proxy reads each file there and adds its code to the
call before it leaves the pod. A path outside the workspace, through a
link out of it, or of no regular file arrives without code, which the
call refuses by that path, and a file past 16 KiB arrives a byte past
it, which the call refuses as too big. The call checks each entry on its
own and answers in seconds, on what the prover can correct and the
filing itself shows: a path inside the repository, outside the
workflows, of a test file the project's tools run, in a `proofs`
directory at any depth and no other proof's; a suite that holds the
path, for a Go test its own directory; a test's name of letters, digits,
`_` and a subtest's `/`; and for a Go test a file that parses and
declares a function of the name's top-level test, read by Go's own
parser, with no run. A test of another language keeps its name to the
run. Then: an entry of the right shape is its proof's
row in state `filed`, with its code and no result yet, and a refused
entry changes no row and names its finding, which costs nothing but the
call. An entry of a stored proof is refused by its name, and the stored
row stays as it was. The answer names what the call filed, the proofs
the plan still owes and how many are stored: a filed test is the one
work of a session that outlives it, since the sandbox and its clone end
with the session and its clone pushes nowhere. Once the plan owes the
session nothing more, factoryd ends it (`endFiled`), and no session runs
while a filed test waits for its run.

Once the session has ended, the prover's workflow runs the filed tests
at main (`RunFiledProofs`, change id `prover-after-session`). First it waits
in the line the sessions wait in until a node has room for the runner
pod (`AwaitRoom`), as a session waits for its pod's, so a full cluster is
a wait on the card, never a run. Then one runner pod in the prover's own
sandbox, as the gate runs a card's proofs, fetches main's head, checks
out the commit the session read and runs every filed test with no result
yet within the gate's 35 minutes. No pod of the session holds room beside it. A run that runs no
test (the cluster refuses the pod, it waits past its 10 minutes for a
node or its image, its fetch fails, or the platform ends it before it
reports every test) counts nothing: the workflow runs it again at once,
and after 3 such runs in a row, with no run between that ran, asks on a case
of kind `pod_never_started` ("Rung 0 runs the tests again once a session
of any card starts. No agent can free a node or a registry, so a rung
hands this to a human, who frees what its runner pod waits on ... and
answers to run the tests again"), whose answer runs it again. Each
test's result is a fact on its row, never a reason to send the test
back: main holds the foundation card's work and none of the stage's
later cards, so a right test may fail there, pass there because the
foundation built what it asserts, or not build because it calls code a
later card adds. The result comes from the runner's typed report: the
report's entry of the test's name failed, passed or skipped; the report
holds no entry of that name (`missing`), as when the package does not
build; the run wrote no report; its time ran out (`timed out`); or a
judgement's or a human's test wrote no artifact (`no artifact`).

Each row keeps its result (`result`) and the run's output (`output`, at
most 4 KiB) in `plan_proofs`, each run is a `proofs_filed` event with
its number (`run`) for the plan's revision, and every test the run ran
is stored at once (`proofs_stored`). At the stage's gate every stored
test runs blind on the stage's head: green meets its promise, and any
other result opens it to the card's builder. Whether a test that passed
at main proves its claim or asserts nothing, code cannot tell: the proof
judgment reads each result with what it means. While the plan still
owes a proof no session filed, or one the proof judgment sent back
(below), the run starts the prover's next session in the same workflow:
its guide opens with the store and lists those proofs alone. A run that ends with no filed test
waiting while the plan owes a proof it holds no stored row of (its last
model step cut at its output limit, its time run out, its last message
sent without a filing, or a retry of its activity with too little time
left for a session) stores nothing and keeps no summary: the prover asks
on a case of kind `other` at once, naming how many of the plan's proofs
are not stored, which of them are tests that came back to the prover after its
last filing, and how the run ended. `resume`, or `continue` with a
note that the next run reads as guidance, runs the prover again; `close`
ends it closed, its reason naming the proofs it leaves unstored, and the
criteria gate then holds each criterion without a stored proof unmet.
A prover that finds a criterion or hold-out it cannot prove as written,
one that contradicts the code on main or another criterion, calls
`escalate`: its question, its facts and its choices ask on a case of
kind `agent_escalate`, as a coding agent's do, with how many of the
plan's proofs are not stored, and an answer or a close acts as above. An
escalate beside a filed test asks the same way, and the answer's run
runs the filed tests at main.
The prover's budget bounds how often it runs: once what it has left
cannot fund a session's opening, every rung's `resume` and `continue`
is refused, and the stop offers `extend` instead, room with its money
drawn within each rung's bounds, as at any stop of a card that lacks the
room for its next session; `close` ends it. A hold-out is a claim with its inputs
and expected numbers and no code, shown as `holdout <idx>` outside the
prover's brief. The brief of a plan of more than one stage names the
stage it runs in, each card cut so far with its directories and
summary, and each stage ahead with its summary: every test runs at the
running stage's gate, on main with those cards' work, so it may reach
nothing of a stage ahead.

A plan's criteria are asked for hold-outs once each. A confirmation
round proposes them only for the criteria no earlier round asked for:
a round asked once its confirmation is answered, or once one of its
proposals is kept or dropped, so a plan sent back with its round decided
keeps it. A criterion counts as asked under its id, or under the id it
replaces with the same claim, inputs and expected values, so one moved
to another package asks none. A revision whose every criterion was asked
for, as one that changes only cards and briefs, calls no model. The
proposer reads the plan's standing hold-outs, each kept or dropped with
a drop's reason, and factoryd refuses a proposal whose id, or whose
claim in lower case with its letters and digits alone, repeats one. The
answer's schema bounds the proposals at five, and an empty list is a
valid answer. A kept hold-out changes no card: its test is the prover's,
no brief carries it, and the gate on the stage's last card runs it,
where a red one opens to that card's builder.

A human drops a kept hold-out at any time before a criteria gate of the
plan's cards found it green: the plan card's fold lists each hold-out a
decision reached, one a gate found green as met and with no Drop it,
and a kept one's Drop it takes the human's note as the reason,
which the row keeps (`drop_reason`). The prover then owes it no test, a
stored test of it does not run at the gate, and a filing of the prover
that comes later leaves the drop standing. An agent may not drop a kept
hold-out: the console tells it the drop is the human's, so it tells the
human why the promise should go.

A dropped hold-out whose test a card's criteria gate opened (a
`proof_opened` event of the card names its id and its path) is on that
card's branch, whoever dropped it: this Drop it, or "Drop what cannot
pass" on a case. The gate no longer runs it and the model review no
longer guards it, but the checks run every test of the branch. So every
later session of the card hands the worker the paths of those tests, the
worker removes each file at such a path whose content is the code the
gate opened before the session starts (a prover's path is unique within
its plan alone, so a file of other content stays), and the
session's end push, which stages the whole work tree, carries the removal
to the branch; the brief says under "Dropped promises" which tests were
removed. A path that a promise not dropped still holds is no dropped test,
and the path of a hold-out no gate opened stays blind.

A run at main cannot tell whether the plan's cards can ever make a test
pass, nor whether a test that passes there asserts anything. So once the
plan owes no more proofs, the
review model judges the stored ones in one call (the step `proof-judgment`, the purpose
`review` on the plan's class, `big` on the planner class, climbing to
`premium` on a bad answer). Its input, built by factoryd, is the plan's
spec, its stages up to the running one, its cards (each card's title,
summary, brief and directories) and each stored proof's claim, test
code, result at main, what that result means and the run's output. The
meaning is factoryd's, one per result, the same words the drawer shows:
a test that passed at main "passed at main: the code on main already
does what the test asserts, or the test asserts nothing", one that did
not build "did not build or ran no test of its name at main: main lacks
code the test calls, as when a later card of its stage adds it, or the
test is broken". The
stages ahead stay out: every proof runs at the running stage's gate,
whose head holds none of their work, so a test that needs it is
`cannot_pass` with `outside_the_plan`. Its answer is typed for
each proof: `can_pass`, `cannot_pass` with a `blocker`
(`outside_the_plan`, `contradicts_the_plan`, `broken_test` or
`beyond_the_claim`), or
`unclear`, each with a reason, and with a recommendation for
`cannot_pass`. The row keeps it (`judgment`, `blocker`,
`judgment_reason`, `recommendation`), and the event `proofs_judged` on
the plan names each proof by its id alone and the plan revision it
settles. What follows:

- `can_pass`: the proof stands and gets its blind try at the gate.
- `cannot_pass` with `broken_test`, for a test that fails before it
  checks its claim, through a wrong import, set-up or path, or with `beyond_the_claim`, for a test that checks more
  than its claim says, so code that meets the claim can fail it: the
  fault is the test's, and the prover wrote
  it, a criterion's as a hold-out's. The test goes back to the prover
  once: its row turns okayed again with one repair counted
  (`repairs`), keeping the path, the reason and the recommendation, and
  the event `proofs_sent_back` on the plan names each such proof by its
  id alone and the revision. Neither the planner nor the ladder hears of
  it, and no monitor flag rises: `proofs_missing` counts such a proof as
  the prover's. The run that judged starts the prover's next session; the
  criteria pass runs an ended prover again for it (`prover_again`).
  The prover's clone of main lacks the filed test, so the guide lists the
  proof as owed and then, under "The review model sent these filed tests
  back:", states for each its id, "Its test, at <path>, read:" with the
  test's code in a fence, "The review model found: <reason>" and "It
  recommends: <recommendation>"; the owed list above holds the claim. A
  hold-out's code reaches the prover alone, which wrote it: no event, no
  digest line and no read outside the prover's sessions shows it. The prover files the
  test again, its run at main stores it, and the judgment judges it as
  any newly stored proof, its `proofs_judged` entry carrying `repairs`.
  Meanwhile every gate reads the proof as one the prover still owes:
  the criteria gate waits as for a proof not stored yet, and the proofs
  at main make no run of it. A test judged so again after its repair
  does not go back: a broken test keeps its blocker, so the proof opens
  at the gate without a blind try, and one beyond its claim is settled
  as `contradicts_the_plan`, as below.
- `asserts`, for a test that passed at main and writes no artifact, and
  only for it, answered beside the judgment and required by the
  answer's check: `claim` when the test fails on code that breaks its
  claim, `nothing` when it would pass whatever the code did. The row
  keeps it (`asserts`). Such a test with no answer is unjudged, whatever
  its judgment, so a row judged before the field existed is judged
  again; `nothing` opens it at the gate without a blind try, and `claim`
  gives it its blind try. A row a run at main flagged before its result
  became a fact reads by its judgment and this answer, its old flag
  unread. The flag column stays until a removal drops it.
- `cannot_pass` on a criterion: the finding goes back to its writer, the
  planner. factoryd replans the plan, asked by `factoryd`, with each
  criterion's id, blocker, reason and recommendation as the comment.
  The test's code and output stay blind. The planner gets one round for
  each plan: once a judgment of this plan asked a replan, a later
  `cannot_pass` on a criterion climbs instead and the event says
  `replan_spent`, so one wrong judgment costs one planner round and no
  loop.
- `cannot_pass` on a hold-out, and on a criterion of a plan that takes
  no replan or whose planner round is spent: a hold-out is the human's,
  which the planner reads but never changes, and the review model that
  proposed it has judged it, so it climbs the ladder. The event raises the monitor flag
  `proof_cannot_pass` on the plan, one case for the whole plan with a
  line for each proof that climbs, also on a done plan. The case skips
  rung 1 and goes to the project agent, whose statement carries each
  promise, an extra one with its number (`holdout <idx>`), its run at
  main, the judgment, the recommendation and the end of the output. Its
  offers say what each action does to the tests: `settle` keeps every test
  that its `holdouts` lists, ends the ask and changes no test,
  `return_test` sends tests back to the prover, and `drop_promise` takes
  promises off the plan, each with its test; the tests that either of the
  two does not list stay. The list of `settle` must hold every extra
  promise of the ask, and the human's press "It is fine, go on" lists them
  all. A list that leaves one out is refused before anything changes, with
  the answers that do more ("`settle` keeps every test of this ask, and
  your list leaves out holdout 15. To take it off the plan, answer
  `drop_promise` with `holdouts` [15]: the others stay. To send its test
  back to the prover, answer `return_test` with `holdouts` [15] and a note.
  To keep it, add it to the list"); the send-back stands there only while
  each test left out can still go back. An ask on criteria alone lists no
  extra promise, and its `settle` needs no list. The project agent may
  replan the plan, which a done plan takes for
  this flag alone, or drop a promise the cards cannot make pass. The
  human's face states "The plan's cards cannot make one of its tests
  pass.", counting the tests, and asks "Send the plan back to the
  planner?", or "How should the plan go on?" where a promise to drop or
  a test to send back stands beside the replan. Its story states each promise, the run at
  main with the judgment, and the fact the review model found, with its
  recommendation as the review model's view. The answer "Drop what
  cannot pass" (`drop_promise`) takes the extra promises its `holdouts`
  lists by number off the plan, for good: each row goes to dropped, a
  `holdout_decided` row records the reason, and the gate then neither
  runs that proof nor waits for it. The human's one press lists every
  extra promise of the ask. Rung 2's answer names by number those it
  drops: one that names none, or a number the ask does not hold, is
  refused with the ask's numbers and what the other answers do (`settle`
  with all of them in `holdouts` keeps them; `replan` has the planner change the cards, or the plan is
  back at its planner already while a replan is pending), and one whose
  `holdouts` is no list of integers with the form it takes. A drop of
  some ends the ask too: the result names each promise it took off by
  its `holdout <idx>` and claim, each a criteria gate found met, which
  the plan keeps, the same way, and the ones left, which stay on the
  plan with their tests at the gate. Rung 2's drop runs on its call with
  `confirm: true` after a held one; the held call drops nothing and says,
  in those words, what it takes off ("It takes …"). A drop that would
  take nothing runs on its first call. Rung 2 takes it at full auto alone, and
  hands the case up with `drop_promise` as its recommendation below
  that. The answer "Send the tests back" (`return_test`), on rung 2 and
  the human's alike and at every autonomy, sends the tests of the extra
  promises its `holdouts` lists back to the prover, their writer, with
  the answer's note, which it requires in `text` and which says what the
  prover should check in each test: the project agent and the human never
  see a hold-out's test, and the prover can.
  Each row goes from stored to okayed with one repair counted, the note
  kept (`return_note`), and the event `proofs_sent_back` names each proof
  by its id and who sent it (`by`). The prover runs again as for the
  judgment's send-back: a running prover's next session, an ended one
  once for each send-back (`prover_again` after the event). Its guide
  lists those tests under "These filed tests came back to you with a
  note:", each with its code and the review model's finding as above,
  without its recommendation, which is about the plan's cards, then "The
  note: <note>". The human's one press lists every extra promise of the ask.
  The answer is refused before any row moves when a test it names went
  back once already ("holdout <idx>'s test went back to the prover once
  already: send the plan back (`replan`) or drop the promise
  (`drop_promise`)"), is off the plan, open at the gate ("holdout <idx>'s
  test is open at the gate already, so it cannot go back: send the plan
  back (`replan`) or drop the promise (`drop_promise`)"), or not stored,
  for a number the ask does not hold, with no note, and on an ask that is
  no `proof_cannot_pass` ask ("answer the ask"). The ask offers it, in the
  agent's statement, its `answer` tool and the human's card, only while one
  of its extra promises has a stored test that never went back
  (`returnable`). It ends the ask, and its result names each
  promise whose test went back by its `holdout <idx>` and claim, and the
  ask's others, which stay as they are. The refiled test is judged
  again; while it is with the prover the ended ask holds the flag's key,
  and a climb of it after its repair keys on its repairs
  (`holdout-<idx>#<repairs>`), so its flag asks again, without
  `return_test`.
- `unclear`: stored, and the proof goes on as before.

A label `cannot_pass` judges the code and the cards of its own revision,
so a replan makes it old: an earlier revision settled it, and the new one
has neither settled it nor run its test (`oldLabel`). An old label never
climbs, never goes back to the planner and never sends its test back. The
prover's run at main (`RunFiledProofs`) runs each stored test with an old
label again, as it is stored and in the same runner pod as the new
filings. The row takes the new result and output and loses its label
(`RerunPlanProofs`, for a row still `stored`: a test a gate opened
meanwhile stays as it is), and the judgment that follows judges it
against the cards as they stand. A revision that owes no new test gets
that run too: the criteria pass opens the ended prover once for the
revision (`prover_again`), and its run starts no session. A prover that
started for an earlier revision leaves the old labels to that next run,
as its commit may be older than the replan. A test whose criterion the
replan changed is filed anew instead, and one whose criterion the plan no
longer holds is not run.

A `can_pass` can still be wrong. A hold-out whose test opens red at the
integration card stays the card's sessions' to fix; when they cannot and
the check-in hands the card to a human, the ask (`checkin_human`) also
offers "Drop what cannot pass" for each hold-out the card's gate opened
and no gate found met when the ask opened (`open_holdouts` on the case's
facts, which the human's press posts), under the
same rungs and autonomy as above, unless the case is the human's by its
kind. Rung 2's statement on that ask lists each with its number, claim,
inputs and expected values. The drop records the reason "the stage's cards could not make its
opened test pass", and the card goes on with its next session. A
hold-out moves to no later stage: the gate of
every stage runs every stored and opened hold-out.

The call runs in the run's activity after the store that leaves the plan
owing nothing: a retry calls no model for rows judged already, and
settles each judged proof that no `proofs_judged` event of the plan's
revision names, so a proof stored later in the same revision is settled
on its own. A call
that fails, or finds no time before its activity's deadline, leaves the
rows as the run at main stored them, and the event `proofs_not_judged`
on the plan names the revision. The criteria pass, every minute, judges
the stored rows of every plan that holds one unjudged and whose prover
ended for good, or waits for an answer while the plan owes no proof
(`PlansOwedProofs`). While the prover is queued or runs, its own run
judges them, so one filing costs one call. So a judgment lost
to a deadline, to a provider's refusal or to a refused answer runs again
within a minute. The judgment of a revision ends after 3 calls without
an answer, or at once when the policy names no review model for the
plan's class or the plan closed (`judgmentDue`); a replan's new revision
judges again. The criteria gate waits on a stored test that passed at
main and has no `asserts` answer while the judgment has not ended: it
runs nothing, and its ask, which rung 0 holds as it holds the wait for
owed proofs (`wait_on_proofs`), names the tests ("Tests of the plan
that passed at main wait for the review model's judgment of whether each
proves its claim: holdout 1."). Once the judgment ended without an
answer, the gate opens each such test without a blind try, so no such
test is met on a pass that may assert nothing, and no wait outlasts the
three calls or the plan. A replan that
adds a criterion re-opens the plan's ended prover once for each revision
(`prover_again`), and that round files the proofs the plan owes, never a
stored one: the review model judges the new proofs, and a stored proof
keeps its judgment. While a plan owes proofs its prover runs or asks:
the pass re-opens a prover that ended done or failed with no case of it
open (`prover_again` with `owed`, its kept summary cleared), once for
each revision, and the run's opening asks through the prover's case once
its money cannot pay a session. A prover that ends so again for the same
revision stays ended, and the plan's `proofs_missing` flag asks about
it, so no pass re-opens it every minute. A prover with an open case
waits for its answer, and a human's close stands.

Each proof adds at most 16 KiB of code and 4 KiB of output, about 5,000
input tokens, beside the plan's cards, and about 250 output tokens. A
plan of 10 proofs and 6 cards is about 15,000 to 50,000 input tokens and
2,500 output tokens: on `big` at 1.40 EUR for each
million input tokens and 4.40 EUR for each million output tokens
(LiteLLM's prices), 0.03 to 0.08 EUR, and up to 0.13 EUR more when a bad
answer climbs to `premium`. A plan of 30 proofs stays one call of at
most about 160,000 input tokens and 7,500 output tokens, 0.26 EUR on
`big`, inside its 24,576 output tokens and the policy's
`supervisor_timeout`. An answer that misses a proof is refused and asked
again on the next rung.

