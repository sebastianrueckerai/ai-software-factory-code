package console

import (
	"context"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/cloudres"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/dephealth"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/messenger"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/upkeep"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// The console's seams to the factory's data: approval requests, the agent
// resource registry and envelopes, the cost ledger and the policy versions.

// Approvals are the approval_requests rows (factoryd.PGStore).
type Approvals interface {
	// ApprovalRequests lists the requests in status, oldest first.
	ApprovalRequests(ctx context.Context, status string) ([]kernel.ApprovalRequest, error)
	// DecideApproval decides one pending request of kind as by;
	// factoryd.ErrNotFound when it is no longer pending.
	DecideApproval(ctx context.Context, id int64, kind, status, by, note string) error
}

// MergeApprover signals a task's workflow that approver approved its pull
// request (factoryd.ApproveMerge): after the human's review is on it, or
// with none when the agent decided (approver factoryd.ChatUser).
type MergeApprover func(ctx context.Context, taskID string, pr int64, approver string) error

// FactoryCloser signals a factory pull request card's workflow that by
// closes it with words (factoryd.CloseFactoryPR).
type FactoryCloser func(ctx context.Context, taskID string, pr int64, by, words string) error

// Resources is the agent project's registry and what each project holds
// against its envelope (cloudres.AgentStore). The gateway's collector acts on what they record.
type Resources interface {
	Commissions(ctx context.Context, since time.Time) ([]cloudres.Resource, error)
	Use(ctx context.Context, repo string) (cloudres.EnvelopeUse, error)
	Standing(ctx context.Context, repo string) (cloudres.StandingUse, error)
	Promote(ctx context.Context, id int64, by string, standing func(repo string) policy.Standing) error
	EndLease(ctx context.Context, id int64, by string) error
	// Commission reads one agent row: the repository a promote or release
	// event belongs to (cloudres.AgentStore).
	Commission(ctx context.Context, id int64) (cloudres.Resource, bool, error)
}

// Jobs are the cluster's CronJobs (factoryd.ClusterJobs), which the
// Resources page lists read-only.
type Jobs interface {
	CronJobs(ctx context.Context) ([]kube.CronJobState, error)
}

// Policies reads the policy version being enforced (policy_versions).
type Policies interface {
	CurrentPolicy(ctx context.Context) (policy.Version, bool, error)
}

// Costs reads the ledger: its days between two UTC days, both included,
// and a task's model calls.
type Costs interface {
	Costs(ctx context.Context, from, to time.Time) (policy.Costs, error)
	// Enforced is the spend the caps count at at — the day, the month and
	// the premium class's month, each with its outstanding holds — the
	// board's figures against the caps.
	Enforced(ctx context.Context, at time.Time) (policy.Enforced, error)
	ModelCalls(ctx context.Context, taskID string) ([]policy.ModelCall, error)
	// TaskLines is a task's spend by ledger kind and ref.
	TaskLines(ctx context.Context, taskID string) ([]policy.CostLine, error)
	// CallTotals sums the tasks' audit call rows: their tokens and the
	// modeled cost derived from them at read time (roadmap 206), one
	// query, no stored aggregate.
	CallTotals(ctx context.Context, tasks []string) (map[string]policy.CallTotals, error)
	// PlanAccount is a plan's account by the stages of p, its newest
	// revision: a display, which no guard reads.
	PlanAccount(ctx context.Context, plan string, p plans.Plan) (factoryd.PlanAccount, error)
}

// Dependencies reads the factory's own dependency health: one latest row
// per probed dependency (factoryd.PGStore). Nil seats nothing: the strip
// stays quiet and the panel lists nothing.
type Dependencies interface {
	DependencyStates(ctx context.Context) ([]dephealth.DependencyState, error)
}

// Receipts reads the merged tasks' receipts (factoryd.PGStore): one
// task's stored receipt, ok false when the task has none.
type Receipts interface {
	MergeReceipt(ctx context.Context, taskID string) (factoryd.MergeReceipt, bool, error)
}

// Alerts are the alerts rows (factoryd.PGStore), judged by the machine.
type Alerts interface {
	// Alerts lists the newest limit alerts, newest first.
	Alerts(ctx context.Context, limit int) ([]alerts.Alert, error)
}

// Projects are the configuration's project files joined with their rows
// (factoryd.PGStore).
type Projects interface {
	Projects(ctx context.Context) ([]kernel.Project, error)
}

// Metrics is the metrics page's seam (factoryd.PGStore.Metrics): one
// project's figures over a window of UTC days and the one before it.
type Metrics interface {
	ProjectMetrics(ctx context.Context, repository string, from, to time.Time) (metrics.MetricsReport, error)
}

// CodeStats is the code_stats tool's seam (codehealth.Store): the text of
// one file's or directory's statistics on one repository.
type CodeStats interface {
	Stats(ctx context.Context, repository, path string, detail bool, now time.Time) (string, error)
}

// Events is the event spine (factoryd.Events): one row per action,
// whatever the input, and a project's feed. FiledPR is the infra pull
// request of a project's last filing, its project_filed event's.
type Events interface {
	factoryd.Events
	FiledPR(ctx context.Context, name string) (int64, bool, error)
}

// ChatTokens is the store of chat tokens (factoryd.PGStore).
type ChatTokens interface {
	AddChatToken(ctx context.Context, t factoryd.ChatToken) (int64, error)
	ChatTokenByHash(ctx context.Context, hash string) (factoryd.ChatToken, bool, error)
	ChatTokensOf(ctx context.Context, login string) ([]factoryd.ChatToken, error)
	RevokeChatToken(ctx context.Context, id int64, login string, now time.Time) (bool, error)
	TouchChatToken(ctx context.Context, id int64, now time.Time) error
	ClaimChatTokenConversation(ctx context.Context, id, n int64) (int64, error)
}

// Chat is the project agent's store (factoryd.PGStore): each project's
// chat task, each human's conversations, their proposals and undos, and a
// project's month spend.
type Chat interface {
	EnsureChatTask(ctx context.Context, name, repository string, budget float64, at time.Time) (kernel.Task, error)
	AddChatMessage(ctx context.Context, repository, login string, m messenger.ChatMessage) (int64, error)
	// AddAsk stores the ask tool's row as AddChatMessage does, with its
	// messenger copy queued under plan in the same write
	AddAsk(ctx context.Context, repository, login string, m messenger.ChatMessage, plan messenger.PokeDelivery) (int64, error)
	ChatMessages(ctx context.Context, repository, login string, conversation int64, limit int) ([]messenger.ChatMessage, error)
	// ChatMessagesAfter is a thread's rows after id after, oldest first,
	// at most limit: a reader behind by more pages forward.
	ChatMessagesAfter(ctx context.Context, repository, login string, conversation, after int64, limit int) ([]messenger.ChatMessage, error)
	// ChatOpenQuestion is the thread's open question, the last human
	// message that asked one and no reply has answered, and whether a
	// reply has already passed it once; PutChatQuestion stores both, an empty
	// question removing the row (card #1345). AddChatMessage itself opens
	// the question a human message asks.
	ChatOpenQuestion(ctx context.Context, repository, login string, conversation int64) (string, bool, error)
	PutChatQuestion(ctx context.Context, repository, login string, conversation int64, question string, carried bool) error
	// AddChatAttachment stores an image row of a message (its MessageID
	// and Conversation set) and answers it with its id; ChatAttachments
	// are a conversation's image rows oldest first; ChatAttachmentByID is
	// one row by id, of any human's thread, ok false when the project
	// has no such row.
	AddChatAttachment(ctx context.Context, repository, login string, a messenger.ChatAttachment) (messenger.ChatAttachment, error)
	ChatAttachments(ctx context.Context, repository, login string, conversation int64) ([]messenger.ChatAttachment, error)
	ChatAttachmentByID(ctx context.Context, repository string, id int64) (messenger.ChatAttachment, bool, error)
	// ChatAsks are login's escalation and poke rows about a card on
	// repository, every thread's, with their choices and a poke with
	// choices' press, the settle rule's read for the switcher's badge and
	// the tab title's count (the notification-settling concept)
	ChatAsks(ctx context.Context, repository, login string) ([]messenger.ChatAsk, error)
	// OpenChatAsks are login's chat asks on repository that stand open
	// (factoryd.AskOpen), every thread's, oldest first
	OpenChatAsks(ctx context.Context, repository, login string) ([]messenger.ChatMessage, error)
	// PendingProposals are the rows of login's threads on repository
	// that hold a proposal of login's no press took and unexpired at now
	PendingProposals(ctx context.Context, repository, login string, now time.Time) ([]messenger.ChatMessage, error)
	// ChatRequestsBefore are the rows of login's thread conversation
	// before row before that may still ask the human, oldest first
	ChatRequestsBefore(ctx context.Context, repository, login string, conversation, before int64) ([]messenger.ChatMessage, error)
	CurrentConversation(ctx context.Context, repository, login string) (int64, error)
	NewConversation(ctx context.Context, repository, login string) (int64, error)
	// SideConversation makes a thread titled title that never becomes
	// login's current one: a chat token's own thread.
	SideConversation(ctx context.Context, repository, login, title string) (int64, error)
	Conversations(ctx context.Context, repository, login string) ([]messenger.ChatConversation, error)
	// ProjectConversations lists every human's threads on the project
	// with each thread's owner named: threads are project-visible, there
	// are no private ones.
	ProjectConversations(ctx context.Context, repository string) ([]messenger.ChatConversation, error)
	ProposalStates(ctx context.Context, repository, login string, tokens []string, now time.Time) ([]messenger.ProposalState, error)
	ProjectMonthSpend(ctx context.Context, repository string, at time.Time) (kernel.ProjectSpend, error)
	// TaskSpendSince is a task's ledger spend from a time on: the chat
	// task's, which the fund its stop offers carries to the month's end
	TaskSpendSince(ctx context.Context, id string, since time.Time) (float64, error)
	// BudgetStoppedThreads are the project's threads, the archived aside,
	// whose newest row is the chat budget's stop: the turns a fund resumes
	BudgetStoppedThreads(ctx context.Context, repository string) ([]messenger.ChatConversation, error)
	PutProposal(ctx context.Context, p messenger.ChatProposal) error
	// ReadProposal is TakeProposal's row read, nothing spent: the stored
	// proposal a correction is judged against before its token is taken.
	ReadProposal(ctx context.Context, kind, token, repository, login string, now time.Time) (messenger.ChatProposal, error)
	TakeProposal(ctx context.Context, kind, token, repository, login string, now time.Time) (messenger.ChatProposal, error)
	PurgeProposals(ctx context.Context, before time.Time) (int64, error)
	// LiveAskBinds are the bindings of the thread's open asks at now,
	// each with its tool and its choice: the tool park of a bound ask
	// reads them
	LiveAskBinds(ctx context.Context, repository, login string, conversation int64, now time.Time) ([]messenger.ChatProposal, error)
	// the threads (roadmap 239): one thread's row, the switch, the title,
	// the seen marker, and a queued row's landing in its place (263)
	Conversation(ctx context.Context, repository, login string, n int64) (messenger.ChatConversation, bool, error)
	OpenConversation(ctx context.Context, repository, login string, n int64) error
	RenameConversation(ctx context.Context, repository, login string, n int64, title string) (bool, error)
	// ModelTitle is the naming call's write (roadmap 304): the title
	// lands while the thread's is still derived, the head its first
	// message wrote, so a human's rename and the fixed titles win
	ModelTitle(ctx context.Context, repository, login string, n int64, title, derived string) (bool, error)
	MarkSeen(ctx context.Context, repository, login string, n int64) error
	// Clear old sweeps the thread's old rows from the human's view: the
	// marker rides the seen marker's table, the record keeps the rows
	MarkCleared(ctx context.Context, repository, login string, n int64) error
	// StartQueued lands queued row id in its place: the row takes the
	// next id, after every row of the turns before it, and is queued no
	// longer. It answers the landed row's new id, 0 when another turn
	// already landed it. RequeueChatMessage puts a landed row back to
	// the queue for the retry turn of a turn that read it and failed.
	StartQueued(ctx context.Context, repository, login string, id int64) (int64, error)
	RequeueChatMessage(ctx context.Context, repository, login string, id int64) error
	// ChatRowThread is the thread, its human and its number, that holds row
	// id of repository.
	ChatRowThread(ctx context.Context, repository string, id int64) (login string, conversation int64, ok bool, err error)
	// the inbox thread, made the first time it is asked for; the archive
	// and its restore; the hard delete, which answers the rows it took
	EnsureInbox(ctx context.Context, repository, login string) (int64, error)
	// the card's own thread (the card door): one per card, the first
	// caller binds it, every later caller gets the same one
	EnsureCardThread(ctx context.Context, repository, login, taskID string) (int64, error)
	CardThreadFor(ctx context.Context, repository, taskID string) (string, int64, bool, error)
	// CardThreads is CardThreadFor over many cards at once: one read of
	// the settle rule's bindings.
	CardThreads(ctx context.Context, repository string, ids []string) (map[string]messenger.CardThread, error)
	// the thread's own subscriptions (the timers concept): its watches of
	// cards and its one-shot timers, which the Waker wakes it on
	AddChatWatch(ctx context.Context, repository, login string, conversation int64, taskID string) error
	RemoveChatWatch(ctx context.Context, repository, login, taskID string) (bool, error)
	AddChatTimer(ctx context.Context, repository, login string, conversation int64, due time.Time, note, taskID, waitsFor string) (replaced string, err error)
	// DropHumanTimers takes the thread's timers that wait for the human,
	// whose turn a human's row starts (factoryd.PGStore.DropHumanTimers)
	DropHumanTimers(ctx context.Context, repository, login string, conversation int64) error
	ArchiveConversation(ctx context.Context, repository, login string, n int64, archived bool) (bool, error)
	// DeleteConversation also answers the ids of the thread's images, the
	// objects the caller sweeps; AbandonChatMessage withdraws one stored
	// message with its image rows — the rollback when an image of it
	// could not be stored — the ids answered the same way.
	DeleteConversation(ctx context.Context, repository, login string, n int64) (int64, []int64, error)
	AbandonChatMessage(ctx context.Context, repository, login string, conversation, id int64) ([]int64, error)
	// the intake switch (the chat header's): a closed intake stops
	// exactly the roadmap pull, every other filing still files
	SetChatIntake(ctx context.Context, repository string, closed bool, by string, at time.Time) error
	ChatIntakeClosed(ctx context.Context, repository string) (bool, error)
	// ChatIntake is the switch's full row: its state, who set it and
	// when, the board's line beside the switch.
	ChatIntake(ctx context.Context, repository string) (factoryd.IntakeRow, bool, error)
	// compaction: the summary a thread keeps, its newest call's tokens
	// since a time, and its calls' totals
	SaveSummary(ctx context.Context, repository, login string, n int64, s messenger.ThreadSummary) error
	ThreadTokens(ctx context.Context, thread string, since time.Time) (int, error)
	ThreadTotals(ctx context.Context, thread string) (int, float64, error)
}

// Notes is the projects' scratchpads (factoryd.PGStore): one per
// project, open to every thread of its chat, steering nothing (roadmap
// 239). PutNotes writes only when the scratchpad still hashes to base.
type Notes interface {
	Notes(ctx context.Context, repository string) (factoryd.Notes, error)
	PutNotes(ctx context.Context, repository, login, content, base string) (bool, error)
}

// Web is the chat's web door (factoryd.WebTools through the gateway): one
// search's findings and one fetched page, each on the chat task's account
// under the chat block's caps.
type Web interface {
	Search(ctx context.Context, taskID, query string, limit int) (string, error)
	Scrape(ctx context.Context, taskID, pageURL string) (string, error)
}

// Sessions is the console's logins (factoryd.PGStore's console_sessions):
// a row per session cookie, keyed by the SHA-256 hex of the cookie's id,
// so a login survives a restart of factoryd (roadmap 164). The access and
// refresh tokens travel to and from it encrypted by the console itself;
// the store never sees them in clear.
type Sessions interface {
	// SaveConsoleSession stores the row, replacing one of the same hash.
	SaveConsoleSession(ctx context.Context, sess factoryd.ConsoleSession) error
	// ConsoleSessionByHash reads the row of the hash; false when there is
	// none or it expired, an expired row deleted.
	ConsoleSessionByHash(ctx context.Context, hash string) (factoryd.ConsoleSession, bool, error)
	// DeleteConsoleSession removes the row of the hash (a logout).
	DeleteConsoleSession(ctx context.Context, hash string) error
	// TouchConsoleSession moves the row's last_seen to the store's now
	// when the row still says seenAt, the value the caller read; false
	// when it did not move. A row whose last_seen already moved since that
	// read is a row seen within the minute, so however many Console values
	// share the table, one minute moves the column at most once.
	TouchConsoleSession(ctx context.Context, hash string, seenAt time.Time) (bool, error)
	// UpdateConsoleSessionTokens stores the login's new tokens on every row
	// of the login.
	UpdateConsoleSessionTokens(ctx context.Context, login, access, refresh string, expiry time.Time) error
	// PurgeConsoleSessions deletes the rows expired before at.
	PurgeConsoleSessions(ctx context.Context, at time.Time) (int64, error)
}

// Mirrors are the projects' GitHub exports: their rows (factoryd.PGStore),
// which Mirror reads without the token and MirrorToken, the chat export's
// read, with it, and Forgejo's push mirrors through the projects token
// (factoryd.Forgejo).
type Mirrors interface {
	Mirror(ctx context.Context, project, direction string) (factoryd.Mirror, bool, error)
	MirrorToken(ctx context.Context, project, direction string) (factoryd.Mirror, bool, error)
	PutMirror(ctx context.Context, m factoryd.Mirror) error
	SetImportPR(ctx context.Context, project string, pr int64) error
	DeleteMirror(ctx context.Context, project, direction string) error
	PushMirrors(ctx context.Context, repo kernel.Repo) ([]forge.PushMirror, error)
	AddPushMirror(ctx context.Context, repo kernel.Repo, address, username, token string) error
	SyncPushMirrors(ctx context.Context, repo kernel.Repo) error
	DeletePushMirror(ctx context.Context, repo kernel.Repo, name string) error
	ClearGitHubFailures(ctx context.Context, repository string) error
}

// Routines are the projects' routines (upkeep.Routines, roadmap 267),
// each named by its project's name and its own; a project's board shows
// policy.yaml's template pass too. A routine the project does not run is
// factoryd.ErrNotFound.
type Routines interface {
	// Views are the project's routines as its board shows them.
	Views(ctx context.Context, project string) ([]upkeep.RoutineView, error)
	// Runs are the routine's last limit runs, newest first.
	Runs(ctx context.Context, project, routine string, limit int) ([]kernel.RoutineRun, error)
	// RunOfTask is the run that filed the task.
	RunOfTask(ctx context.Context, taskID string) (kernel.RoutineRun, bool, error)
	// Skip sets the routine's Skip once for by, or with skip false
	// clears it.
	Skip(ctx context.Context, project, routine string, skip bool, by string) error
	// NeedsMe sets the routine's live side for by: true waits on a
	// person, false runs on its own, nil follows the config's files.
	NeedsMe(ctx context.Context, project, routine string, needsMe *bool, by string) error
	// RunNow starts a run due now and returns before its outcome.
	RunNow(ctx context.Context, project, routine string) error
}
