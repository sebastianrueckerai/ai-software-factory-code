package console

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/intake"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/messenger"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/roll"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// The console's actions: one function each, which a button's handler and
// the project agent's tool both call, so either leaves the same checks,
// the same Forgejo calls as their decider and the same one event row.

// actor is whom an action runs as and how it came: the human's session
// (their login and their Forgejo token), the repository a chat confines
// the action to ("" for a button, which any card's own checks admit), and
// the event's via.
type actor struct {
	s          *session
	repository string
	via        string
	// level, mergeRule, chatTask and decider ride the chat's actor: the
	// autonomy state, the rule and the chat task behind its actions, and
	// who decided, the agent unconfirmed or the human (roadmap 239).
	level, mergeRule, chatTask, decider string
	// wake marks the actor of a turn the Waker started (the concept's
	// wake): the human never asked, so a closed intake refuses its own
	// filings while the human's ask still files.
	wake bool
	// birth is the kind of the wake that started the turn
	birth string
	// reads lists the turn's read tool calls: what a rung 2 answer records
	reads func() []cases.CaseRead
	// proposed is set when Act ran nothing: it left the action to the
	// human, or held it (factoryd.ActInput.Hold)
	proposed *bool
	thread   int64 // the chat thread the action came from, which its event names so the card shows the conversation behind it
	// asked are the human's own words of the chat thread a plan's filing
	// came from (turn.askedWords), which the plan keeps as its request
	asked string
	// refutations ride the answer on a case the actor gives
	refutations []answers.Refutation
	// hold is an answer tool's call that confirms no answer Act held
	// before (factoryd.ActInput.Hold); held is set when Act held it
	hold bool
	held *bool
}

// attribution is who a's commit is for: the chat or the console, the
// chat task behind it and the human.
func (a actor) attribution() forge.Attribution {
	role := "console"
	if a.via == kernel.ViaChat {
		role = "chat"
	}
	return forge.Attribution{Role: role, Task: a.chatTask, Human: a.s.user}
}

// button is the actor of the request's button.
// agent says a model reads what a's action answers: the chat's turn, whose
// tools take a task id.
func (a actor) agent() bool { return a.via == kernel.ViaChat }

// cardRef names card t in a text a's reader gets: its issue, else its
// title, and for an agent the task id after the title.
func cardRef(a actor, t kernel.Task) string {
	if a.agent() {
		return factoryd.AgentName(t)
	}
	return cases.ShownName(t)
}

func button(r *http.Request) actor { return actor{s: current(r), via: kernel.ViaButton} }

// refusal is an action's answer other than success: the status a button
// answers and the sentence the button and the chat show.
type refusal struct {
	status int
	msg    string
}

func (e *refusal) Error() string { return e.msg }

func refuse(status int, msg string) error { return &refusal{status, msg} }

// timedRefusal is a refusal whose sentence names instants: a button's
// flash shows them in the reader's zone (X-Times), the chat its words.
type timedRefusal struct {
	*refusal
	said kernel.Moments
}

func (e *timedRefusal) Unwrap() error { return e.refusal }

// refuseAgent is the refusal of what an agent alone sends, a chat tool's
// parameter that no human's form holds or a turn of an agent's: it names
// the keys the agent types.
func refuseAgent(status int, msg string) error { return &refusal{status, msg} }

// briefRefusal is the filing door's refusal of a writer's brief, a 400
// whose lines the writer corrects, or the read of a reference that
// failed; its writer's tries count it.
type briefRefusal struct{ refusal }

func (e *briefRefusal) Unwrap() error { return &e.refusal }

// stateRefusal refuses a call for a state that no field of it changes: a
// running session holds its card's title and body, the intake is closed,
// the ask answered is not live. Its refusal names no retry (keptRefusal).
type stateRefusal struct{ error }

func (e stateRefusal) Unwrap() error { return e.error }

func refuseBrief(lines []string) error {
	return &briefRefusal{refusal{http.StatusBadRequest, strings.Join(lines, " ")}}
}

// capFacts are what a card waiting on a human waits for: its sessions
// used, allowed and granted, whether it waits at its session cap, and its
// pending merge or plan request. A pending request outranks the cap: a
// card that used every session may still pass its gates.
type capFacts struct {
	attempts, sessions, extra int
	capped, merge, plan       bool
	// timeCap: the cap it waits at is its agent time's
	timeCap bool
	// rerun: its merge request is a factory pull request's on red checks,
	// which a re-run or a close decides (roadmap 264)
	rerun bool
	// returns: its merge request is an agent's on red checks, which a
	// return to the agent or a close decides
	returns bool
}

// capFactsOf reads t's facts, only for a card waiting on a human or in
// review; a failed
// read leaves its fact unknown, which wrongState reads as a question.
func (c *Console) capFactsOf(ctx context.Context, t kernel.Task) capFacts {
	if t.Status != "waiting-human" && t.Status != "in-review" {
		return capFacts{}
	}
	sessions := 0
	if v, ok := c.inForce(ctx); ok {
		sessions = v.Document.Limits.Sessions
	}
	bt, _, err := c.cfg.Tasks.BoardTask(ctx, t.ID)
	if err != nil {
		log.Printf("console: task %s's escalation: %v", t.ID, err)
	}
	all, err := c.cfg.Approvals.ApprovalRequests(ctx, "pending")
	if err != nil {
		log.Printf("console: approvals: %v", err)
	}
	return capFactsFrom(t, sessions, bt.AskKind, all)
}

// capFactsFrom are t's facts from the policy's sessions (its own cap where
// it has one), the kind of its live ask's case and the pending approval
// requests; a card neither waiting on a human nor in review has none, and
// only one waiting on a human is capped.
func capFactsFrom(t kernel.Task, sessions int, askKind casekinds.CaseKind, pending []kernel.ApprovalRequest) capFacts {
	if t.Status != "waiting-human" && t.Status != "in-review" {
		return capFacts{}
	}
	f := capFacts{attempts: t.Usage.Attempts, sessions: factoryd.SessionCap(t, sessions), extra: t.Usage.SessionsAdded()}
	for _, q := range pending {
		f.merge = f.merge || q.TaskID == t.ID && q.Kind == kernel.ApprovalMerge
		f.plan = f.plan || q.TaskID == t.ID && q.Kind == kernel.ApprovalPlan
		var spec factoryd.MergeSpec
		if q.TaskID == t.ID && q.Kind == kernel.ApprovalMerge && json.Unmarshal(q.Spec, &spec) == nil {
			f.rerun = spec.Factory && spec.RedChecks
			f.returns = !spec.Factory && spec.RedChecks
		}
	}
	waits := t.Status == "waiting-human" && !f.merge && !f.plan
	cap := factoryd.AskCap(askKind)
	f.timeCap = waits && cap == factoryd.CapTime
	f.capped = waits && (cap != "" || f.timeCap || f.sessions > 0 && f.attempts >= f.sessions+f.extra)
	return f
}

// wrongState refuses t, which needs another state, with 409: its state and
// the action that fits it, so a wrong call corrects itself.
func wrongState(t kernel.Task, f capFacts, needs string) error {
	state := cardfaces.StatusMeaning(t.Status)
	if t.Status == "in-review" && f.merge {
		state = "waits at its approval gate, where " + cardfaces.GateMeaning(gateresults.GateApproval)
	}
	return refuse(http.StatusConflict, fmt.Sprintf("Card #%d %s, not %s: %s.", t.IssueNumber, state, needs, fitting(t, f)))
}

// factoryRedFits is what decides a factory pull request's merge request on
// red checks (roadmap 264).
const factoryRedFits = "`rerun_checks` runs its red checks again, or `deny_merge` closes it with your words"

// agentRedFits is what decides an agent pull request's merge request on
// red checks.
const agentRedFits = "`deny_merge` with `request_changes` returns it to the agent, or `deny_merge` with `reject` closes it"

// fitting is the action that fits t's state.
func fitting(t kernel.Task, f capFacts) string {
	switch t.Status {
	case "waiting-human":
		switch {
		case t.IssueNumber == 0:
			return "close ends it (close)"
		case t.Kind == "human":
			return "one of its choices answers it (answer). Close ends it"
		case f.capped:
			return "more room answers it (`give_room`), as does an answer with the findings (answer). Close ends it"
		case f.rerun:
			return factoryRedFits
		case f.returns:
			return agentRedFits
		case f.merge:
			return "`approve_merge` or `deny_merge` decides its merge request"
		case f.plan:
			return "answer its open questions (answer). Answers that take the recommended choices file its cards; any other answer, or a change request (`request_changes`), sends it back to the planner"
		}
		return "answer it (answer)"
	case "waiting-poster":
		return "the poster must answer on the issue"
	case "running":
		return "send it a message, which reaches its session, and its pull request comes when the session ends"
	case "queued", "waiting-deps":
		if t.Held() {
			return "it is on hold until a human releases it with `release_hold`"
		}
		return "nothing to do until it starts"
	case "waiting-image":
		return "nothing to do until its image is pinned and it restarts. Close ends it"
	case "in-review":
		if f.rerun {
			return factoryRedFits
		}
		if f.returns {
			return agentRedFits
		}
		if f.merge {
			return "`approve_merge` or `deny_merge` decides its merge request"
		}
		return "its gates run, and there is nothing to do until they end"
	case "failed":
		return "close ends it (close)"
	case "done", "closed":
		if t.Track == policy.TrackPlan && t.Status == "done" {
			return "`close` with a note ends a plan that still holds production, and a new card continues the work"
		}
		return "a new card continues the work"
	}
	return "wait a moment"
}

// forgejoRefusal is a Forgejo call of the action that failed: what the
// action asked Forgejo for, and say — a %s holding the error's words —
// the site's own refusal sentence, empty for the generic one.
type forgejoRefusal struct {
	what string
	err  error
	say  string
}

func (e *forgejoRefusal) Error() string { return "Forgejo refused to " + e.what + ": " + e.err.Error() }

func (e *forgejoRefusal) Unwrap() error { return e.err }

// fail answers a button whose action failed with err, a refusal as a
// human reads it (factoryd.ForHuman).
func (c *Console) fail(w http.ResponseWriter, r *http.Request, err error) {
	var no *refusal
	var fj *forgejoRefusal
	var said *timedRefusal
	if errors.As(err, &said) {
		if b, err := json.Marshal(screenTimes(said.said)); err == nil {
			w.Header().Set("X-Times", string(b))
		}
	}
	switch {
	case errors.As(err, &fj):
		c.forgejoFailed(w, r, fj.what, fj.err)
	case errors.As(err, &no) && no.status == http.StatusNotFound:
		http.NotFound(w, r)
	case errors.As(err, &no):
		http.Error(w, messenger.ForHuman(no.msg), no.status)
	default:
		log.Printf("console: %s: %v", current(r).user, err)
		http.Error(w, "The action failed: "+errText(err)+". Try again in a moment.", http.StatusInternalServerError)
	}
}

// threadKinds are the events that leave a chat action's thread on its
// card: a thread that files or steers a card (roadmap 239's card link).
var threadKinds = []string{kernel.EventCardFiled, kernel.EventCardSteered}

// record writes what a just did as one event row, who acted the actor,
// even once they left: the action took effect. A chat actor's row names
// the autonomy state, the decider and the chat task behind it (roadmap
// 239's recording), and a filing's or a steer's thread (its card link).
// The project agent's act names the human whose thread its turn ran on
// as turn_of, a wake's included.
func (c *Console) record(ctx context.Context, a actor, repository, taskID string, issue int64, kind string, detail map[string]any) {
	c.event(metrics.Detached(ctx), c.eventOf(a, repository, taskID, issue, kind, detail))
}

// eventOf is the row record writes for a's action.
func (c *Console) eventOf(a actor, repository, taskID string, issue int64, kind string, detail map[string]any) kernel.Event {
	if a.level != "" {
		if detail == nil {
			detail = map[string]any{}
		}
		detail["autonomy"] = a.level
		if a.mergeRule != "" {
			detail["merge_rule"] = a.mergeRule
		}
		if a.decider != "" {
			detail["decider"] = a.decider
		}
		if a.chatTask != "" {
			detail["chat_task"] = a.chatTask
		}
	}
	if a.thread > 0 && slices.Contains(threadKinds, kind) {
		if detail == nil {
			detail = map[string]any{}
		}
		detail["thread"] = a.thread
	}
	if a.approver() != a.s.user {
		if detail == nil {
			detail = map[string]any{}
		}
		detail[kernel.TurnOf] = a.s.user
	}
	return kernel.Event{Repository: repository, TaskID: taskID, IssueNumber: issue, Kind: kind,
		Actor: a.approver(), Via: a.via, Detail: detail}
}

// cardIn is card id for a, id a task id or a console link's
// <project>/<number> (factoryd.CardLink): 400 when the call names no card,
// which an agent's call alone sends, 404 when there is none, when it is a
// chat task, or when a's chat is another project's.
func (c *Console) cardIn(ctx context.Context, a actor, id string) (kernel.Task, error) {
	if strings.TrimSpace(id) == "" {
		return kernel.Task{}, refuseAgent(http.StatusBadRequest, "The call names no card. Pass the card's id or number as `task_id`.")
	}
	var t kernel.Task
	var ok bool
	var err error
	if name, number, numbered := strings.Cut(id, "/"); !numbered {
		t, ok, err = c.cfg.Tasks.Task(ctx, id)
	} else if n, nerr := strconv.ParseInt(number, 10, 64); nerr == nil && n > 0 {
		var p kernel.Project
		if p, ok, err = c.projectOf(ctx, name); ok {
			t, ok, err = c.cfg.Tasks.TaskByIssue(ctx, p.Repository, n)
		}
	}
	switch {
	case err != nil:
		log.Printf("console: task %s: %v", id, err)
		return t, refuse(http.StatusInternalServerError, "cannot read the task")
	case !ok || t.Kind == kernel.KindChat || a.repository != "" && t.Repository != a.repository:
		return t, refuse(http.StatusNotFound, "There is no card "+id+" in this project.")
	}
	return t, nil
}

// writes refuses a unless they write repository, whose subject the
// refusal names.
func (c *Console) writes(ctx context.Context, a actor, repository, subject string) error {
	ok, err := c.writesRepo(ctx, a.s.user, repository)
	switch {
	case err != nil:
		log.Printf("console: may %s write %s: %v", a.s.user, repository, err)
		return refuse(http.StatusServiceUnavailable, "cannot check the project's writers")
	case !ok:
		return refuse(http.StatusForbidden, "you write no project of "+subject)
	}
	return nil
}

// approves refuses an approver's action, what, on repository's project to
// anyone but its approvers.
func (c *Console) approves(ctx context.Context, a actor, repository, what string) error {
	if c.isApprover(ctx, a.s.user, repository) {
		return nil
	}
	log.Printf("console: %s is no approver of %s: %s refused", a.who(), repository, what)
	return refuse(http.StatusForbidden, fmt.Sprintf("Only the approvers of project %s may %s.", c.projectName(ctx, repository), what))
}

// approvesMerge refuses a's approval of the merge of pull request number,
// of risk class on repository's project, to anyone mergeApprover refuses:
// a class that names its approvers is named with them.
func (c *Console) approvesMerge(ctx context.Context, a actor, repository, class string, number int64) error {
	if c.mergeApprover(ctx, a.s.user, repository, class) {
		return nil
	}
	v, _ := c.inForce(ctx)
	only := v.Document.Risk.ApproversOf(class)
	if len(only) == 0 {
		return c.approves(ctx, a, repository, fmt.Sprintf("approve the merge of pull request #%d", number))
	}
	log.Printf("console: %s is no approver of risk class %s: the merge of %s#%d refused", a.who(), class, repository, number)
	return refuse(http.StatusForbidden, fmt.Sprintf("Pull request #%d is risk class %s, and only %s may approve its merge. Leave the card waiting for them.",
		number, class, textutil.AndList(only)))
}

// pullClass is the risk class the policy in force gives pull request
// number of repo by the files it changes, read through a's token, as the
// policy gate classifies them; "" with no read when no class names
// approvers.
func (c *Console) pullClass(ctx context.Context, a actor, repo kernel.Repo, number int64) (string, error) {
	v, _ := c.inForce(ctx)
	if !slices.ContainsFunc(v.Document.Risk.Classes, func(k policy.RiskClass) bool { return len(k.Approvers) > 0 }) {
		return "", nil
	}
	files, err := forge.GetPages[forge.PRFile](ctx, c.userCall(a.s),
		fmt.Sprintf("/api/v1/repos/%s/%s/pulls/%d/files?", url.PathEscape(repo.Owner), url.PathEscape(repo.Name), number))
	if err != nil {
		return "", err
	}
	var paths []string
	for _, f := range files {
		paths = append(paths, f.Filename)
		if f.PreviousFilename != "" {
			paths = append(paths, f.PreviousFilename)
		}
	}
	return v.Document.Risk.Classify(paths).Class.Name, nil
}

// projectName is the name of the project of repository, the repository's
// own when none is read.
func (c *Console) projectName(ctx context.Context, repository string) string {
	if p, ok, err := c.projectAt(ctx, repository); err == nil && ok {
		return p.Name
	}
	return repository
}

// processOfCard is the name of the process card t follows: its project's
// current one, as intake reads it.
func (c *Console) processOfCard(ctx context.Context, t kernel.Task) (string, error) {
	ps, err := c.coderProjects(ctx)
	if err != nil {
		log.Printf("console: projects: %v", err)
		return "", refuse(http.StatusInternalServerError, "cannot read the projects")
	}
	for _, p := range ps {
		if p.Repository == t.Repository {
			return p.Process, nil
		}
	}
	return "", nil
}

// issuePath is the API path of t's issue, with suffix.
func issuePath(t kernel.Task, suffix string) (string, error) {
	repo, err := kernel.SplitRepo(t.Repository)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("/api/v1/repos/%s/%s/issues/%d%s", url.PathEscape(repo.Owner), url.PathEscape(repo.Name), t.IssueNumber, suffix), nil
}

// trackLabels are the issue labels that file a card on each track
// (intake.IssueTrack), human a person's card.
var trackLabels = map[string]string{policy.TrackDirect: factoryd.LabelAgent, policy.TrackPlan: factoryd.LabelPlan,
	factoryd.LabelHuman: factoryd.LabelHuman}

// roadmapRefusal is the refusal of a filing for roadmap item that holder
// holds, naming its state and the way forward by it. A holder that is
// built (done or merged) is no card to refile.
func roadmapRefusal(holder kernel.Task, item int) string {
	head := fmt.Sprintf("Card %s (#%d, %s) already builds roadmap item %d.", holder.ID, holder.IssueNumber, holder.Status, item)
	switch factoryd.RoadmapHold(holder.Status) {
	case "open":
		return head + fmt.Sprintf(" Wait for it to end, or close it and file again with `refile_of` %d.", holder.IssueNumber)
	case "ended":
		return strings.Replace(head, "already builds", "still holds", 1) + fmt.Sprintf(" File again with `refile_of` %d.", holder.IssueNumber)
	}
	return strings.Replace(head, "builds", "built", 1) + " Cite a new roadmap item, or file without `roadmap_item` and `refile_of`."
}

// doFileCard files an issue on project's repository as its decider
// (posterOf): the human's own session when the human decided,
// factory-chat's when the agent did. The issue carries track's label
// (agent for direct, plan, human for a person's card) and priority when
// given, reason the one line why the card takes the track, which its
// card_filed row records; its body ends, after a blank line, with the
// card block the intake reads (factoryd.CardText): the call's rung and
// its reason, image (one the project pins), carry (the pull request whose
// head the card's clone supplies as its pull branch), roadmap_item (the
// docs/roadmap.md item the card builds) and refile_of (the issue of the
// closed or failed card that held the item and which this card replaces); the
// webhook or the heal pass makes it a task. A filing that names a roadmap
// item is the roadmap pull: one card per item, held by any card that cites
// it, open or done, unless a closed or failed card's issue is named as
// refiled, so an item another card holds is refused, naming it, before
// any issue is posted. Brief b, the title, why line, summary and body,
// passes the filing door on its writer's try first: the chat's text is
// checked as work, or as an ask on track human, a human's as the human's
// own issue; a brief that files on its last try anyway is marked
// unchecked in the card_filed row, which the intake reads. The issue
// mirrors the brief (factoryd.IssueText). It answers the repository
// and the issue's number. When factory-chat posts the issue, the
// card_filed row that names the human is written before the answer: an
// unrecorded filing closes its issue and refuses.
func (c *Console) doFileCard(ctx context.Context, a actor, project string, b brief.Text, try int, track, reason, priority, rung, rungReason, image string, carry int64, roadmapItem int, refileOf int64) (kernel.Repo, int64, error) {
	p, b, detail, err := c.fileCheck(ctx, a, project, b, try, track, reason, priority, rung, rungReason, image, carry, roadmapItem, refileOf)
	if err != nil {
		return kernel.Repo{}, 0, err
	}
	if a, err = c.posterOf(ctx, a, p.Repository); err != nil {
		return kernel.Repo{}, 0, err
	}
	repo := p.Repo()
	labels, err := c.labels(ctx, a.s, repo)
	if err != nil {
		return repo, 0, &forgejoRefusal{what: "read the labels", err: err}
	}
	var ids []int64
	for _, name := range []string{trackLabels[track], priority} {
		if name == "" {
			continue
		}
		id, ok := labels[name]
		if !ok {
			return repo, 0, refuse(http.StatusConflict, "label "+name+" does not exist on "+repo.String())
		}
		ids = append(ids, id)
	}
	var issue struct {
		Number int64 `json:"number"`
	}
	path := fmt.Sprintf("/api/v1/repos/%s/%s/issues", url.PathEscape(repo.Owner), url.PathEscape(repo.Name))
	if err := c.as(ctx, a.s, http.MethodPost, path, map[string]any{"title": b.Title, "body": brief.IssueText(b), "labels": ids},
		http.StatusCreated, &issue); err != nil {
		return repo, 0, &forgejoRefusal{what: "file the issue", err: err}
	}
	log.Printf("console: %s filed %s#%d (%s) via %s", a.who(), repo, issue.Number, track, a.via)
	e := c.eventOf(a, repo.String(), "", issue.Number, kernel.EventCardFiled, detail)
	if !a.s.fixed {
		c.event(metrics.Detached(ctx), e)
		c.markChatFiled(ctx, a, repo, issue.Number, b.Why)
		return repo, issue.Number, nil
	}
	// the chat bot posted the issue: the intake takes the card's author from
	// this row (intake.Intake.Filings), so without it the issue is no card
	if _, err := c.cfg.Events.Record(metrics.Detached(ctx), e); err != nil {
		log.Printf("console: the filing of %s#%d by %s not recorded, the issue is closed: %v", repo, issue.Number, a.who(), err)
		filed := kernel.Task{Repository: repo.String(), IssueNumber: issue.Number}
		if err := c.comment(ctx, a, filed, "factoryd could not record this filing, so it is no card: the project agent closed it.", nil); err != nil {
			log.Printf("console: comment the unrecorded filing %s#%d: %v", repo, issue.Number, err)
		}
		if err := c.editIssue(ctx, a, filed, map[string]string{"state": "closed"}, nil); err != nil {
			log.Printf("console: close the unrecorded filing %s#%d: %v", repo, issue.Number, err)
		}
		return repo, 0, refuse(http.StatusInternalServerError, fmt.Sprintf(
			"The factory could not record the filing of %s#%d, so it is no card. The issue is closed. File the card again.", repo, issue.Number))
	}
	c.markChatFiled(ctx, a, repo, issue.Number, b.Why)
	return repo, issue.Number, nil
}

// fileCheck is all doFileCard checks before it acts: the fields, the
// project, the image, the pull request it carries open, the brief on its
// writer's try, the roadmap item and the chat's admission with its ready
// check. It answers the project, the brief as the issue files it, its
// body ending in the field lines, and the card_filed row's detail.
// new_card's check runs it, so a proposal or an ask's choice that would
// file no card is refused before the press.
func (c *Console) fileCheck(ctx context.Context, a actor, project string, b brief.Text, try int, track, reason, priority, rung, rungReason, image string, carry int64, roadmapItem int, refileOf int64) (kernel.Project, brief.Text, map[string]any, error) {
	b.Title, b.Why, b.Summary = strings.TrimSpace(b.Title), strings.TrimSpace(b.Why), strings.TrimSpace(b.Summary)
	title, body := b.Title, b.Body
	switch {
	case title == "" || utf8.RuneCountInString(title) > 255:
		return kernel.Project{}, brief.Text{}, nil, refuse(http.StatusBadRequest, "Write a title of 1 to 255 characters.")
	case len(body) > 64<<10:
		return kernel.Project{}, brief.Text{}, nil, refuse(http.StatusBadRequest, "the description is longer than 64 KiB")
	case trackLabels[track] == "":
		return kernel.Project{}, brief.Text{}, nil, refuse(http.StatusBadRequest, "track must be direct, plan or human")
	case priority != "" && !slices.Contains(priorities, priority):
		return kernel.Project{}, brief.Text{}, nil, refuse(http.StatusBadRequest, "unknown priority")
	}
	ps, err := c.cfg.Projects.Projects(ctx)
	if err != nil {
		log.Printf("console: projects: %v", err)
		return kernel.Project{}, brief.Text{}, nil, refuse(http.StatusInternalServerError, "cannot read the projects")
	}
	i := slices.IndexFunc(ps, func(p kernel.Project) bool { return p.Name == project && p.Active() })
	switch {
	case i < 0 || a.repository != "" && ps[i].Repository != a.repository:
		return kernel.Project{}, brief.Text{}, nil, refuse(http.StatusBadRequest, "choose a project agents work on")
	case !ps[i].Coder():
		return kernel.Project{}, brief.Text{}, nil, refuse(http.StatusBadRequest, fmt.Sprintf("Project %s runs no agents, so no card is filed on it here. "+
			"A human opens an issue on %s instead, and the issue goes to the human lane.", ps[i].Name, ps[i].Repository))
	}
	if image == "default" {
		image = ""
	}
	card := alerts.CardFields{Rung: rung, RungReason: strings.TrimSpace(rungReason), Image: image, CarryPR: carry, RoadmapItem: roadmapItem, RefileOf: refileOf}
	if err := card.Validate(ps[i].Images); err != nil {
		return kernel.Project{}, brief.Text{}, nil, refuseAgent(http.StatusBadRequest, err.Error())
	}
	if _, rest, err := alerts.ParseCard(body); err != nil || strings.TrimSpace(rest) != strings.TrimSpace(body) {
		msg := "The brief text carries a card block, and the call's own fields set the card's. Delete the block from the text."
		if err != nil {
			msg = err.Error() + " Delete the block from the text: the call's own fields set the card's."
		}
		return kernel.Project{}, brief.Text{}, nil, refuseAgent(http.StatusBadRequest, msg)
	}
	if _, ok := ps[i].Tracks.Track(track); !ok && track != factoryd.LabelHuman {
		return kernel.Project{}, brief.Text{}, nil, refuse(http.StatusBadRequest, fmt.Sprintf("Project %s follows process %s, which has no plan track: file the card on track direct.", ps[i].Name, ps[i].Process))
	}
	if carry > 0 {
		repo, err := kernel.SplitRepo(ps[i].Repository)
		if err != nil {
			return kernel.Project{}, brief.Text{}, nil, err
		}
		if err := c.carryCheck(ctx, a.s, repo, carry); err != nil {
			return kernel.Project{}, brief.Text{}, nil, err
		}
	}
	unchecked, err := c.cardBrief(ctx, a, ps[i].Repository, b, track, try)
	if err != nil {
		return kernel.Project{}, brief.Text{}, nil, err
	}
	detail := map[string]any{"track": track, "title": title}
	if unchecked {
		detail["brief_unchecked"] = true
	}
	if reason = strings.TrimSpace(reason); reason != "" {
		detail["reason"] = reason
	}
	if a.asked != "" && track == policy.TrackPlan {
		detail["asked"] = a.asked
	}
	for k, v := range map[string]any{"rung": rung, "image": image, "carry": carry, "roadmap_item": roadmapItem, "refile_of": refileOf} {
		if !reflect.ValueOf(v).IsZero() {
			detail[k] = v
		}
	}
	body = alerts.CardText(body, card)
	if roadmapItem > 0 {
		holder, held, err := c.cfg.Tasks.RoadmapHolder(ctx, ps[i].Repository, roadmapItem, refileOf)
		if err != nil {
			log.Printf("console: the roadmap items of %s: %v", ps[i].Name, err)
			return kernel.Project{}, brief.Text{}, nil, refuse(http.StatusInternalServerError, "The roadmap items of "+ps[i].Name+" could not be read. Try again.")
		}
		if held {
			return kernel.Project{}, brief.Text{}, nil, refuseAgent(http.StatusConflict, roadmapRefusal(holder, roadmapItem))
		}
	}
	var check func(policy.Tree) string
	if track != factoryd.LabelHuman {
		check = func(tree policy.Tree) string {
			return factoryd.FileRefusal(ctx, c.cfg.Tasks, tree, ps[i].Repository, title, title, body)
		}
	}
	if err := c.chatFiling(ctx, a, ps[i], roadmapItem, check); err != nil {
		return kernel.Project{}, brief.Text{}, nil, err
	}
	b.Body = body
	return ps[i], b, detail, nil
}

