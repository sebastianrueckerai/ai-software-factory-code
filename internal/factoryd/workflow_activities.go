package factoryd

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
	"log"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/interceptor"
	"go.temporal.io/sdk/temporal"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/money"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// ContentFilterRefusal opens the escalation of a session the model provider
// refused with its content check: every next session sends the same brief and
// is refused the same way, so only a human changing the wording helps.
const ContentFilterRefusal = "the model provider's content filter refused this session's model call (z.ai error 1301): "

// ContentFilterReason is the escalation of a session whose model call the
// content filter refused with summary.
func ContentFilterReason(summary string) string {
	return ContentFilterRefusal + summary + ". Close this card and file it again with the wording changed, or answer to try once more."
}

// contentFiltered reports whether a failed session's summary carries z.ai's
// refusal of filtered content: business code 1301, HTTP 400, "System detected
// potentially unsafe or sensitive content in input or generation", which
// LiteLLM passes on inside the provider's error body.
func contentFiltered(summary string) bool {
	return strings.Contains(summary, "1301") && strings.Contains(summary, "unsafe or sensitive content")
}

// providerStatus is the status an error_upstream audit reason names when
// the provider is out: 429, 402 or 5xx as "upstream <code>: <words>",
// and 502 for a call the gateway could not make at all; 0 for any other.
func providerStatus(reason string) int {
	rest, ok := strings.CutPrefix(reason, "upstream ")
	if !ok {
		return http.StatusBadGateway
	}
	code, _, _ := strings.Cut(rest, ":")
	switch n, _ := strconv.Atoi(code); {
	case n == http.StatusTooManyRequests, n == http.StatusPaymentRequired, n >= 500 && n < 600:
		return n
	}
	return 0
}

// TerminalForgejoErrors is the worker interceptor that ends an activity's
// retries on a Forgejo refusal or on a Forgejo 404 that escaped it, and
// scrubs every activity error of Scrub's secrets before it leaves the
// worker: no retry fixes a 4xx, and the activities
// that tolerate an absent object swallow ErrNotFound themselves, so one
// that escapes names an object gone for good. A kube, S3 or store
// not-found keeps retrying. Temporal reads the non-retryable type off the
// returned error itself, never off one it wraps, so the classification
// sits at the activity boundary, and so does the end of an activity's own
// tries (activityio.OwnTries).
type TerminalForgejoErrors struct {
	interceptor.WorkerInterceptorBase
	Scrub *redact.Scrubber
}

func (t *TerminalForgejoErrors) InterceptActivity(ctx context.Context, next interceptor.ActivityInboundInterceptor) interceptor.ActivityInboundInterceptor {
	return &terminalForgejoInbound{
		ActivityInboundInterceptorBase: interceptor.ActivityInboundInterceptorBase{Next: next},
		scrub:                          cmp.Or(t.Scrub, redact.New()),
	}
}

type terminalForgejoInbound struct {
	interceptor.ActivityInboundInterceptorBase
	scrub *redact.Scrubber
}

func (i *terminalForgejoInbound) ExecuteActivity(ctx context.Context, in *interceptor.ExecuteActivityInput) (any, error) {
	out, err := i.Next.ExecuteActivity(ctx, in)
	if err == nil || temporal.IsCanceledError(err) {
		return out, err
	}
	if ForgejoTerminal(err) && !activityio.IsTerminal(err) {
		err = temporal.NewNonRetryableApplicationError(err.Error(), activityio.TerminalErrType, nil)
	}
	info := activity.GetInfo(ctx)
	if tries := activityio.OwnTries(info.ActivityType.Name); tries > 0 && info.Attempt >= tries && ctx.Err() == nil && !gapEnded(err) {
		err = lastTry(err)
	}
	return out, scrubActivityError(err, i.scrub)
}

// gapEnded says that err ended an attempt by no fault of its own: Forgejo, the
// gateway, the database or the cluster's API was away, the pod it ran met a
// passing fault, factoryd stops, or the gate supervisor asked for the retry.
func gapEnded(err error) bool {
	var app *temporal.ApplicationError
	return forge.Away(err) || modelAway(err) || gateway.StoreAway(err) || kube.Away(err) ||
		errors.As(err, new(passingError)) || errors.Is(err, errStopping) ||
		errors.As(err, &app) && app.Type() == gateRetryError
}

// passingError is a pod's end by no fault of its work: the platform took it
// down, or a service its start needs did not answer.
type passingError struct{ error }

// lastTry is err with no attempt after it, its type kept for the workflow.
func lastTry(err error) error {
	kind := ""
	var app *temporal.ApplicationError
	if errors.As(err, &app) {
		if app.NonRetryable() {
			return err
		}
		kind = app.Type()
	}
	return temporal.NewNonRetryableApplicationError(err.Error(), kind, nil)
}

// scrubActivityError is err with every secret s knows replaced, crossing
// the worker boundary clean. A message the scrub leaves alone stays err
// itself; one it changes keeps its ApplicationError type and non-retryable
// flag but carries no cause, so Temporal does not record it twice.
func scrubActivityError(err error, s *redact.Scrubber) error {
	var app *temporal.ApplicationError
	if errors.As(err, &app) {
		msg := app.Message()
		if clean := s.String(msg); clean != msg {
			return temporal.NewApplicationErrorWithOptions(clean, app.Type(), temporal.ApplicationErrorOptions{
				NonRetryable:   app.NonRetryable(),
				NextRetryDelay: app.NextRetryDelay(),
				Category:       app.Category(),
			})
		}
		return err
	}
	msg := err.Error()
	if clean := s.String(msg); clean != msg {
		return errors.New(clean)
	}
	return err
}

// named prefixes err with the step of an activity it came from. Temporal
// reads an activity error's type and non-retryable flag off the returned
// error itself, never off one it wraps: a returned ApplicationError stays
// one, its message prefixed.
func named(step string, err error) error {
	if app, ok := err.(*temporal.ApplicationError); ok { //nolint:errorlint // the SDK's own test, on the error itself
		return temporal.NewApplicationErrorWithOptions(step+": "+app.Message(), app.Type(), temporal.ApplicationErrorOptions{
			NonRetryable:   app.NonRetryable(),
			Cause:          app.Unwrap(),
			NextRetryDelay: app.NextRetryDelay(),
			Category:       app.Category(),
		})
	}
	return fmt.Errorf("%s: %w", step, err)
}

// docRepo is the document repository of task t's project under the
// pinned policy version (chat.doc_repo); the zero Repo when it has none.
func (r *flow) docRepo(ctx context.Context, t kernel.Task, pin int64) (kernel.Repo, error) {
	v, err := r.pinnedVersion(ctx, pin)
	if err != nil {
		return kernel.Repo{}, err
	}
	return DocsOf(v.Tree, t.Repository)
}

// DocsOf is the document repository of repository's project under v
// (chat.doc_repo); the zero Repo when it has none.
func DocsOf(v policy.Tree, repository string) (kernel.Repo, error) {
	name, project, ok := v.ProjectOf(repository)
	if !ok {
		return kernel.Repo{}, nil
	}
	doc := v.Document.ChatOf(project).DocRepo
	if doc == "" {
		return kernel.Repo{}, nil
	}
	repo, err := kernel.SplitRepo(doc)
	if err != nil {
		return kernel.Repo{}, fmt.Errorf("project %s chat.doc_repo: %w", name, err)
	}
	return repo, nil
}

// admitCarry passes card t, which continues card old (a successor or a
// retry), through the filing door: old's title, why line and summary over
// t's text. No writer corrects them now, so a brief that fails files
// marked unchecked.
func admitCarry(t *kernel.Task, old kernel.Task) error {
	_, body, _ := strings.Cut(t.Objective, "\n\n")
	return brief.AdmitTask(t, brief.Text{Title: brief.CardTitle(*t), Why: old.Why, Summary: old.Summary, Body: body}, nil, brief.Tries)
}

// botRefsOf is the filing door's resolver of the briefs of repository's
// cards under tree, reading as f's bot, and asking facts of the text it
// checks on task taskID's account.
func botRefsOf(ctx context.Context, f *forge.Forgejo, tree policy.Tree, repository string, facts brief.TextFacts, taskID string) (*BotRefs, error) {
	repo, err := kernel.SplitRepo(repository)
	if err != nil {
		return nil, err
	}
	docs, err := DocsOf(tree, repository)
	if err != nil {
		return nil, err
	}
	return &BotRefs{ctx: ctx, f: f, repo: repo, docs: docs, facts: facts, task: taskID}, nil
}

// BotRefs is botRefsOf for card t's brief, whose text the runner's label
// steps read.
func (r *flow) BotRefs(ctx context.Context, tree policy.Tree, t kernel.Task) (*BotRefs, error) {
	return botRefsOf(ctx, r.forgejo, tree, t.Repository, taskFacts{r, t}, t.ID)
}

// EnsureIssue checks the task is mirrored by a Forgejo issue (both intake
// paths link one before the workflow starts), records a filing that died
// before it did (cardCreated) and opens the timeline.
func (r *flow) EnsureIssue(ctx context.Context, taskID string) error {
	t, _, err := r.Task(ctx, taskID)
	if err != nil {
		return err
	}
	// a report task comments on its parent's issue
	if t.IssueNumber == 0 && !kernel.IsReport(t) {
		return activityio.TerminalError("task %s has no linked issue", taskID)
	}
	if t.IssueNumber != 0 {
		r.timeline.CardCreated(ctx, t, r.forgejo.BotUser)
	}
	return r.timeline.Append(ctx, taskID, "intake", map[string]any{"source": t.Source, "issue": t.IssueNumber, "started": textutil.RFC3339(t.CreatedAt)})
}

// SetState moves the task to running (a session starts) or in-review (its
// pull request is open), or a running task back to the wait a refused
// switch to the plan track woke it from, and mirrors the state onto the
// issue. A queued card whose run takes its pull request into review
// starts on the way, as a card back from a person's wait enters review:
// one filed with its pull request on its row, whose
// run began once the work bound admitted it, or one parked in the queue
// with its pull request open whose run starts again.
func (r *flow) SetState(ctx context.Context, taskID, state string) error {
	from := map[string][]string{
		"running": {"queued", "waiting-deps", "running", "in-review", "waiting-human", "waiting-poster", "waiting-image"},
		// waiting-human: a human answered a gate's escalation and the gate runs
		// again; waiting-poster: a cap right after the author's answer
		// verifies the branch's head
		"in-review":      {"running", "in-review", "waiting-human", "waiting-poster"},
		"queued":         {"running"},
		"waiting-deps":   {"running"},
		"waiting-human":  {"running"},
		"waiting-poster": {"running"},
		"waiting-image":  {"running"},
	}[state]
	if from == nil {
		return activityio.TerminalError("unknown task state %q", state)
	}
	// a retry after the move finds the task there
	from = append(from, state)
	cur, _, err := r.Task(ctx, taskID)
	if err != nil {
		return err
	}
	if state == "in-review" && cur.Status == "queued" {
		if err := r.store.MarkStarted(ctx, taskID); err != nil {
			return err
		}
		cur.Status = "running"
	}
	if !slices.Contains(from, cur.Status) {
		return activityio.TerminalError("task %s is %s, cannot move to %s", taskID, cur.Status, state)
	}
	if state == "running" {
		// the pull request's head is about to change: its approval
		// request is moot
		if err := r.store.ResolveApprovals(ctx, taskID, kernel.ApprovalMerge, kernel.RequestSuperseded, kernel.FactoryDecider, "superseded: a new attempt changes the pull request"); err != nil {
			return err
		}
		err = r.store.MarkStarted(ctx, taskID)
	} else {
		err = r.store.TransitionTask(ctx, taskID, from, state)
	}
	if err != nil {
		return err
	}
	t, _, err := r.Task(ctx, taskID)
	if err != nil {
		return err
	}
	forge.MirrorTaskState(ctx, r.forgejo, t, state)
	return nil
}

// SetGate moves the task's row to gate since, for a gate the workflow
// enters after its activity's schedule: a gate beside the checks wait
// (the review, the audit), once its stage awaits it (activityBeside).
func (r *flow) SetGate(ctx context.Context, taskID, gate string, since time.Time) error {
	return r.store.SetGate(ctx, taskID, gate, since)
}

// sessionProgress is RunSession's heartbeat: a retry after a crashed worker
// reads it to continue the dead session's chain.
type sessionProgress struct {
	SessionID string
	// Running is set once the worker pod runs: a retry after a setup or
	// pod-create failure has no dead session to continue.
	Running bool
	Events  int
}

// heartbeat records the latest session progress now and every
// HeartbeatEvery until stopped, including through namespace setup and a
// slow image pull, when no events flow.
type heartbeat struct {
	mu   sync.Mutex
	p    sessionProgress
	stop context.CancelFunc
}

func startHeartbeat(ctx context.Context, sessionID string) *heartbeat {
	hbCtx, stop := context.WithCancel(ctx)
	h := &heartbeat{p: sessionProgress{SessionID: sessionID}, stop: stop}
	activity.RecordHeartbeat(ctx, h.snapshot())
	go func() {
		tick := time.NewTicker(activityio.HeartbeatEvery)
		defer tick.Stop()
		for {
			select {
			case <-hbCtx.Done():
				return
			case <-tick.C:
				activity.RecordHeartbeat(ctx, h.snapshot())
			}
		}
	}()
	return h
}

func (h *heartbeat) update(events int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.p.Running, h.p.Events = true, events
}

func (h *heartbeat) snapshot() sessionProgress {
	h.mu.Lock()
	defer h.mu.Unlock()
	return sessionProgress{SessionID: h.p.SessionID, Running: h.p.Running, Events: h.p.Events}
}

// ReadUsage reads the caps the task's row holds: the answer wake reloads
// them, so a raise an answer made while the card waited (an extend)
// is not overwritten by the usage snapshot the last session recorded.
func (r *flow) ReadUsage(ctx context.Context, taskID string) (kernel.TaskUsage, error) {
	t, _, err := r.store.Task(ctx, taskID)
	if err != nil {
		return kernel.TaskUsage{}, err
	}
	return t.Usage, nil
}

// successorFindings heads the findings a successor's objective carries.
const successorFindings = "Findings so far:"

// SuccessorObjective is the objective of the successor of card old: old's
// title, its text opening with "Continues #N." (ContinuesBody), then the
// findings so far (findings, "\n- " lines), the pull request pr it
// carries, old's budget, and with onBranch the line that it
// starts from old's work on its branch (workLine), masked by mask.
func SuccessorObjective(old kernel.Task, findings string, pr int64, onBranch bool, mask func(string) string) string {
	var lines []string
	if findings != "" {
		lines = append(lines, successorFindings+findings)
	}
	if onBranch {
		lines = append(lines, workLine(old))
	}
	return mask(alerts.CardText(alerts.IssueObjective(brief.CardTitle(old), cardfaces.ContinuesBody(old))+"\n\n"+strings.Join(lines, "\n"),
		alerts.CardFields{CarryPR: pr, BudgetEUR: old.BudgetEUR}))
}

// successorMarker marks the issue of card id's successor, so a filing that
// stopped between the issue and its row finds it again.
func successorMarker(id string) string {
	return fmt.Sprintf("<!-- factoryd successor of %s -->", id)
}

// Successor files the successor of the stuck card in (task 6): a card of
// the same objective with the findings so far, the carried pull request
// and the card's budget, queued on the direct track under the
// work bound; a plan card's successor carries its key and the revision it
// ran against in its plan. It continues the old card's branch with the old
// card's base, as a plan card that goes on from another does, so its first
// session starts at that head and its clone holds the work: an interim
// commit a stop took, or work the old card took on through its from. An old card with no branch leaves it to start from main's tip. A
// successor's row lands first, with the old card's dependencies
// and its dependents, and its issue after, so a filing that stops part way
// runs again to the same one card: the row's identity holds the card and
// the marker holds the issue. It answers the successor as a human reads it
// (ShownName); its id is SuccessorID's.
func (r *flow) Successor(ctx context.Context, in activityio.SuccessorInput) (string, error) {
	old, repo, err := r.Task(ctx, in.TaskID)
	if err != nil {
		return "", err
	}
	t, found, err := r.store.Task(ctx, activityio.SuccessorID(old.ID))
	if err != nil {
		return "", err
	}
	pr := cmp.Or(in.PR, old.PRNumber)
	source := kernel.SourceSuccessor
	if old.Source == kernel.SourceMainFix { // main is red still: the pause names the successor below
		source = old.Source
	}
	if !found {
		p, ok, err := r.store.ProjectByRepository(ctx, old.Repository)
		if err != nil {
			return "", err
		}
		if !ok {
			return "", plans.ErrNoTrack(p)
		}
		head, err := r.ContinueBranch(ctx, old, kernel.Task{ID: activityio.SuccessorID(old.ID)})
		if err != nil && !errors.Is(err, ErrNoBranch) {
			return "", err
		}
		if t, err = plans.FileEntry(p, kernel.Task{ID: activityio.SuccessorID(old.ID), Priority: old.Priority, RiskClass: old.RiskClass,
			BudgetEUR: old.BudgetEUR, Objective: SuccessorObjective(old, in.Findings, pr, head != "", func(s string) string { return r.untrusted(old, s) }),
			Repository: old.Repository, Source: source, Parent: old.Parent, PlanKey: old.PlanKey, PlanRevision: old.PlanRevision, Rung: old.Rung,
			Image: old.Image, Author: old.Author, AuthorWriter: old.AuthorWriter, CarryPR: pr, ToolImage: old.ToolImage}); err != nil {
			return "", err
		}
		if err := admitCarry(&t, old); err != nil {
			return "", err
		}
		// plans.FileEntry gives a fresh intake card the project's process; the
		// successor continues the card it came from, like a retry does
		t.Process = old.Process
		if head != "" {
			t.SHA = old.SHA
		}
		if err := r.timeline.carryLateFindings(ctx, old.ID, t.ID); err != nil {
			return "", err
		}
		if err := r.store.CreateSuccessor(ctx, old.ID, t); err != nil {
			return "", err
		}
	}
	if pause, paused, err := r.store.QueuePause(ctx, old.Repository); err != nil {
		return "", err
	} else if paused && pause.FixTask == old.ID {
		if err := r.pauses.SetPauseFix(ctx, old.Repository, t.ID); err != nil {
			return "", err
		}
	}
	if t.IssueNumber == 0 {
		marker := successorMarker(old.ID)
		all, err := r.forgejo.Issues(ctx, repo.Owner, repo.Name)
		if err != nil {
			return "", fmt.Errorf("the successor of %s: search the issues: %w", old.ID, err)
		}
		title, body, _ := strings.Cut(t.Objective, "\n\n")
		if i := slices.IndexFunc(all, func(is forge.WebhookIssue) bool {
			return is.Poster.UserName == r.forgejo.BotUser && strings.Contains(is.Body, marker)
		}); i >= 0 {
			t.IssueNumber = all[i].Index
		} else {
			ref, err := r.forgejo.CreateIssue(ctx, repo.Owner, repo.Name, title, brief.IssueText(brief.Text{Why: t.Why, Summary: t.Summary, Body: body})+"\n\n"+marker)
			if err != nil {
				return "", fmt.Errorf("the successor of %s: file its issue: %w", old.ID, err)
			}
			t.IssueNumber = ref.Number
		}
		if err := r.forgejo.ReplaceIssueLabels(ctx, repo.Owner, repo.Name, t.IssueNumber, []string{LabelAgent, "state/queued"}); err != nil {
			return "", fmt.Errorf("the successor of %s: label its issue #%d: %w", old.ID, t.IssueNumber, err)
		}
		if err := r.store.SetTaskIssue(ctx, t.ID, t.IssueNumber); err != nil {
			return "", fmt.Errorf("the successor of %s: link its issue #%d: %w", old.ID, t.IssueNumber, err)
		}
		r.timeline.RecordEvent(ctx, t.ID, kernel.EventCardCreated, map[string]any{"by": r.forgejo.BotUser, "issue": t.IssueNumber, "successor_of": old.ID, "track": t.Track, "budget_eur": t.BudgetEUR})
		r.recordInherited(ctx, old, t)
	}
	r.showTakeOver(ctx, old, t)
	if err := r.cfg.Workflows.Start(ctx, t.ID); err != nil {
		log.Printf("task %s: start the successor %s: %v", old.ID, t.ID, err)
	}
	return cases.ShownName(t), nil
}

// RecordUsage keeps what the task used of its caps on its row. Agent time
// a poster's answer granted, the one grant that follows its own answer and
// raises PosterAttempts, counts an extra_time intervention when a person
// decided that answer (personAnswered). The audit's draw and the refunds
// are the factory's own, and a writer's change request at a cap counts in
// RecordGrant.
func (r *flow) RecordUsage(ctx context.Context, taskID string, u kernel.TaskUsage) error {
	t, _, err := r.store.Task(ctx, taskID)
	if err != nil {
		return err
	}
	if err := r.store.SetTaskUsage(ctx, taskID, u); err != nil {
		return err
	}
	if u.ExtraTime > t.Usage.ExtraTime && u.PosterAttempts > t.Usage.PosterAttempts && r.personAnswered(ctx, taskID) {
		process, track := ProcessTrack(ctx, r.store, t)
		r.cfg.Metrics.Intervened(ctx, InterventionExtraTime, process, track)
	}
	return nil
}

// personAnswered is whether task id's newest answer, the one a grant of
// agent time follows, is a person's decision: not the project agent's,
// whose rows name it as their actor in a person's turn too, nor the
// factory's own. A card with no answer row, or whose rows cannot be read,
// has none.
func (r *flow) personAnswered(ctx context.Context, id string) bool {
	events, err := r.store.TaskEvents(ctx, id, carddigest.CardDigestEvents)
	if err != nil {
		log.Printf("task %s: the answer behind its time grant: %v", id, err)
		return false
	}
	i := slices.IndexFunc(events, func(e kernel.Event) bool {
		return e.Kind == kernel.EventQuestionAnswered || e.Kind == kernel.EventSessionGranted
	})
	return i >= 0 && gateresults.IsPerson(events[i].Actor)
}

// capRefusals open the card of a task whose attempt the day's, the
// month's or the project's month cap cannot fund (roadmap 243), by the
// refusal of the cap that bounds it: no raise of the task's budget
// answers them.
var capRefusals = map[string]string{
	policy.RefusedDayCap:     "the day cap cannot fund a call",
	policy.RefusedMonthCap:   "the month cap cannot fund a call",
	policy.RefusedProjectCap: "the project's month cap cannot fund a call",
}

// floorUnread opens the floor's refusal of a model it cannot price.
const floorUnread = "the attempt's floor on "

// openingRefused is the start failure of a fresh session the task's own
// money cannot open (Runner.Funding), nil when it can or another refusal
// binds: at a cap the gateway refuses the session's first call, and the
// loop waits on the cap; a model the floor cannot price is not about the
// task's money, and opens too.
func (r *flow) openingRefused(ctx context.Context, taskID, model string) (*sessionfacts.StartFailure, error) {
	f, err := r.Funding(ctx, taskID, model)
	if err != nil || !f.Budget() {
		return nil, err
	}
	return &sessionfacts.StartFailure{Step: sessionfacts.StepBudget, Text: f.Why}, nil
}

