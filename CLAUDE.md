# CLAUDE.md

## Rulings

Rulings are per-plan bookkeeping in the gitignored ledgers under `.superpowers/sdd/<plan>/`; no clone can open them, so a number or a path in a tracked file or a commit message points at a book no reader can open. No ruling number and no ledger path appears in either: a document that needs a decision states the decision. `.githooks/pre-commit` refuses violations.

## Texts that an agent or a human reads

This holds for every prompt file under `internal/prompts/` and for every text that code builds: a refusal, a tool's description, an offer, a fact line.

Read the writing guide (the skill `ste-writing`) and apply it to these texts.

- Use short sentences in the active voice.
- Give the terms and the background that the reader needs first, and keep them brief. Introduce a word before the sentence that needs it.
- Then state the goal of the agent.
- Then say what the goal means: the concrete output, its exact format, the steps.
- A refusal says what to do next.
- Leave out every fact that the reader does not need.

A good example is `internal/prompts/steps/checkin-dead.md`.