// markChatFiled marks the card of a chat filing's issue as the project
// agent's, as its card_filed row says, with why, the why line its issue
// mirrors: the intake may have made the card before the row, from the
// issue a human's confirm posted.
func (c *Console) markChatFiled(ctx context.Context, a actor, repo kernel.Repo, issue int64, why string) {
	if a.via != kernel.ViaChat {
		return
	}
	if err := c.cfg.Tasks.MarkChatFiled(metrics.Detached(ctx), repo.String(), issue, strings.Join(strings.Fields(why), " ")); err != nil {
		log.Printf("console: mark the chat filing %s#%d: %v", repo, issue, err)
	}
}

// cardBrief passes brief b of a card a files on repository, on track,
// through the filing door on its writer's try: the chat's text is checked
// as work, or as an ask on track human, a human's as the human's own
// issue. It answers whether the brief files unchecked (brief.Admit), or
// the refusal its writer's tries count, a read that failed included.
func (c *Console) cardBrief(ctx context.Context, a actor, repository string, b brief.Text, track string, try int) (bool, error) {
	job := brief.HumanIssue
	switch {
	case a.via == kernel.ViaChat && track == factoryd.LabelHuman:
		job = brief.Ask
	case a.via == kernel.ViaChat:
		job = brief.Work
	}
	unchecked, refused, err := brief.Admit(b, job, &cardRefs{ctx: ctx, c: c, a: a, t: kernel.Task{Repository: repository}}, try)
	switch {
	case err != nil:
		read := &refusal{http.StatusBadGateway, err.Error()}
		errors.As(err, &read)
		return false, &briefRefusal{*read}
	case refused != nil:
		return false, refuseBrief(refused)
	}
	return unchecked, nil
}

// chatFiling admits a chat filing by a of a card on project p: a closed
// intake stops exactly the roadmap pull (2026-11-01), so it refuses a
// filing that carries a roadmap item while every other filing — the
// human's ask, a need, a wake's reactive card — still files and starts;
// then check, the ready check's line under the policy in force (""
// passes), judges it, nil for a human card, which meets none. The human's
// buttons and the webhook intake file as they always did.
func (c *Console) chatFiling(ctx context.Context, a actor, p kernel.Project, roadmapItem int, check func(policy.Tree) string) error {
	if a.via != kernel.ViaChat {
		return nil
	}
	if roadmapItem > 0 {
		closed, err := c.cfg.Chat.ChatIntakeClosed(ctx, p.Repository)
		if err != nil {
			log.Printf("console: the intake of %s: %v", p.Name, err)
			return refuse(http.StatusServiceUnavailable, "The intake of "+p.Name+" could not be read. Try again.")
		}
		if closed {
			return stateRefusal{refuse(http.StatusForbidden, "The intake of "+p.Name+" is closed: the roadmap is not pulled. Tell the human what needs filing. An ask or a need still files.")}
		}
	}
	if v, ok := c.inForce(ctx); ok && check != nil {
		if line := check(v.Tree); line != "" {
			return refuse(http.StatusConflict, "The ready check refuses the filing: "+line)
		}
	}
	return nil
}

// doRetry files failed card id again (factoryd's RetryCard): the
// replacement is queued on the direct track and starts once a work slot is
// free. Every card that waits on id at the human, its dependency_failed
// case open, has the retry answer that case through Act: the first files
// the replacement, the next name it, and each card goes back to its wait.
// card_retried is the filing answer's, written as it lands.
func (c *Console) doRetry(ctx context.Context, a actor, id string) (string, error) {
	t, err := c.cardIn(ctx, a, id)
	if err != nil {
		return "", err
	}
	if err := retryCheck(t, a); err != nil {
		return "", err
	}
	waiting, err := c.waitsOnRetry(ctx, t)
	if err != nil {
		return "", err
	}
	if len(waiting) > 0 {
		retry := cases.Resolution{Action: cases.ActRetry, Args: map[string]any{"task_id": t.ID}}
		var said []string
		for _, w := range waiting {
			out, err := c.actOn(ctx, a, w.card, w.caseID, retry, nil)
			if issue, ok := filedReplacement(out.Did); ok { // the filing stands even when the answer failed after it
				c.record(ctx, a, t.Repository, t.ID, t.IssueNumber, kernel.EventCardRetried, map[string]any{"replacement": issue})
			}
			var no *refusal
			switch {
			case err != nil && len(said) > 0 && errors.As(err, &no):
				return "", refuse(no.status, strings.Join(said, " ")+" The next answer stopped: "+no.msg)
			case err != nil:
				return "", err
			}
			said = append(said, out.Text)
		}
		return strings.Join(said, " "), nil
	}
	issue, err := c.cfg.RetryCard(ctx, t.ID, a.approver())
	var no factoryd.ErrNoRetry
	switch {
	case errors.As(err, &no):
		return "", refuse(http.StatusConflict, no.Error())
	case err != nil:
		log.Printf("console: %s retries %s: %v", a.who(), t.ID, err)
		return "", refuse(http.StatusInternalServerError, "The card could not be retried: "+errText(err)+". Press Retry again, or replan the card when it keeps failing.")
	}
	log.Printf("console: %s retried %s (%s#%d) as #%d via %s", a.who(), t.ID, t.Repository, t.IssueNumber, issue, a.via)
	if t.Track == policy.TrackPlan {
		c.record(ctx, a, t.Repository, t.ID, t.IssueNumber, kernel.EventCardRetried, map[string]any{})
		return fmt.Sprintf("Plan #%d starts its last step again once a work slot is free.", t.IssueNumber), nil
	}
	c.record(ctx, a, t.Repository, t.ID, t.IssueNumber, kernel.EventCardRetried, map[string]any{"replacement": issue})
	return fmt.Sprintf("Retried #%d as #%d; it starts once a work slot is free.", t.IssueNumber, issue), nil
}

// buttonNames is what a human reads on the button of a tool of the chat.
var buttonNames = map[string]string{"request_changes": cases.LabelOf(cases.AnswerRevisePlan), "replan": cases.LabelOf(cases.ActReplan)}

// retryCheck is the check of a retry of card t its row decides
// (factoryd.RetryRefusal); the retry itself reads the rest under its lock.
func retryCheck(t kernel.Task, a actor) error {
	var no factoryd.ErrNoRetry
	name := factoryd.ToolRef
	if !a.agent() {
		name = func(tool string) string { return "“" + buttonNames[tool] + "”" }
	}
	if err := factoryd.RetryRefusal(t, name); errors.As(err, &no) {
		return refuse(http.StatusConflict, no.Error())
	}
	return nil
}

// partialPress is the answer, on every entry, to a press that cleared the
// hold and failed part of what follows: what failed, and what comes of it.
func partialPress(part *factoryd.PartialPressError) error {
	return refuse(http.StatusInternalServerError, "The hold cleared, but part of the press failed: "+errText(part.Err)+
		". A frozen card it did not wake starts at its reset, and a freeze card it did not close closes five minutes after its class resumed.")
}

// filedReplacement is the issue of the replacement a retry among did
// filed; false when it filed none, as when it named one a retry filed
// before.
func filedReplacement(did []cases.CaseAction) (int64, bool) {
	for _, d := range did {
		if issue, ok := d.Args["replacement"].(int64); ok && d.Action == cases.ActRetry {
			return issue, true
		}
	}
	return 0, false
}

// waitingCase is a card that waits on another at the human and its live
// case about it.
type waitingCase struct {
	card   kernel.Task
	caseID int64
}

// waitsOnRetry are the cards that wait on failed card t at the human, each
// with its live dependency_failed case about t: a failed plan's own case
// about itself among them.
func (c *Console) waitsOnRetry(ctx context.Context, t kernel.Task) ([]waitingCase, error) {
	dependents, err := c.cfg.Tasks.Dependents(ctx, t.ID)
	if err != nil {
		log.Printf("console: the dependents of %s: %v", t.ID, err)
		return nil, refuse(http.StatusInternalServerError, "The cards that wait on this one could not be read, so nothing was retried. Try again.")
	}
	if t.Track == policy.TrackPlan {
		dependents = append([]plans.Dependency{{TaskID: t.ID}}, dependents...)
	}
	var out []waitingCase
	for _, d := range dependents {
		open, err := c.cfg.OpenCasesOf(ctx, d.TaskID)
		if err != nil {
			log.Printf("console: the cases of %s: %v", d.TaskID, err)
			return nil, refuse(http.StatusInternalServerError, "The asks of the cards that wait on this one could not be read, so nothing was retried. Try again.")
		}
		i := slices.IndexFunc(open, func(k cases.Case) bool { return k.Kind == casekinds.CaseDependencyFailed && k.StateKey == t.ID })
		if i < 0 {
			continue
		}
		w, ok, err := c.cfg.Tasks.Task(ctx, d.TaskID)
		if err != nil || !ok {
			log.Printf("console: card %s, which waits on %s: %v", d.TaskID, t.ID, err)
			return nil, refuse(http.StatusInternalServerError, "The card that waits on this one could not be read, so nothing was retried. Try again.")
		}
		out = append(out, waitingCase{w, open[i].ID})
	}
	return out, nil
}

// tailContext is the context of the work after a hand-over: the client
// cannot cancel it, a minute bounds it.
func tailContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(metrics.Detached(ctx), time.Minute)
}

// goWork hands the work of human card t, which waits on a person, to the
// factory as to says (factoryd's Go): the card's own words become an agent card and
// the card closes on the note, so its wait ends at once. It answers the
// note's comment.
func (c *Console) goWork(ctx context.Context, a actor, t kernel.Task, to factoryd.Handover) (string, int64, error) {
	issue, err := c.cfg.GoCard(ctx, t.ID, a.approver(), to)
	var no factoryd.ErrNoGo
	switch {
	case errors.As(err, &no):
		why := no.Error()
		if a.agent() {
			why = factoryd.ForAgent(why, t)
		}
		return "", 0, refuse(http.StatusConflict, why)
	case err != nil:
		log.Printf("console: %s hands %s to the factory: %v", a.who(), t.ID, err)
		return "", 0, refuse(http.StatusInternalServerError, "The card could not be handed to the factory: "+errText(err)+". Try again in a moment.")
	}
	_, posted, err := c.closeHumanCard(ctx, a, t, fmt.Sprintf("The factory runs it as %s.", issue))
	if err != nil {
		return "", 0, err
	}
	log.Printf("console: %s hands %s (%s#%d) to the factory as %s via %s", a.who(), t.ID, t.Repository, t.IssueNumber, issue, a.via)
	return fmt.Sprintf("The factory runs it as %s; card %s closes.", issue, cardRef(a, t)), posted, nil
}

// planIn is plan task id for a; 409 when it is no plan.
func (c *Console) planIn(ctx context.Context, a actor, id string) (kernel.Task, error) {
	t, err := c.cardIn(ctx, a, id)
	if err == nil && (t.Track != policy.TrackPlan || t.IssueNumber == 0) {
		err = wrongState(t, c.capFactsOf(ctx, t), "a plan card")
	}
	return t, err
}

// maxPlanAnswer bounds an answer to a plan's question. It holds the few
// paragraphs the project agent writes with a confirmation: a writer that
// cannot count its characters cannot cut to a tight bound.
const maxPlanAnswer = 4000

// maxCriterionReason bounds a human's reason beside a criterion's verdict.
const maxCriterionReason = 2000

// holdoutsWait is the refusal a confirmation meets while the revision's
// extra promises are open: how many wait to be kept or dropped, or the plan
// by name when the count cannot be read, and the act that settles them: a
// human's Keep it or Drop it on their pages; for the agent where it may
// keep or drop them, each with its facts (factoryd.HoldoutOffer).
func (c *Console) holdoutsWait(ctx context.Context, a actor, t kernel.Task, revision int) error {
	proofs, err := c.cfg.Tasks.PlanProofs(ctx, t.ID)
	open := factoryd.OpenHoldouts(proofs, revision)
	if a.decider == "agent" && plans.HoldoutRefusal(a.rung(), a.level, a.caseWake()) == "" {
		if err != nil {
			return refuseAgent(http.StatusConflict, fmt.Sprintf("The extra promises of plan #%d wait to be kept or dropped before the confirmation, and they could not be read: %s. Read the plan again in a moment.", t.IssueNumber, errText(err)))
		}
		return refuseAgent(http.StatusConflict, fmt.Sprintf("Plan #%d is not confirmed: ", t.IssueNumber)+factoryd.HoldoutOffer(revision, open))
	}
	n := len(open)
	subject, wait, pages := fmt.Sprintf("The extra promises of plan #%d", t.IssueNumber), "wait", "their pages"
	switch {
	case n == 1:
		subject, wait, pages = fmt.Sprintf("1 extra promise of plan #%d", t.IssueNumber), "waits", "its page"
	case n > 1:
		subject = fmt.Sprintf("%d extra promises of plan #%d", n, t.IssueNumber)
	}
	return refuse(http.StatusConflict, fmt.Sprintf("%s %s for Keep it or Drop it on %s before the confirmation.", subject, wait, pages))
}

// planAnswerLength is the refusal of a plan answer of no words or of more
// than maxPlanAnswer characters.
func planAnswerLength(answer string) string {
	return textLength("answer", "Write an answer.", utf8.RuneCountInString(answer), maxPlanAnswer, "characters")
}

// textLength is the refusal of a text of n units, where 1 to limit fit: an
// empty one gets write, and a long one its count, so its writer knows how
// far to cut.
func textLength(what, write string, n, limit int, unit string) string {
	if n == 0 {
		return write
	}
	return fmt.Sprintf("Your %s has %d %s. Cut it to %d or fewer.", what, n, unit, limit)
}

// doAnswerPlanQuestion answers question idx of revision revision of plan
// id for a writer of its project, as its decider: the human when the human
// decided, factory-chat when the agent did (approver, past the plan's
// guard). factoryd stores the answer under that login and signals the
// plan's workflow, then the answer is posted on the issue with the same
// login's session (posterOf, intake.PlanAnswerComment), which intake
// knows for no change request.
func (c *Console) doAnswerPlanQuestion(ctx context.Context, a actor, id string, revision, idx int, decision, answer string) (string, error) {
	answer = strings.Join(strings.Fields(answer), " ")
	if decision != plans.DecisionConfirm && decision != factoryd.DecisionRevise && decision != "" {
		return "", refuse(http.StatusBadRequest, "a confirmation is decided by confirm or revise.")
	}
	switch {
	case answer == "" && decision == factoryd.DecisionRevise:
		return "", refuse(http.StatusBadRequest, "Ask for changes needs your words: they go to the planner's next run.")
	case answer == "" && decision != plans.DecisionConfirm, utf8.RuneCountInString(answer) > maxPlanAnswer:
		return "", refuse(http.StatusBadRequest, planAnswerLength(answer))
	}
	t, err := c.planIn(ctx, a, id)
	if err != nil {
		return "", err
	}
	qs, err := c.cfg.Tasks.PlanQuestions(ctx, t.ID, revision)
	if err != nil {
		return "", err
	}
	if err := c.planAnswerGuard(ctx, a, t, revision, decision == plans.DecisionConfirm, outcomeAsked(qs, idx)); err != nil {
		return "", err
	}
	if err := c.offerGuard(ctx, a, t, revision, qs, idx, 0, nil, decision, answer); err != nil {
		return "", err
	}
	poster, err := c.posterOf(ctx, a, t.Repository)
	if err != nil {
		return "", err
	}
	var stale factoryd.ErrStalePlan
	err = c.cfg.AnswerPlan(ctx, t.ID, revision, idx, decision, answer, a.approver())
	if err == nil || errors.Is(err, factoryd.ErrAnswerUnsignalled) {
		c.answersIntent(ctx, a, t, revision, qs, []factoryd.PlanAnswer{{Idx: idx, Text: answer, Decision: decision}})
	}
	switch {
	case errors.As(err, &stale):
		return "", refuse(http.StatusConflict, stale.Error())
	case errors.Is(err, factoryd.ErrAnswered):
		return "", refuse(http.StatusConflict, fmt.Sprintf("Question %d of plan #%d is answered already.", idx, t.IssueNumber))
	case errors.Is(err, factoryd.ErrNoPlanWaiting):
		return "", refuse(http.StatusConflict, fmt.Sprintf("Plan #%d waits for no answers now: it was answered already, or it moved on. Reload the board.", t.IssueNumber))
	case errors.Is(err, kernel.ErrNotFound):
		return "", refuse(http.StatusConflict, fmt.Sprintf("Plan #%d revision %d has no question %d.", t.IssueNumber, revision, idx))
	case errors.Is(err, factoryd.ErrDecisionRequired):
		return "", refuse(http.StatusConflict, fmt.Sprintf("Question %d of plan #%d is its confirmation: Confirm accepts the spec and the criteria as this revision states them, and Ask for changes sends your words to the planner.", idx, t.IssueNumber))
	case errors.Is(err, factoryd.ErrDecisionReserved) && confirmationOf(qs) == 0:
		return "", refuse(http.StatusConflict, fmt.Sprintf("Question %d of plan #%d needs an answer, not a decision, and revision %d asks no confirmation.", idx, t.IssueNumber, revision))
	case errors.Is(err, factoryd.ErrDecisionReserved):
		return "", refuse(http.StatusConflict, fmt.Sprintf("Question %d of plan #%d needs an answer, not a decision: the confirmation of revision %d is question %d.",
			idx, t.IssueNumber, revision, confirmationOf(qs)))
	case errors.Is(err, factoryd.ErrReviseWords):
		return "", refuse(http.StatusBadRequest, "Ask for changes needs your words: they go to the planner's next run.")
	case errors.Is(err, factoryd.ErrHoldoutsOpen):
		return "", c.holdoutsWait(ctx, a, t, revision)
	case errors.Is(err, factoryd.ErrAnswerUnsignalled):
		log.Printf("console: %s answered question %d of revision %d of plan %s: %v", a.who(), idx, revision, t.ID, err)
		return "", refuse(http.StatusBadGateway, "The answer is recorded, but the factory could not pass it to the plan. “Ask for changes” sends the plan to the planner with the answers.")
	case err != nil:
		log.Printf("console: %s answers question %d of revision %d of plan %s: %v", a.who(), idx, revision, t.ID, err)
		return "", refuse(http.StatusConflict, fmt.Sprintf("The answer could not be recorded: %s. Read the plan again and answer the open questions of its newest revision.", errText(err)))
	}
	c.record(ctx, a, t.Repository, t.ID, t.IssueNumber, kernel.EventPlanQuestionAnswered, decisionDetail(a, revision, idx, decision, answer))
	if err := c.comment(ctx, poster, t, intake.PlanAnswerComment(idx, plans.PlanQuestion{Decision: decision, Answer: answer}), nil); err != nil {
		return "", &forgejoRefusal{what: "post the answer on the issue (the answer is recorded)", err: err}
	}
	log.Printf("console: %s answered question %d of plan %s via %s", a.who(), idx, t.ID, a.via)
	switch decision {
	case plans.DecisionConfirm:
		qs, err := c.cfg.Tasks.PlanQuestions(ctx, t.ID, revision)
		if err != nil {
			log.Printf("console: questions of revision %d of plan %s: %v", revision, t.ID, err)
		}
		switch {
		case slices.ContainsFunc(qs, func(q plans.PlanQuestion) bool { return !q.Answered() }):
			return fmt.Sprintf("Confirmed plan #%d; it waits for the answers still open.", t.IssueNumber), nil
		case len(qs) > 0 && !factoryd.ConfirmedByAnswers(qs):
			return fmt.Sprintf("Confirmed plan #%d; answers other than the recommended choices go to the planner's next run.", t.IssueNumber), nil
		}
		return fmt.Sprintf("Confirmed plan #%d; its cards file.", t.IssueNumber), nil
	case factoryd.DecisionRevise:
		return fmt.Sprintf("Your changes are on plan #%d; the planner answers a new revision.", t.IssueNumber), nil
	}
	return fmt.Sprintf("Answered question %d of plan #%d.", idx, t.IssueNumber), nil
}

// posterOf is a with the session its Forgejo writes on repository go out
// on, picked from who decided: the project agent's chat token
// (factoryd.ChatUser) when the agent did, in a wake or in a human's turn
// alike, the human's own session when the human did. The account that
// posts is the one the decision is stored under (approver).
func (c *Console) posterOf(ctx context.Context, a actor, repository string) (actor, error) {
	if a.approver() != kernel.ChatUser || a.s.fixed {
		return a, nil
	}
	p, ok, err := c.projectAt(ctx, repository)
	if err == nil && !ok {
		err = fmt.Errorf("there is no project %s", repository)
	}
	if err == nil {
		a.s, err = c.wakeSession(p, a.s.user)
	}
	if err != nil {
		log.Printf("console: the project agent's token for %s: %v", repository, err)
		return a, refuse(http.StatusServiceUnavailable, "The project agent's token could not be read, so nothing was posted. Try again.")
	}
	return a, nil
}

// planAnswerGuard asks the one rule for who answers a plan's questions and
// confirms its revision (factoryd.PlanAnswerRefusal). The agent decides
// unless the human pressed the button (see turn.planActor). outcome: the
// answer keeps a change of the spec's outcome, which is the human's alone.
func (c *Console) planAnswerGuard(ctx context.Context, a actor, t kernel.Task, revision int, confirming, outcome bool) error {
	var off bool
	if a.decider == "agent" && confirming {
		var err error
		if off, err = factoryd.RevisionTakesOffMain(ctx, c.cfg.Tasks, t.ID, revision); err != nil {
			log.Printf("console: revision %d of plan %s: %v", revision, t.ID, err)
			return refuse(http.StatusServiceUnavailable, fmt.Sprintf("Revision %d of plan #%d could not be read, so nothing was answered. Try again.", revision, t.IssueNumber))
		}
	}
	if why := plans.PlanAnswerRefusal(a.rung(), a.level, confirming, off, outcome, a.caseWake()); why != "" {
		return refuse(http.StatusConflict, why)
	}
	return nil
}

// planReads are the console's reads of a plan's open questions.
type planReads struct{ c *Console }

func (r planReads) PlanRevision(ctx context.Context, id string, n int) (plans.PlanRevision, bool, error) {
	return r.c.cfg.Tasks.PlanRevision(ctx, id, n)
}

func (r planReads) PlanQuestions(ctx context.Context, id string, revision int) ([]plans.PlanQuestion, error) {
	return r.c.cfg.Tasks.PlanQuestions(ctx, id, revision)
}

func (r planReads) OpenCasesOf(ctx context.Context, id string) ([]cases.Case, error) {
	return r.c.cfg.OpenCasesOf(ctx, id)
}

// planMoveGuard refuses the agent every act on plan t but an answer while a
// question of its planner waits (plans.OpenQuestionRefusal); answered are
// the questions the same call answers. A human acts freely.
func (c *Console) planMoveGuard(ctx context.Context, a actor, t kernel.Task, answered []factoryd.PlanAnswer) error {
	if a.rung() == 3 {
		return nil
	}
	revision, open, err := factoryd.PlannerQuestionsOpen(ctx, planReads{c}, t.ID)
	if err != nil {
		log.Printf("console: the open questions of plan %s: %v", t.ID, err)
		return refuse(http.StatusServiceUnavailable, "The plan's open questions could not be read, so nothing was done. Try again.")
	}
	open = slices.DeleteFunc(open, func(n int) bool {
		return slices.ContainsFunc(answered, func(ans factoryd.PlanAnswer) bool { return ans.Idx == n })
	})
	if why := plans.OpenQuestionRefusal(revision, open, a.level); why != "" {
		return refuse(http.StatusConflict, why)
	}
	return nil
}

// offerGuard refuses the agent an answer to a question of the planner, idx of
// qs, that does not stay inside what was asked (plans.OfferRefusal): by the
// label the choice of number choice was stored with, and for its own words,
// choice 0, by the intent check of them now. An answer to the factory's own
// question waits for the planner's (planMoveGuard), but those the same call
// answers. A human gives any answer.
func (c *Console) offerGuard(ctx context.Context, a actor, t kernel.Task, revision int, qs []plans.PlanQuestion, idx, choice int, answered []factoryd.PlanAnswer, decision, answer string) error {
	if a.rung() == 3 || idx < 1 || idx > len(qs) || qs[idx-1].Answered() {
		return nil
	}
	q := qs[idx-1]
	if !q.OfPlanner() {
		return c.planMoveGuard(ctx, a, t, answered)
	}
	if decision != "" {
		return nil // no question of the planner takes one: the store refuses it
	}
	label, checked := q.OfferLabel(choice)
	if !checked {
		var err error
		if label, checked, err = c.cfg.AnswerLabel(ctx, t.ID, revision, q, choice, answer); err != nil {
			log.Printf("console: the check of an answer to question %d of revision %d of plan %s: %v", idx, revision, t.ID, err)
			return refuse(http.StatusServiceUnavailable, "The answer could not be checked against what was asked, so it was not given. Try again.")
		}
		if !checked {
			return nil
		}
	}
	if why := plans.OfferRefusal(q, choice, label, a.caseWake()); why != "" {
		return refuse(http.StatusConflict, why)
	}
	return nil
}