// SessionAnswered reports whether the session of a task that began at in.Since
// got a model answer, and records the named start of one that did: a pod that
// started and made no answered call is no session. The ledger, not
// the timeline, is the fact the session cap counts. A session whose activity
// failed has no id: it counts, and no record names it.
func (r *flow) SessionAnswered(ctx context.Context, in activityio.SessionAnswerInput) (bool, error) {
	answered, err := r.store.ModelAnswered(ctx, in.TaskID, in.Since)
	if err != nil || !answered {
		return false, err
	}
	if in.SessionID != "" {
		if err := r.startFact(ctx, in); err != nil {
			return false, err
		}
	}
	return true, nil
}

// startFact writes the named start's fact row (roadmap 336), stamped with
// the time the session began, which the timeline's session_start holds as
// well: one row per card and session, whichever retry or reattachment
// records it, because the identity keeps the row single, so the sessions
// panel's lifetime count stays stable. A failed write is the activity's
// error: its retry writes the row instead of losing the start.
func (r *flow) startFact(ctx context.Context, in activityio.SessionAnswerInput) error {
	fact := metrics.SessionStartFact{Task: in.TaskID, Session: in.SessionID, Model: in.Model, Attempt: in.Attempt}
	t, ok, err := r.store.Task(ctx, in.TaskID)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("task %s: no such task", in.TaskID)
	}
	return r.timeline.RecordFactRow(ctx, fact.Event(in.TaskID, t.Repository, t.IssueNumber, in.Since))
}

// price is alias's price with its output limit (policy.Document.Limited).
func (r *flow) price(ctx context.Context, alias string) (policy.Price, error) {
	p, err := r.cfg.Prices.Price(ctx, alias)
	if err != nil {
		return policy.Price{}, err
	}
	return r.cfg.Policy().Document.Limited(alias, p)
}

// Funding is the floor of every session's start and of the console's
// answer (roadmap 243, plan A): no refusal (Why "") when the free headroom
// can fund a session's opening calls on model and the policy's floor of
// its rung, else the refusal naming the amount, with the cap that refuses
// it (Decision), "" for the card's own budget; the console offers Fund on
// the budget's. The gateway's hold math itself decides — what the holds take
// (policy.Fit, policy.Opening.Hold) against the free task, day, month and
// project headroom the gateway grants against (policy.FitResource;
// outstanding holds netted, roadmap 243) under the caps of the version in
// force — so the floor is read here, never restated. A model that cannot
// be priced refuses the attempt: nothing could bound its calls. A price
// table that cannot be read is an error, and the read is tried again. No model
// at all, a card with no alias whose class names no session_model, is not
// judged.
func (r *flow) Funding(ctx context.Context, taskID, model string) (activityio.Funding, error) {
	t, ok, err := r.store.Task(ctx, taskID)
	if err != nil {
		return activityio.Funding{}, err
	}
	if !ok {
		return activityio.Funding{}, activityio.TerminalError("no task row for %s", taskID)
	}
	if r.cfg.Prices == nil {
		return activityio.Funding{}, nil
	}
	// the version in force, as the floors below read it; the session reads
	// its task's pinned one (reportSession), which differs only when a
	// commit changed the class's session_model since the task started
	v := r.cfg.Policy()
	model = sessionfacts.SessionModel(v.Document, t, model)
	if model == "" {
		return activityio.Funding{}, nil
	}
	n, err := r.needOf(ctx, v, t, model, true)
	if err != nil {
		return activityio.Funding{}, err
	}
	if n.outage {
		return activityio.Funding{}, errors.New(n.unread)
	}
	if n.unread != "" {
		return activityio.Funding{Why: n.unread, Unread: true}, nil
	}
	req, need := n.req, n.eur
	own, free, err := r.store.Free(ctx, req, time.Now())
	if err != nil {
		return activityio.Funding{}, err
	}
	_, err = policy.FitResource(free, policy.HoldRequest{TaskID: taskID, Kind: policy.KindModel, Ref: req.Ref, Project: req.Project, EUR: need})
	if err == nil {
		return activityio.Funding{}, nil
	}
	var refused *policy.Refusal
	if !errors.As(err, &refused) {
		return activityio.Funding{}, err
	}

	// A session's figure is its ceiling, the reserve held out: it is
	// negative once the gates spent into the reserve, and the raise the
	// stop names (fundFor) covers that part too
	ceiling := policy.SessionHeadroom(own.Free(), req.ReserveEUR)
	left := math.Floor(ceiling*1000+1e-6) / 1000
	opens, state := activityio.BudgetRefused, fmt.Sprintf("%s EUR of the %s EUR budget remains", textutil.EUR(max(left, 0)), textutil.EUR(t.BudgetEUR))
	if free.Reserve > 0 {
		state = fmt.Sprintf("The card spent %s EUR of its %s EUR budget", textutil.EUR(own.Spent), textutil.EUR(t.BudgetEUR))
	}
	act := "Raise the budget and answer, or close the card."
	switch refused.Decision {
	case policy.RefusedDayCap:
		state = fmt.Sprintf("%s EUR of the day's %s EUR is free", textutil.EUR(max(free.Day, 0)), textutil.EUR(req.DayEUR))
		act = "Answer, and the attempt waits on its own for the UTC day's headroom, or reset the day's count in the console's status panel, or raise the day cap in policy.yaml by a commit."
	case policy.RefusedMonthCap:
		state = fmt.Sprintf("%s EUR of the month's %s EUR is free", textutil.EUR(max(free.Month, 0)), textutil.EUR(req.MonthEUR))
		act = "Reset the month's count in the console's status panel, or raise the month cap in policy.yaml by a commit, and answer, or wait for the next UTC month and answer."
	case policy.RefusedProjectCap:
		file := "projects/" + req.Project + ".yaml"
		state = fmt.Sprintf("%s EUR of the project's %s EUR month in %s is free", textutil.EUR(max(free.Project, 0)), textutil.EUR(req.ProjectEUR), file)
		act = "Reset the project's month count in the console's status panel, or raise the project's month cap in " + file + " by a commit, and answer, or wait for the next UTC month and answer."
	default:
		if own.Holds > 0 {
			if free.Reserve > 0 {
				state += fmt.Sprintf(", %s EUR is held by calls in flight (%d, the earliest expiring %s)", textutil.EUR(own.Held), own.Holds, alerts.Stamp(own.Expires))
			} else {
				state += fmt.Sprintf(" after outstanding holds of %s EUR (%d, the earliest expiring %s)", textutil.EUR(own.Held), own.Holds, alerts.Stamp(own.Expires))
			}
			act = "Wait for the holds to settle and answer (a released hold books its call's cost, an expired one is booked in full), or raise the budget and answer."
		}
		if free.Reserve > 0 {
			// the money stop: a session that reached its ceiling says
			// what the card spent, and what the review and the audit
			// still keep of the reserve the ceiling held out and what
			// they need; the board's ask names the amount to add
			state += fmt.Sprintf(", %s EUR is held for the review and the audit, which need %s EUR", textutil.EUR(free.Kept()), textutil.EUR(free.Reserve))
		}
	}
	decision := ""
	if o, ok := capRefusals[refused.Decision]; ok {
		opens, decision = o, refused.Decision
	}
	// the first line is the card's question row (escalationQuestion), cut
	// at 300 characters: it carries the actions, the state follows
	return activityio.Funding{Why: fmt.Sprintf("%s: %s\n%s, and %s needs %s EUR (%s). %s.", opens, act, state, n.call, textutil.EUR(need), n.measure, textutil.Capitalize(n.then)), Decision: decision}, nil
}

// attemptNeed is what an attempt of card t on model needs free to start,
// as the gateway's holds take it: the cheapest call, or with opening a
// session's opening calls as the newest recorded openings made them, and
// at least the floor of the model's rung. Beside the amount it keeps the
// hold request, the call it is for, how it was measured and what an
// attempt short of it meets. The amount is rounded up to the micro-euro,
// the grain the stop prints and every admission compares at. A price that
// cannot be read leaves unread the refusal that names it, and no amount;
// outage says the price table itself could not be read.
type attemptNeed struct {
	req                         policy.HoldRequest
	eur                         float64
	call, measure, then, unread string
	outage                      bool
}

// capsRequest is card t's request under v's caps: the factory's day and
// month caps and its project's month cap, as the gateway admits its calls.
func capsRequest(v policy.Version, t kernel.Task) policy.HoldRequest {
	project, projectEUR := v.ProjectCap(t.Repository)
	return policy.HoldRequest{TaskID: t.ID, DayEUR: v.Document.Budget.DayEUR, MonthEUR: v.Document.Budget.MonthEUR, Project: project, ProjectEUR: projectEUR}
}

// needOf reads card t's attemptNeed on model under version v.
func (r *flow) needOf(ctx context.Context, v policy.Version, t kernel.Task, model string, opening bool) (attemptNeed, error) {
	alias := policy.AliasOf(model)
	price, err := r.price(ctx, alias)
	if err != nil {
		// a model nobody can price is a hold nobody can bound: the
		// attempt is refused (roadmap 222, item 5)
		return attemptNeed{unread: fmt.Sprintf(floorUnread+"%s cannot be read: %s", alias, r.Scrub.String(err.Error())), outage: errors.Is(err, policy.ErrPriceTable)}, nil
	}
	req := capsRequest(v, t)
	req.Kind, req.Ref, req.Price = policy.KindModel, alias, price
	if opening {
		// a session's floor holds the card's gate reserve out of the
		// headroom as the gateway holds its calls to
		// (Limits.GateReserve): the session ceiling it reads is
		// budget - spent - reserve, and a card spent to it meets the
		// money stop, which names the spent EUR and the EUR held for
		// the review and the audit; without opening the cheapest call
		// reads the full headroom and its first call alone: the gateway
		// holds its calls to the session ceiling all the same
		req.ReserveEUR = v.Document.Limits.GateReserve()
	}
	// the cheapest call: no prompt and policy.MinCallTokens output tokens
	inf, cheapest := math.Inf(1), req
	cheapest.WantOut = policy.MinCallTokens
	h, _ := policy.Fit(policy.Free{Task: inf, Day: inf, Month: inf, Project: inf}, cheapest)
	need, call, measure, then := h.EUR, "the cheapest call on "+model, fmt.Sprintf("%d output tokens at the hold machinery's minimum", policy.MinCallTokens),
		"an answer would start an attempt whose first call cannot run"
	if opening {
		o, err := r.store.Opening(ctx, t.ID, alias)
		if err != nil {
			return attemptNeed{}, err
		}
		call, then = "a session's opening on "+model, "a session started now could not make its opening calls"
		measure = "no session's opening is recorded: " + measure
		eur, calls, err := o.Hold(req, func(ref string) (policy.Price, error) { return r.price(ctx, ref) })
		if err != nil {
			return attemptNeed{unread: fmt.Sprintf(floorUnread+"%s cannot be read: %s", alias, r.Scrub.String(err.Error())), outage: errors.Is(err, policy.ErrPriceTable)}, nil
		}
		if calls != nil {
			on := "it"
			if o.AnyRef {
				on = "any model, none on it being recorded"
			}
			asked := make([]string, len(calls))
			for i, c := range calls {
				asked[i] = fmt.Sprintf("%d bytes on %s asking %d output tokens", c.Bytes, c.Ref, c.WantOut)
				if c.WantOut == 0 {
					asked[i] = fmt.Sprintf("%d bytes on %s asking no output limit", c.Bytes, c.Ref)
				}
			}
			what := asked[0]
			if len(calls) > 1 {
				what = fmt.Sprintf("%d calls at once: %s", len(calls), strings.Join(asked, ", "))
			}
			need, measure = eur, fmt.Sprintf("%s, the largest of the newest %d sessions' openings on %s, as the holds count them", what, len(o.Sessions), on)
		}
		frontier := r.frontier(model)
		if floor := v.Document.Budget.SessionFloor(frontier); floor > need {
			key := "budget.session_floor_cheap_eur"
			if frontier {
				key = "budget.session_floor_frontier_eur"
			}
			need, call, measure, then = floor, "a session on "+model, "the session floor of its model, "+key+" in policy.yaml",
				"a session started now would run out of money before its work is done"
		}
	}
	return attemptNeed{req: req, eur: policy.CeilMicro(need), call: call, measure: measure, then: then}, nil
}

// CapResume is capLift's verdict on a wait on a cap. An end is on the
// timeline with its words.
func (r *flow) CapResume(ctx context.Context, in activityio.CapCheck) (activityio.CapResumed, error) {
	res, err := r.capLift(ctx, in)
	if err == nil && res.Resume {
		r.record(ctx, in.TaskID, "cap_resumed", map[string]any{"cap": in.Decision, "why": res.Why})
	}
	return res, err
}

// capLift reports whether a wait on a cap ends: at the period's turn, or
// once the cap no longer binds the session that runs next. The gateway may
// enforce the previous policy version for PolicyTTL after a load, so no
// wait ends before the version in force settles (Settles), nor on a
// refusal that came after it did, unless a human reset the cap's count
// since: the cap as enforced refused it, and a floor that funds meanwhile
// would loop sessions with no wait. Past that,
// the session's start must be funded as Funding reads it, every
// outstanding hold netted as the gateway nets it; the cap still refusing,
// or a model that cannot be priced, waits for the turn, and any other
// refusal ends the wait, the attempt's own floor asking its question. An
// end says why: the reset of the cap's count that lifted it, who made it
// and when, the cap in force, or the turn.
func (r *flow) capLift(ctx context.Context, in activityio.CapCheck) (activityio.CapResumed, error) {
	o, known := money.CapOpenings[in.Decision]
	if !known {
		return activityio.CapResumed{}, activityio.TerminalError("no cap is named %q", in.Decision)
	}
	why := "the UTC " + o.Period + " turned"
	var said kernel.Moments
	if !in.Turned {
		if r.cfg.Prices == nil {
			return activityio.CapResumed{}, nil
		}
		v := r.cfg.Policy()
		var reset *policy.CapReset
		var err error
		if settles := v.ActivatedAt.Add(gateway.PolicyTTL); time.Now().Before(settles) {
			return activityio.CapResumed{Settles: settles}, nil
		} else if !in.RefusedAt.IsZero() && !in.RefusedAt.Before(settles) {
			// a reset changes no version, yet restarts the count the
			// refusal came under
			if reset, err = r.newestReset(ctx, in.TaskID, o.Cap); err != nil {
				return activityio.CapResumed{}, err
			}
			if reset == nil || !reset.At.After(in.RefusedAt) {
				return activityio.CapResumed{}, nil
			}
		}
		f, err := r.Funding(ctx, in.TaskID, in.Model)
		if err != nil {
			return activityio.CapResumed{}, err
		}
		if f.Unread {
			return activityio.CapResumed{}, nil
		}
		if f.Why != "" && f.Decision == in.Decision {
			return activityio.CapResumed{}, nil
		}
		eur, err := r.capEUR(ctx, v, in)
		if err != nil {
			return activityio.CapResumed{}, err
		}
		why = fmt.Sprintf("the %s of %s EUR in policy version %d leaves room for a session", o.Name, textutil.EUR(eur), v.ID)
		if f.Why != "" {
			why = "the attempt's floor refuses otherwise: " + strings.SplitN(f.Why, "\n", 2)[0]
		} else if reset == nil {
			// a wait's own check: the period's newest reset is the likelier
			// lift when it is newer than the version in force; it only
			// words the end, so a failed read leaves the version's words
			found, err := r.newestReset(ctx, in.TaskID, o.Cap)
			if err != nil {
				log.Printf("task %s: the %s's newest reset: %v", in.TaskID, o.Name, err)
			} else if found != nil && !found.At.Before(v.ActivatedAt) {
				reset = found
			}
		}
		if reset != nil && f.Why == "" {
			why = fmt.Sprintf("the %s's count was reset at %s by %s", o.Name, said.Say(reset.At, carddigest.ResetLayout(reset.At, time.Now())), reset.Login)
		}
	}
	return activityio.CapResumed{Resume: true, Why: why, Moments: said}, nil
}

// capEUR is the cap of in's decision under v: the day's or the month's,
// or the month cap of the project of in's task.
func (r *flow) capEUR(ctx context.Context, v policy.Version, in activityio.CapCheck) (float64, error) {
	switch in.Decision {
	case policy.RefusedDayCap:
		return v.Document.Budget.DayEUR, nil
	case policy.RefusedMonthCap:
		return v.Document.Budget.MonthEUR, nil
	}
	t, ok, err := r.store.Task(ctx, in.TaskID)
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, activityio.TerminalError("no task row for %s", in.TaskID)
	}
	_, eur := v.ProjectCap(t.Repository)
	return eur, nil
}

// newestReset is the newest reset of cap in its UTC period at the
// runner's clock, a project's of task taskID's repository; nil without
// one.
func (r *flow) newestReset(ctx context.Context, taskID, cap string) (*policy.CapReset, error) {
	repository := ""
	if cap == policy.CapProject {
		task, ok, err := r.store.Task(ctx, taskID)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, activityio.TerminalError("no task row for %s", taskID)
		}
		repository = task.Repository
	}
	return r.store.NewestCapReset(ctx, cap, repository, time.Now())
}

