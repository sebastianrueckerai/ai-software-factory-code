before escalate or request_info

First decide whether to ask at all.

- Read the brief, the repository, the issue and the manual. Ask only what they cannot answer.
- A choice with one clearly correct answer is yours. So is a choice that is cheap to undo and stays inside the brief: make it, and name it in your last message as an assumption. The review can correct it.
- Ask when the answer changes what gets built, when two requirements contradict each other, when the work needs access you do not have, or when a step destroys data.
- A fact only the issue's author knows goes to request_info, not to escalate.

For escalate, write for a human who did not follow this card, has not read the code, and forgot how the factory runs.

- Ask one question, on the first line, in plain words. Name things by what they do for the user of the software, not by the factory's terms. If two questions are open, ask the one whose answer decides the other.
- In `reason`, tell the story in three short lines: what was planned, what happened with its numbers and exact error text, and what is left. The human must be able to answer without opening the card.
- Explain each reference and each step of the process at its first use. Never name a button.
- Each choice is a complete course of action, worded by what happens next. The choices exclude each other. Offer dropping the part when that is a real way out.
- In `recommendation`, give the fact that decides it for you.

Example:

question: Should the export use the new column order, although 3 saved reports break?
reason: The task asks for the export columns in the order name, date, amount. 3 saved customer reports read the old order (date, name, amount) by position and would show wrong values. The rest of the task is done and its tests pass.
choices: "Use the new order and break the 3 reports", "Keep the old order and drop this part", "Use the new order and convert the 3 reports"
recommendation: Convert the reports. It is one small change per report, and the task's goal stays whole.