// intentDoor is the store a's words on a plan join its intent through:
// the entry on the tasks' store, its row on the events'.
type intentDoor struct{ c *Console }

func (d intentDoor) AddPlanIntent(ctx context.Context, id string, e plans.IntentEntry) (int, bool, error) {
	return d.c.cfg.Tasks.AddPlanIntent(ctx, id, e)
}

func (d intentDoor) Record(ctx context.Context, e kernel.Event) (int64, error) {
	return d.c.cfg.Events.Record(ctx, e)
}

// planIntent adds text, a's words addressed to plan t, to t's intent as
// kind under ref (factoryd.AddIntent), when they are a human's own: a
// person decided, and the words came through no chat, whose text is the
// project agent's writing. A plan's card is no plan: a replan from it
// names its plan. A write that fails is logged, and the action stands.
func (c *Console) planIntent(ctx context.Context, a actor, t kernel.Task, kind, text, ref string) {
	by, text := a.approver(), strings.TrimSpace(text)
	if a.via == kernel.ViaChat || !gateresults.IsPerson(by) || t.Track != policy.TrackPlan || kernel.IsPlanCard(t) || text == "" {
		return
	}
	if err := factoryd.AddIntent(metrics.Detached(ctx), intentDoor{c}, t, plans.IntentEntry{Kind: kind, Author: by, Text: text, Ref: ref}); err != nil {
		log.Printf("console: the intent of %s's words on plan %s: %v", by, t.ID, err)
	}
}

// doorRef is the ref of words that came through door now.
func (c *Console) doorRef(door string) string {
	return door + " " + c.clock().UTC().Format(time.RFC3339Nano)
}

// answersIntent adds a's answers to questions qs of plan t's revision to
// its intent, each as its question and its reply (factoryd.AnswerIntent).
func (c *Console) answersIntent(ctx context.Context, a actor, t kernel.Task, revision int, qs []plans.PlanQuestion, answers []factoryd.PlanAnswer) {
	for _, ans := range answers {
		if ans.Idx < 1 || ans.Idx > len(qs) {
			continue
		}
		q := qs[ans.Idx-1]
		q.Decision, q.Answer = ans.Decision, ans.Text
		c.planIntent(ctx, a, t, plans.IntentAnswer, factoryd.AnswerIntent(revision, q), fmt.Sprintf("r%dq%d", revision, ans.Idx))
	}
}

// outcomeAsked tells whether question idx (from 1) of qs asks to keep a
// change of the spec's outcome past what was asked
// (plans.PlanQuestion.ChangesOutcome).
func outcomeAsked(qs []plans.PlanQuestion, idx int) bool {
	return idx >= 1 && idx <= len(qs) && qs[idx-1].ChangesOutcome()
}

// agentDetail adds to detail the wake and the thread that made an agent's
// decision.
func agentDetail(a actor, detail map[string]any) map[string]any {
	if a.decider != "agent" {
		return detail
	}
	if a.birth != "" {
		detail["birth"] = a.birth
	}
	if a.thread > 0 {
		detail["thread"] = a.thread
	}
	return detail
}

// decisionDetail is the answer event's detail, the decision beside the
// words when there is one.
func decisionDetail(a actor, revision, idx int, decision, answer string) map[string]any {
	detail := agentDetail(a, map[string]any{"revision": revision, "index": idx, "answer": answer})
	if decision != "" {
		detail["decision"] = decision
	}
	return detail
}

// doAnswerPlanQuestions answers every question of revision revision of
// plan id that the call names at once, as doAnswerPlanQuestion answers
// one: factoryd stores the answers under the decider's login and signals
// the plan's workflow, then each answer is posted on the issue with that
// login's session (posterOf, intake.PlanAnswerComment). A decider the
// plan's guard refuses every answer is refused whole. An entry refused
// for itself (planAnswerFault), and a confirmation the revision's open
// extra promises hold, leave the others stored, and the result names each
// refused one with why; with none left the call is refused with them.
func (c *Console) doAnswerPlanQuestions(ctx context.Context, a actor, id string, revision int, answers []PlanAnswerInput) (string, error) {
	t, err := c.planIn(ctx, a, id)
	if err != nil {
		return "", err
	}
	qs, err := c.cfg.Tasks.PlanQuestions(ctx, t.ID, revision)
	if err != nil {
		return "", err
	}
	if err := c.planAnswerGuard(ctx, a, t, revision, false, false); err != nil {
		return "", err
	}
	poster, err := c.posterOf(ctx, a, t.Repository)
	if err != nil {
		return "", err
	}
	batch := make([]factoryd.PlanAnswer, 0, len(answers))
	var refused []string
	seen := map[int]bool{}
	// the factory's own questions wait for the planner's, which the call may
	// answer: they are weighed last
	factorys := func(ans PlanAnswerInput) int {
		if ans.Question >= 1 && ans.Question <= len(qs) && !qs[ans.Question-1].OfPlanner() {
			return 1
		}
		return 0
	}
	answers = slices.SortedStableFunc(slices.Values(answers), func(x, y PlanAnswerInput) int { return cmp.Compare(factorys(x), factorys(y)) })
	for _, ans := range answers {
		text := strings.Join(strings.Fields(ans.Text), " ")
		decision := ans.Decision
		if ans.Choice != 0 {
			if text != "" {
				refused = append(refused, notAnswered(ans.Question, "give `choice` for an offered answer or `text` for your own words, never both"))
				continue
			}
			var err error
			if text, err = choiceOf(t, revision, qs, ans.Question, ans.Choice); err != nil {
				refused = append(refused, notAnswered(ans.Question, err.Error()))
				continue
			}
		}
		if text != "" && ans.Question != confirmationOf(qs) {
			// a question's entry that holds its answer is answered by it:
			// a decision beside it decides nothing
			decision = ""
		}
		if why := c.planAnswerFault(ctx, a, t, revision, qs, seen, batch, ans, decision, text); why != "" {
			refused = append(refused, notAnswered(ans.Question, why))
			continue
		}
		batch = append(batch, factoryd.PlanAnswer{Idx: ans.Question, Text: text, Decision: decision})
	}
	if len(batch) == 0 {
		return "", refuse(http.StatusConflict, strings.Join(refused, " "))
	}
	err = c.cfg.AnswerPlanQuestions(ctx, t.ID, revision, batch, a.approver())
	if i := slices.IndexFunc(batch, func(ans factoryd.PlanAnswer) bool { return ans.Decision == plans.DecisionConfirm }); errors.Is(err, factoryd.ErrHoldoutsOpen) && i >= 0 && len(batch) > 1 {
		refused = append(refused, notAnswered(batch[i].Idx, c.holdoutsWait(ctx, a, t, revision).Error()))
		batch = slices.Delete(batch, i, i+1)
		err = c.cfg.AnswerPlanQuestions(ctx, t.ID, revision, batch, a.approver())
	}
	if err == nil || errors.Is(err, factoryd.ErrAnswerUnsignalled) {
		c.answersIntent(ctx, a, t, revision, qs, batch)
	}
	var stale factoryd.ErrStalePlan
	switch {
	case errors.As(err, &stale):
		return "", refuse(http.StatusConflict, stale.Error())
	case errors.Is(err, factoryd.ErrAnswered):
		return "", refuse(http.StatusConflict, "One of those questions is answered already.")
	case errors.Is(err, factoryd.ErrNoPlanWaiting):
		return "", refuse(http.StatusConflict, fmt.Sprintf("Plan #%d waits for no answers now: it was answered already, or it moved on. Reload the board.", t.IssueNumber))
	case errors.Is(err, kernel.ErrNotFound):
		return "", refuse(http.StatusConflict, fmt.Sprintf("Plan #%d revision %d has no such question.", t.IssueNumber, revision))
	case errors.Is(err, factoryd.ErrDecisionRequired):
		return "", refuse(http.StatusConflict, "One of those questions is its confirmation: Confirm accepts the spec and the criteria as this revision states them, and Ask for changes sends your words to the planner.")
	case errors.Is(err, factoryd.ErrDecisionReserved) && confirmationOf(qs) > 0:
		return "", refuse(http.StatusConflict, fmt.Sprintf("One of those questions needs an answer, not a decision: the confirmation of revision %d is question %d.", revision, confirmationOf(qs)))
	case errors.Is(err, factoryd.ErrDecisionReserved):
		return "", refuse(http.StatusConflict, "One of those questions needs an answer, not a decision.")
	case errors.Is(err, factoryd.ErrReviseWords):
		return "", refuse(http.StatusBadRequest, "Ask for changes needs your words: they go to the planner's next run.")
	case errors.Is(err, factoryd.ErrHoldoutsOpen):
		return "", c.holdoutsWait(ctx, a, t, revision)
	case errors.Is(err, factoryd.ErrAnswerUnsignalled):
		log.Printf("console: %s answered %d questions of revision %d of plan %s: %v", a.who(), len(batch), revision, t.ID, err)
		return "", refuse(http.StatusBadGateway, "The answers are recorded, but the factory could not pass them to the plan. “Ask for changes” sends the plan to the planner with the answers.")
	case err != nil:
		log.Printf("console: %s answers %d questions of revision %d of plan %s: %v", a.who(), len(batch), revision, t.ID, err)
		return "", refuse(http.StatusConflict, fmt.Sprintf("The answers could not be recorded: %s. Read the plan again and answer the open questions of its newest revision.", errText(err)))
	}
	for _, ans := range batch {
		c.record(ctx, a, t.Repository, t.ID, t.IssueNumber, kernel.EventPlanQuestionAnswered,
			decisionDetail(a, revision, ans.Idx, ans.Decision, ans.Text))
		if err := c.comment(ctx, poster, t, intake.PlanAnswerComment(ans.Idx, plans.PlanQuestion{Decision: ans.Decision, Answer: ans.Text}), nil); err != nil {
			return "", &forgejoRefusal{what: "post the answer on the issue (the answers are recorded)", err: err}
		}
	}
	log.Printf("console: %s answered %d questions of plan %s via %s", a.who(), len(batch), t.ID, a.via)
	return strings.Join(append([]string{fmt.Sprintf("Answered %s of plan #%d.", strings.Join(batchLines(batch), ", "), t.IssueNumber)}, refused...), " "), nil
}

// planAnswerFault is why answer ans to a question of qs, plan t's revision
// revision, with decision and text, is refused for itself beside batch, the
// answers of the call that passed, "" when it may be stored: a question the revision lacks or the call names
// twice (seen), a decision or a text out of shape, the plan's guard on that
// question for a (planAnswerGuard), or the answer's label (offerGuard).
func (c *Console) planAnswerFault(ctx context.Context, a actor, t kernel.Task, revision int, qs []plans.PlanQuestion, seen map[int]bool, batch []factoryd.PlanAnswer, ans PlanAnswerInput, decision, text string) string {
	idx := ans.Question
	twice := seen[idx]
	seen[idx] = true
	switch {
	case idx < 1 || idx > len(qs):
		return fmt.Sprintf("revision %d of plan #%d has no question %d", revision, t.IssueNumber, idx)
	case twice:
		return "the call answers it twice"
	case decision != plans.DecisionConfirm && decision != factoryd.DecisionRevise && decision != "":
		return "a confirmation is decided by confirm or revise"
	case text == "" && decision == factoryd.DecisionRevise:
		return "Ask for changes needs your words: they go to the planner's next run"
	case text == "" && decision != plans.DecisionConfirm, utf8.RuneCountInString(text) > maxPlanAnswer:
		return planAnswerLength(text)
	}
	if err := c.planAnswerGuard(ctx, a, t, revision, decision == plans.DecisionConfirm, outcomeAsked(qs, idx)); err != nil {
		return err.Error()
	}
	if err := c.offerGuard(ctx, a, t, revision, qs, idx, ans.Choice, batch, decision, text); err != nil {
		return err.Error()
	}
	return ""
}

// notAnswered is the sentence of question idx's answer refused for why.
func notAnswered(idx int, why string) string {
	return fmt.Sprintf("Question %d is not answered: %s.", idx, strings.TrimSuffix(why, "."))
}

// batchLines is one answer's sentence part: "question 1: 60 seconds".
func batchLines(batch []factoryd.PlanAnswer) []string {
	lines := make([]string, len(batch))
	for i, ans := range batch {
		lines[i] = fmt.Sprintf("question %d: %s", ans.Idx, plans.PlanQuestion{Decision: ans.Decision, Answer: ans.Text}.Reply())
	}
	return lines
}

// doDecideHoldout runs a writer's okay or drop of proposed hold-out idx
// of plan id's newest revision as its decider, past the plan's guard
// (factoryd.HoldoutRefusal), or a human's drop of a kept one at any time
// before a criteria gate met it: factoryd stores the decision. The agent
// gives its reason, as does a human who drops a kept one, which the row
// and the event record, and read, where the chat passes it, refuses a
// decision its thread is not ready for. Nothing is posted on the issue,
// which the building agents read; the event feed carries the decision.
func (c *Console) doDecideHoldout(ctx context.Context, a actor, id string, revision, idx int, verb, reason string, read func(kernel.Task) error) error {
	if verb != "okay" && verb != "drop" {
		return refuse(http.StatusBadRequest, "Decide okay or drop.")
	}
	t, err := c.planIn(ctx, a, id)
	if err != nil {
		return err
	}
	if why := plans.HoldoutRefusal(a.rung(), a.level, a.caseWake()); why != "" {
		return refuse(http.StatusConflict, why)
	}
	reason = strings.Join(strings.Fields(reason), " ")
	if a.decider == "agent" && reason == "" || utf8.RuneCountInString(reason) > maxPlanAnswer {
		return refuseAgent(http.StatusBadRequest, textLength("reason", "Write your reason in `text`.", utf8.RuneCountInString(reason), maxPlanAnswer, "characters"))
	}
	if read != nil {
		if err := read(t); err != nil {
			return err
		}
	}
	var stale factoryd.ErrStalePlan
	switch err := c.cfg.DecideHoldout(ctx, t.ID, revision, idx, verb, reason, a.decider != "agent"); {
	case errors.As(err, &stale):
		return refuse(http.StatusConflict, stale.Error())
	case errors.Is(err, factoryd.ErrAnswered):
		return refuse(http.StatusConflict, fmt.Sprintf("The confirmation of plan #%d is answered already, and its extra promises are settled.", t.IssueNumber))
	case errors.Is(err, factoryd.ErrKeptHoldout):
		return refuseAgent(http.StatusConflict, fmt.Sprintf("Extra promise %d of plan #%d is kept, and a kept one is the human's to drop, with Drop it and a note on the plan's card. Tell the human why it should go, and leave the drop to the human.", idx, t.IssueNumber))
	case errors.Is(err, factoryd.ErrDropReason):
		return refuse(http.StatusBadRequest, "Write your reason for the drop in the note.")
	case errors.Is(err, factoryd.ErrHoldoutMet):
		return refuse(http.StatusConflict, fmt.Sprintf("Extra promise %d of plan #%d passed a criteria gate already, so it stays on the plan.", idx, t.IssueNumber))
	case a.via == kernel.ViaChat && (errors.Is(err, factoryd.ErrHoldoutClick) || errors.Is(err, factoryd.ErrNoHoldout)):
		return refuseAgent(http.StatusConflict, fmt.Sprintf("Revision %d of plan #%d has no open extra promise %d. ", revision, t.IssueNumber, idx)+c.holdoutsOpen(ctx, t, revision))
	case errors.Is(err, factoryd.ErrHoldoutClick):
		return refuse(http.StatusConflict, fmt.Sprintf("You cannot %s extra promise %d of plan #%d now. A dropped one stays dropped. A human drops a kept one with Drop it and a note, on the plan's card. Reload the board.", verb, idx, t.IssueNumber))
	case errors.Is(err, factoryd.ErrNoHoldout):
		return refuse(http.StatusConflict, fmt.Sprintf("Revision %d of plan #%d has no extra promise %d. Reload the board: each open one stands on its own page with Keep it and Drop it.", revision, t.IssueNumber, idx))
	case err != nil:
		log.Printf("console: %s decides hold-out %d of revision %d of plan %s: %v", a.who(), idx, revision, t.ID, err)
		return refuse(http.StatusConflict, fmt.Sprintf("The decision could not be recorded: %s. Reload the board and press Keep it or Drop it again.", errText(err)))
	}
	detail := agentDetail(a, map[string]any{"revision": revision, "index": idx, "verb": verb})
	if reason != "" {
		detail["reason"] = reason
	}
	c.record(ctx, a, t.Repository, t.ID, t.IssueNumber, kernel.EventHoldoutDecided, detail)
	log.Printf("console: %s %s hold-out %d of revision %d of plan %s via %s", a.who(), verb, idx, revision, t.ID, a.via)
	return nil
}

// holdoutsOpen is what the chat reads of revision's open extra promises
// beside a refused decision: each with its facts (factoryd.HoldoutOffer),
// or that none is open.
func (c *Console) holdoutsOpen(ctx context.Context, t kernel.Task, revision int) string {
	proofs, err := c.cfg.Tasks.PlanProofs(ctx, t.ID)
	if err != nil {
		return fmt.Sprintf("Its open ones could not be read: %s.", errText(err))
	}
	if open := factoryd.OpenHoldouts(proofs, revision); len(open) > 0 {
		return factoryd.HoldoutOffer(revision, open)
	}
	return fmt.Sprintf("No extra promise of revision %d is open.", revision)
}

// requestChangesCheck is the check of a's change request text on plan
// id, which it answers: the changes asked for, and a plan a's answer may
// reach (planAnswerGuard). On a plan at rest, its cards filed, the change
// request is its replan, under the replan's rules: an approver's, and
// replanCheck.
func (c *Console) requestChangesCheck(ctx context.Context, a actor, id, text string) (kernel.Task, error) {
	text = strings.TrimSpace(text)
	if text == "" || len(text) > 64<<10 {
		return kernel.Task{}, refuse(http.StatusBadRequest, "the changes you ask for, up to 64 KiB, are required")
	}
	t, err := c.planIn(ctx, a, id)
	if err != nil {
		return t, err
	}
	if plans.ClosablePlan(t) {
		if err := c.admit(ctx, accessTable["replan"], a, t.Repository, "plan "+cardRef(a, t)); err != nil {
			return t, err
		}
		return t, c.replanCheck(ctx, a, t, text, false)
	}
	return t, c.planAnswerGuard(ctx, a, t, 0, false, false)
}

// doRequestChanges posts a writer's change request on plan id's issue
// as its decider (posterOf); intake hands it to the planner. The plan's
// pending request is denied as theirs at once: the planner answers a new
// revision. On a plan at rest no planner reads the issue: the request
// sends the plan back to the planner with its words as the note
// (doReplan).
func (c *Console) doRequestChanges(ctx context.Context, a actor, id, text string) (string, error) {
	text = strings.TrimSpace(text)
	t, err := c.requestChangesCheck(ctx, a, id, text)
	if err != nil {
		return "", err
	}
	if plans.ClosablePlan(t) {
		return c.doReplan(ctx, a, t.ID, text, false)
	}
	if err := c.comment(ctx, a, t, text, nil); err != nil {
		return "", &forgejoRefusal{what: "post the change request", err: err}
	}
	c.planIntent(ctx, a, t, plans.IntentComment, text, c.doorRef("changes"))
	pending, err := c.cfg.Approvals.ApprovalRequests(ctx, "pending")
	for _, q := range pending {
		if q.TaskID == t.ID && q.Kind == kernel.ApprovalPlan {
			err = c.cfg.Approvals.DecideApproval(ctx, q.ID, q.Kind, "denied", a.approver(), "changes requested: "+text)
		}
	}
	if err != nil {
		log.Printf("console: deny the pending request of plan %s: %v", t.ID, err)
	}
	log.Printf("console: %s asked for changes to plan %s via %s", a.who(), t.ID, a.via)
	c.record(ctx, a, t.Repository, t.ID, t.IssueNumber, kernel.EventPlanChangesRequested, agentDetail(a, map[string]any{}))
	return fmt.Sprintf("Your change request is on plan #%d; the planner answers a new revision.", t.IssueNumber), nil
}

// doAnswer answers card id with the human's words: continue, or the
// choice its words name (doAnswerValue).
func (c *Console) doAnswer(ctx context.Context, a actor, id, text string) (string, error) {
	return c.doAnswerValue(ctx, a, id, text, "", "")
}

// doAnswerValue answers card id with text. value is the clicked choice's
// value when the answer came from a question's button; typed words that
// repeat a choice's label take that choice, and a click with no words
// answers with the choice's label. A human card's choice goes to its work
// and a running agent card's words steer its session (routeAnswer). On
// another agent card close ends the card (doClose), go resumes it, park
// and keep waiting settle the ask, the card waiting on, its choice the
// settle's park arg; words alone continue, and at a session or agent time
// cap give a session's worth (grantOf), as continue finds no room.
// The human's own words from the board go to the human's chat, where the
// agent reads the card and answers with its own judgement; a console
// without a chat posts them on the issue. head is the pull request head a
// human card's Merge it showed, "" for any other press.
func (c *Console) doAnswerValue(ctx context.Context, a actor, id, text, value, head string) (string, error) {
	text = strings.TrimSpace(text)
	var typed *cases.Resolution
	if head != "" {
		typed = &cases.Resolution{Action: value, Args: map[string]any{"head": head}}
	}
	t, said, done, err := c.routeAnswer(ctx, a, id, text, value, typed)
	if done {
		return said, err
	}
	bt, _, err := c.cfg.Tasks.BoardTask(ctx, id)
	if err != nil {
		return "", err
	}
	if q := bt.Question; q != nil {
		if value == "" {
			value = q.ChoiceValue(text)
		}
		if text == "" && value != "" {
			text = q.ChoiceLabel(value)
		}
	}
	if value == factoryd.AnswerClose {
		// words beside the label are the close's note
		if bt.Question != nil && bt.Question.ChoiceValue(text) != "" {
			text = ""
		}
		return c.doClose(ctx, a, id, text)
	}
	if err := textFits("an answer", text); err != nil {
		return "", err
	}
	if a.via == kernel.ViaButton && bt.Question != nil && text != "" && value == "" && c.cfg.Chat != nil && c.cfg.Operator != nil {
		return c.answerInChatTurn(ctx, a, t, text)
	}
	k, err := c.liveCase(ctx, t)
	if err != nil {
		return "", err
	}
	res := cases.Resolution{Action: cases.ActContinue, Note: text}
	switch value {
	case "":
		if args, ok, err := c.grantOf(ctx, t, k); err != nil {
			return "", err
		} else if ok {
			res.Action, res.Args = cases.ActExtend, args
		}
	case cases.AnswerGo:
		res.Action = cases.ActResume
	case cases.AnswerPark, factoryd.AnswerKeepWaiting:
		res.Action, res.Args = cases.ActSettle, map[string]any{"park": value}
	default:
		if a, ok := cases.AnswerOf(value); ok && a.Action == cases.ActContinue {
			break // the agent's own answer: its words go on to the session
		}
		what := "that answer"
		if q := bt.Question; q != nil && q.ChoiceLabel(value) != "" {
			what = "the answer “" + q.ChoiceLabel(value) + "”"
		}
		return "", refuse(http.StatusConflict, fmt.Sprintf("The question of card #%d no longer asks for %s. Open the card and press one of the answers it shows.", t.IssueNumber, what))
	}
	out, err := c.actOn(ctx, a, t, k.ID, res, c.posting(a, t, res))
	if err != nil {
		return "", err
	}
	return out.Text, nil
}

// routeAnswer routes an answer to its work before Act, on every entry (the
// board's button, the chat, the api): a running agent card's words steer its
// session where an answer with an action never does, and a human card's
// choice goes to its work (doHumanAnswer, typed's action its value). It
// refuses only an answer on factoryd's own human card while its case
// climbs, outside rung 2's turn on it: the card reaches a human through its
// face. Act is the one gate of the rest. typed is the chat's answer with an
// action (nil for none). done: routed, with said or err.
func (c *Console) routeAnswer(ctx context.Context, a actor, id, text, value string, typed *cases.Resolution) (t kernel.Task, said string, done bool, err error) {
	if len(text) > activityio.MaxAnswer {
		return t, "", true, textFits("an answer", text)
	}
	if t, err = c.cardIn(ctx, a, id); err != nil {
		return t, "", true, err
	}
	switch {
	case t.Kind == "agent" && t.Status == "running" && text != "" && typed == nil && c.cfg.Steer != nil:
		said, err = c.doSteer(ctx, a, id, text)
		return t, said, true, err
	case t.Kind == "human" && t.Status == "waiting-agent" && !a.caseWake():
		return t, "", true, c.heldOnRungs(ctx, a, t)
	case t.Kind == "human" && (t.Status == "waiting-human" && t.IssueNumber != 0 || t.Status == "waiting-agent"):
		said, err = c.doHumanAnswer(ctx, a, t, text, value, typed)
		return t, said, true, err
	}
	return t, "", false, nil
}

// heldOnRungs refuses a's answer on factoryd's own human card t while its
// case climbs its rungs: an agent reads the case and its rung, a human
// when the card is theirs.
func (c *Console) heldOnRungs(ctx context.Context, a actor, t kernel.Task) error {
	k, err := c.cfg.NewestAskCase(ctx, t.ID)
	if err != nil {
		log.Printf("console: the cases of %s: %v", t.ID, err)
		return refuse(http.StatusServiceUnavailable, "The card's cases could not be read, so nothing was answered. Try again.")
	}
	switch {
	case !a.agent():
		return refuse(http.StatusConflict, fmt.Sprintf("Card %s waits for the factory agent, which decides it or hands it to you: answer it once it stands in Needs you.", cardRef(a, t)))
	case k.ID == 0:
		return refuse(http.StatusConflict, fmt.Sprintf("Card %s waits for the factory agent's judgment and holds no live case to answer: it is the human's only once a case of it reaches Needs you.",
			cardRef(a, t)))
	}
	return caseHeld(t, k)
}

// answerArgs are the keys of an action's args the answer tool's schema
// and the case form name; any other key is dropped. A chat's file_card
// passes the door on its own tries whatever as_written says.
var answerArgs = []string{"model",
	"action", "task_id", "depends_on", "title", "why", "summary", "body", "criterion", "verdict", "holdouts", "head",
	"files", "track", "track_reason", "rung", "rung_reason", "image", "carry_pr", "roadmap_item", "refile_of", cases.AsWritten}

// doAnswerAs answers card id with the typed action the chat names, after
// every answer's gates (routeAnswer): text its note and the comment, args
// passed through to the action. No action is continue.
func (c *Console) doAnswerAs(ctx context.Context, a actor, id, text, action string, args json.RawMessage) (string, error) {
	text = strings.TrimSpace(text)
	res, err := typedAnswer(text, action, args)
	if err != nil {
		return "", err
	}
	t, said, done, err := c.routeAnswer(ctx, a, id, text, action, &res)
	if done {
		return said, err
	}
	return c.answerCard(ctx, a, t, res)
}