// RunSession is one attempt: a fresh namespace with this session's own
// Forgejo token and service account (so the gateway mints this session its
// own LiteLLM key), one worker pod, supervision, and the session record.
// A retry after a crashed or stopped worker finds the dead session in the
// heartbeat, removes its namespace and pod with its credentials, and
// starts a new session carrying the dead one's findings, and its id as
// parent once it recorded an event.
// factoryd stopping ends the session gracefully first: the worker pushes
// its work in progress and the heartbeat carries its report.
func (r *flow) RunSession(ctx context.Context, in activityio.SessionInput) (activityio.SessionResult, error) {
	if in.RoomWaited {
		ctx = context.WithValue(ctx, roomWaitedKey{}, true)
	}
	t, repo, err := r.Task(ctx, in.TaskID)
	if err != nil {
		return activityio.SessionResult{}, named("task", err)
	}
	if FactoryPRSources(t.Source) {
		return activityio.SessionResult{}, activityio.TerminalError("card %s verifies a pull request the factory opened, and no session works on it: its checks and gates decide it", t.ID)
	}
	info := activity.GetInfo(ctx)
	s := sessionSpec{id: kernel.NewID("s-"), owner: r.ownerID(), activity: info.WorkflowExecution.RunID + "/" + info.ActivityID, parent: in.ParentSessionID, parentStop: in.ParentStop, parentOutcome: in.ParentOutcome, parentTrip: in.ParentTrip, parentDeadEnd: in.ParentDeadEnd,
		findings: in.Findings, answers: in.Answers, posterInfo: in.PosterInfo, model: in.Model, repo: repo, attempt: in.Attempt, checkInAsk: in.CheckInAsk,
		lastGates: in.LastGates, handover: in.Handover, holdStop: in.HoldStop, close: in.Close}
	v, err := r.pinnedVersion(ctx, in.PolicyVersion)
	if err != nil {
		return activityio.SessionResult{}, named("policy", err)
	}
	s.policy = v.Document
	// a timeline that cannot be read leaves the findings without their ids,
	// which answer_finding's refusal names
	tl, err := r.objects.Get(ctx, "sessions/"+t.ID+"/timeline.jsonl")
	if err != nil {
		log.Printf("task %s: read the timeline for the review findings' ids: %s", t.ID, r.Scrub.String(err.Error()))
	}
	_, s.reviewFindings = ReviewFindingsOf(tl)
	// the project decides whether replan is offered and which companions
	// the session reads: a read error offers none and clones none, and the
	// session runs
	if project, _, err := r.store.ProjectByRepository(ctx, t.Repository); err != nil {
		log.Printf("task %s: read the project of %s, so replan is not offered: %v", t.ID, t.Repository, err)
	} else {
		_, s.planTrack = plans.TrackClass(project, policy.TrackPlan)
		s.companions = project.Companions
	}
	s.sessions = cmp.Or(in.Sessions, s.policy.Limits.Sessions)
	s.agentTime, s.checkIn = cmp.Or(in.AgentTime, s.policy.Limits.AgentTime), cmp.Or(in.CheckIn, s.policy.Limits.CheckIn)
	s.checkinExtra, s.remaining = in.CheckinExtra, in.Remaining
	if s.docs, err = r.docRepo(ctx, t, in.PolicyVersion); err != nil {
		return activityio.SessionResult{}, named("document repository", err)
	}
	// the card's card in the plan its parent chain reaches gives the
	// role, whose guide the brief ends with, and the directories, which the
	// repository map lists; a plan's card the newest revision no longer
	// holds still builds its part of the plan
	pc, plan, planned, err := PlanCardOf(ctx, r.store, t)
	switch {
	case err != nil:
		return activityio.SessionResult{}, named("plan card", err)
	case planned:
		s.cardRole, s.directories = pc.Role, pc.Directories
	case kernel.IsPlanCard(t):
		s.cardRole = kernel.RoleFeature
	}
	s.step = "coding"
	if s.cardRole != "" {
		s.step = "coding-card"
	}
	s.change = v.StepChangeOf(t.Repository, s.step)
	opened, err := r.openedProofs(ctx, t, plan)
	if err != nil {
		return activityio.SessionResult{}, named("opened proofs", err)
	}
	if s.dropped, err = r.droppedOpened(ctx, t, plan); err != nil {
		return activityio.SessionResult{}, named("dropped proofs", err)
	}
	// the proofs are new files of the card's pull request: their lines
	// add to the card's line bound, set again by every session
	lines := 0
	for _, pp := range opened {
		s.proofs = append(s.proofs, harness.ProofFile{Path: pp.Path, Content: pp.Code})
		lines += codeLines(pp.Code)
	}
	if lines != t.Usage.ProofLines {
		if err := r.store.SetTaskProofLines(ctx, t.ID, lines); err != nil {
			return activityio.SessionResult{}, named("proof lines", err)
		}
		t.Usage.ProofLines = lines
	}
	// a carry card's pull request: its head reaches the clone as branch
	// pull/<n>, and the session's facts say so, because the sandbox holds
	// no git credential to fetch it mid-session
	s.pull = t.CarryPR
	// a plan card's first session, its successor's too, pins the revision
	// it runs against (piece 10); the merge refuses a card the plan has
	// since passed
	if kernel.IsPlanCard(t) && t.PlanRevision == 0 {
		rev, ok, err := r.store.PlanRevision(ctx, t.Parent, 0)
		if err != nil {
			return activityio.SessionResult{}, named("plan revision", err)
		}
		if ok {
			if err := r.store.SetTaskPlanRevision(ctx, t.ID, rev.Revision); err != nil {
				return activityio.SessionResult{}, named("plan revision", err)
			}
			t.PlanRevision = rev.Revision
		}
	}
	if !planned && AuthorStanding(t) == harness.StandingWriter {
		_, body, _ := strings.Cut(t.Objective, "\n\n")
		s.directories = alerts.CardOf(body).Directories
	}
	if t.Source == kernel.SourceBump {
		if s.pins, err = pinFiles(ctx, r.forgejo, repo); err != nil {
			return activityio.SessionResult{}, named("pin files", err)
		}
	}
	if err := r.forgejo.EnsureFork(ctx, repo); err != nil {
		return activityio.SessionResult{}, named("fork", err)
	}
	// a plan's work its first revert took off main is on its salvage
	// branch, which a card that lands it again applies from
	if kernel.IsPlanCard(t) {
		pair, err := r.salvagePair(ctx, repo, t.Parent)
		if err != nil {
			return activityio.SessionResult{}, named("salvage branch", err)
		}
		if pair != "" {
			s.branches = []string{pair}
		}
	}
	// the branch head, when the branch exists, is where every attempt
	// continues: the push of an earlier attempt, or of a session that died
	// after pushing, which a non-force push must build on
	var baseNote string
	if s.startRef, baseNote, err = r.startRef(ctx, &t, repo, in.StartRef); err != nil {
		return activityio.SessionResult{}, named("start ref", err)
	}
	if baseNote != "" {
		s.findings = append(slices.Clone(s.findings), baseNote)
	}
	s.base = t.SHA
	var dead sessionProgress
	if activity.HasHeartbeatDetails(ctx) && activity.GetHeartbeatDetails(ctx, &dead) == nil && dead.SessionID != "" {
		if dead.Events > 0 {
			// the dead session left a record, which every event extends
			s.parent, s.parentOutcome, s.parentTrip, s.parentDeadEnd = dead.SessionID, "", "", false
			s.parentStop = fmt.Sprintf("factoryd's run of it ended without an outcome after at least %d events", dead.Events)
		}
		if dead.Running {
			s.findings = slices.Concat(in.Findings, []string{fmt.Sprintf(
				"session %s stopped after %d events without finishing; continue from the branch as it is", dead.SessionID, dead.Events)})
		}
	}
	live, gone, err := r.takeLive(ctx, t.ID, &s)
	if err != nil {
		return activityio.SessionResult{}, err
	}
	switch {
	case live != nil:
		s.id, s.parent, s.parentStop, s.parentOutcome, s.parentTrip, s.parentDeadEnd, s.findings = live.SessionID, in.ParentSessionID, in.ParentStop, in.ParentOutcome, in.ParentTrip, in.ParentDeadEnd, in.Findings
		s.model = rowModel(t, s.model)
		if s.startRef, s.landed, err = r.reattachStart(ctx, t, repo, *live); err != nil {
			return activityio.SessionResult{}, named("reattach start", err)
		}
	case gone != nil:
		// the pod this activity ran went while factoryd was away
		last := ""
		if s.startRef != s.base {
			last = s.startRef
		}
		death := r.deathOf(ctx, sessionfacts.DeathInput{Ns: gone.Namespace, Pod: gone.Pod, Uid: gone.PodUID, Node: gone.Node, Boot: gone.BootID,
			Started: gone.StartedAt, Ended: time.Now(), StoppedByFactory: gone.StoppingAt != nil, AfterRestart: true})
		// a fresh session replaces it: its end went free
		death.Lines = kube.GateLines(death, last, true)
		r.putDeath(ctx, t.ID, gone.SessionID, death)
		s.findings = slices.Concat(s.findings, death.Lines)
	}
	hb := startHeartbeat(ctx, s.id)
	defer hb.stop()
	if s.startRef != s.base {
		if s.startWip, s.interimStart, err = r.interimStart(ctx, repo, s.startRef, s.base); err != nil {
			return activityio.SessionResult{}, named("start commit", err)
		}
	}

	if live == nil {
		if err := r.completion.reconcile(ctx, t.ID); err != nil {
			return activityio.SessionResult{}, named("revoke leftover credentials", err)
		}
	}
	cleanup := context.WithoutCancel(ctx)
	// detached: factoryd is stopping, or Temporal lost this attempt, and the
	// session runs on for the retry; its sandbox and credentials stay
	detached, superseded := false, false
	defer func() {
		if detached || superseded {
			return
		}
		r.forgetNamespace(cleanup, t.ID)
		if err := r.completion.reconcile(cleanup, t.ID); err != nil {
			log.Printf("task %s: revoke session %s credentials: %v", t.ID, s.id, err)
		}
	}()
	var left time.Duration
	var startedAt time.Time
	if live == nil {
		// a stopping factoryd starts no session: the retry on the next one does
		if stopped(activity.GetWorkerStopChannel(ctx)) {
			return activityio.SessionResult{}, errWorkerStop
		}
		if f, err := r.openingRefused(ctx, t.ID, s.model); err != nil {
			return activityio.SessionResult{}, named("budget floor", err)
		} else if f != nil {
			res := sessionResult(s, sessionOutcome{start: f})
			res.Model = s.model
			return res, nil
		}
		// a structure rule that refused the card past its corrections:
		// the architect's case comes before the next session, and an
		// audit card's audit before its first
		if stop, due, err := r.ArchitectStop(ctx, t); err != nil && IsAuditCard(t) {
			return activityio.SessionResult{}, named("the architect's audit", err)
		} else if err != nil {
			log.Printf("task %s: read whether the architect decides: %v", t.ID, err)
		} else if due {
			return activityio.SessionResult{SessionID: s.id, Outcome: activityio.OutcomeEscalate, Summary: stop.Reason, Reason: stop.Reason,
				Kind: stop.Kind, StartFailed: true, Model: s.model}, nil
		}
		s.images = r.issueImages(ctx, t, s.policy, in.AnswerComments)
		// least privilege: read on the task's repository, the
		// bot's fork (a resumed branch's head is on the fork) and the
		// project's document repository for the clone init container,
		// nothing else on sf; the write token on the fork is minted when
		// the worker asks for it, its agent dead (answerPush)
		base, err := r.forgejo.MintToken(ctx, BaseTokenName(t.ID), "read:repository", s.readable(r.forgejo.Fork(repo)))
		if err != nil {
			return activityio.SessionResult{}, named("read token", err)
		}
		// freshNamespace deletes a leftover namespace first, and with it any
		// pod a dead session left running
		if s.cache, s.image, err = r.setupNamespace(ctx, &t, base); err != nil {
			return activityio.SessionResult{}, named("namespace", err)
		}
		release, err := r.takeRoom(ctx, t, &s, activity.GetWorkerStopChannel(ctx))
		if err != nil {
			return activityio.SessionResult{}, err
		}
		defer release()
		s.placed = release
		if left, err = r.agentTimeLeft(ctx, t.ID, s.agentTime, s.remaining); err != nil {
			return activityio.SessionResult{}, named("agent time", err)
		}
		startedAt = time.Now()
		r.record(ctx, t.ID, "session_start", map[string]any{
			"session": s.id, "parent": s.parent, "model": s.model, "attempt": in.Attempt, "start_ref": s.startRef, "findings": s.findings, "answers": s.answers,
			"poster_info": s.posterInfo, "session_step": s.step})
	} else {
		left, startedAt = live.Deadline.Sub(live.StartedAt), live.StartedAt
		if !live.Briefed {
			s.images = r.issueImages(ctx, t, s.policy, in.AnswerComments)
		}
		r.record(ctx, t.ID, "session_reattached", map[string]any{"session": s.id, "pod": live.Pod, "lines": live.Lines, "attempt": in.Attempt})
	}
	if s.checkinExtra > 0 || in.RoomExtra > 0 {
		s.ceiling = activity.GetInfo(ctx).Deadline.Add(-activityio.SessionGrace)
	}
	s.latest = activity.GetInfo(ctx).Deadline.Add(-activityio.SessionGrace)
	s.added, s.budget = t.Usage.TimeAdded(), t.BudgetEUR
	switch {
	case live == nil && in.RoomExtra > 0:
		s.added = in.TimeAdded
	case live != nil && live.TimeAdded != nil:
		// the raises the live row's deadline holds: one made while factoryd
		// was away is past them
		s.added = *live.TimeAdded
	}
	if live != nil && live.BudgetEUR != nil {
		s.budget = *live.BudgetEUR
	}
	began := textutil.RFC3339(startedAt)
	out, err := r.runSession(ctx, t, r.agentNamespace(t.ID), s, left, hb.update, activity.GetWorkerStopChannel(ctx), live)
	superseded, detached = out.superseded, out.detached
	if out.superseded {
		// the newer attempt records the session's end: this one writes
		// nothing more
		return activityio.SessionResult{}, errSuperseded
	}
	if err != nil {
		if detached {
			// the row and the last heartbeat are what the retry resumes from
			activity.RecordHeartbeat(ctx, hb.snapshot())
			r.record(cleanup, t.ID, "session_detached", map[string]any{"session": s.id, "attempt": in.Attempt, "started": began})
			return activityio.SessionResult{}, err
		}
		r.record(cleanup, t.ID, "session_end", map[string]any{"session": s.id, "parent": s.parent, "model": s.model, "attempt": in.Attempt,
			"outcome": "aborted", "summary": err.Error(), "commit": out.commit, "started": began, ranKey: out.ran.Milliseconds()})
		return activityio.SessionResult{}, err
	}
	if out.model != "" {
		s.model = out.model
	}
	if out.overHold, err = r.store.OverHoldCall(ctx, t.ID, startedAt); err != nil {
		return activityio.SessionResult{}, err
	}
	res := sessionResult(s, out)
	res.Model, res.Started = s.model, startedAt
	if d := out.decision; d != nil && d.Action == sessionfacts.ActionRevert {
		if commit, err := r.LandCardRevert(ctx, t, d.Merge); err != nil {
			res.Findings = append(res.Findings, fmt.Sprintf("The factory did not put the revert of %s on this card's branch: %s. Call `revert_card` again, or fix main another way.", textutil.ShortSHA(d.Merge), r.Scrub.String(err.Error())))
		} else {
			res.Outcome, res.Commit, res.Summary = activityio.OutcomePushed, commit, fmt.Sprintf("Reverts the merge %s: %s", textutil.ShortSHA(d.Merge), d.Reason)
		}
	}
	if res.Outcome == activityio.OutcomeNoPush && out.commit != "" {
		// the card's budget stopped the session after its worker pushed the
		// work in progress: the branch goes to verification, no later
		// session of the card could pick the work up
		refused, err := r.store.BudgetRefused(ctx, t.ID, startedAt)
		if err != nil {
			return activityio.SessionResult{}, err
		}
		if refused {
			res.Outcome = activityio.OutcomePushed
		}
	}
	if res.Outcome == activityio.OutcomePushed {
		r.timeline.RecordEvent(ctx, t.ID, kernel.EventSessionPushed, map[string]any{"session": s.id, "model": policy.AliasOf(s.model), "attempt": in.Attempt,
			"minutes": math.Round(time.Since(startedAt).Minutes()*10) / 10})
	}
	if res.Outcome != activityio.OutcomePushed {
		// no later session could spend: the card waits on the cap
		// (awaitCap). A month's or a project's stays an escalation, whose
		// wait ends on its own as the day's does
		refused, err := r.store.CapRefusal(ctx, t.ID, startedAt)
		if err != nil {
			return activityio.SessionResult{}, err
		}
		switch {
		case refused == nil:
		case refused.Decision == policy.RefusedDayCap:
			res.Outcome, res.Capped = activityio.OutcomeDayCap, refused
		default:
			res.Outcome, res.Reason, res.Kind, res.Capped = activityio.OutcomeEscalate, money.CapRefused(refused.Refusal), money.CapKind(refused.Decision), refused
		}
	}
	if res.Outcome == activityio.OutcomeNoPush {
		refused, err := r.providerRefusal(ctx, t.ID, startedAt, res.Summary)
		if err != nil {
			return activityio.SessionResult{}, err
		}
		if refused.Status != 0 {
			res.Outcome, res.Status, res.Reason = activityio.OutcomeProviderRefused, refused.Status, refused.Reason
			res.Until, res.Words = refused.Until, refused.Words
		}
	}
	events := r.sessionTranscript(ctx, t.ID, s.id)
	end := map[string]any{"session": s.id, "parent": s.parent, "model": s.model, "attempt": in.Attempt,
		"outcome": res.Outcome, "summary": res.Summary, "started": began, ranKey: out.ran.Milliseconds()}
	cause := ""
	if res.Death != nil {
		res.Death.Lines = kube.GateLines(*res.Death, lastPushOf(s, out), res.Outcome == activityio.OutcomePlatformKilled)
		r.putDeath(ctx, t.ID, s.id, *res.Death)
		// the pod's events stay on the stored record: the result rides the
		// card's stops into the case facts, which a model reads
		death := *res.Death
		death.Events = nil
		res.Death = &death
		if death.Class != kube.DeathUnknown {
			cause = death.Short()
			end["cause"] = cause
		}
	}
	r.record(ctx, t.ID, "session_end", end)
	if res.Outcome != activityio.OutcomeNotStarted && !res.StartFailed {
		// the end's fact row beside its timeline line (roadmap 336): no
		// summary, which the line alone keeps; a session the worker never
		// started or could not start is no session to end. A failed write
		// is the session's error, not a log line: the retry runs a new
		// session whose own end is the fact the identity keeps single.
		ended := time.Now()
		fact := metrics.SessionEndFact{Session: s.id, Attempt: in.Attempt, Outcome: string(res.Outcome), Cause: cause, Started: startedAt}
		if err := r.timeline.RecordFactRow(ctx, fact.Event(t.ID, t.Repository, t.IssueNumber, ended)); err != nil {
			return activityio.SessionResult{}, named("session end fact", err)
		}
		// where the session's time went, from its transcript; a transcript
		// that could not be read gives no row rather than a session of no
		// commands
		if events != nil {
			_, project, _ := r.cfg.Policy().ProjectOf(t.Repository)
			spent := SessionTimeOf(events, project.CommandClassOf())
			spent.Session, spent.Attempt, spent.Started = s.id, in.Attempt, startedAt
			if err := r.timeline.RecordFactRow(ctx, spent.Event(t.ID, t.Repository, t.IssueNumber, ended)); err != nil {
				return activityio.SessionResult{}, named("session time fact", err)
			}
		}
	}
	if res.Outcome == activityio.OutcomePushed {
		r.record(ctx, t.ID, "pushed", map[string]any{"session": s.id, "branch": sessionfacts.TaskBranch(t), "commit": res.Commit})
		// a session that ended without its last word keeps the one before
		if out.agentText != "" {
			if err := r.store.SetAgentSummary(ctx, t.ID, textutil.Truncate(out.agentText, MaxAgentSummary)); err != nil {
				return activityio.SessionResult{}, err
			}
		}
	}
	return res, nil
}

// sessionTranscript is the session's recorded events; nil when none was
// kept or the read failed, which is logged: an unreadable transcript must
// not fail the session that wrote it.
func (r *flow) sessionTranscript(ctx context.Context, taskID, session string) []harness.Event {
	if r.timeline == nil || r.timeline.Objects == nil {
		return nil
	}
	b, err := r.timeline.Objects.Get(ctx, "sessions/"+taskID+"/"+session+".jsonl")
	if err != nil {
		log.Printf("task %s: session %s's transcript: %v", taskID, session, err)
		return nil
	}
	var events []harness.Event
	for len(b) > 0 {
		var line []byte
		line, b, _ = bytes.Cut(b, []byte("\n"))
		var ev harness.Event
		if err := json.Unmarshal(line, &ev); err == nil {
			events = append(events, ev)
		}
	}
	return events
}

// providerRefusal is the provider's refusal of the session begun at since
// (Status 0: none), with the worker's message said, else the audit's. A
// refusal the gateway audited refused_provider_limit carries the named
// limit's reset and the provider's words; its reset is what the card
// holds to (versionProviderFreeze).
func (r *flow) providerRefusal(ctx context.Context, taskID string, since time.Time, said string) (plans.ProviderWait, error) {
	decision, reason, ok, err := r.store.ProviderRefusal(ctx, taskID, since)
	if err != nil || !ok {
		return plans.ProviderWait{}, err
	}
	if decision == gateway.RefusedProviderLimit {
		// the reset the gateway read is what the card holds to
		// (versionProviderFreeze); a reason whose reset does not read
		// again — a version the gateway writes and this factoryd does not
		// — names no moment, so the refusal keeps today's ladder
		until, words := limitReset(reason)
		return plans.ProviderWait{Status: http.StatusTooManyRequests, Reason: cmp.Or(said, reason), Until: until, Words: words}, nil
	}
	if providerStatus(reason) == 0 {
		return plans.ProviderWait{}, nil
	}
	return plans.ProviderWait{Status: providerStatus(reason), Reason: cmp.Or(said, reason)}, nil
}

// limitReset reads the reset and the provider's words out of a
// refused_provider_limit audit's reason, "provider limit for class c:
// reset <RFC3339>: <words>", the one shape the gateway writes it in
// (server.go); an unreadable reason names no reset.
func limitReset(reason string) (time.Time, string) {
	_, rest, ok := strings.Cut(reason, ": reset ")
	if !ok {
		return time.Time{}, ""
	}
	stamp, words, _ := strings.Cut(rest, ": ")
	t, err := time.Parse(time.RFC3339, stamp)
	if err != nil {
		return time.Time{}, ""
	}
	return t, words
}

// LimitResume tells a card holding a provider-limit wait whether the
// version in force still runs its class on model: the policy load wake
// ends the hold when the class's model moved, and keeps it when it did
// not. model is the model the refused session ran on, which may carry the
// opencode provider prefix ("factory/small"), while the class's models
// are the aliases the gateway sees ("small").
func (r *flow) LimitResume(ctx context.Context, taskID, model string) (bool, error) {
	tc, err := r.TaskConfig(ctx, taskID, 0)
	if err != nil {
		return false, err
	}
	return model != "" && !slices.Contains(tc.ClassModels, policy.AliasOf(model)), nil
}

// startRef is where a session starts: the branch's head, else the given
// ref, else the task's stamped base — the head of the card's base branch when
// the row carries no stamp yet, written once. A retry, or any later session
// start, reads the existing stamp, the fork point the first stamp recorded,
// instead of re-reading that head: a base branch that moved during the session
// must not re-stamp a commit the branch was not cut from. note is what t's
// agent must know of its stage's branch (stageHead).
func (r *flow) startRef(ctx context.Context, t *kernel.Task, repo kernel.Repo, given string) (start, note string, err error) {
	fork := r.forgejo.Fork(repo)
	own, err := r.forgejo.BranchHeadSHA(ctx, fork.Owner, fork.Name, sessionfacts.TaskBranch(*t))
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		return "", "", fmt.Errorf("branch head: %w", err)
	}
	stage := ""
	if t.OffMain() {
		// the stage's branch exists from here on, whatever t starts from
		if stage, note, err = r.stageHead(ctx, *t, repo, own); err != nil {
			return "", "", err
		}
		if own != "" {
			dropped, err := r.builtOnDropped(ctx, *t, repo, own, stage)
			if err != nil {
				return "", "", fmt.Errorf("does the branch of %s hold work that came off its stage: %w", t.ID, err)
			}
			if dropped {
				if err := r.forgejo.DeleteBranch(ctx, fork.Owner, fork.Name, sessionfacts.TaskBranch(*t)); err != nil {
					return "", "", err
				}
				own, given, t.SHA = "", "", ""
				note = strings.TrimSpace(note + " " + fmt.Sprintf("The branch that this card was to go on from holds work that came off its stage. So this card starts from %s without the work of that branch.", t.Base))
			}
		}
	}
	switch {
	case own != "" && t.LandsStage() && t.SHA == "":
		// an earlier start put the stage on the card's branch and stopped there
		base, err := r.forgejo.MergeBase(ctx, repo.Owner, repo.Name, kernel.MainBranch, fork.Owner, own)
		if err != nil {
			return "", "", err
		}
		return own, note, r.stampBase(ctx, t, base)
	case own != "":
		return own, note, nil
	case t.LandsStage():
		base, err := r.integrationStart(ctx, *t, repo, stage)
		if err != nil {
			return "", "", fmt.Errorf("put the stage's work on the branch of its last card: %w", err)
		}
		return stage, note, r.stampBase(ctx, t, base)
	case given != "":
		return given, note, nil
	case t.SHA != "":
		return t.SHA, note, nil
	case t.OffMain():
		return stage, note, r.stampBase(ctx, t, stage)
	}
	main, err := r.forgejo.BranchHeadSHA(ctx, repo.Owner, repo.Name, kernel.MainBranch)
	if err != nil {
		return "", "", fmt.Errorf("main head: %w", err)
	}
	return main, "", r.stampBase(ctx, t, main)
}

// stampBase stores base as the commit card t's work is measured from.
func (r *flow) stampBase(ctx context.Context, t *kernel.Task, base string) error {
	t.SHA = base
	return r.store.SetTaskSHA(ctx, t.ID, base)
}

// reattachStart is a reattached session's start and what its interim
// pushes landed. The start is the commit its pod was made with (REPO_SHA),
// and the landed tip the branch's head when it is an interim commit on that
// start, the one shape this session's interim pushes leave. Any other head
// that descends from the start is the session's own end push, whose result
// line may be all that is left to read: the start is that head, so the
// result reads the push from the branch, and no interim push replaces it,
// since none descends from it. A head from another history is no push of
// this session: the start stays the pod's, and nothing landed.
func (r *flow) reattachStart(ctx context.Context, t kernel.Task, repo kernel.Repo, l sessionfacts.LiveSession) (string, *wipTip, error) {
	env, err := r.kube.PodEnv(ctx, l.Namespace, l.Pod, workerContainer)
	if err != nil {
		return "", nil, err
	}
	start, landed := env["REPO_SHA"], &wipTip{}
	if start == "" {
		return "", nil, fmt.Errorf("pod %s holds no REPO_SHA", l.Pod)
	}
	fork := r.forgejo.Fork(repo)
	head, err := r.forgejo.BranchHeadSHA(ctx, fork.Owner, fork.Name, sessionfacts.TaskBranch(t))
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return start, landed, nil
	case err != nil:
		return "", nil, fmt.Errorf("branch head: %w", err)
	case head == start:
		return start, landed, nil
	}
	wip, parent, err := r.wipCommit(ctx, repo, head)
	if err != nil {
		return "", nil, fmt.Errorf("read commit %s: %w", head, err)
	}
	if wip && parent == start {
		landed.set(head)
		return start, landed, nil
	}
	if on, err := r.forgejo.Reaches(ctx, fork.Owner, fork.Name, head, start); err != nil {
		return "", nil, fmt.Errorf("does %s descend from %s: %w", head, start, err)
	} else if !on {
		return start, landed, nil
	}
	return head, landed, nil
}

// maxWipWalk bounds how many interim commits interimStart follows.
const maxWipWalk = 32

// wipCommit reads sha on the fork: whether the interim push wrote it (its
// committer is wipEmail), and its first parent. The one predicate every
// path asks of a head: an interim commit is never judged, approved, opened
// as a pull request or merged as finished work.
func (r *flow) wipCommit(ctx context.Context, repo kernel.Repo, sha string) (wip bool, parent string, err error) {
	return r.wipCommitIn(ctx, r.forgejo.Fork(repo), sha)
}

// wipCommitOfPR is wipCommit on sha, a pull request's head, read on its
// base repository repo: Forgejo keeps the head there (refs/pull/N/head)
// wherever the branch lives, and the fork that holds it may be one
// factoryd's token cannot read, factory-projects' for a template update.
func (r *flow) wipCommitOfPR(ctx context.Context, repo kernel.Repo, sha string) (wip bool, parent string, err error) {
	return r.wipCommitIn(ctx, repo, sha)
}

// headReads bounds the reads of a commit Forgejo answers 404 for, ChecksPoll
// apart.
const headReads = 6

// wipCommitIn reads sha on holder. A push to a pull request's branch on a
// fork reaches the base repository (refs/pull/N/head) only once Forgejo's
// pull request queue has run, a moment later: a 404 is read again, and
// stands after headReads reads.
func (r *flow) wipCommitIn(ctx context.Context, holder kernel.Repo, sha string) (wip bool, parent string, err error) {
	email, parent, err := r.forgejo.CommitCommitter(ctx, holder.Owner, holder.Name, sha)
	for i := 1; i < headReads && errors.Is(err, kernel.ErrNotFound); i++ {
		select {
		case <-ctx.Done():
			return false, "", ctx.Err()
		case <-time.After(r.cfg.ChecksPoll):
		}
		email, parent, err = r.forgejo.CommitCommitter(ctx, holder.Owner, holder.Name, sha)
	}
	if errors.Is(err, kernel.ErrNotFound) {
		err = fmt.Errorf("%s/%s still does not hold it after %s: %w", holder.Owner, holder.Name, (headReads-1)*r.cfg.ChecksPoll, err)
	}
	return email == wipEmail, parent, err
}

