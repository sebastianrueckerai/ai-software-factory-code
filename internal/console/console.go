// Package console is the human's view of the factory at
// console.aisoftwarefactory.world (task 54): Forgejo OAuth2 login for the
// projects' writers, the board, new tasks filed as the human, the
// human's answers to escalations, approvals, and the agent resources. It is served by factoryd on its own port;
// every Forgejo write goes out with the logged-in human's token.
package console

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"html/template"
	"io/fs"
	"log"
	"net/http"
	"slices"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/roll"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/telemetry"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

// build names the page's code, the templates and the static files: a page
// whose build is not the stream's was served before a deploy and loads
// itself anew.
var build = func() string {
	h := sha256.New()
	for _, fsys := range []fs.FS{templateFS, staticFS} {
		err := fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			b, err := fs.ReadFile(fsys, path)
			h.Write([]byte(path)) // #nosec G104 -- a hash.Hash never fails a write
			h.Write(b)            // #nosec G104 -- as above
			return err
		})
		if err != nil {
			panic(err) // the embedded files are readable
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
}()

// Scopes are requested on every authorization: an authorization without an
// explicit scope yields a token with the user's full power, instance admin
// included (research-stage7-forgejo Q1). Forgejo fixes a grant's scope at
// the first authorization per user and app, so this list only grows with a
// new app registration.
const Scopes = "read:user write:repository write:issue"

const (
	sessionCookie = "__Host-console"
	loginCookie   = "__Host-console-login"
	sessionTTL    = 12 * time.Hour
	loginTTL      = 10 * time.Minute
	writersTTL    = time.Minute
	writersStale  = 5 * time.Minute // a failed refresh serves the last list this long
	finishedSince = 7 * 24 * time.Hour
)

// Tasks is the task state the board reads.
type Tasks interface {
	Task(ctx context.Context, id string) (kernel.Task, bool, error)
	// TaskStatuses reads many cards' statuses at once, keyed by id: a
	// card with no row gets no entry.
	TaskStatuses(ctx context.Context, ids []string) (map[string]string, error)
	// ParentEnds reads, keyed by id, the end time of each card's parent
	// in a final state; a card whose parent still runs gets no entry.
	ParentEnds(ctx context.Context, ids []string) (map[string]time.Time, error)
	// TaskByIssue is repository's card of issue number issue.
	TaskByIssue(ctx context.Context, repository string, issue int64) (kernel.Task, bool, error)
	// BoardTasks lists repository's open tasks, each with its latest
	// escalation's reason.
	BoardTasks(ctx context.Context, repository string) ([]cardfaces.BoardTask, error)
	// FinishedTasks lists the page of a project's finished cards q asks
	// for, and how many the read leaves from the page on.
	FinishedTasks(ctx context.Context, q factoryd.FinishedQuery) ([]cardfaces.BoardTask, int, error)
	// BoardTask is task id as BoardTasks reads it, listed there or not.
	BoardTask(ctx context.Context, id string) (cardfaces.BoardTask, bool, error)
	// ChainFacts reads the chain behind repository's pull request pr
	// (C38): its carry run, the head of main with the stall ladder, the
	// newest green run, and the chain's acting cards.
	ChainFacts(ctx context.Context, repository string, pr int64) (factoryd.ChainFacts, error)
	// PlanRevision is revision n of plan task id's plan, the newest for 0.
	PlanRevision(ctx context.Context, id string, n int) (plans.PlanRevision, bool, error)
	// PlanQuestions are revision's questions of plan task id, in order.
	PlanQuestions(ctx context.Context, id string, revision int) ([]plans.PlanQuestion, error)
	// PlanIntent is plan task id's intent: a human's own words, in order.
	PlanIntent(ctx context.Context, id string) ([]plans.IntentEntry, error)
	// AddPlanIntent adds a human's words to plan task id's intent.
	AddPlanIntent(ctx context.Context, id string, e plans.IntentEntry) (seq int, added bool, err error)
	// PlanProofs are plan task id's blind proofs, every round's, in idx
	// order; a round's rows carry its number.
	PlanProofs(ctx context.Context, id string) ([]gateresults.PlanProof, error)
	// PlanRound is what the planner round that wrote revision of plan task
	// id cost (factoryd's PlanRound).
	PlanRound(ctx context.Context, id string, revision int) (cardfaces.PlanRound, error)
	// PlanCards are the cards plan task plan filed.
	PlanCards(ctx context.Context, plan string) ([]kernel.Task, error)
	// OpenPlans are repository's plans without a plan_closed row
	// (factoryd's OpenPlans).
	OpenPlans(ctx context.Context, repository string) ([]kernel.Task, error)
	// PlanDelivered says whether every card plan filed is delivered —
	// done, merged or closed, or cut into a successor that is — and the
	// first card that is not (factoryd.PlanDelivered).
	PlanDelivered(ctx context.Context, plan string) (bool, kernel.Task, error)
	// PlanMerged says whether a card of plan holds an unreverted merge.
	PlanMerged(ctx context.Context, plan string) (bool, error)
	// PlanClosed says whether plan has its plan_closed row.
	PlanClosed(ctx context.Context, plan string) (at time.Time, closed bool, err error)
	// CriteriaVerdicts are task's criteria verdict rows (the spec-intake
	// concept, pieces 7 and 8), every source's, in criterion order.
	CriteriaVerdicts(ctx context.Context, taskID string) ([]gateresults.CriterionVerdict, error)
	// Dependencies are the tasks task id depends on, those it waits for
	// first; Dependents those that depend on it.
	Dependencies(ctx context.Context, id string) ([]plans.Dependency, error)
	Dependents(ctx context.Context, id string) ([]plans.Dependency, error)
	// RollCarries are the cards the requests of roll task id carry.
	RollCarries(ctx context.Context, id string) ([]kernel.Task, error)
	// SetBrief stores task id's why line, summary and unchecked mark.
	SetBrief(ctx context.Context, id, why, summary string, unchecked bool) error
	// MarkChatFiled gives the card of repository's issue its chat
	// filing's marks and why line once the card_filed row is recorded:
	// the intake may have made the card before the row.
	MarkChatFiled(ctx context.Context, repository string, issue int64, why string) error
	// SetTaskAccent is a writer's colour label on task id; "" removes it.
	SetTaskAccent(ctx context.Context, id, accent string) error
	// SetObjective is task id's objective after a writer edited its issue.
	SetObjective(ctx context.Context, id, objective string) error
	// RaiseTaskBudget raises task id's budget_eur by eur in one
	// transaction and answers the budget before and after the raise;
	// ErrNotFound when there is no such task.
	RaiseTaskBudget(ctx context.Context, id string, eur float64) (from, to float64, err error)
	// AddTaskDeps and RemoveTaskDeps make task id depend on the tasks
	// dependsOn, or no longer.
	AddTaskDeps(ctx context.Context, id string, dependsOn []string) error
	RemoveTaskDeps(ctx context.Context, id string, dependsOn []string) error
	// CountAdmitted and CountQueue count the project's work slots and
	// its unstarted filings, the ready check's room (roadmap 239).
	CountAdmitted(ctx context.Context, repository string) (int, error)
	CountQueue(ctx context.Context, repository string) (int, error)
	// RoadmapHolder is the card (id, status, issue) that holds repository's
	// docs/roadmap.md item, open or done; false when none does. A closed or
	// failed card of the issue refile (the `refile_of` field of its card block) does not
	// hold it.
	RoadmapHolder(ctx context.Context, repository string, item int, refile int64) (kernel.Task, bool, error)
	// IntakeRefusals are the reasons the intake made no card for issue.
	IntakeRefusals(ctx context.Context, repository string, issue int64) ([]factoryd.IntakeRefusal, error)
	// ProjectImageParks are the parks of project's cards that wait for an
	// image, the oldest first, each with its tool card's issue.
	ProjectImageParks(ctx context.Context, project string) ([]activityio.ImagePark, error)
}

