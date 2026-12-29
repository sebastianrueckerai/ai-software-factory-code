package kernel

import "github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"

// SourceChainRepair is the source of the repair card the chain poller
// files for a required context, such as a deploy's, that is red on a head whose
// runs are green. A red run is a red main (SourceMainFix).
const SourceChainRepair = "chain-repair"

// SourceChainStall is the source of the stall card, the stall ladder's
// human step: a stall is operational, a person's call.
const SourceChainStall = "chain-stall"

// SourceDelegate is the source of a card a running agent filed with the
// delegate tool (roadmap 222, item 6): a small direct card on the cheap
// rung, a child of the caller's card, which it depends on.
const SourceDelegate = "delegate"

// SourceChatBudget is the source of the human-lane task filed when a
// project's chat budget is spent.
const SourceChatBudget = "chat_budget"

// SourceFreezeCard is the source of the human-lane card the freeze watcher
// files for a frozen model class.
const SourceFreezeCard = "provider_freeze"

// SourceMonthCap is the source of the human-lane task filed when the month
// cap is reached.
const SourceMonthCap = "month_cap"

// SourceProviderOutage is the source of the human-lane card factoryd files
// when the model provider keeps refusing the project agent's calls.
const SourceProviderOutage = "provider_outage"

// SourceAnswerRepair is the human repair card of a typed step no human
// waits on, filed when no rung of its answer ladder gave an answer of its
// shape (FileAnswerRepair): the step's fallback stands meanwhile.
const SourceAnswerRepair = "answer-repair"

// SourceReadGate is the source of the human-lane card factoryd files when
// a project's gate answers yes to a question of its proof after a
// reconcile: it reads another project, reads a Secret or writes.
const SourceReadGate = "read-gate"

// The sources of a card filed from outside: SourceWebhook an issue
// labelled in Forgejo, by a human or the chat, SourceAPI the intake API's
// POST /tasks.
const (
	SourceWebhook = "webhook"
	SourceAPI     = "api"
)

// The sources of a pull request factoryd opened outside any card's
// workflow (roadmap 187): each becomes a card of its own through
// FileFactoryPRTask, so the chat, the board and the merge rule cover it.
const (
	// SourceGitHubSync is a Sync from GitHub pull request (Registrar.GitHubSync).
	SourceGitHubSync = "github-sync"
	// SourceSchemaCopy is a schema copy pull request (SchemaCopies).
	SourceSchemaCopy = "schema-copy"
	// SourceTemplateUpdate is a template update pull request (TemplateUpdates).
	SourceTemplateUpdate = "template-update"
	// SourceRulesSwitch is the pull request that switches structure rules
	// off for a plan, its parent, in the project's rule file: the plan's
	// cards wait on it.
	SourceRulesSwitch = "rules-switch"
)

// SourceAlert is the source of a task filed from a SigNoz alert.
const SourceAlert = "alert"

// SourceArchitect is the source of the root card of a plan the architect
// started and of the card of the architect's audit at a plan's end.
const SourceArchitect = "architect"

// SourceRulesStuck is the human card of a plan's structure rules that the
// factory cannot switch by itself: a switch that does not merge, or an
// audit that ended three times with the rules still off.
const SourceRulesStuck = "rules-stuck"

// SourceRework is the source of a card of rework: the architect's audit at
// a plan's end asks for it, or a later review round found faults that did
// not hold the merge.
const SourceRework = "rework"

// SourceChat is the source of a human-lane card the chat's agent filed
// as its escalation (roadmap 239).
const SourceChat = "chat"

// SourcePlatformDeaths is the source of the human-lane card factoryd files
// when the platform ends sessions again and again.
const SourcePlatformDeaths = "platform_deaths"

// SourceConfig is the source of a task filed for a refused configuration
// commit.
const SourceConfig = "config"

// The backstop of the cheap merge turn (roadmap 222, item 4): a red push
// run of main pauses the merge queue of its project, whichever it is, and re-runs each failed job
// once through Forgejo's job rerun API, so a flake (main's run 3176: the
// build cache unreachable for seconds) files nothing. A re-run red too, or
// one Forgejo refuses, files the repair card, whose agent fixes main
// forward or reverts the commit that broke it. A repair card that ends
// without a merge, or merges while main stays red, files the red main
// card, whose case climbs the ladder and whose answer may file a new
// repair card. A repair card that cannot start files one too. No time bound ends the pause and nothing reverts by itself.
// A red whose every failed job lost its runner (killed, shut down, or its
// docker daemon restarted) is no commit's fault: its card is the human one
// to re-run it. The next green run of main ends the pause and the pause's
// card, unless the card's own merge made main green, then wakes the
// queue's heads. SourceRevert is the source of a plan's revert card.
const (
	SourceMainFix = policy.SourceMainFix
	SourceRerun   = "rerun"
	SourceRevert  = "revert"
	// SourceStillRed is the red main card: the human card of a pause whose
	// repair card ended or merged while main stayed red (stillRed).
	SourceStillRed = "still-red"
	// SourceGroupRevert is the agent card of a plan's group revert whose
	// plain git revert conflicts (RevertGroup).
	SourceGroupRevert = "group-revert"
)

// SourceProductionHeld is the source of the human card that asks what to
// do about held production.
const SourceProductionHeld = "production-held"

// SourceRoll is the source of a roll task: factoryd writes its
// one commit, the digest bump under k8s/, and no agent session runs.
const SourceRoll = "roll"

// SourceRollRefused is the human card of a commit whose images the roller
// refused unsigned (roadmap 46).
const SourceRollRefused = "roll-refused"

// SourceRollFailed is the human card of the roll ladder's end: rolls
// failed past their bound since the last merged one. factoryd asks, and
// the project agent wakes to attach its analysis.
const SourceRollFailed = "roll-failed"

