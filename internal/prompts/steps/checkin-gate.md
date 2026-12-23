A session ended and pushed its change. The gates found faults in the change. The next message lists each finding. Findings of the model review carry an id in brackets.
Do this:
1. For each finding, read the code and the gates' results with your tools. Decide if the finding is true. Do not trust what the agent says about it.
2. If the evidence shows a finding of the model review wrong, refute it in `refutations`: give its id in `finding`, the `evidence` and the `why`.
3. If one finding or more stays, decide `handover`. The factory starts a new session, which reads only the field `handover`. In `handover`, write the state of the branch, each finding that stays with its evidence, and the first action of the new session.
4. If only a human can act, decide `hand_up`. Write the cause in `reason` and its kind in `reason_kind`.