// Config wires the console. ForgejoURL serves the code exchange and API
// calls (in-cluster); ForgejoPublicURL is what browsers are sent to.
type Config struct {
	// Scrub masks the boot secrets in every text a refusal builds from an
	// error; nil masks only what the generic rules find.
	Scrub            *redact.Scrubber
	PublicURL        string // https://console.aisoftwarefactory.world
	ForgejoURL       string
	ForgejoPublicURL string
	ClientID         string
	ClientSecret     string
	// SessionKey signs the login cookie (HMAC-SHA256), at least 32 bytes.
	SessionKey []byte
	// Sessions keeps the console's logins across a restart of factoryd:
	// the rows of console_sessions (factoryd.PGStore). Without it nobody
	// can be logged in.
	Sessions Sessions
	Tasks    Tasks
	// Writers are each project's writers by repository, and own is the
	// factory's own code project's repository (the one deploying into
	// factoryd's namespace): a writer of any project may log in, a writer
	// of own also reaches the factory-level pages.
	Writers func(ctx context.Context) (own string, writers map[string][]string, err error)
	// Writes reports whether user writes repository's code on Forgejo
	// (intake.Intake.Writes), for a project of any agents: what a write
	// action on its cards needs.
	Writes    func(ctx context.Context, repository, user string) (bool, error)
	Timelines objects.ObjectStore
	Policies  Policies
	Costs     Costs
	// Dependencies reads the factory's own dependency health for the
	// status line's red dot and the panel's list (roadmap 299).
	Dependencies Dependencies
	// Receipts reads the merged tasks' receipts (factoryd.PGStore) for
	// the drawer's receipt tab; nil seats nothing and every drawer's
	// receipt tab shows its empty state.
	Receipts Receipts
	// PoolDrawn is what repository's cards drew from the escalation pool
	// in the UTC month of month (factoryd.PGStore.PoolDrawn): the pool
	// line's figures. New refuses a Config without it.
	PoolDrawn func(ctx context.Context, repository string, month time.Time) (policy.Draw, error)
	// ConfigRepo is the infra repository's web URL and ConfigDir the
	// configuration tree's directory in it, where every change is made.
	ConfigRepo   string
	ConfigDir    string
	Approvals    Approvals
	ApproveMerge MergeApprover
	// CheckMerge refuses an approval before any review is posted
	// (factoryd.CheckMergeApproval).
	CheckMerge func(ctx context.Context, taskID string, pin int64, approver string) error
	// RerunChecks and CloseFactoryPR decide a factory pull request card's
	// merge request as a human's re-run of its red checks or close with
	// their words (factoryd.RerunFactoryChecks, factoryd.CloseFactoryPR).
	RerunChecks    MergeApprover
	CloseFactoryPR FactoryCloser
	Resources      Resources
	Alerts         Alerts
	// Caps restarts a cap's count and reads the restarts
	// (factoryd.PGStore); nil refuses the reset forms with 503.
	Caps interface {
		ResetCap(ctx context.Context, cap, repository, login string, seen int64) (policy.CapReset, error)
		CapResets(ctx context.Context, from, to time.Time) ([]policy.CapReset, error)
		NewestCapReset(ctx context.Context, cap, repository string, at time.Time) (*policy.CapReset, error)
	}
	// WakeCapWaits signals every card that waits on a cap to check at once,
	// for why, what it runs for (freeze.CapWaits.Wake).
	WakeCapWaits func(ctx context.Context, why string) error
	// Backstop reads LiteLLM's own budget, the cap under the factory's
	// (factoryd.LiteLLMAdmin.ProxyBudget).
	Backstop func(context.Context) (factoryd.Backstop, error)
	// DeploymentHealth reads a Deployment of the project's namespaces
	// (factoryd.DeploymentHealthText); its refusals are
	// *factoryd.HealthRefusal.
	DeploymentHealth func(ctx context.Context, p kernel.Project, deployment, namespace string) (string, error)
	// Inspect runs one read-only shell command of the project in a pod
	// beside its gate (factoryd.Inspect); a refusal is *factoryd.HealthRefusal
	// or factoryd.ErrInspectBusy.
	Inspect func(ctx context.Context, p kernel.Project, command string) (string, error)
	// ClusterFacts reads what the cluster did to a session of card taskID,
	// or, with no session, the incidents between since and until
	// (factoryd.ClusterFactsReader.Text), leaving out the session's last command
	// and its lines for the next session when hideCommand; its refusals are *factoryd.FactsRefusal.
	ClusterFacts func(ctx context.Context, taskID, sessionID string, since, until time.Time, hideCommand bool) (string, error)
	Projects     Projects
	// Events records what the human's buttons did and answers a project's
	// feed (factoryd.PGStore).
	Events Events
	// Figures answers a project's metrics page (factoryd.PGStore.Metrics).
	Figures Metrics
	// CodeStats answers the chat's code_stats tool (codehealth.Store).
	CodeStats CodeStats
	// Bus is the in-process event broadcaster: the stream subscribes to it
	// so every Record fans out without polling the table (factoryd.EventBus).
	Bus *factoryd.EventBus
	// AnswerPlan signals a plan task's workflow with a writer's answer to
	// one question of the revision that waits for its answers, the
	// confirmation's decision with its findings (factoryd.AnswerPlan).
	AnswerPlan func(ctx context.Context, taskID string, revision, idx int, decision, answer, by string) error
	// AnswerPlanQuestions signals a plan task's workflow with every answer
	// of one turn at once (factoryd.AnswerPlanQuestions).
	AnswerPlanQuestions func(ctx context.Context, taskID string, revision int, answers []factoryd.PlanAnswer, by string) error
	// AnswerLabel is the intent check's label of the project agent's answer
	// to question q of a plan's revision, by its choice's number or for 0 by
	// its own words, judged false for a plan with no human's words to compare with (factoryd's Runner).
	// New refuses a Config without it.
	AnswerLabel func(ctx context.Context, taskID string, revision int, q plans.PlanQuestion, choice int, answer string) (label string, judged bool, err error)
	// DecideHoldout stores a writer's okay or drop of one proposed
	// hold-out of a plan's newest revision, or a human's drop of a kept
	// one, with its reason (factoryd.DecideHoldout).
	DecideHoldout func(ctx context.Context, taskID string, round, idx int, verb, reason string, human bool) error
	// GrantCriteria records an approver's grant of one more bounded card
	// for a plan's open criteria (factoryd.GrantCriteria). DecideCriterion
	// records their met on one human criterion, or their waiver of any
	// one, with their words (factoryd.DecideCriterion).
	GrantCriteria   func(ctx context.Context, id, by string, approval int64) (int, error)
	DecideCriterion func(ctx context.Context, id, cid, verdict, by, reason string) error
	// CheckClosePlan refuses a CloseHeldPlan that would be refused, without
	// writing (Runner.CheckClosePlan).
	CheckClosePlan func(ctx context.Context, id, by, note string, approver bool) error
	// CloseHeldPlan waives every open criterion of plan id at rest (done,
	// failed or closed) with the note, ends its criteria asks and, once
	// every card is final, records its plan_closed, in one write. It answers
	// how many it waived, the words its issue hears and whether it holds a
	// merge (Runner.CloseHeldPlan); approver says by is one.
	CloseHeldPlan func(ctx context.Context, id, by, note string, approver bool) (waived int, words string, merged bool, err error)
	// ConfirmDeliveredCriteria meets every open criterion of plan id on
	// the human's line (factoryd.ConfirmDeliveredCriteria); a card of the
	// plan not done, merged or closed is factoryd.ErrChildOpen, an empty
	// line beside a closed card factoryd.ErrNoEvidence.
	ConfirmDeliveredCriteria func(ctx context.Context, id, by, line string) (int, error)
	// RetryCard files failed card taskID again for by and returns the
	// replacement's issue (factoryd's Runner.RetryCard): a refusal is
	// factoryd.ErrNoRetry.
	RetryCard func(ctx context.Context, taskID, by string) (int64, error)
	// GoCard files human card taskID's work as an agent card for by and
	// returns its issue (factoryd's Runner.Go): the go of a card that
	// waits on a person. A refusal is factoryd.ErrNoGo.
	GoCard func(ctx context.Context, taskID, by string, to factoryd.Handover) (string, error)
	// HoldCard puts card taskID on hold for by until a human releases it or
	// release ("" for none) ends done or merged, and stops a running card's
	// live session; ReleaseCardHold ends its hold and wakes it (factoryd's
	// Runner.HoldCard and Runner.ReleaseCardHold). Not held, or false: the
	// card is in no state to take a hold, or holds none.
	HoldCard        func(ctx context.Context, taskID, release, reason, by string) (factoryd.HoldResult, error)
	ReleaseCardHold func(ctx context.Context, taskID string) (bool, error)
	// RequestImage puts by's ask in the chat of repository for tool, for
	// need, on the tool card of image, else of one named after the tool
	// (factoryd's Runner.RequestImage): the card, its image and whether
	// the ask filed it or joined it. admit judges a filing by the card's
	// title before it is filed, its error the answer; a refusal of
	// factoryd's is factoryd.ErrImageRequest. nil offers the project
	// agent no request_image.
	RequestImage func(ctx context.Context, repository, tool, need, image, by string, admit func(title string) error) (factoryd.ImageAsk, error)
	// CloseCard ends card taskID, which has no issue, closed for by
	// (factoryd's Intake.CloseCard).
	CloseCard func(ctx context.Context, taskID, by string) error
	// RecordCloseAnswer records by's Close of card taskID with note ahead
	// of the close, so the card's end says why however soon it comes, and
	// answers the record's id; DropCloseAnswer deletes the record of a close
	// that failed (factoryd's Intake.RecordCloseAnswer and DropCloseAnswer).
	RecordCloseAnswer func(ctx context.Context, taskID, by, note string) (int64, error)
	DropCloseAnswer   func(ctx context.Context, id int64) error
	// DismissStall is a chain stall card's answer on its commit sha
	// (PGStore.DismissChainStall): the stall dismissed for by until the head
	// changes; a head that moved on from sha or concluded refuses
	// (factoryd.ErrStallGone).
	DismissStall func(ctx context.Context, repository, sha, by string) error
	// RetryRoll is the failed-roll card's retry (roll.RetryRoll): the
	// failed roll requests of the card's repository go and the card's issue
	// closes as factoryd's own.
	RetryRoll func(ctx context.Context, card kernel.Task) error
	// Replan sends card taskID, or the plan it belongs to, back to the
	// planner for by with comment saying why (factoryd's Runner.Replan),
	// and answers the note for the person; a card or plan that takes no
	// replan answers factoryd.ErrNoReplan.
	Replan func(ctx context.Context, taskID, by, comment string, offMain bool) (string, error)
	// StageEnd is how the running stage of plan t ends while the factory's
	// own next step on it is still to come (factoryd's Runner.StageEnd).
	StageEnd func(ctx context.Context, t kernel.Task) (factoryd.StageEnd, error)
	// Hold is what holds repository's production now (factoryd's
	// ReleaseKeeper.Hold); nil shows no hold line.
	Hold func(ctx context.Context, repository string) (roll.Hold, error)
	// MainCommit is main's newest push commit of repository, "" without a
	// push run (factoryd's ReleaseKeeper.MainCommit): the panel compares a
	// standing Deploy now with it.
	MainCommit func(ctx context.Context, repository string) (string, error)
	// DeployNow releases main of a held repository to production for by,
	// decided by decider, and answers the commit (ReleaseKeeper.DeployNow);
	// a free production answers factoryd.ErrNotHeld.
	DeployNow func(ctx context.Context, repository, by, via, decider string) (string, error)
	// Act answers a card's case (factoryd's Runner.Act): every answer,
	// room and close of a card goes through it. A refusal is factoryd.ErrActRefused. New refuses a
	// Config without it.
	Act func(ctx context.Context, in factoryd.ActInput) (factoryd.ActResult, error)
	// RoomFacts are the facts a card's room is worked out from
	// (factoryd's Runner.RoomFacts): its record's, its agent-time cap, the
	// floor of its next session and the project's money left this month.
	// New refuses a Config without it.
	RoomFacts func(ctx context.Context, t kernel.Task) (cases.CaseFacts, error)
	// InfraRepo is the infra repository (owner/name), where the new-project
	// button files its pull request; InfraToken reads its pull requests
	// (factoryd's forgejo-config token).
	InfraRepo  kernel.Repo
	InfraToken string
	// ApproveInfra approves infra's pull request number at head as the gate
	// (forge.ApproveOwn): a human's change whose file the console checked and
	// committed itself, since Forgejo counts no approval of an own pull request.
	ApproveInfra func(ctx context.Context, number int64, head, body string) error
	// ChatToken is p's chat token (factoryd.ChatUser's, Forgejo.Access's
	// Chat): every Forgejo call of a wake goes out with it; "" or nil
	// refuses the wake.
	ChatToken func(p kernel.Project) string
	// FileChatBudgetCard opens the human card of project p's chat task
	// once its budget is spent (factoryd.ChatBudgetCards.File); nil files
	// none.
	FileChatBudgetCard func(ctx context.Context, p kernel.Project, chat kernel.Task) error
	// CheckChatBudgetCards closes the chat budget cards a raise lifted
	// (factoryd.ChatBudgetCards.Check), so a raise closes its card with
	// the press; nil leaves the close to factoryd's minute loop.
	CheckChatBudgetCards func(ctx context.Context, now time.Time) error
	// DocsToken is the docs writer's Forgejo token, which write_doc
	// commits documents with (FORGEJO_DOCS_TOKEN); empty: no chat writes
	// documents.
	DocsToken string
	// CheckProject judges projects/<name>.yaml with file's text the
	// loader's way against the tree at infra's head
	// (projects.CheckProjectFile): the refusal's lines, none when it
	// passes; err when the tree could not be read.
	CheckProject func(ctx context.Context, name string, file []byte) (refused []string, err error)
	// CheckChange judges the tree at infra's head with changes made, each
	// a path under the configuration directory to its new content, nil
	// deleting the file, the loader's way (factoryd.CheckChange): the
	// refusal's lines, none when it passes; err when the tree could not
	// be read.
	CheckChange func(ctx context.Context, changes map[string][]byte) (refused []string, err error)
	// PolicyReload loads the policy at infra's head now, after a project
	// file's merge, so the change is in force when the write answers
	// instead of at the loader's next pass; nil skips it.
	PolicyReload func(ctx context.Context) error
	// MainExists reports whether a project's repository has main.
	MainExists func(ctx context.Context, repo kernel.Repo) (bool, error)
	// ReconcileError is Registrar.ReconcileError: why the project's last
	// reconcile failed, "" when it was clean.
	ReconcileError func(name string) string
	// Kustomization reads the Flux Kustomization name in namespace
	// (factoryd's InClusterKube.KustomizationState); factoryd.ErrNotFound
	// when there is none. nil shows no environment's deploy state.
	Kustomization func(ctx context.Context, namespace, name string) (kube.FluxState, error)
	HTTP          *http.Client // nil = 15 s timeout
	// Metrics counts the verdict clicks (factory.human.intervention); nil
	// counts none.
	Metrics *telemetry.Metrics
	// Steer hands a writer's message to a task's running session
	// (factoryd's Runner.MessageSession); nil offers the project agent no
	// steer.
	Steer func(ctx context.Context, taskID, user, text string) error
	// KeepMessage keeps a writer's message for the next session of a task
	// none of whose sessions runs (factoryd's Runner.KeepMessage); a
	// console with Steer has it.
	KeepMessage func(ctx context.Context, taskID, user, text string) error
	// SessionBriefs are the texts each session of a card got (the task
	// store's SessionBriefs); nil shows none.
	SessionBriefs func(ctx context.Context, taskID string) ([]factoryd.SessionBrief, error)
	// CardDigest is a card's digest (factoryd's Runner.CardDigest), which
	// the card read leads with; CardStep one step of it in full, a step
	// the digest lacks cardfaces.ErrNoStep naming cardRead
	// (Runner.CardStep); BoardDigest a project's board in a few lines
	// (Runner.BoardDigest). New refuses a Config without any of them.
	CardDigest  func(ctx context.Context, taskID string) (carddigest.CardDigest, error)
	CardStep    func(ctx context.Context, taskID string, n int, cardRead string, transcript cardfaces.TranscriptPointer) (string, error)
	BoardDigest func(ctx context.Context, repository string) (cardfaces.BoardDigest, error)
	// OpenCasesOf are a card's open and at_human cases, oldest first, and
	// CaseSteps a case's steps, oldest first (factoryd's PGStore): the
	// drawer's fold of the card's life lists its open cases' steps. New
	// refuses a Config without either.
	OpenCasesOf func(ctx context.Context, taskID string) ([]cases.Case, error)
	CaseSteps   func(ctx context.Context, caseID int64) ([]cases.CaseStep, error)
	// CasesOf are every case of a card, oldest first (factoryd's PGStore):
	// a reply that names a card is refused once when a human answered one
	// of its cases after the turn last read it. Nil checks none.
	CasesOf func(ctx context.Context, taskID string) ([]cases.Case, error)
	// CaseDesk is a repository's live cases with their steps, newest asks
	// and last answers (factoryd's PGStore): Needs you shows each card
	// that holds a case at the human as one row. New refuses a Config
	// without it.
	CaseDesk func(ctx context.Context, repository string) (factoryd.CaseDesk, error)
	// CaseByID is case id, factoryd.ErrNotFound for none (factoryd's
	// PGStore): an answer naming no live case of its card says what the
	// number is. New refuses a Config without it.
	CaseByID func(ctx context.Context, id int64) (cases.Case, error)
	// RungTwoChoices are the choices of case id's human card that the
	// factory agent may take and those a human alone takes (factoryd's
	// Runner). New refuses a Config without it.
	RungTwoChoices func(ctx context.Context, id int64) (takes, humans []cases.QuestionChoice, err error)
	// NewestAskCase is the case an answer on a card ends: its newest live
	// case, those whose own door answers them (a merge, a plan question)
	// aside, the zero Case for none (factoryd's PGStore). New refuses a
	// Config without it.
	NewestAskCase func(ctx context.Context, taskID string) (cases.Case, error)
	// GateReserve is the policy's gate reserve in force, which a session's
	// ceiling holds out of a card's budget; nil reads none.
	GateReserve func() float64
	// Chat keeps the project agent's conversations and chat tasks, and
	// Operator is its model; without either the chat answers 404.
	Chat     Chat
	Operator *factoryd.OperatorModel
	// Facts is the label model's yes or no about a text: whether a human's
	// message asks a question, whether an ask names several things. Nil
	// asks none, and every fact is then false.
	Facts brief.TextFacts
	// Web is the chat's web door (nil = the chat reaches no web): the
	// web_search and web_scrape tools call it on the chat task's account.
	Web Web
	// Notes are the projects' scratchpads (factoryd.PGStore); nil: the
	// chat's notes tools say there is none.
	Notes Notes
	// Escalate files the chat agent's escalation on repository as a
	// human-lane card in Needs you, its question's five parts and its
	// choices on the inbox's poke, about card about ("" for none), and
	// answers its issue (factoryd's EscalateToHumanWith); nil: the
	// escalate tool says the factory files none.
	Escalate func(ctx context.Context, repository string, question cases.HumanQuestion, by, about string) (int64, error)
	// AttachAnalysis records what the chat agent found about card taskID's
	// open ask on the card, e its analysis_attached row with the findings
	// added (factoryd.PGStore.AttachAnalysis); nil: the
	// attach_analysis tool says the factory records none.
	AttachAnalysis func(ctx context.Context, taskID, found, recommendation string, e kernel.Event) error
	// OpenWakeReply opens the case of a wake turn's tell or ask on the
	// chat's task and its first read (factoryd.Runner.OpenWakeReply), which
	// the wake's decision ends; 0 when no read starts. ReadWakeReply ends a
	// read with its outcome and says whether the read on premium follows,
	// WakeReplyRead is the read of a case in progress (2 premium, 0 none)
	// and WakeReplyFirstRead the step of the wake's decision. Nil: a wake
	// decides no case.
	OpenWakeReply      func(ctx context.Context, taskID, key, text string) (int64, error)
	ReadWakeReply      func(ctx context.Context, caseID int64, outcome, found string, args map[string]any) (bool, error)
	WakeReplyRead      func(ctx context.Context, caseID int64) (int, error)
	WakeReplyFirstRead func(ctx context.Context, caseID int64) (cases.CaseStep, error)
	// OpenWakeReads are the wake reply cases with a read in progress within
	// its due (factoryd.Runner.OpenWakeReads), which ResumeReads starts again
	// after a restart.
	OpenWakeReads func(ctx context.Context) ([]cases.Case, error)
	// HandUpRung2 ends rung 2's step on a case of card taskID (caseID, or
	// with 0 the card's open case rung 2 holds) handed up with found, the
	// recommendation and the turn's reads, and faces the human
	// (factoryd.Runner.HandUpRung2); handled is the case handed up, 0 when
	// rung 2 holds no such case. Nil: an analysis only records itself in the ask.
	HandUpRung2 func(ctx context.Context, taskID string, caseID int64, found string, rec factoryd.RungTwoRecommendation, reads []cases.CaseRead) (handled int64, err error)
	// RefusedRung2 hands up at once each of cases, the cases a thread's
	// wakes named, whose rung 2 turn the model refused for good with detail,
	// a refusal a later call would not pass (factoryd.Runner.RefusedRung2).
	// Nil: their steps wait out their bound.
	RefusedRung2 func(ctx context.Context, cases []int64, detail string) error
	// ProviderWait puts each of cases, the cases a thread's wakes named, on
	// the model provider's wait with its detail, when a turn's call failed
	// on the provider's side (factoryd.Runner.WaitOnProvider): the case
	// stays on its rung until the provider answers again. Nil: as RefusedRung2 nil.
	ProviderWait func(ctx context.Context, cases []int64, detail string) error
	// AddStepCost adds eur to the cost of a case's newest step of a rung
	// (factoryd.PGStore.AddRungCost); nil books none.
	AddStepCost func(ctx context.Context, caseID int64, rung int, eur float64) error
	// Mirrors are the projects' GitHub exports; nil offers none.
	Mirrors Mirrors
	// Routines are the projects' routines; nil offers no routine act.
	Routines Routines
	// Jobs are the cluster's CronJobs, which the Resources page lists;
	// nil lists none.
	Jobs Jobs
	// GitHubSync brings a project's GitHub default branch back as a pull
	// request to main (factoryd's Registrar.GitHubSync); nil offers none.
	GitHubSync func(ctx context.Context, project, by string) (string, error)
	// AddCollaborator makes user a collaborator of repo with permission
	// as the token registration keeps project repositories with
	// (factoryd's Forgejo.AddProjectCollaborator): an invited human.
	AddCollaborator func(ctx context.Context, repo kernel.Repo, user, permission string) error
	// SetIssueDependency makes issue number of repo depend on issue
	// dependency, or with remove no longer, as the bot, which keeps
	// Forgejo's dependencies as it does a plan's; an issue already as asked
	// is left alone (factoryd's Forgejo.SetIssueDependency).
	SetIssueDependency func(ctx context.Context, repo kernel.Repo, number, dependency int64, remove bool) error
	// Messengers carries the Telegram webhook (roadmap 145); nil and the
	// console answers no /messengers route.
	Messengers *Messengers
	// ChatTokens keeps the chat tokens of the humans' local agents
	// (factoryd.PGStore); nil and the page offers none.
	ChatTokens ChatTokens
}