// refuseWip is the refusal of a gate asked to judge, approve or merge an
// interim commit, read on holder: the base repository for a pull request's
// head (wipCommitOfPR), the agent's fork before the pull request opens.
func (r *flow) refuseWip(ctx context.Context, holder kernel.Repo, sha string) error {
	if sha == "" {
		return nil
	}
	if wip, _, err := r.wipCommitIn(ctx, holder, sha); err != nil {
		return fmt.Errorf("read commit %s: %w", sha, err)
	} else if wip {
		return temporal.NewNonRetryableApplicationError(fmt.Sprintf("commit %s is an interim push's work in progress, not finished work: no gate judges, approves or merges it, and the session's end push lands the commit they judge", sha), activityio.ErrWipHead, nil)
	}
	return nil
}

// interimStart reads whether a session that starts on start has pushed
// nothing of its own: wip says start itself is an interim commit; interim
// says the interim commits stacked on it lead down to the card's base
// without a session's push between, so no push credit is lost. A walk past
// maxWipWalk commits counts as a push.
func (r *flow) interimStart(ctx context.Context, repo kernel.Repo, start, base string) (wip, interim bool, err error) {
	head := start
	for i := 0; i < maxWipWalk && head != base && head != ""; i++ {
		isWip, parent, err := r.wipCommit(ctx, repo, head)
		if err != nil {
			return false, false, err
		}
		if i == 0 {
			wip = isWip
		}
		if !isWip {
			return wip, false, nil
		}
		head = parent
	}
	return wip, head == base, nil
}

// lastPushOf is the session's last push: its own, else its interim one,
// else the branch's at its start.
func lastPushOf(s sessionSpec, out sessionOutcome) string {
	last := cmp.Or(out.commit, out.wip)
	if last == "" && s.startRef != s.base {
		last = s.startRef
	}
	return last
}

// sessionResult maps a session's end onto the outcome the workflow acts on.
// Where a stop took the work leads the findings on every path.
func sessionResult(s sessionSpec, out sessionOutcome) (res activityio.SessionResult) {
	defer func() {
		if out.stopWork != "" {
			res.Findings = slices.Insert(res.Findings, 0, out.stopWork)
		}
		// the cluster ended a session this factoryd had not stopped for a
		// decision: a stop it sent keeps its decision
		if d := out.death; d != nil && d.Class == kube.DeathPlatform && !d.Decided && res.Outcome == activityio.OutcomeNoPush {
			res.Outcome = activityio.OutcomePlatformKilled
		}
	}()
	res = activityio.SessionResult{SessionID: s.id, Outcome: activityio.OutcomeNoPush, CheckIn: out.checkIn, Death: out.death}
	if out.start != nil {
		// every next session would fail the same way: a human fixes the
		// cause, and the answer starts the next session
		res.Outcome, res.Summary, res.Reason, res.Kind, res.StartFailed = activityio.OutcomeEscalate, out.start.Error(), out.start.Escalation(sessionfacts.ThenAnswer), out.start.CaseKind(), true
		return res
	}
	// a session that finished and pushed goes to verification, even when a
	// stop or a check-in raced its finish
	if out.result != nil && out.result.Success && out.commit != "" {
		res.Outcome, res.Commit, res.Summary = activityio.OutcomePushed, out.commit, out.result.Summary
		return res
	}
	// a session that finished with nothing new on top of the work in
	// progress an earlier stop pushed: that work is its result
	if out.result != nil && out.result.Success && out.commit == "" && out.wip == "" && s.startRef != "" && s.startRef != s.base && !s.startWip {
		res.Outcome, res.Commit, res.Summary = activityio.OutcomePushed, s.startRef, andSentence(out.result.Summary, "The branch already held "+s.startRef+".")
		return res
	}
	res.LastMessage = textutil.Truncate(out.agentText, maxHandoverMessage)
	if out.trip != nil {
		// the trip's commit is the session's own push, else the last
		// interim push of its work in progress
		res.Trip, res.Commit = string(out.trip.Kind), cmp.Or(out.commit, out.wip)
		res.Findings = out.stopReport()
		if out.trip.Stuck != "" {
			res.Findings = append([]string{out.trip.Stuck}, res.Findings...)
		}
	}
	// the check-in at the session's start stopped it: no conversation ran,
	// so no adapter verdict or trip can apply
	if out.checkIn != nil {
		switch out.checkIn.Decision {
		case cases.RungHandUp:
			res.Outcome, res.Summary, res.Reason = activityio.OutcomeCheckinHuman, out.checkIn.Reason, out.checkIn.Reason
			return res
		case sessionfacts.CheckHandover:
			// a mid-session handover is not the escalate a stop would read;
			// a start-moment one falls through to the result's own shape,
			// as does a later stop of its session
			if out.trip != nil && out.checkIn.Record != nil && out.checkIn.Record.Moment == sessionfacts.CheckInSession {
				res.Summary = fmt.Sprintf("check-in: handover after %s", out.trip.Kind)
				return res
			}
		}
	}
	switch {
	case out.trip != nil && out.trip.Kind == sessionfacts.TripWallClock:
		res.Outcome, res.Summary = activityio.OutcomeWallClock, "supervision trip: "+string(sessionfacts.TripWallClock)
		return res
	case out.trip != nil && out.decision != nil:
		d := out.decision
		res.Summary = fmt.Sprintf("check-in: %s after %s: %s", d.Action, out.trip.Kind, out.trip.Detail)
		if d.Guidance != "" {
			res.Findings = append(res.Findings, "supervisor guidance: "+d.Guidance)
		}
		if out.trip.Kind == sessionfacts.TripLoop {
			res.Findings = append(res.Findings, loopFinding(out.trip.Detail))
		}
		switch {
		case out.trip.Kind == sessionfacts.TripAgentInfoRequest:
			res.Outcome, res.Reason, res.Asked, res.Kind = activityio.OutcomeNeedsInfo, d.Reason, d.Asked, casekinds.CaseAgentRequestInfo
		case out.trip.Kind == sessionfacts.TripAgentToolRequest:
			res.Outcome, res.Reason, res.Tool, res.Need, res.Commit = activityio.OutcomeMissingTool, d.Reason, d.Tool, d.Need, cmp.Or(out.commit, out.wip)
		case d.Action == sessionfacts.ActionRevert:
			// the revert's landing makes it a push (landCardRevert)
		case d.Action == sessionfacts.ActionRedirect:
			res.Outcome, res.DeadEnd = activityio.OutcomeRedirect, d.Judged
		case d.Action == sessionfacts.ActionRetryStronger:
			res.Outcome, res.DeadEnd = activityio.OutcomeRetryStronger, d.Judged
		case d.Action == sessionfacts.ActionClose:
			res.Outcome, res.Reason = activityio.OutcomeClosed, d.Reason
		case d.Action == sessionfacts.ActionReplan:
			res.Outcome, res.Reason, res.Replan = activityio.OutcomeReplan, d.Reason, replanText(out.trip, *d)
		case d.Action == sessionfacts.ActionHold:
			res.Outcome, res.Reason, res.Commit = activityio.OutcomeHeld, d.Reason, cmp.Or(out.commit, out.wip)
		default:
			res.Outcome, res.Choices, res.Asked, res.Kind = activityio.OutcomeEscalate, d.Choices, d.Asked, casekinds.CaseOther
			if out.trip.Kind == sessionfacts.TripAgentEscalation {
				res.Kind = casekinds.CaseAgentEscalate
			}
			res.Reason = fmt.Sprintf("%s\n\nDetector: %s (%s)\nProgress: %s", d.Reason, out.trip.Kind, out.trip.Detail, out.digest)
		}
		return res
	case out.result != nil:
		res.Summary = out.result.Summary
		if !out.result.Success && contentFiltered(res.Summary) {
			// the same brief is refused the same way: only a human helps
			res.Outcome, res.Kind = activityio.OutcomeEscalate, casekinds.CaseContentFilter
			res.Reason = ContentFilterReason(res.Summary)
			return res
		}
	default:
		res.Summary = out.noResult
	}
	if out.overHold != nil {
		res.Summary = andSentence(res.Summary, textutil.Capitalize(out.overHold.State()))
	}
	res.Commit = cmp.Or(out.commit, out.wip)
	if out.result != nil && out.result.Success && out.commit == "" && out.wip != "" && out.wip != s.startRef {
		// the end carries nothing past the start, yet an interim push put
		// work on the branch that the end no longer holds
		res.Summary = andSentence(res.Summary, "The branch still holds the interim push "+out.wip+", which the session's final tree no longer carries.")
	}
	ended := "previous session ended without a pushed commit: "
	if res.Commit != "" {
		ended = "previous session ended unfinished: "
	}
	res.Findings = []string{ended + res.Summary}
	if out.pending != nil {
		res.Outcome = activityio.OutcomeNotStarted
	}
	return res
}

// replanGuidanceMarker leads the check-in's guidance in a replan's text; the
// digest renders what follows it.
const replanGuidanceMarker = "\nIts guidance: "

// replanText is the planner's text of a replan: the check-in's names the
// trip it judged, with its reason and guidance, and a person's is their
// reason, each bounded at maxHandoverMessage. The agent's request_cut's
// detail, the parts it proposes, is quoted whole outside the bound, which
// would drop parts: its reason and parts are bounded already. Every other
// detail can quote the agent's calls.
func replanText(trip *sessionfacts.Trip, d sessionfacts.Decision) string {
	if trip.Kind == sessionfacts.TripReplan {
		return textutil.Truncate(d.Reason, maxHandoverMessage)
	}
	judged := d.Reason
	if d.Guidance != "" {
		judged += replanGuidanceMarker + d.Guidance
	}
	after := string(trip.Kind) + " trip"
	if trip.Kind == sessionfacts.TripAgentCut {
		return "The check-in decided replan after the " + after + " (" + trip.Detail + "): " + textutil.Truncate(judged, maxHandoverMessage)
	}
	return textutil.Truncate("The check-in decided replan after the "+after+": "+judged, maxHandoverMessage)
}

// loopFinding is the next session's brief line on a loop: how the session
// ended and what it repeated, a fact.
func loopFinding(how string) string { return "the previous session ended in a loop after " + how }

// lastToolRefusal is the refusal the task's newest session ended on: the
// last tool call its record holds, when that call did not complete. The
// record is scrubbed where it was written, so the refusal quotes as it
// stands.
func (r *flow) lastToolRefusal(ctx context.Context, taskID string) (tool, refusal string, ok bool) {
	sessions, err := r.store.RecentSessions(ctx, taskID, time.Now(), 1)
	if err != nil {
		log.Printf("task %s: read the sessions for the ask's refusal: %v", taskID, err)
		return "", "", false
	}
	if len(sessions) == 0 {
		return "", "", false
	}
	b, err := r.objects.Get(ctx, "sessions/"+taskID+"/"+sessions[0].ID+".jsonl")
	if err != nil || len(b) == 0 {
		return "", "", false
	}
	var last struct{ Tool, Status, Err string }
	for line := range strings.SplitSeq(string(b), "\n") {
		var ev struct {
			Kind   string         `json:"kind"`
			Detail map[string]any `json:"detail"`
		}
		if json.Unmarshal([]byte(line), &ev) != nil || ev.Kind != string(harness.EventToolCall) {
			continue
		}
		last.Tool, _ = ev.Detail["tool"].(string)
		last.Status, _ = ev.Detail["status"].(string)
		last.Err, _ = ev.Detail["error"].(string)
	}
	if last.Status == "completed" || last.Err == "" {
		return "", "", false
	}
	return last.Tool, last.Err, true
}

// RequestInfo asks the issue's author for what the agent needs, or a thin
// issue's author before any session what a reproduction needs
// (thinIssueAsk): a comment with the request that mentions the author and
// the project's notify list (the project's approvers when it is empty),
// whose Forgejo bells ring; its anchor; an info_request alert; then state
// waiting-poster, mirrored on the issue, and the request's ask on the
// board. It returns the comment's id: only later comments answer it. A
// retry of the activity finds its own anchor by its mark and posts
// nothing again. An update card's author is the factory, which has no
// answer, so the card closes instead, and its run ends on the close.
func (r *flow) RequestInfo(ctx context.Context, taskID, reason string, asked *casekinds.AskFacts) (int64, error) {
	lock := r.requestLock(taskID)
	lock.Lock()
	defer lock.Unlock()
	t, repo, err := r.Task(ctx, taskID)
	if err != nil {
		return 0, err
	}
	if t.Source == kernel.SourceBump {
		return 0, CloseUpdateCard(ctx, r.store, r.forgejo, r.timeline, t, updateEnded, UpdateClose{})
	}
	// a card that ended or moved on asks its author nothing; one before its
	// first session waits queued, or waiting-human once a human let its
	// screening through; waiting-poster: another attempt moved it
	from := []string{"running", "in-review", "queued", "waiting-human", "waiting-poster"}
	if !slices.Contains(from, t.Status) {
		return 0, activityio.TerminalError("task %s is %s, cannot wait for the issue's author", taskID, t.Status)
	}
	mark := requestMark(ctx)
	a, err := r.markedRequest(ctx, taskID, mark)
	if err != nil {
		return 0, err
	}
	notify := r.cfg.Policy().ApproversOf(t.Repository)
	if p, ok, err := r.store.ProjectByRepository(ctx, t.Repository); err != nil {
		return 0, err
	} else if ok {
		notify = p.NotifyOrApprovers(notify)
	}
	if a == nil {
		id, err := r.forgejo.CommentMarked(ctx, repo.Owner, repo.Name, t.IssueNumber, infoRequestComment(t, r.untrusted(t, reason), notify), mark)
		if err != nil {
			return 0, err
		}
		r.timeline.AppendNew(ctx, taskID, "info_requested", map[string]any{"reason": reason, "comment": id, "notify": notify}, "comment")
		// the durable anchor Reconcile rebuilds the wait from and the
		// board's ask is written from
		a = &kernel.IntakeEvent{TaskID: taskID, Kind: IntakeInfoRequest, Author: "factoryd", Body: reason, CommentID: id, DeliveryID: mark, CreatedAt: time.Now(), Asked: asked}
		if _, err := r.store.InsertIntakeEvent(ctx, *a); err != nil {
			return 0, fmt.Errorf("record information request comment %d: %w", id, err)
		}
	}
	last, _, err := r.taskAlerts.AlertByTask(ctx, alerts.AlertInfoRequest, taskID)
	if id, _ := sessionfacts.ToInt(last.Detail["comment"]); err == nil && int64(id) != a.CommentID {
		source := "agent"
		if thinAsked(reason) {
			source = "factoryd"
		}
		_, err = r.store.InsertAlert(ctx, alerts.Alert{Kind: alerts.AlertInfoRequest, Source: source, TaskID: taskID,
			Detail: map[string]any{"comment": a.CommentID, "reason": textutil.Truncate(reason, 2000), "notify": notify}})
	}
	if err != nil {
		log.Printf("task %s: record the info_request alert: %v", taskID, err)
	}
	// the card waits once its anchor stands, so the minute pass, which
	// asks a waiting card's newest anchor, never meets an earlier request's
	if t.Status != "waiting-poster" {
		if err := r.store.TransitionTask(ctx, taskID, from, "waiting-poster"); err != nil {
			return 0, activityio.TerminalError("task %s is %s, cannot wait for the issue's author: %v", taskID, t.Status, err)
		}
		t.Status = "waiting-poster"
	}
	forge.MirrorTaskState(ctx, r.forgejo, t, "waiting-poster")
	PullQueued(ctx, r.store, r.cfg.Workflows)
	return a.CommentID, r.askRequest(ctx, t, *a)
}

// taskAlerts reads a card's newest alert of a kind: the store's intake part
// answers it.
type taskAlerts interface {
	AlertByTask(ctx context.Context, kind, taskID string) (alerts.Alert, bool, error)
}

// requestMark names this request across its activity's retries.
func requestMark(ctx context.Context) string { return activityMark(ctx, "info-request") }

// activityMark names what an activity posts across its retries: what it is, the
// run and the activity; "" outside an activity.
func activityMark(ctx context.Context, what string) string {
	if !activity.IsActivity(ctx) {
		return ""
	}
	info := activity.GetInfo(ctx)
	return what + " " + info.WorkflowExecution.RunID + "/" + info.ActivityID
}

// markedRequest is the anchor of task taskID's request mark, nil for none
// or for no mark.
func (r *flow) markedRequest(ctx context.Context, taskID, mark string) (*kernel.IntakeEvent, error) {
	if mark == "" {
		return nil, nil
	}
	events, err := r.store.IntakeEvents(ctx, taskID)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(events, func(e kernel.IntakeEvent) bool { return e.Kind == IntakeInfoRequest && e.DeliveryID == mark })
	if i < 0 {
		return nil, nil
	}
	return &events[i], nil
}

// requestLock is task id's request lock: RequestInfo holds it from its
// first read to its ask, and the minute pass asks no request while it is
// held.
func (r *flow) requestLock(id string) *sync.Mutex {
	lock, _ := r.requestLocks.LoadOrStore(id, &sync.Mutex{})
	return lock.(*sync.Mutex)
}

// newestInfoRequest is the anchor of task taskID's newest information
// request, nil for none.
func (r *flow) newestInfoRequest(ctx context.Context, taskID string) (*kernel.IntakeEvent, error) {
	events, err := r.store.IntakeEvents(ctx, taskID)
	if err != nil {
		return nil, err
	}
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Kind == IntakeInfoRequest {
			return &events[i], nil
		}
	}
	return nil, nil
}

// askRequest asks information request a of card t on the board once: its
// ask row opens the agent_request_info case at the human, whose answer
// posts the human's words on the issue, where the wait reads them. A case
// whose face is a's comment asked it already.
func (r *flow) askRequest(ctx context.Context, t kernel.Task, a kernel.IntakeEvent) error {
	ofTask, err := r.store.CasesOf(ctx, t.ID)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(ofTask, func(c cases.Case) bool { return c.CommentID == a.CommentID }) {
		return nil
	}
	f, err := r.tripFacts(ctx, t, "", "")
	if err != nil {
		return err
	}
	return r.timeline.WriteRow(ctx, t.ID, kernel.EventQuestionAsked, kernel.FactoryDecider, kernel.ViaFactoryd,
		InfoRequestRow(t, f, a.Body, a.Asked, a.CommentID, a.CreatedAt, func(s string) string { return r.untrusted(t, s) }, r.scrub))
}

// infoRequestComment is the information request on the issue: its author
// named, the agent's request in a code block (a mention the agent wrote
// rings no bell), or factoryd's own thin-issue request first, and every
// notified user mentioned once.
func infoRequestComment(t kernel.Task, reason string, notify []string) string {
	var mentions []string
	for _, u := range append([]string{t.Author}, notify...) {
		if m := "@" + u; u != "" && !slices.Contains(mentions, m) {
			mentions = append(mentions, m)
		}
	}
	if thinAsked(reason) {
		return fmt.Sprintf("%s\n\nNo agent starts on this issue until then. Without an answer in 14 days the issue closes as not reproducible.\n\ncc %s",
			reason, strings.Join(mentions, " "))
	}
	return fmt.Sprintf("The agent could not reproduce this issue and found no fault. It needs more information from the issue's author.\n\n%s\n\n"+
		"Reply on this issue with what is asked, and the card goes on with your comment. Without an answer in 14 days the issue closes as not reproducible.\n\ncc %s",
		gateresults.Fenced(strings.TrimPrefix(reason, sessionfacts.AgentAsksAuthor)), strings.Join(mentions, " "))
}

// CloseNotReproduced closes the task's issue, unanswered for 14 days, as
// not reproducible: a comment, then the close.
func (r *flow) CloseNotReproduced(ctx context.Context, taskID string) error {
	t, repo, err := r.Task(ctx, taskID)
	if err != nil {
		return err
	}
	if closed, err := r.forgejo.IssueClosed(ctx, repo.Owner, repo.Name, t.IssueNumber); err != nil || closed {
		return err
	}
	if err := CloseIssueAsFactory(ctx, r.store, r.forgejo, t, textutil.Capitalize(activityio.NotReproducedClose)+
		". Closing this issue. A new issue with more detail starts a new task."); err != nil {
		return err
	}
	r.record(ctx, taskID, "closed_not_reproduced", map[string]any{"issue": t.IssueNumber})
	return nil
}

// Timeline is the runner's task timeline, which every writer of a task's
// timeline shares: its appends are serialized per task.
func (r *flow) Timeline() *Timeline { return r.timeline }

// RecordStep appends a workflow-side step (a received signal) to the
// timeline.
func (r *flow) RecordStep(ctx context.Context, taskID, step string, detail map[string]any) error {
	return r.timeline.Append(ctx, taskID, step, detail)
}

// RecordNotRun writes the review's or the audit's did-not-run row (kind
// policy.StageReview or policy.StageAudit) when its activity failed for
// good, with the failure's reason: the row the monitor's
// review_refused_not_run reads, in the shape the run activity writes for
// a call that never started. The workflow calls it beside its own failure
// ask, under the queue-waits gate.
func (r *flow) RecordNotRun(ctx context.Context, taskID, kind string, pr int64, commit string, round int, reason string) error {
	t, _, err := r.Task(ctx, taskID)
	if err != nil {
		return err
	}
	if kind == policy.StageAudit {
		res := gateresults.AuditResult{Model: r.callModel(t, policy.PurposeAudit),
			Findings: []gateresults.AuditFinding{{Item: gateresults.AuditNoVerdict, Why: reason}}}
		return r.auditFact(ctx, t, gateresults.PullRequest{Number: pr}, commit, round, res)
	}
	fact := metrics.ReviewAttemptFact{PR: pr, Commit: commit, Round: round, Model: r.callModel(t, policy.PurposeReview), Note: reviewNotStarted + reason}
	return r.reviewFact(ctx, t, fact)
}

// ProviderWait records that the task waits w.Backoff on the model
// provider; its schedule puts the task in gate provider (activityGates).
// A named limit's words ride the row, for the face and the life to read.
func (r *flow) ProviderWait(ctx context.Context, taskID string, w plans.ProviderWait) error {
	detail := map[string]any{"status": w.Status, "reason": w.Reason, "backoff_s": int(w.Backoff.Seconds())}
	if w.Words != "" {
		detail["words"] = w.Words
	}
	return r.timeline.Append(ctx, taskID, cardfaces.StepProviderRefused, detail)
}

// finishClosesIssue reports whether Finish closes the issue of card t as
// it ends final: a closed card's, and a done card's off the plan track
// unless it ends after its merge. A failed card's waits for its retry, which
// an update card has none of, so its issue closes too, and
// a card with no issue, a held human card that ended before its face, has
// none to close.
func finishClosesIssue(t kernel.Task, final string, afterMerge bool) bool {
	return t.IssueNumber != 0 && (final == "closed" || final == "failed" && kernel.IsUpdate(t.Source) || final == "done" && !afterMerge && t.Track != policy.TrackPlan)
}

// ranKey is the session_end line's running time in milliseconds
// (sessionOutcome.ran): the agent time the session spent.
const ranKey = "ran_ms"

