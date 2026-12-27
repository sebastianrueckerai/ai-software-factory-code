A session ended and pushed its change. The gates found faults in the change. Decide how the card goes on.
The next message lists each finding. A finding of the model review carries an id in brackets. A criterion is a promise that the finished work must keep. The card's brief lists its criteria.
You answer with one call of the tool `answer`. In its field `decision`, give one of two values:
- `handover`: the factory starts a new session. The new session reads only your field `handover`.
- `hand_up`: the card stops, and the factory asks for a decision on it.
Do this:
1. For each finding, read the code and the gates' results with your tools. Decide if the finding is true. Do not trust what the agent says about it.
2. If your evidence shows that a finding of the model review is wrong, add an entry for it to the field `refutations`. A finding is also wrong when its fix breaks a criterion of the card. Name the criterion in the entry. The next review rules on it.
3. If a new session can go on, decide `handover`. In the field `handover`, write the state of the branch, each finding with what you found on it, and the first action of the new session.
4. If no new session can go on, decide `hand_up`. Write the cause in `reason` and its kind in `reason_kind`.