// Console is the console's http.Handler.
type Console struct {
	cfg  Config
	tmpl *template.Template
	mux  *http.ServeMux

	mu       sync.Mutex
	writers  writerLists
	writersT time.Time
	flight   singleflight.Group
	written  map[string]answer // Writes answers by repository and user
	checks   map[string]checks // the cards' checks counts, by task
	// runs are the new projects' merge refusals and registrations, in
	// memory for the status panel.
	runs map[string]*projectRun
	// turns holds each chat thread's turn in flight and those queued
	// behind it, and each project's model turns (roadmap 239).
	turns *turnGate
	// books are the wakes' unsettled cases and costs, by thread
	books wakeBooks
	// stops holds each chat thread's running turn that a human may stop
	// (the chat-stop plan): the turn's cancel and who stopped it.
	stops *stopGate
	// clock is the status line's, the costs' and the cards' clocks' time, which
	// a test pins
	clock func() time.Time
	// refreshMu serializes token refreshes across requests: two concurrent
	// requests presenting the same refresh token would both try to use it,
	// Forgejo invalidates refresh tokens on use (INVALIDATE_REFRESH_TOKENS
	// default true), and the second gets 400, which deletes the row.
	refreshMu sync.Mutex
	// ended closes as the console's server shuts down (EndStreams)
	ended  chan struct{}
	ending sync.Once
	// faults are when logFault last logged each fault, under mu
	faults map[string]time.Time
}