// RunningTime is the agent time the sessions of taskID whose session_end
// line is from since on ran: what a session's activity scheduled at since
// costs the card, whether it succeeded or failed.
func (r *flow) RunningTime(ctx context.Context, taskID string, since time.Time) (time.Duration, error) {
	tl, err := r.timeline.Objects.Get(ctx, "sessions/"+taskID+"/timeline.jsonl")
	if err != nil {
		return 0, fmt.Errorf("the timeline of %s: %w", taskID, err)
	}
	var ran time.Duration
	for line := range bytes.Lines(tl) {
		var end struct {
			Step string    `json:"step"`
			Time time.Time `json:"time"`
			Ran  int64     `json:"ran_ms"`
		}
		if json.Unmarshal(line, &end) == nil && end.Step == kernel.EventSessionEnd && !end.Time.Before(since) {
			ran += time.Duration(end.Ran) * time.Millisecond
		}
	}
	return ran, nil
}

// agentTimeLeft is a session's agent time: own, cut to what is left of
// remaining, the card's agent time when the activity was scheduled, once
// the sessions this activity ran before it are taken off; own alone when
// no remaining was passed.
func (r *flow) agentTimeLeft(ctx context.Context, taskID string, own, remaining time.Duration) (time.Duration, error) {
	if remaining == 0 {
		return own, nil
	}
	ran, err := r.RunningTime(ctx, taskID, activity.GetInfo(ctx).ScheduledTime)
	if err != nil {
		return 0, err
	}
	return min(own, remaining-ran), nil
}

// OpenPullRequest opens the task's pull request from its branch on the
// bot's fork into the card's branch (MergesInto), as the bot, or reuses the one already open for the
// branch (the idempotency key: a retried or repeated call never opens a
// second). A commit whose .forgejo/, .gitea/ or .github/ differs from the
// task's base gets no pull request: PR workflows run
// from the PR's own tree, so a task branch must never carry an edit to its
// own gate. If an earlier push already opened one, it is closed with the
// reason.
func (r *flow) OpenPullRequest(ctx context.Context, taskID, commit string) (gateresults.PullRequest, error) {
	t, repo, err := r.Task(ctx, taskID)
	if err != nil {
		return gateresults.PullRequest{}, err
	}
	if err := r.refuseWip(ctx, r.forgejo.Fork(repo), commit); err != nil {
		return gateresults.PullRequest{}, err
	}
	branch, fork := sessionfacts.TaskBranch(t), r.forgejo.Fork(repo)
	existing, err := r.forgejo.FindOpenPullRequestForBranch(ctx, repo.Owner, repo.Name, fork, branch)
	if err != nil {
		return gateresults.PullRequest{}, err
	}
	if err := r.refuseWorkflowDirChange(ctx, t, repo, commit); err != nil {
		if existing != nil && activityio.IsTerminal(err) {
			msg := "Closing this pull request: " + activityio.ErrMessage(err)
			if _, err := r.forgejo.CreateIssueComment(ctx, repo.Owner, repo.Name, existing.Number, msg); err != nil {
				return gateresults.PullRequest{}, err
			}
			if err := r.forgejo.ClosePullRequest(ctx, repo.Owner, repo.Name, existing.Number); err != nil {
				return gateresults.PullRequest{}, err
			}
		}
		return gateresults.PullRequest{}, err
	}
	var ref forge.PullRequestRef
	if existing != nil {
		ref = *existing
	} else {
		title, body := PullRequestText(r.untrusted(t, t.Objective), t.IssueNumber)
		if ref, err = r.forgejo.CreatePullRequest(ctx, repo.Owner, repo.Name, fork.Owner+":"+branch, t.MergesInto(), title, body); err != nil {
			return gateresults.PullRequest{}, err
		}
	}
	if err := r.store.SetTaskPR(ctx, taskID, ref.Number); err != nil {
		return gateresults.PullRequest{}, err
	}
	r.record(ctx, taskID, "pr_opened", map[string]any{"number": ref.Number, "url": ref.URL, "commit": commit, "reused": existing != nil})
	return gateresults.PullRequest{Number: ref.Number, URL: ref.URL, Into: intoBranch(t.MergesInto())}, nil
}

// intoBranch is branch as PullRequest.Into names it.
func intoBranch(branch string) string {
	if branch == kernel.MainBranch {
		return ""
	}
	return branch
}

// PullRequestText is the title and the description of the pull request of
// the card of issue issue, from objective, the card's text.
func PullRequestText(objective string, issue int64) (title, body string) {
	return textutil.FirstLine(objective), fmt.Sprintf("%s\n\nCloses #%d\n\nOpened by the factory for card #%d.", objective, issue, issue)
}

// refuseWorkflowDirChange returns a terminal error when any workflow
// directory's tree entry in commit (on the fork, where the branch was
// pushed) differs from the task base's, the current head's of the branch the
// card merges into (main, or its stage's) and their
// merge-base's (on the task's repository): a branch that merges main
// forward carries main's own workflow edits — the head's when it merged
// the newest main, the merge-base's when main has moved past the main it
// merged — and only an entry no main ever held is the task's own change.
func (r *flow) refuseWorkflowDirChange(ctx context.Context, t kernel.Task, repo kernel.Repo, commit string) error {
	base := t.SHA
	MainHead, err := r.forgejo.BranchHeadSHA(ctx, repo.Owner, repo.Name, t.MergesInto())
	if err != nil {
		return err
	}
	if base == "" {
		base = MainHead
	}
	was, err := r.forgejo.WorkflowTreeEntries(ctx, repo.Owner, repo.Name, base)
	if err != nil {
		return err
	}
	var main map[string]string
	if MainHead != base {
		if main, err = r.forgejo.WorkflowTreeEntries(ctx, repo.Owner, repo.Name, MainHead); err != nil {
			return err
		}
	}
	fork := r.forgejo.Fork(repo)
	now, err := r.forgejo.WorkflowTreeEntries(ctx, fork.Owner, fork.Name, commit)
	if err != nil {
		return err
	}
	var merged, trunk map[string]string
	mergeBase := base
	for _, dir := range kernel.WorkflowDirs {
		if now[dir] == was[dir] || main != nil && now[dir] == main[dir] {
			continue
		}
		if t.MergesInto() != kernel.MainBranch {
			// a stage's card may merge main itself
			if trunk == nil {
				took, err := r.forgejo.MergeBase(ctx, repo.Owner, repo.Name, kernel.MainBranch, fork.Owner, commit)
				if err != nil {
					return err
				}
				if trunk, err = r.forgejo.WorkflowTreeEntries(ctx, repo.Owner, repo.Name, took); err != nil {
					return err
				}
			}
			if now[dir] == trunk[dir] {
				continue
			}
		}
		if merged == nil {
			if mergeBase, err = r.mergeBase(ctx, repo, fork, commit, base, MainHead); err != nil {
				return err
			}
			if merged, err = r.forgejo.WorkflowTreeEntries(ctx, repo.Owner, repo.Name, mergeBase); err != nil {
				return err
			}
		}
		if now[dir] == merged[dir] {
			continue
		}
		return activityio.TerminalError("branch %s changes %s/ (commit %s against base %s, %s %s and their merge-base %s); factoryd opens no pull request that edits a workflow directory",
			sessionfacts.TaskBranch(t), dir, commit, base, t.MergesInto(), MainHead, mergeBase)
	}
	return nil
}

// mainChainDepth caps the walk down main's first-parent chain looking for
// the task base; mergeBaseSteps caps the walk over the pushed commit's own
// history, the branch's sessions' commits above the merge. Both walks find
// their target long before the cap in any real repository; past it the
// merge-base reads as the base and the gate compares as it did before the
// merge-base was added.
const (
	mainChainDepth = 512
	mergeBaseSteps = 128
)

// mergeBase is the merge-base of the pushed commit and main's head,
// whichever main the branch merged: the newest commit of main's
// first-parent chain, walked from the head towards the task base on the
// task's repository, that the pushed commit's history reaches on the
// fork. A branch that merged nothing reaches no chain commit above the
// base, so the base is its merge-base. The chain walk stops at the base —
// a main older than the task is not the branch's merge — and the fork
// walk stops at any chain commit it reaches, whose history is main's own.
func (r *flow) mergeBase(ctx context.Context, repo, fork kernel.Repo, commit, base, MainHead string) (string, error) {
	if MainHead == base {
		return base, nil
	}
	chain := []string{MainHead}
	for chain[len(chain)-1] != base && len(chain) < mainChainDepth {
		parents, err := r.forgejo.CommitParents(ctx, repo.Owner, repo.Name, chain[len(chain)-1])
		if err != nil {
			return "", err
		}
		if len(parents) == 0 {
			break
		}
		chain = append(chain, parents[0])
	}
	at := make(map[string]int, len(chain))
	for i, sha := range chain {
		at[sha] = i
	}
	queue, seen, best := []string{commit}, map[string]bool{}, -1
	for len(queue) > 0 && len(seen) < mergeBaseSteps {
		cur := queue[0]
		queue = queue[1:]
		if cur == "" || seen[cur] {
			continue
		}
		seen[cur] = true
		if i, ok := at[cur]; ok {
			if best < 0 || i < best {
				best = i
			}
			continue
		}
		parents, err := r.forgejo.CommitParents(ctx, fork.Owner, fork.Name, cur)
		if err != nil {
			return "", err
		}
		queue = append(queue, parents...)
	}
	if best < 0 {
		return base, nil
	}
	return chain[best], nil
}

// groupRevertSessions caps a group revert's agent card: after its second
// session a person decides, with the queue still paused.
const groupRevertSessions = 2

// SessionCap is card t's cap of sessions under limit, the policy's: a
// group revert's agent card has its own.
func SessionCap(t kernel.Task, limit int) int {
	if t.Source == kernel.SourceGroupRevert {
		return groupRevertSessions
	}
	return limit
}

// TaskConfig reads the task's row and its process in the pinned version:
// the row's process, else the process the task's project follows in that
// version (a roll's, a factory pull request's card's), and the class of
// the row's track. A report task runs its own class, the screening's.
func (r *flow) TaskConfig(ctx context.Context, taskID string, pin int64) (activityio.TaskConfig, error) {
	t, _, err := r.Task(ctx, taskID)
	if err != nil {
		return activityio.TaskConfig{}, err
	}
	if t.Source == kernel.SourcePart {
		// the program of a part's move: no process, no class, no stage
		return activityio.TaskConfig{Session: policy.SessionCode}, nil
	}
	v, err := r.pinnedVersion(ctx, pin)
	if err != nil {
		return activityio.TaskConfig{}, err
	}
	name := t.Process
	_, project, _ := v.ProjectOf(t.Repository)
	if name == "" {
		name = project.Process
	}
	p, ok := v.Processes[name]
	if !ok {
		return activityio.TaskConfig{}, activityio.TerminalError("task %s: repository %s follows no process in configuration version %d", t.ID, t.Repository, v.ID)
	}
	tc := activityio.TaskConfig{Process: name, Track: t.Track, Stages: p.Stages, Queue: p.Merge.Queue, Dependencies: p.Dependencies}
	if plan, ok := p.Tracks.Track(policy.TrackPlan); ok {
		tc.PlanShape = plan.Plan
	}
	switch track, ok := p.Tracks.Track(t.Track); {
	case kernel.IsReport(t) && len(t.RequiredCapabilities) == 0:
		return activityio.TaskConfig{}, activityio.TerminalError("task %s: a report task with no class", t.ID)
	case kernel.IsReport(t):
		tc.Class = t.RequiredCapabilities[0]
	case !ok:
		return activityio.TaskConfig{}, activityio.TerminalError("task %s: process %s has no track %q in configuration version %d", t.ID, name, t.Track, v.ID)
	default:
		tc.Class = track.Class
	}
	tc.Session = v.Document.Classes[tc.Class].Session
	tc.ClassModels = v.Document.Classes[tc.Class].Models
	tc.Stronger = tc.Session == policy.SessionCode && (project.Model == policy.ModelStronger || t.Rung == alerts.RungFrontier)
	tc.AgentTime, tc.CheckIn = v.Document.TimeOf(tc.Class, p, project)
	tc.PlanSessionTime = v.Document.Tracks.Plan.SessionTime
	tc.ChecksBound, tc.SupervisorTimeout = v.ChecksBound(t.Repository), v.Document.Limits.SupervisorTimeout
	tc.NoAudit = !project.Audit
	tc.Sessions = SessionCap(t, 0)
	return tc, nil
}

// Reconcile reads where a task stands before a run acts, so that a run
// started by the heal pass or by a signal continues the task instead of
// redoing it: the row's status, the task's pull request (the recorded one,
// else the branch's open one) and whether it merged or closed, and whether
// the issue closed.
func (r *flow) Reconcile(ctx context.Context, taskID string) (activityio.RunState, error) {
	t, repo, err := r.Task(ctx, taskID)
	if err != nil {
		return activityio.RunState{}, err
	}
	st := activityio.RunState{Status: t.Status, Usage: t.Usage, TrackOpen: t.TrackOpen, Standing: AuthorStanding(t), Report: kernel.IsReport(t), Stronger: t.Source == kernel.SourceScreening,
		Roll: t.Source == kernel.SourceRoll, FactoryPR: FactoryPRSources(t.Source), Bump: t.Source == kernel.SourceBump && t.Usage.Attempts == 0, Part: t.Source == kernel.SourcePart, Source: t.Source, PlanCard: kernel.IsPlanCard(t)}
	if t.Status == "closing" {
		st.ClosingFinal, st.ClosingReason = t.ClosingFinal, t.ClosingReason
	}
	if kernel.Final(t.Status) || t.Kind == "human" {
		st.Skip = true
		return st, nil
	}
	if t.Track == policy.TrackPlan {
		tl, err := r.timeline.Objects.Get(ctx, "sessions/"+t.ID+"/timeline.jsonl")
		if err != nil {
			return activityio.RunState{}, fmt.Errorf("the timeline of %s: %w", t.ID, err)
		}
		var retry struct{ Request bool }
		if line := openStep(tl, plans.StepPlanRetried, "final"); line != nil && json.Unmarshal(line, &retry) == nil {
			st.RetryRequest = retry.Request
		}
	}
	if st.Report {
		ofTask, err := r.store.CasesOf(ctx, t.ID)
		if err != nil {
			return activityio.RunState{}, err
		}
		st.Answers, _, _ = AnswersFrom(nil, nil, ofTask)
		// a stop whose case is still open is the question the run waits on
		open, err := r.store.NewestAskCase(ctx, t.ID)
		if err != nil {
			return activityio.RunState{}, err
		}
		if open.ID != 0 {
			reason, choices := cases.FaceOf(open)
			st.Question, st.Choices, st.Ask = cases.CaseQuestion(open), choices, StopOfCase(open)
			if d := cases.FactString(open, money.FactCapResumes); d != "" {
				// a cap's stop also ends at the turn of the cap's period
				st.Cap, st.CapUntil, st.CapDecision = reason, money.CapTurn(d, open.OpenedAt), d
			}
		}
		return st, nil
	}
	if !st.FactoryPR { // its object store is the card's session's, which never ran
		if err := r.stageMemory(ctx, t.ID, &st); err != nil {
			return activityio.RunState{}, err
		}
	}
	if !st.ScreeningPassed {
		if st.ScreeningPassed, err = r.store.ScreeningLetRun(ctx, t.ID); err != nil {
			return activityio.RunState{}, err
		}
	}
	var pr *forge.PullRequestRef
	switch {
	case t.PRNumber != 0:
		got, err := r.forgejo.PullRequestState(ctx, repo.Owner, repo.Name, t.PRNumber)
		if err != nil {
			return activityio.RunState{}, err
		}
		pr = &got
	case !st.FactoryPR: // a card of a factory pull request has the one on its row
		if pr, err = r.forgejo.FindPullRequestByHead(ctx, repo.Owner, repo.Name, t.MergesInto(), r.forgejo.Fork(repo), sessionfacts.TaskBranch(t)); err != nil {
			return activityio.RunState{}, err
		}
	}
	switch {
	case pr == nil:
		if !st.FactoryPR && !st.Roll {
			if st.Head, err = r.branchHead(ctx, t, repo); err != nil {
				return activityio.RunState{}, err
			}
		}
	case pr.Merged:
		st.Merged = true
	case pr.State == "closed":
		st.PRClosed = true
	default:
		st.PR, st.Head = gateresults.PullRequest{Number: pr.Number, URL: pr.URL, Into: intoBranch(pr.Base)}, pr.HeadSHA
		if st.Unfinished, _, err = r.wipCommitOfPR(ctx, repo, pr.HeadSHA); err != nil {
			return activityio.RunState{}, err
		}
		pending, err := r.store.UnaddressedChangeRequests(ctx, taskID)
		if err != nil {
			return activityio.RunState{}, err
		}
		for _, e := range pending {
			st.Findings = append(st.Findings, activityio.ChangeRequested(e.Author, e.Body, e.CreatedAt))
		}
	}
	events, err := r.store.IntakeEvents(ctx, taskID)
	if err != nil {
		return activityio.RunState{}, err
	}
	if t.IssueNumber != 0 {
		closer, at, err := r.forgejo.IssueClosedBy(ctx, repo.Owner, repo.Name, t.IssueNumber)
		if errors.Is(err, forge.ErrNoCloser) {
			log.Printf("task %s: issue #%d closed, its timeline names no closer: not counted", t.ID, t.IssueNumber)
		} else if err != nil {
			return activityio.RunState{}, err
		}
		// a close counts as on the webhook: by a user who writes the
		// repository, or the bot where factoryd recorded it as its own
		if closer != "" && !UntrustedCloseRecorded(events, at) {
			if st.IssueClosed, err = CloseCounts(ctx, r.store, r.forgejo.BotUser, r.Writes, t, closer); err != nil {
				return activityio.RunState{}, err
			}
		}
	}
	asks, err := r.store.AskAnchors(ctx, taskID)
	if err != nil {
		return activityio.RunState{}, err
	}
	cases, err := r.store.CasesOf(ctx, taskID)
	if err != nil {
		return activityio.RunState{}, err
	}
	st.Answers, st.Question, st.Choices = AnswersFrom(events, asks, cases)
	if len(asks) > 0 {
		st.Ask = asks[len(asks)-1].Stop
	}
	st.Cap, st.CapUntil, st.CapDecision = capWaitOf(asks, cases)
	st.Screening = waitsOnScreening(asks)
	st.ScreeningAnswered = st.Screening && screeningAnswered(events, asks)
	tl, err := r.objects.Get(ctx, "sessions/"+taskID+"/timeline.jsonl")
	if err != nil {
		// without it the answers go unbounded: the run screens them before
		// any step reads them
		log.Printf("task %s: the timeline, for the stages that bound the answers: %v", taskID, err)
	}
	st.InfoRequest, st.InfoRequestedAt, st.PosterInfo, st.AnswerComments, st.InfoAnswered = PosterInfoFrom(events, asks, StageStarts(tl))
	if p, ok, err := r.store.ImagePark(ctx, taskID); err != nil {
		return activityio.RunState{}, err
	} else if ok {
		st.Park = &p
	}
	// a session that got no model answer counts no attempt, and its push is
	// no move of the factory's
	st.Bump = st.Bump && alerts.LastStep(tl, "session_start") == nil
	st.CheckinMark = CheckinMarkOf(cases)
	st.DisputesAsked = DisputesAskedOf(cases)
	r.record(ctx, taskID, "reconcile", map[string]any{"status": st.Status, "pr": st.PR.Number, "head": st.Head,
		"merged": st.Merged, "pr_closed": st.PRClosed, "issue_closed": st.IssueClosed, "skip": st.Skip, "findings": len(st.Findings),
		"answers": len(st.Answers)})
	return st, nil
}

// DisputesAskedOf are the ids of the disputed review findings the
// findings-repeated cases of a card asked a human about, each once, oldest
// first.
func DisputesAskedOf(ofCard []cases.Case) []string {
	var out []string
	for _, c := range ofCard {
		if c.Kind != casekinds.CaseFindingsRepeated {
			continue
		}
		for _, id := range cardfaces.FactStrings(c, cases.FactDisputed) {
			if !slices.Contains(out, id) {
				out = append(out, id)
			}
		}
	}
	return out
}

// CheckinMarkOf is the mark the newest of cases, oldest first, keeps of
// its check-in stop, nil for none. A call cap's or a time cap's stop that
// an answer resolved and the run went on from bought a restart: the mark
// holds Granted, as checkinAnswer sets it in the run.
func CheckinMarkOf(ofCard []cases.Case) *activityio.CheckinStopMark {
	for _, c := range slices.Backward(ofCard) {
		raw, ok := c.Facts[activityio.FactCheckinMark]
		if !ok {
			continue
		}
		var m activityio.CheckinStopMark
		if b, err := json.Marshal(raw); err != nil || json.Unmarshal(b, &m) != nil {
			continue
		}
		stop, _ := c.Facts["checkin_stop"].(string)
		m.Granted = stop != "" && c.Status == cases.CaseResolved && c.Resolution != nil && !slices.Contains(stopsTheRestart, c.Resolution.Action)
		return &m
	}
	return nil
}

// stopsTheRestart are the answers to a check-in stop that buy no session:
// the run verifies the head, or ends the card.
var stopsTheRestart = []string{cases.ActReverify, cases.ActRouteApproval, cases.ActRerunChecks, cases.ActSuccessor, cases.ActClose}

// stageMemory rebuilds what the stages remembered from the task's
// timeline: the stage_findings steps (returns to the agent, the history),
// a dependencies_started step (the card started despite a dependency),
// the model_review steps (the reviews), the last round, and the
// finding_adjudicated steps (the overrules an approval recorded on the
// reviews' findings).
func (r *flow) stageMemory(ctx context.Context, taskID string, st *activityio.RunState) error {
	b, err := r.objects.Get(ctx, "sessions/"+taskID+"/timeline.jsonl")
	if err != nil {
		return fmt.Errorf("read the timeline: %w", err)
	}
	stageMemoryOf(b, st)
	return nil
}

// stageMemoryOf is stageMemory of the timeline tl.
func stageMemoryOf(tl []byte, st *activityio.RunState) {
	for line := range strings.SplitSeq(string(tl), "\n") {
		var step struct {
			Step, Stage, To, Verdict, Summary, Note, Reason string
			By, Finding, Why, TurnedFrom                    string
			Round, Attempt                                  int
			Answer                                          bool
			Findings                                        []string
			Dropped                                         []gateresults.Dropped
			Unsettled, Upheld                               []string
			Pending                                         []gateresults.PendingClaim
			Time                                            time.Time
		}
		if json.Unmarshal([]byte(line), &step) != nil {
			continue
		}
		switch step.Step {
		case "stage_findings":
			for _, f := range step.Findings {
				st.History = append(st.History, activityio.HistoryLine(step.Stage, step.Round, step.Attempt, f))
			}
			st.Climbed = st.Climbed || step.To == "stronger"
			if step.To == "agent" {
				if st.Returns == nil {
					st.Returns = map[string]int{}
				}
				st.Returns[step.Stage]++
			}
			st.Round = max(st.Round, step.Round)
		case plans.StepDepsStarted:
			st.DepStarted = step.Reason
		case StepScreening:
			st.ScreeningPassed = st.ScreeningPassed || !step.Answer && step.Verdict == activityio.ScreenClear
		case "model_review":
			st.Reviews = append(st.Reviews, gateresults.Review{Verdict: step.Verdict, Summary: step.Summary, Findings: step.Findings, Note: step.Note, TurnedFrom: step.TurnedFrom,
				Dropped: step.Dropped, Unsettled: step.Unsettled, Upheld: step.Upheld, Pending: step.Pending})
			st.Round = max(st.Round, step.Round)
		case activityio.StepAdjudicated:
			for i := range st.Reviews {
				if !slices.Contains(st.Reviews[i].Findings, step.Finding) {
					continue
				}
				if st.Reviews[i].Adjudicated == nil {
					st.Reviews[i].Adjudicated = map[string]gateresults.Adjudication{}
				}
				st.Reviews[i].Adjudicated[step.Finding] = gateresults.Adjudication{By: step.By, Why: step.Why, When: step.Time}
			}
		}
	}
}

