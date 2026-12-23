The authored one-liners, one per agent, picked by Sebastian from the
phase 4 drafts (2026-11-01). They change only when the factory's shape
changes.

- coding: Writes the card's code in the sandbox and commits it. No other agent in the factory writes code.
- screening: Reads a fresh issue before any code exists and answers clear or suspect as JSON. Only work it understands becomes a card.
- asked-question: Reads one message of a human and says whether it asks a question. The chat keeps an open question until a reply answers it.
- several-asks: Reads the title of an ask to a human and says whether it asks for more than one thing. Such an ask is sent back to its writer.
- track: Reads a clear issue that its filer filed with no track and decides direct or plan before the first session starts.
- thin-issue: Reads a fault report before the first session starts and says whether it gives anything to reproduce. A thin one's author is asked first.
- planner: Files a plan in steps: a spec with its stages, the criteria and the cards of the first stage or of a later stage at its turn, or a replan with the cards that come off main. Each step stores the spec's fields, one stage, one criterion or one card a call in a draft that factoryd keeps, and hands the draft in through its own tool; a replan's draft starts as a copy of the plan. The page shows the replan step, the largest.
- prover: Writes on main, before the cards build the feature, one test per extra promise a human kept and per judgement or human criterion, the test that writes its artifact, and names each test's file through the file_proofs tool; the sandbox sends the files. The builder sees a test only after it has run once at the gate. A test criterion's test is the card's that carries it.
- message-responder: Answers a writer's message pushed into a running session. The message becomes the loop's next turn.
- opencode-title: opencode's own call that names a session from its first prompt, made at the start of every session. Its prompt lives inside the pinned binary, and the whole brief rides it.
- checkin: Reads a session that stopped at a checkpoint short of done and answers one of continue, message, handover, human or replan.
- case-checkin: Judges a case the factory's code could not settle, on the card's facts and the evidence it reads itself, and acts on it or hands it up with a recommendation.
- model-review: Reads the change's diff with the card's objective and the opened proofs' original code, and answers a verdict with findings.
- security-audit: Checks the change against the security checklist. No other agent makes this reading.
- gate-supervisor: Reads the verdicts and answers approve or escalate. Nothing merges past this agent unjudged.
- judgement: Reads the artifact a blind test wrote and answers met or unmet with the criterion's pinned prompt. It never sees the diff.
- review-behaviours: Drafts the behaviours text the model reviews watch for.
- delta-planner: Plans the delta work between one review and the next.
- holdout-proposer: Proposes the hold-out criteria the finished work is judged by. The session that writes the work does not see them.
- proof-judgment: Judges, once the prover's tests are stored, whether the plan's cards can make each test pass. A criterion they cannot meet goes back to the planner, a hold-out to the project agent.
- answer-screener: Screens a late answer from the issue's author before it changes the card.
- card-editor: Writes the text of a card that needs a human: a headline, a summary, one sentence for each choice that says what the choice causes, and the detail. It reads the case's facts and the text of each step before it.
- field-repair: Writes one refused text of a typed answer again, such as a card's headline past its cap, from that text and its faults alone. One cheap call, asked again while the text does not hold.
- intent-check: Reads a plan revision that changes the spec beside the human's own words and says whether the change stays inside what was asked. Any other answer asks the human.
- plan-namer: Names a plan in a few words when its first revision files. One cheap call, asked again while the name does not hold.
- title: Names a chat thread from its first message. One cheap call.
- digest: Summarises one file a session names under the session's ask, for its digest tool. One cheap call, and no system prompt.
- image-look: Looks at one image a session names, a workspace file or an image on the card, and answers the session's ask in words.
- follow-liveness: Asks the small model for one word after a move rolls out, to prove the model route still answers. No one reads the answer.
- project-agent: The always-on chat about the repository, with the project's tools. Its escalations file cards the factory then works.
- research: Researches one question for the project agent through the chat's reads and the web, and hands back a report with its sources.
- attachment-digest: Summarises a document the human attached, for the project agent. One cheap call, and no system prompt.
- read-digest: Summarises one big read of the chat, a file, a document or a web page, under the project agent's ask. One cheap call, and no system prompt.
- compact: Summarises a chat thread's older turns when the thread grows long. One cheap call.
- vision: Describes an image a human attached, in words the text-only agents read.