// writerLists are each project's writers by repository and the factory's
// own code project's repository (Config.Writers).
type writerLists struct {
	own string
	by  map[string][]string
}

type session struct {
	user string
	csrf string

	// hash is the SHA-256 hex of the cookie's id: what the row of
	// console_sessions is keyed by (roadmap 164).
	hash  string
	expir time.Time

	mu      sync.Mutex // guards the tokens across a refresh
	access  string
	refresh string
	expiry  time.Time
	// fixed: access is a bot's token, the project's chat token of a wake,
	// never refreshed, stored or ended.
	fixed bool
	// seen is when last_seen was moved last; it moves at most once a
	// minute.
	seen time.Time
	// chatToken is the chat token that opened this session, tokenName its
	// name; 0 for a cookie or a wake.
	chatToken int64
	tokenName string
}

// getRoute is a GET route of the console with its handler, and the chat
// tool that reads what its page shows or the named exception's reason
// (roadmap 158). New registers every GET route from
// getRoutes, which the parity test reads.
type getRoute struct {
	pattern string
	handler http.HandlerFunc
	tool    string
	none    string
}

func (c *Console) getRoutes() ([]getRoute, error) {
	static, err := fs.Sub(staticFS, "static")
	if err != nil {
		return nil, err
	}
	return []getRoute{
		{"GET /notifications", c.notifications, "", "the notifications panel: the chat changes no messenger level and makes no chat token"},
		{"GET /messengers/discord/start", c.discordStart, "", "Discord's OAuth2 start: the messengers carry no chat"},
		{"GET /messengers/discord/callback", c.discordCallback, "", "Discord's OAuth2 callback: the messengers carry no chat"},
		{"GET /static/", func(w http.ResponseWriter, r *http.Request) {
			http.StripPrefix("/static/", http.FileServerFS(static)).ServeHTTP(w, r)
		}, "", "the static files"},
		{"GET /login", http.HandlerFunc(c.login), "", "the sign-in page: no chat before a session"},
		{"GET /auth/callback", http.HandlerFunc(c.callback), "", "the OAuth provider's callback: no page"},
		{"GET /{$}", c.board, "board", ""},
		{"GET /board", c.board, "board", ""},
		{"GET /board/finished", c.finishedPage, "", "the next page of a column of finished cards: a fragment of the board page, whose tool is board"},
		{"GET /tasks/new", c.newTaskForm, "", "the new task's form: the chat files cards (new_card), not tasks"},
		{"GET /tasks/{id}/timeline", c.timeline, "", "a card's timeline fragment: the card read names where its reviews, checks and plan are"},
		{"GET /tasks/{id}/room", c.roomReadout, "", "the readout of a card's room at a count: a fragment of the opened card, whose give_room names the raises it applies"},
		{"GET /tasks/{id}/fund", c.fundReadout, "", "what the chat then has at an amount: a figure of the opened chat budget card, and the chat does not fund itself"},
		{"GET /costs", c.costs, "costs", ""},
		{"GET /policy", c.policy, "policy", ""},
		{"GET /resources", c.resources, "resources", ""},
		{"GET /settings", c.settings, "settings", ""},
		{"GET /settings/new", c.newProjectForm, "", "the new project's form: the chat creates no project"},
		{"GET /projects/{name}/status", c.projectStatus, "", "a new project's steps after its form: the chat creates no project, and projects reads its state"},
		{"GET /projects/{name}/events", c.projectEvents, "", "a project's event feed fragment: the history tool reads the chat project's events"},
		{"GET /projects/{name}/metrics", c.projectMetrics, "", "a project's figures over the window and the one before: the page, and json for the seam"},
		{"GET /projects/{name}/events/stream", c.projectEventsStream, "", "the event stream: the live half of the events fragment"},
		{"GET /cards/{id}", c.cardFragment, "", "a card's face: a fragment of the board page, whose tool is card"},
		{"GET /projects/{name}/cards/{id}/cases/{case}", c.caseFragment, "", "a card's case in the Needs you column: a fragment of the board page, whose tool is board"},
		{"GET /cards/{id}/drawer", c.cardDrawer, "", "a card's drawer: a fragment of the board page, whose tool is card"},
		{"GET /tasks/{id}/digest", c.cardLife, "", "the drawer's fold of a card's life: a fragment of the board page, whose tool is card"},
		{"GET /routines/{project}/{name}/drawer", c.routineDrawer, "", "a routine's drawer: a fragment of the board page, whose tool is routines"},
		{"GET /projects/{name}/chat", c.chatGet, "", "the chat's own page"},
		{"GET /projects/{name}/chat/conversations", c.chatConversations, "", "the chat's conversation list: the chat's own route"},
		{"GET /projects/{name}/chat/attachments/{id}", c.chatAttachment, "", "a chat image's bytes, the read's thumbnails"},
		{"GET /projects/{name}/docs/{path...}", c.docRead, "", "the drawer's document read: read_doc opens the same document to the agent"},
	}, nil
}