// waitsOnScreening: the task's last ask is its screening's suspect verdict.
func waitsOnScreening(asks []cases.AskAnchor) bool {
	return len(asks) > 0 && asks[len(asks)-1].Stop.Kind == casekinds.CaseScreeningSuspect
}

// screeningAnswered: a person answered the task's last ask: a trusted
// comment answers one of its faces (activityio.AnswerOf).
func screeningAnswered(events []kernel.IntakeEvent, asks []cases.AskAnchor) bool {
	if len(asks) == 0 {
		return false
	}
	anchors, _, _ := escalationAnchors(events, asks)
	asked := asks[len(asks)-1].CaseID
	first := slices.IndexFunc(asks, func(a cases.AskAnchor) bool { return a.CaseID == asked })
	return slices.ContainsFunc(events, func(e kernel.IntakeEvent) bool {
		a := activityio.AnswerOf(anchors, e.CommentID)
		return e.Kind == "issue_comment" && e.Trusted && a != nil && a.Comment >= asks[first].Comment
	})
}

// answersFrom rebuilds the human's answers from a task's intake events
// (oldest first), its ask anchors and its cases: every trusted issue
// comment that answers an ask by the comments' ids (activityio.AnswerOf), tagged with
// that ask's question, every other one as a comment on the card
// (activityio.CommentText), and every note only a case's resolution carries
// (resolvedNotes), in activityio.AnswerKey's order. question is the last one asked,
// choices the answers its agent offered. The live run tags and keys its
// answers alike (awaitHuman, awaitHumanAgain, resolutionKey).
func AnswersFrom(events []kernel.IntakeEvent, asks []cases.AskAnchor, ofCard []cases.Case) (answers []string, question string, choices []string) {
	anchors, question, choices := escalationAnchors(events, asks)
	got := resolvedNotes(ofCard)
	for _, e := range events {
		if e.Kind != "issue_comment" || !e.Trusted {
			continue
		}
		if a := activityio.AnswerOf(anchors, e.CommentID); a != nil {
			got = append(got, keyedAnswer{activityio.AnswerKey{Escalation: a.Comment, Comment: e.CommentID}, activityio.AnswerText(e.Author, a.Question, e.Body, e.CreatedAt)})
		} else {
			got = append(got, keyedAnswer{activityio.AnswerKey{Comment: e.CommentID}, activityio.CommentText(e.Author, e.Body, e.CreatedAt)})
		}
	}
	slices.SortStableFunc(got, func(x, y keyedAnswer) int { return x.key.Compare(y.key) })
	for _, a := range got {
		answers = append(answers, a.text)
	}
	return answers, question, choices
}

// keyedAnswer is a rebuilt answer with the key the live run takes it by.
type keyedAnswer struct {
	key  activityio.AnswerKey
	text string
}

// resolvedNotes are the answers no issue comment carries, from a task's
// cases: the note of each resolution that came with no comment (rung 1's,
// or one on a card with no issue), tagged with its stop's question and
// keyed as the live run keys it, under the case's face (0 while a rung
// works it) and the case. Only an ask case's note is an answer: the run
// waits on no case whose own answer ends it (AnsweredOnCard), such as a
// merge's or a monitor flag's. A withdrawal is no answer, nor is rung 0's
// resolution, which the run takes from its trip with no answer (ask).
func resolvedNotes(ofCard []cases.Case) (got []keyedAnswer) {
	for _, c := range ofCard {
		res := c.Resolution
		if res == nil || c.ResolvedAt == nil || !cases.AnsweredOnCard(c.Kind) || res.Rung == 0 || res.Action == cases.ActWithdraw || strings.TrimSpace(res.Reason) == "" || res.Args["comment"] != nil {
			continue
		}
		got = append(got, keyedAnswer{activityio.AnswerKey{Escalation: c.CommentID, CaseID: c.ID},
			activityio.AnswerText(res.By, cases.CaseQuestion(c), strings.TrimSpace(res.Reason), *c.ResolvedAt)})
	}
	return got
}

// escalationAnchors are the anchors of a task's comments: each face of an
// ask (the case's withdrawal ends them all) and each information request;
// question and choices are the last ask's.
func escalationAnchors(events []kernel.IntakeEvent, asks []cases.AskAnchor) (anchors []activityio.Anchor, question string, choices []string) {
	for _, a := range asks {
		question, choices = a.Question, a.Choices
		anchors = append(anchors, activityio.Anchor{Comment: a.Comment, Question: a.Question, Withdrawn: a.Withdrawn})
	}
	for _, e := range events {
		if e.Kind == IntakeInfoRequest {
			anchors = append(anchors, activityio.Anchor{Comment: e.CommentID, Request: true, Question: e.Body})
		}
	}
	return anchors, question, choices
}

// PosterInfoFrom rebuilds the answers to the task's information requests
// from its intake events (oldest first), with the comment of each: every
// comment of the issue's author, or a trusted one, newer than an
// information request's comment and before the card's next step after
// it, the next face of an ask or the first of starts, the times its
// stages began (StageStarts), after the request; and the last request's
// comment and time.
func PosterInfoFrom(events []kernel.IntakeEvent, asks []cases.AskAnchor, starts []time.Time) (request int64, at time.Time, info []string, comments []int64, answered bool) {
	var since int64
	var until time.Time
	for _, e := range events {
		switch {
		case e.Kind == IntakeInfoRequest:
			since, request, at, answered = e.CommentID, e.CommentID, e.CreatedAt, false
			until = time.Time{}
			if i := slices.IndexFunc(starts, e.CreatedAt.Before); i >= 0 {
				until = starts[i]
			}
		case since != 0 && e.CommentID > since && (e.Kind == IntakePosterComment || e.Kind == "issue_comment" && e.Trusted):
			if slices.ContainsFunc(asks, func(a cases.AskAnchor) bool { return a.Comment > since && a.Comment < e.CommentID }) ||
				!until.IsZero() && !e.CreatedAt.Before(until) {
				continue
			}
			info, comments = append(info, activityio.PosterText(e.Author, e.Body)), append(comments, e.CommentID)
			answered = since == request
		}
	}
	return request, at, info, comments, answered
}

// StageStarts are the times the stages of a card's timeline tl began,
// oldest first: each track step's start, a sizing's of a run from before
// versionTrackOnce, and each session's, the planner's included.
func StageStarts(tl []byte) []time.Time {
	var starts []time.Time
	for _, line := range bytes.Split(tl, []byte("\n")) {
		var s struct {
			Step, Started string
			Time          time.Time
		}
		if json.Unmarshal(line, &s) != nil {
			continue
		}
		switch s.Step {
		case gateresults.StepTrack, gateresults.StepSizing:
			if at, err := time.Parse(time.RFC3339Nano, s.Started); err == nil {
				s.Time = at
			}
			starts = append(starts, s.Time)
		case "session_start":
			starts = append(starts, s.Time)
		}
	}
	slices.SortFunc(starts, time.Time.Compare)
	return starts
}

// checksNoRunAfter is how long the checks stage waits for a first status on
// a head before it answers ChecksNoRun.
var checksNoRunAfter = 5 * time.Minute

// rerunNote is one re-run the checks gate asked of Forgejo: the job, its
// run's number and the attempt the re-run is. id keeps the gate from asking
// for the same attempt twice while Forgejo still lists it.
type rerunNote struct {
	Job     string `json:"job"`
	Run     int64  `json:"run"`
	Attempt int64  `json:"attempt"`
	id      int64
}

// WaitChecks polls the combined commit status of sha (Forgejo Actions is the
// first verification gate, architecture 7) until it settles or the checks
// timeout passes. Forgejo combines worst-state-wins, so a failed job
// settles the verdict while slower jobs still run, except that a killed job
// is re-run first as its cause allows (killedChecks) and its re-run awaited.
// A Forgejo that is away is read again until the timeout.
// follow, the checks stage's wait (versionChecksFollow), also ends at a
// head no check reported on within checksNoRunAfter (ChecksNoRun) and at a
// pull request whose head is no longer sha (ChecksMoved).
// Checks that the pause of a part's move holds back lose no time: the card
// shows the pause, and the wait ends as ChecksHeld once the pause ended, or
// after a quarter of its time, before its gate watch trips.
// With follow, a head whose every red check fails the same way on the commit
// that pauses the merge queue waits like that too, and so does the red head of a
// card that the factory holds, whose checks may fail for the work that main lacks:
// its card shows why, and the wait ends as ChecksMainRed.
func (r *flow) WaitChecks(ctx context.Context, taskID, sha string, follow bool) (activityio.ChecksResult, error) {
	t, repo, err := r.Task(ctx, taskID)
	if err != nil {
		return activityio.ChecksResult{}, err
	}
	if err := r.refuseWip(ctx, repo, sha); err != nil {
		return activityio.ChecksResult{}, err
	}
	deadline := activity.GetInfo(ctx).Deadline.Add(-activityio.ChecksPollMargin)
	started := time.Now()
	quarter, held := started.Add(time.Until(deadline)/4), ""
	show := func(ctx context.Context, line string) {
		if line != held {
			if err := r.gateWait.SetGateWait(ctx, t.ID, line); err != nil {
				log.Printf("task %s: show the pause of a part's move: %v", t.ID, err)
			}
		}
	}
	defer func() { show(context.WithoutCancel(ctx), "") }()
	var reran []rerunNote
	waited := map[[2]int64]bool{}
	mainRed := false
	for {
		var pr forge.PullRequestRef
		cs, err := r.forgejo.CombinedStatus(ctx, repo.Owner, repo.Name, sha)
		if err == nil && follow && t.PRNumber != 0 {
			pr, err = r.forgejo.PullRequestState(ctx, repo.Owner, repo.Name, t.PRNumber)
		}
		if err != nil && !forge.Away(err) {
			return activityio.ChecksResult{}, err
		}
		activity.RecordHeartbeat(ctx, cs.State)
		var res activityio.ChecksResult
		if err != nil {
			log.Printf("task %s: the checks of %s: %s", t.ID, sha, r.Scrub.String(err.Error()))
			started = time.Now() // a head's first status may come late after a gap
		} else {
			res = checksResult(cs, r.forgejo.PublicURL, nil)
		}
		if err == nil && follow && t.PRNumber != 0 {
			switch {
			case pr.HeadSHA != sha:
				res = activityio.ChecksResult{State: activityio.ChecksMoved, Head: pr.HeadSHA}
			case len(cs.Statuses) == 0 && time.Since(started) >= checksNoRunAfter:
				res = activityio.ChecksResult{State: activityio.ChecksNoRun}
			}
		}
		var notes []string
		if res.State == activityio.ChecksFailure {
			unsettled := false
			if unsettled, notes = r.killedChecks(ctx, t, repo, cs, r.jobLogOf(ctx, t, repo), &reran, waited); unsettled {
				res.State = ""
			}
		}
		var pause string
		if res.State == activityio.ChecksFailure && follow {
			why, err := mainWait(ctx, r.store, t)
			now, _, terr := r.store.Task(ctx, t.ID)
			err = errors.Join(err, terr)
			onHold := now.Held() && now.Hold.By == kernel.FactoryDecider
			switch {
			case err != nil:
				log.Printf("task %s: the pause of the merge queue: %s", t.ID, r.Scrub.String(err.Error()))
			case why != "" && (onHold || mainRed || r.failsAsMain(ctx, t, repo, cs, res)):
				mainRed, pause, res.State = true, why, ""
			case mainRed:
				return activityio.ChecksResult{State: activityio.ChecksMainRed}, nil
			}
		}
		if res.State == "" && pause == "" {
			if pause, err = r.Placer.pausedJob(ctx, t.Repository); err != nil {
				log.Printf("task %s: the pause of a part's move: %s", t.ID, r.Scrub.String(err.Error()))
			}
		}
		if held != "" && res.State == "" && pause == "" || pause != "" && !time.Now().Before(quarter) {
			if mainRed {
				return activityio.ChecksResult{State: activityio.ChecksMainRed}, nil
			}
			return activityio.ChecksResult{State: activityio.ChecksHeld}, nil
		}
		show(ctx, pause)
		held = pause
		if res.State == "" && !time.Now().Before(deadline) {
			res.State = activityio.ChecksTimeout
		}
		if res.State != "" {
			if res.State == activityio.ChecksFailure {
				res = checksResult(cs, r.forgejo.PublicURL, r.jobExcerptOf(ctx, t, repo))
				recordRefusals(ctx, r.cfg.Health, t, "ci", sha, codehealth.StructureRefusals(strings.Join(res.Findings, "\n")))
				res.Findings = append(res.Findings, notes...)
				r.annotateMainFailures(ctx, t, repo, cs, &res)
			}
			detail := map[string]any{"commit": sha, "state": res.State, "findings": res.Findings}
			if res.Head != "" {
				detail["head"] = res.Head
			}
			if len(reran) > 0 {
				detail["reran"] = reran
			}
			if p, ok, err := r.store.ProjectByRepository(ctx, t.Repository); err != nil || !ok {
				log.Printf("task %s: ci jobs of %s: no project for %s (%v)", t.ID, sha, t.Repository, err)
			} else if jobs, err := CIJobsOf(ctx, r.forgejo, r.forgejo.Access(p).Actions, repo.Owner, repo.Name, sha, r.cfg.CIQueue); err != nil {
				log.Printf("task %s: ci jobs of %s: %v", t.ID, sha, err)
			} else {
				detail["jobs"] = jobs
			}
			r.record(ctx, t.ID, "checks", gateresults.GateEnd(t, gateresults.GateChecks, detail))
			return res, nil
		}
		select {
		case <-ctx.Done():
			return activityio.ChecksResult{}, ctx.Err()
		case <-time.After(min(r.cfg.ChecksPoll, time.Until(deadline))):
		}
	}
}

// HeadChecks reads the staged head's combined commit status once, without
// the checks wait's polling: the read the approver does by hand, and the
// one the approval stage asks before its request. A
// red head answers its failing checks as WaitChecks reports them; one
// whose checks are still running, or that no check has reported on yet,
// answers pending with those checks as the findings, which the approval
// stage waits out within its bound. A head that carries its project's test
// context (chain.test_context), main's tested commit, is judged by that
// status alone: an invariant asks whether the tests pass, not whether the
// images built.
func (r *flow) HeadChecks(ctx context.Context, taskID, sha string) (activityio.ChecksResult, error) {
	t, repo, err := r.Task(ctx, taskID)
	if err != nil {
		return activityio.ChecksResult{}, err
	}
	cs, err := r.forgejo.CombinedStatus(ctx, repo.Owner, repo.Name, sha)
	if err != nil {
		return activityio.ChecksResult{}, err
	}
	_, p, _ := r.cfg.Policy().ProjectOf(t.Repository)
	if i := slices.IndexFunc(cs.Statuses, func(s forge.CommitStatus) bool { return s.Context == p.Chain.TestContext }); p.Chain.TestContext != "" && i >= 0 {
		cs = forge.CombinedStatus{State: cs.Statuses[i].State, Statuses: cs.Statuses[i : i+1]}
	}
	res := checksResult(cs, r.forgejo.PublicURL, r.jobExcerptOf(ctx, t, repo))
	switch res.State {
	case activityio.ChecksFailure:
		r.annotateMainFailures(ctx, t, repo, cs, &res)
	case activityio.ChecksSuccess:
	default:
		res = activityio.ChecksResult{State: activityio.ChecksPending, Findings: pendingCheckFindings(sha, cs), NoRunner: noRunner(cs)}
	}
	return res, nil
}

// Forgejo's descriptions of a job's status before it starts: one that waits
// for a runner, and one that waits for a job before it.
const (
	statusWaitsForRunner = "Waiting to run"
	statusWaitsForJob    = "Blocked by required conditions"
)

// noRunner says no runner took a job of cs: every status is pending and
// waits for a runner, or for a job that does.
func noRunner(cs forge.CombinedStatus) bool {
	return len(cs.Statuses) > 0 && !slices.ContainsFunc(cs.Statuses, func(s forge.CommitStatus) bool {
		return s.State != "pending" || s.Description != statusWaitsForRunner && s.Description != statusWaitsForJob
	}) && slices.ContainsFunc(cs.Statuses, func(s forge.CommitStatus) bool { return s.Description == statusWaitsForRunner })
}

// jobExcerptOf is excerptOf for a head's failed checks: the excerpt of a
// check's job (JobLogBlocks), when its target is a job of an actions run of
// the task's own repository (statusJob).
func (r *flow) jobExcerptOf(ctx context.Context, t kernel.Task, repo kernel.Repo) func(target string) (string, error) {
	return func(target string) (string, error) {
		token, j, err := r.statusJob(ctx, t, repo, target)
		if err != nil {
			log.Printf("task %s: job log %s: %v", t.ID, target, err)
			return "", err
		}
		blocks, err := JobLogBlocks(ctx, r.forgejo, token, repo, j, r.Scrub.String)
		if err != nil {
			log.Printf("task %s: job log %s: %v", t.ID, target, err)
			return "", err
		}
		return Excerpt(blocks, jobLogMaxLines, jobLogMaxBytes), nil
	}
}

// statusJob is the job a commit status's target names, which must be a job
// of an actions run of the task's own repository
// ("/owner/repo/actions/runs/{number}/jobs/{index}"), and the project's
// Actions token that reads it. The index counts the run's jobs in the order
// Forgejo lists them.
func (r *flow) statusJob(ctx context.Context, t kernel.Task, repo kernel.Repo, target string) (string, forge.ActionJob, error) {
	prefix := "/" + repo.Owner + "/" + repo.Name + "/actions/runs/"
	run, index, ok := strings.Cut(strings.TrimPrefix(target, prefix), "/jobs/")
	n, errRun := strconv.ParseInt(run, 10, 64)
	i, errIndex := strconv.Atoi(index)
	if !strings.HasPrefix(target, prefix) || !ok || errRun != nil || errIndex != nil {
		return "", forge.ActionJob{}, fmt.Errorf("target %q is no job of a run under %s", target, prefix)
	}
	p, ok, err := r.store.ProjectByRepository(ctx, t.Repository)
	if err != nil || !ok {
		return "", forge.ActionJob{}, fmt.Errorf("no project for %s (%v)", t.Repository, err)
	}
	token := r.forgejo.Access(p).Actions
	jobs, err := r.runJobs(ctx, token, repo, n)
	if err != nil {
		return "", forge.ActionJob{}, err
	}
	if i < 0 || i >= len(jobs) {
		return "", forge.ActionJob{}, fmt.Errorf("run %d lists %d jobs, no job %d", n, len(jobs), i)
	}
	return token, jobs[i], nil
}

// jobLogOf is logOf for a head's failed checks: the tail of a check's job
// log, when its target is an actions run of the task's own repository.
// The bot collaborates on every project repository, so its session can
// read any of their logs; a status could name one outside this task's own
// run and pull another project's log (M1, review-task115.md).
func (r *flow) jobLogOf(ctx context.Context, t kernel.Task, repo kernel.Repo) func(target string) ([]byte, error) {
	prefix := "/" + repo.Owner + "/" + repo.Name + "/actions/runs/"
	return func(target string) ([]byte, error) {
		if !strings.HasPrefix(target, prefix) {
			err := fmt.Errorf("target %q outside %s", target, prefix)
			log.Printf("task %s: job log %s: %v", t.ID, target, err)
			return nil, err
		}
		body, err := r.forgejo.JobLog(ctx, target)
		if err != nil {
			log.Printf("task %s: job log %s: %v", t.ID, target, err)
		}
		return body, err
	}
}

// pendingCheckFindings name the checks that have not finished on sha: a
// combined state of pending, or none reported yet.
func pendingCheckFindings(sha string, cs forge.CombinedStatus) []string {
	var out []string
	for _, s := range cs.Statuses {
		if s.State != "success" && s.State != "warning" && s.State != "skipped" {
			finding := fmt.Sprintf("check %q is still %s on %s", s.Context, cmp.Or(s.State, "pending"), sha)
			if s.Description != "" {
				finding += " (" + s.Description + ")"
			}
			out = append(out, finding)
		}
	}
	if len(out) == 0 && len(cs.Statuses) > 0 {
		out = append(out, fmt.Sprintf("the checks on %s are not settled (combined state %q)", sha, cs.State))
	}
	if len(out) == 0 {
		out = append(out, "no check has reported on "+sha+" yet")
	}
	return out
}

// BranchHead is the head of the task's branch on the fork when it holds
// finished work past the task's base, "" when it is at the base, missing or
// at an interim commit.
func (r *flow) BranchHead(ctx context.Context, taskID string) (string, error) {
	t, repo, err := r.Task(ctx, taskID)
	if err != nil {
		return "", err
	}
	head, err := r.branchHead(ctx, t, repo)
	if err != nil || head == "" {
		return "", err
	}
	if wip, _, err := r.wipCommit(ctx, repo, head); err != nil || wip {
		return "", err
	}
	return head, nil
}

// WorkHead is the head of taskID's branch past the base, whoever pushed it:
// the work the card holds on its branch, interim work included.
func (r *flow) WorkHead(ctx context.Context, taskID string) (string, error) {
	t, repo, err := r.Task(ctx, taskID)
	if err != nil {
		return "", err
	}
	return r.branchHead(ctx, t, repo)
}

// branchHead is the task's branch head past the base, whoever pushed it.
// A runner without a Forgejo client reads no branch.
func (r *flow) branchHead(ctx context.Context, t kernel.Task, repo kernel.Repo) (string, error) {
	if r.forgejo == nil {
		return "", nil
	}
	fork := r.forgejo.Fork(repo)
	head, err := r.forgejo.BranchHeadSHA(ctx, fork.Owner, fork.Name, sessionfacts.TaskBranch(t))
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("branch head: %w", err)
	case head == t.SHA:
		return "", nil
	}
	return head, nil
}

// RerunChecks runs the checks of sha, the head of the task's branch, once
// more: the red jobs of its runs again on sha itself (rerunRedChecks),
// which it answers, else, with no red job that can run again, an empty
// commit on top of it, which Forgejo's pull_request synchronize runs the
// workflows on. A branch on any other head, whoever moved it, answers
// that head, which the workflow decides as a moved head (movedPast).
func (r *flow) RerunChecks(ctx context.Context, taskID, sha string) (string, error) {
	t, repo, err := r.Task(ctx, taskID)
	if err != nil {
		return "", err
	}
	f, fork, branch, err := r.headBranch(ctx, t, repo)
	if err != nil {
		return "", err
	}
	head, err := f.BranchHeadSHA(ctx, fork.Owner, fork.Name, branch)
	if err != nil {
		return "", fmt.Errorf("branch head: %w", err)
	}
	if head == sha {
		ran, err := r.rerunRedChecks(ctx, t, repo, sha)
		if err != nil {
			return "", fmt.Errorf("re-run the red jobs: %w", err)
		}
		if ran {
			r.record(ctx, taskID, stepChecksRerun, map[string]any{"commit": sha, "head": sha})
			return sha, nil
		}
		if head, err = f.CommitFiles(ctx, fork.Owner, fork.Name, branch, "",
			forge.Attribution{Role: "checks", Task: t.ID, Human: t.Author}, "Run the checks of "+sha+" again", nil); err != nil {
			return "", fmt.Errorf("empty commit: %w", err)
		}
	}
	r.record(ctx, taskID, stepChecksRerun, map[string]any{"commit": sha, "head": head})
	return head, nil
}