// SourceRoutine is the source of a card a routine's run files.
const SourceRoutine = "routine"

// SourceBump is the source of an update card: one unit's move to one
// version, filed by a run of a routine of pass update. The factory makes
// the move at the card's start, and a session works on it only when the
// move's checks stay red. The push rules keep its sessions off the pin
// files (RefusePinChange). The one human it waits for is the one whose project
// keeps the merge approval; any other stop that would face one closes it
// (CloseUpdateCard).
const SourceBump = "bump"

// SourcePart is the source of the update card of a project with parts: one
// part's move to the versions of the upstream lists, which the factory
// opens, merges and judges (taskflow.part). No session works on it, and it
// is in flight until its judgment.
const SourcePart = "part"

// IsUpdate reports whether a card of source is an update card, of a unit of
// pinned versions or of a part of the cluster.
func IsUpdate(source string) bool { return source == SourceBump || source == SourcePart }

// SourceCanary is the source of the small card the factory files on project
// CanaryProject to prove that sessions, gates and merges work. Only the
// factory's own code files a card of it.
const SourceCanary = "canary"

// CanaryProject is the project the canary cards run on, and as every project
// of the factory its own organisation: its repository is canary/canary.
const CanaryProject = "canary"

// Report tasks are sessions of a report class in report mode
// on their parent's issue: the read token only, no push, the last message
// kept on the task. SourceScreening reads an issue before the coder
// starts; SourceProver writes a plan's blind proofs on main. SourceSizing
// is the source of the sizing sessions that ran before the sizing became
// a label step: no task is opened with it, and its rows stay report
// tasks.
const (
	SourceScreening = "screening"
	SourceProver    = "prover"
	SourceSizing    = "sizing"
)

// SourcePlan is a card a plan filed; its parent is the plan task.
const SourcePlan = "plan"

// SourceImageRemoval is the source of the card that removes an image no
// card ran on for unusedFor.
const SourceImageRemoval = "image_removal"

// SourceSuccessor is a card a stuck card closed into, carrying the patch
// and the findings: it continues the old card's branch, or starts from
// main's tip when the old card has none.
const SourceSuccessor = "successor"

// FactoryDecider is decided_by for the factory's own decisions.
const FactoryDecider = "factoryd"

// CheckinDecider is the actor of rung 1, the check-in judging a case.
const CheckinDecider = "checkin"

// ArchitectDecider is the actor of the architect's step on a case of a
// broken structure rule.
const ArchitectDecider = "architect"

// AgentDecider resolves an alert the project agent judged for the human
// at the autonomous level.
const AgentDecider = "agent"

// The origins of a replan: a person's, the cut of a running card, or the
// turn of a plan's next stage once its running stage is done.
const (
	ReplanPerson = "person"
	ReplanCut    = "cut"
	ReplanStage  = "stage"
)

// WorkflowID is a task's workflow id: Temporal refuses a second start for
// the same task, so no application code has to.
func WorkflowID(taskID string) string { return "task-" + taskID }

// GroupOpenings is each plan's opening, the first merge into main of a card of
// it, a successor's that carries a key among them: per child its earliest
// pull_request_merged row, else its finish when it holds its own merge
// commit, reverted children and those off main (Task.OffMain) out; of the
// children one merge commit brought, a stage's, the last; and the plan's
// earliest of those.
// OpenGroups and the group-open panel read it.
const GroupOpenings = `SELECT plan, repository, min(merged) AS first_merge FROM (
	SELECT plan, repository, max(merged) AS merged FROM (
		SELECT c.parent_task AS plan, c.repository, COALESCE(NULLIF(c.merge_commit, ''), c.id) AS brought,
			COALESCE(min(e.at), min(c.finished_at) FILTER (WHERE c.merge_commit <> '')) AS merged
		FROM tasks c
		LEFT JOIN events e ON e.task_id = c.id AND e.kind = 'pull_request_merged'
		WHERE ` + PlanCardRow + ` AND c.plan_key IS NOT NULL AND (c.merge_commit <> '' OR e.id IS NOT NULL) AND c.reverted_at IS NULL
			AND (c.base = '` + MainBranch + `' OR c.integration)
		GROUP BY c.parent_task, c.repository, c.id
	) child GROUP BY plan, repository, brought
	) merge GROUP BY plan, repository`

// IsPlanCard reports whether card t is its key's card in its parent plan: a
// card the plan filed, or the successor of one, which carries its key. Its
// replan is its plan's, and it never turns plan-track.
func IsPlanCard(t Task) bool {
	return t.Parent != "" && (t.Source == SourcePlan || t.Source == SourceSuccessor && t.PlanKey != "")
}

// PlanCardRow is the SQL of Task.PlanCard for a row c: a card its plan
// filed, or the successor that carries a key.
const PlanCardRow = `(c.source = 'plan' OR c.source = 'successor' AND c.plan_key IS NOT NULL)`

// ChatUser is the project agent's own Forgejo user in every turn no human
// started, and the approver of every approval the agent decides: a write
// collaborator on the project's repository, on none of main's whitelists,
// so the trust gate hears it as a writer, it can neither push to main nor
// merge, and no Forgejo review of its counts. The merge gate's review
// carries an approval the agent decided, on the merge rule auto only.
// A leaked chat token can push any branch but main carrying a workflow
// that Forgejo runs with the repository's Actions secrets, and can post
// commit statuses that the checks trust. factory-merge, factory-gate and
// every human writer hold the same two powers.
const ChatUser = "factory-chat"

// The roles of a plan's cards.
const (
	RoleFoundation  = "foundation"
	RoleFeature     = "feature"
	RoleIntegration = "integration"
)