// doAnswerCase answers case caseID of card id with the typed action the
// chat names, as doAnswerAs answers the card's own ask.
func (c *Console) doAnswerCase(ctx context.Context, a actor, id string, caseID int64, text, action string, args json.RawMessage) (string, error) {
	text = strings.TrimSpace(text)
	res, err := typedAnswer(text, action, args)
	if err != nil {
		return "", err
	}
	return c.answerCase(ctx, a, id, caseID, text, action, func(cases.Facts) (cases.Resolution, error) { return res, nil })
}

// doPressCase answers case caseID of card id with a press of answer on its
// face: the resolution the press makes on the case's facts, its fields,
// the note among them, at values.
func (c *Console) doPressCase(ctx context.Context, a actor, id string, caseID int64, answer cases.Answer, values map[string]string) (string, error) {
	return c.answerCase(ctx, a, id, caseID, strings.TrimSpace(values["note"]), answer.Action, func(f cases.Facts) (cases.Resolution, error) {
		res, err := answer.Press(f, values, "")
		if err != nil {
			return res, refuse(http.StatusBadRequest, err.Error()+".")
		}
		return res, nil
	})
}

// approverRules are the access rules of the actions that ask more than a
// writer, on a card's own door and on a case alike: an approver's retry,
// replan, room, merge and decisions on a plan's criteria and its extra
// promises, as the chat's tools and the requests' own doors ask.
var approverRules = map[string]accessRule{
	cases.ActRetry:           accessTable["retry"],
	cases.ActReplan:          accessTable["replan"],
	cases.ActHandBack:        accessTable["replan"],
	cases.ActExtend:          {need: approver, scope: scCard, what: "give a card room"},
	cases.ActApproveMerge:    accessTable["approve_merge"],
	cases.ActGrantCriteria:   accessTable["answer_criteria"],
	cases.ActConfirmCriteria: accessTable["answer_criteria"],
	cases.ActAnswerCriteria:  accessTable["answer_criteria"],
	cases.ActRunCriteria:     accessTable["answer_criteria"],
	cases.ActDropPromise:     accessTable["answer_criteria"],
	cases.ActReturnTest:      accessTable["answer_criteria"],
	cases.AnswerDropAndEnd:   {need: approver, scope: scCard, what: "close a plan with open promises"},
}

// retryRule is the access rule of a retry of card t: a freeze card's retry
// ends its class's freeze.
func retryRule(t kernel.Task) accessRule {
	rule := accessTable["retry"]
	if t.Source == kernel.SourceFreezeCard {
		rule.what = "end a provider freeze"
	}
	return rule
}

// doCardAnswer presses card id's own action key, one its Other actions
// list (factoryd.MoreOf) where no case holds the card: its door, after the
// action's access rule, with the press's fields read by field.
func (c *Console) doCardAnswer(ctx context.Context, a actor, id, key string, field func(string) string) (string, error) {
	t, err := c.cardIn(ctx, a, id)
	if err != nil {
		return "", err
	}
	facts, err := c.cfg.RoomFacts(ctx, t)
	if err != nil {
		log.Printf("console: the room facts of %s: %v", t.ID, err)
		return "", refuse(http.StatusServiceUnavailable, "The card's facts could not be read, so nothing was pressed. Try again.")
	}
	more := factoryd.MoreOf(t, cases.Facts{CaseFacts: facts})
	// the hold's started variant follows the card's state, which moves under an open drawer
	action, _, _ := strings.Cut(key, "/")
	holds := action == cases.AnswerHold || action == cases.AnswerRelease
	i := slices.IndexFunc(more, func(m cases.Answer) bool { return m.Key() == key || holds && m.Action == action })
	if i < 0 {
		return "", refuse(http.StatusBadRequest, "This answer names no question of the card. Reload the board and press the answer again.")
	}
	answer := more[i]
	if rule, ok := approverRules[answer.Action]; ok {
		if err := c.admit(ctx, rule, a, t.Repository, "card "+cardRef(a, t)); err != nil {
			return "", err
		}
	}
	args, _, err := cases.ArgsOf(answer, field)
	if err != nil {
		return "", refuse(http.StatusBadRequest, err.Error()+".")
	}
	note := strings.TrimSpace(field("note"))
	switch answer.Action {
	case cases.ActRetry:
		return c.doRetry(ctx, a, id)
	case cases.ActReplan:
		return c.doReplan(ctx, a, id, note, field(cardfaces.OffMainField) != "")
	case cases.ActExtend:
		return c.doExtend(ctx, a, id, args, note)
	case cases.AnswerSteer:
		return c.doSteer(ctx, a, id, note)
	case cases.ActClose:
		return c.doClose(ctx, a, id, note)
	case cases.AnswerEditBrief:
		return c.doEdit(ctx, a, id, brief.Text{Title: field("title"), Why: field("why"), Summary: field("summary")})
	case cases.AnswerAccent:
		_, err := c.doSetAccent(ctx, a, id, field("accent"))
		return "", err
	case cases.AnswerHold:
		return c.doHoldCard(ctx, a, id, field("release"), note)
	case cases.AnswerRelease:
		return c.doReleaseHold(ctx, a, id)
	}
	return "", refuse(http.StatusBadRequest, "This answer opens the card's thread: press it on the opened card.")
}

// answerCase answers case caseID of card id with the resolution resolve
// makes on the case's facts, text the human's words and action what they
// pressed. A monitor's case sits beside the card's run: it is answered
// whatever the card's status, past the run's own ask, and no comment of
// a's goes on the issue for the run to read. The case's answer has one
// gate, Act: a merge's or a plan's criteria case is answered here as any
// case is. A plan question's case is refused with its own door, and a
// number that names no live case of the card with the card's live cases
// (noLiveCase).
func (c *Console) answerCase(ctx context.Context, a actor, id string, caseID int64, text, action string, resolve func(cases.Facts) (cases.Resolution, error)) (string, error) {
	if len(text) > activityio.MaxAnswer {
		return "", textFits("an answer", text)
	}
	t, err := c.cardIn(ctx, a, id)
	if err != nil {
		return "", err
	}
	open, err := c.cfg.OpenCasesOf(ctx, t.ID)
	if err != nil {
		log.Printf("console: the cases of %s: %v", t.ID, err)
		return "", refuse(http.StatusServiceUnavailable, "The card's asks could not be read, so nothing was answered. Try again.")
	}
	i := slices.IndexFunc(open, func(k cases.Case) bool { return k.ID == caseID })
	if i < 0 {
		return "", c.noLiveCase(ctx, a, t, caseID, open)
	}
	ref := cardRef(a, t)
	switch k := open[i]; k.Kind {
	case casekinds.CasePlanQuestion, casekinds.CasePlanConfirmation:
		revision, _ := k.Facts["revision"].(float64)
		index, _ := k.Facts["index"].(float64)
		return "", refuseAgent(http.StatusConflict, fmt.Sprintf("`case_id` %d is the %s of %s: answer it with `revision` %d and `question` %d, and no `case_id`.",
			caseID, strings.ReplaceAll(string(k.Kind), "_", " "), ref, int(revision), int(index)))
	}
	res, err := resolve(cases.Facts{CaseFacts: cases.FactsOf(open[i]), Card: t})
	if err != nil {
		return "", err
	}
	post := c.posting(a, t, res)
	switch {
	case open[i].Kind == casekinds.CaseMonitorFlag:
		post = nil
	case cases.ChoiceKind(open[i].Kind):
		// a human card's choice is routed to its work here (doHumanAnswer)
		var said string
		var done bool
		if t, said, done, err = c.routeAnswer(ctx, a, id, text, action, &res); done {
			return said, err
		}
	}
	if boardWorks(open[i], res) {
		return c.boardAct(ctx, a, t, open[i], res)
	}
	out, err := c.actOn(ctx, a, t, caseID, res, post)
	if err != nil {
		return "", err
	}
	return out.Text, nil
}

// noLiveCase refuses an answer on case id, which is no live case of card
// t: it says why, a case unknown or another project's, one of t's that
// ended or another card's, and names t's live cases, open, with their
// kinds.
func (c *Console) noLiveCase(ctx context.Context, a actor, t kernel.Task, id int64, open []cases.Case) error {
	ref := cardRef(a, t)
	why := "Card " + ref + " has no ask by that number."
	k, err := c.cfg.CaseByID(ctx, id)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
	case err != nil:
		log.Printf("console: case %d: %v", id, err)
		return refuse(http.StatusServiceUnavailable, "The ask could not be read, so nothing was answered. Try again.")
	case k.TaskID == t.ID:
		why = "That ask ended."
	case k.Repository == t.Repository:
		why = "That ask is another card's."
		if other, ok, err := c.cfg.Tasks.Task(ctx, k.TaskID); err == nil && ok {
			why = "That ask is " + cardRef(a, other) + "'s."
		}
	}
	if len(open) == 0 {
		return stateRefusal{refuse(http.StatusConflict, why+" Card "+ref+" asks nothing now.")}
	}
	live := make([]string, len(open))
	for i, k := range open {
		live[i] = fmt.Sprintf("%d (%s)", k.ID, strings.ReplaceAll(string(k.Kind), "_", " "))
	}
	return stateRefusal{refuseAgent(http.StatusConflict, why+" Card "+ref+"'s open asks, by `case_id`: "+strings.Join(live, ", ")+".")}
}

// typedAnswer is the chat's typed answer: action with its args, continue
// when none, and text its note. A card's room has its own tool, so an
// extend, or a fund or a ceiling raise as they were once typed, is refused
// with it.
func typedAnswer(text, action string, args json.RawMessage) (cases.Resolution, error) {
	res := cases.Resolution{Action: cmp.Or(action, cases.ActContinue), Note: text}
	switch res.Action {
	case cases.ActExtend, "fund", "raise_ceiling":
		return res, refuseAgent(http.StatusBadRequest, "The answer tool gives a card no room: use `give_room`, with the card's `task_id`, `sessions` and `money`.")
	}
	if len(args) > 0 {
		var all map[string]any
		if err := json.Unmarshal(args, &all); err != nil {
			return res, refuse(http.StatusBadRequest, "args is a JSON object of the action's arguments")
		}
		for _, key := range answerArgs {
			if v, ok := all[key]; ok {
				if res.Args == nil {
					res.Args = map[string]any{}
				}
				res.Args[key] = v
			}
		}
	}
	return res, nil
}

// grantOf is what words alone at card t's stop k give, the extend's
// args: a session's worth at a session cap or an agent time cap, with its
// money unless the money would raise the spend limit, which only a press
// of Give more room shows. ok is false on any other stop, where words go
// on.
func (c *Console) grantOf(ctx context.Context, t kernel.Task, k cases.Case) (map[string]any, bool, error) {
	if k.Kind != casekinds.CaseAgentTimeCap && k.Kind != casekinds.CaseSessionCap {
		return nil, false, nil
	}
	f, err := c.cfg.RoomFacts(ctx, t)
	if err != nil {
		log.Printf("console: the room facts of %s: %v", t.ID, err)
		return nil, false, refuse(http.StatusServiceUnavailable, "The card's facts could not be read, so nothing was answered. Try again.")
	}
	money := cases.RoomFor(f, 1, true).Limit == 0
	args := map[string]any{"sessions": 1, "money": money}
	if !money && factoryd.HumanRefusal(f, cases.Resolution{Action: cases.ActExtend, Args: args}) != "" &&
		factoryd.HumanRefusal(f, cases.Resolution{Action: cases.ActExtend, Args: map[string]any{"sessions": 1}}) == "" {
		// the room fails for the money the words may not give
		return nil, false, refuse(http.StatusConflict, "Words alone give no money past the spend limit, so this card still cannot open a session. Press "+
			cases.AnswerWords(cases.ActExtend)+" on the card to raise the limit and add the money.")
	}
	return args, true, nil
}

// doExtend gives card id the room an extend's args ask for, its count
// and its money, with the guard of a press's readout, through Act on any
// live agent card: the answer on its live case at a stop, room ahead of
// time on a card waiting on none. On a case the note, or when none the
// room in words, is the answer Act has posted as the human's comment. The
// text names the raises Act applied.
func (c *Console) doExtend(ctx context.Context, a actor, id string, args map[string]any, note string) (string, error) {
	res := cases.Resolution{Action: cases.ActExtend, Args: args}
	res.Note = cmp.Or(strings.TrimSpace(note), res.Sentence())
	t, err := c.cardIn(ctx, a, id)
	if err != nil {
		return "", err
	}
	if err := c.extendCheck(ctx, t, res.Note); err != nil {
		return "", err
	}
	k, err := c.liveCase(ctx, t)
	if err != nil {
		return "", err
	}
	out, err := c.actOn(ctx, a, t, k.ID, res, c.posting(a, t, res))
	if err != nil {
		return "", err
	}
	text := out.Text
	for _, did := range out.Did {
		if did.Action == cases.ActExtend && did.Result != "" && !out.Proposed {
			text += " " + did.Result
		}
	}
	return text, nil
}

// extendCheck is the check of room for card t with note, before Act
// judges the room on its table: a note of an answer's bound, on a live
// agent card (extendable).
func (c *Console) extendCheck(ctx context.Context, t kernel.Task, note string) error {
	if err := textFits("a note", note); err != nil {
		return err
	}
	if !extendable(t) {
		return wrongState(t, c.capFactsOf(ctx, t), "a live card to give room")
	}
	return nil
}

// extendable: t is an agent card in a status short of its end, with an
// issue or without: the plan's test-writing card has none.
func extendable(t kernel.Task) bool {
	return t.Kind == "agent" && slices.Contains([]string{"queued", "waiting-deps", "running", "in-review", "waiting-human", "waiting-poster", "waiting-image"}, t.Status)
}

// choiceCard tells a human card factoryd asks on whose choices act: the
// chain stall card, the failed roll card and the held-production ask.
func choiceCard(t kernel.Task) bool {
	return t.Source == kernel.SourceChainStall || t.Source == kernel.SourceRollFailed || t.Source == kernel.SourceProductionHeld
}

// doHumanAnswer answers human card t with the choice value or text names,
// one of its question's own, the answer tool's continue naming none, and
// once the choice's work went through resolves the card's case through Act
// with the value; a hand-back goes to
// Act with the human's words as its note. The stall card's
// act on the card's own commit: re-run again re-runs the head's stuck runs
// and keeps the card waiting, nothing posted; check again closes the card
// and lets the watch run on; dismiss dismisses the stall until the head
// changes and closes the card. A head that moved on from the card's
// commit, or concluded, refuses the re-run and the dismissal with its own
// line; check again closes the card all the same. The failed roll card's
// retry resets the failed rolls and closes the card as factoryd's own; the
// roller's next poll files the new roll. park and keep waiting record the
// answer on the case, which stays open, nothing posted, and the card keeps
// its wait; go hands the card to the factory; every other choice
// closes the card on its label and the note beside it. The held-production ask's Deploy anyway is
// Act's deploy_now, which the chat's agent may press too; its replans are
// phase 4's doReplan of the plan the value names, and the card closes once
// factoryd accepted. A factory pull request's card merges or closes its
// pull request as the human, the reason commented, and the pull request's
// end ends the card. Words that
// name no choice are the human's comment on a card that is no choice
// card, a note on its case, the card still waiting; on a choice card they
// are refused with the choices, as is a value the question does not offer.
func (c *Console) doHumanAnswer(ctx context.Context, a actor, t kernel.Task, text, value string, typed *cases.Resolution) (string, error) {
	if value == cases.ActHandBack {
		return c.answerCard(ctx, a, t, cases.Resolution{Action: value, Note: text})
	}
	bt, _, err := c.cfg.Tasks.BoardTask(ctx, t.ID)
	if err != nil {
		return "", err
	}
	q := bt.Question
	if q == nil {
		q = &cases.HumanQuestion{}
	}
	if value == "" || value == cases.ActContinue {
		value = q.ChoiceValue(text)
	}
	label := q.ChoiceLabel(value)
	k, err := c.liveCase(ctx, t)
	if err != nil {
		return "", err
	}
	if label == "" && value != "" {
		// an alert's choices follow the other open cards, past those its ask stored
		takes, humans, err := c.cfg.RungTwoChoices(ctx, k.ID)
		if err != nil {
			log.Printf("console: the choices of case %d: %v", k.ID, err)
			return "", refuse(http.StatusServiceUnavailable, "The card's choices could not be read, so nothing was answered. Try again.")
		}
		label = (&cases.HumanQuestion{Choices: slices.Concat(takes, humans)}).ChoiceLabel(value)
	}
	if label == "" && value == "" && text == "" {
		return "", refuse(http.StatusBadRequest, fmt.Sprintf("Answer card %s with one of its choices: %s. A remark goes on the issue.", cardRef(a, t), strings.Join(q.Labels(), ", ")))
	}
	// the note beside the choice stands after its label
	said, beside := label, ""
	if text != "" && q.ChoiceValue(text) == "" {
		said, beside = strings.TrimPrefix(label+". "+text, ". "), text
	}
	chosen := cases.Resolution{Action: value, Note: said}
	if typed != nil {
		chosen.Args = typed.Args // Act refuses what a choice does not take
	}
	// the choice's work runs inside Act, which accepts the answer first and
	// runs nothing for one it refuses or leaves to the human as a proposal
	var note string
	var work func(context.Context) (int64, error)
	closing := func(ctx context.Context) (int64, error) {
		var posted int64
		var err error
		note, posted, err = c.closeHumanCard(ctx, a, t, said)
		return posted, err
	}
	res, post, thaws := chosen, (func(context.Context) (int64, error))(nil), false
	var gone factoryd.ErrStallGone
	answer, target := cases.ChoiceTarget(value)
	switch {
	case label == "" && value == "":
		res, note = cases.Resolution{Action: cases.ActNote, Note: text}, fmt.Sprintf("Commented on %s; the card keeps waiting.", cardRef(a, t))
		work = func(ctx context.Context) (int64, error) {
			var posted int64
			if err := c.comment(ctx, a, t, text, &posted); err != nil {
				return 0, &forgejoRefusal{what: "post the comment", err: err}
			}
			return posted, nil
		}
	case value == cases.ActRetry && t.Source == kernel.SourceFreezeCard:
		// Act presses the retry switch, which closes the freeze card itself
		thaws = true
	case !choiceCard(t) && slices.Contains([]string{cases.AnswerDismiss, cases.AnswerRetryRoll, cases.AnswerCheckAgain}, value):
		work = closing
	case t.Source == kernel.SourceProductionHeld && isReplanChoice(value):
		plan, takeOff, _ := roll.ReplanChoice(value)
		work = func(ctx context.Context) (int64, error) {
			var posted int64
			var err error
			note, posted, err = c.answerHoldReplan(ctx, a, t, plan, takeOff, said, beside)
			return posted, err
		}
	case value == cases.ActSuccessor && t.Source == kernel.SourceStillRed:
		// Act files the repair card, the human's words its note
		if q.ChoiceValue(text) != "" {
			text = ""
		}
		res.Note = text
	case value == cases.ActDeployNow:
		if err := c.admit(ctx, accessTable["POST /projects/{name}/deploy-now"], a, t.Repository, ""); err != nil {
			return "", err
		}
		switch _, ok, err := c.projectAt(ctx, t.Repository); {
		case err != nil:
			log.Printf("console: the projects: %v", err)
			return "", refuse(http.StatusInternalServerError, "cannot read the projects")
		case !ok:
			return "", refuse(http.StatusNotFound, "There is no project of "+t.Repository+".")
		}
	case value == cases.AnswerDismiss:
		work = func(ctx context.Context) (int64, error) {
			switch err := c.cfg.DismissStall(ctx, t.Repository, t.SHA, a.approver()); {
			case errors.As(err, &gone):
				return 0, refuse(http.StatusConflict, fmt.Sprintf("Card %s: %s.", cardRef(a, t), gone))
			case err != nil:
				log.Printf("console: %s dismisses the stall of %s: %v", a.who(), t.Repository, err)
				return 0, refuse(http.StatusInternalServerError, "The stall could not be dismissed: "+errText(err)+". Try again in a moment.")
			}
			return closing(ctx)
		}
	case value == cases.AnswerRetryRoll:
		work = func(ctx context.Context) (int64, error) {
			if err := c.cfg.RetryRoll(ctx, t); err != nil {
				log.Printf("console: %s retries the roll of %s: %v", a.who(), t.Repository, scrubText(err.Error()))
				return 0, refuse(http.StatusInternalServerError, "The roll's retry failed: "+errText(err)+". Try again in a moment.")
			}
			return 0, nil
		}
		note = fmt.Sprintf("Answered %s: the failed rolls are reset, the card is closed and the roller starts the roll again.", cardRef(a, t))
	case value == cases.AnswerFundChat:
		// the raise is the work; the choice itself takes no args in Act
		eur, _ := res.Args["eur"].(float64)
		res.Args = nil
		if err := c.admit(ctx, accessTable["POST /projects/{name}/chat/fund"], a, t.Repository, ""); err != nil {
			return "", err
		}
		p, ok, err := c.projectAt(ctx, t.Repository)
		switch {
		case err != nil:
			log.Printf("console: the projects: %v", err)
			return "", refuse(http.StatusInternalServerError, "cannot read the projects")
		case !ok:
			return "", refuse(http.StatusNotFound, "There is no project of "+t.Repository+".")
		}
		work = func(ctx context.Context) (int64, error) {
			if _, _, err := c.doChatFund(ctx, a, p.Name, eur, label, ""); err != nil {
				return 0, err
			}
			return closing(ctx)
		}
	case t.PRNumber != 0 && (value == cases.ActApproveMerge || value == cases.ActDenyMerge):
		repo, err := kernel.SplitRepo(t.Repository)
		if err != nil {
			return "", refuse(http.StatusInternalServerError, "the task names no repository")
		}
		head, _ := res.Args["head"].(string)
		res.Args = nil // the head is the merge's own; the choice takes no args in Act
		if value == cases.ActApproveMerge {
			// the head check runs once Act took the press, so the chat hears Act's rule first
			work = func(ctx context.Context) (int64, error) {
				class, err := c.pullClass(ctx, a, repo, t.PRNumber)
				if err != nil {
					return 0, &forgejoRefusal{what: fmt.Sprintf("read the files of pull request #%d", t.PRNumber), err: err}
				}
				if err := c.approvesMerge(ctx, a, t.Repository, class, t.PRNumber); err != nil {
					return 0, err
				}
				return 0, c.mergeRead(ctx, a, repo, t.PRNumber, head)
			}
			note = fmt.Sprintf("Merged %s of pull request #%d. The card ends with it.", textutil.ShortSHA(head), t.PRNumber)
			break
		}
		if text == label || strings.TrimSpace(text) == "" {
			return "", refuse(http.StatusBadRequest, "Your reason is empty: why the change should not land.")
		}
		res.Note, res.Args = text, nil
		work = func(ctx context.Context) (int64, error) { return 0, c.rejectPull(ctx, a, repo, t.PRNumber, text) }
		note = fmt.Sprintf("Closed pull request #%d with your reason. The card ends with it.", t.PRNumber)
	case value == factoryd.AnswerClose:
		if q.ChoiceValue(text) != "" {
			text = "" // End the card posts the human's own words, never a choice's label
		}
		res.Note = text
		work = func(ctx context.Context) (int64, error) {
			var posted int64
			var err error
			note, posted, err = c.closeHumanCard(ctx, a, t, text)
			return posted, err
		}
	case value == cases.AnswerPark || value == factoryd.AnswerKeepWaiting:
		note = fmt.Sprintf("The ask is settled: the card keeps waiting; nothing was posted on %s.", cardRef(a, t))
	case answer == cases.AnswerGo:
		to := factoryd.Handover{Project: target, Note: beside, Agent: a.decider == "agent", Files: factoryd.ChoiceFiles(res), Analysis: k.Facts[factoryd.AnalysisFact] != nil}
		// the agent card is filed with the hand-over: a client that leaves now must not leave the old card waiting
		var stop context.CancelFunc
		ctx, stop = tailContext(ctx)
		defer stop()
		work = func(ctx context.Context) (int64, error) {
			var posted int64
			var err error
			note, posted, err = c.goWork(ctx, a, t, to)
			return posted, err
		}
	default:
		work = closing // check again, close, any other choice
	}
	out, err := c.actOnWork(ctx, a, t, k.ID, res, post, work)
	if err != nil {
		return "", err
	}
	if out.Proposed || out.Slept || value == cases.ActDeployNow || thaws || value == cases.ActSuccessor && t.Source == kernel.SourceStillRed {
		return out.Text, nil
	}
	return note, nil
}

// mergeRead merges pull request number of repo as a at head, the head a
// read; no head, or a head that moved since, is refused, the latter with
// the head it moved to.
func (c *Console) mergeRead(ctx context.Context, a actor, repo kernel.Repo, number int64, head string) error {
	if head == "" {
		return refuse(http.StatusBadRequest, fmt.Sprintf("Merge it names no head of pull request #%d: open the card, read the change, then press Merge it.", number))
	}
	err := c.mergePull(ctx, a.s, repo, number, head)
	if err == nil {
		return nil
	}
	if now, rerr := c.pullHead(ctx, a.s, repo, number); rerr == nil && now != head {
		return refuse(http.StatusConflict, fmt.Sprintf("Pull request #%d moved to %s after you read it: read it again, then press Merge it.", number, textutil.ShortSHA(now)))
	}
	return &forgejoRefusal{what: fmt.Sprintf("merge pull request #%d", number), err: err}
}

// isReplanChoice says choice value names a replan.
func isReplanChoice(value string) bool {
	_, _, ok := roll.ReplanChoice(value)
	return ok
}

// answerHoldReplan replans plan on the held-production ask t's answer,
// off main when takeOff, with beside, the note, for the planner, then
// closes the ask on said. A refusal closes nothing. A close that fails
// after the replan went through is named in the note, not answered as an
// error: a retry would meet ErrNoReplan. The note ends with factoryd's own
// answer, which says what happens next.
func (c *Console) answerHoldReplan(ctx context.Context, a actor, t kernel.Task, plan string, takeOff bool, said, beside string) (string, int64, error) {
	if err := c.admit(ctx, accessTable["replan"], a, t.Repository, "card "+cardRef(a, t)); err != nil {
		return "", 0, err
	}
	pt, err := c.cardIn(ctx, a, plan)
	if err != nil {
		return "", 0, err
	}
	why := fmt.Sprintf("Chosen on #%d, the ask about held production.", t.IssueNumber)
	if beside != "" {
		why += " " + beside
	}
	next, err := c.doReplan(ctx, a, plan, why, takeOff)
	if err != nil {
		return "", 0, err
	}
	what, closed := fmt.Sprintf("Replanning plan #%d on top", pt.IssueNumber), fmt.Sprintf("#%d is closed", t.IssueNumber)
	if takeOff {
		what = fmt.Sprintf("Taking plan #%d off main and replanning", pt.IssueNumber)
	}
	_, posted, err := c.closeIssue(ctx, a, t, said)
	if err != nil {
		log.Printf("console: %s replanned %s on the ask %s, which stays open: %v", a.who(), plan, t.ID, err)
		closed = fmt.Sprintf("#%d could not be closed, close it by hand", t.IssueNumber)
	}
	return fmt.Sprintf("%s; %s. %s", what, closed, next), posted, nil
}

