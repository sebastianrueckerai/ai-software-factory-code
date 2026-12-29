package activityio

// QueuePlace is a task's place in its project's merge queue: the entries
// ahead of it, and the task, with its issue, that holds the turn.
type QueuePlace struct {
	Ahead     int
	HeadTask  string
	HeadIssue int64
}

// SyncResult is SyncWithMain's answer: the head From the task passed its
// stages on, the head To after main (at Main) was merged in, equal when
// nothing moved; Conflict is Forgejo's refusal of a main that conflicts.
// Overlap lists the pull request's files that main's new commits (from
// Base, the merge base before the sync) changed too: none, and the
// checks of From hold for To (the cheap turn, roadmap 222, item 4).
// Waits is why main was not merged in: the card is on hold or main is red.
type SyncResult struct {
	From, To, Main string
	Conflict       string
	// Branch is the branch that conflicts, "" for the one the pull request merges into
	Branch  string `json:",omitempty"`
	Base    string
	Overlap []string
	Waits   string `json:",omitempty"`
}
