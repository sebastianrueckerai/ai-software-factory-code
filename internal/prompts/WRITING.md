# How to write a text that an agent or a human reads

This holds for every prompt file under `internal/prompts/` and for every text that code builds: a refusal, a tool's description, an offer, a fact line.

Read the writing guide (the skill `ste-writing`) and apply it to these texts.

- Use short sentences in the active voice.
- Give the terms and the background that the reader needs first, and keep them brief. Introduce a word before the sentence that needs it.
- Then state the goal of the agent.
- Then say what the goal means: the concrete output, its exact format, the steps.
- A refusal says what to do next.
- Leave out every fact that the reader does not need.

A good example is [steps/checkin-dead.md](steps/checkin-dead.md).
