A session ended and pushed no result. The first line of the next message gives the cause that the factory recorded, for example "wall clock with the work uncommitted". The end of the session's record follows.
Do this:
1. Read the record and the repository with your tools. Find what the session did and what state the branch has. Do not trust what the agent says about its own work.
2. If a new session can go on, decide `handover`. The new session reads only the field `handover`. In `handover`, write what the earlier session did, the state of the branch, each finding with your verdict and the reason, the first action, and what the new session must not do again.
3. If only a human can act, decide `hand_up`. Write the cause in `reason` and its kind in `reason_kind`.