// FactoryPRSources reports whether source is one of alerts.FactoryPRSourceList.
func FactoryPRSources(source string) bool { return slices.Contains(alerts.FactoryPRSourceList, source) }

// UntrustedCloseRecorded reports whether events hold the record of the close
// at at as one by a user who cannot write.
func UntrustedCloseRecorded(events []kernel.IntakeEvent, at time.Time) bool {
	return slices.ContainsFunc(events, func(e kernel.IntakeEvent) bool {
		return e.Kind == IntakeUntrustedClose && e.CommentID == at.UnixMicro()
	})
}

// IntakeUntrustedClose records a close of a task's issue by a user who
// cannot write the repository, keyed by the close's time (CommentID, in
// microseconds since the epoch): never signalled, and recorded once per
// close so the heal pass leaves it alone.
const IntakeUntrustedClose = "untrusted_close"

// headBranch is where task t's head is written, as whom: its branch on the
// bot's fork, or for a factory pull request card (roadmap 264) its pull
// request's head, on the fork of the bot or of the projects user that
// opened it. A head on any other fork is no one's factoryd writes.
func (r *flow) headBranch(ctx context.Context, t kernel.Task, repo kernel.Repo) (*forge.Forgejo, kernel.Repo, string, error) {
	if !FactoryPRSources(t.Source) {
		return r.forgejo, r.forgejo.Fork(repo), sessionfacts.TaskBranch(t), nil
	}
	pr, err := r.forgejo.PullRequestState(ctx, repo.Owner, repo.Name, t.PRNumber)
	if err != nil {
		return nil, kernel.Repo{}, "", fmt.Errorf("pull request #%d: %w", t.PRNumber, err)
	}
	fork, err := kernel.SplitRepo(pr.HeadRepo)
	if err != nil {
		return nil, kernel.Repo{}, "", activityio.TerminalError("pull request #%d's head repository %q: %v", t.PRNumber, pr.HeadRepo, err)
	}
	f, err := r.forkOwner(fork)
	if err != nil {
		return nil, kernel.Repo{}, "", activityio.TerminalError("pull request #%d's head is on %s, %v: its checks run again from Forgejo's run page", t.PRNumber, pr.HeadRepo, err)
	}
	return f, fork, pr.Head, nil
}

// forkOwner is the client of the identity that owns fork, the only one
// that writes it: the bot's, or the projects user's. A fork of any other
// owner is no one's factoryd writes.
func (r *flow) forkOwner(fork kernel.Repo) (*forge.Forgejo, error) {
	switch {
	case fork.Owner == r.forgejo.BotUser:
		return r.forgejo, nil
	case fork.Owner == r.cfg.ProjectsUser && r.cfg.ProjectsUser != "":
		return r.forgejo.As(r.cfg.ProjectsUser, r.forgejo.ProjectsToken), nil
	}
	return nil, fmt.Errorf("a fork factoryd does not write")
}

// ChecksGreen says combined status cs reads green as the gates read it: a
// head that reports no statuses is still pending, and warning and skipped
// count as green.
func ChecksGreen(cs forge.CombinedStatus) bool {
	return checksResult(cs, "", nil).State == activityio.ChecksSuccess
}

// checksResult maps a combined status onto a verdict; empty means still
// pending (no status reported yet counts as pending, not as success). For
// each failed status, excerptOf's answer is appended to the finding (nil
// skips fetching entirely, an error just leaves the finding without it: a
// log factoryd cannot read must not sink the whole check; backlog 85,
// design 4.4).
func checksResult(cs forge.CombinedStatus, baseURL string, excerptOf func(targetURL string) (string, error)) activityio.ChecksResult {
	if len(cs.Statuses) == 0 {
		return activityio.ChecksResult{}
	}
	switch cs.State {
	case "success", "warning", "skipped":
		return activityio.ChecksResult{State: activityio.ChecksSuccess}
	case "failure", "error":
		res := activityio.ChecksResult{State: activityio.ChecksFailure}
		for _, s := range cs.Statuses {
			if s.State != "failure" && s.State != "error" {
				continue
			}
			target := s.TargetURL
			display := target
			if strings.HasPrefix(display, "/") {
				display = strings.TrimSuffix(baseURL, "/") + display
			}
			finding := fmt.Sprintf("check %q: %s — %s (%s)", s.Context, s.State, s.Description, display)
			failed := activityio.FailedCheck{Name: s.Context}
			if excerptOf != nil && target != "" {
				if tail, err := excerptOf(target); err == nil && tail != "" {
					failed.Tail = tail
					finding += "\n" + tail
				}
			}
			res.Findings = append(res.Findings, finding)
			res.Failed = append(res.Failed, failed)
		}
		return res
	}
	return activityio.ChecksResult{}
}

// mainFailureSuffix opens the note a head finding carries when its check
// fails on main the same way, closed with main's failing context and a
// parenthesis: the defect is pre-existing there, not this card's (Stage
// 19, finding 195).
const mainFailureSuffix = " (also failing on main: "

// failsAsMain says every finding of res, the red head, fails on main the same way.
func (r *flow) failsAsMain(ctx context.Context, t kernel.Task, repo kernel.Repo, head forge.CombinedStatus, res activityio.ChecksResult) bool {
	res.Findings, res.Failed = slices.Clone(res.Findings), slices.Clone(res.Failed)
	r.annotateMainFailures(ctx, t, repo, head, &res)
	return len(res.Findings) > 0 && !slices.ContainsFunc(res.Findings, func(f string) bool { return !strings.Contains(f, mainFailureSuffix) })
}

// annotateMainFailures reads main's state, the checks of the commit whose red
// pauses the merge queue, else of the one main's
// head was tested as (TestedCommit), when a head run failed and marks
// each finding whose check fails on main the same way: main fails the same
// check (the check, not the context name, for main does not run the pull
// request's workflow: a head reports pr / check (pull_request) where main
// reports ci / check (push)), and each of the head job's failures is one
// of main's job's (sameFailures). So the agent's session and the
// supervisor's guidance point at the real defect instead of the card. A
// main run that has not reported the check counts as passing. Any error
// (no main branch, an unreadable status or log) logs and leaves the
// findings as they are: a pre-existing red must never sink the gate's
// verdict.
func (r *flow) annotateMainFailures(ctx context.Context, t kernel.Task, repo kernel.Repo, head forge.CombinedStatus, res *activityio.ChecksResult) {
	if t.MergesInto() != kernel.MainBranch {
		return // a stage's branch starts at a green main and has no run of its own
	}
	p, _, err := r.store.QueuePause(ctx, t.Repository)
	mainSHA := p.SHA
	if err == nil && mainSHA == "" {
		mainSHA, err = r.forgejo.BranchHeadSHA(ctx, repo.Owner, repo.Name, kernel.MainBranch)
		if err == nil {
			mainSHA, err = r.forgejo.TestedCommit(ctx, repo, mainSHA)
		}
	}
	if err != nil {
		log.Printf("checks gate: main head of %s/%s: %v", repo.Owner, repo.Name, err)
		return
	}
	if mainSHA == "" || slices.ContainsFunc(res.Findings, func(f string) bool { return strings.Contains(f, mainFailureSuffix) }) {
		// the status of sha itself answers when no sha is given; an empty
		// head would repeat it and mark the head's own failure as main's
		return
	}
	cs, err := r.forgejo.CombinedStatus(ctx, repo.Owner, repo.Name, mainSHA)
	if err != nil {
		log.Printf("checks gate: combined status of %s/%s at %s: %v", repo.Owner, repo.Name, mainSHA, err)
		return
	}
	failing := failingChecks(cs)
	if len(failing) == 0 {
		return
	}
	for i, finding := range res.Findings {
		ctxName, _, ok := strings.Cut(strings.TrimPrefix(finding, `check "`), `"`)
		if !ok {
			continue
		}
		onMain, mainFails := failing[checkOf(ctxName)]
		h := slices.IndexFunc(head.Statuses, func(s forge.CommitStatus) bool { return s.Context == ctxName })
		if mainFails && h >= 0 && r.sameFailures(ctx, t, repo, head.Statuses[h].TargetURL, onMain.TargetURL) {
			res.Findings[i] += mainFailureSuffix + onMain.Context + ")"
		}
	}
	for i, f := range res.Failed {
		_, res.Failed[i].OnMain = failing[checkOf(f.Name)]
	}
}

// sameFailures says each failure of the head's job at headTarget is one of
// the failures of main's job at mainTarget (failuresOf): false when either
// is unknown.
func (r *flow) sameFailures(ctx context.Context, t kernel.Task, repo kernel.Repo, headTarget, mainTarget string) bool {
	var sets [2]map[string]bool
	for k, target := range []string{headTarget, mainTarget} {
		token, j, err := r.statusJob(ctx, t, repo, target)
		if err == nil {
			sets[k], err = failuresOf(ctx, r.forgejo, token, repo, j)
		}
		if err != nil {
			log.Printf("checks gate: failures of %s: %v", target, err)
			return false
		}
	}
	for f := range sets[0] {
		if !sets[1][f] {
			return false
		}
	}
	return true
}

// failingChecks maps the check of each context a combined status reports
// as failure or error to that status: main's failing context closes the
// note a head finding carries, for main's context names the push run, not
// the pull request's, and its target is main's job.
func failingChecks(cs forge.CombinedStatus) map[string]forge.CommitStatus {
	by := map[string]forge.CommitStatus{}
	for _, s := range cs.Statuses {
		if s.State == "failure" || s.State == "error" {
			by[checkOf(s.Context)] = s
		}
	}
	return by
}

// checkOf names the check a context runs, without the workflow before
// the separator or the event after it: pr / check (pull_request) and
// ci / check (push) both run check, which plain check already names.
func checkOf(context string) string {
	check := context
	if _, after, ok := strings.Cut(check, " / "); ok {
		check = after
	}
	if before, _, ok := strings.Cut(check, " ("); ok {
		check = before
	}
	return check
}

// jobLogMaxLines and jobLogMaxBytes bound the excerpt a finding carries
// (design 4.4): enough to show the failure, never enough to flood a
// message.
const (
	jobLogMaxLines = 40
	jobLogMaxBytes = 4096
)

// maxExcerptBlocks bounds the blocks of one job's excerpt. A pull request
// writes its own workflow, so it decides how many steps fail.
const maxExcerptBlocks = 4

// logBlock is one part of a red job's excerpt: an opening line, empty for
// none, and the log whose last lines it shows.
type logBlock struct {
	head string
	log  string
}

var (
	closingLine = regexp.MustCompile(`^[^\w\s]*\s*Job (?:succeeded|failed)\s*$`)
	failLine    = regexp.MustCompile(`^(?:--- )?FAIL\b`)
)

// runnerDied reports whether a red job's log ends cut: a runner that ran
// to its end writes a closing line, "Job failed" or "Job succeeded", and a
// failing go test writes a FAIL line; a pod killed, evicted or lost mid-job
// leaves neither.
func runnerDied(log []byte) bool {
	for _, line := range strings.Split(string(log), "\n") {
		line = StripLogTimestamp(strings.TrimRight(line, "\r"))
		if closingLine.MatchString(line) || failLine.MatchString(line) {
			return false
		}
	}
	return true
}

// JobLogBlocks are the parts of the excerpt of job j's log at its attempt,
// each scrubbed. Forgejo's own steps of the attempt say which failed: the
// log of each failed step that wrote a line is a block, and the tail of the
// whole log follows them when the runner died (runnerDied), for the kill
// lies past the lines Forgejo gave its step. "Complete job", the last
// step, carries the job's status and the runner's closing lines, so it is
// never a failed step. A job with no failed step that wrote a line, or
// whose steps Forgejo lists for another attempt or not at all, has the
// tail of its whole log alone. The log itself never divides the excerpt:
// a pull request writes it.
func JobLogBlocks(ctx context.Context, f *forge.Forgejo, token string, repo kernel.Repo, j forge.ActionJob, scrub func(string) string) ([]logBlock, error) {
	whole, err := f.ActionJobLog(ctx, token, repo.Owner, repo.Name, j.ID, j.Attempt, forge.WholeLog, mainLogRead)
	if err != nil {
		return nil, err
	}
	attempt, steps, err := f.ActionJobSteps(ctx, token, repo.Owner, repo.Name, j.ID)
	if err != nil {
		log.Printf("steps of job %s (%d) of %s/%s: %v", j.Name, j.ID, repo.Owner, repo.Name, err)
	}
	if attempt != j.Attempt {
		steps = nil
	}
	var blocks []logBlock
	for _, s := range steps[:max(0, len(steps)-1)] {
		if s.Status != "failure" {
			continue
		}
		body, err := f.ActionJobLog(ctx, token, repo.Owner, repo.Name, j.ID, j.Attempt, s.Number, mainLogRead)
		if err != nil {
			log.Printf("log of step %d of job %s (%d) of %s/%s: %v", s.Number, j.Name, j.ID, repo.Owner, repo.Name, err)
			continue
		}
		if strings.TrimSpace(string(body)) != "" {
			blocks = append(blocks, logBlock{head: fmt.Sprintf("Step %q failed. Its last lines:", textutil.Truncate(textutil.OneLine(scrub(s.Name)), stepNameMax)), log: scrub(string(body))})
		}
	}
	tail := logBlock{log: scrub(string(whole))}
	switch {
	case len(blocks) == 0:
		return []logBlock{tail}, nil
	case runnerDied(whole):
		tail.head = "The runner died. The last lines of the job's log:"
		blocks = append(blocks, tail)
	}
	return blocks, nil
}

// stepNameMax bounds a step's name in its block's opening line.
const stepNameMax = 80

// Excerpt joins blocks, each its opening line over the last lines of its
// log (logTail), at most maxLines lines and maxBytes bytes in all. Past
// maxExcerptBlocks it keeps the first blocks and the last. Each block has
// an even share of the lines and of the bytes and is cut from its own
// front, so the long lines of one block never push out another. An
// opening line that does not fit its block's share is left out.
func Excerpt(blocks []logBlock, maxLines, maxBytes int) string {
	if len(blocks) > maxExcerptBlocks {
		blocks = append(blocks[:maxExcerptBlocks-1:maxExcerptBlocks-1], blocks[len(blocks)-1])
	}
	n := len(blocks)
	if n == 0 {
		return ""
	}
	lines, size := maxLines/n, (maxBytes-(n-1))/n
	parts := make([]string, 0, n)
	for _, b := range blocks {
		if b.head == "" || lines < 2 || len(b.head)+1 >= size {
			parts = append(parts, logTail(b.log, lines, size))
			continue
		}
		parts = append(parts, b.head+"\n"+logTail(b.log, lines-1, size-len(b.head)-1))
	}
	return strings.Join(parts, "\n")
}

// logTail is log's last maxLines lines, each with its leading Forgejo
// Actions timestamp stripped, cut down to at most maxBytes by dropping
// whole lines from the front: the kept text always starts at a line, never
// mid-line. A single line past the byte cap on its own is cut hard at the
// nearest UTF-8 rune boundary, since no line boundary can satisfy it.
func logTail(log string, maxLines, maxBytes int) string {
	lines := strings.Split(strings.TrimRight(log, "\n"), "\n")
	lines = lines[max(0, len(lines)-maxLines):]
	for i, line := range lines {
		lines[i] = StripLogTimestamp(line)
	}
	tail := strings.Join(lines, "\n")
	for len(tail) > maxBytes {
		_, rest, ok := strings.Cut(tail, "\n")
		if !ok {
			cut := len(tail) - maxBytes
			for cut < len(tail) && !utf8.RuneStart(tail[cut]) {
				cut++
			}
			return tail[cut:]
		}
		tail = rest
	}
	return tail
}

// StripLogTimestamp removes line's leading RFC3339Nano timestamp and
// space, Forgejo's raw Actions log format (e.g.
// "2026-09-30T22:50:22.9434409Z go test ./..."), which otherwise spends
// about 1.1 KiB of jobLogMaxBytes across a full 40-line tail on timestamps
// alone (M2, review-task115.md). A line without one is kept as-is.
func StripLogTimestamp(line string) string {
	ts, rest, ok := strings.Cut(line, " ")
	if !ok {
		return line
	}
	if _, err := time.Parse(time.RFC3339Nano, ts); err != nil {
		return line
	}
	return rest
}

// PullRequestMerged tells a merge (which closes the issue through "Closes
// #N") from a plain close of the issue.
func (r *flow) PullRequestMerged(ctx context.Context, taskID string, number int64) (bool, error) {
	_, repo, err := r.Task(ctx, taskID)
	if err != nil {
		return false, err
	}
	pr, err := r.forgejo.PullRequestState(ctx, repo.Owner, repo.Name, number)
	return pr.Merged, err
}

// AlertPreCheck is an alert card's pre-check before its first model call
// (roadmap 181, Stage 18 item 3.12): it reads the alerts rows of the
// card's series, the one record of whether the alert fires (kept true by
// the resolve deliveries, FluxPass and SweepSigNoz), and reports whether
// it still fires (AlertFires). An alert that no longer fires was a
// transient burst: the card closes itself without spending on a model
// call. An event (eventLabel) still fires: it happened, and its resolve
// only says the rule's window moved on. No alert fingerprint on the card,
// or no row of it, says it still fires: the check never stops a card on
// its own absence.
func (r *flow) AlertPreCheck(ctx context.Context, taskID string) (bool, error) {
	t, ok, err := r.store.Task(ctx, taskID)
	if err != nil {
		return false, err
	}
	if !ok || t.AlertFingerprint == "" {
		return true, nil
	}
	rows, err := r.store.CardAlerts(ctx, taskID)
	if err != nil {
		return false, err
	}
	return len(rows) == 0 || AlertFires(rows), nil
}

// Finish is the terminal step. A failed or closed task's open pull request
// is closed first, with the reason, and a closed or done task's issue
// still open too (a factory-PR card's pull request carries no "Closes
// #N"), but a plan card's, done each time a
// revision files its cards, and not again when the chain covers a merged
// card (an issue a person reopened since stays open); a merged task's
// branch on the fork is deleted, and an update card's at any end. Both return a transient error, so a Forgejo blip retries them before the task
// turns final, while one Forgejo refuses is logged and passed: no retry
// fixes it, and failing here would have the heal pass restart the
// workflow every minute. Then completion (credentials revoked, keys blocked, final status,
// issue label) and, for a failure, the reason as an issue comment. The
// end of a plan's revert card ends its pause (revertEnded).
// Finishing an already-finished task, or a merged one, is a no-op, so a
// retried Finish never double-completes and never ends a merged card
// without its chain. A done end of a card whose pull request merged
// records its merge commit (cardMerged); one that waits for its chain
// (EndsMerged) runs every step of done and lands in merged, not final and
// without task_ended: EndCovered ends it at live, CloseMerged at a
// human's close.
func (r *flow) Finish(ctx context.Context, taskID, final, reason string) error {
	return r.finish(ctx, taskID, final, reason, false)
}

// EndCovered ends merged card taskID done: run, a green run of its
// chain, covers it. The chain poller's reconciler calls it every tick, so
// a card already done is a no-op.
func (r *flow) EndCovered(ctx context.Context, taskID string, run int64) error {
	return r.finish(ctx, taskID, "done", fmt.Sprintf("live: covered by CI run %d", run), true)
}

// CloseMerged ends merged card taskID closed on closer's close of its
// issue or its card: its change merged but no chain ran it live, so the
// card is not done.
func (r *flow) CloseMerged(ctx context.Context, taskID, closer string) error {
	return r.finish(ctx, taskID, "closed", "closed by "+closer+": ended without a live chain", true)
}

// finish is the one end of a task. afterMerge picks the cards it ends: a
// merged card for the ends after the merge, else one neither merged nor
// final.
func (r *flow) finish(ctx context.Context, taskID, final, reason string, afterMerge bool) error {
	t, ok, err := r.store.Task(ctx, taskID)
	if err != nil {
		return err
	}
	if !ok || kernel.Final(t.Status) || (t.Status == "merged") != afterMerge {
		if ok && !afterMerge && t.Source == kernel.SourceRulesSwitch && (t.Status == "failed" || t.Status == "closed") {
			return r.switchEnded(ctx, t, t.Status, reason)
		}
		if ok && kernel.Final(t.Status) {
			// a retry after the end: the rules' end runs again
			return r.rulesEndOf(ctx, t, t.Status)
		}
		return nil // nothing to finish here: gone, already final, or not this entry's
	}
	// the end the run decided is stored before any Forgejo read or
	// cleanup, so a run restarted after one that kept failing finishes
	// with it; a merged card stays merged
	if !afterMerge {
		if err := r.store.CloseTask(ctx, taskID, closable, final, reason); err != nil {
			return err
		}
	}
	// a switch's replacement takes its cards before they hear of its end
	if t.Source == kernel.SourceRulesSwitch && (final == "failed" || final == "closed") {
		if err := r.switchEnded(ctx, t, final, reason); err != nil {
			return err
		}
	}
	// a malformed repository still completes the task, only uncommented
	repo, repoErr := kernel.SplitRepo(t.Repository)
	state := final
	merged := afterMerge
	if !afterMerge && final != "failed" && repoErr == nil && t.PRNumber > 0 {
		if merged, err = r.cardMerged(ctx, repo, t); err != nil {
			return err
		}
	}
	if final == "done" && !afterMerge && merged && (t.MergesInto() != kernel.MainBranch || EndsMerged(t, r.cfg.Policy().Tree)) {
		state = "merged"
	}
	if err := r.store.DeleteLiveSession(ctx, taskID); err != nil {
		return err
	}
	r.forgetNamespace(ctx, taskID)
	why := r.untrusted(t, reason)
	msg := "This card failed: " + why
	if repoErr == nil {
		if final != "done" {
			if final == "closed" {
				msg = "This card closed: " + why
			}
			if err := cleanup(taskID, "close its pull request", r.closeTaskPullRequest(ctx, repo, t, msg)); err != nil {
				return err
			}
		}
		if finishClosesIssue(t, final, afterMerge) {
			closing := msg
			switch {
			case final == "done" && merged:
				closing = fmt.Sprintf("Pull request #%d merged, and this card ends with it.", t.PRNumber)
			case final == "done":
				closing = textutil.Capitalize(why) + ". This card ends with it."
			}
			if err := cleanup(taskID, "close its issue", r.closeTaskIssue(ctx, repo, t, closing)); err != nil {
				return err
			}
		}
		// an update card's branch holds one move and the work on it, and
		// no later card takes either up
		if merged || kernel.IsUpdate(t.Source) {
			fork := r.forgejo.Fork(repo)
			if err := cleanup(taskID, "delete its branch", r.forgejo.DeleteBranch(ctx, fork.Owner, fork.Name, sessionfacts.TaskBranch(t))); err != nil {
				return err
			}
		}
	}
	if err := r.store.ResolveApprovals(ctx, taskID, "", "denied", kernel.FactoryDecider, "the task ended "+state+": "+reason); err != nil {
		return err
	}
	if _, err := r.leaveQueue(ctx, taskID, "the task ended "+state); err != nil {
		return err
	}
	if merged && !afterMerge {
		if err := cleanup(taskID, "file its late findings", r.fileLateFindings(ctx, t)); err != nil {
			return err
		}
		if repoErr == nil {
			// no step to skip: a card left as it is would end done
			if err := r.endReverted(ctx, repo, t); err != nil {
				return fmt.Errorf("end the cards that %s reverted: %w", taskID, err)
			}
		}
	}
	if t.Integration && merged && !afterMerge {
		// before t ends: a card that ended is not finished again
		if t, _, err = r.store.Task(ctx, taskID); err != nil {
			return err
		}
		if err := r.landStage(ctx, t); err != nil {
			return fmt.Errorf("end the stage that %s merged: %w", taskID, err)
		}
	}
	v := alertVerdict(final, reason)
	if v == alerts.VerdictNoise && t.Source == kernel.SourceAlert && repoErr == nil {
		labels, err := r.forgejo.IssueLabels(ctx, repo.Owner, repo.Name, t.IssueNumber)
		if err := cleanup(taskID, "read its issue's labels", err); err != nil {
			return err
		}
		if slices.Contains(labels, LabelReal) {
			v = alerts.VerdictReal
		}
	}
	if err := r.store.JudgeTaskAlerts(ctx, taskID, alerts.AlertSigNoz, v, kernel.FactoryDecider); err != nil {
		return err
	}
	if err := r.store.JudgeOpenTaskAlerts(ctx, taskID, alerts.VerdictUnjudged, kernel.FactoryDecider); err != nil {
		return err
	}
	if err := r.completion.Complete(ctx, taskID, state, final, reason); err != nil {
		return err
	}
	if repoErr == nil && final == "failed" && t.IssueNumber != 0 && !finishClosesIssue(t, final, afterMerge) {
		if _, err := r.forgejo.CreateIssueComment(ctx, repo.Owner, repo.Name, t.IssueNumber, msg); err != nil {
			log.Printf("task %s: comment failure reason: %v", taskID, err)
		}
	}
	r.record(ctx, taskID, "final", map[string]any{"state": state, "reason": reason})
	r.revertEnded(ctx, t, final, merged)
	if state == "merged" {
		// its work is in main, so the cards that wait for it start now
		signalDependents(ctx, r.store, r.cfg.Workflows, taskID)
		PullQueued(ctx, r.store, r.cfg.Workflows)
		return nil
	}
	// after the final state, never ahead of an end that may not come; a
	// crash between the two loses only this record
	TaskEnded(ctx, r.timeline, r.store, r.forgejo, r.cfg.Workflows, t, final, why)
	if kernel.IsPlanCard(t) {
		r.wakePass(PassCriteria)
	}
	if err := r.rulesEndOf(ctx, t, final); err != nil {
		return err
	}
	if final == "failed" {
		// the end is done; a failed send leaves the impasse to the sweep
		if err := r.impasse(ctx, t); err != nil {
			log.Printf("task %s: impasse: %v", taskID, err)
		}
	}
	return nil
}