// answerInChatNote is doAnswerValue's note when the human's own words
// went to the chat: the answer route reads it and lands the human there.
const answerInChatNote = "The words are in the project chat; the agent answers there."

// noCase refuses an answer on a card that waits on a human with no live
// case: a run from before the cases' heal.
const noCase = "this card waits with no open ask: the factory opens one within a minute"

// foundStep is how a's turn passes what it found to a human: a case's wake
// hands its case up, any other turn records it beside the card's ask.
func (a actor) foundStep() string {
	if a.caseWake() {
		return "hand the case up with `" + plans.Door(true) + "`, with what you found."
	}
	return "record what you found with `" + plans.Door(false) + "`."
}

// caseWake says a's turn is the Waker's wake on a case, rung 2's own turn:
// not the human's thread, which a refill's resume and a retry also run as a
// wake.
func (a actor) caseWake() bool {
	return a.wake && a.birth == kernel.EventCaseClimbed
}

// rung is the rung a answers on: the agent's own decision, unconfirmed, is
// rung 2, a human's rung 3.
func (a actor) rung() int {
	if a.decider == "agent" {
		return 2
	}
	return 3
}

// newestCase is the case an answer on card t ends (NewestAskCase); none
// (ID 0) when it has none.
func (c *Console) newestCase(ctx context.Context, t kernel.Task) (cases.Case, error) {
	k, err := c.cfg.NewestAskCase(ctx, t.ID)
	if err != nil {
		log.Printf("console: the cases of %s: %v", t.ID, err)
		return cases.Case{}, refuse(http.StatusServiceUnavailable, "The card's asks could not be read, so nothing was answered. Try again.")
	}
	return k, nil
}

// liveCase is newestCase, a card waiting on a human with none refused
// (noCase).
func (c *Console) liveCase(ctx context.Context, t kernel.Task) (cases.Case, error) {
	k, err := c.newestCase(ctx, t)
	if err == nil && k.ID == 0 && t.Status == "waiting-human" {
		err = refuse(http.StatusConflict, noCase)
	}
	return k, err
}

// answerCard answers card t's live case with res through Act, res's note
// posted as a's comment once the answer ends the case.
func (c *Console) answerCard(ctx context.Context, a actor, t kernel.Task, res cases.Resolution) (string, error) {
	k, err := c.liveCase(ctx, t)
	if err != nil {
		return "", err
	}
	if factoryd.IsBoardAction(res.Action) {
		return c.boardAct(ctx, a, t, k, res)
	}
	out, err := c.actOn(ctx, a, t, k.ID, res, c.posting(a, t, res))
	if err != nil {
		return "", err
	}
	return out.Text, nil
}

// posting is the Post that posts a's answer res on card t as a's own
// comment, the one a run from before the cases gate wakes on, as it wakes
// on no comment of factoryd's: res's words, else its sentence. A close
// with no words posts none: its issue's close ends that run. A card with
// no issue (a report card) posts none: the case's resolution carries the
// words to its run.
func (c *Console) posting(a actor, t kernel.Task, res cases.Resolution) func(context.Context) (int64, error) {
	text := res.Note
	if strings.TrimSpace(text) == "" {
		if res.Action == cases.ActClose {
			return nil
		}
		text = res.Sentence()
	}
	if t.IssueNumber == 0 {
		return nil
	}
	return func(ctx context.Context) (int64, error) {
		var posted int64
		if err := c.comment(ctx, a, t, text, &posted); err != nil {
			return 0, &forgejoRefusal{what: "post the answer", err: err}
		}
		return posted, nil
	}
}

// actOn answers card t's case caseID (0 for none) with res through Act
// (callAct), its failure as the human reads it (actErr).
func (c *Console) actOn(ctx context.Context, a actor, t kernel.Task, caseID int64, res cases.Resolution, post func(context.Context) (int64, error)) (factoryd.ActResult, error) {
	return c.actOnWork(ctx, a, t, caseID, res, post, nil)
}

// actOnWork is actOn with the work of a human card's choice, which Act runs
// once it accepts the answer (ActInput.Work).
func (c *Console) actOnWork(ctx context.Context, a actor, t kernel.Task, caseID int64, res cases.Resolution, post, work func(context.Context) (int64, error)) (factoryd.ActResult, error) {
	out, err := c.callActWork(ctx, a, t, caseID, res, post, work)
	return out, c.actErr(ctx, a, t, res, err)
}

// callActWork answers card t's case caseID (0 for none) with res through
// Act, as a's user on a's rung, the rows carrying a's chat detail and
// token, post the answer's comment (nil for none) and work a board
// action's work. Every door to Act passes here, so a human's answer meets
// approverRules here, and room a human gives beside another action is an
// approver's. Act's own errors come back as they are.
func (c *Console) callActWork(ctx context.Context, a actor, t kernel.Task, caseID int64, res cases.Resolution, post, work func(context.Context) (int64, error)) (factoryd.ActResult, error) {
	rule, ok := approverRules[res.Action]
	if !ok && res.Room != nil {
		rule, ok = approverRules[cases.ActExtend], true
	}
	if res.Action == cases.ActRetry {
		rule = retryRule(t)
	}
	if ok && a.rung() == 3 {
		if err := c.admit(ctx, rule, a, t.Repository, "card "+cardRef(a, t)); err != nil {
			return factoryd.ActResult{}, err
		}
	}
	if res.Action == cases.ActRetry {
		if err := c.admit(ctx, rule, a, t.Repository, "card "+cardRef(a, t)); err != nil {
			return factoryd.ActResult{}, err
		}
	}
	in := factoryd.ActInput{TaskID: t.ID, CaseID: caseID, By: a.approver(), Via: a.via, Rung: a.rung(), Res: res, Post: post, Work: work, Refutations: a.refutations, Hold: a.hold, Chat: a.rung() == 2 && !a.caseWake(),
		Detail: stamped(ctx, c.eventOf(a, t.Repository, t.ID, t.IssueNumber, kernel.EventQuestionAnswered, nil)).Detail}
	if in.Rung == 2 && a.reads != nil {
		in.Read = a.reads()
	}
	out, err := c.cfg.Act(ctx, in)
	if err == nil && (out.Proposed || out.Held) && a.proposed != nil {
		*a.proposed = true
	}
	if err == nil && out.Held && a.held != nil {
		*a.held = true
	}
	if err == nil && !out.Proposed && !out.Held {
		c.actIntent(ctx, a, t, res)
	}
	if err == nil {
		log.Printf("console: %s answered %s with %s on rung %d via %s", a.who(), t.ID, res.Action, in.Rung, a.via)
	}
	return out, err
}

// actIntent adds the note of a's answer res on card t to the intent of
// the plan it is addressed to: an answer on an ask of the plan's own
// card, or a replan, which sends the plan of a plan's card back.
func (c *Console) actIntent(ctx context.Context, a actor, t kernel.Task, res cases.Resolution) {
	kind := plans.IntentAnswer
	if res.Action == cases.ActReplan || res.Action == cases.ActHandBack {
		kind = plans.IntentComment
		if g := gateresults.GroupOf(t); g != t.ID {
			var err error
			if t, err = c.cardIn(ctx, a, g); err != nil {
				log.Printf("console: the intent of the replan note by %s: plan %s: %v", a.who(), g, err)
				return
			}
		}
	}
	c.planIntent(ctx, a, t, kind, res.Note, c.doorRef("case"))
}

// actErr is Act's failure of a's answer res on card t as the human reads
// it: Act's refusal, an answer on a case that ended and a retry factoryd
// refuses are a 409 with their words, a spend limit the room's money
// passes since the room was worked out asks for the room again, and any
// other failure is logged and answers a 500 that names the log. A console
// refusal goes as it is.
func (c *Console) actErr(ctx context.Context, a actor, t kernel.Task, res cases.Resolution, err error) error {
	var no *refusal
	var refused factoryd.ErrActRefused
	var ended factoryd.ErrCaseEnded
	var noRetry factoryd.ErrNoRetry
	var capped *factoryd.CardCapError
	var part *factoryd.PartialPressError
	var fj *forgejoRefusal
	switch {
	case err == nil:
		return nil
	case errors.As(err, &no), errors.As(err, &fj):
		return err
	case errors.As(err, &ended):
		next := "Reload the board: the card shows what it waits on now."
		if t.Kind == "human" {
			next = fmt.Sprintf("Card #%d has no open ask, so a new answer goes on the issue or on a new card.", t.IssueNumber)
		}
		return &timedRefusal{&refusal{http.StatusConflict, err.Error() + ". " + next}, ended.Moments()}
	case errors.As(err, &refused), errors.As(err, &noRetry):
		return refuse(http.StatusConflict, err.Error())
	case errors.As(err, &capped):
		return refuse(http.StatusConflict, fmt.Sprintf("Card %s holds %s EUR now, more than when its room was worked out, so the room's money passes its spend limit. Give the room again: its raises follow the card as it is now.",
			cardRef(a, t), textutil.EUR(capped.Budget)))
	case errors.As(err, &part):
		log.Printf("console: %s answers %s with %s: %v", a.who(), t.ID, res.Action, err)
		return partialPress(part)
	case errors.Is(err, kernel.ErrNotFound):
		return refuse(http.StatusNotFound, "There is no card "+t.ID+" in this project.")
	}
	log.Printf("console: %s answers %s with %s: %v", a.who(), t.ID, res.Action, err)
	if res.Action == cases.ActRetry && t.Source == kernel.SourceFreezeCard {
		return refuse(http.StatusInternalServerError, "The freeze could not be ended: "+errText(err)+". Press Retry now again, or wait for the reset on the card.")
	}
	return refuse(http.StatusInternalServerError, "The answer failed: "+errText(err)+". Reload the board and press the button again.")
}

// textFits refuses an answer or a note the sessions would get cut: each
// reaches them as at most factoryd.MaxAnswer bytes, so a longer one is
// refused here, where its author sees why, and the issue never holds more
// than the sessions read. what names the text: "an answer", "a note".
func textFits(what, text string) error {
	if text == "" || len(text) > activityio.MaxAnswer {
		_, noun, _ := strings.Cut(what, " ")
		return refuse(http.StatusBadRequest, textLength(noun, "Write "+what+".", len(text), activityio.MaxAnswer, "bytes"))
	}
	return nil
}

// doChatFund raises the project's chat task's monthly budget by eur, from
// before to after: the approver's answer to the chat's budget stop, or a
// raise before the money runs out. One store transaction raises
// budget_eur, and the event row is the raise's audit trail as a card's
// is. Every turn the stop ended then goes on (resumeStopped), thread
// skip's aside (a thread key, "" for none). The next month's chat task
// starts at the policy's monthly budget again, so the raise is this
// month's alone.
func (c *Console) doChatFund(ctx context.Context, a actor, name string, eur float64, note, skip string) (from, to float64, err error) {
	note = strings.TrimSpace(note)
	switch {
	case !(eur > 0) || math.IsNaN(eur) || math.IsInf(eur, 0):
		return 0, 0, refuse(http.StatusBadRequest, "Give an amount in EUR above zero.")
	}
	if err := textFits("a reason", note); err != nil {
		return 0, 0, err
	}
	p, ok, err := c.projectOf(ctx, name)
	switch {
	case err != nil:
		log.Printf("console: the projects: %v", err)
		return 0, 0, refuse(http.StatusInternalServerError, "cannot read the projects")
	case !ok:
		return 0, 0, refuse(http.StatusNotFound, "There is no project "+name+".")
	}
	t, ok, err := c.cfg.Tasks.Task(ctx, factoryd.ChatTaskID(p.Name, p.CreatedAt, time.Now()))
	switch {
	case err != nil:
		log.Printf("console: %s funds the chat of %s: %v", a.who(), p.Repository, err)
		return 0, 0, refuse(http.StatusInternalServerError, "cannot read the chat task")
	case !ok || t.Kind != kernel.KindChat || t.Status != "running":
		return 0, 0, refuse(http.StatusConflict, "the project's chat has spent no budget: its task starts with the chat's first turn of the month")
	}
	from, to, err = c.cfg.Tasks.RaiseTaskBudget(ctx, t.ID, eur)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return 0, 0, refuse(http.StatusNotFound, "There is no project "+name+".")
	case err != nil:
		log.Printf("console: %s funds the chat of %s: %v", a.who(), p.Repository, err)
		return 0, 0, refuse(http.StatusInternalServerError, "The budget could not be raised: "+errText(err)+". Try again in a moment.")
	}
	log.Printf("console: %s raised the chat of %s's budget by %s EUR (%s to %s) via %s: %s", a.who(), p.Repository, textutil.EUR(eur), textutil.EUR(from), textutil.EUR(to), a.via, note)
	c.record(ctx, a, p.Repository, t.ID, 0, kernel.EventChatFunded,
		map[string]any{"from_eur": from, "to_eur": to, "amount_eur": eur, "reason": note})
	c.resumeStopped(metrics.Detached(ctx), p, skip)
	return from, to, nil
}

// doClose closes card id as the human, its note commented first when
// given (closeIssue); a failed card closes too. A plan at rest (done,
// failed or closed) closes through closePlan: the note becomes the reason
// of each open criterion's waiver. A
// card waiting on a live case closes through Act: an agent card's Act
// closes its issue as factoryd's recorded close and has the note posted
// after it as the human's, and a human card's close resolves its case once
// its own close went through (choiceDone). A human card waiting with no
// case is refused (noCase): its close goes through Act, which records that
// it ends closed.
func (c *Console) doClose(ctx context.Context, a actor, id, note string) (string, error) {
	note = strings.TrimSpace(note)
	t, err := c.cardIn(ctx, a, id)
	if err != nil {
		return "", err
	}
	if err := c.closeCheck(ctx, a, t, note); err != nil {
		return "", err
	}
	if plans.ClosablePlan(t) {
		return c.closePlan(ctx, a, t, note)
	}
	newest := c.newestCase
	if t.Kind == "human" {
		// a human card ends through Act, which records how it ends
		newest = c.liveCase
	}
	k, err := newest(ctx, t)
	if err != nil {
		return "", err
	}
	closing := cases.Resolution{Action: cases.ActClose, Note: note}
	if k.ID != 0 && t.Kind != "human" {
		out, err := c.actOn(ctx, a, t, k.ID, closing, c.posting(a, t, closing))
		if err != nil {
			return "", err
		}
		return out.Text, nil
	}
	if k.ID == 0 {
		said, _, err := c.closeIssue(ctx, a, t, note)
		return said, err
	}
	var said string
	out, err := c.actOnWork(ctx, a, t, k.ID, closing, nil, func(ctx context.Context) (int64, error) {
		var posted int64
		var err error
		said, posted, err = c.closeHumanCard(ctx, a, t, note)
		return posted, err
	})
	if err != nil {
		return "", err
	}
	return cmp.Or(said, out.Text), nil
}

// closeCheck is the check of a's close of card t with note: up to 64
// KiB; a plan at rest by factoryd's check of the close (CheckClosePlan);
// a criteria card only once its pull request merged, as the merge records
// the plan's criteria verdicts; a card not ended, a failed one aside; and
// no agent's close of a card a human holds (agentOnHeld).
func (c *Console) closeCheck(ctx context.Context, a actor, t kernel.Task, note string) error {
	note = strings.TrimSpace(note)
	if len(note) > 64<<10 {
		return refuse(http.StatusBadRequest, "a note of up to 64 KiB")
	}
	if plans.ClosablePlan(t) {
		return c.planCloseCheck(ctx, a, t, note)
	}
	if kernel.IsPlanCard(t) && t.PlanKey != "" && t.PRNumber != 0 &&
		t.MergeCommit == "" && !kernel.Final(t.Status) {
		_, p, ok, err := c.planTable(ctx, t.Parent, 0)
		if err != nil {
			return err
		}
		if ok && len(p.Criteria) > 0 {
			return refuse(http.StatusConflict, fmt.Sprintf("Card #%d's pull request is open and unmerged: the merge records the plan's criteria, so the card stays open until it has merged.", t.IssueNumber))
		}
	}
	if kernel.Final(t.Status) && t.Status != "failed" {
		return refuse(http.StatusConflict, fmt.Sprintf("Card #%d %s, so there is nothing to close: %s.", t.IssueNumber, cardfaces.StatusMeaning(t.Status), fitting(t, capFacts{})))
	}
	return c.agentOnHeld(ctx, a, t, "close")
}

// planCloseCheck is factoryd's check of a's Close of plan t with note,
// which writes nothing (CheckClosePlan).
func (c *Console) planCloseCheck(ctx context.Context, a actor, t kernel.Task, note string) error {
	if err := c.cfg.CheckClosePlan(ctx, t.ID, a.approver(), note, c.isApprover(ctx, a.approver(), t.Repository)); err != nil {
		return c.planCloseRefusal(ctx, a, t, err)
	}
	return nil
}

// closePlan closes plan t at rest as a, once its check passed
// (planCloseCheck), so a refused Close changes nothing: the issue's own
// dependencies come off
// (freeForClose), as Forgejo refuses to close over them; then factoryd
// waives every open criterion with the note as the reason, ends the plan's
// criteria asks and records plan_closed, in one
// write, an approver's act as the waive press is; then the issue hears the
// closing words and closes as a, so the card ends closed. An issue close
// that fails after the write is finished by the sweep.
func (c *Console) closePlan(ctx context.Context, a actor, t kernel.Task, note string) (string, error) {
	approver := c.isApprover(ctx, a.approver(), t.Repository)
	freed := ""
	if t.Status != "closed" {
		var err error
		if freed, err = c.freeForClose(ctx, a, t, ""); err != nil {
			return "", err
		}
	}
	n, words, merged, err := c.cfg.CloseHeldPlan(ctx, t.ID, a.approver(), note, approver)
	if err != nil {
		return "", c.planCloseRefusal(ctx, a, t, err)
	}
	if n > 0 {
		log.Printf("console: %s waived %d criteria of %s via %s", a.who(), n, t.ID, a.via)
		c.record(ctx, a, t.Repository, t.ID, t.IssueNumber, kernel.EventCriterionDecided, map[string]any{"criteria": n, "verb": "waived", "reason": note})
	}
	if t.IssueNumber != 0 {
		if err := c.commentOnce(ctx, a, t, words); err != nil {
			return "", &forgejoRefusal{what: "post the closing words", err: err}
		}
		if freed != "" {
			if err := c.comment(ctx, a, t, freed, nil); err != nil {
				return "", &forgejoRefusal{what: "post the removed dependencies", err: err}
			}
		}
	}
	if _, err := c.closeIssueNoted(ctx, a, t, words); err != nil {
		return "", err
	}
	card := "plan " + t.ID
	if t.IssueNumber != 0 {
		card = fmt.Sprintf("plan #%d", t.IssueNumber)
	}
	switch {
	case n > 0 && merged:
		return fmt.Sprintf("Closed %s: its open criteria are waived, and its merged cards stay on main.", card), nil
	case n > 0:
		return fmt.Sprintf("Closed %s: its open criteria are waived.", card), nil
	case merged:
		return fmt.Sprintf("Closed %s: its merged cards stay on main.", card), nil
	}
	return fmt.Sprintf("Closed %s.", card), nil
}

// planCloseRefusal is the refusal of a plan's Close that factoryd refused:
// it names the state and the action that fits.
func (c *Console) planCloseRefusal(ctx context.Context, a actor, t kernel.Task, err error) error {
	switch {
	case errors.Is(err, factoryd.ErrNotApprover) && a.decider == "agent":
		return refuse(http.StatusConflict, fmt.Sprintf("The factory agent waives no criteria: plan #%d has open criteria, and its Close waives each of them. Give the human the choice with ask, its press bound to close, or let them press Close on the plan's drawer.", t.IssueNumber))
	case errors.Is(err, factoryd.ErrNotApprover):
		return refuse(http.StatusForbidden, fmt.Sprintf("Only the approvers of project %s may close plan #%d while it has open criteria, because Close waives each of them: ask an approver to close it.", c.projectName(ctx, t.Repository), t.IssueNumber))
	case errors.Is(err, factoryd.ErrNoReason):
		return refuse(http.StatusBadRequest, fmt.Sprintf("Plan #%d has open criteria, and Close waives each with your note as the reason: write the note and close again.", t.IssueNumber))
	case errors.Is(err, factoryd.ErrNoteTooLong):
		return refuse(http.StatusBadRequest, fmt.Sprintf("The note of a plan's Close is at most %d bytes, as it becomes each waiver's reason: shorten it.", factoryd.MaxWaiverNote))
	case errors.Is(err, factoryd.ErrPlanClosed):
		return refuse(http.StatusConflict, fmt.Sprintf("Plan #%d is closed already: reload the board.", t.IssueNumber))
	case errors.Is(err, factoryd.ErrNotDonePlan):
		return refuse(http.StatusConflict, fmt.Sprintf("Plan #%d is no longer at rest, so Close no longer fits: reload the board.", t.IssueNumber))
	}
	log.Printf("console: %s closes plan %s: %v", a.who(), t.ID, err)
	text, _, _ := strings.Cut(errText(err), " (type: ")
	return refuse(http.StatusInternalServerError, "The plan could not be closed: "+text+". Reload the board and press Close again, or ask an approver.")
}

// closeIssue closes card t's issue as a, its note commented first when
// given, and answers the note's comment (0 for none): intake ends the card
// as on any writer's close. A card with no issue factoryd closes alone, its
// note on the row, and so a merged card: its merge closed its issue
// already, and closing a closed issue sends no webhook.
func (c *Console) closeIssue(ctx context.Context, a actor, t kernel.Task, note string) (string, int64, error) {
	return c.closeIssueOrdered(ctx, a, t, note, false)
}

// closeHumanCard is closeIssue for a human card's choice, which Act answers
// once the work went through: the issue closes first, so a close Forgejo
// refuses posts no note and the case stays at the human with its issue
// open. A note that then fails to post is logged, for the close stands.
func (c *Console) closeHumanCard(ctx context.Context, a actor, t kernel.Task, note string) (string, int64, error) {
	return c.closeIssueOrdered(ctx, a, t, note, true)
}

func (c *Console) closeIssueOrdered(ctx context.Context, a actor, t kernel.Task, note string, closeFirst bool) (string, int64, error) {
	var posted int64
	note, err := c.freeForClose(ctx, a, t, note)
	if err != nil {
		return "", 0, err
	}
	if closeFirst {
		said, err := c.closeIssueNoted(ctx, a, t, note)
		if err != nil {
			return "", 0, err
		}
		if t.IssueNumber != 0 && note != "" {
			if err := c.comment(ctx, a, t, note, &posted); err != nil {
				log.Printf("console: %s closed %s, and its note did not post: %v", a.who(), t.ID, err)
			}
		}
		return said, posted, nil
	}
	if t.IssueNumber != 0 && note != "" {
		if err := c.comment(ctx, a, t, note, &posted); err != nil {
			return "", 0, &forgejoRefusal{what: "post the note", err: err}
		}
	}
	said, err := c.closeIssueNoted(ctx, a, t, note)
	return said, posted, err
}

// commentOnce posts text on card t's issue as a unless a comment with that
// body stands already: whichever of the console and the sweep posts a
// plan's closing words first, the issue carries them once.
func (c *Console) commentOnce(ctx context.Context, a actor, t kernel.Task, text string) error {
	path, err := issuePath(t, "/comments")
	if err != nil {
		return err
	}
	var have []struct {
		Body string `json:"body"`
	}
	if err := c.as(ctx, a.s, http.MethodGet, path, nil, http.StatusOK, &have); err != nil {
		return err
	}
	if slices.ContainsFunc(have, func(h struct {
		Body string `json:"body"`
	}) bool {
		return h.Body == text
	}) {
		return nil
	}
	return c.comment(ctx, a, t, text, nil)
}

// closeIssueNoted is closeIssue after its note was posted: it records the
// close answer, closes the issue, or the card alone, and records note on
// the close. A close that fails deletes the close answer, so no later
// close reads it.
func (c *Console) closeIssueNoted(ctx context.Context, a actor, t kernel.Task, note string) (_ string, err error) {
	answer, err := c.cfg.RecordCloseAnswer(ctx, t.ID, a.approver(), note)
	if err != nil {
		log.Printf("console: %s closes %s: record the close answer: %v", a.who(), t.ID, err)
		return "", refuse(http.StatusInternalServerError, "The card could not be closed: its close answer was not recorded: "+errText(err)+". Press the button again.")
	}
	defer func() {
		if err == nil {
			return
		}
		if derr := c.cfg.DropCloseAnswer(metrics.Detached(ctx), answer); derr != nil {
			log.Printf("console: %s closes %s: delete the close answer of the failed close: %v", a.who(), t.ID, derr)
		}
	}()
	if t.IssueNumber == 0 || t.Status == "merged" {
		if err := c.cfg.CloseCard(ctx, t.ID, a.approver()); err != nil {
			log.Printf("console: %s closes %s: %v", a.who(), t.ID, err)
			return "", refuse(http.StatusConflict, "The card could not be closed: "+errText(err)+". Reload the board and press the button again.")
		}
		log.Printf("console: %s closed %s (%s, %s) via %s", a.who(), t.ID, t.Repository, t.Status, a.via)
		c.record(ctx, a, t.Repository, t.ID, t.IssueNumber, kernel.EventCardClosed, map[string]any{"note": note})
		if t.IssueNumber != 0 {
			return fmt.Sprintf("Closed #%d.", t.IssueNumber), nil
		}
		return "Closed card " + t.ID + ".", nil
	}
	if err := c.editIssue(ctx, a, t, map[string]string{"state": "closed"}, nil); err != nil {
		return "", &forgejoRefusal{what: "close the issue", err: err}
	}
	log.Printf("console: %s closed %s (%s#%d) via %s", a.who(), t.ID, t.Repository, t.IssueNumber, a.via)
	c.record(ctx, a, t.Repository, t.ID, t.IssueNumber, kernel.EventCardClosed, map[string]any{"note": note})
	return fmt.Sprintf("Closed #%d; factoryd ends the card.", t.IssueNumber), nil
}

// freeForClose removes the open dependencies card t's issue holds before
// its close (factoryd.DropOpenDependencies, through the human's session) and
// answers note with the sentence naming them added; a merged card or one
// without an issue is left as it is. A failed read or removal refuses the
// close. The note names what this call removed: a retry after a failed
// comment or a partly done removal does not name the edges gone before, and
// the issue's timeline in Forgejo shows each removal.
func (c *Console) freeForClose(ctx context.Context, a actor, t kernel.Task, note string) (string, error) {
	if t.IssueNumber == 0 || t.Status == "merged" {
		return note, nil
	}
	repo, err := kernel.SplitRepo(t.Repository)
	if err != nil {
		return "", err
	}
	poster, err := c.posterOf(ctx, a, t.Repository)
	if err != nil {
		return "", err
	}
	freed, err := factoryd.DropOpenDependencies(ctx, sessionEdges{c, poster}, repo, t.IssueNumber)
	if err != nil {
		return "", dependencyRefused(t, err)
	}
	if len(freed) == 0 {
		return note, nil
	}
	return strings.TrimSpace(note + "\n\n" + factoryd.NoLongerWaits(freed)), nil
}

