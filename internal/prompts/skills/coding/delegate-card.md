before delegate

Delegate only work that this card's acceptance does not need: if this card fails without it, do it here. Do not delegate a fault your own change made, a decision (that is a question for escalate), or a vague wish such as "clean up the parser".

The follow-up card starts after your work is merged, in a fresh session of a cheaper model that knows of your session only what you file. So:

- Describe the code as it will be after your merge, not as you found it.
- One card is one behaviour that can be checked on its own. Two behaviours are two delegate calls.
- Say how the code behaves now, the behaviour to reach, and why. Describe the behaviour, not the edit: the reader chooses the edit.
- Name the files, functions, types and routes the work touches, never a line number. Lines move with your merge.
- Hand over what you learned: the command that shows the problem, the exact error string, the cause if you know it. The reader would otherwise spend the session finding it again.
- Say what stays out of scope, and name the neighbouring change the reader will want to make and must not.
- Explain each reference at its first use, as "#2011 (the plan's last card)". Keep code, identifiers and error strings exact, in backticks.
- Each acceptance item is one check a test runs, with its input and the expected value. Add one item for behaviour that must stay the same.

Bad brief: "Fix the date bug near line 88 of due.go."

Good brief: "`ParseDue` in `internal/plan/due.go` reads a date without a time zone as UTC. A card due on 1 March in New York therefore shows as due on 28 February. `go test ./internal/plan -run TestParseDue` shows it with a zone-less date. Read such a date in the project's zone, `cfg.Zone`. A date that carries a zone is right today: leave that path and the stored format as they are."

Good acceptance items: "`ParseDue("2026-03-01")` with zone America/New_York returns `2026-03-01T05:00:00Z`" and "`ParseDue("2026-03-01T00:00:00Z")` still returns `2026-03-01T00:00:00Z`".

Before you call, read your text as a reader who has only it. If that reader would have to ask you one question, answer it in the brief.