// postRoute is one POST route beside its GETs: the handler New registers
// under the access table's rule, and when, for the routes the
// configuration offers (the export forms).
type postRoute struct {
	pattern string
	handler http.Handler
	when    func() bool
}

// postRoutes is every POST route the console answers; the access table
// holds each one's rule and New refuses a route missing from it.
func (c *Console) postRoutes() []postRoute {
	mirrors, sync := func() bool { return c.cfg.Mirrors != nil }, func() bool { return c.cfg.GitHubSync != nil }
	routines := func() bool { return c.cfg.Routines != nil }
	messengers := func() bool { return c.cfg.Messengers != nil }
	tokens := c.chatTokensOn
	chatDoor := func() bool { return c.cfg.ChatTokens != nil && c.cfg.Chat != nil }
	return []postRoute{
		{"POST /messengers/telegram", http.HandlerFunc(c.telegramWebhook), messengers},
		{"POST /mcp", c.bearer(c.mcpHandler()), chatDoor},
		{"POST /notifications/telegram/code", http.HandlerFunc(c.telegramCode), messengers},
		{"POST /notifications/disconnect", http.HandlerFunc(c.disconnect), messengers},
		{"POST /notifications/level", http.HandlerFunc(c.notifyLevel), messengers},
		{"POST /notifications/tokens", http.HandlerFunc(c.makeChatToken), tokens},
		{"POST /notifications/tokens/revoke", http.HandlerFunc(c.revokeChatToken), tokens},
		{"POST /logout", http.HandlerFunc(c.logout), nil},
		{"POST /tasks", http.HandlerFunc(c.createTask), nil},
		{"POST /tasks/{id}/answer", http.HandlerFunc(c.answer), nil},
		{"POST /tasks/{id}/resolve", http.HandlerFunc(c.resolve), nil},
		{"POST /cards/{id}/thread", http.HandlerFunc(c.cardThreadStart), nil},
		{"POST /tasks/{id}/plan/answer", http.HandlerFunc(c.planAnswer), nil},
		{"POST /tasks/{id}/plan/holdout", http.HandlerFunc(c.planHoldout), nil},
		{"POST /tasks/{id}/plan/changes", http.HandlerFunc(c.planChanges), nil},
		{"POST /projects/{name}/deploy-now", http.HandlerFunc(c.deployNow), nil},
		{"POST /caps/{cap}/reset", http.HandlerFunc(c.factoryCapReset), nil},
		{"POST /projects/{name}/cap/reset", http.HandlerFunc(c.projectCapReset), nil},
		{"POST /projects/{name}/pool/reset", http.HandlerFunc(c.poolReset), nil},
		{"POST /approvals/{id}/approve", http.HandlerFunc(c.approve), nil},
		{"POST /approvals/{id}/deny", http.HandlerFunc(c.deny), nil},
		{"POST /resources/{id}/promote", c.resourceButton(c.doPromoteResource), nil},
		{"POST /resources/{id}/release", c.resourceButton(c.doReleaseResource), nil},
		{"POST /projects", http.HandlerFunc(c.createProject), nil},
		{"POST /projects/{name}/merge", http.HandlerFunc(c.mergeProject), nil},
		{"POST /projects/{name}/chat", http.HandlerFunc(c.chatPost), nil},
		{"POST /projects/{name}/chat/stop", http.HandlerFunc(c.chatStopPost), nil},
		{"POST /projects/{name}/chat/new", http.HandlerFunc(c.chatNew), nil},
		{"POST /projects/{name}/chat/rename", http.HandlerFunc(c.chatRename), nil},
		{"POST /projects/{name}/chat/seen", http.HandlerFunc(c.chatSeen), nil},
		{"POST /projects/{name}/chat/clear", http.HandlerFunc(c.chatClear), nil},
		{"POST /projects/{name}/chat/archive", http.HandlerFunc(c.chatArchive), nil},
		{"POST /projects/{name}/chat/delete", http.HandlerFunc(c.chatDelete), nil},
		{"POST /projects/{name}/chat/answer", http.HandlerFunc(c.chatAnswer), nil},
		{"POST /projects/{name}/chat/fund", http.HandlerFunc(c.chatFund), nil},
		{"POST /projects/{name}/chat/reset", http.HandlerFunc(c.chatReset), nil},
		{"POST /projects/{name}/chat/budget", http.HandlerFunc(c.chatFundAndGo), nil},
		{"POST /projects/{name}/docs/{path...}", http.HandlerFunc(c.docWrite), nil},
		{"POST /projects/{name}/chat/proposals/{id}", http.HandlerFunc(c.chatProposal), nil},
		{"POST /projects/{name}/chat/undo/{token}", http.HandlerFunc(c.chatUndo), nil},
		{"POST /projects/{name}/autonomy", http.HandlerFunc(c.autonomyButton), nil},
		{"POST /projects/{name}/intake", http.HandlerFunc(c.intakeButton), nil},
		{"POST /projects/{name}/export", http.HandlerFunc(c.githubExport), mirrors},
		{"POST /projects/{name}/export/remove", http.HandlerFunc(c.removeGithubExport), mirrors},
		{"POST /projects/{name}/export/sync", http.HandlerFunc(c.githubSync), sync},
		{"POST /routines/{project}/{name}/skip", http.HandlerFunc(c.routineSkip), routines},
		{"POST /routines/{project}/{name}/run", http.HandlerFunc(c.routineRun), routines},
		{"POST /routines/{project}/{name}/needs-me", http.HandlerFunc(c.routineNeedsMe), routines},
	}
}