// dependencyRefused is the refusal of a close whose dependency read or
// removal failed. A removal Forgejo refuses for good (a 4xx: no right to the
// edge, a cross-repository edge it will not touch) names the edge and the
// action that fits, as retrying changes nothing; any other failure is a
// Forgejo refusal to retry.
func dependencyRefused(t kernel.Task, err error) error {
	var dr *factoryd.DependencyRefusal
	if !errors.As(err, &dr) {
		return &forgejoRefusal{what: fmt.Sprintf("read the dependencies of #%d", t.IssueNumber), err: err}
	}
	edge := fmt.Sprintf("%s/%s#%d", dr.Dep.Repo.Owner, dr.Dep.Repo.Name, dr.Dep.Number)
	var ae *apiError
	if errors.As(dr.Err, &ae) && ae.status >= 400 && ae.status < 500 {
		return refuse(http.StatusBadGateway, fmt.Sprintf("Forgejo refused to remove #%d's dependency on %s: %s. Remove that dependency in Forgejo, then press Close again.",
			t.IssueNumber, edge, forgejoCause(dr.Err)))
	}
	return &forgejoRefusal{what: fmt.Sprintf("remove #%d's dependency on %s", t.IssueNumber, edge), err: dr.Err}
}

// sessionEdges is the actor's Forgejo session as factoryd.DependencyEdges.
type sessionEdges struct {
	c *Console
	a actor
}