// EndsMerged tells a card that waits for its chain once its pull request
// merged: one in a project of tree whose chain runs. A repository no
// project file names runs no chain. A roll is live when its own rollout
// says so, before it finishes.
func EndsMerged(t kernel.Task, tree policy.Tree) bool {
	_, p, ok := tree.ProjectOf(t.Repository)
	return ok && t.PRNumber > 0 && t.Source != kernel.SourceRoll && t.Source != kernel.SourcePart && p.Chain.Resolved().Mode == policy.ChainModeRun
}

// cardMerged tells whether card t's pull request merged: a recorded merge
// commit says so without a read, else Forgejo answers and its merge
// commit is recorded, whatever path merged the card, a roll a human
// merged included. A merge the heal discovers this way records its
// receipt (roadmap 66) — the paths that merged it, the merge gate and
// the webhook, recorded theirs already, and the first write stands. An
// answer no retry changes (a refusal, a pull request Forgejo no longer
// has) is logged and reads as no merge, whichever end the card takes:
// its credentials are revoked, rather than failing its end every minute.
func (r *flow) cardMerged(ctx context.Context, repo kernel.Repo, t kernel.Task) (bool, error) {
	if t.MergeCommit != "" {
		return true, nil
	}
	pr, err := r.forgejo.PullRequestState(ctx, repo.Owner, repo.Name, t.PRNumber)
	if ForgejoTerminal(err) {
		log.Printf("task %s: finish: could not read pull request #%d, reading it as unmerged: %v", t.ID, t.PRNumber, err)
		return false, nil
	}
	if err != nil || !pr.Merged {
		return false, err
	}
	if err := r.store.SetTaskMergeCommit(ctx, t.ID, pr.MergeCommit); err != nil {
		return true, err
	}
	r.recordReceipt(ctx, t.ID, t.PRNumber)
	return true, nil
}

// cleanup passes a Finish cleanup step's Forgejo refusal, logged, and
// returns any other error for a retry.
func cleanup(taskID, step string, err error) error {
	if ForgejoTerminal(err) {
		log.Printf("task %s: finish: could not %s, completing anyway: %v", taskID, step, err)
		return nil
	}
	return err
}

// closeTaskIssue closes an ending task's issue while it is still open, as
// factoryd's recorded close with msg as the reason, as
// closeTaskPullRequest does on the pull request: the card a change request
// closed reads closed on its issue as on the
// board, and so does a done card whose end closed no issue. An issue a
// human or the merge's "Closes #N" closed is left.
func (r *flow) closeTaskIssue(ctx context.Context, repo kernel.Repo, t kernel.Task, msg string) error {
	closed, err := r.forgejo.IssueClosed(ctx, repo.Owner, repo.Name, t.IssueNumber)
	if err != nil || closed {
		return err
	}
	return CloseIssueAsFactory(ctx, r.store, r.forgejo, t, msg)
}

// closeTaskPullRequest closes the task's pull request while it is still
// open, then leaves msg as the reason: a failed task leaves no pull
// request behind. The comment follows the close so a retried close never
// repeats it, and a retry finds the pull request closed and posts nothing.
// A task whose number never got recorded (a crash between opening and
// recording) is found by its branch on the fork; a recorded one Forgejo
// no longer has leaves nothing to close. The checks of a pull request
// closed unmerged, by this call or before it, are cancelled.
func (r *flow) closeTaskPullRequest(ctx context.Context, repo kernel.Repo, t kernel.Task, msg string) error {
	var pr *forge.PullRequestRef
	if t.PRNumber != 0 {
		state, err := r.forgejo.PullRequestState(ctx, repo.Owner, repo.Name, t.PRNumber)
		if errors.Is(err, kernel.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		pr = &state
	} else {
		var err error
		if pr, err = r.forgejo.FindOpenPullRequestForBranch(ctx, repo.Owner, repo.Name, r.forgejo.Fork(repo), sessionfacts.TaskBranch(t)); err != nil {
			return err
		}
	}
	if pr == nil || pr.Merged {
		return nil
	}
	if pr.State == "open" {
		if err := r.forgejo.ClosePullRequest(ctx, repo.Owner, repo.Name, pr.Number); err != nil {
			return err
		}
		if _, err := r.forgejo.CreateIssueComment(ctx, repo.Owner, repo.Name, pr.Number, msg); err != nil {
			log.Printf("task %s: comment failure reason on pull request #%d: %v", t.ID, pr.Number, err)
		}
	}
	r.stopClosedPullRequest(ctx, repo, t.ID, *pr)
	return nil
}

// stopClosedPullRequest is cancelPullRequestRuns for task taskID's pull
// request pr, closed unmerged: a failure is logged, since the close stands.
func (r *flow) stopClosedPullRequest(ctx context.Context, repo kernel.Repo, taskID string, pr forge.PullRequestRef) {
	if err := r.cancelPullRequestRuns(ctx, repo, pr); err != nil {
		log.Printf("task %s: cancel the runs of closed pull request #%d: %v", taskID, pr.Number, err)
	}
}

// cancelPullRequestRuns cancels the waiting and running Actions runs of
// pull request pr's head: Forgejo's close of a pull request cancels none,
// and each holds a check pod for nothing.
func (r *flow) cancelPullRequestRuns(ctx context.Context, repo kernel.Repo, pr forge.PullRequestRef) error {
	p, ok, err := r.store.ProjectByRepository(ctx, repo.String())
	if err != nil || !ok {
		return err
	}
	token := r.forgejo.Access(p).Actions
	runs, err := r.forgejo.ActionRuns(ctx, token, repo.Owner, repo.Name, url.Values{"event": {"pull_request"}, "head_sha": {pr.HeadSHA}})
	if err != nil {
		return err
	}
	var failed []error
	for _, run := range runs {
		if run.PullNumber() == pr.Number && !forge.DoneStatus(run.Status) {
			failed = append(failed, r.forgejo.CancelActionRun(ctx, token, repo.Owner, repo.Name, run.ID))
		}
	}
	return errors.Join(failed...)
}

// andSentence is text with sentence after it, text ended as a sentence
// first, and sentence alone for no text.
func andSentence(text, sentence string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return sentence
	}
	if !strings.ContainsAny(text[len(text)-1:], ".!?") {
		text += "."
	}
	return text + " " + sentence
}

// activities are the workflow part's Temporal activities by name: RegisterActivities sums them.
func (p *flow) activities() map[string]any {
	return map[string]any{
		stepnames.ActivityEnsureIssue:        p.EnsureIssue,
		stepnames.ActivitySetState:           p.SetState,
		stepnames.ActivitySetGate:            p.SetGate,
		stepnames.ActivityRunSession:         p.RunSession,
		stepnames.ActivityRunningTime:        p.RunningTime,
		stepnames.ActivityOpenPullRequest:    p.OpenPullRequest,
		stepnames.ActivityWaitChecks:         p.WaitChecks,
		stepnames.ActivityHeadChecks:         p.HeadChecks,
		stepnames.ActivityRerunChecks:        p.RerunChecks,
		stepnames.ActivityBranchHead:         p.BranchHead,
		stepnames.ActivityPullRequestMerged:  p.PullRequestMerged,
		stepnames.ActivityRecordStep:         p.RecordStep,
		stepnames.ActivityRecordNotRun:       p.RecordNotRun,
		stepnames.ActivityFinish:             p.Finish,
		stepnames.ActivityReconcile:          p.Reconcile,
		stepnames.ActivityRecordUsage:        p.RecordUsage,
		stepnames.ActivityReadUsage:          p.ReadUsage,
		stepnames.ActivitySuccessor:          p.Successor,
		stepnames.ActivityRequestInfo:        p.RequestInfo,
		stepnames.ActivityCloseNotReproduced: p.CloseNotReproduced,
		stepnames.ActivityTaskConfig:         p.TaskConfig,
		stepnames.ActivityEnterQueue:         p.EnterQueue,
		stepnames.ActivityAdmitResume:        p.AdmitResume,
		stepnames.ActivitySyncWithMain:       p.SyncWithMain,
		stepnames.ActivityLeaveQueue:         p.LeaveQueue,
		stepnames.ActivityWithdrawApproval:   p.WithdrawApproval,
		stepnames.ActivityProviderWait:       p.ProviderWait,
		stepnames.ActivityAlertPreCheck:      p.AlertPreCheck,
		stepnames.ActivityFunding:            p.Funding,
		stepnames.ActivitySessionAnswered:    p.SessionAnswered,
		stepnames.ActivityCapResume:          p.CapResume,
		stepnames.ActivityLimitResume:        p.LimitResume,
		stepnames.ActivityParkForTool:        p.ParkForTool,
		stepnames.ActivityImageArrived:       p.ImageArrived,
		stepnames.ActivityLeaveImagePark:     p.LeaveImagePark,
	}
}

// pinFiles are the files an update card's session may not change: the pins
// of factory/update.yaml at main of repo, whose lines hold the versions the
// card's branch moves. A main with no such file has none.
func pinFiles(ctx context.Context, forgejo *forge.Forgejo, repo kernel.Repo) ([]string, error) {
	raw, err := forgejo.FileAt(ctx, repo.Owner, repo.Name, kernel.MainBranch, policy.UpdatePath)
	if errors.Is(err, kernel.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	f, _ := policy.ParseUpdateFile(raw)
	return f.Pins, nil
}

// capWaitOf is the wait on a cap the task's last ask holds (askAnchorsOf,
// newest last): the words of the ask's case, a stop that waits on a cap
// which resumes on its own (capWaitStop), the turn of the cap's period and
// the cap's decision; none when it asks otherwise.
func capWaitOf(asks []cases.AskAnchor, ofCard []cases.Case) (reason string, until time.Time, decision string) {
	if len(asks) == 0 {
		return "", time.Time{}, ""
	}
	last := asks[len(asks)-1]
	i := slices.IndexFunc(ofCard, func(c cases.Case) bool { return c.ID == last.CaseID })
	if i < 0 {
		return "", time.Time{}, ""
	}
	c := ofCard[i]
	if d := cases.FactString(c, money.FactCapResumes); d != "" {
		return cases.AskBody(c), money.CapTurn(d, last.Asked), d
	}
	return "", time.Time{}, ""
}

// ciJobsPages bounds the search for a head's jobs, newest first.
const ciJobsPages = 3

// CIJobsOf lists the finished jobs of the runs on sha, oldest first: name,
// status, queue seconds where the queue measured them and run seconds.
func CIJobsOf(ctx context.Context, f *forge.Forgejo, token, owner, repo, sha string, queue *CIQueue) ([]map[string]any, error) {
	var matched []forge.ActionTask
	for page := 1; page <= ciJobsPages; page++ {
		items, err := f.ActionTasks(ctx, token, owner, repo, page)
		if err != nil {
			return nil, err
		}
		before := len(matched)
		for _, t := range items {
			if t.HeadSHA == sha && t.Finished() {
				matched = append(matched, t)
			}
		}
		if len(items) == 0 || (before > 0 && len(matched) == before) {
			break
		}
	}
	slices.SortFunc(matched, func(a, b forge.ActionTask) int { return cmp.Compare(a.ID, b.ID) })
	jobs := make([]map[string]any, 0, len(matched))
	for _, t := range matched {
		j := map[string]any{"name": t.Name, "status": t.Status, "run_s": t.RunSeconds()}
		if s, ok := queue.Seconds(t.ID); ok {
			j["queue_s"] = s
		}
		jobs = append(jobs, j)
	}
	return jobs, nil
}

const (
	failKindFailed     = "failed"
	failKindNoTestRan  = "no test ran"
	failKindNoneNamed  = "no test named"
	failKindNoneInLog  = "no test failure in its log"
	failKindLogMissing = "log not readable"
	failKindCancelled  = "cancelled"
	failKindLogCut     = "its log is longer than 8 MiB; failures past that are not read"
	failKindLogSlow    = "its log could not be read in time"
)

const (
	// maxFailedTests bounds the entries a request carries; the rest is
	// counted in MergeSpec.FailedTestsMore.
	maxFailedTests = 50
	// maxJobLog bounds what is read of one job's log.
	maxJobLog = 8 << 20
	// maxPendingTests bounds the tests waiting for their package line.
	maxPendingTests = 1000
)

// Names are checked against the grammar of Go identifiers and package
// paths, so no free text of a log reaches a reader through them.
var (
	testNameRe    = regexp.MustCompile(`^(?:Test|Fuzz|Example)[A-Za-z0-9_]*$`)
	packagePathRe = regexp.MustCompile(`^[A-Za-z0-9._~/-]+$`)
	durationRe    = regexp.MustCompile(`^[0-9.]+(?:ns|µs|ms|s|m|h)(?:[0-9.]+(?:ns|µs|ms|s|m|h))*$`)

	failedTestLine = regexp.MustCompile(`^--- FAIL: (\S+)`)
	failedPkgLine  = regexp.MustCompile(`^FAIL\s+(\S+)(.*)$`)
	timeoutLine    = regexp.MustCompile(`^panic: test timed out after (\S+)`)
	runningLine    = regexp.MustCompile(`^\s+(\S+) \(`)
)

// failScan reads go test's log line by line: each unindented "--- FAIL:
// Name" line is a failing test, and each test of the "running tests:" block
// of go test's own timeout one the timeout killed; the next "FAIL<TAB>
// package" line puts them in their package. Subtests, indented or after a
// slash, stay under their parent.
type failScan struct {
	out     []gateresults.FailedTest
	more    int
	pending []gateresults.FailedTest
	seen    map[gateresults.FailedTest]bool
	timeout string // the duration of a timeout panic not yet closed by its package line
	running bool   // inside the "running tests:" block
}

func newFailScan() *failScan { return &failScan{seen: map[gateresults.FailedTest]bool{}} }

func (s *failScan) add(f gateresults.FailedTest) {
	if s.seen[f] {
		return
	}
	s.seen[f] = true
	if len(s.out) < maxFailedTests {
		s.out = append(s.out, f)
	} else {
		s.more++
	}
}

func (s *failScan) line(raw string) {
	line := StripLogTimestamp(strings.TrimRight(raw, "\r\n"))
	if s.running {
		if m := runningLine.FindStringSubmatch(line); m != nil {
			name, _, _ := strings.Cut(m[1], "/")
			if testNameRe.MatchString(name) {
				s.hold(gateresults.FailedTest{Test: name, Kind: "timed out after " + s.timeout})
			}
			return
		}
		s.running = false
	}
	switch {
	case timeoutLine.MatchString(line):
		if d := timeoutLine.FindStringSubmatch(line)[1]; durationRe.MatchString(d) {
			s.timeout = d
		}
	case s.timeout != "" && strings.TrimSpace(line) == "running tests:":
		s.running = true
	case failedTestLine.MatchString(line):
		if name := failedTestLine.FindStringSubmatch(line)[1]; testNameRe.MatchString(name) {
			s.hold(gateresults.FailedTest{Test: name, Kind: failKindFailed})
		}
	case failedPkgLine.MatchString(line):
		m := failedPkgLine.FindStringSubmatch(line)
		pkg := ""
		if packagePathRe.MatchString(m[1]) {
			pkg = m[1]
		}
		s.closePackage(pkg, m[2])
	}
}

// hold keeps f until its package line; past maxPendingTests it is counted.
func (s *failScan) hold(f gateresults.FailedTest) {
	if len(s.pending) >= maxPendingTests {
		s.more++
		return
	}
	s.pending = append(s.pending, f)
}

// closePackage puts the pending tests in pkg; with none pending the
// package is the entry.
func (s *failScan) closePackage(pkg, rest string) {
	for _, f := range s.pending {
		f.Package = pkg
		s.add(f)
	}
	if len(s.pending) == 0 && pkg != "" {
		kind := failKindNoneNamed
		switch {
		case s.timeout != "":
			kind = "timed out after " + s.timeout
		case strings.Contains(rest, "[build failed]"), strings.Contains(rest, "[setup failed]"):
			kind = failKindNoTestRan
		}
		s.add(gateresults.FailedTest{Package: pkg, Kind: kind})
	}
	s.pending, s.timeout, s.running = nil, "", false
}

// end closes the log: tests whose package line never came keep an empty
// package, which only a log that ends inside its package has.
func (s *failScan) end() {
	for _, f := range s.pending {
		s.add(f)
	}
	s.pending = nil
}

// failuresOf names what job j's attempt failed on, by Forgejo's steps of
// it: each test or package that the log of a failed step names failing
// (failScan), whichever step ran it, and by its name each failed step whose
// log names none. A failed step that wrote no line never ran. An error
// when Forgejo lists the steps of another attempt, when no failed step
// wrote a line, or when a log is not read whole: no failure is known then.
func failuresOf(ctx context.Context, f *forge.Forgejo, token string, repo kernel.Repo, j forge.ActionJob) (map[string]bool, error) {
	attempt, steps, err := f.ActionJobSteps(ctx, token, repo.Owner, repo.Name, j.ID)
	if err != nil {
		return nil, err
	}
	if attempt != j.Attempt {
		return nil, fmt.Errorf("forgejo lists the steps of attempt %d of job %d, not of attempt %d", attempt, j.ID, j.Attempt)
	}
	out := map[string]bool{}
	for _, s := range steps[:max(0, len(steps)-1)] {
		if s.Status != "failure" {
			continue
		}
		scan, wrote := newFailScan(), false
		if err := f.ScanActionJobLog(ctx, token, repo.Owner, repo.Name, j.ID, j.Attempt, s.Number, maxJobLog, func(l string) {
			wrote = true
			scan.line(l)
		}); err != nil {
			return nil, err
		}
		scan.end()
		if scan.more > 0 {
			return nil, fmt.Errorf("step %d of job %d names more failures than %d", s.Number, j.ID, maxFailedTests)
		}
		for _, t := range scan.out {
			if t.Test != "" {
				out["test "+t.Test+" of package "+t.Package] = true
			} else {
				out["package "+t.Package] = true
			}
		}
		if wrote && len(scan.out) == 0 {
			out["step "+s.Name] = true
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no failed step of job %d wrote a line", j.ID)
	}
	return out, nil
}

// codeLines is the lines of code as a diff counts them: a last line
// without its newline counts too.
func codeLines(code string) int {
	n := strings.Count(code, "\n")
	if code != "" && !strings.HasSuffix(code, "\n") {
		n++
	}
	return n
}

// taskFacts is the runner's text facts on one task's account, whatever task
// ID a caller names.
type taskFacts struct {
	r *flow
	t kernel.Task
}

func (f taskFacts) TextFact(ctx context.Context, _, purpose, text string) (bool, error) {
	return f.r.textFact(ctx, f.t, purpose, text)
}

// alertVerdict is the verdict a SigNoz alert's task gives it when it ends
// final for reason: real on a merge, noise on its issue closed without one,
// unjudged on every other end, the unknown merge state included.
func alertVerdict(final, reason string) string {
	switch {
	case final == "done":
		return alerts.VerdictReal
	case strings.HasPrefix(reason, alerts.ReasonIssueClosed) && !strings.HasPrefix(reason, alerts.ReasonIssueClosed+alerts.ReasonMergeUnknown):
		return alerts.VerdictNoise
	}
	return alerts.VerdictUnjudged
}

// InfoRequestRow is the ask row of the agent's request for information
// reason on card t, asked by comment at asked, with the register's face of
// its case on facts f: the row opens the agent_request_info case at the
// human (askCase). fence fences agent text, scrub masks secrets.
func InfoRequestRow(t kernel.Task, f cases.CaseFacts, reason string, words *casekinds.AskFacts, comment int64, asked time.Time, fence, scrub func(string) string) map[string]any {
	at := asked.UTC().Format(time.RFC3339)
	c := cases.Case{TaskID: t.ID, Repository: t.Repository, Kind: casekinds.CaseAgentRequestInfo, Status: cases.CaseAtHuman, Facts: map[string]any{"reason": reason, "asked_at": at}}
	if words != nil {
		c.Facts[cases.FactAsked] = *words
	}
	f.AtCase(c)
	face := FaceRow(c, t, f, "", nil, fence, scrub)
	ask, _ := face["ask"].(string)
	row := AskRow(c, t, reason, ask, comment, face, nil, nil, scrub)
	row["asked_at"] = at
	if words != nil {
		// the request's case takes its typed facts from the row (CaseFromAsk)
		row[cases.FactAsked] = *words
	}
	return row
}

// IntakeInfoRequest records an information request's comment: the issue
// author's comments newer than it answer it.
const IntakeInfoRequest = "info_request"
