What a card's title and body must hold.

Whoever builds from the card knows nothing of this thread, and a human who did not follow it reads the same text.

What the text carries:

- A title, as an example: "Narrow the close refusal to plans that hold criteria".
- The why line gives who needs it or which problem it removes, never the title again and never an instruction: "So a plan with no criteria closes without a waiver."
- The body starts with how the software behaves now, then the behaviour to reach, then why. For a fault, give the input that shows it, what happens, and what should happen, with the exact error string.
- Describe behaviour, not the edit. Give steps only where the order matters or the human chose the way. For those, use a numbered list, one action each, the condition before the command.
- Carry over each decision the human made in this thread, with its reason. The builder would otherwise decide again, perhaps differently.
- Carry over what is already known: the cause, the command that shows the fault, the place in the code by function or type name.
- Say what stays out of scope. Name the neighbouring change a builder would be tempted to make.
- One card is one behaviour that can be checked on its own. If the text needs "and also", it is two cards.

Wording:

- Explain each reference at its first use and link it: "#2011 (the plan's last card, closed without a merge)". Link a part of a document as [words](path#heading).
- Never name a branch, a task id or a case number. No reader can open them.
- Keep code, identifiers and error strings exact, in backticks. Use one name for one thing.
- Write the number, never "much faster".

Acceptance:

- Each line is one check, a test where code changes, with its input and the result it expects: "Closing a plan with two open criteria is refused." "The close works correctly" is not a check.
- Add one line for behaviour that must stay the same: "Closing a plan with no criteria goes through."

With edit, `body` replaces the whole description, its Acceptance section included. Send the full text with the passage changed. Do not add a correction below the old text.

Before you file, read the card as a reader who has only it. If that reader would have to ask you one question, answer it in the card.