func (e sessionEdges) IssueDependencies(ctx context.Context, owner, name string, number int64) ([]forge.IssueDependency, error) {
	got, err := forge.GetPages[struct {
		Number     int64  `json:"number"`
		State      string `json:"state"`
		Repository struct {
			Owner string `json:"owner"`
			Name  string `json:"name"`
		} `json:"repository"`
	}](ctx, e.c.userCall(e.a.s), fmt.Sprintf("/api/v1/repos/%s/%s/issues/%d/dependencies?", url.PathEscape(owner), url.PathEscape(name), number))
	if ae := (*apiError)(nil); errors.As(err, &ae) && ae.status == http.StatusNotFound {
		return nil, kernel.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	out := make([]forge.IssueDependency, len(got))
	for i, d := range got {
		out[i] = forge.IssueDependency{
			Repo:   kernel.Repo{Owner: cmp.Or(d.Repository.Owner, owner), Name: cmp.Or(d.Repository.Name, name)},
			Number: d.Number, State: d.State}
	}
	return out, nil
}

func (e sessionEdges) RemoveIssueDependency(ctx context.Context, repo kernel.Repo, number int64, dep forge.IssueDependency) error {
	path := fmt.Sprintf("/api/v1/repos/%s/%s/issues/%d/dependencies", url.PathEscape(repo.Owner), url.PathEscape(repo.Name), number)
	return e.c.as(ctx, e.a.s, http.MethodDelete, path, map[string]any{"owner": dep.Repo.Owner, "repo": dep.Repo.Name, "index": dep.Number}, anyStatus, nil)
}

// replanCheck is the check of a's replan of card t with note: a comment
// the planner reads, an off-main replan only on a rung that may take work
// off main, no agent's replan of a card a human holds, and what the rows
// of the card and its plan decide (factoryd.ReplanRefusal). The rest
// factoryd reads at the replan.
func (c *Console) replanCheck(ctx context.Context, a actor, t kernel.Task, note string, offMain bool) error {
	note = strings.TrimSpace(note)
	if len(note) > 64<<10 || strings.TrimSpace(factoryd.ReplanComment(note)) == "" {
		return refuse(http.StatusBadRequest, "A replan needs a comment saying why: the planner reads it.")
	}
	if why := factoryd.OffMainReplanRefusal(a.rung(), a.caseWake()); offMain && why != "" {
		return refuse(http.StatusConflict, why)
	}
	if err := c.agentOnHeld(ctx, a, t, "replan"); err != nil {
		return err
	}
	err := factoryd.ReplanRefusal(t)
	if err == nil && kernel.IsPlanCard(t) {
		var p kernel.Task
		if p, err = c.cardIn(ctx, a, t.Parent); err != nil {
			return err
		}
		err = factoryd.ReplanRefusal(p)
	}
	var no plans.ErrNoReplan
	if errors.As(err, &no) {
		return refuse(http.StatusConflict, no.Error())
	}
	return err
}

// doReplan sends card id, or the plan it belongs to, back to the planner
// for its decider (approver), note saying why; offMain takes the plan's
// merged cards off main first. Only once factoryd accepts does the note go
// on the issue of the card, or of the plan a child replans, as its decider,
// in the words the replan step holds: the plan loop knows that comment for
// the replan's own, not a writer's ask. factoryd carries the words, so a
// failed read or post is logged.
func (c *Console) doReplan(ctx context.Context, a actor, id, note string, offMain bool) (string, error) {
	note = strings.TrimSpace(note)
	t, err := c.cardIn(ctx, a, id)
	if err != nil {
		return "", err
	}
	if err := c.replanCheck(ctx, a, t, note, offMain); err != nil {
		return "", err
	}
	poster, err := c.posterOf(ctx, a, t.Repository)
	if err != nil {
		return "", err
	}
	said, err := c.cfg.Replan(ctx, t.ID, a.approver(), note, offMain)
	var no plans.ErrNoReplan
	switch {
	case errors.As(err, &no):
		return "", refuse(http.StatusConflict, no.Error())
	case err != nil:
		log.Printf("console: %s replans %s: %v", a.who(), t.ID, err)
		card := "Card " + t.ID
		if t.IssueNumber != 0 {
			card = fmt.Sprintf("Card #%d", t.IssueNumber)
		}
		return "", refuse(http.StatusInternalServerError, card+" could not go back to the planner: "+errText(err)+". Try again in a moment, then replan it again.")
	}
	comment := factoryd.ReplanComment(note)
	on := t
	if g := gateresults.GroupOf(t); g != t.ID {
		if on, err = c.cardIn(ctx, a, g); err != nil {
			log.Printf("console: %s replanned %s, its note not posted: plan %s: %v", a.who(), t.ID, g, err)
		}
	}
	if err == nil && on.IssueNumber != 0 {
		if err := c.comment(ctx, poster, on, comment, nil); err != nil {
			log.Printf("console: %s replanned %s, its note not posted on #%d: %v", a.who(), t.ID, on.IssueNumber, err)
		}
	}
	if err == nil {
		c.planIntent(ctx, a, on, plans.IntentComment, comment, c.doorRef("replan"))
	}
	log.Printf("console: %s replanned %s (%s#%d) via %s", a.who(), t.ID, t.Repository, t.IssueNumber, a.via)
	c.record(ctx, a, t.Repository, t.ID, t.IssueNumber, kernel.EventCardReplanned, map[string]any{"comment": comment})
	return said, nil
}

// comment posts text on t's issue as a's decider (posterOf); posted, when
// not nil, gets the comment's id.
func (c *Console) comment(ctx context.Context, a actor, t kernel.Task, text string, posted *int64) error {
	path, err := issuePath(t, "/comments")
	if err != nil {
		return err
	}
	if a, err = c.posterOf(ctx, a, t.Repository); err != nil {
		return err
	}
	var out struct {
		ID int64 `json:"id"`
	}
	if err := c.as(ctx, a.s, http.MethodPost, path, map[string]string{"body": text}, http.StatusCreated, &out); err != nil {
		return err
	}
	if posted != nil {
		*posted = out.ID
	}
	return nil
}

// editIssue patches card t's issue with fields as a's decider (posterOf);
// out takes the issue as Forgejo answers it.
func (c *Console) editIssue(ctx context.Context, a actor, t kernel.Task, fields map[string]string, out any) error {
	path, err := issuePath(t, "")
	if err != nil {
		return err
	}
	if a, err = c.posterOf(ctx, a, t.Repository); err != nil {
		return err
	}
	return c.as(ctx, a.s, http.MethodPatch, path, fields, http.StatusCreated, out)
}

// editCheck is the check of a's edit of card t's brief: the edit keeps
// the fields it changes, b is the brief it makes, and refs read the
// references it names. A title or a body changes only on a card with an
// issue and no running session, and the changed fields pass
// factoryd.CheckEdit.
func (c *Console) editCheck(ctx context.Context, a actor, t kernel.Task, edit brief.Text) (brief.Text, brief.Text, *cardRefs, error) {
	edit.Title, edit.Why, edit.Summary = strings.TrimSpace(edit.Title), strings.TrimSpace(edit.Why), strings.TrimSpace(edit.Summary)
	if strings.TrimSpace(edit.Body) == "" {
		edit.Body = ""
	}
	switch {
	case edit == brief.Text{}:
		return edit, edit, nil, refuse(http.StatusBadRequest, "Give a new title, why line, summary or body.")
	case len(edit.Body) > 64<<10:
		return edit, edit, nil, refuse(http.StatusBadRequest, "the description is longer than 64 KiB")
	}
	if edit.Title == brief.CardTitle(t) {
		edit.Title = ""
	}
	if edit.Why == t.Why {
		edit.Why = ""
	}
	if edit.Summary == t.Summary {
		edit.Summary = ""
	}
	if edit == (brief.Text{}) {
		return edit, edit, nil, refuse(http.StatusBadRequest, "The edit changes nothing: the title, the why line and the summary stand as they are.")
	}
	ref := t.ID
	if t.IssueNumber != 0 {
		ref = fmt.Sprintf("#%d", t.IssueNumber)
	}
	onIssue := edit.Title != "" || edit.Body != ""
	switch {
	case onIssue && t.Status == "running":
		return edit, edit, nil, stateRefusal{refuse(http.StatusConflict, "Card "+ref+" runs a session, which keeps the title and the body it started with. "+
			"Edit them after the session ends. The why line and the summary can change now.")}
	case onIssue && t.IssueNumber == 0:
		return edit, edit, nil, stateRefusal{refuse(http.StatusConflict, "The card has no issue yet.")}
	}
	b := brief.Text{Title: cmp.Or(edit.Title, brief.CardTitle(t)), Why: cmp.Or(edit.Why, t.Why),
		Summary: cmp.Or(edit.Summary, t.Summary), Body: edit.Body}
	refs := &cardRefs{ctx: ctx, c: c, a: a, t: t}
	refusals := brief.CheckEdit(b, edit, brief.JobOf(t), refs)
	if refs.err != nil {
		return edit, b, refs, refs.err
	}
	if len(refusals) > 0 {
		return edit, b, refs, refuse(http.StatusBadRequest, strings.Join(refusals, " "))
	}
	return edit, b, refs, nil
}

// doEdit edits card id's brief as its decider: the title and the body on
// its issue, which make the card's objective as intake builds it, and the
// why line and the summary on the card and in the issue's mirror. An empty field keeps its value,
// and so does a field as it stands, so a title as it stands edits no
// issue. The fields the edit changes pass factoryd.CheckEdit first: its
// refusals come back whole, so the writer corrects itself, and a field
// the edit leaves is not checked again. The brief's unchecked mark goes
// once the whole brief passes. The next session's brief reads the edit. A
// running session keeps the title and the body it started with, so a
// running card refuses an edit of them, and takes a why line and a
// summary.
func (c *Console) doEdit(ctx context.Context, a actor, id string, edit brief.Text) (string, error) {
	t, err := c.cardIn(ctx, a, id)
	if err != nil {
		return "", err
	}
	edit, b, refs, err := c.editCheck(ctx, a, t, edit)
	if err != nil {
		return "", err
	}
	ref := t.ID
	if t.IssueNumber != 0 {
		ref = fmt.Sprintf("#%d", t.IssueNumber)
	}
	onIssue := edit.Title != "" || edit.Body != ""
	job := brief.JobOf(t)
	unchecked := t.BriefUnchecked
	if unchecked {
		probe := refs.probe()
		unchecked = len(brief.Check(b, job, probe)) > 0 || probe.err != nil
	}
	detail := map[string]any{}
	// the issue mirrors the why line and the summary over its text
	// (factoryd.IssueText): a new one writes the mirror again
	remirror := t.IssueNumber != 0 && (edit.Why != "" || edit.Summary != "")
	if onIssue || remirror {
		fields := map[string]string{}
		if edit.Title != "" {
			fields["title"], detail["title"] = edit.Title, edit.Title
		}
		text := edit.Body
		if text != "" {
			detail["body_bytes"] = len(edit.Body)
		} else if remirror {
			path, err := issuePath(t, "")
			if err != nil {
				return "", err
			}
			var issue struct{ Body string }
			if err := c.as(ctx, a.s, http.MethodGet, path, nil, http.StatusOK, &issue); err != nil {
				return "", &forgejoRefusal{what: "read the issue", err: err}
			}
			_, _, text = brief.ParseIssueText(issue.Body)
		}
		if text != "" || remirror {
			fields["body"] = brief.IssueText(brief.Text{Why: b.Why, Summary: b.Summary, Body: text})
		}
		var issue struct{ Title, Body string }
		if err := c.editIssue(ctx, a, t, fields, &issue); err != nil {
			return "", &forgejoRefusal{what: "edit the issue", err: err}
		}
		if _, _, text = brief.ParseIssueText(issue.Body); onIssue {
			if err := c.cfg.Tasks.SetObjective(ctx, t.ID, alerts.IssueObjective(issue.Title, text)); err != nil {
				log.Printf("console: %s edited %s, its objective: %v", a.who(), t.ID, err)
				return "", refuse(http.StatusInternalServerError, "The issue is edited, but the card's objective could not be stored. Edit it again.")
			}
		}
	}
	if edit.Why != "" {
		detail["why"] = edit.Why
	}
	if edit.Summary != "" {
		detail["summary"] = edit.Summary
	}
	if err := c.cfg.Tasks.SetBrief(ctx, t.ID, b.Why, b.Summary, unchecked); err != nil {
		log.Printf("console: %s edited %s, its why line and summary: %v", a.who(), t.ID, err)
		return "", refuse(http.StatusInternalServerError, "The issue is edited, but the card's why line and summary could not be stored. Edit them again.")
	}
	log.Printf("console: %s edited %s (%s#%d) via %s", a.who(), t.ID, t.Repository, t.IssueNumber, a.via)
	c.record(ctx, a, t.Repository, t.ID, t.IssueNumber, kernel.EventCardEdited, detail)
	return "Edited " + ref + ". The card's next session reads the edit.", nil
}

// doSetDependency makes card id, which has not started, wait for card
// dependsOn of its project until that one is merged or done, or with remove no
// longer: on the issues as the bot, then in the store, whose edge the
// dependency wait reads. A cycle refuses, and so does an edge in a
// process without the dependencies block, where nothing waits.
func (c *Console) doSetDependency(ctx context.Context, a actor, id, dependsOn string, remove bool) (string, error) {
	t, err := c.cardIn(ctx, a, id)
	if err != nil {
		return "", err
	}
	k, err := c.newestCase(ctx, t)
	if err != nil {
		return "", err
	}
	action := cases.ActSetDependency
	if remove {
		action = cases.ActRemoveDependency
	}
	return c.boardAct(ctx, a, t, k, cases.Resolution{Action: action, Args: map[string]any{"task_id": t.ID, "depends_on": dependsOn}})
}

// dependencyEdge is a checked dependency of card t on card d. ended, set
// on the ask of t's dependency that ended, is that dependency: a set puts
// d in its place.
type dependencyEdge struct {
	t, d  kernel.Task
	ended *plans.Dependency
}

// dependencyCheck is the check of a's dependency of card id on card
// dependsOn, set or removed, which it answers: two cards of one project,
// one in its dependency wait (queued, waiting-deps, or waiting on a human
// by the ask of a dependency that ended, which the answer sends back to
// the wait), a dependency that has not merged or ended, one group (a set on the ask
// of an ended dependency may join the group of the card whose place it
// takes) and a process with a dependencies block, an edge that is there
// to remove or not there to set, and no loop.
func (c *Console) dependencyCheck(ctx context.Context, a actor, id, dependsOn string, remove bool) (dependencyEdge, error) {
	var e dependencyEdge
	t, err := c.cardIn(ctx, a, id)
	if err != nil {
		return e, err
	}
	e.t = t
	asked := ""
	if t.Status == "waiting-human" {
		k, err := c.newestCase(ctx, t)
		if err != nil {
			return e, err
		}
		if cases.KindRow(k.Kind).Dependency {
			asked = k.StateKey
		}
	}
	d, err := c.dependsOnCard(ctx, a, t, dependsOn)
	if err != nil {
		return e, err
	}
	e.d = d
	switch {
	case t.ID == d.ID:
		return e, refuse(http.StatusBadRequest, "a card cannot depend on itself")
	case t.Status != "queued" && t.Status != "waiting-deps" && asked == "":
		return e, wrongState(t, c.capFactsOf(ctx, t), "a card that has not started")
	case !remove && kernel.Final(d.Status):
		return e, wrongState(d, c.capFactsOf(ctx, d), "a card that is not final")
	case !remove && d.Status == "merged" && d.Lands(t.BaseBranch()):
		return e, refuse(http.StatusConflict, fmt.Sprintf("#%[1]d is merged already, so #%[2]d would not wait for it: #%[2]d starts on the branch that holds its work. Name a card that has not merged, or let #%[2]d start.",
			d.IssueNumber, t.IssueNumber))
	case t.IssueNumber == 0 || d.IssueNumber == 0:
		return e, refuse(http.StatusConflict, "The card has no issue yet.")
	}
	deps, err := c.cfg.Tasks.Dependencies(ctx, t.ID)
	if err != nil {
		log.Printf("console: the dependencies of %s: %v", t.ID, err)
		return e, refuse(http.StatusInternalServerError, "cannot read the card's dependencies")
	}
	if i := slices.IndexFunc(deps, func(x plans.Dependency) bool { return x.TaskID == asked && kernel.Final(x.Status) }); i >= 0 && !remove {
		e.ended = &deps[i]
	}
	if !remove {
		group := gateresults.GroupOf(t) == gateresults.GroupOf(d)
		if !group && e.ended != nil {
			old, ok, err := c.cfg.Tasks.Task(ctx, e.ended.TaskID)
			if err != nil {
				log.Printf("console: the card %s: %v", e.ended.TaskID, err)
				return e, refuse(http.StatusInternalServerError, "cannot read the task")
			}
			group = ok && gateresults.GroupOf(old) == gateresults.GroupOf(d)
		}
		if !group {
			return e, refuse(http.StatusConflict, c.crossGroup(ctx, t, d))
		}
		name, err := c.processOfCard(ctx, t)
		if err != nil {
			return e, err
		}
		name = cmp.Or(t.Process, name)
		if v, ok := c.inForce(ctx); !ok || v.Tree.Processes[name].Dependencies == nil {
			return e, refuse(http.StatusConflict, "Process "+name+" has no dependencies block: its cards do not wait on others.")
		}
	}
	has := slices.ContainsFunc(deps, func(x plans.Dependency) bool { return x.TaskID == d.ID })
	switch {
	case remove && !has:
		return e, refuse(http.StatusConflict, fmt.Sprintf("#%d does not depend on #%d.", t.IssueNumber, d.IssueNumber))
	case has && !remove:
		return e, refuse(http.StatusConflict, fmt.Sprintf("#%d already depends on #%d.", t.IssueNumber, d.IssueNumber))
	case !remove:
		cycle, err := c.reaches(ctx, d.ID, t.ID)
		if err != nil {
			log.Printf("console: the dependencies of %s: %v", d.ID, err)
			return e, refuse(http.StatusInternalServerError, "cannot read the card's dependencies")
		}
		if cycle {
			return e, refuse(http.StatusConflict, fmt.Sprintf("#%d already waits on #%d, through its dependencies or a hold, so #%d cannot depend on #%d.",
				d.IssueNumber, t.IssueNumber, t.IssueNumber, d.IssueNumber))
		}
	}
	return e, nil
}

// dependsOnCard is the card value names in card t's project, as the
// field's hint asks for it: its number (12 or #12), else a console link
// or a task id. A value that names none is refused with what to enter.
func (c *Console) dependsOnCard(ctx context.Context, a actor, t kernel.Task, value string) (kernel.Task, error) {
	value = strings.TrimSpace(linkedCard(value))
	const enter = "name the card to wait for by the number the board shows on it"
	if n, err := strconv.ParseInt(strings.TrimPrefix(value, "#"), 10, 64); err == nil {
		d, ok, err := c.cfg.Tasks.TaskByIssue(ctx, t.Repository, n)
		switch {
		case err != nil:
			log.Printf("console: card #%d of %s: %v", n, t.Repository, err)
			return d, refuse(http.StatusInternalServerError, "cannot read the task")
		case !ok || d.Kind == kernel.KindChat:
			return d, refuse(http.StatusBadRequest, fmt.Sprintf("This project has no card #%d: %s.", n, enter))
		}
		return d, nil
	}
	d, err := c.cardIn(ctx, a, value)
	var no *refusal
	if errors.As(err, &no) && no.status == http.StatusNotFound || err == nil && d.Repository != t.Repository {
		return d, refuse(http.StatusBadRequest, fmt.Sprintf("%q names no card of this project: %s, such as #12.", value, enter))
	}
	return d, err
}

// setDependency is the work of the dependency edge Act runs for a. A set
// on the ask of a dependency that ended takes that one's edge off too.
func (c *Console) setDependency(ctx context.Context, a actor, id, dependsOn string, remove bool) (string, error) {
	e, err := c.dependencyCheck(ctx, a, id, dependsOn, remove)
	if err != nil {
		return "", err
	}
	t, d := e.t, e.d
	repo, err := kernel.SplitRepo(t.Repository)
	if err != nil {
		return "", refuse(http.StatusInternalServerError, "the task names no repository")
	}
	store, verb := c.cfg.Tasks.AddTaskDeps, "add"
	if remove {
		store, verb = c.cfg.Tasks.RemoveTaskDeps, "remove"
	}
	if err := c.cfg.SetIssueDependency(ctx, repo, t.IssueNumber, d.IssueNumber, remove); err != nil {
		return "", &forgejoRefusal{what: fmt.Sprintf("%s the dependency of #%d on #%d", verb, t.IssueNumber, d.IssueNumber), err: err}
	}
	if err := store(ctx, t.ID, []string{d.ID}); err != nil {
		log.Printf("console: %s the dependency of %s on %s: %v", verb, t.ID, d.ID, err)
		return "", refuse(http.StatusInternalServerError, "The issue's dependency is set, but the card's could not be stored. Set it again.")
	}
	log.Printf("console: %s set %s on %s (removed %t) via %s", a.who(), t.ID, d.ID, remove, a.via)
	detail := map[string]any{"depends_on": d.ID, "removed": remove}
	said := fmt.Sprintf("#%d depends on #%d now.", t.IssueNumber, d.IssueNumber)
	if e.ended != nil {
		if err := c.cfg.Tasks.RemoveTaskDeps(ctx, t.ID, []string{e.ended.TaskID}); err != nil {
			log.Printf("console: remove the dependency of %s on %s: %v", t.ID, e.ended.TaskID, err)
			c.record(ctx, a, t.Repository, t.ID, t.IssueNumber, kernel.EventDependencySet, detail)
			return "", refuse(http.StatusInternalServerError, fmt.Sprintf("#%d depends on #%d now, but its wait on #%d could not be taken off: stop waiting for #%d.",
				t.IssueNumber, d.IssueNumber, e.ended.Issue, e.ended.Issue))
		}
		if err := c.cfg.SetIssueDependency(ctx, repo, t.IssueNumber, e.ended.Issue, true); err != nil {
			log.Printf("console: issue #%d of %s no longer on #%d: %v", t.IssueNumber, t.Repository, e.ended.Issue, err)
		}
		detail["in_place_of"] = e.ended.Issue
		said = fmt.Sprintf("#%d depends on #%d now, in place of #%d.", t.IssueNumber, d.IssueNumber, e.ended.Issue)
	}
	c.record(ctx, a, t.Repository, t.ID, t.IssueNumber, kernel.EventDependencySet, detail)
	if remove {
		return fmt.Sprintf("#%d no longer depends on #%d.", t.IssueNumber, d.IssueNumber), nil
	}
	return said, nil
}

// groupPlan is the issue of the plan card that holds t's group, 0 when t
// is a group of one.
func (c *Console) groupPlan(ctx context.Context, t kernel.Task) int64 {
	g := gateresults.GroupOf(t)
	if g == t.ID && t.Track != policy.TrackPlan {
		return 0
	}
	p, ok, err := c.cfg.Tasks.Task(ctx, g)
	if err != nil {
		log.Printf("console: the plan card %s: %v", g, err)
	}
	if err != nil || !ok {
		return 0
	}
	return p.IssueNumber
}

// crossGroup is the refusal of a dependency across two groups, which names
// what keeps a card from starting until a card of another group lands: a
// hold with that card as its release card.
func (c *Console) crossGroup(ctx context.Context, t, d kernel.Task) string {
	label := func(n int64) string {
		if n == 0 {
			return "no plan"
		}
		return fmt.Sprintf("plan #%d", n)
	}
	return fmt.Sprintf("#%d is in %s and #%d is in %s. A dependency joins cards of one plan only: to keep #%d from starting until #%d is merged or done, `hold_card` holds #%d with #%d as its release card.",
		t.IssueNumber, label(c.groupPlan(ctx, t)), d.IssueNumber, label(c.groupPlan(ctx, d)), t.IssueNumber, d.IssueNumber, t.IssueNumber, d.IssueNumber)
}

// maxHoldReason bounds a hold's reason: the board shows it on the card.
const maxHoldReason = 300

// doHoldCard puts card id, queued or running, on hold for a: it gets no
// work slot until a human releases it, or until release, any card of its
// project by task id or issue number ("" for none), is merged or done. A
// running card's session stops and keeps its work. reason is what the
// board shows, on one line. A hold it holds already is replaced.
func (c *Console) doHoldCard(ctx context.Context, a actor, id, release, reason string) (string, error) {
	reason = strings.Join(strings.Fields(reason), " ")
	t, err := c.cardIn(ctx, a, id)
	if err != nil {
		return "", err
	}
	rel, err := c.holdCheck(ctx, a, t, release, reason)
	if err != nil {
		return "", err
	}
	held, err := c.cfg.HoldCard(ctx, t.ID, rel.ID, reason, a.approver())
	if err != nil {
		log.Printf("console: %s holds %s: %v", a.who(), t.ID, err)
		if !held.Held {
			return "", refuse(http.StatusInternalServerError, "The hold could not be stored. Hold the card again.")
		}
	}
	if !held.Held {
		fresh, found, err := c.cfg.Tasks.Task(ctx, t.ID)
		if err != nil || !found {
			log.Printf("console: card %s after its refused hold: %v", t.ID, err)
			return "", refuse(http.StatusServiceUnavailable, fmt.Sprintf("Card #%d could not be read again after the store refused its hold, so nothing was held: hold it again in a minute.", t.IssueNumber))
		}
		if err := unholdable(fresh, c.capFactsOf(ctx, fresh)); err != nil {
			return "", err
		}
		return "", refuse(http.StatusConflict, fmt.Sprintf("Card #%d's dependencies have all ended, so it starts or asks the human now: a hold comes too late. Close it, or hold it once it runs.", t.IssueNumber))
	}
	detail := map[string]any{"reason": reason}
	until := "until a human releases it."
	if rel.ID != "" {
		detail["release"] = rel.IssueNumber
		until = fmt.Sprintf("until #%d is merged or done, or a human releases it.", rel.IssueNumber)
	}
	said := fmt.Sprintf("#%d is on hold %s", t.IssueNumber, until)
	switch {
	case held.Stopped:
		detail["stopped"] = true
		said = fmt.Sprintf("#%d stops its session, keeps its work and waits in Queued %s", t.IssueNumber, until)
	case t.Status == "running":
		said = fmt.Sprintf("#%d waits in Queued before its next session %s", t.IssueNumber, until)
	}
	log.Printf("console: %s held %s (%s#%d) via %s", a.who(), t.ID, t.Repository, t.IssueNumber, a.via)
	c.record(ctx, a, t.Repository, t.ID, t.IssueNumber, kernel.EventCardHeld, detail)
	return said, nil
}

// unholdable refuses a hold on t unless it is queued or running (Holdable),
// naming its state and what fits it.
func unholdable(t kernel.Task, f capFacts) error {
	switch {
	case cardfaces.IsHoldable(t):
		return nil
	case t.Kind == "human":
		return refuse(http.StatusConflict, fmt.Sprintf("Card #%d is a human card: no agent starts it, so a hold keeps nothing. Close it, or leave it to its person.", t.IssueNumber))
	case plans.IsUnbound(t):
		return refuse(http.StatusConflict, fmt.Sprintf("Card #%d runs outside the work bound and starts at once, so a hold keeps nothing: close it if it must not run.", t.IssueNumber))
	case (t.Status == "queued" || t.Status == "running") && t.Track == policy.TrackPlan:
		return refuse(http.StatusConflict, fmt.Sprintf("Card #%d is a plan's planning run, and a planning run cannot be held. Close it, or leave it to plan.", t.IssueNumber))
	case t.Status == "queued":
		return refuse(http.StatusConflict, fmt.Sprintf("Card #%d took its turn and starts now: close it, or hold it once it runs.", t.IssueNumber))
	case t.Status == "in-review", t.Status == "closing", t.Status == "merged":
		return refuse(http.StatusConflict, fmt.Sprintf("Card #%d is %s: its checks decide it now, and it ends or goes back to work without you. Hold it once it runs again, or end it.",
			t.IssueNumber, strings.ReplaceAll(t.Status, "-", " ")))
	case t.Status == "waiting-human", t.Status == "waiting-poster", t.Status == "waiting-image":
		return refuse(http.StatusConflict, fmt.Sprintf("Card #%d waits for an answer and holds no work slot, so a hold frees nothing: answer it, or end it.", t.IssueNumber))
	}
	return wrongState(t, f, "a queued or running card")
}

// holdCheck is the check of a's hold of card t with reason, released by
// card release when named, which it answers: a reason the board shows, a
// card a hold keeps (unholdable), and a release card that has not ended
// (releaseCard).
func (c *Console) holdCheck(ctx context.Context, a actor, t kernel.Task, release, reason string) (kernel.Task, error) {
	reason = strings.Join(strings.Fields(reason), " ")
	if reason == "" || utf8.RuneCountInString(reason) > maxHoldReason {
		return kernel.Task{}, refuse(http.StatusBadRequest, fmt.Sprintf("Write a reason of 1 to %d characters. The board shows it on the held card.", maxHoldReason))
	}
	if err := unholdable(t, c.capFactsOf(ctx, t)); err != nil {
		return kernel.Task{}, err
	}
	if release = strings.TrimPrefix(strings.TrimSpace(release), "#"); release != "" {
		return c.releaseCard(ctx, a, t, release)
	}
	return kernel.Task{}, nil
}

// releaseCheck is the check of a release of card t's hold: a hold to
// release.
func releaseCheck(t kernel.Task) error {
	if !t.Held() {
		return refuse(http.StatusConflict, fmt.Sprintf("Card #%d is not on hold, so there is nothing to release: `hold_card` puts a queued or running card on hold.", t.IssueNumber))
	}
	return nil
}

// releaseCard is the release card name names for a hold on card t: a card
// of t's project, by task id or issue number, that is not t and has not
// ended: one merged or done would release the hold at once, one failed or
// closed never does.
func (c *Console) releaseCard(ctx context.Context, a actor, t kernel.Task, name string) (kernel.Task, error) {
	var rel kernel.Task
	var err error
	if n, perr := strconv.ParseInt(name, 10, 64); perr == nil && n > 0 {
		var ok bool
		rel, ok, err = c.cfg.Tasks.TaskByIssue(ctx, t.Repository, n)
		if err == nil && (!ok || rel.Kind == kernel.KindChat) {
			err = refuse(http.StatusNotFound, fmt.Sprintf("There is no card #%d in this project: a release card is a card of #%d's project.", n, t.IssueNumber))
		}
	} else {
		rel, err = c.cardIn(ctx, a, name)
		if err == nil && rel.Repository != t.Repository {
			err = refuse(http.StatusNotFound, fmt.Sprintf("There is no card %s in this project: a release card is a card of #%d's project.", name, t.IssueNumber))
		}
	}
	var no *refusal
	if err != nil && !errors.As(err, &no) {
		log.Printf("console: the release card %s: %v", name, err)
		return rel, refuse(http.StatusInternalServerError, "cannot read the release card")
	}
	if err != nil {
		return rel, err
	}
	switch {
	case rel.ID == t.ID:
		return rel, refuse(http.StatusBadRequest, fmt.Sprintf("#%d cannot release its own hold: name another card, or hold it with none.", t.IssueNumber))
	case rel.Track == policy.TrackPlan:
		return rel, refuse(http.StatusConflict, fmt.Sprintf("#%d is a plan, which is done once it files its cards, before their work lands, so it would release the hold too early: name the plan's last card, the one whose merge lands its work.",
			rel.IssueNumber))
	case rel.Lands(t.BaseBranch()):
		return rel, refuse(http.StatusConflict, fmt.Sprintf("#%d is %s already, so it would release the hold at once: hold #%d with no release card, or name a card that has not ended.",
			rel.IssueNumber, rel.Status, t.IssueNumber))
	case kernel.Final(rel.Status):
		fit := "name a card that has not ended"
		for _, next := range []string{activityio.SuccessorID(rel.ID), plans.RetryID(rel.ID)} {
			if k, ok, _ := c.cfg.Tasks.Task(ctx, next); ok && k.IssueNumber != 0 {
				fit = fmt.Sprintf("name #%d, which carries its work", k.IssueNumber)
			}
		}
		return rel, refuse(http.StatusConflict, fmt.Sprintf("#%d ended %s, so it would never release the hold: %s, or hold #%d with none.",
			rel.IssueNumber, rel.Status, fit, t.IssueNumber))
	}
	loop, err := c.reaches(ctx, rel.ID, t.ID)
	if err != nil {
		log.Printf("console: what %s waits on: %v", rel.ID, err)
		return rel, refuse(http.StatusInternalServerError, "cannot read what the release card waits on")
	}
	if loop {
		return rel, refuse(http.StatusConflict, fmt.Sprintf("#%d waits on #%d, through its dependencies or a hold, so a hold of #%d until #%d lands would keep both from starting: name another card, or hold #%d with none.",
			rel.IssueNumber, t.IssueNumber, t.IssueNumber, rel.IssueNumber, t.IssueNumber))
	}
	return rel, nil
}

// doReleaseHold ends card id's hold for a, a human: a queued card queues
// for a work slot, one in waiting-deps waits on its dependencies alone.
func (c *Console) doReleaseHold(ctx context.Context, a actor, id string) (string, error) {
	t, err := c.cardIn(ctx, a, id)
	if err != nil {
		return "", err
	}
	if err := releaseCheck(t); err != nil {
		return "", err
	}
	ok, err := c.cfg.ReleaseCardHold(ctx, t.ID)
	if err != nil {
		log.Printf("console: %s releases %s: %v", a.who(), t.ID, err)
		return "", refuse(http.StatusInternalServerError, "The hold could not be released. Release it again.")
	}
	if !ok {
		return "", refuse(http.StatusConflict, fmt.Sprintf("Card #%d is not on hold any more: reload the board.", t.IssueNumber))
	}
	log.Printf("console: %s released %s (%s#%d) via %s", a.who(), t.ID, t.Repository, t.IssueNumber, a.via)
	c.record(ctx, a, t.Repository, t.ID, t.IssueNumber, kernel.EventCardHoldEnded, map[string]any{"reason": t.Hold.Reason})
	if now, err := c.cardIn(ctx, a, t.ID); err == nil && now.Held() {
		return fmt.Sprintf("#%d's hold is released, and the factory holds it now: %s.", t.IssueNumber, now.Hold.Reason), nil
	}
	if t.Status == "waiting-deps" {
		return fmt.Sprintf("#%d's hold is released: it waits on its dependencies alone.", t.IssueNumber), nil
	}
	return fmt.Sprintf("#%d's hold is released: it queues for a work slot.", t.IssueNumber), nil
}

// agentOnHeld refuses the agent's own action on card t, which a human
// holds: only the human's press releases, starts or closes a held card.
func (c *Console) agentOnHeld(ctx context.Context, a actor, t kernel.Task, action string) error {
	if !t.Held() || a.decider != "agent" {
		return nil
	}
	line := "on hold: " + t.Hold.Reason
	if bt, ok, err := c.cfg.Tasks.BoardTask(ctx, t.ID); err == nil && ok && bt.HoldView.Line != "" {
		line = bt.HoldView.Line
	}
	return refuse(http.StatusConflict, fmt.Sprintf("Card #%d is %s. Only the human's press releases, starts or closes a held card: give them the %s with ask, its press bound to it, or let them %s it on its card.",
		t.IssueNumber, line, action, action))
}

// reaches: card from waits on card to, through dependencies not merged or done and
// the release cards of holds.
func (c *Console) reaches(ctx context.Context, from, to string) (bool, error) {
	seen := map[string]bool{from: true}
	for next := []string{from}; len(next) > 0; next = next[1:] {
		deps, err := c.cfg.Tasks.Dependencies(ctx, next[0])
		if err != nil {
			return false, err
		}
		var waits []string
		for _, x := range deps {
			if x.Status != "merged" && x.Status != "done" {
				waits = append(waits, x.TaskID)
			}
		}
		k, _, err := c.cfg.Tasks.Task(ctx, next[0])
		if err != nil {
			return false, err
		}
		if k.Held() && k.Hold.Release != "" {
			waits = append(waits, k.Hold.Release)
		}
		for _, id := range waits {
			if id == to {
				return true, nil
			}
			if !seen[id] {
				seen[id] = true
				next = append(next, id)
			}
		}
	}
	return false, nil
}

// doComment posts text on card id's issue as its decider, for a writer of
// its project; posted is the comment's id. On a card waiting for an answer the
// comment is one, bounded as the answer box's. On a plan's issue a comment
// is a change request, so the agent asks for one through request_changes,
// which the plan's guard decides.
func (c *Console) doComment(ctx context.Context, a actor, id, text string) (posted int64, note string, err error) {
	text = strings.TrimSpace(text)
	t, err := c.cardIn(ctx, a, id)
	if err != nil {
		return 0, "", err
	}
	if err := commentCheck(a, t, text); err != nil {
		return 0, "", err
	}
	if err := c.comment(ctx, a, t, text, &posted); err != nil {
		return 0, "", &forgejoRefusal{what: "post the comment", err: err}
	}
	log.Printf("console: %s commented on %s (%s#%d) via %s", a.who(), t.ID, t.Repository, t.IssueNumber, a.via)
	c.record(ctx, a, t.Repository, t.ID, t.IssueNumber, kernel.EventCardCommented, commentDetail(posted))
	return posted, fmt.Sprintf("Commented on #%d.", t.IssueNumber), nil
}

// waitsOnAnswer tells a card on which a writer's comment is an answer the
// sessions get (factoryd's awaitHuman, waitPoster): one waiting on a
// human or the issue's author, off the plan track, whose comments go to
// the planner whole as change requests.
func waitsOnAnswer(t kernel.Task) bool {
	return (t.Status == "waiting-human" || t.Status == "waiting-poster") && t.Track != policy.TrackPlan
}

// commentCheck is a's comment check of text on card t: up to 64 KiB, an
// issue to post it on, no agent's comment on a plan, which names the one
// door its state takes words through, and an answer's bound on a card
// that waits for one.
func commentCheck(a actor, t kernel.Task, text string) error {
	text = strings.TrimSpace(text)
	switch {
	case text == "" || len(text) > 64<<10:
		return refuse(http.StatusBadRequest, "Write a comment of up to 64 KiB.")
	case t.IssueNumber == 0:
		return refuse(http.StatusConflict, "The card has no issue yet.")
	case t.Track == policy.TrackPlan && a.decider == "agent" && t.Status == "running":
		return refuseAgent(http.StatusConflict, fmt.Sprintf("A comment on plan #%d is a change request its planner reads: tell its running or next planner session with `tell_card`.", t.IssueNumber))
	case t.Track == policy.TrackPlan && a.decider == "agent":
		return refuseAgent(http.StatusConflict, fmt.Sprintf("A comment on plan #%d is a change request its planner reads: ask for one with `request_changes`.", t.IssueNumber))
	case waitsOnAnswer(t):
		return textFits("an answer", text)
	}
	return nil
}

// doDeleteComment deletes comment posted of card id as the human: the undo
// of doComment.
func (c *Console) doDeleteComment(ctx context.Context, a actor, id string, posted int64) (string, error) {
	t, err := c.cardIn(ctx, a, id)
	if err != nil {
		return "", err
	}
	repo, err := kernel.SplitRepo(t.Repository)
	if err != nil {
		return "", refuse(http.StatusInternalServerError, "the task names no repository")
	}
	path := fmt.Sprintf("/api/v1/repos/%s/%s/issues/comments/%d", url.PathEscape(repo.Owner), url.PathEscape(repo.Name), posted)
	if err := c.as(ctx, a.s, http.MethodDelete, path, nil, http.StatusNoContent, nil); err != nil {
		return "", &forgejoRefusal{what: "delete the comment", err: err}
	}
	log.Printf("console: %s deleted comment %d of %s via %s", a.who(), posted, t.ID, a.via)
	c.record(ctx, a, t.Repository, t.ID, t.IssueNumber, kernel.EventCommentDeleted, commentDetail(posted))
	return fmt.Sprintf("Deleted the comment on #%d.", t.IssueNumber), nil
}

// doSteer hands the human's text to card id's running session on the
// supervisor's message path, marked as theirs, every GitHub token in it
// scrubbed before it is sent or recorded. A running card between sessions
// keeps the text for its next one (keepForNext).
func (c *Console) doSteer(ctx context.Context, a actor, id, text string) (string, error) {
	if c.cfg.Steer == nil {
		return "", refuse(http.StatusNotImplemented, "This console cannot message a running session: it runs without the factory's steering.")
	}
	text, github, chat := scrubTokens(strings.TrimSpace(text))
	if text == "" || len(text) > steerMax {
		size := "empty"
		if text != "" {
			size = fmt.Sprintf("%d KiB", (len(text)+1023)>>10)
		}
		return "", refuse(http.StatusBadRequest, fmt.Sprintf("The message is %s, and a message holds 1 byte to %d KiB.", size, steerMax>>10))
	}
	t, err := c.cardIn(ctx, a, id)
	if err != nil {
		return "", err
	}
	if t.Status != "running" {
		return "", wrongState(t, c.capFactsOf(ctx, t), "a running session")
	}
	var starting *factoryd.SessionStartingError
	note := fmt.Sprintf("The session of #%d has your message.", t.IssueNumber)
	switch err := c.cfg.Steer(ctx, t.ID, a.approver(), text); {
	case errors.As(err, &starting):
		return "", refuse(http.StatusConflict, fmt.Sprintf("Card #%d is in its start check-in, which decides whether the agent starts; it began %s ago, and the session it starts has read its brief. Send the message again once the session runs.",
			t.IssueNumber, minutes(c.clock().Sub(starting.Since))))
	case errors.Is(err, sessionfacts.ErrNoLiveSession), errors.Is(err, harness.ErrNotRunning):
		if note, err = c.keepForNext(ctx, a, t, text); err != nil {
			return "", err
		}
	case errors.Is(err, harness.ErrNotSupported):
		return "", refuse(http.StatusConflict, fmt.Sprintf("The harness of card #%d cannot receive messages.", t.IssueNumber))
	case err != nil:
		log.Printf("console: %s steers %s: %v", a.who(), t.ID, err)
		return "", refuse(http.StatusBadGateway, "The message could not be delivered: "+errText(err)+". Try again in a moment.")
	default:
		log.Printf("console: %s steered %s (%s#%d) via %s", a.who(), t.ID, t.Repository, t.IssueNumber, a.via)
		c.record(ctx, a, t.Repository, t.ID, t.IssueNumber, kernel.EventCardSteered, map[string]any{"text": text})
	}
	c.planIntent(ctx, a, t, plans.IntentMessage, text, c.doorRef("message"))
	if github || chat {
		note += " I removed " + removedTokens(github, chat) + " from it; it was not stored or sent."
	}
	return note, nil
}

// steerMax bounds a message to a card's session, what the worker's
// message door takes with room to spare.
const steerMax = 32 << 10

// keepForNext keeps text for running card t's next session, as none runs
// now: a plan's on its issue, which its next planner session reads as a
// writer's change request, so the agent's passes the rule of a plan's
// answer (plans.PlanAnswerRefusal); a work card's as a message its next
// session's brief carries (factoryd's KeepMessage). A card that ran no
// session has no next one to read it.
func (c *Console) keepForNext(ctx context.Context, a actor, t kernel.Task, text string) (string, error) {
	if t.Track == policy.TrackPlan {
		if plans.PlanAnswerRefusal(a.rung(), a.level, false, false, false, a.caseWake()) != "" {
			return "", refuseAgent(http.StatusConflict, fmt.Sprintf("No planner session of plan #%d runs now, and a message between sessions reaches the next one as a change request, which below full auto is the human's: ask them with `ask`, its press bound to `tell_card`.", t.IssueNumber))
		}
		var posted int64
		if err := c.comment(ctx, a, t, text, &posted); err != nil {
			return "", &forgejoRefusal{what: "post the message for the next planner session", err: err}
		}
		log.Printf("console: %s commented on %s (%s#%d) for its next session via %s", a.who(), t.ID, t.Repository, t.IssueNumber, a.via)
		c.record(ctx, a, t.Repository, t.ID, t.IssueNumber, kernel.EventCardCommented, commentDetail(posted))
		return fmt.Sprintf("No planner session of plan #%d runs now: its next one reads your message, posted on its issue.", t.IssueNumber), nil
	}
	switch err := c.cfg.KeepMessage(ctx, t.ID, a.approver(), text); {
	case errors.Is(err, sessionfacts.ErrNoSessionYet):
		return "", refuse(http.StatusConflict, fmt.Sprintf("Card #%d has run no session yet, so no session reads a message: its first one starts from its brief, so change the brief instead.", t.IssueNumber))
	case err != nil:
		log.Printf("console: %s keeps a message for %s: %v", a.who(), t.ID, err)
		return "", refuse(http.StatusBadGateway, "The message could not be kept for the next session: "+errText(err)+". Try again in a moment.")
	}
	log.Printf("console: %s kept a message for the next session of %s (%s#%d) via %s", a.who(), t.ID, t.Repository, t.IssueNumber, a.via)
	c.record(ctx, a, t.Repository, t.ID, t.IssueNumber, kernel.EventCardSteered, map[string]any{"text": text, "next_session": true})
	return fmt.Sprintf("No session of #%d runs now: its next one reads your message first.", t.IssueNumber), nil
}

// doSetAccent is a writer's colour label on card id, one of
// factoryd.Accents or "" to remove it. It answers the card as it was.
func (c *Console) doSetAccent(ctx context.Context, a actor, id, accent string) (kernel.Task, error) {
	t, err := c.cardIn(ctx, a, id)
	if err != nil {
		return t, err
	}
	if err := accentCheck(accent); err != nil {
		return t, err
	}
	if err := c.cfg.Tasks.SetTaskAccent(ctx, t.ID, accent); err != nil {
		if errors.Is(err, kernel.ErrNotFound) {
			return t, refuse(http.StatusNotFound, "There is no card "+id+" in this project.")
		}
		log.Printf("console: %s accented %s: %v", a.who(), t.ID, err)
		return t, refuse(http.StatusInternalServerError, "the accent could not be stored")
	}
	log.Printf("console: %s set the accent of %s (%q) via %s", a.who(), t.ID, accent, a.via)
	c.record(ctx, a, t.Repository, t.ID, t.IssueNumber, kernel.EventAccentSet, map[string]any{"accent": accent})
	return t, nil
}

// accentCheck is the check of an accent: one of factoryd.Accents, or ""
// to remove it.
func accentCheck(accent string) error {
	if accent != "" && !kernel.IsAccent(accent) {
		return refuse(http.StatusBadRequest, "accent must be one of "+strings.Join(kernel.Accents, ", "))
	}
	return nil
}

// pendingRequest is pending approval request id for a: 409 when it is
// not pending (any more), 404 when a's chat is another project's.
func (c *Console) pendingRequest(ctx context.Context, a actor, id int64) (kernel.ApprovalRequest, error) {
	all, err := c.cfg.Approvals.ApprovalRequests(ctx, "pending")
	if err != nil {
		log.Printf("console: approvals: %v", err)
		return kernel.ApprovalRequest{}, refuse(http.StatusInternalServerError, "cannot read the approval requests")
	}
	i := slices.IndexFunc(all, func(q kernel.ApprovalRequest) bool { return q.ID == id })
	switch {
	case i < 0:
		return kernel.ApprovalRequest{}, refuse(http.StatusConflict, fmt.Sprintf("Approval request %d waits for no answer any more. Reload the board.", id))
	case a.repository != "" && all[i].Project != a.repository:
		return kernel.ApprovalRequest{}, refuse(http.StatusNotFound, fmt.Sprintf("There is no approval request %d in this project.", id))
	}
	return all[i], nil
}

// approver is who decided a's action on an approval request, a plan or a
// factory pull request: factoryd.ChatUser when the agent decided it (in a
// wake, or unconfirmed in a human's turn), the factory's own decision,
// else the human. Its approval rows, plan decisions and signal authors
// carry it.
func (a actor) approver() string {
	if a.decider == "agent" {
		return kernel.ChatUser
	}
	return a.s.user
}

// who names a's act in a log line: who acted, and the human whose turn
// the project agent's act ran in.
func (a actor) who() string {
	if by := a.approver(); by != a.s.user {
		return by + " on " + a.s.user + "'s turn"
	}
	return a.s.user
}

// decide records a's decision on q under a.approver(); a request the
// factory decided meanwhile (a new attempt superseded it) is logged, not
// an error: Forgejo already carries the human's action.
func (c *Console) decide(ctx context.Context, a actor, q kernel.ApprovalRequest, status, note string) error {
	err := c.cfg.Approvals.DecideApproval(ctx, q.ID, q.Kind, status, a.approver(), note)
	switch {
	case errors.Is(err, kernel.ErrNotFound) && q.Kind == kernel.ApprovalMerge:
		log.Printf("console: approval request %d was decided by the factory before the %s by %s was recorded", q.ID, status, a.who())
	case errors.Is(err, factoryd.ErrNotPerson):
		return refuse(http.StatusConflict, err.Error())
	case err != nil:
		log.Printf("console: decide approval request %d: %v", q.ID, err)
		return refuse(http.StatusInternalServerError, "cannot record the decision: "+errText(err)+". Try again in a moment.")
	}
	log.Printf("console: %s %s %s request %d of %s via %s: %s", a.who(), status, q.Kind, q.ID, q.TaskID, a.via, note)
	return nil
}

// issueOf is task id's issue, 0 when it has none or cannot be read.
func (c *Console) issueOf(ctx context.Context, id string) int64 {
	t, _, err := c.cfg.Tasks.Task(ctx, id)
	if err != nil {
		log.Printf("console: task %s: %v", id, err)
	}
	return t.IssueNumber
}

// doApprove approves approval request id: a resource
// request for its task (one commission of that spec; the project's
// envelope is its file's); a merge request gets the human's APPROVED
// review on the pull request, and only once Forgejo has it is the
// workflow signalled, which merges as factory-merge. An approval the
// agent decided is the factory's own, decided as factoryd.ChatUser
// (a.approver), whoever is online: no review is posted, and the merge
// posts the merge gate's approval on the merge rule auto and refuses on
// any other. A plan's integration or delta card merges once every human
// criterion row has a verdict. A red-checks merge request merges only
// once the same head's checks turned green again (#1013: a re-run);
// still red, its approval refuses naming what fits the card. The agent
// never approves a GitHub sync's pull request: a human approves the
// GitHub commits it carries.
func (c *Console) doApprove(ctx context.Context, a actor, id int64) (string, error) {
	q, err := c.pendingRequest(ctx, a, id)
	if err != nil {
		return "", err
	}
	switch q.Kind {
	case kernel.ApprovalResource:
		if err := c.decide(ctx, a, q, "approved", "approved for the task"); err != nil {
			return "", err
		}
		c.record(ctx, a, q.Project, q.TaskID, c.issueOf(ctx, q.TaskID), kernel.EventMergeApproved, map[string]any{"approval": q.ID, "kind": "resource"})
		return "Approved the resource for its task.", nil
	case kernel.ApprovalCriteria, kernel.ApprovalCriteriaRerun:
		return c.answerRequest(ctx, a, q, cases.Resolution{Action: cases.ActGrantCriteria})
	case kernel.ApprovalMerge:
		return c.answerRequest(ctx, a, q, cases.Resolution{Action: cases.ActApproveMerge})
	}
	return "", refuse(http.StatusConflict, fmt.Sprintf("approval request %d is a %s request, which the board decides", q.ID, q.Kind))
}

// approveMerge is the work of the merge approval Act runs for a: the human's
// APPROVED review on q's pull request, and only once Forgejo has it is the
// workflow signalled, which merges as factory-merge. An approval the agent
// decided is the factory's own, decided as factoryd.ChatUser (a.approver),
// whoever is online: no review is posted, and the merge posts the merge
// gate's approval on the merge rule auto and refuses on any other. A plan's
// integration or delta card merges once every human criterion row has a
// verdict. A red-checks merge request merges only once the same head's
// checks turned green again (#1013: a re-run); still red, its approval
// refuses naming what fits the card. The agent never approves a GitHub
// sync's pull request: a human approves the GitHub commits it carries.
// Its one row on the card (EventMergeApproved) carries the pull request
// and its note, which an empty note omits — the resource face's row its
// own shape.
func (c *Console) approveMerge(ctx context.Context, a actor, q kernel.ApprovalRequest, note string) (string, error) {
	t, _, err := c.cfg.Tasks.Task(ctx, q.TaskID)
	if err != nil {
		log.Printf("console: task %s: %v", q.TaskID, err)
		return "", refuse(http.StatusInternalServerError, "cannot read the task")
	}
	agent := a.approver() == kernel.ChatUser
	if agent && t.Source == kernel.SourceGitHubSync {
		return "", refuseAgent(http.StatusForbidden, factoryMergeRefusal+a.foundStep())
	}
	var spec factoryd.MergeSpec
	if err := json.Unmarshal(q.Spec, &spec); err != nil || spec.HeadSHA == "" {
		return "", refuse(http.StatusInternalServerError, "the merge request names no head commit")
	}
	// a class that names approvers has human: true, which keeps the agent off its merge
	if !agent {
		if err := c.approvesMerge(ctx, a, t.Repository, spec.RiskClass, q.PRNumber); err != nil {
			return "", err
		}
	}
	// a card the newest revision drops cannot merge (roadmap 291): the
	// request opened before the revision landed
	if kernel.IsPlanCard(t) && t.PlanRevision > 0 {
		drops, newest, err := c.revisionDrops(ctx, t)
		if err != nil {
			log.Printf("console: the plan revisions of %s: %v", t.ID, err)
			return "", refuse(http.StatusInternalServerError, "The plan's revisions could not be read. Press the answer again, and if it fails again, send the plan back to the planner.")
		}
		if drops {
			return "", refuse(http.StatusConflict, fmt.Sprintf("The plan's revision %d drops the card %s, so it cannot merge, and `deny_merge` is its answer.", newest, t.PlanKey))
		}
	}
	_, open, _, err := factoryd.MergeRows(ctx, c.cfg.Tasks, t, c.autonomyOf(ctx, t.Repository))
	switch {
	case err != nil:
		log.Printf("console: the criterion rows of %s: %v", t.ID, err)
		return "", refuse(http.StatusInternalServerError, "Cannot read the card's criterion rows. Approve again.")
	case len(open) == 1:
		return "", refuse(http.StatusConflict, fmt.Sprintf("Criterion %s has no verdict yet: settle its row on the card first.", open[0]))
	case len(open) > 1:
		return "", refuse(http.StatusConflict, fmt.Sprintf("Criteria %s have no verdict yet: settle each row on the card first.", textutil.AndList(open)))
	}
	if err := c.cfg.CheckMerge(ctx, q.TaskID, spec.PolicyVersion, a.approver()); err != nil {
		if refusal, ok := unreviewedRefusal(err, t, spec); ok {
			return "", refusal
		}
		log.Printf("console: the review and audit rows of %s: %v", q.TaskID, err)
		return "", refuse(http.StatusInternalServerError, "The card's review and audit rows could not be read. Try the merge again.")
	}
	unsignalled := "The card's run did not get the approval. Try the merge again."
	if !agent {
		if err := c.review(ctx, a, q, "APPROVED", "Approved in the factory console.", spec.HeadSHA); err != nil {
			return "", &forgejoRefusal{what: "submit the approving review", err: err}
		}
		unsignalled = "Your approving review is on the pull request, but the card's run did not get the approval. Try the merge again."
	}
	if err := c.cfg.ApproveMerge(ctx, q.TaskID, q.PRNumber, a.approver()); err != nil {
		if refusal, ok := unreviewedRefusal(err, t, spec); ok {
			return "", refusal
		}
		log.Printf("console: %s approved PR #%d of %s, the signal failed: %v", a.who(), q.PRNumber, q.TaskID, err)
		return "", refuse(http.StatusBadGateway, unsignalled)
	}
	log.Printf("console: %s approved PR #%d of %s at %s via %s", a.who(), q.PRNumber, q.TaskID, spec.HeadSHA, a.via)
	detail := map[string]any{"pr": q.PRNumber}
	if note = strings.TrimSpace(note); note != "" {
		detail["reason"] = note
	}
	c.record(ctx, a, q.Project, q.TaskID, c.issueOf(ctx, q.TaskID), kernel.EventMergeApproved, detail)
	return fmt.Sprintf("Approved pull request #%d; factoryd merges it.", q.PRNumber), nil
}

// grantCriteria is the work of the grant Act runs for a on criteria request q.
func (c *Console) grantCriteria(ctx context.Context, a actor, q kernel.ApprovalRequest) (string, error) {
	// the grant runs first and reports what it answered: one more
	// card for an open criterion, nothing when every criterion is met
	// or waived already — a request that closes on the next sweep
	// takes no approved grant
	n, err := c.cfg.GrantCriteria(ctx, q.TaskID, a.approver(), q.ID)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return "", refuse(http.StatusNotFound, fmt.Sprintf("There is no plan %s.", q.TaskID))
	case err != nil:
		log.Printf("console: %s granted the gap of %s, the dues failed: %v", a.who(), q.TaskID, err)
		return "", refuse(http.StatusInternalServerError, fmt.Sprintf("The grant could not be recorded: %s. Grant again, or give the card more room when the refusal names money.", errText(err)))
	case n == 0:
		return "", refuse(http.StatusConflict, "Cannot grant one more card: every criterion is met or waived already, and the request closes on the next sweep.")
	}
	if err := c.decide(factoryd.LeaveCaseToAct(ctx), a, q, "approved", "granted: one more bounded card"); err != nil {
		return "", err
	}
	c.record(ctx, a, q.Project, q.TaskID, c.issueOf(ctx, q.TaskID), kernel.EventCriterionDecided, map[string]any{"approval": q.ID, "criteria": n, "verb": "granted"})
	return fmt.Sprintf("Granted one more bounded card for %d criteria; the planner drafts it and the board shows it.", n), nil
}