// templates are the embedded pages, parsed once: they never change at run time.
var templates = sync.OnceValues(func() (*template.Template, error) {
	return template.New("").Funcs(funcs).ParseFS(templateFS, "templates/*.html")
})

// New builds the console handler.
func New(cfg Config) (*Console, error) {
	tmpl, err := templates()
	if err != nil {
		return nil, err
	}
	if len(cfg.SessionKey) < 32 {
		return nil, errors.New("console: the session key must be at least 32 bytes")
	}
	if cfg.Sessions == nil {
		return nil, errors.New("console: no session store")
	}
	switch {
	case cfg.CardDigest == nil:
		return nil, errors.New("console: no CardDigest")
	case cfg.CardStep == nil:
		return nil, errors.New("console: no CardStep")
	case cfg.BoardDigest == nil:
		return nil, errors.New("console: no BoardDigest")
	case cfg.CodeStats == nil:
		return nil, errors.New("console: no CodeStats")
	case cfg.OpenCasesOf == nil:
		return nil, errors.New("console: no OpenCasesOf")
	case cfg.CaseSteps == nil:
		return nil, errors.New("console: no CaseSteps")
	case cfg.CaseDesk == nil:
		return nil, errors.New("console: no CaseDesk")
	case cfg.CaseByID == nil:
		return nil, errors.New("console: no CaseByID")
	case cfg.RungTwoChoices == nil:
		return nil, errors.New("console: no RungTwoChoices")
	case cfg.NewestAskCase == nil:
		return nil, errors.New("console: no NewestAskCase")
	case cfg.Act == nil:
		return nil, errors.New("console: no Act")
	case cfg.RoomFacts == nil:
		return nil, errors.New("console: no RoomFacts")
	case cfg.PoolDrawn == nil:
		return nil, errors.New("console: no PoolDrawn")
	case cfg.CheckMerge == nil:
		return nil, errors.New("console: no CheckMerge")
	case cfg.Writers == nil:
		return nil, errors.New("console: no Writers")
	case cfg.Writes == nil:
		return nil, errors.New("console: no Writes")
	case cfg.DeploymentHealth == nil:
		return nil, errors.New("console: no DeploymentHealth")
	case cfg.ClusterFacts == nil:
		return nil, errors.New("console: no ClusterFacts")
	case cfg.Inspect == nil:
		return nil, errors.New("console: no Inspect")
	case cfg.AnswerPlan == nil:
		return nil, errors.New("console: no AnswerPlan")
	case cfg.AnswerPlanQuestions == nil:
		return nil, errors.New("console: no AnswerPlanQuestions")
	case cfg.AnswerLabel == nil:
		return nil, errors.New("console: no AnswerLabel")
	case cfg.DecideHoldout == nil:
		return nil, errors.New("console: no DecideHoldout")
	case cfg.GrantCriteria == nil:
		return nil, errors.New("console: no GrantCriteria")
	case cfg.DecideCriterion == nil:
		return nil, errors.New("console: no DecideCriterion")
	case cfg.ConfirmDeliveredCriteria == nil:
		return nil, errors.New("console: no ConfirmDeliveredCriteria")
	case cfg.RetryCard == nil:
		return nil, errors.New("console: no RetryCard")
	case cfg.GoCard == nil:
		return nil, errors.New("console: no GoCard")
	case cfg.HoldCard == nil || cfg.ReleaseCardHold == nil:
		return nil, errors.New("console: no HoldCard or ReleaseCardHold")
	case cfg.CloseCard == nil:
		return nil, errors.New("console: no CloseCard")
	case cfg.RecordCloseAnswer == nil:
		return nil, errors.New("console: no RecordCloseAnswer")
	case cfg.DropCloseAnswer == nil:
		return nil, errors.New("console: no DropCloseAnswer")
	case cfg.DismissStall == nil:
		return nil, errors.New("console: no DismissStall")
	case cfg.RetryRoll == nil:
		return nil, errors.New("console: no RetryRoll")
	case cfg.Replan == nil:
		return nil, errors.New("console: no Replan")
	case cfg.StageEnd == nil:
		return nil, errors.New("console: no StageEnd")
	case cfg.DeployNow == nil:
		return nil, errors.New("console: no DeployNow")
	case cfg.CheckProject == nil:
		return nil, errors.New("console: no CheckProject")
	case cfg.MainExists == nil:
		return nil, errors.New("console: no MainExists")
	case cfg.ReconcileError == nil:
		return nil, errors.New("console: no ReconcileError")
	case cfg.AddCollaborator == nil:
		return nil, errors.New("console: no AddCollaborator")
	case cfg.SetIssueDependency == nil:
		return nil, errors.New("console: no SetIssueDependency")
	}
	if cfg.Scrub == nil {
		cfg.Scrub = redact.New()
	}
	scrubber.Store(cfg.Scrub)
	if cfg.HTTP == nil {
		cfg.HTTP = &http.Client{Timeout: 15 * time.Second}
	}
	if cfg.Events != nil {
		cfg.Events = stampedEvents{cfg.Events}
	}
	if cfg.Chat != nil {
		cfg.Chat = stampedChat{cfg.Chat}
	}
	if cfg.AttachAnalysis != nil {
		cfg.AttachAnalysis = stampedAttach(cfg.AttachAnalysis)
	}
	c := &Console{cfg: cfg, tmpl: tmpl, mux: http.NewServeMux(), runs: map[string]*projectRun{}, turns: newTurnGate(), stops: newStopGate(), ended: make(chan struct{}),
		clock: time.Now}
	gets, err := c.getRoutes()
	if err != nil {
		return nil, err
	}
	for _, g := range gets {
		c.mux.Handle(g.pattern, c.route(g.pattern, g.handler))
	}
	for _, p := range c.postRoutes() {
		if p.when == nil || p.when() {
			c.mux.Handle(p.pattern, c.route(p.pattern, p.handler))
		}
	}
	if err := c.checkAccess(); err != nil {
		return nil, err
	}
	return c, nil
}

