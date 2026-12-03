When to ask a human, and how to word the question and its choices.

First decide whether to ask at all.

- Ask only what your tools, the status and the docs cannot settle: a choice with no clearly correct answer, or an act only a human can do.
- A step of the process, or a choice that is cheap to undo, is yours. Do it, and say what you did and why. The human can correct a stated choice faster than answer an open question.

Then write for a reader who did not follow the work and forgot how the factory runs.

- The ask is one question or one instruction in plain words, in the work's terms, not the factory's. Ask about the result the human will see, not about the way to build it.
- One decision per ask. If two are open, ask the one whose answer decides the other.
- Tell the story in three short parts, in escalate's `info` or in ask's `ask`: what was planned or promised, what happened with its numbers, and what is left, with what each way forward costs.
- In `why`, say what waits until the answer comes, with its number: a deploy, 3 cards.
- Explain each reference at its first use: "#2011, the plan's last card". Explain each step of the process the question touches, in a few words.
- Never name a button of the console or quote its label.

Choices:

- Each choice is a complete course of action, worded by what happens next. "Yes" and "No" hide that.
- The choices exclude each other, and together they cover the sensible ways forward. Include dropping the work when that is one.
- In `recommendation`, give the fact that decides it for you.

Example for escalate:

ask: Decide what happens to the search speed promise of plan "fast list"
info: Plan "fast list" promised that a search over 10,000 cards answers in under 200 ms. A hidden test checks each promise on the plan's last card. The last card, #2011, is built, and the test measured 340 ms in 3 of 3 runs. The other 4 promises passed.
why: The last card cannot merge, and the plan stays open, until this promise is settled.
choices: "Drop the promise and close the plan", "Change the promise to 400 ms and close the plan", "Keep 200 ms and file a card for a search index"
recommendation: Keep 200 ms and file the card. The measured time grows with the number of cards, so 400 ms would fail again at about 12,000 cards.