// unreviewedRefusal turns factoryd's refusal of the agent's approval into
// the 409 that names the fitting action: a request for changes goes back to
// an agent, which no factory pull request and no roll has (a change request
// closes the one and fails the other).
func unreviewedRefusal(err error, t kernel.Task, spec factoryd.MergeSpec) (error, bool) {
	var unreviewed *gateresults.UnreviewedMergeError
	if !errors.As(err, &unreviewed) {
		return nil, false
	}
	remedy := " Leave the call to a human, or deny the merge with a request for changes (deny_merge with request_changes), which sends the card back so the gates run on its next head."
	if spec.Factory || t.Source == kernel.SourceRoll {
		remedy = " Leave the call to a human: no agent works on this pull request."
	}
	return refuse(http.StatusConflict, unreviewed.Error()+remedy), true
}

// factoryMergeRefusal answers the agent's approval of a GitHub sync's
// pull request.
const factoryMergeRefusal = "A human approves a factory pull request that carries GitHub commits: "

// revisionDrops tells whether plan card t's newest plan revision drops
// its key, and that revision's number.
func (c *Console) revisionDrops(ctx context.Context, t kernel.Task) (bool, int, error) {
	started, ok, err := c.cfg.Tasks.PlanRevision(ctx, t.Parent, t.PlanRevision)
	if err != nil || !ok {
		return false, 0, err
	}
	newest, ok, err := c.cfg.Tasks.PlanRevision(ctx, t.Parent, 0)
	if err != nil || !ok {
		return false, 0, err
	}
	drops, err := factoryd.RevisionDrops(started, newest, t.PlanKey)
	return drops, newest.Revision, err
}

// doDeny denies approval request id with its decider's reason, for a
// writer of its project. A resource request is denied (the agent is told
// the reason). A merge request gets a REQUEST_CHANGES review, which sends
// the task back to its agent (action request_changes), or is rejected:
// the reason commented and the pull request closed, which fails the task
// (action reject). Each Forgejo write goes out as the decider (posterOf):
// the human's own session when the human decided, factory-chat's when the
// agent did. A factory pull request's has no agent to send it back to:
// either action closes the card and its pull request with the reason
// (roadmap 264).
func (c *Console) doDeny(ctx context.Context, a actor, id int64, action, note string) (string, error) {
	note = strings.TrimSpace(note)
	if note == "" || len(note) > 64<<10 {
		return "", refuse(http.StatusBadRequest, "Write a reason of up to 64 KiB.")
	}
	q, err := c.pendingRequest(ctx, a, id)
	if err != nil {
		return "", err
	}
	switch q.Kind {
	case kernel.ApprovalResource:
		if err := c.decide(ctx, a, q, "denied", note); err != nil {
			return "", err
		}
		c.record(ctx, a, q.Project, q.TaskID, c.issueOf(ctx, q.TaskID), kernel.EventMergeDenied, map[string]any{"approval": q.ID, "kind": "resource"})
		return "Denied the resource.", nil
	case kernel.ApprovalCriteria, kernel.ApprovalCriteriaRerun:
		return "", refuse(http.StatusConflict, fmt.Sprintf("You cannot deny the promises of plan #%d. Drop a promise with your reason, build the missing part, or run the tests.", c.issueOf(ctx, q.TaskID)))
	case kernel.ApprovalMerge:
		return c.answerRequest(ctx, a, q, cases.Resolution{Action: cases.ActDenyMerge, Args: map[string]any{"action": action}, Note: note})
	}
	return "", refuse(http.StatusConflict, fmt.Sprintf("approval request %d is a %s request, which the board decides", q.ID, q.Kind))
}

// denyMerge is the work of the merge denial Act runs for a, each Forgejo
// write as its decider (posterOf): a REQUEST_CHANGES review, which sends
// the task back to its agent (action request_changes), or a rejection: the
// reason commented and the pull request closed, which fails the task
// (action reject). A factory pull request's has no agent to send it back
// to: either action closes the card and its pull request with the reason
// (roadmap 264).
func (c *Console) denyMerge(ctx context.Context, a actor, q kernel.ApprovalRequest, action, note string) (string, error) {
	var spec factoryd.MergeSpec
	if err := json.Unmarshal(q.Spec, &spec); err != nil {
		return "", refuse(http.StatusInternalServerError, "cannot read the merge request")
	}
	if spec.Factory {
		if err := c.cfg.CloseFactoryPR(ctx, q.TaskID, q.PRNumber, a.approver(), note); err != nil {
			log.Printf("console: %s closed PR #%d of %s, the signal failed: %v", a.who(), q.PRNumber, q.TaskID, err)
			return "", refuse(http.StatusBadGateway, "The card's run could not be told. End the card again.")
		}
		c.record(ctx, a, q.Project, q.TaskID, c.issueOf(ctx, q.TaskID), kernel.EventMergeDenied, map[string]any{"pr": q.PRNumber, "action": "close"})
		return fmt.Sprintf("Closing pull request #%d and its card with your words: no agent works on a pull request the factory opened.", q.PRNumber), nil
	}
	repo, err := kernel.SplitRepo(q.Project)
	if err != nil {
		log.Printf("console: approval request %d: %v", q.ID, err)
		return "", refuse(http.StatusInternalServerError, "the request names no repository")
	}
	switch action {
	case "request_changes":
		if err := c.review(ctx, a, q, "REQUEST_CHANGES", note, spec.HeadSHA); err != nil {
			return "", &forgejoRefusal{what: "submit the change request", err: err}
		}
		if err := c.decide(ctx, a, q, "denied", "changes requested: "+note); err != nil {
			return "", err
		}
	case "reject":
		if err := c.rejectPull(ctx, a, repo, q.PRNumber, note); err != nil {
			return "", err
		}
		if err := c.decide(ctx, a, q, "denied", "rejected: "+note); err != nil {
			return "", err
		}
	default:
		return "", refuse(http.StatusBadRequest, "choose request changes or reject")
	}
	c.record(ctx, a, q.Project, q.TaskID, c.issueOf(ctx, q.TaskID), kernel.EventMergeDenied, map[string]any{"pr": q.PRNumber, "action": action})
	return fmt.Sprintf("Denied pull request #%d (%s).", q.PRNumber, strings.ReplaceAll(action, "_", " ")), nil
}

// rejectPull rejects pull request number of repo for a, each Forgejo
// write as its decider (posterOf): the reason commented, the pull request
// closed.
func (c *Console) rejectPull(ctx context.Context, a actor, repo kernel.Repo, number int64, note string) error {
	poster, err := c.posterOf(ctx, a, repo.String())
	if err != nil {
		return err
	}
	pr := fmt.Sprintf("/api/v1/repos/%s/%s", url.PathEscape(repo.Owner), url.PathEscape(repo.Name))
	if err := c.as(ctx, poster.s, http.MethodPost, fmt.Sprintf("%s/issues/%d/comments", pr, number),
		map[string]string{"body": "Rejected in the factory console: " + note}, http.StatusCreated, nil); err != nil {
		return &forgejoRefusal{what: "comment the rejection", err: err}
	}
	if err := c.as(ctx, poster.s, http.MethodPatch, fmt.Sprintf("%s/pulls/%d", pr, number),
		map[string]string{"state": "closed"}, http.StatusCreated, nil); err != nil {
		return &forgejoRefusal{what: "close the pull request", err: err}
	}
	return nil
}

// noRows refuses a criterion press on a request whose card holds no
// criterion rows.
const noRows = "This card has no criterion rows."

// doDecide records a's verb on criterion cid of the pending request id: on
// the merge request of a plan's integration or delta card (planRows), met
// on a human criterion with a's words beside the artifact they saw,
// not_met on a human criterion, which sends the card back to its agent
// with a's words, or waived on any row with a's one-line reason; on a
// criteria or criteria_rerun request, waived alone.
func (c *Console) doDecide(ctx context.Context, a actor, id int64, cid, verb, reason string) (string, error) {
	reason = strings.TrimSpace(reason)
	switch {
	case verb != "met" && verb != "not_met" && verb != "waived":
		return "", refuse(http.StatusBadRequest, "Choose “It is met”, “It is not met” or “Drop this promise” (`met`, `not_met` or `waived`).")
	case verb != "met" && (reason == "" || len(reason) > maxCriterionReason):
		return "", refuse(http.StatusBadRequest, fmt.Sprintf("“It is not met” and “Drop this promise” need a one-line reason of up to %d characters.", maxCriterionReason))
	}
	q, err := c.pendingRequest(ctx, a, id)
	switch {
	case err != nil:
		return "", err
	case !slices.Contains([]string{kernel.ApprovalMerge, kernel.ApprovalCriteria, kernel.ApprovalCriteriaRerun}, q.Kind):
		return "", refuse(http.StatusConflict, noRows)
	}
	return c.answerRequest(ctx, a, q, cases.Resolution{Action: cases.ActAnswerCriteria,
		Args: map[string]any{"criterion": cid, "verdict": criteriaVerdicts[verb]}, Note: reason})
}

// criteriaVerdicts are the verdicts of answer_criteria by the verbs of the
// criterion rows' forms.
var criteriaVerdicts = map[string]string{"met": "met", "not_met": "not_met", "waived": "waive"}

// criterionVerdict is the work of a criterion verdict Act runs for a on
// request q.
func (c *Console) criterionVerdict(ctx context.Context, a actor, q kernel.ApprovalRequest, cid, verb, reason string) (string, error) {
	plan := q.TaskID
	var row *criterionRow
	switch q.Kind {
	case kernel.ApprovalCriteria, kernel.ApprovalCriteriaRerun:
		switch verb {
		case "met":
			return "", refuse(http.StatusConflict, "This request records no Met for one criterion. Confirm the delivered cards with your evidence, "+
				"which meets every open criterion, or waive this criterion with your reason.")
		case "not_met":
			return "", refuse(http.StatusConflict, "This request records no Not met for one criterion. Grant one more bounded card for the open criteria, "+
				"or waive this criterion with your reason.")
		}
	case kernel.ApprovalMerge:
		t, _, err := c.cfg.Tasks.Task(ctx, q.TaskID)
		if err != nil {
			log.Printf("console: task %s: %v", q.TaskID, err)
			return "", refuse(http.StatusInternalServerError, "cannot read the task")
		}
		promises, _, home, err := factoryd.MergeRows(ctx, c.cfg.Tasks, t, c.autonomyOf(ctx, t.Repository))
		var rows []criterionRow
		if err == nil {
			rows, err = c.promiseRows(ctx, promises, home)
		}
		switch {
		case err != nil:
			log.Printf("console: the criterion rows of %s: %v", t.ID, err)
			return "", refuse(http.StatusInternalServerError, "Cannot read the card's criterion rows. Press again.")
		case home == "":
			return "", refuse(http.StatusConflict, noRows)
		}
		i := slices.IndexFunc(rows, func(r criterionRow) bool { return r.ID == cid })
		switch {
		case i < 0:
			return "", refuse(http.StatusConflict, fmt.Sprintf("The plan holds no criterion %s. Reload the board.", cid))
		case verb != "waived" && rows[i].Kind != plans.CriterionHuman:
			return "", refuse(http.StatusConflict, fmt.Sprintf("Criterion %s is the gate's to judge.", cid))
		case rows[i].Verdict == "met":
			return "", refuse(http.StatusConflict, fmt.Sprintf("Criterion %s is met already. Reload the board.", cid))
		}
		plan, row = t.Parent, &rows[i]
	default:
		return "", refuse(http.StatusConflict, noRows)
	}
	if verb == "met" {
		seen := "the criterion's evidence"
		if row.Artifact != nil {
			seen = row.Artifact.Name + " at " + textutil.ShortSHA(row.Artifact.Head)
		}
		reason = fmt.Sprintf("%s (%s)", cmp.Or(reason, "met"), seen)
		if len(reason) > maxCriterionReason {
			return "", refuse(http.StatusBadRequest, fmt.Sprintf("“It is met” takes up to %d characters of words beside what you saw.", maxCriterionReason-len(seen)-3))
		}
	}
	if verb == "not_met" {
		if _, err := c.denyMerge(ctx, a, q, "request_changes", fmt.Sprintf("criterion %s not met: %s", cid, reason)); err != nil {
			return "", err
		}
	} else {
		switch err := c.cfg.DecideCriterion(ctx, plan, cid, verb, a.approver(), reason); {
		case errors.Is(err, factoryd.ErrNoCriterion):
			return "", refuse(http.StatusConflict, fmt.Sprintf("The plan holds no criterion %s. Reload the board.", cid))
		case errors.Is(err, factoryd.ErrCriterionMet):
			return "", refuse(http.StatusConflict, fmt.Sprintf("Criterion %s is met already. Reload the board.", cid))
		case errors.Is(err, factoryd.ErrNotHuman):
			return "", refuse(http.StatusConflict, fmt.Sprintf("Criterion %s is the gate's to judge.", cid))
		case errors.Is(err, kernel.ErrNotFound):
			return "", refuse(http.StatusNotFound, fmt.Sprintf("There is no plan %s.", plan))
		case err != nil:
			log.Printf("console: %s decides %s of %s %s: %v", a.who(), cid, plan, verb, err)
			return "", refuse(http.StatusInternalServerError, "The decision could not be recorded: "+errText(err)+". Try again in a moment.")
		}
	}
	log.Printf("console: %s decided criterion %s of %s %s via %s", a.who(), cid, plan, verb, a.via)
	c.record(ctx, a, q.Project, q.TaskID, c.issueOf(ctx, q.TaskID), kernel.EventCriterionDecided,
		map[string]any{"approval": q.ID, "criterion": cid, "verb": verb, "reason": reason})
	return fmt.Sprintf(map[string]string{
		"met":     "Criterion %s met.",
		"not_met": "Criterion %s is not met. The card goes back to its agent with your words.",
		"waived":  "Criterion %s waived.",
	}[verb], cid), nil
}

// doConfirmCriteria records the human's confirmation that the plan's
// delivered cards meet its criteria: every open criterion met at once,
// their line the evidence, on the human's own word when it arrives via
// chat. The sweep that reads the rows ends the request and closes the
// plan; a card of the plan not done, merged or closed refuses, naming it,
// and so does an empty line beside a closed card.
func (c *Console) doConfirmCriteria(ctx context.Context, a actor, id int64, line string) (string, error) {
	q, err := c.pendingRequest(ctx, a, id)
	if err != nil {
		return "", err
	}
	if q.Kind != kernel.ApprovalCriteria && q.Kind != kernel.ApprovalCriteriaRerun {
		return "", refuse(http.StatusConflict, fmt.Sprintf("approval request %d is a %s request, which confirms nothing", q.ID, q.Kind))
	}
	return c.answerRequest(ctx, a, q, cases.Resolution{Action: cases.ActConfirmCriteria, Note: line})
}

// confirmCriteria is the work of the confirmation Act runs for a on request q.
func (c *Console) confirmCriteria(ctx context.Context, a actor, q kernel.ApprovalRequest, line string) (string, error) {
	n, err := c.cfg.ConfirmDeliveredCriteria(ctx, q.TaskID, a.approver(), line)
	switch {
	case errors.Is(err, factoryd.ErrChildOpen):
		return "", refuse(http.StatusConflict, fmt.Sprintf("Cannot confirm the delivered cards: %v.", err))
	case errors.Is(err, factoryd.ErrNoEvidence):
		return "", refuse(http.StatusBadRequest, fmt.Sprintf("Cannot confirm the delivered cards: %v. Type the line that shows main meets the promises, then confirm again.", err))
	case errors.Is(err, kernel.ErrNotFound):
		return "", refuse(http.StatusNotFound, fmt.Sprintf("There is no plan %s.", q.TaskID))
	case err != nil:
		log.Printf("console: %s confirmed the criteria of %s: %v", a.who(), q.TaskID, err)
		return "", refuse(http.StatusInternalServerError, "the confirmation could not be recorded: "+errText(err)+". Try again in a moment.")
	}
	log.Printf("console: %s confirmed the delivered cards of %s via %s", a.who(), q.TaskID, a.via)
	c.record(ctx, a, q.Project, q.TaskID, c.issueOf(ctx, q.TaskID), kernel.EventCriterionDecided, map[string]any{"approval": q.ID, "criteria": n, "verb": "met"})
	if n == 0 {
		return "Every criterion of the plan is met or waived already; the request closes on the next sweep.", nil
	}
	return fmt.Sprintf("Confirmed %d criteria met on the delivered cards; the request closes on the next sweep.", n), nil
}

// doRerun runs the red checks of a factory pull request card again
// (roadmap 264), a writer's act: the answer rerun_checks of the merge
// case of request id, through Act (rerunChecks).
func (c *Console) doRerun(ctx context.Context, a actor, id int64) (string, error) {
	q, err := c.pendingRequest(ctx, a, id)
	if err != nil {
		return "", err
	}
	return c.answerRequest(ctx, a, q, cases.Resolution{Action: cases.ActRerunChecks})
}

// rerunChecks is the work of the re-run Act runs for a on merge request q:
// the request, whose head cannot merge, is decided as the human's, the
// card's run hears the re-run, and the card asks again once the checks
// settle. Any other request refuses, naming what decides it.
func (c *Console) rerunChecks(ctx context.Context, a actor, q kernel.ApprovalRequest) (string, error) {
	var spec factoryd.MergeSpec
	if q.Kind == kernel.ApprovalMerge {
		if err := json.Unmarshal(q.Spec, &spec); err != nil {
			return "", refuse(http.StatusInternalServerError, "cannot read the merge request")
		}
	}
	// Act read the head's checks before this work: only a red head comes here
	if !spec.Factory {
		return "", refuse(http.StatusConflict, fmt.Sprintf("The factory did not open pull request #%d, so it runs no checks again. Its checks run again when its author pushes, and `approve_merge` or `deny_merge` decides it.", q.PRNumber))
	}
	if err := c.cfg.RerunChecks(ctx, q.TaskID, q.PRNumber, a.approver()); err != nil {
		log.Printf("console: %s re-ran the checks of PR #%d of %s, the signal failed: %v", a.who(), q.PRNumber, q.TaskID, err)
		return "", refuse(http.StatusBadGateway, "The card's run could not be told. Run the checks again once more.")
	}
	c.record(ctx, a, q.Project, q.TaskID, c.issueOf(ctx, q.TaskID), kernel.EventMergeDenied, map[string]any{"pr": q.PRNumber, "action": "rerun_checks"})
	return fmt.Sprintf("Running the checks of pull request #%d again; the card asks again once they settle.", q.PRNumber), nil
}

// doInvite adds login to the chat's project, an approver's
// action: a write collaborator of its repository, added with the token
// registration keeps project repositories with, since the approver's own
// may not administer it. A seed project's collaborators are
// Forgejo's to keep.
func (c *Console) doInvite(ctx context.Context, a actor, login string) (string, error) {
	p, err := c.inviteCheck(ctx, a, login)
	if err != nil {
		return "", err
	}
	if err := c.cfg.AddCollaborator(ctx, p.Repo(), login, "write"); err != nil {
		return "", &forgejoRefusal{what: "add " + login + " as a collaborator", err: err}
	}
	log.Printf("console: %s invited %s to %s via %s", a.who(), login, p.Repository, a.via)
	c.record(ctx, a, p.Repository, "", 0, kernel.EventMemberInvited, map[string]any{"login": login})
	return login + " has write access; the console admits them within a minute.", nil
}

// inviteCheck is the check of a's invite of login to its project, which
// it answers: a Forgejo user name, and a project whose collaborators the
// factory keeps. Forgejo knows the user only at the write.
func (c *Console) inviteCheck(ctx context.Context, a actor, login string) (kernel.Project, error) {
	if !policy.ForgejoLogin(login) {
		return kernel.Project{}, refuse(http.StatusBadRequest, "Give a Forgejo user name: 1 to 40 letters, digits, dots, dashes and underscores. It starts and ends with a letter or digit.")
	}
	p, ok, err := c.projectAt(ctx, a.repository)
	switch {
	case err != nil:
		log.Printf("console: projects: %v", err)
		return p, refuse(http.StatusInternalServerError, "cannot read the projects")
	case !ok:
		return p, refuse(http.StatusNotFound, "There is no project "+a.repository+".")
	case p.Objects == policy.ObjectsSeed:
		return p, refuse(http.StatusConflict, fmt.Sprintf("Project %s is a seed project, whose collaborators Forgejo keeps: invite %s there.", p.Name, login))
	}
	return p, nil
}

// doDeployNow releases main of the project's held production, an
// approver's call (access rule "deploy a held production"), decided by
// the human.
func (c *Console) doDeployNow(ctx context.Context, a actor, name string) (string, error) {
	p, ok, err := c.projectOf(ctx, name)
	switch {
	case err != nil:
		log.Printf("console: the projects: %v", err)
		return "", refuse(http.StatusInternalServerError, "cannot read the projects")
	case !ok:
		return "", refuse(http.StatusNotFound, "There is no project "+name+".")
	}
	commit, err := c.cfg.DeployNow(ctx, p.Repository, a.s.user, a.via, cmp.Or(a.decider, "member"))
	var red factoryd.ErrMainRed
	switch {
	case errors.Is(err, factoryd.ErrNotHeld):
		return "", refuse(http.StatusConflict, "Production of "+name+" is not held: every merge goes to production on its own.")
	case errors.As(err, &red):
		return "", refuse(http.StatusConflict, fmt.Sprintf("Main of %s at %s is red: Deploy now waits for a green run on main. Press it again once main is green.",
			name, textutil.ShortSHA(red.Commit)))
	case err != nil:
		log.Printf("console: %s deploys %s now: %v", a.who(), p.Repository, err)
		return "", refuse(http.StatusInternalServerError, "Production of "+name+" could not be released: "+errText(err)+". Try again in a moment, then press Deploy now again.")
	}
	return fmt.Sprintf("Deploy now: main of %s at %s goes to production. A merge after it waits for the open plans again.", name, textutil.ShortSHA(commit)), nil
}