// EndStreams ends every event stream, for the server's shutdown: the
// router still sends to a stopping pod while no other answers, and its
// connects are refused while the streams hold the closed listener's
// shutdown open.
func (c *Console) EndStreams() { c.ending.Do(func() { close(c.ended) }) }

func (c *Console) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	// blob: images: the chat's optimistic previews are object URLs the
	// page itself makes of the pictures a human just picked or pasted,
	// before the message that stores them is sent.
	h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' blob:; "+
		"form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
	h.Set("Referrer-Policy", "same-origin")
	c.mux.ServeHTTP(w, r)
}

type ctxKey struct{}

// auth admits a request with a live session of a writer of any project and, for
// anything but GET, the session's CSRF token in the form or the
// X-CSRF-Token header (htmx sends it from hx-headers). A store error is
// answered as 503 so a database blip does not log the human out.
func (c *Console) auth(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s, err := c.session(r)
		if err != nil {
			log.Printf("console: the session read: %v", err)
			http.Error(w, "cannot read the session", http.StatusServiceUnavailable)
			return
		}
		if s == nil {
			loggedOut(w, r, "Your login ended.")
			return
		}
		if r.Method != http.MethodGet {
			got := r.Header.Get("X-CSRF-Token")
			if got == "" {
				got = r.PostFormValue("csrf")
			}
			if subtle.ConstantTimeCompare([]byte(got), []byte(s.csrf)) != 1 {
				http.Error(w, "The form's token is missing or stale. Reload the page.", http.StatusForbidden)
				return
			}
		}
		ok, _, err := c.writer(r.Context(), s.user)
		if err != nil {
			log.Printf("console: writers: %v", err)
			http.Error(w, "cannot check repository writers", http.StatusServiceUnavailable)
			return
		}
		if !ok {
			c.drop(r)
			c.forbidden(w, s.user)
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, s)))
	})
}

func current(r *http.Request) *session { return r.Context().Value(ctxKey{}).(*session) }

// session reads the request's login from console_sessions by the SHA-256
// hex of its cookie: an absent or expired row is no session, a store error
// is returned so auth can answer 503 instead of logging the human out.
// An expired row is deleted by the read; last_seen moves at most once a
// minute per login request.
func (c *Console) session(r *http.Request) (*session, error) {
	ck, err := r.Cookie(sessionCookie)
	if err != nil {
		return nil, nil
	}
	return c.sessionByCookie(r.Context(), ck.Value)
}

// sessionByCookie reads the login of the cookie's value; the stream,
// whose request outlives the read, uses it after taking the value once.
// A store error is returned so the caller can keep the stream or answer
// 503 instead of treating it as no session.
func (c *Console) sessionByCookie(ctx context.Context, value string) (*session, error) {
	if value == "" {
		return nil, nil
	}
	hash := sessionIDHash(value)
	row, ok, err := c.cfg.Sessions.ConsoleSessionByHash(ctx, hash)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	s, err := c.openSession(row)
	if err != nil {
		// the row's tokens are not this key's: the login is over.
		log.Printf("console: the session of %s: %v", row.Login, err)
		if err := c.cfg.Sessions.DeleteConsoleSession(ctx, hash); err != nil {
			log.Printf("console: the session delete: %v", err)
		}
		return nil, nil
	}
	now := time.Now()
	if now.Sub(s.seen) >= time.Minute {
		// the store moves last_seen only when the row still says the
		// value this session read, so a minute of requests over one or
		// many Console values moves the column at most once.
		if moved, err := c.cfg.Sessions.TouchConsoleSession(ctx, hash, s.seen); err != nil {
			log.Printf("console: the session's last seen: %v", err)
		} else if moved {
			s.seen = now
		}
	}
	return s, nil
}

// openSession is the row's session, its tokens decrypted.
func (c *Console) openSession(row factoryd.ConsoleSession) (*session, error) {
	access, err := openToken(c.cfg.SessionKey, row.Access, row.Login)
	if err != nil {
		return nil, err
	}
	refresh, err := openToken(c.cfg.SessionKey, row.Refresh, row.Login)
	if err != nil {
		return nil, err
	}
	return &session{
		hash: row.IDHash, user: row.Login, csrf: row.CSRF, expir: row.ExpiresAt,
		access: access, refresh: refresh, expiry: row.TokenExpiry, seen: row.LastSeen,
	}, nil
}

// drop ends the request's session (its row goes with it).
func (c *Console) drop(r *http.Request) {
	if ck, err := r.Cookie(sessionCookie); err == nil && ck.Value != "" {
		c.deleteSession(metrics.Detached(r.Context()), sessionIDHash(ck.Value))
	}
}

// end ends session s, whatever its cookie.
func (c *Console) end(s *session) {
	if s == nil {
		return
	}
	c.deleteSession(context.Background(), s.hash)
}

func (c *Console) deleteSession(ctx context.Context, hash string) {
	if err := c.cfg.Sessions.DeleteConsoleSession(ctx, hash); err != nil {
		log.Printf("console: the session delete: %v", err)
	}
}

// purgeSessions deletes the rows expired before now, as today's in-memory
// sweep did on every new login.
func (c *Console) purgeSessions(ctx context.Context) {
	if n, err := c.cfg.Sessions.PurgeConsoleSessions(ctx, time.Now()); err != nil {
		log.Printf("console: the session purge: %v", err)
	} else if n > 0 {
		log.Printf("console: purged %d expired console sessions", n)
	}
}

// readWriters are the writer lists, read at most once a minute by one
// request while the others wait for it; when Forgejo fails, the last
// lists serve for up to five minutes.
func (c *Console) readWriters(ctx context.Context) (writerLists, error) {
	c.mu.Lock()
	lists, at := c.writers, c.writersT
	c.mu.Unlock()
	if time.Since(at) < writersTTL {
		return lists, nil
	}
	v, err, _ := c.flight.Do("writers", func() (any, error) {
		own, by, err := c.cfg.Writers(metrics.Detached(ctx))
		l := writerLists{own, by}
		if err == nil {
			c.mu.Lock()
			c.writers, c.writersT = l, time.Now()
			c.mu.Unlock()
		}
		return l, err
	})
	switch {
	case err == nil:
		return v.(writerLists), nil
	case lists.by != nil && time.Since(at) < writersStale:
		log.Printf("console: writers: %v; serving the lists of %s", err, at.UTC().Format(time.RFC3339))
		return lists, nil
	}
	return writerLists{}, err
}

// writer reports whether user writes any project and whether they write
// the factory's own (readWriters).
func (c *Console) writer(ctx context.Context, user string) (admitted, factory bool, err error) {
	lists, err := c.readWriters(ctx)
	if err != nil {
		return false, false, err
	}
	for _, users := range lists.by {
		admitted = admitted || slices.Contains(users, user)
	}
	return admitted, slices.Contains(lists.by[lists.own], user), nil
}

// writeAsk bounds one Writes ask on a board render, which must not stall
// on Forgejo.
const writeAsk = 5 * time.Second

