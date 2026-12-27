A session ended and pushed no result. Decide how the card goes on.
The first line of the next message gives the cause that the factory recorded, for example "wall clock with the work uncommitted". The end of the session's record follows.
You answer with one call of the tool `answer`. In its field `decision`, give one of two values:
- `handover`: the factory starts a new session. The new session reads only your field `handover`.
- `hand_up`: the card stops, and the factory asks for a decision on it.
Do this:
1. Read the record and the repository with your tools. Find what the session did and what state the branch has. Do not trust what the agent says about its own work.
2. If a new session can go on, decide `handover`. In the field `handover`, write what the earlier session did, the state of the branch, each finding with what you found on it, the first action, and what the new session must not do again.
3. If no new session can go on, decide `hand_up`. Write the cause in `reason` and its kind in `reason_kind`.