// writeFailTTL is how long a failed Writes ask is served as the answer: a
// breath, so a render and the polls right after it ask Forgejo once each,
// while a healthy ask follows one broken render within seconds.
var writeFailTTL = 2 * time.Second

// answer is a remembered Writes answer, a failure included.
type answer struct {
	ok  bool
	err error
	at  time.Time
}

// writesRepo reports whether user writes repository (Config.Writes): an
// answer is kept for writersTTL per repository and user, so a render and
// the polls after it ask Forgejo once; a failure is kept for writeFailTTL
// only, so a canceled ask (a browser abort mid-render) never poisons the
// renders after it.
func (c *Console) writesRepo(ctx context.Context, user, repository string) (bool, error) {
	if user == "" {
		return false, nil // the pulse's view of the board, no human's
	}
	key := repository + "\x00" + user
	c.mu.Lock()
	a, ok := c.written[key]
	c.mu.Unlock()
	if ok && time.Since(a.at) < writersTTL && (a.err == nil || time.Since(a.at) < writeFailTTL) {
		return a.ok, a.err
	}
	ask, cancel := context.WithTimeout(ctx, writeAsk)
	defer cancel()
	a.ok, a.err = c.cfg.Writes(ask, repository, user)
	a.at = time.Now()
	c.mu.Lock()
	if c.written == nil {
		c.written = map[string]answer{}
	}
	c.written[key] = a
	c.mu.Unlock()
	return a.ok, a.err
}

// factoryAccess refuses a factory-level page, read or action to anyone but
// the writers of the factory's own code project.
func (c *Console) factoryAccess(ctx context.Context, a actor) error {
	switch _, ok, err := c.writer(ctx, a.s.user); {
	case err != nil:
		log.Printf("console: writers: %v", err)
		return refuse(http.StatusServiceUnavailable, "cannot check repository writers")
	case !ok:
		return refuse(http.StatusForbidden, "Only the writers of the factory's own code see the factory's pages.")
	}
	return nil
}

// factoryWriter reports whether the request's human writes the factory's
// own code project: the layout links the factory-level pages for them.
func (c *Console) factoryWriter(r *http.Request) bool {
	_, ok, _ := c.writer(r.Context(), current(r).user)
	return ok
}

// approver reports whether the session's human approves the factory's
// own code project: the factory-level pages' spend and verdicts.
func (c *Console) approver(r *http.Request) bool {
	return c.isApprover(r.Context(), current(r).user, c.writersOwn())
}

// writersOwn is the factory's own code project's repository, from the
// writer lists; "" when they were never read.
func (c *Console) writersOwn() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.writers.own
}

// isApprover reports whether user approves repository's project: a name on
// its file's approvers, else the policy's. Unreadable
// policy: no.
func (c *Console) isApprover(ctx context.Context, user, repository string) bool {
	v, _ := c.inForce(ctx)
	return slices.Contains(v.ApproversOf(repository), user)
}

// mergeApprover reports whether the human logged in as user approves the
// merge of a pull request of risk class on repository's project: an approver
// of the project, and one of the class's approvers when it names any.
// Unreadable policy: no.
func (c *Console) mergeApprover(ctx context.Context, user, repository, class string) bool {
	v, _ := c.inForce(ctx)
	only := v.Document.Risk.ApproversOf(class)
	return slices.Contains(v.ApproversOf(repository), user) && (len(only) == 0 || slices.Contains(only, user))
}

// inForce is the policy version being enforced; unreadable, an empty one
// (no approvers, no processes) and false.
func (c *Console) inForce(ctx context.Context) (policy.Version, bool) {
	v, ok, err := c.cfg.Policies.CurrentPolicy(ctx)
	if err != nil || !ok {
		log.Printf("console: the policy in force: loaded %v, %v", ok, err)
		return policy.Version{}, false
	}
	return v, true
}

// autonomyOf is the autonomy state of repository's project in the policy
// in force, manual when none is read.
func (c *Console) autonomyOf(ctx context.Context, repository string) string {
	v, _ := c.inForce(ctx)
	_, p, _ := v.ProjectOf(repository)
	return p.AutonomyState()
}

// loggedOut answers a request without a login: a page read goes to
// /login, and a press is refused with state, the sentence that names why
// it was not done, so the human logs in and presses again.
func loggedOut(w http.ResponseWriter, r *http.Request, state string) {
	switch {
	case r.Method != http.MethodGet:
		http.Error(w, state+" Log in again at /login, then press again.", http.StatusUnauthorized)
	case r.Header.Get("HX-Request") != "":
		w.Header().Set("HX-Redirect", "/login")
		w.WriteHeader(http.StatusUnauthorized)
	default:
		http.Redirect(w, r, "/login", http.StatusSeeOther)
	}
}

// loginEnded is the sentence a chat tool answers when Forgejo refused the
// human's refresh while it did step what: the agent passes it on.
func loginEnded(what string) string {
	return "Forgejo ended the human's login, so the console could not " + what +
		". The human logs in again at /login and asks again."
}

// newSession stores s as a row of console_sessions under the SHA-256 hex
// of a fresh cookie id and sets the cookie; the lifetime is sessionTTL.
// The login's other rows take its new token pair, the one Forgejo honours
// now. The expired rows are purged on the way.
func (c *Console) newSession(w http.ResponseWriter, r *http.Request, s *session) error {
	ctx := metrics.Detached(r.Context())
	c.purgeSessions(ctx)
	id := randomToken()
	now := time.Now()
	s.hash = sessionIDHash(id)
	s.csrf = randomToken()
	s.expir = now.Add(sessionTTL)
	s.seen = now
	row, err := c.sessionRow(s)
	if err != nil {
		return err
	}
	if err := c.cfg.Sessions.SaveConsoleSession(ctx, row); err != nil {
		return err
	}
	if err := c.cfg.Sessions.UpdateConsoleSessionTokens(ctx, row.Login, row.Access, row.Refresh, row.TokenExpiry); err != nil {
		return err
	}
	setCookie(w, sessionCookie, id, int(sessionTTL.Seconds()))
	return nil
}

// sessionRow is s's row, its tokens sealed. The token fields are read
// under the session's mutex, which a refresh may hold.
func (c *Console) sessionRow(s *session) (factoryd.ConsoleSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	access, refresh, err := c.sealTokens(s)
	if err != nil {
		return factoryd.ConsoleSession{}, err
	}
	return factoryd.ConsoleSession{IDHash: s.hash, Login: s.user, CSRF: s.csrf,
		Access: access, Refresh: refresh, TokenExpiry: s.expiry,
		CreatedAt: s.seen, LastSeen: s.seen, ExpiresAt: s.expir}, nil
}

func (c *Console) logout(w http.ResponseWriter, r *http.Request) {
	c.drop(r)
	setCookie(w, sessionCookie, "", -1)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (c *Console) forbidden(w http.ResponseWriter, user string) {
	setCookie(w, sessionCookie, "", -1)
	w.WriteHeader(http.StatusForbidden)
	c.render(w, "forbidden.html", map[string]any{"User": user})
}

// pageOf names the bar's destination a page template is, so the layout
// marks the open page's word (C23); the board and the project status
// pages carry their own Page on their structs.
var pageOf = map[string]string{
	"new.html": "new", "settings.html": "settings", "project_new.html": "settings",
	"resources.html": "resources", "costs.html": "costs", "policy.html": "policy",
	"notifications.html": "notifications", "metrics.html": "metrics",
}

func (c *Console) render(w http.ResponseWriter, name string, data any) {
	if m, ok := data.(map[string]any); ok {
		m["Messengers"] = c.cfg.Messengers != nil // the layout links the notifications panel
		m["Page"] = pageOf[name]
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := c.tmpl.ExecuteTemplate(w, name, data); err != nil {
		log.Printf("console: render %s: %v", name, err)
	}
}

// setCookie sets a host-only session cookie; maxAge < 0 deletes it.
func setCookie(w http.ResponseWriter, name, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
}

func randomToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand never fails on Linux
	}
	return base64.RawURLEncoding.EncodeToString(b)
}
